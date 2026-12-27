package one

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"metalfleet/provider"
)

var Version = "0.1.0"

// RuntimeID identifies the executable before the dashboard hash is injected.
// Empty for development and legacy builds, where updates restart both services.
var RuntimeID string

// BuildID is set by the release builder to bind dashboard assets to a release.
var BuildID = "development"

type Resources = provider.Resources
type VM struct {
	Pooled            bool   `json:"pooled,omitempty"`
	ActivationPending bool   `json:"activation_pending,omitempty"`
	SSHMode           string `json:"ssh_mode"`
	SSHDestination    string `json:"ssh_destination,omitempty"`
	SSHReady          bool   `json:"ssh_ready"`
	Slot              int    `json:"slot,omitempty"`

	AccessRevision string    `json:"access_revision,omitempty"`
	AccessStatus   string    `json:"access_status,omitempty"`
	AccessError    string    `json:"access_error,omitempty"`
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	State          string    `json:"state"`
	Desired        string    `json:"desired_state"`
	Resources      Resources `json:"resources"`
	SSHHost        string    `json:"ssh_host,omitempty"`
	SSHPort        int       `json:"ssh_port"`
	IP             string    `json:"private_ip"`
	PublicKey      string    `json:"public_key,omitempty"`
	Port           int       `json:"http_port"`
	Visibility     string    `json:"visibility"`
	URL            string    `json:"url"`
	SSHCommand     string    `json:"ssh_command"`
	Error          string    `json:"error,omitempty"`
	Created        time.Time `json:"created_at"`
}
type Operation struct {
	Warm     bool       `json:"warm,omitempty"`
	ID       string     `json:"id"`
	VM       string     `json:"vm"`
	Action   string     `json:"action"`
	Status   string     `json:"status"`
	Error    string     `json:"error,omitempty"`
	Created  time.Time  `json:"created_at"`
	Finished *time.Time `json:"finished_at,omitempty"`
}
type Capacity struct {
	WarmPool  *WarmPoolStatus `json:"warm_pool,omitempty"`
	Total     Resources       `json:"total"`
	Reserved  Resources       `json:"reserved"`
	Allocated Resources       `json:"allocated"`
	FreeDisk  int64           `json:"free_disk_gib"`
}
type Config struct {
	ManagementSSH            string          `json:"management_ssh,omitempty"`
	AllowPublicManagementSSH bool            `json:"allow_public_management_ssh,omitempty"`
	WarmPool                 *WarmPoolConfig `json:"warm_pool,omitempty"`
	SSHMode                  string          `json:"ssh_mode,omitempty"`
	SSHLimits                SSHLimits       `json:"ssh_limits,omitzero"`

	Provider        string    `json:"provider,omitempty"`
	DevUI           string    `json:"-"` // Explicit loopback-only development frontend; never persisted.
	DevLogin        bool      `json:"-"`
	DNSProvider     string    `json:"dns_provider,omitempty"`
	DNSFile         string    `json:"dns_credential_file,omitempty"`
	Domain          string    `json:"domain"`
	DashboardAtApex bool      `json:"dashboard_at_apex,omitempty"`
	HTTPSPort       uint16    `json:"https_port,omitempty"`
	PublicIP        string    `json:"public_ip"`
	Listen          string    `json:"listen"`
	DataDir         string    `json:"data_dir"`
	Assets          string    `json:"assets"`
	Demo            bool      `json:"demo"`
	Reserve         Resources `json:"reserve"`
}
type Credential struct {
	KeyID   string    `json:"key_id,omitempty"`
	Device  bool      `json:"device,omitempty"`
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Kind    string    `json:"kind"`
	Hash    string    `json:"hash"`
	Host    string    `json:"host,omitempty"`
	Expires time.Time `json:"expires"`
	Created time.Time `json:"created_at"`
}
type Key struct {
	Fingerprint string `json:"fingerprint,omitempty"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	PublicKey   string `json:"public_key"`
}

var namePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func validName(s string) bool {
	return namePattern.MatchString(s) && s != "one" && s != "www" && s != "api" && s != "auth"
}
func ValidDomain(s string) bool {
	if len(s) > 189 || !strings.Contains(s, ".") {
		return false
	}
	for _, p := range strings.Split(s, ".") {
		if !namePattern.MatchString(p) {
			return false
		}
	}
	return true
}
func ValidIP(s string) bool {
	a, e := netip.ParseAddr(s)
	return e == nil && a.Is4() && a.IsGlobalUnicast()
}
func normalizeKey(s string) (string, error) {
	s = strings.TrimSpace(s)
	if strings.ContainsAny(s, "\r\n") {
		return "", errors.New("supply one OpenSSH public key on a single line")
	}
	k, _, options, rest, e := ssh.ParseAuthorizedKey([]byte(s))
	if e != nil || len(strings.TrimSpace(string(rest))) > 0 {
		return "", errors.New("supply one valid OpenSSH public key")
	}
	if len(options) != 0 {
		return "", errors.New("authorized_keys options are unsupported for fleet keys")
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))), nil
}
func randomToken() string {
	b := make([]byte, 32)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}
func id(prefix string) string { return prefix + "_" + randomToken()[:16] }
func digest(s string) string  { v := sha256.Sum256([]byte(s)); return hex.EncodeToString(v[:]) }

// Local Firecracker runs the real provider behind the loopback development gateway.
// The installer also opens the local store before --dev-ui is available.
func (c Config) localFirecrackerConfig() bool {
	return c.Provider == "firecracker" && c.Domain == "localhost" && strings.HasPrefix(c.Listen, "127.0.0.1:")
}
func (c Config) localFirecracker() bool {
	return c.localFirecrackerConfig() && c.DevUI != ""
}
func (c Config) localGateway() bool { return c.Demo || c.localFirecracker() }

func (c Config) dashboardName() string {
	if c.DashboardAtApex {
		return c.Domain
	}
	return "one." + c.Domain
}

// Only HTTP authorities carry the external port. SSH host certificates,
// DNS records and machine names always use the bare hostname.
func (c Config) httpsHost(name string) string {
	if c.HTTPSPort == 0 || c.HTTPSPort == 443 {
		return name
	}
	return fmt.Sprintf("%s:%d", name, c.HTTPSPort)
}

func (c Config) Dashboard() string {
	if c.localGateway() {
		return "http://" + c.Listen
	}
	return "https://" + c.httpsHost(c.dashboardName())
}

// Keep the loopback IP endpoint for CLI profiles. WebAuthn requires a DNS
// relying-party ID; "one" is reserved and can never be a guest machine name.
func (c Config) browserDashboard() string {
	// The host-side claim command reads the Firecracker development config
	// without the frontend address supplied to the running service.
	if c.Demo || c.localFirecrackerConfig() {
		_, port, _ := net.SplitHostPort(c.Listen)
		return "http://" + net.JoinHostPort("one.localhost", port)
	}
	return c.Dashboard()
}
func (c Config) appURL(name string) *url.URL {
	if c.localGateway() {
		_, port, _ := net.SplitHostPort(c.Listen)
		return &url.URL{Scheme: "http", Host: net.JoinHostPort(name+".localhost", port)}
	}
	return &url.URL{Scheme: "https", Host: c.httpsHost(name + "." + c.Domain)}
}

func (c Config) endpoints(v *VM) {
	v.SSHMode = c.mode()
	v.URL = c.appURL(v.Name).String()
	if v.SSHHost == "" && v.SSHPort > 0 {
		v.SSHHost = c.PublicIP // legacy records shared the controller's address
	}
	v.SSHCommand = ""
	if c.SSHMode == "tunnel" {
		v.SSHHost = ""
		v.SSHPort = 0
	}
	if c.tunnels() {
		v.SSHDestination = v.Name + "." + c.Domain
		v.SSHCommand = "ssh " + v.SSHDestination
		return
	}
	v.SSHDestination = ""
	if v.SSHPort > 0 && v.SSHHost != "" {
		v.SSHCommand = fmt.Sprintf("ssh -p %d fleet@%s", v.SSHPort, v.SSHHost)
	}
}

func (v VM) machine() provider.Machine {
	name := v.Name
	if v.Pooled {
		name = poolName(v.ID)
	}
	return provider.Machine{ID: v.ID, Name: name, Pooled: v.Pooled, Resources: v.Resources,
		Network: provider.Network{Slot: v.Slot, IP: v.IP, SSHHost: v.SSHHost, SSHPort: v.SSHPort}}
}

func (v *VM) setNetwork(network provider.Network) {
	v.Slot = network.Slot
	v.IP, v.SSHHost, v.SSHPort = network.IP, network.SSHHost, network.SSHPort
}

func loadConfig(path string) (Config, error) {
	var c Config
	b, e := os.ReadFile(path)
	if e != nil {
		return c, e
	}
	e = json.Unmarshal(b, &c)
	return c, e
}
