package one

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"metalfleet/provider"
	"metalfleet/provider/providertest"
)

func TestBundledVMMContract(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("fixture needs python3")
	}
	root := t.TempDir()
	t.Setenv("ONE_PROVIDER_DIR", root)
	t.Setenv("PYTHONDONTWRITEBYTECODE", "1")
	for _, name := range []string{"firecracker", "qemu"} {
		t.Run(name, func(t *testing.T) {
			c := Config{Provider: name, PublicIP: "203.0.113.1", DataDir: t.TempDir()}
			def, err := c.selectProvider()
			if err != nil {
				t.Fatal(err)
			}
			files, err := def.Package.files(name, "amd64", def)
			if err != nil {
				t.Fatal(err)
			}
			if len(files["providers/"+name+"/egress-guest.py"]) == 0 {
				t.Fatal("packaged runtime is missing the helper required by boot and enrollment")
			}
			dir := filepath.Join(root, name)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(dir, "runtime.py")
			if err := os.WriteFile(source, files["providers/"+name+"/driver"], 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("ONE_TEST_DRIVER", source)
			fixture, err := os.ReadFile("testdata/vmm_fixture.py")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "driver"), fixture, 0700); err != nil {
				t.Fatal(err)
			}
			driver, err := def.Open(c, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := driver.(provider.EgressInstaller); !ok {
				t.Fatal("bundled runtime lost its enrollment capability")
			}
			machine := provider.Machine{ID: id("vm"), Name: "contract", Resources: Resources{CPU: 1, Memory: 1024, Disk: 10}, Network: provider.Network{Slot: 1, IP: "10.231.0.2", SSHHost: c.PublicIP, SSHPort: 2201}}
			providertest.Lifecycle(t, driver, provider.Change{Machine: machine, OperationID: "op-create", CloudInit: "#cloud-config\n"}, Resources{CPU: 2, Memory: 2048, Disk: 11})
			forward, err := os.ReadFile(filepath.Join(c.DataDir, "forwarding"))
			if err != nil || string(forward) != "one:"+machine.ID+":empty" {
				t.Fatal("unexpected external SSH state after clearing keys", err)
			}
			boots, err := os.ReadFile(filepath.Join(c.DataDir, "boots"))
			if err != nil || string(boots) != "boot\nboot\nboot\n" {
				t.Fatalf("unexpected physical boots: %q, %v", boots, err)
			}
			keys, err := os.ReadFile(filepath.Join(c.DataDir, "last-keys"))
			if err != nil || len(keys) != 0 {
				t.Fatal("empty key sync did not revoke access", err)
			}
			c.SSHMode = "tunnel"
			driver, err = def.Open(c, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(c.DataDir, "network.json"), []byte(`"10.231.0.0/23"`), 0600); err != nil {
				t.Fatal(err)
			}
			machine.Network, err = driver.(provider.NetworkPlanner).PlanNetwork(t.Context(), nil)
			if err != nil || machine.Slot != 1 || machine.SSHPort != 0 {
				t.Fatal(machine.Network, err)
			}
			checkTunnelDriver(t, c.DataDir, driver, provider.Change{Machine: machine, OperationID: "op-tunnel", CloudInit: "#cloud-config\n"})
		})
	}
}

func TestDropInProvider(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ONE_PROVIDER_DIR", root)
	dir := filepath.Join(root, "example")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	put := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	put("provider.json", `{"version":1,"label":"Example runtime","resize":"online"}`)
	put("driver", "#!/bin/sh\ncat >/dev/null\necho '{\"version\":1,\"result\":[]}'\n")
	put("driver-linux-arm64", "target binary")
	c := Config{Provider: "example", DataDir: t.TempDir()}
	var out bytes.Buffer
	if err := listProviders(&out); err != nil || !strings.Contains(out.String(), "example\tExample runtime") {
		t.Fatal(out.String(), err)
	}
	def, err := c.selectProvider()
	if err != nil {
		t.Fatal(err)
	}
	files, err := def.Package.files("example", "arm64", def)
	if err != nil || string(files["providers/example/driver"]) != "target binary" {
		t.Fatal("architecture selection", err)
	}
	e, err := openEngine(c)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Store.Close()
	if e.definition.Resize != provider.ResizeOnline {
		t.Fatal("lost capability")
	}
	if _, ok := e.Backend.(provider.NetworkPlanner); ok {
		t.Fatal("unexpected planner")
	}
	if _, ok := e.Backend.(provider.EgressInstaller); ok {
		t.Fatal("generic v1 provider unexpectedly advertises guest enrollment")
	}
	if all, err := e.Backend.Inventory(t.Context()); err != nil || all == nil || len(all) != 0 {
		t.Fatal(all, err)
	}
	put("driver", "#!/bin/sh\necho '{\"version\":2,\"result\":[]}'\n")
	if _, err := e.Backend.Inventory(t.Context()); err == nil {
		t.Fatal("accepted incompatible reply")
	}
	put("provider.json", `{"version":2,"label":"Example runtime"}`)
	if _, err := c.selectProvider(); err == nil {
		t.Fatal("accepted incompatible manifest")
	}
}
