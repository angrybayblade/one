package one

import (
	"bytes"
	"context"
	"database/sql"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"time"

	"metalfleet/provider"
)

// Each One machine is a first-level VZ guest. Keep Lima's instances, keys and
// defaults separate from the server account's interactive Lima installation.
type vzDriver struct {
	home  string
	store *Store
}

func openVZ(c Config, store *Store) (provider.Driver, error) {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return nil, errors.New("vz requires macOS on Apple silicon")
	}
	if c.SSHMode != "tunnel" {
		return nil, errors.New("vz requires ssh_mode tunnel")
	}
	home, err := filepath.Abs(filepath.Join(c.DataDir, "lima"))
	if err != nil {
		return nil, err
	}
	if len(filepath.Join(home, "vm-0123456789abcdef", "default_ep.sock")) >= 104 {
		return nil, errors.New("data_dir too long for Lima's macOS socket paths")
	}
	if err = os.MkdirAll(home, 0700); err != nil {
		return nil, err
	}
	if st, err := os.Lstat(home); err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return nil, errors.New("Lima home must be a private directory")
	}
	if _, err := exec.LookPath("limactl"); err != nil {
		return nil, errors.New("vz requires Lima 2.3 or later on PATH")
	}
	return &vzDriver{home: home, store: store}, nil
}

func (d *vzDriver) run(ctx context.Context, in io.Reader, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "limactl", args...)
	cmd.Env = append(os.Environ(), "LIMA_HOME="+d.home)
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin = in
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		if x, ok := err.(*exec.ExitError); ok {
			_ = atomicSSH(filepath.Join(d.home, "last-error.log"), x.Stderr)
		}
		// Lima diagnostics may contain the provision script. Never send it to clients.
		return nil, fmt.Errorf("limactl %s failed (%w); inspect last-error.log in %s", args[0], err, d.home)
	}
	return out, nil
}

func (d *vzDriver) Capacity(ctx context.Context) (provider.Capacity, error) {
	var c provider.Capacity
	raw, err := exec.CommandContext(ctx, "sysctl", "-n", "hw.ncpu", "hw.memsize").Output()
	if err != nil {
		return c, err
	}
	var mem int64
	if _, err = fmt.Sscan(string(raw), &c.Total.CPU, &mem); err != nil {
		return c, err
	}
	c.Total.Memory = mem >> 20
	raw, err = exec.CommandContext(ctx, "df", "-Pk", d.home).Output()
	if err != nil {
		return c, err
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var disk, free, used int64
	var device string
	if _, err = fmt.Sscan(lines[len(lines)-1], &device, &disk, &used, &free); err != nil {
		return c, err
	}
	c.Total.Disk = disk >> 20
	c.FreeDisk = free >> 20
	return c, nil
}

func vzNetwork(slot int) provider.Network {
	return provider.Network{Slot: slot, IP: fmt.Sprintf("10.231.0.%d", slot)}
}
func (*vzDriver) PlanNetwork(ctx context.Context, reserved []provider.Network) (provider.Network, error) {
	used := map[string]bool{}
	for _, n := range reserved {
		used[n.IP] = true
	}
	for slot := 1; slot <= 254; slot++ {
		n := vzNetwork(slot)
		if !used[n.IP] {
			return n, ctx.Err()
		}
	}
	return provider.Network{}, errors.New("no free VZ guest addresses")
}

func validVZMachine(m provider.Machine) bool {
	return machineIDPattern.MatchString(m.ID) && validName(m.Name) && m.Slot >= 1 && m.Slot <= 254 && m.Network == vzNetwork(m.Slot)
}

type vzInfo struct {
	Name, Status, VMType, Arch, SSHAddress string
	SSHLocalPort, CPUs                     int
	Memory, Disk                           int64
	Config                                 struct{ Param map[string]string }
}

func (d *vzDriver) list(ctx context.Context) ([]vzInfo, error) {
	raw, err := d.run(ctx, nil, "list", "--format", "json")
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var out []vzInfo
	for {
		var item vzInfo
		if err := dec.Decode(&item); err == io.EOF {
			return out, nil
		} else if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
}

func (i vzInfo) instance() (provider.Instance, error) {
	p := i.Config.Param
	slot, _ := strconv.Atoi(p["oneSlot"])
	m := provider.Machine{ID: p["oneID"], Name: p["oneName"], Network: vzNetwork(slot), Resources: Resources{CPU: i.CPUs, Memory: i.Memory >> 20, Disk: i.Disk >> 30}}
	if !validVZMachine(m) || poolName(m.ID) != i.Name || i.VMType != "vz" || i.Arch != "aarch64" || p["oneIP"] != m.IP || len(p["oneSecret"]) != 64 || m.Resources.Validate() != nil {
		return provider.Instance{}, errors.New("invalid VZ ownership or resource metadata")
	}
	if i.Status != "Running" && i.Status != "Stopped" {
		return provider.Instance{}, fmt.Errorf("unexpected Lima status %q for %s", i.Status, i.Name)
	}
	return provider.Instance{Machine: m, State: strings.ToLower(i.Status)}, nil
}

// The seed disk keeps its original label. The durable binding is authoritative
// for a claimed guest, even during replay of an interrupted activation.
func (d *vzDriver) resolve(i vzInfo) (provider.Instance, bool, error) {
	pooled := i.Config.Param["onePool"] == "true"
	var name string
	if pooled {
		if i.Config.Param["oneName"] != i.Name {
			return provider.Instance{}, false, errors.New("invalid VZ spare label")
		}
		err := d.store.Get(bindingKind, i.Config.Param["oneID"], &name)
		if errors.Is(err, sql.ErrNoRows) {
			return provider.Instance{}, true, nil
		}
		if err != nil || !validName(name) {
			return provider.Instance{}, false, errors.New("invalid VZ binding")
		}
	}
	v, err := i.instance()
	if pooled {
		v.Name = name
	}
	return v, false, err
}

func (d *vzDriver) Inventory(ctx context.Context) ([]provider.Instance, error) {
	items, err := d.list(ctx)
	if err != nil {
		return nil, err
	}
	return d.inventoryFrom(items)
}

func (d *vzDriver) inventoryFrom(items []vzInfo) ([]provider.Instance, error) {
	var out []provider.Instance
	for _, i := range items {
		if i.Config.Param["oneID"] == "" {
			continue
		}
		instance, spare, err := d.resolve(i)
		if spare {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, instance)
	}
	return out, nil
}

func (d *vzDriver) lookup(ctx context.Context, m provider.Machine) (*vzInfo, error) {
	if !validVZMachine(m) {
		return nil, errors.New("invalid VZ machine")
	}
	items, err := d.list(ctx)
	if err != nil {
		return nil, err
	}
	return d.lookupIn(items, m)
}
func (d *vzDriver) lookupIn(items []vzInfo, m provider.Machine) (*vzInfo, error) {
	if !validVZMachine(m) {
		return nil, errors.New("invalid VZ machine")
	}
	for _, i := range items {
		if i.Name != poolName(m.ID) {
			continue
		}
		v, spare, err := d.resolve(i)
		if spare {
			var reserved provider.Machine
			if d.store.Get(spareKind, m.ID, &reserved) != nil || reserved != m {
				return nil, errors.New("unreserved VZ spare")
			}
			v, err = i.instance()
			if v.Resources != m.Resources {
				return nil, errors.New("VZ spare size mismatch")
			}
		}
		if err != nil || v.ID != m.ID || v.Name != m.Name || v.Network != m.Network {
			return nil, errors.New("VZ machine identity mismatch")
		}
		return &i, nil
	}
	return nil, nil
}

//go:embed guest/vz.py
var vzSetup string

func vzSpec(c provider.Change, spare bool) ([]byte, error) {
	if !validVZMachine(c.Machine) || c.CloudInit == "" {
		return nil, errors.New("invalid VZ provisioning request")
	}
	return json.Marshal(map[string]any{
		"images": []map[string]string{{
			"location": "https://cloud.debian.org/images/cloud/trixie/20261130-2678/debian-13-genericcloud-arm64-20261130-2678.qcow2",
			"arch":     "aarch64",
			"digest":   "sha512:8254d49dc756d25f7b0f4cf867eeef535882603734e8db258670da42e29cc58dc0c0b72792ae4be26a64aa75d9be80c608cba7e5928822f36394ea2b5ae7a050",
		}},
		"vmType": "vz", "plain": true, "mounts": []string{},
		"cpus": c.Resources.CPU, "memory": fmt.Sprintf("%dMiB", c.Resources.Memory), "disk": fmt.Sprintf("%dGiB", c.Resources.Disk),
		"ssh":         map[string]bool{"loadDotSSHPubKeys": false},
		"user":        map[string]string{"name": "oneadmin"},
		"networkOpts": map[string]bool{"hostLoopback": false},
		"param": map[string]string{
			"onePool": strconv.FormatBool(spare), "oneID": c.ID, "oneName": c.Name, "oneSlot": strconv.Itoa(c.Slot),
			"oneIP": c.IP, "oneSecret": randomToken(),
			"oneConfig": base64.StdEncoding.EncodeToString([]byte(c.CloudInit)),
		},
		"provision": []map[string]string{{"mode": "system", "script": vzSetup}},
	})
}

func (d *vzDriver) Apply(ctx context.Context, c provider.Change) (provider.Network, error) {
	return d.apply(ctx, c, false)
}
func (d *vzDriver) apply(ctx context.Context, c provider.Change, spare bool) (provider.Network, error) {
	var zero provider.Network
	i, err := d.lookup(ctx, c.Machine)
	if err != nil {
		return zero, err
	}
	if spare && i != nil {
		var binding string
		if i.Config.Param["onePool"] != "true" || !errors.Is(d.store.Get(bindingKind, c.ID, &binding), sql.ErrNoRows) {
			return zero, errors.New("refusing to manage an assigned guest as a spare")
		}
	}
	name := poolName(c.ID)
	if c.Action == provider.Delete {
		if i != nil {
			_, err = d.run(ctx, nil, "delete", "--force", name)
		}
		return zero, err
	}
	if err = c.Resources.Validate(); err != nil {
		return zero, err
	}
	if i == nil {
		if c.Action != provider.Create {
			return zero, errors.New("VZ machine is missing")
		}
		spec, err := vzSpec(c, spare)
		if err != nil {
			return zero, err
		}
		if _, err = d.run(ctx, bytes.NewReader(spec), "create", "--tty=false", "--name="+name, "-"); err != nil {
			return zero, err
		}
	}
	running := i != nil && i.Status == "Running"
	switch c.Action {
	case provider.Resize:
		if running || c.Resources.Disk < i.Disk>>30 {
			return zero, errors.New("VZ resize requires a stopped guest and cannot shrink disk")
		}
		_, err = d.run(ctx, nil, "edit", "--tty=false", fmt.Sprintf("--cpus=%d", c.Resources.CPU), fmt.Sprintf("--memory=%g", float64(c.Resources.Memory)/1024), fmt.Sprintf("--disk=%d", c.Resources.Disk), name)
		return c.Network, err
	case provider.Stop, provider.Restart:
		if running {
			if _, err = d.run(ctx, nil, "stop", name); err != nil {
				return zero, err
			}
			running = false
		}
		if c.Action == provider.Stop {
			return c.Network, nil
		}
	case provider.Create, provider.Start:
	default:
		return zero, errors.New("unsupported VZ operation")
	}
	if !running {
		if _, err = d.run(ctx, nil, "start", "--tty=false", name); err != nil {
			return zero, err
		}
	}
	if !spare {
		_, err = d.HostKey(ctx, c.Machine)
	}
	return c.Network, err
}
