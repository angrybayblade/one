package one

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"strconv"
	"time"

	"metalfleet/installer"
	"metalfleet/provider"
)

// A helper update must reach previously enrolled VMs even when their grants
// have not changed. Use the same guest manifest revision for a helper upgrade.
var guestHelperDigest = digest(string(installer.GuestEgress))

type egressSync struct {
	Name string `json:"name"`
	ID   string `json:"machine_id"`
	// String encoding preserves the revision in JavaScript clients.
	Revision    int64  `json:"revision,string"`
	State       string `json:"state"`
	RetryAfter  int64  `json:"retry_after,omitempty"`
	GuestHelper string `json:"guest_helper,omitempty"`
}
type egressView struct {
	egressSync
	Rules []egressRule `json:"rules"`
}

func (e *Engine) saveEgressPolicy(vm VM, grantID, method string, g *egressGrant) error {
	tx, err := e.Store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	switch method {
	case "PUT":
		sealed, err := e.Store.sealGrant(grantID, g)
		if err != nil {
			return err
		}
		data, err := json.Marshal(sealed)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT OR REPLACE INTO records(kind,id,data) VALUES('egress',?,?)`, grantID, string(data))
		if err != nil {
			return err
		}
	case "DELETE":
		if _, err := tx.Exec(`DELETE FROM records WHERE kind='egress' AND id=?`, grantID); err != nil {
			return err
		}
	}
	if err := queueEgressSync(tx, vm); err != nil {
		return err
	}
	return tx.Commit()
}

func queueEgressSync(tx *sql.Tx, vm VM) error {
	// Start above the previous revision, including timestamp-based revisions
	// written by older controllers. Guests reject manifests that move backwards.
	var revision int64
	err := tx.QueryRow(`SELECT coalesce(max(cast(json_extract(data,'$.revision') AS INTEGER)),0) + 1
		FROM records WHERE kind='egress-sync' AND id=?`, vm.ID).Scan(&revision)
	if err != nil {
		return err
	}
	status := egressSync{Name: vm.Name, ID: vm.ID, Revision: revision, State: "pending"}
	b, err := json.Marshal(status)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT OR REPLACE INTO records(kind,id,data) VALUES('egress-sync',?,?)`, vm.ID, string(b))
	return err
}

func (e *Engine) enrollments(id string) ([]egressEnrollment, error) {
	rows, err := e.Store.db.Query(`SELECT json_extract(g.data,'$.host'), json_extract(g.data,'$.header'),
		coalesce(json_extract(g.data,'$.credential'),''),
		CASE WHEN coalesce(json_extract(g.data,'$.credential'),'')=''
			THEN coalesce(json_extract(g.data,'$.guest_env'),'') ELSE coalesce(json_extract(c.data,'$.guest_env'),'') END,
		json_extract(g.data,'$.ca'), json_extract(g.data,'$.sealed_placeholder')
		FROM records g LEFT JOIN records c ON c.kind='egress-credential' AND c.id=json_extract(g.data,'$.credential')
		WHERE g.kind='egress' AND json_extract(g.data,'$.machine_id')=? ORDER BY g.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []egressEnrollment
	for rows.Next() {
		var entry egressEnrollment
		if err := rows.Scan(&entry.Host, &entry.Header, &entry.Credential, &entry.GuestEnv, &entry.CA, &entry.Placeholder); err != nil {
			return nil, err
		}
		scope := grantScope(id+"/"+entry.Host, entry.Host, entry.Header, entry.Credential)
		entry.Placeholder, err = e.Store.keys.Unseal(entry.Placeholder, scope.field("placeholder"))
		if err != nil {
			return nil, err
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}
func (e *Engine) egressStatus(vm VM) (egressView, error) {
	view := egressView{egressSync: egressSync{Name: vm.Name, ID: vm.ID, State: "synced"}, Rules: []egressRule{}}
	if err := e.Store.Get("egress-sync", vm.ID, &view.egressSync); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return view, err
	}
	if view.State == "synced" && view.Revision != 0 && view.GuestHelper != guestHelperDigest {
		view.State = "pending"
	}
	entries, err := e.enrollments(vm.ID)
	for _, entry := range entries {
		view.Rules = append(view.Rules, entry.egressRule)
	}
	return view, err
}

func (e *Engine) syncPendingEgress(ctx context.Context) {
	driver, ok := e.Backend.(provider.EgressInstaller)
	if !ok {
		return
	}
	states, err := records[egressSync](e.Store, "egress-sync")
	if err != nil {
		log.Printf("egress sync state: %v", err)
		return
	}
	for _, state := range states {
		if ctx.Err() != nil {
			return
		}
		if (state.State == "synced" && state.GuestHelper == guestHelperDigest) || state.RetryAfter > time.Now().Unix() {
			continue
		}
		var vm VM
		if e.Store.Get("vm", state.Name, &vm) != nil || vm.ID != state.ID || vm.State != "running" || vm.Desired != "running" {
			continue
		}
		entries, err := e.enrollments(vm.ID)
		if err != nil {
			continue
		}
		manifest := provider.GuestEgress{Machine: vm.ID, Revision: state.Revision, Entries: []provider.EgressHost{}}
		for _, entry := range entries {
			manifest.Entries = append(manifest.Entries, provider.EgressHost{Host: entry.Host, CA: entry.CA, Placeholder: entry.Placeholder, GuestEnv: entry.GuestEnv})
		}
		job, cancel := context.WithTimeout(ctx, 55*time.Second)
		err = driver.SyncEgress(job, vm.machine(), manifest)
		cancel()
		if ctx.Err() != nil {
			return
		}
		state.State, state.RetryAfter = "synced", 0
		if err != nil {
			// Driver errors may include guest-controlled output. Keep them out of the API.
			log.Printf("egress enrollment failed for %s", vm.Name)
			state.State, state.RetryAfter = "error", time.Now().Add(time.Minute).Unix()
		} else {
			state.GuestHelper = guestHelperDigest
		}
		data, _ := json.Marshal(state)
		// Do not acknowledge a newer grant or resurrect a deleted machine.
		if _, err = e.Store.db.Exec(`UPDATE records SET data=? WHERE kind='egress-sync' AND id=? AND json_extract(data,'$.revision')=?`, string(data), vm.ID, strconv.FormatInt(state.Revision, 10)); err != nil {
			log.Printf("egress sync write: %v", err)
		}
	}
}
