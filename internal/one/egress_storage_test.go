package one

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Use the schema from the plaintext release, including a revoked credential
// whose value survives only in free space. Keep its WAL connection open.
func TestEgressStorageUpgradeAndRecovery(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "one.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err := old.Exec(`PRAGMA journal_mode=WAL; PRAGMA secure_delete=OFF;
		CREATE TABLE records (kind TEXT NOT NULL, id TEXT NOT NULL, data TEXT NOT NULL, PRIMARY KEY(kind,id));`); err != nil {
		t.Fatal(err)
	}
	seed := func(kind, id string, record any) {
		t.Helper()
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := old.Exec("INSERT INTO records VALUES(?,?,?)", kind, id, string(data)); err != nil {
			t.Fatal(err)
		}
	}
	vm := VM{ID: "vm_test", Name: "dev", IP: "192.0.2.10", State: "running", Desired: "running"}
	seed("vm", vm.Name, vm)
	const shared = "legacy-shared-canary"
	const inline = "legacy-inline-canary"
	const retired = "legacy-deleted-canary"
	sh := sharedCredential{ID: "shared_test", Name: "github", Host: "api.example.com", Header: "Authorization", GuestEnv: "GITHUB_TOKEN"}
	seed("egress-credential", sh.Name, map[string]string{"id": sh.ID, "host": sh.Host, "header": sh.Header, "guest_env": sh.GuestEnv, "secret": shared})
	seed("egress-credential", "retired", map[string]string{"secret": retired})
	if _, err := old.Exec("DELETE FROM records WHERE id='retired'"); err != nil {
		t.Fatal(err)
	}
	grant := egressGrant{MachineID: vm.ID}
	grant.Host, grant.Header, grant.Credential = sh.Host, sh.Header, sh.Name
	grant.Placeholder = "legacy-machine-placeholder"
	if err := grant.issueCertificate(); err != nil {
		t.Fatal(err)
	}
	grantID := vm.ID + "/" + sh.Host
	seed("egress", grantID, grant)
	other := grant
	other.Host, other.Credential, other.Secret = "private.example.com", "", inline
	seed("egress", vm.ID+"/"+other.Host, other)

	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, ext := range []string{"", "-wal"} {
		data, err := os.ReadFile(path + ext)
		if err != nil {
			t.Fatal(err)
		}
		for _, canary := range []string{shared, inline, retired, grant.Placeholder, "BEGIN EC PRIVATE KEY"} {
			if bytes.Contains(data, []byte(canary)) {
				t.Fatalf("legacy plaintext in SQLite %q", ext)
			}
		}
	}
	got, err := s.grantForUpdate(grantID)
	if err != nil || got.Placeholder != grant.Placeholder || got.CA != grant.CA || got.Key != grant.Key {
		t.Fatal("guest enrollment did not survive migration", err)
	}
	gateway := egressGateway{store: s}
	for host, want := range map[string]string{sh.Host: shared, other.Host: inline} {
		credential, err := gateway.lookup(vm.IP+":80", host)
		if err != nil {
			t.Fatal(err)
		}
		if v, err := s.keys.Unseal(credential.SealedSecret, credential.secretScope.field("secret")); err != nil || v != want {
			t.Fatal("migrated upstream unavailable")
		}
	}
	entries, err := s.sharedCredentials(sh.Name)
	if err != nil || len(entries) != 1 || entries[0].GuestEnv != "GITHUB_TOKEN" || len(entries[0].Machines) != 1 {
		t.Fatal("registry changed during migration")
	}
	if _, err := s.db.Exec(`UPDATE records SET data=json_set(data,'$.secret','plaintext') WHERE kind='egress-credential'`); err == nil {
		t.Fatal("legacy writer could persist plaintext")
	}
	if err := s.Put("egress", "test", map[string]string{"key": "plaintext"}); err == nil {
		t.Fatal("new plaintext row accepted")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopening the DB alone must fail without generating a replacement key.
	keyPath := filepath.Join(dir+".keys", "egress.key")
	key, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if store, err := OpenStore(dir); err == nil {
		store.Close()
		t.Fatal("missing fleet key accepted")
	}
	if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
		t.Fatal("missing key was replaced")
	}
	if err := os.WriteFile(keyPath, make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	if store, err := OpenStore(dir); err == nil {
		store.Close()
		t.Fatal("wrong fleet key accepted")
	}
	if err := os.WriteFile(keyPath, key, 0600); err != nil {
		t.Fatal(err)
	}
	s2, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if row, err := s2.grantForUpdate(grantID); err != nil || row.Placeholder != grant.Placeholder {
		t.Fatal("restored fleet could not open its existing enrollment")
	}
}

func TestExternalEgressKeyAndAuthenticatedFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), "mounted-key")
	t.Setenv("ONE_EGRESS_KEY_FILE", path)
	if s, err := OpenStore(dir); err == nil {
		s.Close()
		t.Fatal("missing mounted key accepted")
	}
	key := make([]byte, 32)
	rand.Read(key)
	if err := os.WriteFile(path, key, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if s, err := OpenStore(dir); err == nil {
		s.Close()
		t.Fatal("world readable key accepted")
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	scope := sharedScope("reader", "id1", "api.example.com", "Authorization")
	sealed := s.keys.Seal("same", scope.field("secret"))
	if sealed == s.keys.Seal("same", scope.field("secret")) {
		t.Fatal("encryption reused a nonce")
	}
	for _, altered := range []egressScope{sharedScope("reader", "id2", scope.host, scope.header), sharedScope("reader", "id1", "other.example.com", scope.header), sharedScope("reader", "id1", scope.host, "X-Api-Key"), grantScope("id1", scope.host, scope.header, "reader")} {
		if _, err := s.keys.Unseal(sealed, altered.field("secret")); err == nil {
			t.Fatal("ciphertext accepted in another context")
		}
	}
	if _, err := s.keys.Unseal(sealed, scope.field("key")); err == nil {
		t.Fatal("ciphertext accepted for another purpose")
	}
	if _, err := s.keys.Unseal(sealed[:len(sealed)-4], scope.field("secret")); err == nil {
		t.Fatal("damaged ciphertext accepted")
	}
}

func TestPartialEgressMigrationRollsBack(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "one.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE records (kind TEXT NOT NULL,id TEXT NOT NULL,data TEXT NOT NULL,PRIMARY KEY(kind,id));
		INSERT INTO records VALUES('egress-credential','valid','{"id":"shared_1","host":"api.example.com","header":"Authorization","secret":"fixture-keep"}');
		INSERT INTO records VALUES('egress','incomplete','{}');`); err != nil {
		t.Fatal(err)
	}
	if s, err := OpenStore(dir); err == nil {
		s.Close()
		t.Fatal("incomplete migration accepted")
	}
	var original string
	if err := db.QueryRow(`SELECT json_extract(data,'$.secret') FROM records WHERE id='valid'`).Scan(&original); err != nil || original != "fixture-keep" {
		t.Fatal("partial migration changed the original credential")
	}
	if _, err := db.Exec("DELETE FROM records WHERE id='incomplete'"); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// Simulate interruption after the encrypted rows commit, before compaction completes.
	if _, err := db.Exec(`UPDATE records SET data=json_set(data,'$.cleanup',json('true')) WHERE id='egress-storage-v1'`); err != nil {
		t.Fatal(err)
	}
	s, err = OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var marker storageMarker
	if err := s.Get("settings", "egress-storage-v1", &marker); err != nil || marker.Cleanup {
		t.Fatal("cleanup did not resume after restart")
	}
}
