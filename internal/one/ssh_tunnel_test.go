//go:build unix

package one

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"
	"metalfleet/provider"
)

type enrolledDriver struct {
	provider.Driver
	vm     VM
	signer ssh.Signer
	cert   *ssh.Certificate
}

func (d *enrolledDriver) Inventory(context.Context) ([]provider.Instance, error) {
	return []provider.Instance{{Machine: d.vm.machine(), State: "running"}}, nil
}
func (d *enrolledDriver) SyncKeys(context.Context, provider.Machine, []string) error { return nil }
func (d *enrolledDriver) HostKey(context.Context, provider.Machine) (string, error) {
	return string(ssh.MarshalAuthorizedKey(d.signer.PublicKey())), nil
}
func (d *enrolledDriver) InstallCertificate(_ context.Context, _ provider.Machine, raw string) error {
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(raw))
	if err == nil {
		d.cert = pub.(*ssh.Certificate)
	}
	return err
}
func tunnelFixture(t *testing.T) (*Server, *enrolledDriver, Profile) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("SSH_AUTH_SOCK", "")
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	d := &enrolledDriver{signer: signer, vm: VM{ID: id("vm"), Name: "playground", IP: "10.45.0.2", State: "running", Desired: "running"}}
	e := NewEngine(Config{SSHMode: "tunnel", Domain: "example.com", DataDir: dir}, store, d)
	if err = e.initSSH(); err != nil {
		t.Fatal(err)
	}
	identity, err := prepareIdentity("", Profile{})
	if err != nil {
		t.Fatal(err)
	}
	if err = identity.persist(); err != nil {
		t.Fatal(err)
	}
	k, err := e.AddKey(Key{PublicKey: identity.Public})
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(e)
	_, token, err := s.bootstrap(k.ID)
	if err != nil {
		t.Fatal(err)
	}
	keys, revision, _ := e.accessKeys()
	d.vm.AccessRevision = revision
	if err = store.Put("vm", d.vm.Name, d.vm); err != nil {
		t.Fatal(err)
	}
	if err = e.syncSSH(t.Context(), d.vm, keys, true); err != nil {
		t.Fatal(err)
	}
	return s, d, Profile{Endpoint: e.Config.Dashboard(), Identity: identity.Path, Token: token, Authority: e.authority.Public}
}

func sshStoreChanges(t *testing.T, s *Server) int64 {
	t.Helper()
	// The store uses a single SQLite connection. Check for writes even when
	// pruning would otherwise leave the event count unchanged.
	var changes int64
	if err := s.Engine.Store.db.QueryRow("SELECT total_changes()").Scan(&changes); err != nil {
		t.Fatal(err)
	}
	return changes
}

func TestSSHFailedAuthenticationIsMemoryOnly(t *testing.T) {
	for _, mode := range []string{"direct", "tunnel"} {
		t.Run(mode, func(t *testing.T) {
			s, _, p := tunnelFixture(t)
			if mode == "direct" {
				s.Engine.Config.SSHMode = mode
				s.Engine.authority = nil
			}
			automation, _, err := s.issue("token", "automation", "", time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			s.auditSSH("connected", "playground", "approved")
			before := sshStoreChanges(t, s)
			for _, tc := range []struct{ method, path, token string }{
				{"GET", "authority", ""},
				{"POST", "challenge", automation},
				{"POST", "tickets", randomToken()},
			} {
				r := httptest.NewRequest(tc.method, p.Endpoint+"/api/v1/ssh/"+tc.path, nil)
				if tc.token != "" {
					r.Header.Set("Authorization", "Bearer "+tc.token)
				}
				w := httptest.NewRecorder()
				s.ServeHTTP(w, r)
				if w.Code != http.StatusForbidden {
					t.Fatalf("%s returned %d", tc.path, w.Code)
				}
			}
			if s.ssh.unauthenticated.Load() != 3 || sshStoreChanges(t, s) != before {
				t.Fatal("unauthenticated requests should change only in-memory counts")
			}
		})
	}
}

func TestSSHSourcePressureDoesNotBlockDevices(t *testing.T) {
	s, _, p := tunnelFixture(t)
	s.Engine.Config.SSHLimits = SSHLimits{SourceRate: 1, DeviceRate: 2}
	// Populate the bounded source table without making network requests.
	for i := range sshRateCapacity + 1 {
		s.sshFailureLimited(fmt.Sprint(i))
	}
	request := func(token string, want int) {
		t.Helper()
		r := httptest.NewRequest("GET", p.Endpoint+"/api/v1/ssh/authority", nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("authority returned %d, want %d", w.Code, want)
		}
	}
	request("", 403)
	request("", 429)
	request(p.Token, 200)
	request(p.Token, 200)
	request(p.Token, 429)
	if len(s.ssh.failedSources.counts) > sshRateCapacity || len(s.ssh.devices.counts) != 1 || s.ssh.unauthenticated.Load() != sshRateCapacity+3 {
		t.Fatal("source and device budgets were not isolated")
	}
	s.ssh.devices.reset = time.Time{}
	request(p.Token, 200)
	request("", 429)
}

func TestSSHInvalidRedemptionIsMemoryOnly(t *testing.T) {
	s, _, p := tunnelFixture(t)
	s.Engine.Config.SSHLimits.SourceRate = 1
	gateway := startTestBroker(t, s)
	s.auditSSH("revoked", "playground", "approved")
	before := sshStoreChanges(t, s)
	request := func(source, ticket string, want int) {
		t.Helper()
		r := httptest.NewRequest("GET", p.Endpoint+connectPath, nil)
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Authorization", "Bearer "+ticket)
		r.Header.Set("X-One-Proof", "AQ==")
		r.Header.Set("X-One-Client-IP", source)
		w := httptest.NewRecorder()
		gateway.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("gateway returned %d, want %d", w.Code, want)
		}
	}
	cred, _ := s.credential(p.Token, "token", "")
	ticket := s.ssh.issue(s.ssh.tickets, sshGrant{keyID: cred.KeyID})
	request("192.0.2.1", ticket, 403) // invalid proof
	request("192.0.2.1", ticket, 429) // consumed ticket
	request("192.0.2.2", randomToken(), 403)
	if s.ssh.unauthenticated.Load() != 3 || sshStoreChanges(t, s) != before {
		t.Fatal("invalid redemption reached persistent activity")
	}
}

func TestSSHProofAndTickets(t *testing.T) {
	s, d, p := tunnelFixture(t)
	post := func(path, token string, body any, want int, out any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", p.Endpoint+"/api/v1/ssh/"+path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s returned %d; want %d", path, w.Code, want)
		}
		if out != nil && json.Unmarshal(w.Body.Bytes(), out) != nil {
			t.Fatal("bad response")
		}
	}
	host := map[string]string{"host": "playground.example.com"}
	token, _, _ := s.issue("token", "automation", "", time.Hour)
	post("challenge", token, host, 403, nil)
	invalidHosts := []string{"10.45.0.2", "playground.example.com:22", "foo.example.com", "one.example.com", "playground.other.com", "x;echo.example.com"}
	for _, bad := range invalidHosts {
		post("challenge", p.Token, map[string]string{"host": bad}, 403, nil)
	}
	events, err := records[sshEvent](s.Engine.Store, "ssh-event")
	if err != nil || len(events) != len(invalidHosts) {
		t.Fatal("expected only authenticated rejections", events, err)
	}
	cred, ok := s.credential(p.Token, "token", "")
	for _, event := range events {
		if !ok || event.Device != cred.ID || event.Event != "rejected" {
			t.Fatal("unexpected activity", event)
		}
	}
	var q sshQuestion
	post("challenge", p.Token, host, 200, &q)
	post("tickets", p.Token, sshAnswer{q.Challenge, nil}, 403, nil)
	post("challenge", p.Token, host, 200, &q)
	signer, closeKey, err := deviceSigner(p)
	if err != nil {
		t.Fatal(err)
	}
	defer closeKey()
	bad := q
	bad.VM = "new"
	sig, _ := signSSH(signer, bad.message("issue", q.Challenge))
	post("tickets", p.Token, sshAnswer{q.Challenge, sig}, 403, nil)
	post("challenge", p.Token, host, 200, &q)
	sig, _ = signSSH(signer, q.message("issue", q.Challenge))
	var ticket sshTicket
	post("tickets", p.Token, sshAnswer{q.Challenge, sig}, 200, &ticket)
	post("tickets", p.Token, sshAnswer{q.Challenge, sig}, 403, nil)
	h := &s.ssh
	g := h.tickets[digest(ticket.Ticket)]
	if !s.live(g) || s.verifyProof(g, "redeem", ticket.Ticket, sig) {
		t.Fatal("invalid redemption binding")
	}
	var mu sync.Mutex
	accepted := 0
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			if _, ok := h.consume(h.tickets, ticket.Ticket); ok {
				mu.Lock()
				accepted++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if accepted != 1 {
		t.Fatal("ticket race", accepted)
	}
	expired := g
	expired.expires = time.Now().Add(-time.Second)
	h.tickets[digest("old")] = expired
	if _, ok := h.consume(h.tickets, "old"); ok {
		t.Fatal("accepted expired ticket")
	}
	s.Engine.Config.SSHLimits.Device = 1
	if s.reserve(g, func() {}) == nil || s.reserve(g, func() {}) != nil {
		t.Fatal("device limit")
	}
	v := d.vm
	v.ID = id("replacement")
	s.Engine.Store.Put("vm", v.Name, v)
	if s.live(g) {
		t.Fatal("accepted replaced machine")
	}
	v.State = "stopped"
	s.Engine.Store.Put("vm", v.Name, v)
	post("challenge", p.Token, host, 403, nil)
}

func TestPrivateFleetOrigins(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	c := Config{Domain: "one.personal", DashboardAtApex: true, HTTPSPort: 8443, SSHMode: "tunnel"}
	v := VM{Name: "playground"}
	c.endpoints(&v)
	if c.Dashboard() != "https://one.personal:8443" || v.URL != "https://playground.one.personal:8443" || v.SSHDestination != "playground.one.personal" {
		t.Fatalf("wrong private origins: %s %s %s", c.Dashboard(), v.URL, v.SSHDestination)
	}
	for _, port := range []uint16{8443, 443, 0} {
		c.HTTPSPort = port
		f, err := profileFleet(Profile{Endpoint: c.Dashboard(), Domain: c.Domain})
		if err != nil || f.domain != c.Domain {
			t.Fatalf("unexpected fleet for %s: %v %v", c.Dashboard(), f, err)
		}
	}
	if c.Dashboard() != "https://one.personal" {
		t.Fatal(c.Dashboard())
	}
	for _, endpoint := range []string{"https://one.personal:0", "https://one.personal:65536", "https://one.personal:443/other", "https://other.personal", "https://one.personal@other.personal"} {
		if _, err := profileFleet(Profile{Endpoint: endpoint, Domain: c.Domain}); err == nil {
			t.Fatalf("accepted invalid dashboard %s", endpoint)
		}
	}
}

func TestLocalSSHFleet(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f, err := profileFleet(Profile{Endpoint: "http://127.0.0.1:7080"})
	if err != nil || f.domain != "localhost" {
		t.Fatalf("development endpoint: %v %v", f, err)
	}
	for _, endpoint := range []string{
		"http://one.example.com", "http://127.0.0.1:7080@evil.test", "http://127.0.0.1:7080/",
		"http://127.0.0.1:7080?x", "http://127.0.0.1:0", "http://127.0.0.1:65536",
		"http://localhost:7080", "https://one.localhost",
	} {
		if _, err := profileFleet(Profile{Endpoint: endpoint}); err == nil {
			t.Fatalf("accepted %q", endpoint)
		}
	}
	c := Config{Provider: "firecracker", Domain: "localhost", SSHMode: "migration", Listen: "127.0.0.1:7080", DevUI: "http://127.0.0.1:3001"}
	s := NewServer(NewEngine(c, nil, nil))
	for _, host := range []string{c.Listen, "one.localhost:7080"} {
		r := httptest.NewRequest("GET", "http://"+host+connectPath, nil)
		if host == c.Listen {
			r.Header.Set("Origin", "http://"+host)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("unexpected gateway response %d", w.Code)
		}
	}
}

func TestSSHConcurrentFirstPin(t *testing.T) {
	_, d, p := tunnelFixture(t)
	f, err := profileFleet(p)
	if err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	results := make(chan string, 2)
	for _, authority := range []string{p.Authority, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(d.signer.PublicKey())))} {
		group.Go(func() {
			if f.pin(authority, true) == nil {
				results <- authority
			}
		})
	}
	group.Wait()
	if len(results) != 1 || f.pin(<-results, false) != nil {
		t.Fatal("concurrent enrollment replaced the first pin")
	}
}

func TestSSHEnrollmentConsent(t *testing.T) {
	_, _, p := tunnelFixture(t)
	f, err := profileFleet(p)
	if err != nil {
		t.Fatal(err)
	}
	const existing = "Host personal\n  User owner\n"
	if err := atomicSSH(f.config, []byte(existing)); err != nil {
		t.Fatal(err)
	}
	offer := func(profile Profile, input io.Reader, want string) {
		t.Helper()
		var out bytes.Buffer
		if err := enrollSSH(profile, input, &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), want) || strings.Contains(out.String(), profile.Token) {
			t.Fatalf("unexpected enrollment output, expected %q", want)
		}
		if input == nil && strings.Contains(out.String(), "[y/N]") {
			t.Fatal("prompted without an interactive terminal")
		}
	}
	checkConfig := func(want string) {
		t.Helper()
		if got, err := os.ReadFile(f.config); err != nil || string(got) != want {
			t.Fatalf("unexpected config %q: %v", got, err)
		}
	}
	for _, input := range []io.Reader{nil, strings.NewReader("\n"), strings.NewReader("no\n"), strings.NewReader("yes"), strings.NewReader("maybe\n")} {
		offer(p, input, "one ssh-config install")
		checkConfig(existing)
		if _, err := os.Stat(f.base + ".json"); !os.IsNotExist(err) {
			t.Fatal("saved a proxy credential without consent")
		}
	}
	if err := f.pin(p.Authority, false); err != nil {
		t.Fatal("declining the Include must preserve the CLI trust pin", err)
	}
	if checkOpenSSH() != nil {
		t.Skip("needs patched OpenSSH")
	}
	offer(p, strings.NewReader("Yes\n"), "ssh NAME."+f.domain)
	checkConfig(f.include() + existing)
	before, err := os.ReadFile(f.base + ".json")
	if err != nil {
		t.Fatal(err)
	}
	p.Token = randomToken()
	offer(p, strings.NewReader("n\n"), "Refresh")
	if got, err := os.ReadFile(f.base + ".json"); err != nil || !bytes.Equal(before, got) {
		t.Fatal("declining refresh replaced the managed profile")
	}
	offer(p, strings.NewReader("y\n"), "Hostname SSH enabled")
	checkConfig(f.include() + existing)
	if got, err := os.ReadFile(f.base + ".json"); err != nil || !bytes.Contains(got, []byte(p.Token)) {
		t.Fatal("accepted refresh did not update the managed profile")
	}
}

func TestSSHEnrollmentOptionalSetup(t *testing.T) {
	_, _, p := tunnelFixture(t)
	var out bytes.Buffer
	for _, profile := range []Profile{{Identity: p.Identity}, {Authority: p.Authority}} {
		if err := enrollSSH(profile, strings.NewReader("yes\n"), &out); err != nil || out.Len() != 0 {
			t.Fatal("unexpected prompt without both key and authority", err)
		}
	}
	f, _ := profileFleet(p)
	const conflict = "Host *\n  ProxyJump bastion\n"
	if err := atomicSSH(f.config, []byte(conflict)); err != nil {
		t.Fatal(err)
	}
	if err := enrollSSH(p, strings.NewReader("y\n"), &out); err != nil || !strings.Contains(out.String(), "one ssh-config install") {
		t.Fatal("optional setup prevented login or omitted recovery instructions", err)
	}
	if got, err := os.ReadFile(f.config); err != nil || string(got) != conflict {
		t.Fatal("overwrote conflicting configuration")
	}
	p.Authority = "invalid"
	if err := enrollSSH(p, nil, &out); err == nil {
		t.Fatal("invalid authority must still fail login")
	}
}

func TestSSHManagedFiles(t *testing.T) {
	_, d, p := tunnelFixture(t)
	f, _ := profileFleet(p)
	old := "Host work\n  HostName example.org\n"
	if err := atomicSSH(f.config, []byte(old)); err != nil {
		t.Fatal(err)
	}
	if checkOpenSSH() != nil {
		t.Skip("needs patched OpenSSH")
	}
	for range 2 {
		if err := f.configure(p, true); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(f.config)
	if string(b) != f.include()+old {
		t.Fatal(string(b))
	}
	if f.pin(strings.TrimSpace(string(ssh.MarshalAuthorizedKey(d.signer.PublicKey()))), true) == nil {
		t.Fatal("accepted changed CA")
	}
	if f.conflicts("Host *\n ProxyCommand other %h") == nil {
		t.Fatal("missed wildcard conflict")
	}
	if _, err := f.render(Profile{Identity: "/tmp/abc'%h"}); err == nil {
		t.Fatal("accepted unsafe path")
	}
	for range 2 {
		if err := f.remove(); err != nil {
			t.Fatal(err)
		}
	}
	b, _ = os.ReadFile(f.config)
	if string(b) != old {
		t.Fatal("changed unrelated SSH config")
	}
}

func TestSSHProxyChild(t *testing.T) {
	address := os.Getenv("ONE_TEST_SSH_LISTENER")
	if address == "" {
		return
	}
	cert, err := os.ReadFile(os.Getenv("ONE_TEST_SSH_TLS"))
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(cert)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	config := &tls.Config{RootCAs: roots, ServerName: "example.com"}
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", address)
	}
	client := &http.Client{Transport: &http.Transport{DialContext: dial, TLSClientConfig: config}}
	ws := &websocket.Dialer{NetDialContext: dial, TLSClientConfig: config}
	err = proxyConnection(t.Context(), os.Args[len(os.Args)-1], os.Stdout, client, ws)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestNativeSSHTunnel(t *testing.T) {
	if checkOpenSSH() != nil {
		t.Skip("needs patched OpenSSH")
	}
	t.Run("dashboard-subdomain", func(t *testing.T) { testNativeSSHTunnel(t, false) })
	t.Run("private-apex", func(t *testing.T) { testNativeSSHTunnel(t, true) })
}

func testNativeSSHTunnel(t *testing.T, apex bool) {
	s, d, p := tunnelFixture(t)
	if apex {
		s.Engine.Config.DashboardAtApex = true
		s.Engine.Config.HTTPSPort = 8443
		p.Domain = s.Engine.Config.Domain
		p.Endpoint = s.Engine.Config.Dashboard()
	}
	// Valid authorization and redemption still work behind a throttled address.
	s.Engine.Config.SSHLimits.SourceRate = 1
	s.sshFailureLimited("127.0.0.1")
	// The test replaces DNS and the provider's private TCP route only. The native
	// client negotiates SSH through TLS, the Unix broker, and a passed descriptor.
	guest, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer guest.Close()
	s.ssh.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "10.45.0.2:22" {
			return nil, errSSH
		}
		return (&net.Dialer{}).DialContext(ctx, network, guest.Addr().String())
	}
	f := startTestGateway(t, s, p)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	approved, _ := readPublicKey(p.Identity + ".pub")
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))) != approved {
			return nil, errReauth
		}
		return nil, nil
	}}
	key, err := ssh.NewCertSigner(d.cert, d.signer)
	if err != nil {
		t.Fatal(err)
	}
	config.AddHostKey(key)
	connected := make(chan struct{})
	go func() {
		c, err := guest.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		server, channels, requests, err := ssh.NewServerConn(c, config)
		if err != nil {
			return
		}
		defer server.Close()
		go ssh.DiscardRequests(requests)
		for open := range channels {
			ch, reqs, err := open.Accept()
			if err != nil {
				return
			}
			for req := range reqs {
				if req.Type == "exec" {
					req.Reply(true, nil)
					io.WriteString(ch, "encrypted test payload")
					close(connected)
				} else {
					req.Reply(false, nil)
				}
			}
		}
	}()
	cmd := exec.CommandContext(ctx, "ssh", "-F", f.config, "-oBatchMode=yes", "playground.example.com", "test")
	var out, log bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &log
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-connected:
	case err = <-done:
		t.Fatalf("native client: %v: %s", err, log.String())
	case <-ctx.Done():
		t.Fatal("SSH startup timeout")
	}
	c, _ := s.credential(p.Token, "token", "")
	if err = s.Engine.DeleteKey(c.KeyID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("revoked session survived")
	}
	if out.String() != "encrypted test payload" {
		t.Fatalf("missing SSH response: %s", log.String())
	}
	events, _ := records[sshEvent](s.Engine.Store, "ssh-event")
	if len(events) < 2 || events[0].Event != "connected" || events[1].Event != "revoked" {
		t.Fatal(events)
	}
}

func startTestBroker(t *testing.T, s *Server) sshGateway {
	t.Helper()
	sock := filepath.Join("/tmp", id("one")+".sock")
	l, err := listenSSH(sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.broker(ctx, l)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return sshGateway{sock}
}

func startTestGateway(t *testing.T, s *Server, p Profile) fleetFiles {
	mux := http.NewServeMux()
	gateway := startTestBroker(t, s)
	mux.HandleFunc(connectPath, func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-One-Client-IP", "127.0.0.1")
		gateway.ServeHTTP(w, r)
	})
	mux.Handle("/", s)
	site := httptest.NewTLSServer(mux)
	t.Cleanup(site.Close)
	tlsFile := filepath.Join(t.TempDir(), "server.der")
	os.WriteFile(tlsFile, site.Certificate().Raw, 0600)
	t.Setenv("ONE_TEST_SSH_TLS", tlsFile)
	t.Setenv("ONE_TEST_SSH_LISTENER", site.Listener.Addr().String())
	f, err := profileFleet(p)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.configure(p, true); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(f.base + ".conf")
	raw = bytes.Replace(raw, []byte(" ssh-proxy "), []byte(" -test.run=^TestSSHProxyChild$ -- "), 1)
	if err = atomicSSH(f.base+".conf", raw); err != nil {
		t.Fatal(err)
	}
	return f
}

// Run only inside the dedicated One development VM with its normal worker
// stopped. The test owns a fresh name, immutable ID, key and temporary store.
func TestFirecrackerTunnel(t *testing.T) {
	if os.Getenv("ONE_FIRECRACKER_SSH_TEST") != "1" {
		t.Skip("requires dedicated Lima KVM host")
	}
	if _, err := os.Stat("/var/lib/one-dev/owned"); err != nil || exec.Command("systemctl", "is-active", "--quiet", "one-dev").Run() == nil {
		t.Fatal("requires isolated development host with worker stopped")
	}
	release, err := holdController(t.Context(), "/var/lib/one-dev/fleet")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	s, _, p := tunnelFixture(t)
	e := s.Engine
	e.Store.Delete("vm", "playground")
	e.Config.Provider = "firecracker"
	driver := provider.NewTAPDriver("/opt/one/current/providers/firecracker/driver", "firecracker", "", e.Config.DataDir, true)
	e.Backend = driver
	items, err := driver.Inventory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var reserved []provider.Network
	for _, item := range items {
		reserved = append(reserved, item.Network)
	}
	netw, err := driver.(provider.NetworkPlanner).PlanNetwork(t.Context(), reserved)
	if err != nil || netw.SSHPort != 0 {
		t.Fatal(netw, err)
	}
	vm := VM{ID: id("vm"), Name: "tunnel-" + randomToken()[:10], Resources: Resources{CPU: 1, Memory: 1024, Disk: 10}, State: "running", Desired: "running", Port: welcomePort}
	vm.setNetwork(netw)
	e.Config.endpoints(&vm)
	change := provider.Change{Machine: vm.machine(), Action: provider.Create, OperationID: id("op")}
	change.CloudInit, err = guestUserData(vm)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		job, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, err := driver.Apply(job, provider.Change{Machine: vm.machine(), Action: provider.Delete, OperationID: id("op")}); err != nil {
			t.Errorf("cleanup %s: %v", vm.Name, err)
		}
	}()
	t.Log("booting private guest", vm.Name)
	keys, revision, err := e.accessKeys()
	if err != nil {
		t.Fatal(err)
	}
	vm.AccessRevision = revision
	if err = e.Store.Put("vm", vm.Name, vm); err != nil {
		t.Fatal(err)
	}
	f := startTestGateway(t, s, p)
	host := vm.SSHDestination
	run := func(program string, args ...string) string {
		t.Helper()
		job, stop := context.WithTimeout(t.Context(), 30*time.Second)
		defer stop()
		cmd := exec.CommandContext(job, program, append([]string{"-F", f.config}, args...)...)
		data, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v %s", program, err, data)
		}
		return string(data)
	}
	for _, action := range []provider.Action{provider.Create, provider.Restart} {
		change.Action = action
		change.OperationID = id("op")
		if _, err = driver.Apply(t.Context(), change); err != nil {
			t.Fatal(err)
		}
		if err = e.syncSSH(t.Context(), vm, keys, true); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(run("ssh", host, "whoami"), "fleet") {
			t.Fatal("guest SSH login failed")
		}
		t.Log("hostname login after", action)
	}
	file := filepath.Join(t.TempDir(), "probe")
	os.WriteFile(file, []byte("hello"), 0600)
	run("scp", file, host+":probe")
	run("sftp", host+":probe", file+".copy")
	if b, err := os.ReadFile(file + ".copy"); err != nil || string(b) != "hello" {
		t.Fatal("copy mismatch", err)
	}
	t.Log("SCP and SFTP passed")
	if _, err = exec.LookPath("rsync"); err == nil {
		cmd := exec.CommandContext(t.Context(), "rsync", "-e", "ssh -F "+f.config, file, host+":probe2")
		if data, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("rsync: %v %s", err, data)
		}
		t.Log("rsync passed")
	}
	socket := filepath.Join(t.TempDir(), "forward.sock")
	job, stop := context.WithCancel(t.Context())
	defer stop()
	cmd := exec.CommandContext(job, "ssh", "-F", f.config, "-oExitOnForwardFailure=yes", "-N", "-L", socket+":localhost:18080", host)
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { stop(); cmd.Wait() }()
	for range 80 {
		conn, err := net.DialTimeout("unix", socket, time.Second)
		if err != nil {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprint(conn, "GET / HTTP/1.0\r\nHost: localhost\r\n\r\n")
		data, err := io.ReadAll(io.LimitReader(conn, 65536))
		if err != nil || !bytes.Contains(data, []byte("200 OK")) {
			t.Fatal("forwarding failed", err)
		}
		t.Log("local forwarding passed")
		return
	}
	t.Fatal("forward did not open")
}

func TestSSHHostLifecycle(t *testing.T) {
	s, d, p := tunnelFixture(t)
	e := s.Engine
	first := d.cert
	if len(first.ValidPrincipals) != 1 || first.ValidPrincipals[0] != "playground.example.com" || first.KeyId != d.vm.ID || first.CertType != ssh.HostCert {
		t.Fatal("certificate scope")
	}
	if err := e.syncSSH(t.Context(), d.vm, nil, true); err != nil {
		t.Fatal(err)
	}
	if first.Serial >= d.cert.Serial || !e.hostCurrent(d.vm, time.Hour) {
		t.Fatal("renewal did not advance serial")
	}
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	d.signer, _ = ssh.NewSignerFromKey(priv)
	if err := e.syncSSH(t.Context(), d.vm, nil, true); err == nil {
		t.Fatal("silent identity substitution")
	}
	op := Operation{ID: id("op"), Action: "delete", VM: d.vm.Name}
	if err := e.Store.Finish(d.vm, op, false); err != nil || !e.hostCurrent(d.vm, 0) {
		t.Fatal("failed delete retired the existing guest", err)
	}
	if err := e.Store.Finish(d.vm, op, true); err != nil || e.hostCurrent(d.vm, 0) {
		t.Fatal("failed retirement", err)
	}
	var retired hostRecord
	if err := e.Store.Get("ssh-host", d.vm.ID, &retired); err != nil || !retired.Retired || retired.Key == "" || !retired.Expires.After(time.Now()) {
		t.Fatal("missing revocation after delete", err)
	}
	f, _ := profileFleet(p)
	if err := f.pin(p.Authority, true); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("ssh-keygen"); err == nil {
		pub := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(first.Key)))
		if err = f.updateRevocations(t.Context(), []string{pub}); err != nil {
			t.Fatal(err)
		}
		cert := filepath.Join(t.TempDir(), "cert.pub")
		if err = os.WriteFile(cert, ssh.MarshalAuthorizedKey(first), 0600); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("ssh-keygen", "-Q", "-f", f.base+".revoked", cert).CombinedOutput()
		if err == nil || !bytes.Contains(out, []byte("REVOKED")) {
			t.Fatalf("retired certificate accepted: %s", out)
		}
	}
	cfg := filepath.Join(t.TempDir(), "config.json")
	if err := SaveConfig(cfg, e.Config); err != nil {
		t.Fatal(err)
	}
	if err := rotateSSHAuthority(t.Context(), cfg, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := e.initSSH(); err != nil {
		t.Fatal(err)
	}
	if e.authority.Public == p.Authority || f.pin(e.authority.Public, true) == nil {
		t.Fatal("silently accepted rotated authority")
	}
}

func TestSSHRecheckCutover(t *testing.T) {
	s, d, _ := tunnelFixture(t)
	e := s.Engine
	e.Config.SSHMode = "migration"
	d.vm.SSHHost, d.vm.SSHPort = "203.0.113.1", 2201
	e.Config.endpoints(&d.vm)
	if err := e.Store.Put("vm", d.vm.Name, d.vm); err != nil {
		t.Fatal(err)
	}
	verified := []VM{d.vm}
	e.accessStatus(&verified[0])
	check := func() error { return e.checkCutover(t.Context(), verified) }
	if err := check(); err != nil {
		t.Fatal(err)
	}
	d.vm.SSHPort++
	if check() == nil {
		t.Fatal("accepted a changed provider endpoint")
	}
	d.vm.SSHPort--
	verified[0].ID = id("vm")
	if check() == nil {
		t.Fatal("accepted a stale workstation snapshot")
	}
	verified[0].ID = d.vm.ID
	original := d.signer
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	d.signer, _ = ssh.NewSignerFromKey(priv)
	if check() == nil {
		t.Fatal("accepted a different provisioned key")
	}
	d.signer = original
	if err := e.Store.Put("operation", "pending", Operation{Status: "pending"}); err != nil {
		t.Fatal(err)
	}
	if check() == nil {
		t.Fatal("accepted a pending operation")
	}
}

func TestSSHInstallModes(t *testing.T) {
	for _, driver := range []string{"incus", "firecracker", "qemu"} {
		path := filepath.Join(t.TempDir(), "one.json")
		candidate := Config{Provider: driver, SSHMode: "auto"}
		if err := resolveInstallMode(path, candidate, nil); err != nil {
			t.Fatal(err)
		}
		cfg, _ := loadConfig(path)
		if cfg.mode() != "tunnel" {
			t.Fatal("new host default")
		}
		legacy := Config{Provider: driver}
		if err := resolveInstallMode(path, candidate, &legacy); err != nil {
			t.Fatal(err)
		}
		cfg, _ = loadConfig(path)
		if cfg.mode() != "direct" {
			t.Fatal("implicit upgrade changed transport")
		}
		candidate.SSHMode = "tunnel"
		if err := resolveInstallMode(path, candidate, &legacy); err == nil {
			t.Fatal("cutover skipped migration")
		}
		candidate.SSHMode = "migration"
		if err := resolveInstallMode(path, candidate, &legacy); err != nil {
			t.Fatal(err)
		}
		if err := resolveInstallMode(path, legacy, &candidate); err != nil {
			t.Fatal("rollback", err)
		}
	}
}

func TestSSHTunnelRejectsBrowser(t *testing.T) {
	s, _, p := tunnelFixture(t)
	w := req(s, "POST", "/api/v1/ssh/challenge", "one.example.com", p.Token, map[string]string{"host": "playground.example.com"})
	if w.Code != 403 {
		t.Fatal("challenge accepted Origin")
	}
	for _, header := range []string{"Origin", "Cookie", "Sec-Fetch-Site"} {
		r := httptest.NewRequest("GET", p.Endpoint+connectPath, nil)
		r.Header.Set(header, "")
		if nonBrowser(r) {
			t.Fatal(header)
		}
	}
}

func TestGatewayPreparation(t *testing.T) {
	// See TCP acceptance before requesting the upgrade, and verify that
	// cancelling a challenge releases even an unused connection.
	opened, closed := make(chan struct{}, 4), make(chan struct{}, 4)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test" {
			t.Error("missing upgrade headers")
		}
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		c.Close()
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			opened <- struct{}{}
		case http.StateClosed:
			closed <- struct{}{}
		}
	}
	server.StartTLS()
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	d := &websocket.Dialer{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	wait := func(c chan struct{}) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(3 * time.Second):
			t.Fatal("gateway connection timed out")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	prepared := prepareGateway(ctx, server.URL, d)
	wait(opened)
	if d.NetDialTLSContext != nil || prepared.NetDialTLSContext == nil {
		t.Fatal("expected a connection-specific dialer")
	}
	cancel()
	wait(closed)
	job, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	prepared = prepareGateway(job, server.URL, d)
	wait(opened)
	addr := "wss" + strings.TrimPrefix(server.URL, "https")
	ws, _, err := prepared.DialContext(job, addr, http.Header{"Authorization": {"Bearer test"}})
	if err != nil {
		t.Fatal(err)
	}
	ws.Close()
	if len(opened) != 0 {
		t.Fatal("unexpected second connection")
	}
	if _, err = prepareGateway(job, server.URL, &websocket.Dialer{TLSClientConfig: &tls.Config{RootCAs: x509.NewCertPool()}}).NetDialTLSContext(job, "tcp", server.Listener.Addr().String()); err == nil {
		t.Fatal("accepted an untrusted gateway")
	}
	if prepareGateway(job, "http://127.0.0.1:7080", d) != d {
		t.Fatal("local HTTP should use the original dialer")
	}
}

func TestEnrolledSSHUsesChallengeInsteadOfDiscovery(t *testing.T) {
	_, _, p := tunnelFixture(t)
	t.Setenv("ONE_PROFILE", filepath.Join(t.TempDir(), "profile"))
	t.Setenv("ONE_ENDPOINT", "")
	t.Setenv("ONE_TOKEN", "")
	if err := saveProfile(p); err != nil {
		t.Fatal(err)
	}
	f, err := profileFleet(p)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.pin(p.Authority, true); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err = os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\ncase \"$1\" in -V) echo OpenSSH_9.9 ;; -G) exit 0 ;; -F) echo \"$3\" ;; *) exit 1 ;; esac\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = loginTransport(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("unexpected discovery request to %s", r.URL.Path)
	})
	run := func() {
		var out bytes.Buffer
		if err := RunCLI(t.Context(), []string{"ssh", "playground"}, &out, io.Discard); err != nil || strings.TrimSpace(out.String()) != "playground.example.com" {
			t.Fatal(err, out.String())
		}
	}
	run()
	before, err := os.Stat(f.base + ".conf")
	if err != nil {
		t.Fatal(err)
	}
	run()
	if after, err := os.Stat(f.base + ".conf"); err != nil || !os.SameFile(before, after) {
		t.Fatal("unchanged config rewritten", err)
	}
	p.Token = "replacement"
	if err = saveProfile(p); err != nil {
		t.Fatal(err)
	}
	run()
	raw, err := os.ReadFile(f.base + ".json")
	var saved Profile
	if err != nil || json.Unmarshal(raw, &saved) != nil || saved != p {
		t.Fatal("stale SSH profile reused", err)
	}
}
