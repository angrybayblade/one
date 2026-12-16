package one

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"metalfleet/internal/secretstore"

	_ "modernc.org/sqlite"
)

type Store struct {
	db   *sql.DB
	keys *secretstore.Keyring
}

// Hold a separate SQLite write lock for the lifetime of this controller. The
// fleet database stays available to bootstrap and normal API transactions.
func holdController(ctx context.Context, dir string) (func(), error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "controller.lock"))
	if err != nil {
		return nil, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, "BEGIN EXCLUSIVE"); err != nil {
		conn.Close()
		db.Close()
		return nil, fmt.Errorf("cannot acquire fleet controller lock for %s: %w", dir, err)
	}
	return func() {
		conn.ExecContext(context.Background(), "ROLLBACK")
		conn.Close()
		db.Close()
	}, nil
}

func OpenStore(dir string) (*Store, error) {
	if e := os.MkdirAll(dir, 0700); e != nil {
		return nil, e
	}
	path := filepath.Join(dir, "one.db")
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	// OpenFile's creation mode does not repair permissions on a restored DB.
	// WAL and rollback journals can also contain recoverable credentials.
	if err := f.Chmod(0600); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if err := os.Chmod(path+suffix, 0600); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	db, e := sql.Open("sqlite", path)
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	if _, e = db.Exec(`PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; PRAGMA secure_delete=ON; CREATE TABLE IF NOT EXISTS records (kind TEXT NOT NULL, id TEXT NOT NULL, data TEXT NOT NULL, PRIMARY KEY(kind,id)); CREATE INDEX IF NOT EXISTS credential_hash ON records(json_extract(data,'$.hash')) WHERE kind='credential';`); e != nil {
		db.Close()
		return nil, e
	}
	store := &Store{db: db}
	if err := store.initEgressStorage(dir); err != nil {
		db.Close()
		return nil, fmt.Errorf("opening encrypted egress storage: %w", err)
	}
	// On upgrade, retire credentials derived from the old password-only browser login.
	if _, err := db.Exec(`DELETE FROM records WHERE kind='credential' AND json_extract(data,'$.kind') IN ('session','app','ticket')
		AND EXISTS(SELECT 1 FROM records WHERE kind='settings' AND id='password')
		AND NOT EXISTS(SELECT 1 FROM records WHERE kind='settings' AND id='owner-factors')`); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
}
func (s *Store) Close() error { return s.db.Close() }
func (s *Store) Put(kind, id string, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	_, e = s.db.Exec(`INSERT INTO records(kind,id,data) VALUES(?,?,?) ON CONFLICT(kind,id) DO UPDATE SET data=excluded.data`, kind, id, string(b))
	return e
}
func (s *Store) Get(kind, id string, v any) error {
	var b string
	if e := s.db.QueryRow(`SELECT data FROM records WHERE kind=? AND id=?`, kind, id).Scan(&b); e != nil {
		return e
	}
	target := reflect.ValueOf(v)
	if target.Kind() != reflect.Pointer || target.IsNil() {
		return fmt.Errorf("store destination must be a non-nil pointer")
	}
	fresh := reflect.New(target.Elem().Type())
	if err := json.Unmarshal([]byte(b), fresh.Interface()); err != nil {
		return err
	}
	target.Elem().Set(fresh.Elem())
	return nil
}
func (s *Store) Delete(kind, id string) error {
	_, e := s.db.Exec(`DELETE FROM records WHERE kind=? AND id=?`, kind, id)
	return e
}
func records[T any](s *Store, kind string) ([]T, error) {
	rows, e := s.db.Query(`SELECT data FROM records WHERE kind=? ORDER BY rowid`, kind)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		var b string
		var v T
		if e = rows.Scan(&b); e != nil {
			return nil, e
		}
		if e = json.Unmarshal([]byte(b), &v); e != nil {
			return nil, fmt.Errorf("corrupt %s record: %w", kind, e)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Commit the desired VM and operation together before performing external work.
func (s *Store) Schedule(v VM, op Operation) error {
	tx, e := s.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	for _, r := range []struct {
		k, i string
		v    any
	}{{"vm", v.Name, v}, {"operation", op.ID, op}} {
		b, e := json.Marshal(r.v)
		if e != nil {
			return e
		}
		if _, e = tx.Exec(`INSERT INTO records(kind,id,data) VALUES(?,?,?) ON CONFLICT(kind,id) DO UPDATE SET data=excluded.data`, r.k, r.i, string(b)); e != nil {
			return e
		}
	}
	return tx.Commit()
}

func (s *Store) Finish(v VM, op Operation, deleted bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if deleted {
		// Only retire the identity when deletion succeeds. Commit it with the
		// VM removal so the name cannot be reused before the key is revoked.
		until := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339Nano)
		if _, err = tx.Exec(`UPDATE records SET data=json_set(data,'$.Retired',json('true'),'$.Expires',?)
			WHERE kind='ssh-host' AND id=?`, until, v.ID); err != nil {
			return err
		}
		if _, err = tx.Exec(`DELETE FROM records WHERE (kind='egress' AND json_extract(data,'$.machine_id')=?) OR (kind='egress-sync' AND id=?)`, v.ID, v.ID); err != nil {
			return err
		}
		_, err = tx.Exec(`DELETE FROM records WHERE kind='vm' AND id=?`, v.Name)
	} else {
		b, e := json.Marshal(v)
		if e != nil {
			return e
		}
		_, err = tx.Exec(`INSERT INTO records(kind,id,data) VALUES('vm',?,?) ON CONFLICT(kind,id) DO UPDATE SET data=excluded.data`, v.Name, string(b))
	}
	if err != nil {
		return err
	}
	b, err := json.Marshal(op)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE records SET data=? WHERE kind='operation' AND id=?`, string(b), op.ID); err != nil {
		return err
	}
	return tx.Commit()
}

// App grants are fleet-wide for the single owner. Dashboard sessions are per browser.
func (s *Store) logoutBrowser(sessionHash string) error {
	_, err := s.db.Exec(`DELETE FROM records WHERE kind='credential' AND (
		json_extract(data,'$.kind') IN ('app','ticket') OR
		(json_extract(data,'$.kind')='session' AND json_extract(data,'$.hash')=?))`, sessionHash)
	return err
}

func (s *Store) resetSessions(previousHash, nextHash string, retryMarker Credential) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if nextHash == "" {
		nextHash = previousHash
	}
	result, err := tx.Exec(`UPDATE records SET data=json_quote(?) WHERE kind='settings' AND id='password' AND json_extract(data,'$')=?`, nextHash, previousHash)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("password changed; sign in again")
	}
	if _, err = tx.Exec(`DELETE FROM records WHERE kind IN ('credential','device')`); err != nil {
		return err
	}
	if err = insertCredential(tx, retryMarker); err != nil {
		return err
	}
	return tx.Commit()
}

// Remove the key, any unclaimed approvals, and its issued tokens together.
func (s *Store) revokeKey(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`DELETE FROM records WHERE kind='key' AND id=?`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(`DELETE FROM records WHERE kind IN ('device','credential') AND json_extract(data,'$.key_id')=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// Exchange a device approval for exactly one credential, including after a crash.
func (s *Store) ConsumeDevice(deviceID string, credential Credential) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`DELETE FROM records WHERE kind='device' AND id=?`, deviceID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("device approval already consumed")
	}
	if credential.KeyID != "" {
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM records WHERE kind='key' AND id=?)`, credential.KeyID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return errors.New("device key was revoked")
		}
	}
	if err = insertCredential(tx, credential); err != nil {
		return err
	}
	return tx.Commit()
}

func insertCredential(tx *sql.Tx, credential Credential) error {
	data, err := json.Marshal(credential)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO records(kind,id,data) VALUES('credential',?,?)`, credential.ID, string(data))
	return err
}

// Pin the driver before it can inspect or mutate a fleet. In particular a
// mistyped server configuration must never reconcile another provider's disks.
func (s *Store) bindProvider(name string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	data, err := json.Marshal(name)
	if err != nil {
		return err
	}
	result, err := tx.Exec(`INSERT OR IGNORE INTO records(kind,id,data) VALUES('settings','vm_provider',?)`, string(data))
	if err != nil {
		return err
	}
	added, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if added == 1 && name != "incus" && name != "demo" {
		var existing bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM records WHERE kind='vm')`).Scan(&existing); err != nil {
			return err
		}
		if existing {
			return fmt.Errorf("cannot adopt a legacy fleet with provider %q", name)
		}
	}
	var pinned string
	if err := tx.QueryRow(`SELECT data FROM records WHERE kind='settings' AND id='vm_provider'`).Scan(&pinned); err != nil {
		return err
	}
	if pinned != string(data) {
		return fmt.Errorf("fleet belongs to provider %s, requested %q", pinned, name)
	}
	return tx.Commit()
}
