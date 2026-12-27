package one

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"debug/macho"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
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

// InstallOptions describes a deployment. Consent and local key selection
// always come from the invoking workstation, never from a deployment file.
type InstallOptions struct {
	ManagementSSH            string          `json:"management_ssh,omitempty"`
	AllowPublicManagementSSH bool            `json:"allow_public_management_ssh,omitempty"`
	WarmPool                 *WarmPoolConfig `json:"warm_pool,omitempty"`
	Host                     string          `json:"host"`
	Domain                   string          `json:"domain"`
	Provider                 string          `json:"provider"`
	PublicIP                 string          `json:"public_ip"`
	HTTPSPort                int             `json:"https_port"`
	DNSProvider              string          `json:"dns_provider"`
	SSHMode                  string          `json:"ssh_mode"`
	Bundle                   string          `json:"bundle"`
	KeyPath                  string          `json:"-"`
	Yes, SkipKey             bool            `json:"-"`
}

func (o *InstallOptions) loadDefaults(filename string) error {
	f, err := os.Open(filename)
	if err != nil {
		return err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	var d InstallOptions
	if err := dec.Decode(&d); err != nil {
		return fmt.Errorf("deployment config: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("expected a single deployment config object")
	}
	o.ManagementSSH = cmp.Or(o.ManagementSSH, d.ManagementSSH)
	o.AllowPublicManagementSSH = o.AllowPublicManagementSSH || d.AllowPublicManagementSSH
	o.WarmPool = cmp.Or(o.WarmPool, d.WarmPool)
	o.Host = cmp.Or(o.Host, d.Host)
	o.Domain = cmp.Or(o.Domain, d.Domain)
	o.Provider = cmp.Or(o.Provider, d.Provider)
	o.PublicIP = cmp.Or(o.PublicIP, d.PublicIP)
	o.HTTPSPort = cmp.Or(o.HTTPSPort, d.HTTPSPort)
	o.DNSProvider = cmp.Or(o.DNSProvider, d.DNSProvider)
	o.SSHMode = cmp.Or(o.SSHMode, d.SSHMode)
	o.Bundle = cmp.Or(o.Bundle, d.Bundle)
	return nil
}

type hostDeployment struct {
	platform  string
	command   string
	files     map[string][]byte
	cutover   []VM
	privateCA bool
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
	c := Config{WarmPool: o.WarmPool, SSHMode: o.SSHMode, Provider: o.Provider, DNSProvider: o.DNSProvider, Domain: o.Domain, Reserve: Resources{CPU: 1, Memory: 2048, Disk: 10}}
	def, err := c.selectProvider()
	if err != nil {
		return p, err
	}
	if c.Provider == "vz" {
		// Validate the apex SSH suffix before any remote installation or DNS lookup.
		if _, err := profileFleet(Profile{Endpoint: "https://" + c.Domain, Domain: c.Domain}); err != nil {
			return p, err
		}
	}
	prepare := def.Deploy
	if prepare == nil {
		if def.Prepare == nil {
			return p, fmt.Errorf("provider %q supports local preview only", c.Provider)
		}
		prepare = prepareLinux
	}
	if o.HTTPSPort != 0 && o.HTTPSPort != 443 {
		if o.HTTPSPort < 1024 || o.HTTPSPort > 65535 {
			return p, errors.New("HTTPS port must be 443 or 1024–65535")
		}
		c.HTTPSPort = uint16(o.HTTPSPort)
	}
	c.PublicIP, err = installAddress(ctx, o)
	if err != nil {
		return p, err
	}
	if err := c.configureManagement(o.ManagementSSH, o.AllowPublicManagementSSH); err != nil {
		return p, err
	}
	if c.ManagementSSH != "" {
		fmt.Fprintf(log, "Checking native management SSH on %s. Approved keys can manage the entire fleet.\n", c.ManagementSSH)
	}
	plan, err := prepare(ctx, o, &c, def, log)
	if err != nil {
		return p, err
	}
	bundle, err := releaseBundle(o, plan.platform)
	if err != nil {
		return p, err
	}
	files := plan.files
	config, e := json.Marshal(c)
	if e != nil {
		return p, e
	}
	files["config.json"] = config
	files["one"], e = os.ReadFile(filepath.Join(bundle, "one"))
	if e != nil {
		return p, e
	}
	if err = validateRelease(plan.platform, files["one"]); err != nil {
		return p, err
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
	raw, e := remote(ctx, o.Host, plan.command, &archive, log)
	if e != nil {
		return p, e
	}
	var root string
	if plan.privateCA {
		block, rest := pem.Decode(raw)
		if block == nil || block.Type != "CERTIFICATE" {
			return p, errors.New("installer did not return a private HTTPS authority")
		}
		root = string(pem.EncodeToMemory(block))
		if _, err := fleetTLS(root); err != nil {
			return p, err
		}
		raw = rest
		fmt.Fprintf(log, "Browser trust requires the fleet CA. Verify SHA-256 %X before importing it.\n", sha256.Sum256(block.Bytes))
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
	p = Profile{TLSRoot: root, Authority: result.Authority, Identity: p.Identity, Endpoint: result.Endpoint, Token: result.Token, Host: o.Host, Domain: o.Domain, DNS: c.DNSProvider}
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
	var status managementStatus
	var last error
	for {
		last = client.Call(job, "GET", "/host", nil, &status)
		if last == nil {
			break
		}
		select {
		case <-job.Done():
			return p, fmt.Errorf("services installed and profile saved, but HTTPS is not ready; verify DNS and the HTTPS listener, then retry: %w", last)
		case <-time.After(4 * time.Second):
		}
	}
	if plan.cutover != nil {
		if _, err := remote(ctx, o.Host, "true", nil, log); err != nil {
			return p, err
		}
		for _, v := range plan.cutover {
			conn, err := net.DialTimeout("tcp4", fmt.Sprintf("%s:%d", v.SSHHost, v.SSHPort), 2*time.Second)
			if err == nil {
				conn.Close()
				return p, fmt.Errorf("previous endpoint for %s is still reachable; inspect forwarding", v.Name)
			}
		}
	}
	if err := status.report(c, log); err != nil {
		return p, err
	}
	return p, enrollSSH(p, sshPromptInput(log), log)
}

func installAddress(ctx context.Context, o InstallOptions) (string, error) {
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
				return "", errors.New("supply --public-ip when SSH destination does not resolve to exactly one IPv4")
			}
			publicIP = ips[0].String()
		}
	}

	return publicIP, nil
}

func releaseBundle(o InstallOptions, platform string) (string, error) {
	bundle := o.Bundle
	if bundle == "" {
		exe, _ := os.Executable()
		candidates := []string{filepath.Join(filepath.Dir(exe), "one-"+platform), filepath.Dir(exe), filepath.Join("dist", "one-"+platform)}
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
		return "", errors.New("release bundle not found; run make release or supply --bundle dist/one-" + platform)
	}

	return bundle, nil
}

func validateRelease(platform string, data []byte) error {
	return validateReleaseReader(platform, bytes.NewReader(data))
}

func validateReleaseReader(platform string, r io.ReaderAt) error {
	if platform == "darwin-arm64" {
		binary, err := macho.NewFile(r)
		if err != nil || binary.Cpu != macho.CpuArm64 || binary.Type != macho.TypeExec {
			return errors.New("bundle must contain an Apple silicon executable")
		}
		return nil
	}
	var data [20]byte
	if _, err := r.ReadAt(data[:], 0); err != nil || !bytes.Equal(data[:4], []byte{0x7f, 'E', 'L', 'F'}) {
		return errors.New("bundle must contain a Linux executable")
	}
	machine := uint16(data[18]) | uint16(data[19])<<8
	if (platform == "linux-amd64" && machine != 62) || (platform == "linux-arm64" && machine != 183) {
		return errors.New("release binary architecture does not match target")
	}

	return nil
}

func prepareLinux(ctx context.Context, o InstallOptions, c *Config, def providerDefinition, log io.Writer) (hostDeployment, error) {
	if c.HTTPSPort != 0 {
		return hostDeployment{}, errors.New("this installer requires HTTPS port 443")
	}
	c.Listen, c.DataDir, c.Assets = "127.0.0.1:7080", "/var/lib/one", "/opt/one/current/web"
	dns, err := c.dnsDefinition()
	if err != nil {
		return hostDeployment{}, err
	}
	c.DNSProvider = c.dnsProviderName()
	credentialName := c.DNSProvider + ".token"
	c.DNSFile = "/etc/one/" + credentialName
	credential := []byte(os.Getenv(dns.credentialEnv))
	if len(credential) == 0 {
		return hostDeployment{}, fmt.Errorf("set %s for the %s DNS provider", dns.credentialEnv, c.DNSProvider)
	}
	if _, err := dns.open(credential); err != nil {
		return hostDeployment{}, err
	}
	fmt.Fprintln(log, "Checking host and release bundle…")
	raw, e := remote(ctx, o.Host, "uname -sm", nil, log)
	if e != nil {
		return hostDeployment{}, e
	}
	platform := strings.Fields(string(raw))
	if len(platform) != 2 || platform[0] != "Linux" {
		return hostDeployment{}, errors.New("target must run Linux")
	}
	arch := "amd64"
	if platform[1] == "aarch64" || platform[1] == "arm64" {
		arch = "arm64"
	} else if platform[1] != "x86_64" {
		return hostDeployment{}, errors.New("unsupported target architecture")
	}
	if !ValidIP(c.PublicIP) {
		return hostDeployment{}, errors.New("invalid public IPv4")
	}
	// Confirm the selected address is assigned to this host before changing DNS.
	raw, e = remote(ctx, o.Host, "ip -o -4 addr show scope global", nil, log)
	if e != nil {
		return hostDeployment{}, e
	}
	assigned := false
	for _, f := range strings.Fields(string(raw)) {
		if strings.Split(f, "/")[0] == c.PublicIP {
			assigned = true
		}
	}
	if !assigned {
		return hostDeployment{}, errors.New("public IPv4 is not assigned to the target host")
	}

	if c.SSHMode == "" {
		c.SSHMode = "auto"
	} else if c.mode() != "direct" && !c.tunnels() {
		return hostDeployment{}, errors.New("invalid --ssh-mode")
	}
	if c.tunnels() && !supportsSSHTunnel(c.Provider) {
		return hostDeployment{}, errors.New("provider lacks trusted SSH enrollment")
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
					return hostDeployment{}, err
				}
				if err := verifyCutover(ctx, previous, cutover, log); err != nil {
					return hostDeployment{}, err
				}
			}
		}
	}
	files := map[string][]byte{"prepare.sh": def.Prepare, "provider-firewall.sh": def.Firewall, "install.sh": installer.Install, "ssh-gateway.sh": installer.SSHGateway, "setup-firewall.sh": installer.SetupFirewall, "dns/" + credentialName: credential}
	if cutover != nil {
		files["verified-ssh.json"], _ = json.Marshal(cutover)
	}
	if c.Provider == "incus" {
		if pin := os.Getenv("ONE_INCUS_IMAGE_FINGERPRINT"); pin != "" {
			if !validImageFingerprint(pin) {
				return hostDeployment{}, errors.New("ONE_INCUS_IMAGE_FINGERPRINT must be a 64-character lowercase SHA-256 fingerprint")
			}
			files["incus-image.sha256"] = []byte(pin + "\n")
		}
	}
	if def.Package != nil {
		assets, err := def.Package.files(c.Provider, arch, def)
		if err != nil {
			return hostDeployment{}, err
		}
		for name, data := range assets {
			files[name] = data
		}
	}
	cmd := "if [ \"$(id -u)\" = 0 ]; then exec sh -c " + quote(unpackAndInstall) + "; else exec sudo -n sh -c " + quote(unpackAndInstall) + "; fi"

	return hostDeployment{platform: "linux-" + arch, command: cmd, files: files, cutover: cutover}, nil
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
	managementOnly := len(args) == 5 && args[4] == "--management-only"
	requireProvider := requireBoth || (len(args) == 5 && args[4] == "--require-provider")
	if (len(args) != 4 && !requireProvider && !managementOnly) || args[0] != "--candidate" || args[2] != "--existing" {
		return errors.New("check-install requires --candidate and --existing")
	}
	candidate, err := loadConfig(args[1])
	if err != nil {
		return err
	}
	if managementOnly {
		return checkManagementListener(candidate, args[3])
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
func waitHTTPS(ctx context.Context, endpoint string, p Profile) error {
	job, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if err := p.secureClient(client); err != nil {
		return err
	}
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
			return fmt.Errorf("VM created but HTTPS is not ready; check DNS and the HTTPS listener: %w", last)
		case <-time.After(3 * time.Second):
		}
	}
}
