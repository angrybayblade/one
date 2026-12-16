package one

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"metalfleet/provider"
	"metalfleet/provider/providertest"
)

func TestProviderLifecycle(t *testing.T) {
	const host = "203.0.113.1"
	m := provider.Machine{ID: "vm-test", Name: "plug-test", Resources: Resources{CPU: 1, Memory: 1024, Disk: 10},
		Network: provider.Network{IP: "10.42.0.101", SSHHost: host, SSHPort: 2201}}
	data, err := guestUserData(VM{Name: m.Name})
	if err != nil {
		t.Fatal(err)
	}
	create := provider.Change{OperationID: "op-test", Machine: m, CloudInit: data}
	grown := Resources{CPU: 2, Memory: 2048, Disk: 20}
	t.Run("demo", func(t *testing.T) {
		e, err := openEngine(Config{Provider: "demo", PublicIP: host, DataDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		defer e.Store.Close()
		providertest.Lifecycle(t, e.Backend, create, grown)
	})
	t.Run("incus", func(t *testing.T) {
		// Stateful process boundary fixture. The real driver builds every command.
		dir := t.TempDir()
		t.Setenv("ONE_FIXTURE", dir)
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		for cmd, body := range map[string]string{"incus": incusLifecycleFixture, "df": "#!/bin/sh\necho Filesystem blocks Used Available\necho /disk 500000000 1000000 499000000\n"} {
			if err := os.WriteFile(filepath.Join(dir, cmd), []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
		}
		providertest.Lifecycle(t, &Incus{PublicIP: host}, create, grown)
		create.SSHHost = ""
		create.SSHPort = 0
		checkTunnelDriver(t, dir, &Incus{Private: true}, create)
		if _, err := os.Stat(filepath.Join(dir, "sshproxy")); !os.IsNotExist(err) {
			t.Fatal("tunnel published Incus proxy")
		}
	})
}

const incusLifecycleFixture = `#!/bin/sh
set -eu
cd "$ONE_FIXTURE"
if [ "$2" = query ]; then shift; else shift 3; test "$1" != query; fi
case "$1" in
profile) echo aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa ;;
query) echo '{"cpu":{"total":8},"memory":{"total":34359738368}}' ;;
network) echo '10.42.0.1/24' ;;
info) test -f state ;;
init) test ! -e state; cat > init.json
      echo Stopped > state; echo 1 > cpu; echo 1024MiB > mem; echo 10GiB > disk ;;
start) echo Running > state ;;
stop) echo Stopped > state ;;
exec) case "$*" in
 *ssh_host_ed25519_key.pub) cat host.pub ;;
 *one-host-cert.pub*) cat > host-cert.pub ;;
 *) cat >/dev/null ;;
 esac ;;
delete) rm state ;;
list) if test ! -f state; then echo '[]'; exit; fi
      printf '[{"name":"plug-test","status":"%s","expanded_config":{"user.one.id":"vm-test","limits.cpu":"%s","limits.memory":"%s","user.metalfleet.ssh-port":"2201"},"expanded_devices":{"root":{"size":"%s"},"eth0":{"ipv4.address":"10.42.0.101"}}}]' "$(cat state)" "$(cat cpu)" "$(cat mem)" "$(cat disk)" ;;
config) case "$*" in
  'config get plug-test user.one.id') echo vm-test ;;
  'config get plug-test user.one.restart') if test -e restart; then cat restart; fi ;;
  *user.one.restart=*) echo "${4#*=}" > restart ;;
  *limits.cpu=*) echo "${4#*=}" > cpu; echo "${5#*=}" > mem ;;
  'config device list plug-test') if test -e sshproxy; then echo fleet-ssh; fi ;;
  'config device remove plug-test fleet-ssh') rm sshproxy ;;
  'config device add plug-test fleet-ssh proxy nat=true listen=tcp:203.0.113.1:2201 connect=tcp:10.42.0.101:22') touch sshproxy ;;
  'config device set'*) echo "${6#*=}" > disk ;;
  *) exit 1 ;;
  esac ;;
*) exit 1 ;;
esac
`

// A driver with no NetworkPlanner can discover its endpoints during creation.
type assignedDriver struct {
	provider.Driver
	changes []provider.Change
}

func (d *assignedDriver) Apply(ctx context.Context, c provider.Change) (provider.Network, error) {
	d.changes = append(d.changes, c)
	if c.Action == provider.Create {
		c.Network = provider.Network{IP: "10.0.4.2", SSHHost: "203.0.113.21", SSHPort: 22}
	}
	return d.Driver.Apply(ctx, c)
}

func TestProviderIntegration(t *testing.T) {
	// Route the simulated guest through a local listener. The gateway still
	// has to address the provider-assigned IP on the welcome port.
	guest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "10.0.4.2:18080" || r.Method != http.MethodHead {
			t.Errorf("unexpected guest probe: %s %s", r.Method, r.Host)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(guest.Close)
	original := guestTransport
	guestTransport = original.Clone()
	guestTransport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, guest.Listener.Addr().String())
	}
	t.Cleanup(func() {
		guestTransport.CloseIdleConnections()
		guestTransport = original
	})
	var driver *assignedDriver
	providers["assigned"] = providerDefinition{Label: "Assigned", Resize: provider.ResizeUnsupported, Open: func(c Config, s *Store) (provider.Driver, error) {
		driver = &assignedDriver{Driver: DemoBackend{store: s, publicIP: c.PublicIP}}
		return driver, nil
	}}
	t.Cleanup(func() { delete(providers, "assigned") })
	config := Config{Provider: "assigned", PublicIP: "203.0.113.1", Domain: "example.test", DataDir: t.TempDir()}
	e, err := openEngine(config)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Store.Close()
	ctx := t.Context()
	op, err := e.Submit(ctx, "create", "alpha", VM{Resources: Resources{CPU: 1, Memory: 1024, Disk: 10}})
	if err != nil {
		t.Fatal(err)
	}
	var pending VM
	if err := e.Store.Get("vm", "alpha", &pending); err != nil {
		t.Fatal(err)
	}
	if pending.ID == "" || pending.SSHPort != 0 {
		t.Fatal(pending)
	}

	// Simulate a crash after the provider created the VM and before the queue commit.
	if err := e.apply(ctx, op, &pending); err != nil {
		t.Fatal(err)
	}
	op.Status = "running"
	if err := e.Store.Put("operation", op.ID, op); err != nil {
		t.Fatal(err)
	}
	e.recover(ctx)
	e.drain(ctx)
	var vm VM
	if err := e.Store.Get("vm", "alpha", &vm); err != nil {
		t.Fatal(err)
	}
	if len(driver.changes) != 2 || driver.changes[0] != driver.changes[1] || driver.changes[0].OperationID != op.ID || vm.ID != pending.ID {
		t.Fatal("replay changed identity or bootstrap")
	}
	if vm.IP != "10.0.4.2" || vm.SSHCommand != "ssh -p 22 fleet@203.0.113.21" {
		t.Fatal(vm)
	}
	if _, err := e.Submit(ctx, "resize", "alpha", vm); err == nil || !strings.Contains(err.Error(), "does not support") {
		t.Fatal(err)
	}
	if _, err := e.Submit(ctx, "share", "alpha", VM{Port: 8000, Visibility: "public"}); err != nil {
		t.Fatal(err)
	}
	e.drain(ctx)
	if len(driver.changes) != 2 {
		t.Fatal("app sharing reached the VM driver")
	}
	config.Provider = "incus"
	if other, err := openEngine(config); err == nil {
		other.Store.Close()
		t.Fatal("provider switch on existing data accepted")
	}
}

func TestSelectProvider(t *testing.T) {
	for _, tc := range []struct {
		c    Config
		want string
	}{
		{Config{}, "incus"}, {Config{Demo: true}, "demo"}, {Config{Provider: "demo"}, "demo"},
		{Config{Demo: true, Provider: "incus"}, ""}, {Config{Provider: "unknown"}, ""},
	} {
		_, err := tc.c.selectProvider()
		if (err == nil) != (tc.want != "") || (err == nil && (tc.c.Provider != tc.want || tc.c.Demo != (tc.want == "demo"))) {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
	for _, name := range []string{"unknown", "demo"} {
		err := RunCLI(t.Context(), []string{"up", "alpha", "--host", "root@host", "--domain", "example.test", "--provider", name}, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "provider") {
			t.Fatal(err)
		}
	}
}

func TestLegacyDemoInventoryMigration(t *testing.T) {
	c := Config{Demo: true, DataDir: t.TempDir(), PublicIP: "203.0.113.5"}
	s, err := OpenStore(c.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	vm := VM{ID: "vm-old", Name: "old", State: "stopped", Desired: "stopped", IP: "10.42.0.101", SSHPort: 2201, Port: 80, Resources: Resources{CPU: 1, Memory: 1024, Disk: 10}}
	if err := s.Put("vm", vm.Name, vm); err != nil {
		t.Fatal(err)
	}
	s.Close()
	e, err := openEngine(c)
	if err != nil {
		t.Fatal(err)
	}
	e.reconcile(t.Context())
	var saved VM
	if err := e.Store.Get("vm", vm.Name, &saved); err != nil || saved.ID != vm.ID || saved.SSHHost != c.PublicIP || saved.Port != 80 || saved.State != "stopped" {
		t.Fatal(saved, err)
	}
	if _, err := e.Backend.Apply(t.Context(), provider.Change{OperationID: "op-delete", Action: provider.Delete, Machine: vm.machine()}); err != nil {
		t.Fatal(err)
	}
	e.Store.Close()
	e, err = openEngine(c)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Store.Close()
	all, err := e.Backend.Inventory(t.Context())
	if err != nil || len(all) != 0 {
		t.Fatal("deleted runtime was resurrected", err)
	}
}

func checkTunnelDriver(t *testing.T, dir string, d provider.Driver, change provider.Change) {
	t.Helper()
	ctx := t.Context()
	pub := testPublicKey(t)
	if err := os.WriteFile(filepath.Join(dir, "host.pub"), []byte(pub), 0600); err != nil {
		t.Fatal(err)
	}
	change.Action = provider.Create
	n, err := d.Apply(ctx, change)
	if err != nil || n.SSHHost != "" || n.SSHPort != 0 || n.IP != change.IP {
		t.Fatal("private allocation", n, err)
	}
	if err = d.SyncKeys(ctx, change.Machine, []string{testPublicKey(t)}); err != nil {
		t.Fatal(err)
	}

	enrollment := d.(provider.HostEnrollment)
	got, err := enrollment.HostKey(ctx, change.Machine)
	if err != nil || strings.TrimSpace(got) != pub {
		t.Fatal("enrollment", err)
	}
	if err = enrollment.InstallCertificate(ctx, change.Machine, "certificate"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "host-cert.pub"))
	if err != nil || string(raw) != "certificate" {
		t.Fatal("certificate delivery", err)
	}
	other := change.Machine
	other.ID = "substituted"
	if _, err = enrollment.HostKey(ctx, other); err == nil {
		t.Fatal("read mismatched identity")
	}
	if err = enrollment.InstallCertificate(ctx, other, "other"); err == nil {
		t.Fatal("installed on mismatched identity")
	}
}
