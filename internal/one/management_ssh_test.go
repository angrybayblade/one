package one

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

func TestManagementAddress(t *testing.T) {
	for _, addr := range []string{"", "127.0.0.1:2200", "10.8.0.3:22"} {
		if err := (Config{ManagementSSH: addr}).validateManagement(); err != nil {
			t.Error(err)
		}
	}
	for _, addr := range []string{"0.0.0.0:22", "1.1.1.1:22", "10.8.0.3:443", "localhost:22", "10.0.0.1:0"} {
		if (Config{ManagementSSH: addr}).validateManagement() == nil {
			t.Error(addr)
		}
	}
	var opts InstallOptions
	file := filepath.Join(t.TempDir(), "fleet.json")
	if err := os.WriteFile(file, []byte(`{"management_ssh":"10.8.0.3:2222"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := opts.loadDefaults(file); err != nil || opts.ManagementSSH != "10.8.0.3:2222" {
		t.Fatal(err)
	}
}

// Use the actual workstation client, including OpenSSH's unsigned probe,
// PTY request, command exit status and pinned known_hosts verification.
func TestManagementOpenSSH(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("OpenSSH client required")
	}
	e, s, token := fixture(t)
	owner := ownerCookie(t, s)
	dir := t.TempDir()
	signer, err := managementSigner(dir)
	if err != nil {
		t.Fatal(err)
	}
	again, err := managementSigner(dir)
	if err != nil || !bytes.Equal(signer.PublicKey().Marshal(), again.PublicKey().Marshal()) {
		t.Fatal("host key changed")
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	var wg sync.WaitGroup
	wg.Go(func() { s.serveManagement(ctx, l, signer) })
	wg.Go(func() { e.Run(ctx) })
	defer func() { cancel(); wg.Wait() }()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "test")
	if err != nil {
		t.Fatal(err)
	}
	clientKey, _ := ssh.NewPublicKey(pub)
	fp := ssh.FingerprintSHA256(clientKey)
	key := filepath.Join(dir, "key")
	known := filepath.Join(dir, "known_hosts")
	if err = os.WriteFile(key, pem.EncodeToMemory(block), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(known, []byte("[127.0.0.1]:"+port+" "+string(ssh.MarshalAuthorizedKey(signer.PublicKey()))), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := func(command string) *exec.Cmd {
		args := []string{"-F", "/dev/null", "-o", "IdentityAgent=none", "-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + known, "-i", key, "-p", port}
		if command == "" {
			args = append(args, "-tt", "127.0.0.1")
		} else {
			args = append(args, "127.0.0.1", command)
		}
		return exec.CommandContext(ctx, "ssh", args...)
	}
	run := func(command, expect string, success bool) {
		t.Helper()
		output, err := cmd(command).CombinedOutput()
		if (err == nil) != success || !strings.Contains(string(output), expect) {
			t.Fatalf("%s: %v %s", command, err, output)
		}
	}
	if _, err = e.AddKey(Key{Name: "guest only", PublicKey: string(ssh.MarshalAuthorizedKey(clientKey))}); err != nil {
		t.Fatal(err)
	}
	run("ls", "approve this key", false)
	if events, _ := records[sshEvent](e.Store, "ssh-event"); len(events) != 0 {
		t.Fatal("unapproved connection persisted")
	}
	shell := cmd("")
	in, _ := shell.StdinPipe()
	out, _ := shell.StdoutPipe()
	shell.Stderr = os.Stderr
	if err := shell.Start(); err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	r := bufio.NewReader(out)
	read := func() string {
		t.Helper()
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(line, err)
		}
		return strings.TrimSpace(line)
	}
	if !strings.Contains(read(), "/device/") || !strings.Contains(read(), fp) {
		t.Fatal("missing approval information")
	}
	code := strings.TrimSpace(strings.TrimPrefix(read(), "Code"))
	body := map[string]any{"user_code": code, "approve": true, "management": true}
	approve := func(status int) {
		t.Helper()
		w := req(s, "POST", "/api/v1/device/approve", e.Config.Listen, "", body, owner)
		if w.Code != status {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	w := req(s, "POST", "/api/v1/device/request", e.Config.Listen, "", map[string]string{"user_code": code}, owner)
	if w.Code != 200 || !strings.Contains(w.Body.String(), fp) || !strings.Contains(w.Body.String(), `"management":true`) {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = req(s, "POST", "/api/v1/device/approve", e.Config.Listen, token, body); w.Code != 403 {
		t.Fatal("API token approved SSH")
	}
	delete(body, "management")
	approve(410)
	body["management"] = true
	approve(200)
	approve(410)
	// Edit a draft using Command-Backspace and Option-Backspace through
	// the real OpenSSH PTY. Only the resulting ls should be submitted.
	io.WriteString(in, "bad draft\x1b[127;9uls wrong\x1b\x7f\r")
	for i := 0; i < 6; i++ {
		if strings.Contains(read(), "VCPU") {
			break
		}
		if i == 5 {
			t.Fatal("no interactive inventory")
		}
	}
	w = req(s, "GET", "/api/v1/ssh/sessions", e.Config.Listen, "", nil, owner)
	var inventory struct {
		Sessions []sshSession `json:"sessions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &inventory); err != nil || len(inventory.Sessions) != 1 || !inventory.Sessions[0].Management || inventory.Sessions[0].Credential != "mgmt_"+digest(fp) {
		t.Fatalf("management inventory: %s", w.Body)
	}
	// A client with an unrelated identity first still reaches the approved
	// key, including in batch mode without keyboard-interactive enrollment.
	_, other, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	extra, err := ssh.MarshalPrivateKey(other, "unapproved")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key+"2", pem.EncodeToMemory(extra), 0600); err != nil {
		t.Fatal(err)
	}
	multi := cmd("ls")
	multi.Args = append([]string{"ssh", "-o", "BatchMode=yes", "-i", key + "2"}, multi.Args[1:]...)
	if out, err := multi.CombinedOutput(); err != nil || !bytes.Contains(out, []byte("VCPU")) {
		t.Fatalf("second key: %s %v", out, err)
	}
	run("up test", "create test succeeded", true)
	run("up test", "already running", true)
	run("ls", "test", true)
	run("status", "CPU", true)
	run("stop test", "stop test succeeded", true)
	run("resize test --cpu 2", "resize test succeeded", true)
	run("info test", "2 vCPU", true)
	run("start test", "start test succeeded", true)
	run("restart test", "restart test succeeded", true)
	run("ls; whoami", "unknown command", false)
	run("serve --demo", "unknown command", false)
	run("up nope --host localhost", "invalid sizing options", false)
	run("delete test", "--yes", false)
	run("delete test --yes", "delete test succeeded", true)
	if w = req(s, "DELETE", "/api/v1/tokens/mgmt_"+digest(fp), e.Config.Listen, "", nil, owner); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if err := shell.Wait(); err == nil || ctx.Err() != nil {
		t.Fatal("revocation did not close live session", err, ctx.Err())
	}
	run("ls", "approve this key", false)
}

func TestManagementRetry(t *testing.T) {
	e, s, _ := fixture(t)
	owner := ownerCookie(t, s)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type attempt struct {
		cancel context.CancelFunc
		done   chan error
		code   string
	}
	connect := func() attempt {
		t.Helper()
		session, stop := context.WithCancel(ctx)
		r, w := io.Pipe()
		defer r.Close()
		done := make(chan error, 1)
		go func() {
			defer w.Close()
			_, err := s.authorizeManagement(session, w, "SHA256:retry", "127.0.0.1", true, func() {})
			done <- err
		}()
		var buf [512]byte
		n, err := r.Read(buf[:])
		if err != nil || !strings.Contains(string(buf[:n]), "Waiting for browser approval") {
			stop()
			t.Fatal("missing prompt", err)
		}
		return attempt{stop, done, managementCode(t, string(buf[:n]))}
	}
	first := connect()
	s.mu.Lock()
	expires := s.management[first.code].Expires
	s.mu.Unlock()
	if _, err := s.authorizeManagement(ctx, io.Discard, "SHA256:retry", "127.0.0.2", true, func() {}); err == nil || !strings.Contains(err.Error(), "another address") {
		t.Fatal("retry from another IP", err)
	}
	second, third := connect(), connect()
	first.cancel()
	if err := <-first.done; err != context.Canceled {
		t.Fatal(err)
	}
	s.mu.Lock()
	pending := s.management[first.code]
	s.mu.Unlock()
	if first.code != second.code || first.code != third.code || pending == nil || pending.Expires != expires {
		t.Fatal("retry changed the code or extended its lifetime")
	}
	body := map[string]any{"user_code": first.code, "management": true, "approve": true}
	if response := req(s, "POST", "/api/v1/device/approve", e.Config.Listen, "", body, owner); response.Code != 200 {
		t.Fatal(response.Body)
	}
	for _, a := range []attempt{second, third} {
		if err := <-a.done; err != nil {
			t.Fatal(err)
		}
		a.cancel()
	}
	if len(s.management) != 0 {
		t.Fatal("request survived the last session")
	}
}

func managementCode(t *testing.T, prompt string) string {
	t.Helper()
	for line := range strings.Lines(prompt) {
		if code, ok := strings.CutPrefix(line, "Code "); ok {
			return strings.TrimSpace(code)
		}
	}
	t.Fatal("missing approval code")
	return ""
}

func TestManagementDenied(t *testing.T) {
	e, s, _ := fixture(t)
	for _, deny := range []bool{true, false} {
		ctx, cancel := context.WithCancel(t.Context())
		r, w := io.Pipe()
		done := make(chan error, 1)
		go func() {
			_, err := s.authorizeManagement(ctx, w, "SHA256:test", "127.0.0.1", true, func() {})
			done <- err
		}()
		var text [512]byte
		n, err := r.Read(text[:])
		if err != nil {
			t.Fatal(err)
		}
		code := managementCode(t, string(text[:n]))
		if deny {
			body := map[string]any{"user_code": code, "management": true, "approve": false}
			if response := req(s, "POST", "/api/v1/device/approve", e.Config.Listen, "", body, ownerCookie(t, s)); response.Code != 200 {
				t.Fatal(response.Body)
			}
		} else {
			cancel()
		}
		if err = <-done; err == nil {
			t.Fatal("denied request granted")
		}
		cancel()
		if len(s.management) != 0 {
			t.Fatal(fmt.Sprint(s.management))
		}
	}
}

func TestManagementAdmissionAndDrain(t *testing.T) {
	e, s, _ := fixture(t)
	e.Config.DataDir = t.TempDir()
	owner := ownerCookie(t, s)
	signer, err := managementSigner(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := s.managementConfig(signer)
	if _, err := cfg.KeyboardInteractiveCallback(nil, nil); err == nil {
		t.Fatal("unsigned enrollment")
	}
	for i := 0; i < 32; i++ {
		fp := fmt.Sprintf("fp-%d", i)
		if _, _, err := s.pendingManagement("mgmt_"+digest(fp), fp, fmt.Sprintf("10.0.0.%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.pendingManagement("other", "other", "10.0.0.53"); err == nil {
		t.Fatal("unbounded waiters")
	}
	_, g := newCredential(managementKind, "approved", "", time.Hour, "")
	g.ID = "mgmt_" + digest(g.Name)
	if err := e.Store.Put("credential", g.ID, g); err != nil {
		t.Fatal(err)
	}
	grant, err := s.authorizeManagement(t.Context(), io.Discard, g.Name, "10.0.0.1", false, func() {})
	if err != nil {
		t.Fatal("pending requests blocked authorized login", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finish, err := s.startManagement(grant, cancel)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(e.Config.DataDir, "update.work"), os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
		t.Fatal("session failed to block update", err)
	}
	var sid string
	for id := range s.ssh.managers {
		sid = id
	}
	if w := req(s, "DELETE", "/api/v1/ssh/sessions/"+sid, e.Config.Listen, "", nil, owner); w.Code != 200 || ctx.Err() == nil {
		t.Fatal(w.Code, w.Body)
	}
	finish()
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if done, err := s.startManagement(grant, cancel); err == nil {
		done()
		t.Fatal("session started under exclusive lock")
	}
}

func TestManagementExpiry(t *testing.T) {
	e, s, _ := fixture(t)
	_, g := newCredential(managementKind, "expires", "", 200*time.Millisecond, "")
	if err := e.Store.Put("credential", g.ID, g); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finish, err := s.startManagement(g, cancel)
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	select {
	case <-ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("expiry did not cancel session")
	}
}

func TestManagementAuditRetention(t *testing.T) {
	e, s, _ := fixture(t)
	if _, err := e.Store.db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<2000)
	INSERT INTO records SELECT 'ssh-event','event_'||i,json_object('machine','test','event','connected','time',strftime('%Y-%m-%dT%H:%M:%SZ','now')) FROM n`); err != nil {
		t.Fatal(err)
	}
	s.auditSSH("connected", "management", "mgmt_test")
	events, err := records[sshEvent](e.Store, "ssh-event")
	if err != nil || len(events) != 2000 || events[1999].Machine != "management" {
		t.Fatal(len(events), err)
	}
	if err := e.Store.Put("ssh-event", "old", sshEvent{Time: time.Now().AddDate(-1, 0, 0)}); err != nil {
		t.Fatal(err)
	}
	s.ssh.auditSweep.Store(0)
	s.cleanAudit()
	if err := e.Store.Get("ssh-event", "old", &sshEvent{}); err == nil {
		t.Fatal("expired event retained")
	}
}
