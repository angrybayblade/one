// An executable provider receives exactly one request on stdin per invocation.
package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

const ProtocolVersion = 1

type Request struct {
	Private     bool   `json:"private,omitempty"`
	Script      string `json:"script,omitempty"`
	Certificate string `json:"certificate,omitempty"`

	Version  int          `json:"version"`
	Method   string       `json:"method"`
	Provider string       `json:"provider"`
	PublicIP string       `json:"public_ip"`
	DataDir  string       `json:"data_dir"`
	Change   *Change      `json:"change,omitempty"`
	Machine  *Machine     `json:"machine,omitempty"`
	Keys     []string     `json:"keys"`
	Egress   *GuestEgress `json:"egress,omitempty"`
	Reserved []Network    `json:"reserved,omitempty"`
}

type executable struct {
	path string
	base Request
}
type planningExecutable struct{ executable }
type managedTAPExecutable struct{ planningExecutable }

// NewExecutable opens a trusted local program speaking One's v1 JSON protocol.
func NewExecutable(path, name, publicIP, dataDir string, plansNetwork bool) Driver {
	d := executable{path, Request{Version: ProtocolVersion, Provider: name, PublicIP: publicIP, DataDir: dataDir}}
	if plansNetwork {
		return planningExecutable{d}
	}
	return d
}

// NewManagedTAPExecutable opens a bundled Linux runtime with One-managed TAP
// networking and guest enrollment. Generic v1 packages need neither extension.
func NewManagedTAPExecutable(path, name, publicIP, dataDir string) Driver {
	d := executable{path, Request{Version: ProtocolVersion, Provider: name, PublicIP: publicIP, DataDir: dataDir}}
	return managedTAPExecutable{planningExecutable{d}}
}

// Drain excess output without buffering it or deadlocking the child.
type limitedOutput struct {
	data     bytes.Buffer
	limit    int
	exceeded bool
}

func (b *limitedOutput) Write(p []byte) (int, error) {
	n := min(len(p), b.limit-b.data.Len())
	b.data.Write(p[:n])
	if n != len(p) {
		b.exceeded = true
	}
	return len(p), nil
}
func (d executable) call(ctx context.Context, r Request, result any) error {
	r.Private = d.base.Private
	r.Version, r.Provider, r.PublicIP, r.DataDir = d.base.Version, d.base.Provider, d.base.PublicIP, d.base.DataDir
	input, err := json.Marshal(r)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, d.path)
	cancelProcessGroup(cmd)
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin = bytes.NewReader(input)
	out, log := &limitedOutput{limit: 8 << 20}, &limitedOutput{limit: 8192}
	cmd.Stdout, cmd.Stderr = out, log
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s %s: %w: %s", r.Provider, r.Method, err, strings.TrimSpace(log.data.String()))
	}
	if out.exceeded {
		return errors.New("provider response exceeds 8 MiB")
	}
	var reply struct {
		Version int             `json:"version"`
		Result  json.RawMessage `json:"result"`
	}
	if err = json.Unmarshal(out.data.Bytes(), &reply); err != nil {
		return fmt.Errorf("invalid provider response: %w", err)
	}
	if reply.Version != ProtocolVersion || len(reply.Result) == 0 || string(reply.Result) == "null" {
		return errors.New("provider returned an invalid v1 response")
	}
	return json.Unmarshal(reply.Result, result)
}

func (d executable) Capacity(ctx context.Context) (c Capacity, err error) {
	err = d.call(ctx, Request{Method: "capacity"}, &c)
	if err == nil && (c.Total.CPU <= 0 || c.Total.Memory <= 0 || c.Total.Disk <= 0 || c.FreeDisk < 0) {
		err = errors.New("invalid provider capacity")
	}
	return
}
func (d executable) Inventory(ctx context.Context) (items []Instance, err error) {
	err = d.call(ctx, Request{Method: "inventory"}, &items)
	return
}
func (d executable) Apply(ctx context.Context, c Change) (n Network, err error) {
	err = d.call(ctx, Request{Method: "apply", Change: &c}, &n)
	return
}
func (d executable) SyncKeys(ctx context.Context, m Machine, keys []string) error {
	if keys == nil {
		keys = []string{}
	}
	return d.call(ctx, Request{Method: "sync_keys", Machine: &m, Keys: keys}, &struct{}{})
}
func (d planningExecutable) PlanNetwork(ctx context.Context, reserved []Network) (n Network, err error) {
	err = d.call(ctx, Request{Method: "plan_network", Reserved: reserved}, &n)
	return
}

func (d managedTAPExecutable) SyncEgress(ctx context.Context, m Machine, manifest GuestEgress) error {
	return d.call(ctx, Request{Method: "sync_egress", Machine: &m, Egress: &manifest}, &struct{}{})
}

func NewTAPDriver(path, name, publicIP, dataDir string, private bool) Driver {
	d := NewManagedTAPExecutable(path, name, publicIP, dataDir).(managedTAPExecutable)
	d.base.Private = private
	return d
}
func (d managedTAPExecutable) HostKey(ctx context.Context, m Machine) (string, error) {
	var key string
	err := d.call(ctx, Request{Method: "host_key", Machine: &m}, &key)
	return key, err
}
func (d managedTAPExecutable) InstallCertificate(ctx context.Context, m Machine, cert string) error {
	return d.call(ctx, Request{Method: "host_certificate", Machine: &m, Certificate: cert, Script: InstallHostCertificate}, &struct{}{})
}

// WarmSSH prepares the existing restricted management channel before a
// tunnel-only guest is assigned. The private key stays on the local host.
func (d managedTAPExecutable) WarmSSH(ctx context.Context, m Machine) (*ssh.Client, string, error) {
	var credentials struct {
		HostKey  string `json:"host_key"`
		Identity string `json:"identity"`
	}
	if !d.base.Private || !m.Pooled || m.SSHPort != 0 {
		return nil, "", errors.New("expected a private pool guest")
	}
	if err := d.call(ctx, Request{Method: "warm_ssh", Machine: &m}, &credentials); err != nil {
		return nil, "", err
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(credentials.HostKey))
	if err != nil || pub.Type() != ssh.KeyAlgoED25519 {
		return nil, "", errors.New("invalid provisioned guest host key")
	}
	raw, err := os.ReadFile(credentials.Identity)
	if err != nil {
		return nil, "", err
	}
	signer, err := ssh.ParsePrivateKey(raw)
	if err != nil {
		return nil, "", err
	}
	address := net.JoinHostPort(m.IP, "22")
	sock, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, "", err
	}
	stop := context.AfterFunc(ctx, func() { sock.Close() })
	defer stop()
	sock.SetDeadline(time.Now().Add(10 * time.Second))
	conn, ch, req, err := ssh.NewClientConn(sock, address, &ssh.ClientConfig{User: "fleet", HostKeyCallback: ssh.FixedHostKey(pub), HostKeyAlgorithms: []string{ssh.KeyAlgoED25519}, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}})
	if err != nil {
		sock.Close()
		return nil, "", err
	}
	sock.SetDeadline(time.Time{})
	return ssh.NewClient(conn, ch, req), credentials.HostKey, nil
}

func (d managedTAPExecutable) ActivateWarm(ctx context.Context, m Machine, script string, keys []string) error {
	return d.call(ctx, Request{Method: "activate_warm", Machine: &m, Script: script, Keys: keys}, &struct{}{})
}

func (d managedTAPExecutable) CheckWarmPool(ctx context.Context) error {
	var caps struct {
		Warm bool `json:"warm_pool"`
	}
	if err := d.call(ctx, Request{Method: "capabilities"}, &caps); err != nil {
		return err
	}
	if !caps.Warm {
		return errors.New("upgrade the installed VM driver before enabling warm_pool")
	}
	return nil
}
func (d managedTAPExecutable) CheckEnrollment(ctx context.Context) error {
	var caps struct {
		Enrollment bool `json:"host_enrollment"`
	}
	if err := d.call(ctx, Request{Method: "capabilities"}, &caps); err != nil {
		return err
	}
	if !caps.Enrollment {
		return errors.New("upgrade the guest driver to support SSH enrollment")
	}
	return nil
}
