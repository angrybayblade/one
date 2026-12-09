package one

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"metalfleet/provider"
)

type egressFixture struct {
	provider.Driver
	manifest provider.GuestEgress
	calls    int
}

func (f *egressFixture) SyncEgress(_ context.Context, _ provider.Machine, m provider.GuestEgress) error {
	f.calls++
	f.manifest = m
	return nil
}

func TestUpgradeSyncedGuestEgress(t *testing.T) {
	e, _, _ := fixture(t)
	vm := createVM(t, e, "enrolled")
	driver := &egressFixture{Driver: e.Backend}
	e.Backend = driver
	legacy := egressSync{Name: vm.Name, ID: vm.ID, State: "synced", Revision: 42}
	if err := e.Store.Put("egress-sync", vm.ID, legacy); err != nil {
		t.Fatal(err)
	}
	vm.State = "stopped"
	if err := e.Store.Put("vm", vm.Name, vm); err != nil {
		t.Fatal(err)
	}
	e.syncPendingEgress(context.Background())
	if driver.calls != 0 {
		t.Fatal("tried to upgrade a stopped guest")
	}
	view, err := e.egressStatus(vm)
	if err != nil || view.State != "pending" {
		t.Fatal("guest helper upgrade must remain pending")
	}
	vm.State = "running"
	if err := e.Store.Put("vm", vm.Name, vm); err != nil {
		t.Fatal(err)
	}
	e.syncPendingEgress(context.Background())
	e.syncPendingEgress(context.Background())
	view, err = e.egressStatus(vm)
	if err != nil || view.State != "synced" || driver.calls != 1 || driver.manifest.Revision != legacy.Revision {
		t.Fatal("upgrade must resync the existing manifest exactly once")
	}
}

func TestEgressRevisionsSurviveClockRollback(t *testing.T) {
	e, _, _ := fixture(t)
	vm := createVM(t, e, "revision")
	previous := time.Now().Add(24 * time.Hour).UnixNano()
	if err := e.Store.Put("egress-sync", vm.ID, egressSync{Name: vm.Name, ID: vm.ID, Revision: previous}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := e.saveEgressPolicy(vm, "", "POST", nil); err != nil {
			t.Fatal(err)
		}
		view, err := e.egressStatus(vm)
		if err != nil || view.Revision != previous+1 {
			t.Fatalf("expected next durable revision, got %d (%v)", view.Revision, err)
		}
		previous = view.Revision
	}
}

func TestEgressRejectsControllerPublicIP(t *testing.T) {
	ip := netip.MustParseAddr("8.8.8.8")
	if !publicEgressIP(ip, nil) || publicEgressIP(ip, map[netip.Addr]bool{ip: true}) {
		t.Fatal("public egress must exclude the controller's own addresses")
	}
}

func TestCredentialEgress(t *testing.T) {
	e, s, owner := fixture(t)
	vm := createVM(t, e, "sandbox")
	vm.IP = "127.0.0.1" // both peers in this fixture terminate real TLS over loopback
	if err := e.Store.Put("vm", vm.Name, vm); err != nil {
		t.Fatal(err)
	}
	e.Config.Provider = "firecracker"
	driver := &egressFixture{Driver: e.Backend}
	e.Backend = driver
	const credential = "test-fixture-upstream-only"
	const host = "example.com" // DNS SAN on Go's httptest TLS origin
	url := "/api/v1/vms/sandbox/egress/" + host
	api := func(method, token, identity, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://"+e.Config.Listen+url, strings.NewReader(body))
		r.Header.Set("If-Match", identity)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	put := func(header string) {
		body := `{"header":"` + header + `","secret":"` + credential + `"}`
		w := api("PUT", owner, vm.ID, body)
		if w.Code != 200 || strings.Contains(w.Body.String(), credential) || strings.Contains(w.Body.String(), "PRIVATE KEY") || strings.Contains(w.Body.String(), "placeholder") {
			t.Fatalf("grant response %d", w.Code)
		}
		e.syncPendingEgress(context.Background())
		if len(driver.manifest.Entries) != 1 {
			t.Fatal("guest has no enrollment")
		}
		b, _ := json.Marshal(driver.manifest)
		if strings.Contains(string(b), credential) || strings.Contains(string(b), "PRIVATE KEY") {
			t.Fatal("credential material reached guest")
		}
		view, err := e.egressStatus(vm)
		if err != nil || view.State != "synced" {
			t.Fatalf("sync status %v %v", view, err)
		}
	}
	if got := api("PUT", "wrong", vm.ID, "{}").Code; got != 401 {
		t.Fatalf("management auth %d", got)
	}
	if got := api("PUT", owner, "stale", "{}").Code; got != 409 {
		t.Fatalf("VM identity %d", got)
	}
	put("Authorization")
	entry := driver.manifest.Entries[0]
	// Grants saved by the previous controller keep their placeholder and CA.
	// Their obsolete fields must not restrict the upgraded gateway or its status API.
	if _, err := e.Store.db.Exec(`UPDATE records SET data=json_set(data,'$.method','GET','$.paths',json_array('/issues'))
		WHERE kind='egress' AND id=?`, vm.ID+"/"+host); err != nil {
		t.Fatal(err)
	}
	view, err := e.egressStatus(vm)
	if err != nil {
		t.Fatal(err)
	}
	public, err := json.Marshal(view.Rules)
	if err != nil || len(view.Rules) != 1 || strings.Contains(string(public), `"paths"`) || strings.Contains(string(public), `"method"`) {
		t.Fatal("stored grant should report hostname-wide access")
	}
	var calls atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Host != host || r.TLS == nil || r.TLS.ServerName != host || (r.Header.Get("Authorization") != "Bearer "+credential && r.Header.Get("X-API-Key") != credential) {
			t.Error("incorrect upstream authority or credential")
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("X-Http-Method-Override") != "" || r.URL.Query().Get("page") != "1" {
			t.Error("unexpected forwarded headers or query")
		}
		if r.Method == "PATCH" {
			body, err := io.ReadAll(r.Body)
			if err != nil || r.URL.EscapedPath() != "/items/team%2Fproject" || string(body) != "update" {
				t.Error("encoded path or request body changed")
			}
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "https://elsewhere.example/", 302)
			return
		}
		io.WriteString(w, "upstream result")
	}))
	defer upstream.Close()
	dial := func(addr string) func(context.Context, string, string) (net.Conn, error) {
		return func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}
	}
	tr := upstream.Client().Transport.(*http.Transport).Clone()
	tr.DialContext = dial(upstream.Listener.Addr().String())
	defer tr.CloseIdleConnections()
	g := egressGateway{e.Store, tr}
	proxy := httptest.NewUnstartedServer(&g)
	proxy.TLS = &tls.Config{GetCertificate: g.certificate}
	proxy.StartTLS()
	defer proxy.Close()
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(entry.CA)) {
		t.Fatal("invalid guest CA")
	}
	clientTr := &http.Transport{DialContext: dial(proxy.Listener.Addr().String()), TLSClientConfig: &tls.Config{RootCAs: roots}}
	defer clientTr.CloseIdleConnections()
	client := &http.Client{Transport: clientTr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	send := func(method, path, header, value string) int {
		var body io.Reader
		if method == "PATCH" {
			body = strings.NewReader("update")
		}
		r, err := http.NewRequest(method, "https://"+host+path+"?page=1", body)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set(header, value)
		r.Header.Set("Cookie", "local-only")
		r.Header.Set("X-Http-Method-Override", "PUT")
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode == 200 && method != "HEAD" && string(b) != "upstream result" {
			t.Fatal("unexpected response")
		}
		return res.StatusCode
	}
	for _, tc := range []struct {
		method, path, value string
		status              int
	}{
		{"GET", "/issues", "Bearer " + entry.Placeholder, 200}, {"GET", "/issues", "token " + entry.Placeholder, 200},
		{"GET", "/issues", "Bearer wrong", 403}, {"POST", "/issues", "Bearer " + entry.Placeholder, 200},
		{"GET", "/other", "Bearer " + entry.Placeholder, 200}, {"PATCH", "/items/team%2Fproject", "Bearer " + entry.Placeholder, 200},
		{"HEAD", "/", "Bearer " + entry.Placeholder, 200}, {"OPTIONS", "/items/", "Bearer " + entry.Placeholder, 200},
		{"DELETE", "/items/123", "Bearer " + entry.Placeholder, 200}, {"PUT", "/items/123", "Bearer " + entry.Placeholder, 200},
		{"TRACE", "/items", "Bearer " + entry.Placeholder, 403}, {"CONNECT", "/items", "Bearer " + entry.Placeholder, 403},
		{"GET", "/redirect", "Bearer " + entry.Placeholder, 302},
	} {
		if got := send(tc.method, tc.path, "Authorization", tc.value); got != tc.status {
			t.Fatalf("%s %s: %d", tc.method, tc.path, got)
		}
	}
	if calls.Load() != 10 {
		t.Fatal("denied request or redirect reached an upstream")
	}
	if _, err := g.lookup("127.0.0.2:1000", host); err == nil {
		t.Fatal("different VM matched")
	}
	put("X-Api-Key")
	if got := send("GET", "/issues", "X-Api-Key", entry.Placeholder); got != 200 {
		t.Fatal(got)
	}
	if got := api("DELETE", owner, vm.ID, "").Code; got != 200 {
		t.Fatal(got)
	}
	if got := send("GET", "/issues", "X-Api-Key", entry.Placeholder); got != 403 {
		t.Fatal("existing connection survived revocation")
	}
	e.syncPendingEgress(context.Background())
	if len(driver.manifest.Entries) != 0 {
		t.Fatal("stale guest enrollment")
	}
	put("Authorization")
	vm.ID = "vm_replacement"
	if err := e.Store.Put("vm", vm.Name, vm); err != nil {
		t.Fatal(err)
	}
	if _, err := g.lookup("127.0.0.1:1000", host); err == nil {
		t.Fatal("name/IP reuse inherited grant")
	}
}
