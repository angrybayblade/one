package one

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// Shared credentials live in their own namespace, separate from controller login tokens.
// Only the gateway reads the secret. Owner-facing views project public fields in SQL.
type sharedCredential struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Host     string   `json:"host"`
	Header   string   `json:"header"`
	GuestEnv string   `json:"guest_env,omitempty"`
	Machines []string `json:"machines"`
}

type newSharedCredential struct {
	Name     string `json:"name"`
	Host     string `json:"host"`
	Header   string `json:"header"`
	Secret   string `json:"secret"`
	GuestEnv string `json:"guest_env,omitempty"`
}

var guestEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
var errGuestEnvName = errors.New("choose an application environment variable such as GITHUB_TOKEN (a shell identifier of up to 128 characters)")
var errGuestEnvConflict = errors.New("guest environment variable already assigned")

func validGuestEnv(name string) bool {
	// The provider also uses fleet SSH sessions to manage the guest. Preserve
	// command lookup, shell startup, and dynamic loader settings for that channel.
	switch name {
	case "":
		return true
	case "PATH", "HOME", "SHELL", "ENV", "BASH_ENV", "IFS", "SHELLOPTS", "BASHOPTS":
		return false
	}
	return guestEnvName.MatchString(name) && !strings.HasPrefix(name, "LD_")
}

func (e *Engine) checkGuestEnv(vm VM, host, name string) error {
	if name == "" {
		return nil
	}
	entries, err := e.enrollments(vm.ID)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Host != host && entry.GuestEnv == name {
			return fmt.Errorf("%w: %s on %s uses %s", errGuestEnvConflict, entry.Host, vm.Name, name)
		}
	}
	return nil
}

func validateSecret(value string) error {
	if len(value) == 0 || len(value) > 8192 || strings.IndexFunc(value, func(c rune) bool { return c < 33 || c > 126 }) >= 0 {
		return errors.New("supply a nonempty credential without whitespace or control characters (maximum 8192 bytes)")
	}
	return nil
}

func (s *Store) sharedCredentials(name string) ([]sharedCredential, error) {
	rows, err := s.db.Query(`SELECT c.id, json_extract(c.data,'$.id'), json_extract(c.data,'$.host'),
		json_extract(c.data,'$.header'), coalesce(json_extract(c.data,'$.guest_env'),''), coalesce(vm.id, json_extract(g.data,'$.machine_id'))
		FROM records c LEFT JOIN records g ON g.kind='egress' AND json_extract(g.data,'$.credential')=c.id
		LEFT JOIN records vm ON vm.kind='vm' AND json_extract(vm.data,'$.id')=json_extract(g.data,'$.machine_id')
		WHERE c.kind='egress-credential' AND (?='' OR c.id=?) ORDER BY c.id, vm.id`, name, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []sharedCredential{}
	for rows.Next() {
		var c sharedCredential
		var machine sql.NullString
		if err := rows.Scan(&c.Name, &c.ID, &c.Host, &c.Header, &c.GuestEnv, &machine); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].Name != c.Name {
			c.Machines = []string{}
			out = append(out, c)
		}
		if machine.Valid {
			last := &out[len(out)-1]
			last.Machines = append(last.Machines, machine.String)
		}
	}
	return out, rows.Err()
}

func (s *Server) sharedCredentials(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var create newSharedCredential
	var rotation struct {
		Secret string `json:"secret"`
	}
	var setting struct {
		GuestEnv *string `json:"guest_env"`
	}
	switch r.Method {
	case "POST":
		if !decode(w, r, &create) {
			return
		}
		name = create.Name
		if !namePattern.MatchString(name) {
			fail(w, 400, errors.New("use 1–63 lowercase letters, digits or hyphens for the credential name, starting and ending with a letter or digit"))
			return
		}
		if create.Header == "" {
			create.Header = "Authorization"
		}
		header, err := credentialDestination(create.Host, create.Header)
		if err != nil {
			fail(w, 400, err)
			return
		}
		create.Header = header
		if !validGuestEnv(create.GuestEnv) {
			fail(w, 400, errGuestEnvName)
			return
		}
		if err := validateSecret(create.Secret); err != nil {
			fail(w, 400, err)
			return
		}
	case "PUT":
		if !decode(w, r, &rotation) {
			return
		}
		if err := validateSecret(rotation.Secret); err != nil {
			fail(w, 400, err)
			return
		}
	case "PATCH":
		if !decode(w, r, &setting) {
			return
		}
		if setting.GuestEnv == nil || !validGuestEnv(*setting.GuestEnv) {
			fail(w, 400, errGuestEnvName)
			return
		}
	}

	e := s.Engine
	e.mu.Lock()
	defer e.mu.Unlock()
	entries, err := e.Store.sharedCredentials(name)
	if err != nil {
		fail(w, 500, errors.New("cannot read shared credentials"))
		return
	}
	if r.Method == "POST" {
		if len(entries) > 0 {
			fail(w, 409, errors.New("credential name already exists; use rotate to replace its value"))
			return
		}
		c := sharedCredential{ID: id("shared"), Name: name, Host: create.Host, Header: create.Header, GuestEnv: create.GuestEnv, Machines: []string{}}
		err := e.Store.Put("egress-credential", name, map[string]string{"id": c.ID, "host": c.Host, "header": c.Header, "secret": create.Secret, "guest_env": create.GuestEnv})
		if err != nil {
			fail(w, 500, errors.New("cannot save shared credential"))
			return
		}
		respond(w, 201, c)
		return
	}
	if name == "" {
		respond(w, 200, entries)
		return
	}
	if len(entries) == 0 {
		fail(w, 404, errors.New("shared credential not found"))
		return
	}
	c := entries[0]
	if r.Method == "PUT" || r.Method == "PATCH" || r.Method == "DELETE" {
		if r.Header.Get("If-Match") != c.ID {
			fail(w, 409, errors.New("credential identity changed; refresh and retry"))
			return
		}
		switch r.Method {
		case "PUT":
			_, err = e.Store.db.Exec(`UPDATE records SET data=json_set(data,'$.secret',?) WHERE kind='egress-credential' AND id=?`, rotation.Secret, name)
		case "PATCH":
			if c.GuestEnv != *setting.GuestEnv {
				c.GuestEnv = *setting.GuestEnv
				err = e.updateCredentialEnv(c)
				if errors.Is(err, errGuestEnvConflict) {
					fail(w, 409, err)
					return
				}
				if err == nil {
					select {
					case s.egressWake <- struct{}{}:
					default:
					}
				}
			}
		case "DELETE":
			if len(c.Machines) > 0 {
				fail(w, 409, errors.New("revoke the credential's machine grants before deleting it"))
				return
			}
			err = e.Store.Delete("egress-credential", name)
		}
		if err != nil {
			fail(w, 500, errors.New("cannot update shared credential"))
			return
		}
	}
	respond(w, 200, c)
}

// The caller holds the engine lock across conflict checks and the policy change.
func (e *Engine) updateCredentialEnv(c sharedCredential) error {
	machines := make([]VM, 0, len(c.Machines))
	for _, name := range c.Machines {
		var vm VM
		if err := e.Store.Get("vm", name, &vm); err != nil {
			return err
		}
		if err := e.checkGuestEnv(vm, c.Host, c.GuestEnv); err != nil {
			return err
		}
		machines = append(machines, vm)
	}
	tx, err := e.Store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE records SET data=json_set(data,'$.guest_env',?) WHERE kind='egress-credential' AND id=?`, c.GuestEnv, c.Name); err != nil {
		return err
	}
	for _, vm := range machines {
		if err := queueEgressSync(tx, vm); err != nil {
			return err
		}
	}
	return tx.Commit()
}
