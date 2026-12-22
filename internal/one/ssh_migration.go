package one

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"metalfleet/provider"
)

func supportsSSHTunnel(name string) bool {
	return name == "incus" || name == "firecracker" || name == "qemu" || name == "vz"
}

func verifyCutover(ctx context.Context, p Profile, vms []VM, out io.Writer) error {
	verified := false
	for _, v := range vms {
		if v.State == "stopped" {
			continue
		}
		if !v.SSHReady || v.SSHMode != "migration" {
			return fmt.Errorf("%s is not ready for SSH cutover", v.Name)
		}
		if !verified {
			job, cancel := context.WithTimeout(ctx, 30*time.Second)
			err := runFleetSSH(job, p, v, []string{"-oBatchMode=yes", "true"}, io.Discard, out)
			cancel()
			if err != nil {
				return fmt.Errorf("SSH migration test failed: %w", err)
			}
			verified = true
		}
	}
	if !verified && len(vms) > 0 {
		return errors.New("start a VM to verify tunnel access before cutover")
	}
	return nil
}

func resolveInstallMode(path string, c Config, current *Config) error {
	if c.SSHMode == "auto" {
		c.SSHMode = "direct"
		if current != nil {
			c.SSHMode = current.mode()
		} else if supportsSSHTunnel(c.Provider) {
			c.SSHMode = "tunnel"
		}
	}
	if c.mode() != "direct" && (!c.tunnels() || !supportsSSHTunnel(c.Provider)) {
		return errors.New("invalid or unsupported SSH transport")
	}
	if current != nil {
		c.SSHLimits = current.SSHLimits
		if current.mode() == "direct" && c.SSHMode == "tunnel" {
			return errors.New("use --ssh-mode migration first; existing guest ports left unchanged")
		}
		if current.mode() == "migration" && c.SSHMode == "tunnel" {
			if !gatewayAvailable() {
				return errors.New("SSH gateway is offline; restore migration before cutover")
			}
			raw, err := os.ReadFile(filepath.Join(filepath.Dir(path), "verified-ssh.json"))
			var verified []VM
			if err != nil || json.Unmarshal(raw, &verified) != nil || verified == nil {
				return errors.New("cutover needs a verified workstation; run one login and retry")
			}
			store, err := OpenStore(current.DataDir)
			if err != nil {
				return err
			}
			defer store.Close()
			def, err := current.selectProvider()
			if err != nil {
				return err
			}
			driver, err := def.Open(*current, store)
			if err != nil {
				return err
			}
			job, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := NewEngine(*current, store, driver).checkCutover(job, verified); err != nil {
				return err
			}
		}
	}
	return SaveConfig(path, c)
}

// Compare the workstation snapshot with both the durable reservations and the
// provider. A guest may have been replaced while the installer was running.
func (e *Engine) checkCutover(ctx context.Context, verified []VM) error {
	enrollment, ok := e.Backend.(provider.HostEnrollment)
	if !ok {
		return errors.New("provider lacks trusted SSH enrollment")
	}
	vms, err := e.VMs()
	if err != nil {
		return err
	}
	ops, err := e.Store.activeOperations()
	if err != nil {
		return err
	}
	if len(ops) > 0 {
		return errors.New("wait for pending VM operations before SSH cutover")
	}
	inventory, err := e.inventory(ctx)
	if err != nil {
		return err
	}
	if len(verified) != len(vms) || len(inventory) != len(vms) {
		return errors.New("fleet changed during cutover")
	}
	previous := make(map[string]VM, len(verified))
	for _, v := range verified {
		previous[v.ID] = v
	}
	actual := make(map[string]provider.Instance, len(inventory))
	for _, item := range inventory {
		actual[item.ID] = item
	}
	var authority string
	if err := e.Store.Get("settings", "ssh-ca", &authority); err != nil || authority == "" {
		return errors.New("missing SSH authority during cutover")
	}
	keys, revision, err := e.accessKeys()
	if err != nil {
		return err
	}
	for _, v := range vms {
		prior, observed := previous[v.ID], actual[v.ID]
		n := v.machine().Network
		if v.ID == "" || !validName(v.Name) || v.Desired != v.State || (v.State != "running" && v.State != "stopped") ||
			prior.SSHMode != "migration" || prior.Name != v.Name || prior.State != v.State || prior.machine().Network != n ||
			observed.Name != v.Name || observed.State != v.State || observed.Network != n || e.Config.validateNetwork(n) != nil {
			return fmt.Errorf("machine %s changed during cutover; retry", v.Name)
		}
		// A stopped Incus VM has no running agent. Its immutable provider ID
		// was checked above and its key will be enrolled on the next boot.
		if _, incus := e.Backend.(*Incus); incus && v.State == "stopped" {
			continue
		}
		raw, err := enrollment.HostKey(ctx, v.machine())
		if err != nil {
			return fmt.Errorf("missing provisioned key for %s: %w", v.Name, err)
		}
		key, err := normalizeKey(raw)
		if err != nil {
			return fmt.Errorf("invalid provisioned key for %s", v.Name)
		}
		if v.State == "stopped" {
			continue
		}
		var rec hostRecord
		if !prior.SSHReady || observed.AccessPending || v.AccessError != "" || len(keys) == 0 || v.AccessRevision != revision ||
			e.Store.Get("ssh-host", v.ID, &rec) != nil || rec.Retired || rec.Key != key || rec.Authority != authority ||
			rec.Host != v.Name+"."+e.Config.Domain || rec.IP != v.IP || !rec.Expires.After(time.Now()) {
			return fmt.Errorf("SSH enrollment for %s changed during cutover; retry", v.Name)
		}
	}
	return nil
}

// Called with the old service stopped. Existing driver records retain the
// original publication details so an explicit rollback can restore them.
func (e *Engine) prepareTransport(ctx context.Context) error {
	if e.Config.providerName() == "incus" && e.Config.SSHMode == "tunnel" {
		inventory, err := e.inventory(ctx)
		if err != nil {
			return err
		}
		for _, item := range inventory {
			if !validName(item.Name) || item.ID == "" {
				return errors.New("enroll managed Incus identities before cutover")
			}
			runtimeName := item.Name
			if item.Pooled {
				runtimeName = poolName(item.ID)
			}
			if err = closeIncusSSH(ctx, runtimeName); err != nil {
				return err
			}
		}
	}
	vms, err := e.VMs()
	if err != nil {
		return err
	}
	for _, v := range vms {
		if v.SSHMode != e.Config.mode() {
			v.AccessRevision = ""
			if err = e.Store.Put("vm", v.Name, v); err != nil {
				return err
			}
		}
	}
	return nil
}
