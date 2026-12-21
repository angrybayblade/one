package one

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"metalfleet/installer"
)

type InstallOptions struct {
	SSHMode                                                        string
	Host, Domain, PublicIP, Bundle, Provider, DNSProvider, KeyPath string
	Yes, SkipKey                                                   bool
}

var sshTarget = regexp.MustCompile(`^([a-zA-Z0-9_][a-zA-Z0-9_.-]*@)?[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
func remote(ctx context.Context, host, cmd string, input io.Reader, stderr io.Writer) ([]byte, error) {
	p := exec.CommandContext(ctx, "ssh", "-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=15", "-o", "ForwardAgent=no", "--", host, cmd)
	p.Stdin = input
	p.Stderr = stderr
	out, e := p.Output()
	if e != nil {
		return nil, fmt.Errorf("SSH installation failed (see stage output): %w", e)
	}
	return out, nil
}

// The remote shell owns the temporary secrets and cleans them up even if the
// workstation disconnects or a later installation step fails.
const unpackAndInstall = `set -eu
stage=$(mktemp -d /tmp/one-install.XXXXXXXXXX)
trap 'rm -rf -- "$stage"' EXIT
trap 'exit 1' HUP INT TERM
tar --no-same-owner -xz -C "$stage"
sh "$stage/install.sh" </dev/null`

func Install(ctx context.Context, o InstallOptions, log io.Writer) (Profile, error) {
	var p Profile
	if !sshTarget.MatchString(o.Host) || !ValidDomain(o.Domain) {
		return p, errors.New("invalid SSH destination or domain")
	}
	c := Config{SSHMode: o.SSHMode, Provider: o.Provider, DNSProvider: o.DNSProvider, Domain: o.Domain, Listen: "127.0.0.1:7080", DataDir: "/var/lib/one", Assets: "/opt/one/current/web", Reserve: Resources{CPU: 1, Memory: 2048, Disk: 10}}
	def, err := c.selectProvider()
	if err != nil {
		return p, err
	}
	if def.Prepare == nil {
		return p, fmt.Errorf("provider %q supports local preview only", c.Provider)
	}
	dns, err := c.dnsDefinition()
	if err != nil {
		return p, err
	}
	c.DNSProvider = c.dnsProviderName()
	credentialName := c.DNSProvider + ".token"
	c.DNSFile = "/etc/one/" + credentialName
	credential := []byte(os.Getenv(dns.credentialEnv))
	if len(credential) == 0 {
		return p, fmt.Errorf("set %s for the %s DNS provider", dns.credentialEnv, c.DNSProvider)
	}
	if _, err := dns.open(credential); err != nil {
		return p, err
	}
	fmt.Fprintln(log, "Checking host and release bundle…")
	raw, e := remote(ctx, o.Host, "uname -sm", nil, log)
	if e != nil {
		return p, e
	}
	platform := strings.Fields(string(raw))
	if len(platform) != 2 || platform[0] != "Linux" {
		return p, errors.New("target must run Linux")
	}
	arch := "amd64"
	if platform[1] == "aarch64" || platform[1] == "arm64" {
		arch = "arm64"
	} else if platform[1] != "x86_64" {
		return p, errors.New("unsupported target architecture")
	}
	bundle := o.Bundle
	if bundle == "" {
		exe, _ := os.Executable()
		candidates := []string{filepath.Join(filepath.Dir(exe), "one-linux-"+arch), filepath.Dir(exe), filepath.Join("dist", "one-linux-"+arch)}
		for _, d := range candidates {
			if _, e := os.Stat(filepath.Join(d, "one")); e == nil {
				if _, e = os.Stat(filepath.Join(d, "web", "index.html")); e == nil {
					bundle = d
					break
				}
			}
		}
	}
	if bundle == "" {
		return p, errors.New("release bundle not found; run make release or supply --bundle dist/one-linux-" + arch)
	}
	publicIP := o.PublicIP
	if publicIP == "" {
		dest := o.Host
		if i := strings.LastIndex(dest, "@"); i >= 0 {
			dest = dest[i+1:]
		}
		if ValidIP(dest) {
			publicIP = dest
		} else {
			ips, e := net.DefaultResolver.LookupIP(ctx, "ip4", dest)
			if e != nil || len(ips) != 1 {
				return p, errors.New("supply --public-ip when SSH destination does not resolve to exactly one IPv4")
			}
			publicIP = ips[0].String()
		}
	}
	if !ValidIP(publicIP) {
		return p, errors.New("invalid public IPv4")
	}
	// Confirm the selected address is assigned to this host before changing DNS.
	raw, e = remote(ctx, o.Host, "ip -o -4 addr show scope global", nil, log)
	if e != nil {
		return p, e
	}
	assigned := false
	for _, f := range strings.Fields(string(raw)) {
		if strings.Split(f, "/")[0] == publicIP {
			assigned = true
		}
	}
	if !assigned {
		return p, errors.New("public IPv4 is not assigned to the target host")
	}
	c.PublicIP = publicIP
	if c.SSHMode == "" {
		c.SSHMode = "auto"
	} else if c.mode() != "direct" && !c.tunnels() {
		return p, errors.New("invalid --ssh-mode")
	}
	if c.tunnels() && !supportsSSHTunnel(c.Provider) {
		return p, errors.New("provider lacks trusted SSH enrollment")
	}
	var cutover []VM
	if c.SSHMode == "tunnel" {
		previous, _ := readProfile()
		if previous.Endpoint == c.Dashboard() {
			var state struct {
				Mode string `json:"ssh_mode"`
			}
			client := APIClient{Profile: previous}
			if client.Call(ctx, "GET", "/host", nil, &state) == nil && state.Mode == "migration" {
				if err := client.Call(ctx, "GET", "/vms", nil, &cutover); err != nil {
					return p, err
				}
				if err := verifyCutover(ctx, previous, cutover, log); err != nil {
					return p, err
				}
			}
		}
	}
	config, e := json.Marshal(c)
	if e != nil {
		return p, e
	}
	files := map[string][]byte{"prepare.sh": def.Prepare, "provider-firewall.sh": def.Firewall, "install.sh": installer.Install, "ssh-gateway.sh": installer.SSHGateway, "setup-firewall.sh": installer.SetupFirewall, "config.json": config, "dns/" + credentialName: credential}
	if cutover != nil {
		files["verified-ssh.json"], _ = json.Marshal(cutover)
	}
	if c.Provider == "incus" {
		if pin := os.Getenv("ONE_INCUS_IMAGE_FINGERPRINT"); pin != "" {
			if !validImageFingerprint(pin) {
				return p, errors.New("ONE_INCUS_IMAGE_FINGERPRINT must be a 64-character lowercase SHA-256 fingerprint")
			}
			files["incus-image.sha256"] = []byte(pin + "\n")
		}
	}
	if def.Package != nil {
		assets, err := def.Package.files(c.Provider, arch, def)
		if err != nil {
			return p, err
		}
		for name, data := range assets {
			files[name] = data
		}
	}
	files["one"], e = os.ReadFile(filepath.Join(bundle, "one"))
	if e != nil {
		return p, e
	}
	if len(files["one"]) < 20 || !bytes.Equal(files["one"][:4], []byte{0x7f, 'E', 'L', 'F'}) {
		return p, errors.New("bundle must contain a Linux executable")
	}
	machine := uint16(files["one"][18]) | uint16(files["one"][19])<<8
	if (arch == "amd64" && machine != 62) || (arch == "arm64" && machine != 183) {
		return p, errors.New("release binary architecture does not match target")
	}
	e = filepath.WalkDir(filepath.Join(bundle, "web"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(bundle, path)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(path)
		if err == nil {
			files[filepath.ToSlash(rel)] = b
		}
		return err
	})
	if e != nil {
		return p, e
	}
	if !o.SkipKey {
		identity, err := installIdentity(c.Dashboard(), o.KeyPath, o.Yes, os.Stdin, log)
		if err != nil {
			return p, err
		}
		files["install-key.pub"] = []byte(identity.Public)
		p.Identity = identity.Path
	}
	var sums strings.Builder
	for name, b := range files {
		sum := sha256.Sum256(b)
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(sum[:]), name)
	}
	files["SHA256SUMS"] = []byte(sums.String())
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	for name, b := range files {
		mode := int64(0600)
		if name == "one" {
			mode = 0755
		}
		if e = tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(b))}); e != nil {
			return p, e
		}
		if _, e = tw.Write(b); e != nil {
			return p, e
		}
	}
	if e = tw.Close(); e != nil {
		return p, e
	}
	if e = gz.Close(); e != nil {
		return p, e
	}
	cmd := "if [ \"$(id -u)\" = 0 ]; then exec sh -c " + quote(unpackAndInstall) + "; else exec sudo -n sh -c " + quote(unpackAndInstall) + "; fi"
	raw, e = remote(ctx, o.Host, cmd, &archive, log)
	if e != nil {
		return p, e
	}
	var result struct {
		Authority string `json:"authority"`
		ClaimURL  string `json:"claim_url"`
		Setup     string `json:"setup_token"`
		Token     string `json:"token"`
		Endpoint  string `json:"endpoint"`
	}
	if e = json.Unmarshal(raw, &result); e != nil {
		return p, errors.New("invalid installer bootstrap response")
	}
	if result.Endpoint != c.Dashboard() || result.Token == "" {
		return p, errors.New("unexpected installer endpoint or missing credential")
	}
	p = Profile{Authority: result.Authority, Identity: p.Identity, Endpoint: result.Endpoint, Token: result.Token, Host: o.Host, Domain: o.Domain, DNS: c.DNSProvider}
	// Refuse a changed CA before replacing a working workstation profile.
	if p.Authority != "" {
		f, err := profileFleet(p)
		if err != nil {
			return p, err
		}
		if err := f.pin(p.Authority, true); err != nil {
			return p, err
		}
	}
	if e = saveProfile(p); e != nil {
		return p, e
	}
	if result.ClaimURL == "" {
		result.ClaimURL = claimURL(result.Endpoint, result.Setup)
	}
	if result.ClaimURL != "" {
		fmt.Fprintln(log, "Owner claim URL (valid 24h):", result.ClaimURL)
	}
	fmt.Fprintln(log, "Waiting for DNS propagation and trusted HTTPS…")
	job, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	client := APIClient{Profile: p, Client: &http.Client{Timeout: 15 * time.Second}}
	var last error
	for {
		last = client.Call(job, "GET", "/host", nil, nil)
		if last == nil {
			break
		}
		select {
		case <-job.Done():
			return p, fmt.Errorf("services installed and profile saved, but HTTPS is not ready; verify authoritative DNS and upstream ports 80/443, then retry: %w", last)
		case <-time.After(4 * time.Second):
		}
	}
	if cutover != nil {
		if _, err := remote(ctx, o.Host, "true", nil, log); err != nil {
			return p, err
		}
		for _, v := range cutover {
			conn, err := net.DialTimeout("tcp4", fmt.Sprintf("%s:%d", v.SSHHost, v.SSHPort), 2*time.Second)
			if err == nil {
				conn.Close()
				return p, fmt.Errorf("previous endpoint for %s is still reachable; inspect forwarding", v.Name)
			}
		}
	}
	return p, enrollSSH(p, sshPromptInput(log), log)
}
func dnsSyncCLI(ctx context.Context, args []string) error {
	var configPath, tokenPath string
	for i := 0; i < len(args); i++ {
		if i+1 >= len(args) {
			return errors.New("dns-sync expects --config PATH [--token-file PATH]")
		}
		switch args[i] {
		case "--config":
			configPath = args[i+1]
		case "--token-file":
			tokenPath = args[i+1]
		default:
			return errors.New("unknown dns-sync option")
		}
		i++
	}
	c, e := loadConfig(configPath)
	if e != nil {
		return e
	}
	if tokenPath != "" {
		c.DNSFile = tokenPath
	}
	return c.syncDNS(ctx)
}

func checkInstallCLI(args []string) error {
	// Older workstation installers only supplied the VM provider.
	requireBoth := len(args) == 5 && args[4] == "--require-providers"
	requireProvider := requireBoth || (len(args) == 5 && args[4] == "--require-provider")
	if (len(args) != 4 && !requireProvider) || args[0] != "--candidate" || args[2] != "--existing" {
		return errors.New("check-install requires --candidate and --existing")
	}
	candidate, err := loadConfig(args[1])
	if err != nil {
		return err
	}
	if requireProvider && candidate.Provider == "" {
		return errors.New("candidate configuration is missing the VM provider")
	}
	if requireBoth && candidate.DNSProvider == "" {
		return errors.New("candidate configuration is missing the DNS provider")
	}
	if _, err := candidate.dnsDefinition(); err != nil {
		return err
	}
	def, err := candidate.selectProvider()
	if err != nil {
		return err
	}
	if def.Prepare == nil {
		return fmt.Errorf("provider %q does not support remote installation", candidate.Provider)
	}
	current, err := loadConfig(args[3])
	if errors.Is(err, os.ErrNotExist) {
		return resolveInstallMode(args[1], candidate, nil)
	}
	if err != nil {
		return err
	}
	if candidate.Provider != current.providerName() {
		return fmt.Errorf("existing installation uses VM provider %q", current.providerName())
	}
	if candidate.Domain != current.Domain || candidate.PublicIP != current.PublicIP {
		return errors.New("existing installation uses a different domain or IP; configuration left unchanged")
	}
	return resolveInstallMode(args[1], candidate, &current)
}
func waitHTTPS(ctx context.Context, endpoint string) error {
	job, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var last error
	for {
		req, err := http.NewRequestWithContext(job, http.MethodHead, endpoint, nil)
		if err != nil {
			return err
		}
		if req.URL.Scheme != "https" {
			return errors.New("expected an HTTPS app URL")
		}
		res, err := client.Do(req)
		if err == nil {
			// The guest application owns its HTTP status, including redirects and
			// authentication challenges. Here we only verify trusted HTTPS.
			res.Body.Close()
			return nil
		}
		last = err
		select {
		case <-job.Done():
			return fmt.Errorf("VM created but HTTPS is not ready; check DNS and ports 80/443: %w", last)
		case <-time.After(3 * time.Second):
		}
	}
}
