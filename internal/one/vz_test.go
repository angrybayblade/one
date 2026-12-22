package one

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"metalfleet/provider"
)

func TestVZLifecycle(t *testing.T)     { testVZLifecycle(t, false) }
func TestVZWarmLifecycle(t *testing.T) { testVZLifecycle(t, true) }
func testVZLifecycle(t *testing.T, warm bool) {
	if runtime.GOOS != "darwin" || os.Getenv("ONE_TEST_VZ") != "1" {
		t.Skip("set ONE_TEST_VZ=1 on an Apple silicon Mac with Lima")
	}
	dir, err := os.MkdirTemp("/private/tmp", "one-vz-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Log("isolated state", dir)
	c := Config{DataDir: filepath.Join(dir, "data"), Provider: "vz", Domain: "one.test", SSHMode: "tunnel"}
	if warm {
		c.WarmPool = &WarmPoolConfig{Size: 1}
	}
	e, err := openEngine(c)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		e.Store.Close()
		if !t.Failed() {
			os.RemoveAll(dir)
		}
	}()
	d := e.Backend.(*vzDriver)
	ctx := t.Context()
	if cap, err := d.Capacity(ctx); err != nil || cap.Total.CPU < 1 || cap.FreeDisk < 1 {
		t.Fatal(cap, err)
	}
	v := VM{ID: id("vm"), Name: "playground", Resources: Resources{CPU: 1, Memory: 1024, Disk: 10}, Port: welcomePort}
	v.setNetwork(vzNetwork(1))
	apply := func(action string) {
		t.Helper()
		t.Log(action)
		if err := e.apply(ctx, Operation{ID: id("op"), Action: action}, &v); err != nil {
			t.Fatal(err)
		}
	}
	if warm {
		m, discard, err := e.nextSpare(ctx)
		if err != nil || discard {
			t.Fatal(m, err)
		}
		v.ID = m.ID
		v.setNetwork(m.Network)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		var spare provider.Machine
		if e.Store.Get(spareKind, v.ID, &spare) == nil {
			if _, err := d.apply(cleanup, provider.Change{Action: provider.Delete, Machine: spare}, true); err != nil {
				t.Error(err)
			}
		} else if _, err := d.Apply(cleanup, provider.Change{Action: provider.Delete, Machine: v.machine()}); err != nil {
			t.Error(err)
			return
		}
	}()

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	if warm {
		m := v.machine()
		m.Name = poolName(m.ID)
		if err = e.prepareSpare(ctx, m); err != nil {
			t.Fatal(err)
		}
		if got, err := d.Inventory(ctx); err != nil || len(got) != 0 {
			t.Fatal(got, err)
		}
		if _, err = e.AddKey(Key{PublicKey: key}); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		op, err := e.Submit(ctx, "create", v.Name, v)
		if err != nil || !op.Warm {
			t.Fatal(op, err)
		}
		e.drain(ctx)
		t.Log("warm create", time.Since(start))
		if err = e.Store.Get("vm", v.Name, &v); err != nil || v.State != "running" || v.ActivationPending || v.ID != m.ID {
			t.Fatal(v, err)
		}
		// Replay the durable state left by an interruption after delivery
		// of the certificate but before Finish. No cached session remains.
		v.ActivationPending = true
		v.State = "creating"
		op.Status = "running"
		if err = e.Store.Put("vm", v.Name, v); err != nil {
			t.Fatal(err)
		}
		if err = e.Store.Put("operation", op.ID, op); err != nil {
			t.Fatal(err)
		}
		e.recover(ctx)
		e.drain(ctx)
		if err = e.Store.Get("vm", v.Name, &v); err != nil || v.ActivationPending || v.ID != m.ID {
			t.Fatal(v, err)
		}
		e.accessStatus(&v)
		if !v.SSHReady {
			t.Fatal(v.AccessError)
		}
	} else {
		apply("create")
		apply("create")
		if err = e.syncSSH(ctx, v, []string{key}, true); err != nil {
			t.Fatal(err)
		}
	}
	check := func() {
		t.Helper()
		_, dial, err := d.sshInventory(ctx)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := dial(ctx, v.machine())
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		raw.SetDeadline(time.Now().Add(15 * time.Second))
		checker := ssh.CertChecker{IsHostAuthority: func(k ssh.PublicKey, _ string) bool {
			return string(k.Marshal()) == string(e.authority.Signer.PublicKey().Marshal())
		}}
		conn, ch, req, err := ssh.NewClientConn(raw, net.JoinHostPort(v.Name+"."+c.Domain, "22"), &ssh.ClientConfig{User: "fleet", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: checker.CheckHostKey, HostKeyAlgorithms: []string{ssh.CertAlgoED25519v01}})
		if err != nil {
			t.Fatal(err)
		}
		client := ssh.NewClient(conn, ch, req)
		defer client.Close()
		out, err := readAdmin(ctx, client, "set -e; command -v rsync >/dev/null; hostname; id -u; blockdev --getsize64 /dev/vda", "", 4096)
		if err != nil || out != fmt.Sprintf("%s\n0\n%d\n", v.Name, v.Resources.Disk<<30) {
			t.Fatal(out, err)
		}
	}
	check()
	apply("stop")
	v.Resources.Disk = 11
	v.Resources.Memory = 1280
	apply("resize")
	items, err := d.Inventory(ctx)
	if err != nil || len(items) != 1 || items[0].Resources != v.Resources || items[0].State != "stopped" {
		t.Fatal(items, err)
	}
	apply("start")
	check()
	apply("restart")
	check()
	if err = d.SyncKeys(ctx, v.machine(), nil); err != nil {
		t.Fatal(err)
	}
	apply("delete")
	apply("delete")
	if items, err = d.Inventory(ctx); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
}

func TestVZNetworkAndOwnership(t *testing.T) {
	d := &vzDriver{}
	n, err := d.PlanNetwork(t.Context(), []provider.Network{vzNetwork(1), vzNetwork(3)})
	if err != nil || n != vzNetwork(2) || n.SSHPort != 0 || n.SSHHost != "" {
		t.Fatal(n, err)
	}
	m := provider.Machine{Name: "playground", ID: id("vm"), Network: n, Resources: Resources{CPU: 1, Memory: 1024, Disk: 10}}
	raw, err := vzSpec(provider.Change{Machine: m, CloudInit: "#cloud-config"}, false)
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Param       map[string]string
		Mounts      []string
		Plain       bool
		NetworkOpts map[string]bool
		SSH         map[string]bool
	}
	if err = json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	if !spec.Plain || spec.Mounts == nil || len(spec.Mounts) != 0 || spec.NetworkOpts["hostLoopback"] || spec.SSH["loadDotSSHPubKeys"] {
		t.Fatal("unexpected host exposure")
	}
	i := vzInfo{Name: poolName(m.ID), Status: "Running", VMType: "vz", Arch: "aarch64", CPUs: 1, Memory: 1 << 30, Disk: 10 << 30}
	i.Config.Param = spec.Param
	actual, err := i.instance()
	if err != nil || actual.Machine != m || actual.State != "running" {
		t.Fatal(actual, err)
	}
	for k, bad := range map[string]string{"oneID": id("vm"), "oneName": "../../x", "oneIP": vzNetwork(3).IP, "oneSlot": "-1", "oneSecret": ""} {
		prev := spec.Param[k]
		spec.Param[k] = bad
		if _, err = i.instance(); err == nil {
			t.Errorf("accepted incorrect %s", k)
		}
		spec.Param[k] = prev
	}
	i.SSHAddress = "192.0.2.1"
	i.SSHLocalPort = 22
	if _, err = i.dial(t.Context()); err == nil || !strings.Contains(err.Error(), "private Lima") {
		t.Errorf("expected non-loopback address to fail before dialing: %v", err)
	}
}

func TestVZProvisioningProof(t *testing.T) {
	secret, key := randomToken(), "ssh-ed25519 test"
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(key))
	proof := hex.EncodeToString(mac.Sum(nil)) + "\n"
	if !vzProof(secret, key, proof) || vzProof(randomToken(), key, proof) || vzProof(secret, key+"x", proof) || vzProof(secret, key, "") {
		t.Fatal("proof must bind the host key and instance")
	}
}

func TestDeploymentValidation(t *testing.T) {
	for _, args := range [][]string{
		{"--host", "-oProxyCommand", "--domain", "one.personal", "--public-ip", "10.8.0.3"},
		{"--host", "mac", "--domain", "*.personal", "--public-ip", "10.8.0.3"},
		{"--host", "mac", "--domain", "one.localhost", "--public-ip", "10.8.0.3"},
		{"--host", "mac", "--domain", "one.personal", "--public-ip", "0.0.0.0"},
		{"--host", "mac", "--domain", "one.personal", "--public-ip", "10.8.0.3", "--https-port", "22"},
		{"--host", "mac", "--domain", "one.personal", "--public-ip", "10.8.0.3", "--ssh-mode", "direct"},
		{"--host", "mac", "--domain", "one.personal", "--public-ip", "10.8.0.3", "--dns", "cloudflare"},
	} {
		t.Setenv("PATH", t.TempDir())
		if err := RunCLI(t.Context(), append([]string{"up", "playground", "--provider", "vz"}, args...), io.Discard, io.Discard); err == nil || strings.Contains(err.Error(), "SSH installation failed") {
			t.Fatalf("expected rejection before SSH for %v: %v", args, err)
		}
	}
}
