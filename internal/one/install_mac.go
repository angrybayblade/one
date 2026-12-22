package one

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"metalfleet/installer"
)

// The Mac server runs in the SSH user's login session. Keep all paths on
// the target Mac and return the private fleet CA over the verified SSH link.
func prepareDarwin(ctx context.Context, o InstallOptions, c *Config, _ providerDefinition, log io.Writer) (hostDeployment, error) {
	if c.SSHMode != "" && c.SSHMode != "auto" && c.SSHMode != "tunnel" {
		return hostDeployment{}, errors.New("vz supports only --ssh-mode tunnel")
	}
	if c.DNSProvider != "" && c.DNSProvider != "manual" {
		return hostDeployment{}, errors.New("vz uses existing DNS records; omit --dns or select manual")
	}
	if !ValidIP(c.PublicIP) && c.PublicIP != "127.0.0.1" {
		return hostDeployment{}, errors.New("invalid server IPv4 address")
	}
	fmt.Fprintln(log, "Checking Apple silicon host and release bundle…")
	raw, err := remote(ctx, o.Host, `uname -sm && printf '%s\n' "$HOME"`, nil, log)
	if err != nil {
		return hostDeployment{}, err
	}
	platform, home, _ := strings.Cut(strings.TrimSuffix(string(raw), "\n"), "\n")
	if platform != "Darwin arm64" || !path.IsAbs(home) || path.Clean(home) != home || strings.ContainsAny(home, "\r\n") {
		return hostDeployment{}, errors.New("vz requires an Apple silicon Mac and an absolute home directory")
	}
	root := path.Join(home, ".one-vz")
	c.DataDir, c.Assets = path.Join(root, "data"), path.Join(root, "current/web")
	c.Listen = "127.0.0.1:17081"
	c.SSHMode, c.DNSProvider, c.DashboardAtApex = "tunnel", "", true
	if c.HTTPSPort == 0 {
		c.HTTPSPort = 443
	}
	return hostDeployment{
		platform: "darwin-arm64", command: "exec sh -c " + quote(unpackAndInstall),
		files: map[string][]byte{"install.sh": installer.InstallDarwin}, privateCA: true,
	}, nil
}
