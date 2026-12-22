package one

import (
	"bytes"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpDeploymentConfig(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "fleet.json")
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"host":"server","domain":"one.test","public_ip":"10.8.0.3","provider":"vz","ssh_mode":"tunnel","https_port":8443}`)
	opts := InstallOptions{Host: "override", HTTPSPort: 443, SkipKey: true}
	if err := opts.loadDefaults(file); err != nil {
		t.Fatal(err)
	}
	if opts.Host != "override" || opts.Provider != "vz" || opts.HTTPSPort != 443 || opts.Domain != "one.test" || opts.PublicIP != "10.8.0.3" || opts.SSHMode != "tunnel" || !opts.SkipKey {
		t.Fatalf("unexpected settings %+v", opts)
	}
	t.Setenv("PATH", dir)
	var log bytes.Buffer
	err := RunCLI(t.Context(), []string{"up", "playground", "--config", file, "--ssh-mode", "direct"}, io.Discard, &log)
	if err == nil || !strings.Contains(err.Error(), "only --ssh-mode tunnel") {
		t.Fatalf("expected provider-specific validation, got %v", err)
	}
	t.Setenv("CLOUDFLARE_API_TOKEN", "")
	err = RunCLI(t.Context(), []string{"up", "--config", file, "playground", "--provider", "incus", "--https-port", "443"}, io.Discard, &log)
	if err == nil || !strings.Contains(err.Error(), "CLOUDFLARE_API_TOKEN") {
		t.Fatalf("expected Linux deployment with overridden flags, got %v", err)
	}
	for _, invalid := range []string{`{"yes":true}`, `{"key":"/tmp/key"}`, `{"provider":"vz"} {}`, `{"unknown":true}`} {
		write(invalid)
		if err := opts.loadDefaults(file); err == nil {
			t.Errorf("accepted %s", invalid)
		}
	}
}

func TestProfileScopedHTTPS(t *testing.T) {
	site := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer site.Close()
	p := Profile{Endpoint: site.URL, TLSRoot: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: site.Certificate().Raw}))}
	if err := (APIClient{Profile: p}).Call(t.Context(), "GET", "/host", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := waitHTTPS(t.Context(), site.URL, p); err != nil {
		t.Fatal(err)
	}
	if _, err := http.Get(site.URL); err == nil {
		t.Fatal("private authority escaped the deployment profile")
	}
	p.TLSRoot = "invalid"
	if err := (APIClient{Profile: p}).Call(t.Context(), "GET", "/host", nil, nil); err == nil {
		t.Fatal("accepted malformed root")
	}
}
