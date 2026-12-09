package one

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"metalfleet/internal/secretstore"
)

// Authenticate each value against its record, destination, header and purpose.
type egressScope struct{ kind, id, host, header, reference string }

func (s egressScope) field(name string) []byte {
	data, _ := json.Marshal([7]string{"one-egress-v1", s.kind, s.id, s.host, s.header, s.reference, name})
	return data
}

func grantScope(id, host, header, sharedName string) egressScope {
	return egressScope{"egress", id, host, header, sharedName}
}

func sharedScope(name, id, host, header string) egressScope {
	return egressScope{"egress-credential", id, host, header, name}
}

// Keep public metadata queryable. The storage types have no plaintext fields.
type storedGrant struct {
	egressRule
	MachineID   string `json:"machine_id"`
	CA          string `json:"ca"`
	Cert        string `json:"cert"`
	Key         string `json:"sealed_key"`
	Placeholder string `json:"sealed_placeholder"`
	Secret      string `json:"sealed_secret,omitempty"`
}

func (s *Store) sealGrant(id string, g *egressGrant) (storedGrant, error) {
	if g.Host == "" || g.MachineID == "" || id != g.MachineID+"/"+g.Host || g.Header == "" || g.Key == "" || g.Placeholder == "" {
		return storedGrant{}, errors.New("incomplete egress grant")
	}
	hasReference, hasSecret := g.Credential != "", g.Secret != ""
	if hasReference == hasSecret {
		return storedGrant{}, errors.New("egress grant requires exactly one credential source")
	}
	scope := grantScope(id, g.Host, g.Header, g.Credential)
	row := storedGrant{egressRule: g.egressRule, MachineID: g.MachineID, CA: g.CA, Cert: g.Cert,
		Key: s.keys.Seal(g.Key, scope.field("key")), Placeholder: s.keys.Seal(g.Placeholder, scope.field("placeholder"))}
	if g.Secret != "" {
		row.Secret = s.keys.Seal(g.Secret, scope.field("secret"))
	}
	return row, nil
}

// Updating a grant reuses the guest's identity and TLS trust. Its old upstream
// token is unnecessary because the request supplies the replacement.
func (s *Store) grantForUpdate(id string) (egressGrant, error) {
	var row storedGrant
	if err := s.Get("egress", id, &row); err != nil {
		return egressGrant{}, err
	}
	scope := grantScope(id, row.Host, row.Header, row.Credential)
	g := egressGrant{MachineID: row.MachineID, Cert: row.Cert}
	g.egressRule, g.CA = row.egressRule, row.CA
	var err error
	if g.Key, err = s.keys.Unseal(row.Key, scope.field("key")); err == nil {
		g.Placeholder, err = s.keys.Unseal(row.Placeholder, scope.field("placeholder"))
	}
	return g, err
}

type storedShared struct {
	ID       string `json:"id"`
	Host     string `json:"host"`
	Header   string `json:"header"`
	GuestEnv string `json:"guest_env,omitempty"`
	Secret   string `json:"sealed_secret"`
}

func (s *Store) sealShared(c sharedCredential, secret string) (storedShared, error) {
	if c.ID == "" || c.Name == "" || c.Host == "" || c.Header == "" || secret == "" {
		return storedShared{}, errors.New("incomplete shared credential")
	}
	scope := sharedScope(c.Name, c.ID, c.Host, c.Header)
	return storedShared{c.ID, c.Host, c.Header, c.GuestEnv, s.keys.Seal(secret, scope.field("secret"))}, nil
}

func (s *Store) writeShared(c sharedCredential, secret string) error {
	row, err := s.sealShared(c, secret)
	if err != nil {
		return err
	}
	return s.Put("egress-credential", c.Name, row)
}

type storageMarker struct {
	Check   string `json:"check"`
	Cleanup bool   `json:"cleanup"`
}

func egressKeyPath(dir string) (path string, managed bool, err error) {
	if path, supplied := os.LookupEnv("ONE_EGRESS_KEY_FILE"); supplied {
		if !filepath.IsAbs(path) {
			return "", false, errors.New("ONE_EGRESS_KEY_FILE must be an absolute path")
		}
		return path, false, nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", false, err
	}
	if abs == "/var/lib/one" {
		return "/etc/one/egress.key", true, nil
	}
	return filepath.Join(abs+".keys", "egress.key"), true, nil
}

func (s *Store) initEgressStorage(dir string) error {
	// Bootstrap and serve may open the same fleet. Acquire the SQLite writer
	// lock before deciding whether this fleet can create a new master key.
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("UPDATE records SET data=data WHERE 0"); err != nil {
		return err
	}
	var marker storageMarker
	var data []byte
	err = tx.QueryRow("SELECT data FROM records WHERE kind='settings' AND id='egress-storage-v1'").Scan(&data)
	fresh := errors.Is(err, sql.ErrNoRows)
	if fresh {
		var encrypted bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM records WHERE kind IN ('egress','egress-credential')
			AND (json_type(data,'$.sealed_secret') IS NOT NULL OR json_type(data,'$.sealed_key') IS NOT NULL))`).Scan(&encrypted); err != nil {
			return err
		}
		if encrypted {
			return errors.New("encrypted fleet is missing its storage marker; restore a consistent database backup")
		}
	} else {
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &marker); err != nil {
			return errors.New("invalid egress storage marker")
		}
	}
	path, managed, err := egressKeyPath(dir)
	if err != nil {
		return err
	}
	s.keys, err = secretstore.Open(path, fresh && managed)
	if err != nil {
		return err
	}
	scope := []byte("one-egress-v1/key-check")
	if fresh {
		if err := s.migrateEgressRecords(tx); err != nil {
			return err
		}
		// Reject accidental plaintext writes from generic store helpers and older binaries.
		for _, event := range []string{"INSERT", "UPDATE"} {
			trigger := fmt.Sprintf(`CREATE TRIGGER reject_plain_egress_%s BEFORE %s ON records
				WHEN NEW.kind IN ('egress','egress-credential') AND
				(json_type(NEW.data,'$.secret') IS NOT NULL OR json_type(NEW.data,'$.key') IS NOT NULL OR json_type(NEW.data,'$.placeholder') IS NOT NULL)
				BEGIN SELECT raise(ABORT,'plaintext egress storage is disabled'); END`, event, event)
			if _, err := tx.Exec(trigger); err != nil {
				return err
			}
		}
		marker = storageMarker{Check: s.keys.Seal("one", scope), Cleanup: true}
		data, _ = json.Marshal(marker)
		if _, err := tx.Exec("INSERT INTO records VALUES ('settings','egress-storage-v1',?)", string(data)); err != nil {
			return err
		}
	} else if v, err := s.keys.Unseal(marker.Check, scope); err != nil || v != "one" {
		return errors.New("egress key does not match the fleet database; restore its original key")
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if !marker.Cleanup {
		return nil
	}
	// Rebuild even when there are no live grants: revoked legacy secrets may
	// survive in free pages. Retry after a crash until the old WAL is gone.
	if _, err := s.db.Exec("VACUUM"); err != nil {
		return fmt.Errorf("compacting migrated egress storage: %w", err)
	}
	var busy, frames, copied int
	if err := s.db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &copied); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("cannot finish egress migration while another connection holds the old WAL; close it and retry")
	}
	marker.Cleanup = false
	return s.Put("settings", "egress-storage-v1", marker)
}

func (s *Store) migrateEgressRecords(tx *sql.Tx) error {
	// Page by primary key so SQLite need not materialize plaintext in a temp
	// table and the migration holds at most one legacy record in memory.
	for _, kind := range []string{"egress-credential", "egress"} {
		var last string
		for {
			var id string
			var data []byte
			err := tx.QueryRow("SELECT id,data FROM records WHERE kind=? AND id>? ORDER BY id LIMIT 1", kind, last).Scan(&id, &data)
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				return err
			}
			var sealed any
			if kind == "egress" {
				var legacy egressGrant
				if err := json.Unmarshal(data, &legacy); err != nil {
					return errors.New("invalid legacy egress grant")
				}
				sealed, err = s.sealGrant(id, &legacy)
			} else {
				var legacy struct {
					sharedCredential
					Secret string `json:"secret"`
				}
				if err := json.Unmarshal(data, &legacy); err != nil {
					return errors.New("invalid legacy shared credential")
				}
				legacy.Name = id
				sealed, err = s.sealShared(legacy.sharedCredential, legacy.Secret)
			}
			if err != nil {
				return err
			}
			data, err = json.Marshal(sealed)
			if err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE records SET data=? WHERE kind=? AND id=?", string(data), kind, id); err != nil {
				return err
			}
			last = id
		}
	}
	return nil
}
