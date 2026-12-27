package one

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagementDeployment(t *testing.T) {
	for _, tc := range []struct {
		setting string
		public  bool
		want    string
	}{
		{"", false, ""}, {"off", true, ""},
		{"auto", false, "10.8.0.3:22"}, {"10.8.0.4", false, "10.8.0.4:22"},
		{"10.8.0.3:2222", false, "10.8.0.3:2222"},
		{"203.0.113.1", true, "203.0.113.1:22"},
	} {
		c := Config{PublicIP: "10.8.0.3"}
		if err := c.configureManagement(tc.setting, tc.public); err != nil || c.ManagementSSH != tc.want {
			t.Errorf("setting %q: got %q, %v", tc.setting, c.ManagementSSH, err)
		}
	}
	for _, tc := range []struct {
		setting string
		public  bool
	}{
		{"auto", false}, {"203.0.113.2:22", false}, {"0.0.0.0:22", true}, {"0.1.2.3", true},
		{"::", true}, {"[::1]:22", true}, {"169.254.1.2:22", true}, {"239.0.0.2", true},
		{"bad", true}, {"10.0.0.1:443", false}, {"127.0.0.1:0", false},
	} {
		c := Config{PublicIP: "203.0.113.1"}
		if err := c.configureManagement(tc.setting, tc.public); err == nil {
			t.Errorf("accepted %#v", tc)
		}
	}
}

func TestManagementInstallFlags(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fleet.json")
	if err := os.WriteFile(path, []byte(`{"host":"example","domain":"example.test","provider":"vz","public_ip":"203.0.113.1","management_ssh":"auto","ssh_mode":"direct"}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "public management SSH requires"},
		{[]string{"--allow-public-management-ssh"}, "only --ssh-mode tunnel"},
		{[]string{"--management-ssh", "off"}, "only --ssh-mode tunnel"},
		{[]string{"--management-ssh=10.8.0.4"}, "only --ssh-mode tunnel"},
		{[]string{"--management-ssh="}, "needs auto"},
	} {
		args := append([]string{"up", "--config", path}, tc.args...)
		err := RunCLI(t.Context(), append(args, "testvm"), io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: %v", args, err)
		}
	}
	for _, args := range [][]string{{"list", "--management-ssh", "auto"}, {"up", "testvm", "--allow-public-management-ssh"}} {
		if err := RunCLI(t.Context(), args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "deployment host") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestManagementInstallProbe(t *testing.T) {
	dir := t.TempDir()
	candidate, existing := filepath.Join(dir, "new.json"), filepath.Join(dir, "current.json")
	probe := func(c Config) error {
		t.Helper()
		if err := SaveConfig(candidate, c); err != nil {
			t.Fatal(err)
		}
		return checkInstallCLI([]string{"--candidate", candidate, "--existing", existing, "--management-only"})
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c := Config{ManagementSSH: l.Addr().String(), DataDir: dir, SSHMode: "tunnel"}
	if err := probe(c); err == nil || !strings.Contains(err.Error(), "Host SSH left unchanged") {
		t.Fatalf("occupied port: %v", err)
	}
	if err := SaveConfig(existing, c); err != nil {
		t.Fatal(err)
	}
	if err := probe(c); err == nil {
		t.Fatal("stale config bypassed conflict check")
	}
	if _, err := os.Stat(filepath.Join(dir, "management-ssh.seed")); !os.IsNotExist(err) {
		t.Fatal("preflight wrote a host key")
	}
	signer, err := managementSigner(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); new(Server).serveManagement(ctx, l, signer) }()
	if err := probe(c); err != nil {
		t.Errorf("reinstall: %v", err)
	}
	c.DataDir = t.TempDir()
	if _, err := managementSigner(c.DataDir); err != nil {
		t.Fatal(err)
	}
	if err := SaveConfig(existing, c); err != nil {
		t.Fatal(err)
	}
	if err := probe(c); err == nil {
		t.Error("accepted mismatched host key")
	}
	cancel()
	<-done
	if err := probe(c); err != nil {
		t.Fatalf("free port: %v", err)
	}
	again, err := net.Listen("tcp4", c.ManagementSSH)
	if err != nil {
		t.Fatal(err)
	}
	again.Close()
}

func TestManagementReservedPorts(t *testing.T) {
	for _, mode := range []string{"direct", "migration"} {
		c := Config{ManagementSSH: "127.0.0.1:2222", SSHMode: mode}
		if err := checkManagementListener(c, ""); err == nil || !strings.Contains(err.Error(), "reserved for direct guest SSH") || strings.Contains(err.Error(), "Try --management-ssh 127.0.0.1:2222") {
			t.Errorf("%s: %v", mode, err)
		}
	}
	for _, c := range []Config{
		{Provider: "vz", ManagementSSH: "10.8.0.3:8443", PublicIP: "10.8.0.3", HTTPSPort: 8443},
		{Provider: "vz", ManagementSSH: "127.0.0.1:19443", HTTPSPort: 443},
		{Provider: "vz", ManagementSSH: "127.0.0.1:17081", Listen: "127.0.0.1:17081"},
		{Provider: "incus", ManagementSSH: "10.8.0.3:7081"},
	} {
		if err := checkManagementListener(c, ""); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Errorf("%s: %v", c.ManagementSSH, err)
		}
	}
}

func TestManagementInstallOutput(t *testing.T) {
	for _, tc := range []struct {
		addr string
		apex bool
		want string
	}{
		{"10.8.0.3:22", false, "ssh one.example.test ("},
		{"10.8.0.3:2222", true, "ssh -p 2222 example.test ("},
		{"10.8.0.4:22", true, "ssh 10.8.0.4 ("},
	} {
		c := Config{PublicIP: "10.8.0.3", Domain: "example.test", DashboardAtApex: tc.apex, ManagementSSH: tc.addr}
		var log bytes.Buffer
		status := managementStatus{Address: tc.addr, Fingerprint: "SHA256:abc"}
		if err := status.report(c, &log); err != nil || !strings.Contains(log.String(), tc.want) {
			t.Fatal(log.String(), err)
		}
		status.Error = "unavailable"
		if err := status.report(c, &log); err == nil {
			t.Error("reported failed bind as ready")
		}
	}
}
