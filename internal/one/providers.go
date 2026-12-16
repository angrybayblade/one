package one

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"metalfleet/installer"
	"metalfleet/provider"
)

// One entry wires a compiled-in driver to host setup and API discovery.
type providerDefinition struct {
	Package           *driverPackage
	Label             string
	DocsURL           string
	Resize            provider.ResizeMode
	Open              func(Config, *Store) (provider.Driver, error)
	Prepare, Firewall []byte // remote host setup hooks; nil Prepare means local-only
}

var providers = map[string]providerDefinition{
	"incus": {
		Label: "Incus / KVM", DocsURL: "https://linuxcontainers.org/incus/docs/main/",
		Resize: provider.ResizeStopped,
		Open: func(c Config, _ *Store) (provider.Driver, error) {
			return &Incus{PublicIP: c.PublicIP, Private: c.SSHMode == "tunnel"}, nil
		},
		Prepare: installer.Prepare, Firewall: installer.IncusFirewall,
	},
	"demo": {
		Label: "Local simulation", Resize: provider.ResizeStopped,
		Open: openDemo,
	},
}

func (c Config) providerName() string {
	if c.Provider != "" {
		return c.Provider
	}
	if c.Demo {
		return "demo"
	}
	return "incus" // installed configurations written before provider selection
}

func (c *Config) selectProvider() (providerDefinition, error) {
	name := c.providerName()
	all, err := availableProviders(name)
	if err != nil {
		return providerDefinition{}, err
	}
	driver, ok := all[name]
	if !ok {
		return driver, fmt.Errorf("unknown VM provider %q; run one providers to list installed drivers", name)
	}
	if c.Demo && name != "demo" {
		return driver, errors.New("demo mode requires the demo provider")
	}
	c.Provider, c.Demo = name, name == "demo"
	return driver, nil
}

func openEngine(c Config) (*Engine, error) {
	def, err := c.selectProvider()
	if err != nil {
		return nil, err
	}
	if c.DNSProvider != "" {
		if _, err := c.dnsDefinition(); err != nil {
			return nil, err
		}
		if !c.Demo && c.DNSFile == "" {
			return nil, errors.New("configured DNS provider needs dns_credential_file")
		}
	}
	store, err := OpenStore(c.DataDir)
	if err != nil {
		return nil, err
	}
	if err = store.bindProvider(c.Provider); err != nil {
		store.Close()
		return nil, err
	}
	driver, err := def.Open(c, store)
	if err != nil {
		store.Close()
		return nil, err
	}
	engine := NewEngine(c, store, driver)
	engine.definition = def
	if err = engine.initSSH(); err != nil {
		store.Close()
		return nil, err
	}
	return engine, nil
}

func listProviders(out io.Writer) error {
	all, err := availableProviders("")
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		def := all[name]
		mode := "host install"
		if def.Prepare == nil {
			mode = "local only"
		}
		fmt.Fprintf(out, "%s\t%s\t%s\n", name, def.Label, mode)
	}
	return nil
}
