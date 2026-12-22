package one

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"metalfleet/provider"
)

// Run only on a disposable, prepared Linux host with no managed machines.
func TestLinuxWarmLifecycle(t *testing.T) {
	name := os.Getenv("ONE_TEST_WARM_DRIVER")
	if name != "incus" && name != "firecracker" && name != "qemu" {
		t.Skip("set ONE_TEST_WARM_DRIVER on an empty, prepared Linux host")
	}
	cfg := Config{Provider: name, Domain: "one.test", DataDir: filepath.Join(t.TempDir(), "data"), PublicIP: os.Getenv("ONE_TEST_WARM_IP"), SSHMode: os.Getenv("ONE_TEST_WARM_MODE"), WarmPool: &WarmPoolConfig{Size: 1}}
	if cfg.SSHMode == "" {
		cfg.SSHMode = "tunnel"
	}
	e, err := openEngine(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Store.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	if items, err := e.Backend.Inventory(ctx); err != nil || len(items) != 0 {
		t.Fatal("need an empty test host", err, len(items))
	}
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.AddKey(Key{PublicKey: string(ssh.MarshalAuthorizedKey(signer.PublicKey()))}); err != nil {
		t.Fatal(err)
	}
	prepare := func() provider.Machine {
		t.Helper()
		m, discard, err := e.nextSpare(ctx)
		if err != nil || discard || !m.Pooled {
			t.Fatal(m, discard, err)
		}
		t.Cleanup(func() {
			cleanup, stop := context.WithTimeout(context.Background(), 2*time.Minute)
			defer stop()
			if _, err := e.Backend.Apply(cleanup, provider.Change{Action: provider.Delete, Machine: m}); err != nil {
				t.Error(err)
			}
		})
		if err = e.prepareSpare(ctx, m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	spare := prepare()
	e.reconcile(ctx)
	if vms, err := e.VMs(); err != nil || len(vms) > 0 || e.health != "" {
		t.Fatal(vms, err, e.health)
	}
	raw, err := e.Backend.Inventory(ctx)
	if err != nil || len(raw) != 1 || !raw[0].Pooled || raw[0].ID != spare.ID {
		t.Fatal(raw, err)
	}
	run := func(action string, input VM) Operation {
		t.Helper()
		start := time.Now()
		op, err := e.Submit(ctx, action, "speed", input)
		if err != nil {
			t.Fatal(err)
		}
		e.drain(ctx)
		if err = e.Store.Get("operation", op.ID, &op); err != nil || op.Status != "succeeded" {
			t.Fatal(op, err)
		}
		t.Log(action, time.Since(start))
		return op
	}
	if !run("create", VM{Resources: spare.Resources}).Warm {
		t.Fatal("missed spare")
	}
	check := func() {
		t.Helper()
		e.reconcile(ctx)
		items, err := e.inventory(ctx)
		if err != nil || len(items) != 1 || items[0].Name != "speed" || items[0].ID != spare.ID || items[0].State != "running" {
			t.Fatal(items, err)
		}
		var vm VM
		if err := e.Store.Get("vm", "speed", &vm); err != nil || vm.machine().Name != spare.Name || vm.ActivationPending {
			t.Fatal(vm, err)
		}
		e.accessStatus(&vm)
		if !vm.SSHReady {
			t.Fatal(vm)
		}
		host, err := e.pool.driver.HostKey(ctx, vm.machine())
		if err != nil {
			t.Fatal(err)
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(host))
		if err != nil {
			t.Fatal(err)
		}
		verify := ssh.FixedHostKey(key)
		algorithm := ssh.KeyAlgoED25519
		if cfg.tunnels() {
			checker := ssh.CertChecker{IsHostAuthority: func(k ssh.PublicKey, _ string) bool {
				return string(k.Marshal()) == string(e.authority.Signer.PublicKey().Marshal())
			}}
			verify = checker.CheckHostKey
			algorithm = ssh.CertAlgoED25519v01
		}
		conn, err := net.DialTimeout("tcp", vm.IP+":22", 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(10 * time.Second))
		c, ch, req, err := ssh.NewClientConn(conn, "speed.one.test:22", &ssh.ClientConfig{User: "fleet", HostKeyCallback: verify, HostKeyAlgorithms: []string{algorithm}, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}})
		if err != nil {
			t.Fatal(err)
		}
		client := ssh.NewClient(c, ch, req)
		defer client.Close()
		session, err := client.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		out, err := session.Output("grep -q '<h1>speed</h1>' /usr/local/share/one-welcome/index.html && hostname")
		if err != nil || strings.TrimSpace(string(out)) != "speed" {
			t.Fatal(string(out), err)
		}
	}
	check()
	other := prepare()
	if other.ID == spare.ID || other.IP == spare.IP {
		t.Fatal("refill reused an assignment")
	}
	check()
	run("stop", VM{})
	run("start", VM{})
	check()
	run("delete", VM{})
	if err = e.applySpare(ctx, provider.Change{Machine: other, Action: provider.Delete}); err != nil {
		t.Fatal(err)
	}
	if items, err := e.Backend.Inventory(ctx); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
}
