package one

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"metalfleet/installer"
	"metalfleet/provider"
)

var providerNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// A trusted package contains provider.json, driver and optional setup hooks.
// A native driver may be supplied as driver-linux-{amd64,arm64}.
type packageManifest struct {
	Version       int                 `json:"version"`
	Label         string              `json:"label"`
	Documentation string              `json:"documentation,omitempty"`
	Resize        provider.ResizeMode `json:"resize,omitempty"`
	PlanNetwork   bool                `json:"plan_network,omitempty"`
}
type driverPackage struct {
	manifest packageManifest
	dir      string
	builtin  bool
}

func packageRoot() string {
	if path := os.Getenv("ONE_PROVIDER_DIR"); path != "" {
		return path
	}
	const local = "/etc/one/providers.d"
	const deployed = "/opt/one/current/providers"
	if _, err := os.Stat(local); errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		if installed, err := os.Stat(deployed); err == nil && installed.IsDir() {
			return deployed
		}
	}
	return local
}

func packagedDefinition(name string, p driverPackage, prepare, firewall []byte) providerDefinition {
	return providerDefinition{Label: p.manifest.Label, DocsURL: p.manifest.Documentation, Resize: p.manifest.Resize,
		Prepare: prepare, Firewall: firewall, Package: &p,
		Open: func(c Config, _ *Store) (provider.Driver, error) {
			path, err := filepath.EvalSymlinks(filepath.Join(p.dir, "driver"))
			if err != nil {
				return nil, fmt.Errorf("installed %s driver: %w", name, err)
			}
			info, err := os.Stat(path)
			if err != nil {
				return nil, err
			}
			if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
				return nil, fmt.Errorf("%s driver must be executable", name)
			}
			if p.builtin {
				return provider.NewTAPDriver(path, name, c.PublicIP, c.DataDir, c.SSHMode == "tunnel"), nil
			}
			return provider.NewExecutable(path, name, c.PublicIP, c.DataDir, p.manifest.PlanNetwork), nil
		}}
}
func builtinVMM(name, label, docs string) providerDefinition {
	p := driverPackage{packageManifest{1, label, docs, provider.ResizeStopped, true}, filepath.Join(packageRoot(), name), true}
	prepare := []byte("set -eu\ncommand -v python3 >/dev/null || { apt-get update && apt-get install -y python3; }\nexec python3 ./providers/" + name + "/driver prepare " + name + "\n")
	firewall := []byte("exec python3 ./providers/" + name + "/driver firewall " + name + "\n")
	return packagedDefinition(name, p, prepare, firewall)
}
func optionalFile(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}
func (p driverPackage) files(name, arch string, def providerDefinition) (map[string][]byte, error) {
	var executable []byte
	var err error
	if p.builtin {
		executable = installer.LinuxVM
	} else {
		executable, err = optionalFile(filepath.Join(p.dir, "driver-linux-"+arch))
		if err != nil {
			return nil, err
		}
		if executable == nil {
			executable, err = os.ReadFile(filepath.Join(p.dir, "driver"))
			if err != nil {
				return nil, err
			}
		}
	}
	if len(executable) == 0 {
		return nil, fmt.Errorf("%s has an empty executable", name)
	}
	data, err := json.MarshalIndent(p.manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	root := "providers/" + name + "/"
	assets := map[string][]byte{root + "provider.json": data, root + "driver": executable, root + "prepare.sh": def.Prepare, root + "firewall.sh": def.Firewall}
	if p.builtin {
		assets[root+"egress-guest.py"] = installer.GuestEgress
	}
	return assets, nil
}
func availableProviders(only string) (map[string]providerDefinition, error) {
	all := make(map[string]providerDefinition, len(providers)+2)
	for k, v := range providers {
		all[k] = v
	}
	all["firecracker"] = builtinVMM("firecracker", "Firecracker / KVM", "https://firecracker-microvm.github.io/")
	all["qemu"] = builtinVMM("qemu", "QEMU / KVM", "https://www.qemu.org/docs/master/system/")
	if _, builtin := all[only]; builtin {
		return all, nil
	}
	entries, err := os.ReadDir(packageRoot())
	if errors.Is(err, fs.ErrNotExist) {
		return all, nil
	}
	// Listing built-ins also works for workstation users on an installed host,
	// where the controller's default configuration directory is private.
	if only == "" && os.Getenv("ONE_PROVIDER_DIR") == "" && errors.Is(err, fs.ErrPermission) {
		return all, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || strings.HasPrefix(name, ".") || (only != "" && name != only) {
			continue
		}
		if _, builtin := all[name]; builtin {
			continue
		}
		if !providerNamePattern.MatchString(name) {
			return nil, fmt.Errorf("invalid provider directory %q", name)
		}
		dir := filepath.Join(packageRoot(), name)
		raw, err := os.ReadFile(filepath.Join(dir, "provider.json"))
		if err != nil {
			return nil, err
		}
		var m packageManifest
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if !json.Valid(raw) || decoder.Decode(&m) != nil || m.Version != 1 || strings.TrimSpace(m.Label) == "" {
			return nil, fmt.Errorf("%s has an invalid provider v1 manifest", name)
		}
		if m.Resize != "" && m.Resize != provider.ResizeStopped && m.Resize != provider.ResizeOnline {
			return nil, fmt.Errorf("%s: invalid resize capability", name)
		}
		if m.Documentation != "" {
			u, err := url.Parse(m.Documentation)
			if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
				return nil, fmt.Errorf("%s: invalid documentation URL", name)
			}
		}
		prepare, err := optionalFile(filepath.Join(dir, "prepare.sh"))
		if err != nil {
			return nil, err
		}
		firewall, err := optionalFile(filepath.Join(dir, "firewall.sh"))
		if err != nil {
			return nil, err
		}
		// Self-contained executables require no host setup.
		if prepare == nil {
			prepare = []byte{}
		}
		all[name] = packagedDefinition(name, driverPackage{m, dir, false}, prepare, firewall)
	}
	return all, nil
}
