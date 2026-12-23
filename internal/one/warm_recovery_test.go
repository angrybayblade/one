package one

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"metalfleet/provider"
)

type poolTestDriver struct {
	*Incus
	items      []provider.Instance
	keys       []string
	published  bool
	stagedKeys bool
	cpu        int
	entered    chan bool
	release    chan struct{}
}

var poolTestSize = Resources{CPU: 1, Memory: 1024, Disk: 10}
var poolTestNetwork = provider.Network{IP: "10.0.0.2", SSHHost: "203.0.113.10", SSHPort: 2201}

func (d *poolTestDriver) Inventory(context.Context) ([]provider.Instance, error) {
	return append([]provider.Instance{}, d.items...), nil
}
func (d *poolTestDriver) Capacity(ctx context.Context) (provider.Capacity, error) {
	if d.entered != nil {
		_, ok := ctx.Deadline()
		d.entered <- ok
		<-d.release
	}
	return provider.Capacity{Total: Resources{CPU: d.cpu, Memory: 8192, Disk: 100}, FreeDisk: 90}, nil
}
func (d *poolTestDriver) PlanNetwork(_ context.Context, reserved []provider.Network) (provider.Network, error) {
	n := poolTestNetwork
	if len(reserved) > 0 {
		n.IP = "10.0.0.3"
		n.SSHPort++
	}
	return n, nil
}
func (d *poolTestDriver) Apply(_ context.Context, c provider.Change) (provider.Network, error) {
	for _, a := range d.items {
		if a.Name == c.Machine.Name {
			if a.ID != c.Machine.ID {
				return provider.Network{}, errors.New("identity mismatch")
			}
			return a.Network, nil
		}
	}
	return provider.Network{}, errors.New("provisioning offline")
}
func (d *poolTestDriver) HostKey(context.Context, provider.Machine) (string, error) {
	return "dummy", nil
}
func (d *poolTestDriver) SyncKeys(_ context.Context, _ provider.Machine, keys []string) error {
	d.keys = keys
	d.published = len(keys) > 0
	return nil
}
func (d *poolTestDriver) ActivateWarm(_ context.Context, _ provider.Machine, _ string, keys []string) error {
	d.stagedKeys = d.stagedKeys || len(keys) > 0
	d.keys = keys
	d.published = len(keys) > 0
	return nil
}
func setupLinuxPool(t *testing.T) (*Engine, *poolTestDriver) {
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.bindProvider("incus"); err != nil {
		t.Fatal(err)
	}
	d := &poolTestDriver{Incus: &Incus{}, cpu: 4}
	e := NewEngine(Config{Provider: "incus", Domain: "one.test", PublicIP: poolTestNetwork.SSHHost, SSHMode: "direct", WarmPool: &WarmPoolConfig{Size: 1, Resources: poolTestSize}}, s, d)
	return e, d
}
func seedReadySpare(t *testing.T, e *Engine, d *poolTestDriver) provider.Machine {
	m, discard, err := e.nextSpare(t.Context())
	if err != nil || discard || m.ID == "" {
		t.Fatal(err, m)
	}
	d.items = []provider.Instance{{Machine: m, State: "running"}}
	e.pool.sessions[m.ID] = &warmSession{key: "dummy"}
	return m
}
func TestFailedWarmActivationWithdrawsSSH(t *testing.T) {
	e, d := setupLinuxPool(t)
	ctx := t.Context()
	seedReadySpare(t, e, d)
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	k, err := e.AddKey(Key{PublicKey: string(ssh.MarshalAuthorizedKey(signer.PublicKey()))})
	if err != nil {
		t.Fatal(err)
	}
	old := guestTransport
	guestTransport = old.Clone()
	defer func() { guestTransport = old }()
	guestTransport.DialContext = func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("welcome offline") }
	op, err := e.Submit(ctx, "create", "alpha", VM{Resources: poolTestSize})
	if err != nil || !op.Warm {
		t.Fatal(op, err)
	}
	e.drain(ctx)
	if d.stagedKeys || d.published || len(d.keys) != 0 {
		t.Fatal("published before readiness")
	}
	// Simulate a partial activation by an earlier release.
	d.keys = []string{k.PublicKey}
	d.published = true
	e.reconcile(ctx)
	if err = e.DeleteKey(k.ID); err != nil {
		t.Fatal(err)
	}
	e.syncAccess(ctx)
	var v VM
	if err = e.Store.Get("vm", "alpha", &v); err != nil {
		t.Fatal(err)
	}
	t.Log(v.State, v.Error, "pending", v.ActivationPending, "published", d.published, "retained keys", len(d.keys))
	if v.State != "error" || !v.ActivationPending || d.published || len(d.keys) != 0 {
		t.Fatal("revocation skipped after failed activation")
	}
}
func TestReconcileMissingSpare(t *testing.T) {
	e, d := setupLinuxPool(t)
	ctx := t.Context()
	m := seedReadySpare(t, e, d)
	d.items = nil
	e.reconcile(ctx)
	n, _, err := e.nextSpare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c, err := e.Capacity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	op, err := e.Submit(ctx, "create", "alpha", VM{Resources: poolTestSize})
	t.Log("missing", m.ID, "ready", c.WarmPool.Ready, "replacement", n.ID, "claimed", op.Warm)
	if err != nil || op.Warm || c.WarmPool.Ready != 0 || n.ID != m.ID {
		t.Fatal(err)
	}
}
func TestRefillDoesNotHoldEngineLock(t *testing.T) {
	e, d := setupLinuxPool(t)
	d.entered = make(chan bool)
	d.release = make(chan struct{})
	done := make(chan struct{})
	go func() { defer close(done); e.nextSpare(context.Background()) }()
	deadline := <-d.entered
	free := e.mu.TryLock()
	if free {
		e.mu.Unlock()
	}
	close(d.release)
	<-done
	t.Log("capacity deadline", deadline, "engine lock available", free)
	if !free || !deadline {
		t.Fatal("unbounded or serialized discovery")
	}
}

func TestSpareBackoffAndRetirement(t *testing.T) {
	e, _ := setupLinuxPool(t)
	e.pool.target.Size = 2
	m, _, err := e.nextSpare(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	attempt := func() {
		err := e.prepareSpare(t.Context(), m)
		if err == nil {
			t.Fatal("expected simulated failure")
		}
		e.finishSpare(m, false, err)
	}
	attempt()
	other, discard, err := e.nextSpare(t.Context())
	if err != nil || discard || other.ID == "" || other.ID == m.ID || other.IP == m.IP {
		t.Fatal("second slot blocked", other, err)
	}
	for i := 1; i <= 3; i++ {
		f := e.pool.failures[m.ID]
		f.retry = time.Time{}
		e.pool.failures[m.ID] = f
		next, discard, err := e.nextSpare(t.Context())
		if err != nil || next.ID != m.ID || discard != (i == 3) {
			t.Fatal(i, next, discard, err)
		}
		if !discard {
			attempt()
		}
	}
	e.finishSpare(m, true, errors.New("provider offline"))
	c, err := e.Capacity(t.Context())
	if err != nil || c.WarmPool.Total != 2 {
		t.Fatal("premature release", c, err)
	}
	e.finishSpare(m, true, nil)
	c, err = e.Capacity(t.Context())
	if err != nil || c.WarmPool.Total != 1 || c.Allocated != other.Resources {
		t.Fatal(c, err)
	}
}

func TestPoolFenceAndReservedNames(t *testing.T) {
	e, d := setupLinuxPool(t)
	m := seedReadySpare(t, e, d)
	var pin string
	if err := e.Store.Get("settings", "vm_provider", &pin); err != nil || pin != "incus/pool-v1" {
		t.Fatal(pin, err)
	}
	if err := e.Store.bindProvider("incus"); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.bindProvider("qemu"); err == nil {
		t.Fatal("provider switch accepted")
	}
	if _, err := e.Submit(t.Context(), "create", m.Name, VM{Resources: poolTestSize}); err == nil {
		t.Fatal("reserved name accepted")
	}
	d.items[0].State = "stopped"
	if op, err := e.Submit(t.Context(), "create", "alpha", VM{Resources: poolTestSize}); err != nil || op.Warm {
		t.Fatal("claimed stopped spare", op, err)
	}
}

func TestActiveQueueOrder(t *testing.T) {
	e, _ := setupLinuxPool(t)
	for i, status := range []string{"succeeded", "running", "failed", "pending"} {
		op := Operation{ID: []string{"c", "b", "d", "a"}[i], Status: status}
		if err := e.Store.Put("operation", op.ID, op); err != nil {
			t.Fatal(err)
		}
	}
	ops, err := e.Store.activeOperations()
	if err != nil || len(ops) != 2 || ops[0].ID != "b" || ops[1].ID != "a" {
		t.Fatal(ops, err)
	}
}

func TestBoundedAdminOutput(t *testing.T) {
	w := adminOutput{limit: 65}
	for range 1000 {
		if _, err := io.WriteString(&w, strings.Repeat("x", 300)); err != nil {
			t.Fatal(err)
		}
	}
	if !w.exceeded || w.buf.Len() != 65 {
		t.Fatal(w.buf.Len())
	}
}

type loginTransport func(*http.Request) (*http.Response, error)

func (r loginTransport) RoundTrip(q *http.Request) (*http.Response, error) { return r(q) }
func TestDeviceTokenApexLogin(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("ONE_PROFILE", dir+"/profile.json")
	t.Setenv("ONE_ENDPOINT", "")
	t.Setenv("ONE_TOKEN", "fake")
	i, err := prepareIdentity("", Profile{})
	if err != nil {
		t.Fatal(err)
	}
	if err = i.persist(); err != nil {
		t.Fatal(err)
	}
	prev := Profile{Endpoint: "https://one.personal", Domain: "one.personal", Identity: i.Path, Authority: i.Public}
	if err = saveProfile(prev); err != nil {
		t.Fatal(err)
	}
	if _, err = profileFleet(prev); err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = loginTransport(func(r *http.Request) (*http.Response, error) {
		data := `{"domain":"one.personal","ssh_mode":"tunnel"}`
		if r.URL.Path == "/api/v1/ssh/authority" {
			b, _ := json.Marshal(map[string]string{"authority": i.Public, "fingerprint": i.fingerprint()})
			data = string(b)
		}
		if r.URL.Path == "/api/v1/keys" {
			b, _ := json.Marshal([]Key{{PublicKey: i.Public}})
			data = string(b)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	err = RunCLI(t.Context(), []string{"login", "--endpoint", prev.Endpoint, "--token-env", "ONE_TOKEN", "--key", i.Path + ".pub"}, io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	p, err := readProfile()
	if err != nil {
		t.Fatal(err)
	}
	_, err = profileFleet(p)
	t.Log("post-login domain", p.Domain, "error", err)
	if err != nil || p.Domain != "one.personal" || p.Authority != i.Public {
		t.Fatal("device login lost SSH profile", err)
	}
}

func TestGatewayReadinessChecksBroker(t *testing.T) {
	for _, port := range []uint16{443, 8443} {
		s, _, _ := tunnelFixture(t)
		s.Engine.Config.HTTPSPort = port
		gateway := startTestBroker(t, s)
		c := s.Engine.Config
		for _, good := range []bool{true, false} {
			r := httptest.NewRequest("GET", "http://localhost/ready", nil)
			r.Host = c.httpsHost(c.dashboardName())
			want := 204
			if !good {
				r.Host = "other.test"
				want = 503
			}
			w := httptest.NewRecorder()
			gateway.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("gateway status %d, want %d", w.Code, want)
			}
		}
	}
}

func TestRestorePrePoolInventory(t *testing.T) {
	e, d := setupLinuxPool(t)
	ctx := t.Context()
	m := seedReadySpare(t, e, d)
	op, err := e.Submit(ctx, "create", "alpha", VM{Resources: m.Resources})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate the old controller writing back a missing logical VM and
	// adopting the same disk, plus another unclaimed disk, under runtime names.
	v := VM{ID: m.ID, Name: "alpha", State: "missing", Desired: "running", Resources: m.Resources}
	op.Status = "succeeded"
	if err = e.Store.Finish(v, op, false); err != nil {
		t.Fatal(err)
	}
	spare, _, err := e.nextSpare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d.items = append(d.items, provider.Instance{Machine: spare, State: "running"})
	for _, a := range d.items {
		if err = e.Store.Put("vm", a.Name, VM{ID: a.ID, Name: a.Name, State: "running", Resources: a.Resources}); err != nil {
			t.Fatal(err)
		}
	}
	e.reconcile(ctx)
	got, err := e.VMs()
	if err != nil || len(got) != 1 || got[0].Name != "alpha" || !got[0].Pooled || got[0].State != "running" {
		t.Fatal(got, err)
	}
	c, err := e.Capacity(ctx)
	if err != nil || c.Allocated.CPU != 2 {
		t.Fatal(c, err)
	}
	archived, err := records[VM](e.Store, "archived-pool-alias")
	if err != nil || len(archived) != 2 {
		t.Fatal(archived, err)
	}
}

func TestConcurrentAdmissionReservesOnce(t *testing.T) {
	e, d := setupLinuxPool(t)
	d.cpu = 1
	results := make(chan error, 2)
	for _, name := range []string{"first", "second"} {
		go func() { _, err := e.Submit(t.Context(), "create", name, VM{Resources: poolTestSize}); results <- err }()
	}
	a, b := <-results, <-results
	if (a == nil) == (b == nil) {
		t.Fatalf("expected exactly one reservation, got %v, %v", a, b)
	}
}
