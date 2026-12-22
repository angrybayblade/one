package one

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"metalfleet/dnsprovider"
)

const defaultDNSProvider = "cloudflare"

type dnsProviderDefinition struct {
	credentialEnv string
	open          func([]byte) (dnsprovider.Provider, error)
}

var dnsProviders = map[string]dnsProviderDefinition{
	"cloudflare": {credentialEnv: "CLOUDFLARE_API_TOKEN", open: dnsprovider.NewCloudflare},
}

func (c Config) dnsProviderName() string {
	if c.DNSProvider == "" {
		return defaultDNSProvider // Also used by installations predating provider selection.
	}
	return c.DNSProvider
}

func (c Config) dnsDefinition() (dnsProviderDefinition, error) {
	name := c.dnsProviderName()
	def, ok := dnsProviders[name]
	if !ok {
		return def, fmt.Errorf("unknown DNS provider %q (available: %s)", name, strings.Join(slices.Sorted(maps.Keys(dnsProviders)), ", "))
	}
	return def, nil
}

// Both the installer and periodic reconciliation use this desired record set.
// Read the credential on each pass so file-based rotation takes effect.
func (c Config) syncDNS(ctx context.Context) error {
	def, err := c.dnsDefinition()
	if err != nil {
		return err
	}
	if !ValidDomain(c.Domain) || !ValidIP(c.PublicIP) {
		return errors.New("invalid DNS domain or IPv4")
	}
	if c.DNSFile == "" {
		return errors.New("DNS sync needs dns_credential_file in the config or --token-file")
	}
	credential, err := os.ReadFile(c.DNSFile)
	if err != nil {
		return err
	}
	driver, err := def.open(credential)
	if err != nil {
		return err
	}
	return driver.EnsureA(ctx, c.Domain, []dnsprovider.ARecord{
		{Name: c.dashboardName(), IPv4: c.PublicIP},
		{Name: "*." + c.Domain, IPv4: c.PublicIP},
	})
}

func (e *Engine) reconcileDNS(ctx context.Context) {
	if e.Config.DNSFile == "" || e.Config.Demo {
		return
	}
	job, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	status := map[string]any{"checked_at": time.Now().UTC(), "provider": e.Config.dnsProviderName(), "error": ""}
	if err := e.Config.syncDNS(job); err != nil {
		status["error"] = err.Error()
	}
	if err := e.Store.Put("settings", "dns_status", status); err != nil {
		log.Print("DNS status persistence failed: ", err)
	}
}
