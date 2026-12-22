package one

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"metalfleet/installer"
	"net"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"metalfleet/provider"
)

type Incus struct {
	PublicIP string
	Private  bool
}

func validImageFingerprint(pin string) bool {
	if len(pin) != 64 || strings.ToLower(pin) != pin {
		return false
	}
	_, err := hex.DecodeString(pin)
	return err == nil
}

// Keep the selected base image in the local image store and persist its full
// fingerprint in the managed profile. Changing the upstream alias afterwards
// cannot change what new fleet VMs boot.
func incusBaseImage(ctx context.Context) (string, error) {
	const alias = "one-debian-trixie-vm"
	raw, err := command(ctx, nil, "profile", "get", "metal-fleet", "user.one.image")
	if err != nil {
		return "", err
	}
	pin := strings.TrimSpace(string(raw))
	initial := pin == ""
	if initial {
		// A previous copy may have finished before the pin was recorded.
		raw, err = command(ctx, nil, "image", "list", "local:", alias, "--format=json")
		if err != nil {
			return "", err
		}
		var images []struct{ Aliases []struct{ Name string } }
		if err = json.Unmarshal(raw, &images); err != nil {
			return "", err
		}
		found := false
		for _, img := range images {
			for _, a := range img.Aliases {
				if a.Name == alias {
					found = true
				}
			}
		}
		if !found {
			if _, err = command(ctx, nil, "image", "copy", "images:debian/trixie/cloud", "local:", "--vm", "--alias", alias); err != nil {
				return "", err
			}
		}
		raw, err = command(ctx, nil, "query", "/1.0/images/aliases/"+alias)
		if err != nil {
			return "", err
		}
		var image struct{ Target string }
		if err = json.Unmarshal(raw, &image); err != nil {
			return "", err
		}
		pin = image.Target
	}
	if !validImageFingerprint(pin) {
		return "", errors.New("invalid Incus image fingerprint in the managed profile")
	}
	if initial {
		if _, err = command(ctx, nil, "profile", "set", "metal-fleet", "user.one.image="+pin); err != nil {
			return "", err
		}
	}
	return "local:" + pin, nil
}

func command(ctx context.Context, input any, args ...string) ([]byte, error) {
	flags := []string{"--force-local", "--project", "default"}
	// Incus query accepts raw API paths and rejects the --project flag.
	if args[0] == "query" {
		flags = flags[:1]
	}
	cmd := exec.CommandContext(ctx, "incus", append(flags, args...)...)
	if raw, ok := input.(io.Reader); ok {
		cmd.Stdin = raw
	} else if input != nil {
		b, e := json.Marshal(input)
		if e != nil {
			return nil, e
		}
		cmd.Stdin = strings.NewReader(string(b))
	}
	if args[0] == "exec" {
		// Guest-controlled output must never enter controller memory or diagnostics.
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("guest command failed: %w", err)
		}
		return nil, nil
	}
	out, e := cmd.CombinedOutput()
	if e != nil {
		return nil, fmt.Errorf("incus %s: %s", args[0], strings.TrimSpace(string(out)))
	}
	return out, nil
}
func (b *Incus) Capacity(ctx context.Context) (provider.Capacity, error) {
	raw, e := command(ctx, nil, "query", "/1.0/resources")
	if e != nil {
		return provider.Capacity{}, e
	}
	var r struct {
		CPU struct {
			Total int `json:"total"`
		} `json:"cpu"`
		Memory struct {
			Total int64 `json:"total"`
		} `json:"memory"`
	}
	if e = json.Unmarshal(raw, &r); e != nil {
		return provider.Capacity{}, e
	}
	out, e := exec.CommandContext(ctx, "df", "-Pk", "/var/lib").Output()
	if e != nil {
		return provider.Capacity{}, e
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 4 {
		return provider.Capacity{}, fmt.Errorf("cannot read disk capacity")
	}
	total, e := strconv.ParseInt(fields[1], 10, 64)
	if e != nil {
		return provider.Capacity{}, e
	}
	free, e := strconv.ParseInt(fields[3], 10, 64)
	if e != nil {
		return provider.Capacity{}, e
	}
	return provider.Capacity{Total: Resources{CPU: r.CPU.Total, Memory: r.Memory.Total / (1024 * 1024), Disk: total / (1024 * 1024)}, FreeDisk: free / (1024 * 1024)}, nil
}
func (b *Incus) Inventory(ctx context.Context) ([]provider.Instance, error) {
	raw, e := command(ctx, nil, "list", "type=virtual-machine", "user.metalfleet.managed=true", "--format=json")
	if e != nil {
		return nil, e
	}
	var entries []struct {
		Name    string                       `json:"name"`
		Status  string                       `json:"status"`
		Config  map[string]string            `json:"expanded_config"`
		Devices map[string]map[string]string `json:"expanded_devices"`
	}
	if e = json.Unmarshal(raw, &entries); e != nil {
		return nil, e
	}
	out := []provider.Instance{}
	for _, x := range entries {
		port, _ := strconv.Atoi(x.Config["user.metalfleet.ssh-port"])
		cpu, _ := strconv.Atoi(x.Config["limits.cpu"])
		mem := parseUnit(x.Config["limits.memory"], "MiB")
		disk := parseUnit(x.Devices["root"]["size"], "GiB")
		if cpu == 0 {
			cpu = 1
		}
		if mem == 0 {
			mem = 1024
		}
		if disk == 0 {
			disk = 10
		}
		sshHost := x.Config["user.metalfleet.ssh-ip"]
		if sshHost == "" {
			sshHost = b.PublicIP
		}
		if !b.Private && port == 0 && x.Config["user.metalfleet.ssh-port"] == "0" {
			// Only private-only records have an explicit zero. Reconstruct their
			// publication on explicit rollback using the original bridge allocation.
			if ip := net.ParseIP(x.Devices["eth0"]["ipv4.address"]).To4(); ip != nil && ip[3] >= 101 && ip[3] <= 199 {
				port = 2100 + int(ip[3])
			}
		}
		if b.Private {
			sshHost = ""
			port = 0
		}
		out = append(out, provider.Instance{Machine: provider.Machine{
			Pooled: x.Config["user.one.pool"] == "true", ID: x.Config["user.one.id"], Name: x.Name, Resources: Resources{CPU: cpu, Memory: mem, Disk: disk},
			Network: provider.Network{SSHHost: sshHost, SSHPort: port, IP: x.Devices["eth0"]["ipv4.address"]},
		}, State: strings.ToLower(x.Status), AccessPending: strings.EqualFold(x.Status, "running") && (b.Private != (x.Devices["fleet-ssh"] == nil))})
	}
	return out, nil
}
func parseUnit(s, unit string) int64 {
	m := int64(1)
	switch {
	case strings.HasSuffix(s, "GiB"):
		m = 1024 * 1024 * 1024
		s = strings.TrimSuffix(s, "GiB")
	case strings.HasSuffix(s, "MiB"):
		m = 1024 * 1024
		s = strings.TrimSuffix(s, "MiB")
	case strings.HasSuffix(s, "GB"):
		m = 1000000000
		s = strings.TrimSuffix(s, "GB")
	}
	n, _ := strconv.ParseInt(s, 10, 64)
	if unit == "GiB" {
		return n * m / (1024 * 1024 * 1024)
	}
	return n * m / (1024 * 1024)
}
func (b *Incus) Apply(ctx context.Context, change provider.Change) (provider.Network, error) {
	err := b.apply(ctx, change)
	if err != nil || change.Action == provider.Delete {
		return provider.Network{}, err
	}
	return change.Network, nil
}

func (b *Incus) apply(ctx context.Context, change provider.Change) error {
	action, v := change.Action, change.Machine
	inventory, e := b.Inventory(ctx)
	if e != nil {
		return e
	}
	var existing *provider.Instance
	for i := range inventory {
		if inventory[i].Name == v.Name {
			existing = &inventory[i]
		}
	}
	if existing != nil && (existing.Pooled != v.Pooled || (v.Pooled && (existing.ID != v.ID || existing.IP != v.IP || (action == provider.Create && existing.Resources != v.Resources)))) {
		return errors.New("Incus pool identity mismatch")
	}
	if existing != nil && ((existing.ID != "" && existing.ID != v.ID) || (action == provider.Create && existing.ID == "")) {
		return fmt.Errorf("instance %s belongs to a different machine ID", v.Name)
	}
	if existing == nil && action != provider.Create {
		if action == provider.Delete {
			return nil
		}
		return fmt.Errorf("managed VM %s is absent", v.Name)
	}
	run := func(args ...string) error { _, e := command(ctx, nil, args...); return e }
	if existing != nil && existing.ID == "" {
		if err := run("config", "set", v.Name, "user.one.id="+v.ID); err != nil {
			return err
		}
	}
	if action == provider.Create && existing == nil {
		// Never adopt an unmanaged instance that happens to have the same name.
		if _, e := command(ctx, nil, "info", v.Name); e == nil {
			return fmt.Errorf("instance name already exists outside One")
		}
		bridge, e := command(ctx, nil, "network", "get", "mfbr0", "ipv4.address")
		if e != nil {
			return e
		}
		gateway := strings.Split(strings.TrimSpace(string(bridge)), "/")[0]
		addr := net.ParseIP(v.IP).To4()
		if addr == nil {
			return fmt.Errorf("invalid guest IPv4")
		}
		mac := fmt.Sprintf("02:6d:%02x:%02x:%02x:%02x", addr[0], addr[1], addr[2], addr[3])
		network := map[string]any{"version": 2, "ethernets": map[string]any{"eth0": map[string]any{"match": map[string]string{"macaddress": mac}, "set-name": "eth0", "dhcp4": false, "addresses": []string{v.IP + "/24"}, "routes": []any{map[string]any{"to": "0.0.0.0/0", "via": gateway}}, "nameservers": map[string]any{"addresses": []string{gateway}}}}}
		netJSON, _ := json.Marshal(network)
		cfg := map[string]any{"config": map[string]string{"user.metalfleet.managed": "true", "user.one.id": v.ID, "user.metalfleet.ssh-port": strconv.Itoa(v.SSHPort), "user.metalfleet.ssh-ip": b.PublicIP, "limits.cpu": strconv.Itoa(v.Resources.CPU), "limits.memory": fmt.Sprintf("%dMiB", v.Resources.Memory), "boot.autostart": "false", "cloud-init.user-data": change.CloudInit, "cloud-init.network-config": string(netJSON)}, "devices": map[string]any{"root": map[string]string{"type": "disk", "path": "/", "pool": "metal-fleet", "size": fmt.Sprintf("%dGiB", v.Resources.Disk)}, "eth0": map[string]string{"type": "nic", "name": "eth0", "network": "mfbr0", "hwaddr": mac, "ipv4.address": v.IP, "security.ipv4_filtering": "true", "security.mac_filtering": "true"}, "cloud-init": map[string]string{"type": "disk", "source": "cloud-init:config"}}}
		if v.Pooled {
			cfg["config"].(map[string]string)["user.one.pool"] = "true"
		}
		image, err := incusBaseImage(ctx)
		if err != nil {
			return err
		}
		if _, e = command(ctx, cfg, "init", image, v.Name, "--vm", "--profile", "metal-fleet"); e != nil {
			return e
		}
	}
	// The managed SSH proxy is published by SyncKeys after guest readiness.
	// Withdraw any persisted proxy before starting an existing disk.
	if existing != nil && ((existing.State != "running" && (action == provider.Start || action == provider.Create)) || action == provider.Restart) {
		if err := closeIncusSSH(ctx, v.Name); err != nil {
			return err
		}
	}
	switch action {
	case provider.Create, provider.Start:
		if existing == nil || existing.State != "running" {
			if e = run("start", v.Name); e != nil {
				return e
			}
		}
		if err := waitGuest(ctx, v.Name); err != nil {
			return err
		}
		if action == provider.Create && v.Pooled {
			// Install an empty fleet allowlist without publishing a proxy.
			private := *b
			private.Private = true
			return private.SyncKeys(ctx, v, nil)
		}
		return nil
	case provider.Stop:
		if existing.State == "stopped" {
			return nil
		}
		return run("stop", v.Name, "--timeout", "60")
	case provider.Restart:
		phase, err := command(ctx, nil, "config", "get", v.Name, "user.one.restart")
		if err != nil {
			return err
		}
		running := existing.State == "running"
		if strings.TrimSpace(string(phase)) != change.OperationID {
			if running {
				if err := run("stop", v.Name, "--timeout", "60"); err != nil {
					return err
				}
				running = false
			}
			if err := run("config", "set", v.Name, "user.one.restart="+change.OperationID); err != nil {
				return err
			}
		}
		if !running {
			if err := run("start", v.Name); err != nil {
				return err
			}
		}
		return waitGuest(ctx, v.Name)
	case provider.Delete:
		if existing.State != "stopped" {
			if e = run("stop", v.Name, "--timeout", "60"); e != nil {
				return e
			}
		}
		return run("delete", v.Name)
	case provider.Resize:
		if existing.State != "stopped" {
			return fmt.Errorf("stop the VM before resizing")
		}
		if e = run("config", "set", v.Name, "limits.cpu="+strconv.Itoa(v.Resources.CPU), fmt.Sprintf("limits.memory=%dMiB", v.Resources.Memory)); e != nil {
			return e
		}
		if e = run("config", "device", "set", v.Name, "root", fmt.Sprintf("size=%dGiB", v.Resources.Disk)); e == nil {
			return nil
		}
		return run("config", "device", "override", v.Name, "root", fmt.Sprintf("size=%dGiB", v.Resources.Disk))
	}
	return fmt.Errorf("unknown action")
}

func waitGuest(ctx context.Context, name string) error {
	for {
		if _, err := command(ctx, nil, "exec", name, "--", "true"); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("VM booted but guest agent is not ready: %w", ctx.Err())
		case <-time.After(3 * time.Second):
		}
	}
	if err := runGuestHelper(ctx, name, installer.GuestEgress, "-", "--wait-for-cloud-init"); err != nil {
		return fmt.Errorf("VM booted but cloud-init failed: %w", err)
	}
	return nil
}

// Use a root-owned file so account revocation cannot be bypassed by stale
// cloud-init keys in the fleet user's home. Existing SSH sessions stay open.
const syncKeysScript = `set -eu
install -d -m 755 /etc/ssh/sshd_config.d
umask 077
keys=$(mktemp /etc/ssh/one_authorized_keys.XXXXXX)
trap 'rm -f "$keys"' EXIT
cat > "$keys"
chmod 644 "$keys"
mv -f "$keys" /etc/ssh/one_authorized_keys
printf '%s\n' 'Match User fleet' '    AuthorizedKeysFile /etc/ssh/one_authorized_keys' '    PasswordAuthentication no' '    KbdInteractiveAuthentication no' 'Match all' > /etc/ssh/sshd_config.d/00-one-access.conf
# Debian cloud-init may create a minimal sshd_config before openssh-server
# installs its defaults. Restore PAM for locked, key-only accounts and load
# only One's snippets when the image has no drop-in include.
cfg=/etc/ssh/sshd_config
if ! grep -Eiq '^[[:space:]]*Include[[:space:]]+/etc/ssh/sshd_config[.]d/([*]|00-one-[*])[.]conf([[:space:]]|$)' "$cfg"; then
    tmp=$(mktemp /etc/ssh/one-config.XXXXXX)
    trap 'rm -f "$tmp"' EXIT
    {
        if ! grep -Eivq '^[[:space:]]*(#.*|PasswordAuthentication[[:space:]]+no[[:space:]]*)$' "$cfg"; then
            printf 'UsePAM yes\nKbdInteractiveAuthentication no\nSubsystem sftp internal-sftp\n'
        fi
        printf 'Include /etc/ssh/sshd_config.d/00-one-*.conf\n'
        cat "$cfg"
    } > "$tmp"
    /usr/sbin/sshd -t -f "$tmp"
    mv "$tmp" "$cfg"
fi
/usr/sbin/sshd -t
/usr/sbin/sshd -T -C user=fleet,host=localhost,addr=127.0.0.1 | grep -Fxq 'authorizedkeysfile /etc/ssh/one_authorized_keys'
systemctl reload ssh
`

func closeIncusSSH(ctx context.Context, name string) error {
	devices, err := command(ctx, nil, "config", "device", "list", name)
	if err != nil {
		return err
	}
	if slices.Contains(strings.Fields(string(devices)), "fleet-ssh") {
		_, err = command(ctx, nil, "config", "device", "remove", name, "fleet-ssh")
	}
	return err
}

func (b *Incus) ActivateWarm(ctx context.Context, m provider.Machine, script string, keys []string) error {
	if !m.Pooled || m.Name != poolName(m.ID) {
		return errors.New("invalid Incus pool activation")
	}
	return b.configureAccess(ctx, m, keys, script)
}

func (b *Incus) SyncKeys(ctx context.Context, v provider.Machine, keys []string) error {
	return b.configureAccess(ctx, v, keys, syncKeysScript)
}
func (b *Incus) configureAccess(ctx context.Context, v provider.Machine, keys []string, script string) error {
	for _, key := range keys {
		if _, err := normalizeKey(key); err != nil {
			return err
		}
	}
	// Verify ownership here too: a periodic key sync may run without Apply.
	id, err := command(ctx, nil, "config", "get", v.Name, "user.one.id")
	if err != nil {
		return err
	}
	if v.Pooled && strings.TrimSpace(string(id)) != v.ID {
		return errors.New("Incus pool identity changed")
	}
	if strings.TrimSpace(string(id)) == "" {
		managed, err := command(ctx, nil, "config", "get", v.Name, "user.metalfleet.managed")
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(managed)) != "true" {
			return fmt.Errorf("instance %s is unmanaged", v.Name)
		}
		if _, err := command(ctx, nil, "config", "set", v.Name, "user.one.id="+v.ID); err != nil {
			return err
		}
	} else if strings.TrimSpace(string(id)) != v.ID {
		return fmt.Errorf("instance %s belongs to a different machine ID", v.Name)
	}
	if err := closeIncusSSH(ctx, v.Name); err != nil {
		return err
	}
	_, err = command(ctx, strings.NewReader(strings.Join(keys, "\n")+"\n"), "exec", v.Name, "--mode", "non-interactive", "--", "sh", "-c", script)
	if err != nil {
		return err
	}
	if b.Private || (v.Pooled && len(keys) == 0) {
		return nil
	}
	_, err = command(ctx, nil, "config", "device", "add", v.Name, "fleet-ssh", "proxy", "nat=true",
		fmt.Sprintf("listen=tcp:%s:%d", v.SSHHost, v.SSHPort), "connect=tcp:"+v.IP+":22")
	return err
}

func (b *Incus) PlanNetwork(ctx context.Context, reserved []provider.Network) (provider.Network, error) {
	raw, err := command(ctx, nil, "network", "get", "mfbr0", "ipv4.address")
	if err != nil {
		return provider.Network{}, err
	}
	bridge := strings.TrimSpace(string(raw))
	parts := strings.Split(bridge, ".")
	if len(parts) != 4 || !strings.HasSuffix(bridge, "/24") {
		return provider.Network{}, errors.New("mfbr0 must use IPv4 /24")
	}
	prefix := strings.Join(parts[:3], ".")
	reserved = append(reserved, provider.Network{IP: strings.Split(bridge, "/")[0]})
	// Include unmanaged instances and existing DHCP leases in collision checks.
	raw, err = command(ctx, nil, "list", "--format=csv", "-c", "user.metalfleet.ssh-port,devices:eth0.ipv4.address")
	if err != nil {
		return provider.Network{}, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		p := strings.Split(line, ",")
		if len(p) >= 2 {
			n, _ := strconv.Atoi(p[0])
			reserved = append(reserved, provider.Network{SSHPort: n, IP: p[1]})
		}
	}
	raw, err = command(ctx, nil, "network", "list-leases", "mfbr0", "--format=csv")
	if err != nil {
		return provider.Network{}, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		for _, f := range strings.Split(line, ",") {
			if net.ParseIP(f) != nil {
				reserved = append(reserved, provider.Network{IP: f})
			}
		}
	}

	if b.Private {
		for i := 101; i <= 199; i++ {
			ip := prefix + "." + strconv.Itoa(i)
			if !slices.ContainsFunc(reserved, func(n provider.Network) bool { return n.IP == ip }) {
				return provider.Network{IP: ip}, nil
			}
		}
		return provider.Network{}, errors.New("no free guest IP")
	}
	return selectBridgeNetwork(b.PublicIP, prefix, reserved, func(port int) bool {
		l, err := net.Listen("tcp4", net.JoinHostPort(b.PublicIP, strconv.Itoa(port)))
		if err != nil {
			return false
		}
		l.Close()
		return true
	})
}

// Only the exit status is needed. Guest output must not enter controller
// diagnostics or accumulate in an unbounded host-side buffer.
func runGuestHelper(ctx context.Context, name string, input []byte, args ...string) error {
	command := []string{"--force-local", "--project", "default", "exec", name, "--mode", "non-interactive", "--", "python3"}
	cmd := exec.CommandContext(ctx, "incus", append(command, args...)...)
	cmd.Stdin = bytes.NewReader(input)
	return cmd.Run()
}

func (b *Incus) SyncEgress(ctx context.Context, m provider.Machine, manifest provider.GuestEgress) error {
	owned, err := command(ctx, nil, "config", "get", m.Name, "user.one.id")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(owned)) != m.ID || manifest.Machine != m.ID {
		return errors.New("guest identity changed")
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	encoded := base64.StdEncoding.EncodeToString(installer.GuestEgress)
	return runGuestHelper(ctx, m.Name, data, "-c", string(installer.GuestEgress), encoded)
}

func (b *Incus) checkMachine(ctx context.Context, m provider.Machine) error {
	raw, err := command(ctx, nil, "config", "get", m.Name, "user.one.id")
	if err != nil {
		return err
	}
	if m.ID == "" || strings.TrimSpace(string(raw)) != m.ID {
		return errors.New("guest identity changed")
	}
	return nil
}
func (b *Incus) HostKey(ctx context.Context, m provider.Machine) (string, error) {
	if err := b.checkMachine(ctx, m); err != nil {
		return "", err
	}
	// Only this operation consumes guest output. Limit it before parsing and
	// never include arbitrary guest bytes in diagnostics.
	cmd := exec.CommandContext(ctx, "incus", "--force-local", "--project", "default", "exec", m.Name, "--mode", "non-interactive", "--", "cat", "/etc/ssh/ssh_host_ed25519_key.pub")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err = cmd.Start(); err != nil {
		return "", err
	}
	raw, readErr := io.ReadAll(io.LimitReader(pipe, 4097))
	pipe.Close()
	if err = cmd.Wait(); err != nil || readErr != nil || len(raw) > 4096 {
		return "", errors.New("cannot read provisioned guest host key")
	}
	return normalizeKey(string(raw))
}
func (b *Incus) InstallCertificate(ctx context.Context, m provider.Machine, cert string) error {
	if err := b.checkMachine(ctx, m); err != nil {
		return err
	}
	_, err := command(ctx, strings.NewReader(cert), "exec", m.Name, "--mode", "non-interactive", "--", "sh", "-c", provider.InstallHostCertificate)
	return err
}
