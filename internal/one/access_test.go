package one

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"metalfleet/provider"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func testPublicKey(t *testing.T) string {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

type accessBackend struct {
	DemoBackend
	applied map[string][]string
	fail    bool
}

func (b *accessBackend) SyncKeys(_ context.Context, v provider.Machine, keys []string) error {
	if b.fail {
		return errors.New("guest agent unavailable")
	}
	b.applied[v.Name] = append([]string{}, keys...)
	return nil
}
func TestFleetAccessRegistrationRevocationAndRetry(t *testing.T) {
	e, _, _ := fixture(t)
	b := &accessBackend{DemoBackend: e.Backend.(DemoBackend), applied: map[string][]string{}}
	e.Backend = b
	ctx := context.Background()
	// Keyless creation works; SSH remains closed until a device is approved.
	if _, err := e.Submit(ctx, "create", "alpha", VM{Resources: Resources{CPU: 1, Memory: 1024, Disk: 10}}); err != nil {
		t.Fatal(err)
	}
	e.drain(ctx)
	var v VM
	e.Store.Get("vm", "alpha", &v)
	e.accessStatus(&v)
	if v.AccessStatus != "not_configured" || len(b.applied["alpha"]) != 0 {
		t.Fatal(v)
	}
	k, err := e.AddKey(Key{Name: "laptop", PublicKey: testPublicKey(t)})
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := e.AddKey(Key{Name: "same device", PublicKey: k.PublicKey})
	if err != nil || duplicate.ID != k.ID || !strings.HasPrefix(k.Fingerprint, "SHA256:") {
		t.Fatal(duplicate, err)
	}
	e.syncAccess(ctx)
	if !reflect.DeepEqual(b.applied["alpha"], []string{k.PublicKey}) {
		t.Fatal(b.applied)
	}
	// All approved keys are inherited, not just the first one.
	second, _ := e.AddKey(Key{Name: "desktop", PublicKey: testPublicKey(t)})
	e.syncAccess(ctx)
	if len(b.applied["alpha"]) != 2 {
		t.Fatal(b.applied)
	}
	b.fail = true
	if err = e.DeleteKey(k.ID); err != nil {
		t.Fatal(err)
	}
	e.syncAccess(ctx)
	e.Store.Get("vm", "alpha", &v)
	e.accessStatus(&v)
	if v.AccessStatus != "error" || !strings.Contains(v.AccessError, "guest agent unavailable") {
		t.Fatal(v)
	}
	b.fail = false
	e.syncAccess(ctx)
	if !reflect.DeepEqual(b.applied["alpha"], []string{second.PublicKey}) {
		t.Fatal("revoked key retained", b.applied)
	}
	// Revocations stay pending while stopped and are applied before start completes.
	e.Submit(ctx, "stop", "alpha", VM{})
	e.drain(ctx)
	e.DeleteKey(second.ID)
	e.syncAccess(ctx)
	e.Store.Get("vm", "alpha", &v)
	e.accessStatus(&v)
	if v.AccessStatus != "pending" {
		t.Fatal(v)
	}
	e.Submit(ctx, "start", "alpha", VM{})
	e.drain(ctx)
	if len(b.applied["alpha"]) != 0 {
		t.Fatal("last revoked key retained")
	}
}
func TestLegacyKeysMigrateOnlyOnce(t *testing.T) {
	e, _, _ := fixture(t)
	key := testPublicKey(t)
	e.Store.Put("vm", "legacy", VM{Name: "legacy", State: "running", PublicKey: key})
	e.recover(context.Background())
	keys, _ := records[Key](e.Store, "key")
	if len(keys) != 1 {
		t.Fatal(keys)
	}
	e.DeleteKey(keys[0].ID)
	e.recover(context.Background())
	keys, _ = records[Key](e.Store, "key")
	if len(keys) != 0 {
		t.Fatal("revoked legacy key resurrected")
	}
}
func TestCLIKeyApprovalGenerationAndDeduplication(t *testing.T) {
	e, s, token := fixture(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.Host = e.Config.Listen; s.ServeHTTP(w, r) }))
	defer srv.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	a := APIClient{Profile: Profile{Endpoint: srv.URL, Token: token}}
	// Declining must neither create local secrets nor authorize a device.
	var output bytes.Buffer
	if _, err := installIdentity(a.Profile.Endpoint, "", false, strings.NewReader("n\n"), &output); err == nil {
		t.Fatal("decline accepted")
	}
	if _, err := os.Stat(filepath.Join(home, ".ssh")); !os.IsNotExist(err) {
		t.Fatal("decline wrote local keys")
	}
	keys, _ := records[Key](e.Store, "key")
	if len(keys) != 0 {
		t.Fatal(keys)
	}
	approved, err := installIdentity(a.Profile.Endpoint, "", false, strings.NewReader("y\n"), &output)
	identity := approved.Path
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "SHA256:") {
		t.Fatal("fingerprint not shown")
	}
	raw, err := os.ReadFile(identity)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ssh.ParsePrivateKey(raw); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(identity)
	if info.Mode().Perm() != 0600 {
		t.Fatal(info.Mode())
	}
	if _, err = e.AddKey(Key{PublicKey: approved.Public}); err != nil {
		t.Fatal(err)
	}
	// Already registered means no repeat prompt and no duplicate key.
	again, err := approvedIdentity(context.Background(), a, "")
	keys, _ = records[Key](e.Store, "key")
	if err != nil || again != identity || len(keys) != 1 {
		t.Fatal(again, err, keys)
	}
	// Bearer tokens cannot enroll a different public key.
	public := testPublicKey(t)
	path := filepath.Join(home, "external.pub")
	os.WriteFile(path, []byte(public), 0644)
	if _, err = approvedIdentity(context.Background(), a, path); err == nil {
		t.Fatal("unapproved identity accepted")
	}
	keys, _ = records[Key](e.Store, "key")
	if len(keys) != 1 {
		t.Fatal(keys)
	}
}

func TestGuestAccessFileReplacement(t *testing.T) {
	dir := t.TempDir()
	sshDir := filepath.Join(dir, "ssh")
	if err := os.MkdirAll(sshDir, 0755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(sshDir, "sshd_config")
	if err := os.WriteFile(cfg, []byte("PasswordAuthentication no\n"), 0600); err != nil {
		t.Fatal(err)
	}
	script := strings.NewReplacer("/etc/ssh", sshDir, "/usr/sbin/sshd -t", "true",
		"/usr/sbin/sshd -T", "printf 'authorizedkeysfile "+sshDir+"/one_authorized_keys\\n'",
		"systemctl reload ssh", "true").Replace(syncKeysScript)
	key := testPublicKey(t)
	for _, desired := range []string{key + "\n", "\n"} {
		cmd := exec.Command("sh", "-c", script)
		cmd.Stdin = strings.NewReader(desired)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		actual, err := os.ReadFile(filepath.Join(sshDir, "one_authorized_keys"))
		if err != nil || string(actual) != desired {
			t.Fatal(string(actual), err)
		}
	}
	raw, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, directive := range []string{"Include " + sshDir + "/sshd_config.d/00-one-*.conf", "UsePAM yes", "Subsystem sftp internal-sftp", "PasswordAuthentication no"} {
		if strings.Count(string(raw), directive) != 1 {
			t.Fatalf("unexpected sshd config after repeated key sync: %s", raw)
		}
	}
	config, err := os.ReadFile(filepath.Join(sshDir, "sshd_config.d", "00-one-access.conf"))
	if err != nil || !strings.Contains(string(config), "Match User fleet") || strings.Contains(string(config), ".ssh/authorized_keys") {
		t.Fatal(string(config), err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(sshDir, "one_authorized_keys.*"))
	if len(leftovers) != 0 {
		t.Fatal(leftovers)
	}
}

func TestIncusKeySyncUsesRawStdin(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
set -eu
case "$*" in
 *'config get alpha user.one.id') echo vm-alpha; exit 0;;
 *'config device list alpha') echo fleet-ssh; exit 0;;
 *'config device remove alpha fleet-ssh') touch "$ONE_ACCESS_TEST/closed"; exit 0;;
 *'config device add alpha fleet-ssh proxy nat=true listen=tcp:203.0.113.1:2201 connect=tcp:10.42.0.101:22')
    test -f "$ONE_ACCESS_TEST/closed" && test -s "$ONE_ACCESS_TEST/stdin"; exit;;
esac
printf '%s\n' "$@" > "$ONE_ACCESS_TEST/args"
cat > "$ONE_ACCESS_TEST/stdin"
`
	if err := os.WriteFile(filepath.Join(dir, "incus"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("ONE_ACCESS_TEST", dir)
	key := testPublicKey(t)
	b := &Incus{}
	if err := b.SyncKeys(context.Background(), provider.Machine{ID: "vm-alpha", Name: "alpha", Network: provider.Network{IP: "10.42.0.101", SSHHost: "203.0.113.1", SSHPort: 2201}}, []string{key}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "stdin"))
	if string(raw) != key+"\n" {
		t.Fatal("keys were not sent as raw stdin", string(raw))
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	if !strings.Contains(string(args), "exec\nalpha\n--mode\nnon-interactive\n--\nsh\n-c\n") {
		t.Fatal(string(args))
	}
	if err := b.SyncKeys(context.Background(), provider.Machine{ID: "vm-alpha", Name: "alpha", Network: provider.Network{IP: "10.42.0.101", SSHHost: "203.0.113.1", SSHPort: 2201}}, []string{"invalid"}); err == nil {
		t.Fatal("invalid key reached guest")
	}
}

func TestFleetKeyRestrictionsAreNotDiscarded(t *testing.T) {
	k := testPublicKey(t)
	for _, input := range []string{"restrict " + k, "unrelated line\n" + k} {
		if _, err := normalizeKey(input); err == nil {
			t.Fatal("expected an invalid fleet key")
		}
	}
	if got, err := normalizeKey(k + " laptop\n"); err != nil || got != k {
		t.Fatal(err)
	}
}
