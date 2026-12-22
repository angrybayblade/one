package one

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"metalfleet/provider"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestRemoteInstallerCleansStagingDirectory(t *testing.T) {
	for _, status := range []string{"0", "1"} {
		t.Run("exit_"+status, func(t *testing.T) {
			source, staging := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(source, "install.sh"), []byte("echo staged\nexit "+status+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			archive, err := exec.Command("tar", "-czf", "-", "-C", source, "install.sh").Output()
			if err != nil {
				t.Fatal(err)
			}
			command := strings.Replace(unpackAndInstall, "/tmp/one-install.XXXXXXXXXX", quote(filepath.Join(staging, "one-install.XXXXXXXXXX")), 1)
			shell := exec.Command("sh", "-c", command)
			shell.Stdin = bytes.NewReader(archive)
			out, err := shell.CombinedOutput()
			if (err == nil) != (status == "0") || !strings.Contains(string(out), "staged\n") {
				t.Fatalf("installer output %q, error %v", out, err)
			}
			remaining, err := os.ReadDir(staging)
			if err != nil || len(remaining) != 0 {
				t.Fatalf("staged files remained: %v, error %v", remaining, err)
			}
		})
	}
}

func TestIncusCommandsCreateResizeAndReadiness(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
set -eu
if [ "$2" = query ]; then shift; else shift 3; test "$1" != query; fi
printf '%s\n' "$*" >> "$ONE_TEST/calls"
case "$1" in
 profile)
  case "$2" in
   get) if [ -e "$ONE_TEST/pin" ]; then cat "$ONE_TEST/pin"; fi ;;
   set) printf '%s' "${4#user.one.image=}" > "$ONE_TEST/pin" ;;
   *) exit 2 ;;
  esac ;;
 image)
  case "$2" in
   list) echo '[]' ;;
   copy) touch "$ONE_TEST/copied" ;;
   *) exit 2 ;;
  esac ;;
 query) test -f "$ONE_TEST/copied" && echo '{"target":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}' ;;
 list)
  if [ -e "$ONE_TEST/created" ]; then
   printf '%s\n' '[{"name":"alpha","status":"Stopped","expanded_config":{"limits.cpu":"2","limits.memory":"2048MiB","user.metalfleet.ssh-port":"2201"},"expanded_devices":{"root":{"size":"20GiB"},"eth0":{"ipv4.address":"10.42.0.101"}}}]'
  else printf '[]'; fi ;;
 info) exit 1 ;;
 network) printf '10.42.0.1/24' ;;
 init) cat > "$ONE_TEST/config"; touch "$ONE_TEST/created" ;;
 start|stop|restart|exec|config|delete) exit 0 ;;
 *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "incus"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("ONE_TEST", dir)
	b := &Incus{PublicIP: "203.0.113.10"}
	v := VM{ID: "vm-alpha", Name: "alpha", SSHPort: 2201, IP: "10.42.0.101", Resources: Resources{CPU: 2, Memory: 2048, Disk: 20}, PublicKey: "ssh-ed25519 fixture"}
	dataSeed, err := guestUserData(v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Apply(context.Background(), provider.Change{OperationID: "op-create", Action: provider.Create, Machine: v.machine(), CloudInit: dataSeed}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Config  map[string]string            `json:"config"`
		Devices map[string]map[string]string `json:"devices"`
	}
	if err = json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Config["limits.cpu"] != "2" || cfg.Config["limits.memory"] != "2048MiB" || cfg.Devices["root"]["size"] != "20GiB" {
		t.Fatal(string(raw))
	}
	if cfg.Devices["fleet-ssh"] != nil || cfg.Config["boot.autostart"] != "false" {
		t.Fatal(string(raw))
	}
	if cfg.Devices["eth0"]["hwaddr"] != "02:6d:0a:2a:00:65" || !strings.Contains(cfg.Config["cloud-init.network-config"], "macaddress") {
		t.Fatal("guest NIC is not matched by stable MAC")
	}
	if !strings.Contains(cfg.Config["cloud-init.network-config"], `"to":"0.0.0.0/0"`) {
		t.Fatal("Debian cloud-init requires a CIDR for the default route")
	}
	if !strings.Contains(cfg.Config["cloud-init.user-data"], "resize_rootfs: true") {
		t.Fatal("filesystem expansion missing")
	}
	data := cfg.Config["cloud-init.user-data"]
	for _, want := range []string{"one-welcome.service", "DynamicUser=yes", "http.server 18080", "enable --now one-welcome", "http://127.0.0.1:18080/"} {
		if !strings.Contains(data, want) {
			t.Fatalf("guest setup missing %q", want)
		}
	}
	_, encoded, found := strings.Cut(data, "    content: ")
	encoded, _, _ = strings.Cut(encoded, "\n")
	page, err := base64.StdEncoding.DecodeString(encoded)
	if !found || err != nil || !strings.Contains(string(page), "one ssh alpha") || strings.Contains(string(page), "Demo preview") {
		t.Fatal("guest config did not contain the real VM welcome page")
	}
	if _, err = b.Apply(context.Background(), provider.Change{OperationID: "op-resize", Action: provider.Resize, Machine: v.machine()}); err != nil {
		t.Fatal(err)
	}
	pinned, err := incusBaseImage(context.Background())
	if err != nil || pinned != "local:"+strings.Repeat("a", 64) {
		t.Fatal("failed to reuse pinned image", err)
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if strings.Count(string(calls), "image copy") != 1 || !strings.Contains(string(calls), "init "+pinned) {
		t.Fatal("expected one base-image copy and VM creation by fingerprint")
	}
	for _, want := range []string{"exec alpha --mode non-interactive -- python3 - --wait-for-cloud-init", "config set alpha limits.cpu=2 limits.memory=2048MiB", "config device set alpha root size=20GiB"} {
		if !strings.Contains(string(calls), want) {
			t.Fatalf("missing %s in %s", want, calls)
		}
	}
}

func TestInstallConfigurationGuard(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "current.json")
	candidate := filepath.Join(dir, "candidate.json")
	c := Config{Domain: "example.com", PublicIP: "203.0.113.10"}
	if err := SaveConfig(candidate, c); err != nil {
		t.Fatal(err)
	}
	args := []string{"--candidate", candidate, "--existing", old}
	if err := checkInstallCLI(args); err != nil {
		t.Fatal(err)
	}
	if err := SaveConfig(old, c); err != nil {
		t.Fatal(err)
	}
	if err := checkInstallCLI(args); err != nil {
		t.Fatal(err)
	}
	c.Domain = "other.example.com"
	SaveConfig(candidate, c)
	if err := checkInstallCLI(args); err == nil {
		t.Fatal("existing domain configuration was replaceable")
	}
}

func TestGuestWelcomeProbe(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusFound, http.StatusBadGateway} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodHead || r.URL.Path != "/" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(status)
			}))
			defer server.Close()
			u, _ := url.Parse(server.URL)
			port, _ := strconv.Atoi(u.Port())
			err := checkWelcome(t.Context(), u.Hostname(), port, guestTransport)
			if (err == nil) != (status == http.StatusOK) {
				t.Fatalf("welcome status %d: %v", status, err)
			}
		})
	}
}
