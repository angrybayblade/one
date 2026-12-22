package one

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"metalfleet/provider"
)

func TestWarmPoolConfig(t *testing.T) {
	f := filepath.Join(t.TempDir(), "deployment.json")
	if err := os.WriteFile(f, []byte(`{"provider":"vz","warm_pool":{"size":1}}`), 0600); err != nil {
		t.Fatal(err)
	}
	var o InstallOptions
	if err := o.loadDefaults(f); err != nil {
		t.Fatal(err)
	}
	c := Config{Provider: o.Provider, WarmPool: o.WarmPool}
	if _, err := c.selectProvider(); err != nil || c.WarmPool == nil || c.WarmPool.Size != 1 || c.WarmPool.Resources != (Resources{CPU: 1, Memory: 1024, Disk: 10}) {
		t.Fatal(c, err)
	}
	for _, bad := range []Config{
		{Provider: "demo", WarmPool: c.WarmPool},
		{Provider: "vz", WarmPool: &WarmPoolConfig{Size: -1}},
		{Provider: "vz", WarmPool: &WarmPoolConfig{Size: 1, Resources: Resources{CPU: 1}}},
	} {
		if _, err := bad.selectProvider(); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
}

// Use the VZ planner and a deterministic capacity without requiring Lima.
type poolBackend struct{ *vzDriver }

func (poolBackend) Capacity(ctx context.Context) (provider.Capacity, error) {
	return DemoBackend{}.Capacity(ctx)
}

func TestWarmSpareHandoff(t *testing.T) {
	ctx := t.Context()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	d := &vzDriver{store: store}
	r := Resources{CPU: 1, Memory: 1024, Disk: 10}
	c := Config{Provider: "vz", SSHMode: "tunnel", Domain: "one.test", WarmPool: &WarmPoolConfig{Size: 1, Resources: r}}
	e := NewEngine(c, store, d)
	e.Backend = poolBackend{d}
	m, drop, err := e.nextSpare(ctx)
	if err != nil || drop || m.Slot != 1 {
		t.Fatal(m, err)
	}
	// A disabled pool may discard an unclaimed reservation, even if it was
	// still being provisioned at shutdown.
	disabled := NewEngine(Config{Provider: "vz"}, store, d)
	if got, drop, err := disabled.nextSpare(ctx); err != nil || !drop || got != m {
		t.Fatal(got, drop, err)
	}
	if s, err := e.pickSpare(r); err != nil || s.ID != "" {
		t.Fatal("claimed incomplete guest", s, err)
	}
	e.pool.sessions[m.ID] = &warmSession{}
	info := vzInfo{Name: poolName(m.ID), Status: "Running", VMType: "vz", Arch: "aarch64", CPUs: 1, Memory: 1 << 30, Disk: 10 << 30}
	info.Config.Param = map[string]string{"onePool": "true", "oneID": m.ID, "oneName": m.Name, "oneSecret": randomToken(), "oneIP": m.IP, "oneSlot": "1"}
	if _, hidden, err := d.resolve(info); err != nil || !hidden {
		t.Fatal(hidden, err)
	}
	if _, err = e.Submit(ctx, "create", "bad", VM{Resources: r, PublicKey: "unapproved"}); err == nil {
		t.Fatal("accepted invalid key")
	}
	if cap, err := e.Capacity(ctx); err != nil || cap.Allocated != r || cap.WarmPool.Ready != 1 {
		t.Fatal(cap, err)
	}
	other := r
	other.CPU++
	cold, err := e.Submit(ctx, "create", "other", VM{Resources: other})
	if err != nil || cold.Warm {
		t.Fatal(cold, err)
	}
	var v VM
	if err = store.Get("vm", "other", &v); err != nil || v.Slot != 2 {
		t.Fatal(v, err)
	}
	op, err := e.Submit(ctx, "create", "first", VM{Resources: r})
	if err != nil || !op.Warm {
		t.Fatal(op, err)
	}
	if err = store.Get("vm", "first", &v); err != nil || v.ID != m.ID || !v.ActivationPending || v.Slot != 1 {
		t.Fatal(v, err)
	}
	if err = store.Schedule(v, op); err == nil {
		t.Fatal("assigned one disk twice")
	}
	if got, hidden, err := d.resolve(info); err != nil || hidden || got.Name != v.Name || got.ID != v.ID {
		t.Fatal(got, hidden, err)
	}
	if cap, err := e.Capacity(ctx); err != nil || cap.Allocated.CPU != 3 || cap.WarmPool.Ready != 0 || cap.WarmPool.Total != 0 {
		t.Fatal(cap, err)
	}
	if _, drop, err := disabled.nextSpare(ctx); err != nil || drop {
		t.Fatal("discarded bound disk")
	}
	second, err := e.Submit(ctx, "create", "second", VM{Resources: r})
	if err != nil || second.Warm {
		t.Fatal(second, err)
	}
	refill, drop, err := e.nextSpare(ctx)
	if err != nil || drop || refill.ID == m.ID || refill.Slot != 4 {
		t.Fatal(refill, err)
	}
	op.Status = "succeeded"
	if err = store.Finish(v, op, false); err != nil {
		t.Fatal(err)
	}
	wait, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if got := e.waitOperation(wait, Operation{ID: op.ID}); got.Status != "succeeded" || wait.Err() != nil {
		t.Fatal(got)
	}
	if err = store.Finish(v, op, true); err != nil {
		t.Fatal(err)
	}
	var binding string
	if !errors.Is(store.Get(bindingKind, m.ID, &binding), sql.ErrNoRows) {
		t.Fatal("binding survived deletion")
	}
}

// Exercise the real background worker, the HTTP wait preference, and drain
// of a disabled pool in an isolated Lima home.
func TestVZWarmRefill(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("ONE_TEST_VZ") != "1" {
		t.Skip("set ONE_TEST_VZ=1 on an Apple silicon Mac with Lima")
	}
	root, err := os.MkdirTemp("/private/tmp", "one-fill-")
	if err != nil {
		t.Fatal(err)
	}
	t.Log("isolated state", root)
	cfg := Config{Provider: "vz", DataDir: filepath.Join(root, "data"), Domain: "one.test", SSHMode: "tunnel", WarmPool: &WarmPoolConfig{Size: 1}}
	e, err := openEngine(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Store.Close()
	d := e.Backend.(*vzDriver)
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		items, err := d.list(cleanup)
		if err != nil {
			t.Error(err)
			return
		}
		for _, i := range items {
			if i.Config.Param["onePool"] != "true" || i.Name != poolName(i.Config.Param["oneID"]) {
				t.Error("unexpected test guest")
				return
			}
			if _, err := d.run(cleanup, nil, "delete", "--force", i.Name); err != nil {
				t.Error(err)
				return
			}
		}
		if !t.Failed() {
			os.RemoveAll(root)
		}
	}()
	s := NewServer(e)
	_, token, err := s.Bootstrap()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	done := make(chan struct{})
	go func() { defer close(done); e.Run(ctx) }()
	stop := func() { cancel(); <-done }
	defer stop()
	waitReady := func() {
		t.Helper()
		for {
			cap, err := e.Capacity(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if cap.WarmPool.LastError != "" {
				t.Fatal(cap.WarmPool.LastError)
			}
			if cap.WarmPool.Ready == 1 {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
	waitReady()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "https://"+cfg.dashboardName()+"/api/v1/vms", strings.NewReader(`{"name":"speed","resources":{"cpu":1,"memory_mib":1024,"disk_gib":10}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Prefer", "wait=1")
	w := httptest.NewRecorder()
	start := time.Now()
	s.ServeHTTP(w, req)
	t.Log("POST /vms", time.Since(start))
	var op Operation
	if err = json.Unmarshal(w.Body.Bytes(), &op); err != nil || w.Code != 202 || !op.Warm || op.Status != "succeeded" {
		t.Fatal(w.Code, w.Body.String(), err)
	}
	waitReady()
	t.Log("ready again", time.Since(start))
	stop()
	vms, err := e.VMs()
	if err != nil || len(vms) != 1 || vms[0].Name != "speed" {
		t.Fatal(vms, err)
	}
	cfg.WarmPool = nil
	off := NewEngine(cfg, e.Store, d)
	m, discard, err := off.nextSpare(t.Context())
	if err != nil || !discard || m.ID == vms[0].ID {
		t.Fatal(m, discard, err)
	}
	if _, err = d.apply(t.Context(), provider.Change{Action: provider.Delete, Machine: m}, true); err != nil {
		t.Fatal(err)
	}
	items, err := d.Inventory(t.Context())
	if err != nil || len(items) != 1 || items[0].ID != vms[0].ID || items[0].State != "running" {
		t.Fatal(items, err)
	}
}

func TestBundledWarmConfig(t *testing.T) {
	for _, name := range []string{"firecracker", "qemu", "incus", "vz"} {
		c := Config{Provider: name, WarmPool: &WarmPoolConfig{Size: 1}}
		if _, err := c.selectProvider(); err != nil || c.WarmPool.Resources != (Resources{CPU: 1, Memory: 1024, Disk: 10}) {
			t.Fatal(name, c, err)
		}
		if name != "vz" {
			c.WarmPool.Size = 100
			if _, err := c.selectProvider(); err == nil {
				t.Fatal("accepted oversized pool for", name)
			}
		}
	}
}

type linuxPoolFixture struct {
	*Incus
	items []provider.Instance
}

func (d linuxPoolFixture) Inventory(context.Context) ([]provider.Instance, error) {
	return d.items, nil
}

func TestLinuxPoolIdentity(t *testing.T) {
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	m := provider.Machine{ID: id("vm"), Pooled: true, Resources: Resources{CPU: 1, Memory: 1024, Disk: 10}, Network: provider.Network{IP: "10.10.0.101"}}
	m.Name = poolName(m.ID)
	if err = store.Put(spareKind, m.ID, m); err != nil {
		t.Fatal(err)
	}
	d := linuxPoolFixture{&Incus{Private: true}, []provider.Instance{{Machine: m, State: "running"}}}
	c := Config{Provider: "incus", Domain: "one.test", SSHMode: "tunnel", WarmPool: &WarmPoolConfig{Size: 1, Resources: m.Resources}}
	e := NewEngine(c, store, d)
	ctx := t.Context()
	e.reconcile(ctx)
	if got, err := e.VMs(); err != nil || len(got) != 0 || e.health != "" {
		t.Fatal(got, err, e.health)
	}
	e.pool.sessions[m.ID] = &warmSession{}
	op, err := e.Submit(ctx, "create", "alpha", VM{Resources: m.Resources})
	if err != nil || !op.Warm {
		t.Fatal(op, err)
	}
	// No in-memory session survives restart. The assigned guest must still
	// resolve to the requested name, even with the pool now disabled.
	c.WarmPool = nil
	e = NewEngine(c, store, d)
	e.recover(ctx)
	got, err := e.inventory(ctx)
	if err != nil || len(got) != 1 || got[0].Name != "alpha" || got[0].ID != m.ID {
		t.Fatal(got, err)
	}
	var v VM
	if err = store.Get("vm", "alpha", &v); err != nil || !v.ActivationPending || v.machine() != m {
		t.Fatal(v, err)
	}
	if err = e.applySpare(ctx, provider.Change{Machine: m, Action: provider.Delete}); err == nil {
		t.Fatal("discarded an assigned guest")
	}
	d.items[0].Name = "unrelated"
	if _, err = e.inventory(ctx); err == nil {
		t.Fatal("accepted a mismatched runtime identity")
	}
}
