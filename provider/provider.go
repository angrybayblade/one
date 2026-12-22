// Package provider defines One's VM runtime contract.
package provider

import (
	"context"
	"errors"
	"net/netip"
)

// Resources uses vCPUs, MiB of RAM, and GiB of persistent disk.
type Resources struct {
	CPU    int   `json:"cpu"`
	Memory int64 `json:"memory_mib"`
	Disk   int64 `json:"disk_gib"`
}

func (r Resources) Validate() error {
	if r.CPU < 1 || r.CPU > 1024 || r.Memory < 512 || r.Memory > 16*1024*1024 || r.Disk < 10 || r.Disk > 1024*1024 {
		return errors.New("resources require CPU 1–1024, memory >=512 MiB, disk >=10 GiB")
	}
	return nil
}

type Capacity struct {
	Total    Resources `json:"total"`
	FreeDisk int64     `json:"free_disk_gib"` // physically available GiB, before One's reserve
}

// Network contains the guest IPv4 reachable by One's gateway and the SSH
// endpoint reachable by the workstation. All guests use the fleet SSH user.
type Network struct {
	Slot    int    `json:"slot,omitempty"` // one-based private allocation, independent of publication
	IP      string `json:"ip"`
	SSHHost string `json:"ssh_host"`
	SSHPort int    `json:"ssh_port"`
}

// Validate checks the IPv4 endpoints supported by One's gateway and CLI.
func (n Network) Validate() error {
	guest, guestErr := netip.ParseAddr(n.IP)
	ssh, sshErr := netip.ParseAddr(n.SSHHost)
	if guestErr != nil || !guest.Is4() || !guest.IsGlobalUnicast() ||
		sshErr != nil || !ssh.Is4() || !ssh.IsGlobalUnicast() || n.SSHPort < 1 || n.SSHPort > 65535 {
		return errors.New("provider returned an invalid guest IPv4 or SSH endpoint")
	}
	return nil
}

type Machine struct {
	// Pooled marks a Linux runtime whose stable name is independent of the user's DNS name.
	Pooled    bool      `json:"pooled,omitempty"`
	ID        string    `json:"id"` // stable One ID, persisted before any runtime mutation
	Name      string    `json:"name"`
	Resources Resources `json:"resources"`
	Network   `json:"network"`
}

type Instance struct {
	Machine
	AccessPending bool   `json:"access_pending,omitempty"` // host requests an SSH allowlist refresh
	State         string `json:"state"`                    // running or stopped; other observed states are displayed verbatim
}

type Action string

const (
	Create  Action = "create"
	Start   Action = "start"
	Stop    Action = "stop"
	Restart Action = "restart"
	Resize  Action = "resize"
	Delete  Action = "delete"
)

// OperationID identifies a queued operation across retries. Machine.ID identifies
// the same persistent disk across operations, including after a host reboot.
type Change struct {
	OperationID string `json:"operation_id"`
	Action      Action `json:"action"`
	CloudInit   string `json:"cloud_init,omitempty"` // Create only: One's first-boot guest configuration.
	Machine
}

// Driver implementations must honor context cancellation. Inventory is a full
// snapshot of owned instances; return an error if it cannot be completed.
// Apply may be replayed after interruption. On success return the machine's
// current network, or zero for Delete. Boot actions wait for guest readiness.
// SyncKeys replaces the complete fleet-user allowlist, including an empty list.
type Driver interface {
	Capacity(context.Context) (Capacity, error)
	Inventory(context.Context) ([]Instance, error)
	Apply(context.Context, Change) (Network, error)
	SyncKeys(context.Context, Machine, []string) error
}

// NetworkPlanner is optional for providers which allocate addresses locally.
// Planning is read-only. One serializes and persists reservations with create.
// Other drivers can obtain their endpoints during Apply(Create).
type NetworkPlanner interface {
	PlanNetwork(context.Context, []Network) (Network, error)
}

// ResizeMode describes when a driver can apply a resource change. Disks grow only.
type ResizeMode string

const (
	ResizeUnsupported ResizeMode = ""
	ResizeStopped     ResizeMode = "stopped"
	ResizeOnline      ResizeMode = "online"
)

// GuestEgress is the complete public enrollment for a machine. The package
// never receives upstream credentials, CA signing keys, or gateway leaf keys.
type GuestEgress struct {
	Machine  string       `json:"machine"`
	Revision int64        `json:"revision"`
	Entries  []EgressHost `json:"entries"`
}
type EgressHost struct {
	GuestEnv    string `json:"guest_env,omitempty"`
	Host        string `json:"host"`
	CA          string `json:"ca"`
	Placeholder string `json:"placeholder"`
}

// EgressInstaller is optional. A driver verifies the immutable VM identity
// before applying the manifest, including an empty manifest after revocation.
type EgressInstaller interface {
	SyncEgress(context.Context, Machine, GuestEgress) error
}

// HostEnrollment uses the provider's trusted provisioning channel, never TOFU.
// Both operations must check the immutable identity of the guest.
type HostEnrollment interface {
	HostKey(context.Context, Machine) (string, error)
	InstallCertificate(context.Context, Machine, string) error
}

// WarmActivator executes One's activation script on a verified, prebooted
// machine. An empty allowlist must leave direct SSH closed. The controller
// calls SyncKeys to publish access after the final readiness check.
type WarmActivator interface {
	ActivateWarm(context.Context, Machine, string, []string) error
}

const InstallHostCertificate = `set -eu
cd /etc/ssh
umask 022
cat > one-host-cert.pub.new
mv one-host-cert.pub.new one-host-cert.pub
printf 'HostCertificate /etc/ssh/one-host-cert.pub\n' > sshd_config.d/00-one-host.conf
/usr/sbin/sshd -t
/usr/sbin/sshd -T | grep -Fxq 'hostcertificate /etc/ssh/one-host-cert.pub'
systemctl reload ssh`
