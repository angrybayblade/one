package one

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"metalfleet/dnsprovider"
)

type recordingDNS struct {
	suffix  string
	records []dnsprovider.ARecord
}

func (d *recordingDNS) EnsureA(ctx context.Context, suffix string, records []dnsprovider.ARecord) error {
	d.suffix, d.records = suffix, records
	return ctx.Err()
}

func TestDNSProviderDispatch(t *testing.T) {
	driver := &recordingDNS{}
	var received string
	dnsProviders["test-dns"] = dnsProviderDefinition{
		credentialEnv: "TEST_DNS_CONFIG",
		open: func(b []byte) (dnsprovider.Provider, error) {
			received = string(b)
			return driver, nil
		},
	}
	t.Cleanup(func() { delete(dnsProviders, "test-dns") })

	dir := t.TempDir()
	credPath := filepath.Join(dir, "credentials")
	override := filepath.Join(dir, "override")
	configPath := filepath.Join(dir, "config.json")
	// Credential format belongs to the adapter, including structured input.
	for path, value := range map[string]string{credPath: `{"id":"test","key":"initial"}`, override: "override-value"} {
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c := Config{DNSProvider: "test-dns", DNSFile: credPath, Domain: "vm.example.com", PublicIP: "203.0.113.10"}
	if err := SaveConfig(configPath, c); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := dnsSyncCLI(ctx, []string{"--config", configPath}); err != nil {
		t.Fatal(err)
	}
	want := []dnsprovider.ARecord{{Name: "one.vm.example.com", IPv4: c.PublicIP}, {Name: "*.vm.example.com", IPv4: c.PublicIP}}
	if driver.suffix != c.Domain || !slices.Equal(driver.records, want) || received != `{"id":"test","key":"initial"}` {
		t.Fatal("sync did not forward the expected records, suffix and adapter credential")
	}
	if err := dnsSyncCLI(ctx, []string{"--config", configPath, "--token-file", override}); err != nil || received != "override-value" {
		t.Fatalf("explicit credential file was not used: %v", err)
	}

	engine, _, _ := fixture(t)
	engine.Config = c
	if err := os.WriteFile(credPath, []byte("rotated"), 0600); err != nil {
		t.Fatal(err)
	}
	engine.reconcileDNS(ctx)
	var status struct{ Provider, Error string }
	if err := engine.Store.Get("settings", "dns_status", &status); err != nil || status.Provider != "test-dns" || status.Error != "" || received != "rotated" {
		t.Fatalf("reconciliation did not use the configured DNS provider and rotated credential: %+v, %v", status, err)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := c.syncDNS(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("context cancellation: %v", err)
	}
	var out bytes.Buffer
	if err := RunCLI(ctx, []string{"providers", "dns"}, &out, &out); err != nil || !strings.Contains(out.String(), "test-dns\tTEST_DNS_CONFIG") {
		t.Fatalf("registered DNS provider missing from CLI discovery: %v", err)
	}
	t.Setenv("TEST_DNS_CONFIG", "")
	args := []string{"up", "sandbox", "--host", "root@203.0.113.10", "--domain", c.Domain, "--dns", "test-dns"}
	if err := RunCLI(ctx, args, &out, &out); err == nil || !strings.Contains(err.Error(), "TEST_DNS_CONFIG") {
		t.Fatalf("installer did not select the adapter's credential before SSH: %v", err)
	}
}

func TestLegacyDNSConfigAndUnknownProvider(t *testing.T) {
	var c Config
	if err := json.Unmarshal([]byte(`{"dns_credential_file":"/etc/one/cloudflare.token","domain":"example.com","public_ip":"203.0.113.10"}`), &c); err != nil {
		t.Fatal(err)
	}
	def, err := c.dnsDefinition()
	if err != nil || c.dnsProviderName() != "cloudflare" || def.credentialEnv != "CLOUDFLARE_API_TOKEN" {
		t.Fatalf("legacy Cloudflare selection failed: %v", err)
	}
	if _, err = def.open([]byte(" \n")); err == nil {
		t.Fatal("empty Cloudflare token accepted")
	}
	c.DNSProvider = "unknown"
	if err = c.syncDNS(context.Background()); err == nil || !strings.Contains(err.Error(), "unknown DNS provider") {
		t.Fatalf("unknown provider should fail before credential access: %v", err)
	}
}
