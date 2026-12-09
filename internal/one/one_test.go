package one

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"metalfleet/provider"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func fixture(t *testing.T) (*Engine, *Server, string) {
	t.Helper()
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	c := Config{Demo: true, Domain: "example.com", PublicIP: "203.0.113.10", Listen: "127.0.0.1:7080", Reserve: Resources{CPU: 1, Memory: 2048, Disk: 10}}
	e := NewEngine(c, s, DemoBackend{store: s, publicIP: c.PublicIP})
	server := NewServer(e)
	_, token, err := server.Bootstrap()
	if err != nil {
		t.Fatal(err)
	}
	return e, server, token
}

func TestRestoreOwnerOnlyDatabasePermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "one.db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, file := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(file)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("expected private SQLite storage: %s (%v)", filepath.Base(file), err)
		}
	}
}

func TestManagementClientRequiresDirectResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/login" {
			t.Error("unexpected second request")
		}
		w.Header().Set("Location", "/moved")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	c := APIClient{Profile: Profile{Endpoint: server.URL}}
	if err := c.Call(context.Background(), "POST", "/login", map[string]string{}, nil); err == nil {
		t.Fatal("management API accepted a redirect")
	}
}

func TestActionRejectsStaleMachineIdentity(t *testing.T) {
	e, s, owner := fixture(t)
	vm := createVM(t, e, "managed")
	r := httptest.NewRequest("POST", "/api/v1/vms/managed/delete", strings.NewReader("{}"))
	r.Host = e.Config.Listen
	r.Header.Set("Authorization", "Bearer "+owner)
	r.Header.Set("If-Match", "previous-identity")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusConflict || e.Store.Get("vm", vm.Name, &vm) != nil || vm.Desired != "running" {
		t.Fatal("stale action changed the current machine")
	}
}
func req(s *Server, method, path, host, token string, in any, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	var b bytes.Buffer
	if in != nil {
		json.NewEncoder(&b).Encode(in)
	}
	r := httptest.NewRequest(method, "http://"+host+path, &b)
	r.Host = host
	r.Header.Set("Origin", "http://"+host)
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}
func createVM(t *testing.T, e *Engine, name string) VM {
	t.Helper()
	op, err := e.Submit(context.Background(), "create", name, VM{Resources: Resources{CPU: 1, Memory: 1024, Disk: 10}})
	if err != nil {
		t.Fatal(err)
	}
	e.drain(context.Background())
	if err = e.Store.Get("operation", op.ID, &op); err != nil || op.Status != "succeeded" {
		t.Fatalf("operation: %+v %v", op, err)
	}
	var v VM
	if err = e.Store.Get("vm", name, &v); err != nil {
		t.Fatal(err)
	}
	return v
}
func TestDurableLifecycleAdmissionAndResize(t *testing.T) {
	e, _, _ := fixture(t)
	a := createVM(t, e, "alpha")
	b := createVM(t, e, "beta")
	if a.SSHPort == b.SSHPort || a.IP == b.IP {
		t.Fatal("allocation collision")
	}
	if _, err := e.Submit(context.Background(), "resize", "alpha", VM{Resources: Resources{CPU: 2, Memory: 2048, Disk: 20}}); err == nil {
		t.Fatal("live resize accepted")
	}
	if _, err := e.Submit(context.Background(), "create", "huge", VM{Resources: Resources{CPU: 16, Memory: 1024, Disk: 10}}); err == nil {
		t.Fatal("overcommit accepted")
	}
	op, err := e.Submit(context.Background(), "stop", "alpha", VM{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Submit(context.Background(), "delete", "alpha", VM{}); err == nil {
		t.Fatal("concurrent mutation accepted")
	}
	e.drain(context.Background())
	e.Store.Get("operation", op.ID, &op)
	if _, err = e.Submit(context.Background(), "resize", "alpha", VM{Resources: Resources{CPU: 2, Memory: 2048, Disk: 20}}); err != nil {
		t.Fatal(err)
	}
	e.drain(context.Background())
	if _, err = e.Submit(context.Background(), "resize", "alpha", VM{Resources: Resources{CPU: 2, Memory: 2048, Disk: 10}}); err == nil {
		t.Fatal("disk shrink accepted")
	}
	e.Store.Get("vm", "alpha", &a)
	if a.Resources.Disk != 20 || a.SSHPort != 2201 {
		t.Fatalf("resize: %+v", a)
	}
	if _, err = e.Submit(context.Background(), "delete", "alpha", VM{}); err != nil {
		t.Fatal(err)
	}
	e.drain(context.Background())
	c := createVM(t, e, "gamma")
	if c.SSHPort != 2201 {
		t.Fatal("port not released")
	}
}
func TestCrashRecoveryAndStoreReopen(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Demo: true, PublicIP: "203.0.113.10"}
	e := NewEngine(c, s, DemoBackend{store: s, publicIP: c.PublicIP})
	op, err := e.Submit(context.Background(), "create", "recover", VM{Resources: Resources{CPU: 1, Memory: 1024, Disk: 10}})
	if err != nil {
		t.Fatal(err)
	}
	op.Status = "running"
	s.Put("operation", op.ID, op)
	s.Close()
	s, err = OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e = NewEngine(c, s, DemoBackend{store: s, publicIP: c.PublicIP})
	e.recover(context.Background())
	e.drain(context.Background())
	s.Get("operation", op.ID, &op)
	var v VM
	s.Get("vm", "recover", &v)
	if op.Status != "succeeded" || v.State != "running" {
		t.Fatalf("recovery: %+v %+v", op, v)
	}
	all, _ := e.VMs()
	if len(all) != 1 {
		t.Fatal("duplicate VM")
	}
}
func TestAPIAuthOriginAndRevocation(t *testing.T) {
	e, s, token := fixture(t)
	host := e.Config.Listen
	if w := req(s, "GET", "/api/v1/vms", host, "", nil); w.Code != 401 {
		t.Fatal(w.Code)
	}
	w := req(s, "GET", "/api/v1/vms", host, token, nil)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	raw, _, err := s.issue("session", "test", "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: "one_session", Value: raw}
	r := httptest.NewRequest("POST", "http://"+host+"/api/v1/tokens", strings.NewReader(`{"name":"evil"}`))
	r.Host = host
	r.Header.Set("Origin", "https://evil.test")
	r.AddCookie(cookie)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross-origin request accepted")
	}
	w = req(s, "POST", "/api/v1/tokens", host, token, map[string]string{"name": "new"})
	var result map[string]string
	json.Unmarshal(w.Body.Bytes(), &result)
	if w.Code != 201 {
		t.Fatal(w.Body.String())
	}
	if w = req(s, "DELETE", "/api/v1/tokens/"+result["id"], host, token, nil); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if w = req(s, "GET", "/api/v1/vms", host, result["token"], nil); w.Code != 401 {
		t.Fatal("revoked token accepted")
	}
}
func TestSetupAndPrivateAppHandoff(t *testing.T) {
	e, s, _ := fixture(t)
	setup, _, err := s.Bootstrap()
	if err != nil {
		t.Fatal(err)
	}
	host := e.Config.Listen
	w := req(s, "POST", "/api/v1/setup", host, "", map[string]string{"token": setup, "password": "correct horse battery"})
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatal("session cookie missing")
	}
	if w = req(s, "POST", "/api/v1/setup", host, "", map[string]string{"token": setup, "password": "correct horse battery"}); w.Code != 409 {
		t.Fatal("setup reused")
	}
	createVM(t, e, "alpha")
	w = req(s, "GET", "/", "alpha.localhost:7080", "", nil)
	if w.Code != 303 {
		t.Fatal("private app was accessible")
	}
	w = req(s, "GET", "/api/v1/authorize?host=evil.test", host, "", nil, cookies...)
	if w.Code != 400 {
		t.Fatal("open redirect")
	}
	w = req(s, "GET", "/api/v1/authorize?host=alpha.localhost:7080", host, "", nil, cookies...)
	u, err := url.Parse(w.Header().Get("Location"))
	if err != nil || u.Host != "alpha.localhost:7080" {
		t.Fatal(w.Header())
	}
	w = req(s, "GET", u.RequestURI(), u.Host, "", nil)
	if w.Code != 303 {
		t.Fatal(w.Body.String())
	}
	appCookies := w.Result().Cookies()
	if len(appCookies) != 1 || appCookies[0].Domain != "" || appCookies[0].Name != "one_app" {
		t.Fatal("unsafe app cookie")
	}
	if w = req(s, "GET", u.RequestURI(), u.Host, "", nil); w.Code != 401 {
		t.Fatal("ticket replay accepted")
	}
	w = req(s, "GET", "/", "alpha.localhost:7080", "", nil, appCookies...)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	createVM(t, e, "beta")
	if w = req(s, "GET", "/", "beta.localhost:7080", "", nil, appCookies...); w.Code != 303 {
		t.Fatal("cross-host app session accepted")
	}
	req(s, "POST", "/api/v1/logout", host, "", map[string]any{}, cookies...)
	if w = req(s, "GET", "/", "alpha.localhost:7080", "", nil, appCookies...); w.Code != 303 {
		t.Fatal("logout did not revoke app sessions")
	}
}
func TestProxyStripsManagementCookiesAndSupportsPublicRoutes(t *testing.T) {
	e, s, _ := fixture(t)
	v := createVM(t, e, "alpha")
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Cookie"), devCookieName) || strings.Contains(r.Header.Get("Cookie"), "one_session") || strings.Contains(r.Header.Get("Cookie"), "one_app") {
			t.Error("management cookie leaked")
		}
		scheme := "https"
		if r.Host == "alpha.localhost:7080" {
			scheme = "http"
		}
		if r.Header.Get("X-Forwarded-Proto") != scheme {
			t.Error("wrong forwarded scheme")
		}
		fmt.Fprint(w, "hello guest")
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	fmt.Sscanf(u.Port(), "%d", &v.Port)
	v.IP = u.Hostname()
	v.Visibility = "public"
	e.Store.Put("vm", v.Name, v)
	e.Config.Demo = false
	e.Config.Listen = "127.0.0.1:7080"
	w := req(s, "GET", "/", "alpha.example.com", "", nil, &http.Cookie{Name: "one_session", Value: "secret"}, &http.Cookie{Name: "one_app", Value: "appsecret"})
	if w.Code != 200 || w.Body.String() != "hello guest" {
		t.Fatal(w.Body.String())
	}
	v.Visibility = "disabled"
	e.Store.Put("vm", v.Name, v)
	if w = req(s, "GET", "/", "alpha.example.com", "", nil); w.Code != 404 {
		t.Fatal("disabled route accessible")
	}
	if w = req(s, "GET", "/", "unknown.example.com", "", nil); w.Code != 404 {
		t.Fatal("unknown host routed")
	}
	e.Config.Provider, e.Config.Domain, e.Config.DevUI = "firecracker", "localhost", "http://127.0.0.1:3001"
	v.Visibility = "public"
	e.Store.Put("vm", v.Name, v)
	w = req(s, "GET", "/", "alpha.localhost:7080", "", nil, &http.Cookie{Name: devCookieName, Value: "secret"})
	if w.Code != 200 || w.Body.String() != "hello guest" {
		t.Fatal("local gateway did not proxy the real guest")
	}
}
func TestAPIKeyValidation(t *testing.T) {
	e, s, token := fixture(t)
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	k, _ := ssh.NewPublicKey(pub)
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
	w := req(s, "POST", "/api/v1/keys", e.Config.Listen, token, map[string]string{"name": "laptop", "public_key": key})
	if w.Code != 201 {
		t.Fatal(w.Body.String())
	}
	w = req(s, "POST", "/api/v1/keys", e.Config.Listen, token, map[string]string{"name": "bad", "public_key": key + "\n" + key})
	if w.Code != 400 {
		t.Fatal("multiple keys accepted")
	}
}
func TestCloudflareIdempotenceAndConflicts(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprint(conflict), func(t *testing.T) {
			var mu sync.Mutex
			records := []dnsRecord{}
			if conflict {
				records = append(records, dnsRecord{Type: "A", Name: "one.example.com", Content: "192.0.2.5"})
			}
			creates := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.Header.Get("Authorization") != "Bearer secret" {
					t.Error("missing authorization")
				}
				if r.URL.Path == "/zones" {
					respond(w, 200, map[string]any{"success": true, "result": []map[string]string{{"id": "zone1", "name": "example.com", "status": "active"}}})
					return
				}
				if r.Method == "GET" {
					out := []dnsRecord{}
					for _, record := range records {
						if record.Name == r.URL.Query().Get("name") {
							out = append(out, record)
						}
					}
					respond(w, 200, map[string]any{"success": true, "result": out})
					return
				}
				var record dnsRecord
				json.NewDecoder(r.Body).Decode(&record)
				if record.Proxied {
					t.Error("DNS was proxied")
				}
				records = append(records, record)
				creates++
				respond(w, 200, map[string]any{"success": true, "result": record})
			}))
			defer srv.Close()
			c := Cloudflare{Token: "secret", BaseURL: srv.URL}
			err := c.Ensure(context.Background(), "example.com", "203.0.113.10")
			if conflict {
				if err == nil || creates != 0 {
					t.Fatal("conflict overwritten")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = c.Ensure(context.Background(), "example.com", "203.0.113.10"); err != nil {
				t.Fatal(err)
			}
			if creates != 2 {
				t.Fatalf("expected two records total, got %d", creates)
			}
		})
	}
}
func TestTLSAllowlist(t *testing.T) {
	e, s, _ := fixture(t)
	createVM(t, e, "alpha")
	for host, want := range map[string]int{"one.example.com": 200, "alpha.example.com": 200, "other.example.com": 403, "alpha.example.com.evil.test": 403} {
		r := httptest.NewRequest("GET", "http://127.0.0.1/?domain="+host, nil)
		w := httptest.NewRecorder()
		s.TLSAllowed(w, r)
		if w.Code != want {
			t.Fatalf("%s: %d", host, w.Code)
		}
	}
}

type failBackend struct {
	DemoBackend
	err error
}

func (b failBackend) Apply(ctx context.Context, c provider.Change) (provider.Network, error) {
	// The runtime created the disk but guest boot failed.
	if _, err := b.DemoBackend.Apply(ctx, c); err != nil {
		return provider.Network{}, err
	}

	return provider.Network{}, b.err
}
func TestFailedBootCanBeRetried(t *testing.T) {
	e, _, _ := fixture(t)
	e.Backend = failBackend{DemoBackend: e.Backend.(DemoBackend), err: errors.New("boot failed")}
	op, err := e.Submit(context.Background(), "create", "alpha", VM{Resources: Resources{CPU: 1, Memory: 1024, Disk: 10}})
	if err != nil {
		t.Fatal(err)
	}
	e.drain(context.Background())
	e.Store.Get("operation", op.ID, &op)
	if op.Status != "failed" {
		t.Fatal(op)
	}
	var v VM
	e.Store.Get("vm", "alpha", &v)
	port := v.SSHPort
	e.Backend = DemoBackend{store: e.Store, publicIP: e.Config.PublicIP}
	if _, err = e.Submit(context.Background(), "start", "alpha", VM{}); err != nil {
		t.Fatal(err)
	}
	e.drain(context.Background())
	e.Store.Get("vm", "alpha", &v)
	if v.State != "running" || v.SSHPort != port || v.Error != "" {
		t.Fatal(v)
	}
}
func TestCLIIntegration(t *testing.T) {
	e, s, token := fixture(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.Host = e.Config.Listen; s.ServeHTTP(w, r) }))
	defer srv.Close()
	t.Setenv("ONE_PROFILE", t.TempDir()+"/profile.json")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ONE_TEST_LOGIN_TOKEN", token)
	if err := RunCLI(context.Background(), []string{"login", "--endpoint", srv.URL, "--token-env", "ONE_TEST_LOGIN_TOKEN", "--yes"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	profile, err := readProfile()
	if err != nil || profile.Identity == "" {
		t.Fatal(profile.Identity, err)
	}
	approved, _ := records[Key](e.Store, "key")
	if len(approved) != 1 {
		t.Fatal(approved)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	var out bytes.Buffer
	if err := RunCLI(ctx, []string{"up", "cli-box", "--cpu", "2", "--memory", "2GiB", "--disk", "20GiB", "--json"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "succeeded") {
		t.Fatal(out.String())
	}
	out.Reset()
	if err := RunCLI(ctx, []string{"list", "--json"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "cli-box") {
		t.Fatal(out.String())
	}
	if err := RunCLI(ctx, []string{"delete", "cli-box"}, io.Discard, io.Discard); err == nil {
		t.Fatal("unconfirmed deletion accepted")
	}
	for _, args := range [][]string{
		{"show", "cli-box", "--json"},
		{"stop", "cli-box"},
		{"resize", "cli-box", "--cpu", "3", "--memory", "3GiB", "--disk", "30GiB"},
		{"start", "cli-box"},
		{"restart", "cli-box"},
	} {
		if err := RunCLI(ctx, args, io.Discard, io.Discard); err != nil {
			t.Fatalf("one %v: %v", args, err)
		}
	}
	var resized VM
	if err := e.Store.Get("vm", "cli-box", &resized); err != nil || resized.Resources != (Resources{CPU: 3, Memory: 3072, Disk: 30}) || resized.State != "running" {
		t.Fatalf("unexpected resized machine: %+v, %v", resized, err)
	}
	out.Reset()
	if err := RunCLI(ctx, []string{"open", "cli-box", "--print"}, &out, io.Discard); err != nil || strings.TrimSpace(out.String()) != "http://cli-box.localhost:7080" {
		t.Fatalf("open: %s %v", out.String(), err)
	}
	if err := RunCLI(ctx, []string{"ssh", "cli-box"}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "demo") {
		t.Fatalf("demo ssh: %v", err)
	}
	for _, args := range [][]string{
		{"share", "cli-box", "--port", "8000"},
		{"share", "cli-box", "--visibility", "disabled"},
		{"up", "cli-box"},
	} {
		if err := RunCLI(ctx, args, io.Discard, io.Discard); err != nil {
			t.Fatalf("one %v: %v", args, err)
		}
	}
	if err := e.Store.Get("vm", "cli-box", &resized); err != nil || resized.Port != 8000 || resized.Visibility != "disabled" {
		t.Fatalf("route on repeated up: %+v, %v", resized, err)
	}
	if err := RunCLI(ctx, []string{"open", "cli-box", "--print"}, io.Discard, io.Discard); err == nil {
		t.Fatal("open accepted disabled route")
	}
	if err := RunCLI(ctx, []string{"delete", "cli-box", "--yes"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := RunCLI(ctx, []string{"create", "cli-fresh", "--cpu", "1"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}

}

// Exercise OpenSSH dispatch on the installed-host path without opening a
// network session. Forwarding options and the command belong to the same VM.
func TestCLIConnectsToSelectedGuest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/host":
			respond(w, 200, map[string]any{"demo": false, "public_ip": "203.0.113.10"})
		case "/api/v1/vms/alpha":
			respond(w, 200, VM{Name: "alpha", State: "running", SSHPort: 2207})
		case "/api/v1/vms/beta":
			respond(w, 200, VM{Name: "beta", State: "running", SSHHost: "203.0.113.21", SSHPort: 22})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	t.Setenv("ONE_PROFILE", filepath.Join(dir, "profile"))
	t.Setenv("ONE_ENDPOINT", "")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	identity := filepath.Join(dir, "test key")
	if err := os.WriteFile(identity, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := saveProfile(Profile{Endpoint: server.URL, Identity: identity}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ vm, port, target string }{
		{"alpha", "2207", "fleet@203.0.113.10"}, // older controller with a shared SSH host
		{"beta", "22", "fleet@203.0.113.21"},
	} {
		var out bytes.Buffer
		if err := RunCLI(t.Context(), []string{"ssh", tc.vm, "--", "-t", "hostname"}, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		want := strings.Join([]string{"-p", tc.port, "-i", identity, "-o", "IdentitiesOnly=yes", tc.target, "-t", "hostname", ""}, "\n")
		if out.String() != want {
			t.Fatalf("ssh arguments for %s: %q", tc.vm, out.String())
		}
	}
}

type inventoryBackend struct {
	DemoBackend
	inventory []provider.Instance
}

func (b inventoryBackend) Apply(_ context.Context, c provider.Change) (provider.Network, error) {
	return c.Network, nil
}
func (b inventoryBackend) Inventory(context.Context) ([]provider.Instance, error) {
	return b.inventory, nil
}
func (inventoryBackend) SyncKeys(context.Context, provider.Machine, []string) error {
	return nil
}
func TestReconcileImportsAndRestoresWithoutReplacingMissingDisks(t *testing.T) {
	e, _, _ := fixture(t)
	e.Config.Demo = false
	e.Backend = inventoryBackend{inventory: []provider.Instance{{Machine: provider.Machine{Name: "existing", Resources: Resources{CPU: 1, Memory: 1024, Disk: 10}, Network: provider.Network{SSHPort: 2207, SSHHost: "203.0.113.10", IP: "10.42.0.107"}}, State: "running"}}}
	e.reconcile(context.Background())
	var v VM
	if err := e.Store.Get("vm", "existing", &v); err != nil {
		t.Fatal(err)
	}
	if v.SSHPort != 2207 || v.Desired != "running" || v.Visibility != "private" {
		t.Fatal(v)
	}
	b := e.Backend.(inventoryBackend)
	b.inventory[0].State = "stopped"
	e.Backend = b
	e.reconcile(context.Background())
	ops, _ := records[Operation](e.Store, "operation")
	if len(ops) != 1 || ops[0].Action != "start" {
		t.Fatal("previously running VM not scheduled for restoration")
	}
	e.drain(context.Background())
	e.Backend = inventoryBackend{}
	e.reconcile(context.Background())
	e.Store.Get("vm", "existing", &v)
	if v.State != "missing" {
		t.Fatal(v)
	}
	e.drain(context.Background())
	ops, _ = records[Operation](e.Store, "operation")
	if len(ops) != 1 {
		t.Fatal("missing disk was recreated")
	}
}

func TestDevelopmentFrontendKeepsAPIAndOriginBoundaries(t *testing.T) {
	e, _, token := fixture(t)
	var forwarded int
	frontend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded++
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "next-development:"+r.URL.Path)
	}))
	defer frontend.Close()
	e.Config.DevUI = frontend.URL
	s := NewServer(e)
	w := req(s, "GET", "/_next/static/development.js", e.Config.Listen, "", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "next-development:") {
		t.Fatal(w.Body.String())
	}
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "unsafe-eval") {
		t.Fatal("dev tooling was blocked")
	}
	w = req(s, "GET", "/api/v1/vms", e.Config.Listen, token, nil)
	if w.Code != 200 || forwarded != 1 {
		t.Fatalf("API was forwarded to frontend: %d %d", w.Code, forwarded)
	}
	if strings.Contains(w.Header().Get("Content-Security-Policy"), "unsafe-eval") {
		t.Fatal("dev CSP leaked to API")
	}
	r := httptest.NewRequest("POST", "http://"+e.Config.Listen+"/api/v1/login", strings.NewReader(`{"password":"test"}`))
	r.Host = e.Config.Listen
	r.Header.Set("Origin", "https://other.example")
	w = httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 403 || forwarded != 1 {
		t.Fatal("dev mode bypassed API origin protection")
	}
}
func TestDevelopmentTargetIsExplicitAndLoopbackOnly(t *testing.T) {
	for _, tc := range []struct {
		target string
		demo   bool
		valid  bool
	}{{"http://127.0.0.1:3001", true, true}, {"http://127.0.0.1:3001", false, false}, {"http://example.com:3001", true, false}, {"https://127.0.0.1:3001", true, false}, {"http://user@127.0.0.1:3001", true, false}, {"http://127.0.0.1:7080", true, false}} {
		_, err := developmentTarget(Config{Demo: tc.demo, Listen: "127.0.0.1:7080", DevUI: tc.target})
		if (err == nil) != tc.valid {
			t.Fatalf("%s demo=%v: %v", tc.target, tc.demo, err)
		}
	}
}

func TestControllerStartupOwnership(t *testing.T) {
	dir := t.TempDir()
	release, err := holdController(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := holdController(t.Context(), dir); err == nil {
		other()
		t.Fatal("second controller acquired the same fleet")
	}
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put("settings", "test", true); err != nil {
		t.Fatal(err)
	}
	store.Close()
	release()
	release, err = holdController(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	release()

	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	fresh := t.TempDir()
	err = Serve(t.Context(), Config{Demo: true, Listen: occupied.Addr().String(), DataDir: fresh})
	if err == nil {
		t.Fatal("controller ignored occupied listener")
	}
	if _, err := os.Stat(filepath.Join(fresh, "one.db")); !os.IsNotExist(err) {
		t.Fatal("controller opened fleet before acquiring its listener", err)
	}
}

func TestOperationCommitRetryAndMissingRecord(t *testing.T) {
	e, _, _ := fixture(t)
	op, err := e.Submit(t.Context(), "create", "alpha", VM{Resources: Resources{CPU: 1, Memory: 1024, Disk: 10}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Store.db.Exec(`CREATE TRIGGER fail_finish BEFORE UPDATE ON records WHEN NEW.kind='operation' AND json_extract(NEW.data,'$.status')='succeeded' BEGIN SELECT RAISE(ABORT,'injected commit failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
	e.drain(t.Context())
	if err := e.Store.Get("operation", op.ID, &op); err != nil || op.Status != "running" {
		t.Fatal(op, err)
	}
	if _, err := e.Store.db.Exec("DROP TRIGGER fail_finish"); err != nil {
		t.Fatal(err)
	}
	missing := Operation{ID: "missing-op", VM: "absent", Status: "pending", Action: "start"}
	if err := e.Store.Put("operation", missing.ID, missing); err != nil {
		t.Fatal(err)
	}
	e.drain(t.Context())
	if err := e.Store.Get("operation", op.ID, &op); err != nil || op.Status != "succeeded" {
		t.Fatal(op, err)
	}
	if err := e.Store.Get("operation", missing.ID, &missing); err != nil || missing.Status != "failed" {
		t.Fatal(missing, err)
	}
	vms, err := e.VMs()
	if err != nil || len(vms) != 1 || vms[0].Name != "alpha" {
		t.Fatal(vms, err)
	}
}

func TestPrivateAppGrantsFollowVMIdentity(t *testing.T) {
	e, s, _ := fixture(t)
	vm := createVM(t, e, "alpha")
	host := e.Config.appURL(vm.Name).Host
	owner := ownerCookie(t, s)
	ticket := func() string {
		w := req(s, "GET", "/api/v1/authorize?host="+url.QueryEscape(host), e.Config.Listen, "", nil, owner)
		u, err := url.Parse(w.Header().Get("Location"))
		if w.Code != 303 || err != nil || u.Host != host {
			t.Fatal("ticket was not issued", w.Code)
		}
		return u.RequestURI()
	}
	app := req(s, "GET", ticket(), host, "", nil).Result().Cookies()
	pending := ticket()
	vm.ID = id("vm")
	if err := e.Store.Put("vm", vm.Name, vm); err != nil {
		t.Fatal(err)
	}
	if w := req(s, "GET", "/", host, "", nil, app...); w.Code != 303 {
		t.Fatal("retired session remained valid", w.Code)
	}
	if w := req(s, "GET", pending, host, "", nil); w.Code != 401 {
		t.Fatal("retired ticket remained valid", w.Code)
	}
	fresh := req(s, "GET", ticket(), host, "", nil).Result().Cookies()
	if w := req(s, "GET", "/", host, "", nil, fresh...); w.Code != 200 {
		t.Fatal("replacement login failed", w.Code)
	}
}

func TestLoginLimitIsBoundedAndScoped(t *testing.T) {
	e, s, _ := fixture(t)
	e.Config.Demo = false
	r := httptest.NewRequest("POST", "/api/v1/login", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("X-One-Client-IP", "192.0.2.1")
	for i := range 12 {
		if got := s.limited(r); got != (i >= 10) {
			t.Fatalf("attempt %d blocked=%v", i, got)
		}
	}
	if n := len(s.attempts["/api/v1/login|192.0.2.1"]); n != 10 {
		t.Fatal(n)
	}
	r.Header.Set("X-One-Client-IP", "192.0.2.2")
	if s.limited(r) {
		t.Fatal("shared another client's quota")
	}
	r.RemoteAddr = "192.0.2.1:4321"
	if !s.limited(r) {
		t.Fatal("accepted a proxy-only header from a direct client")
	}
}
