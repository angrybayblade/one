package one

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Profile struct {
	TLSRoot   string `json:"tls_root,omitempty"`
	Authority string `json:"ssh_authority,omitempty"`
	Identity  string `json:"ssh_identity,omitempty"`
	Endpoint  string `json:"endpoint"`
	Token     string `json:"token"`
	Host      string `json:"host,omitempty"`
	Domain    string `json:"domain,omitempty"`
	DNS       string `json:"dns,omitempty"`
}
type APIClient struct {
	Profile Profile
	Client  *http.Client
}

// A private authority belongs to a single profile. Never change the
// process-wide trust store or disable server name verification.
func fleetTLS(root string) (*tls.Config, error) {
	block, rest := pem.Decode([]byte(root))
	if block == nil || block.Type != "CERTIFICATE" || len(rest) > 0 {
		return nil, errors.New("invalid fleet TLS root")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || !cert.IsCA || cert.CheckSignatureFrom(cert) != nil {
		return nil, errors.New("invalid fleet TLS authority")
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	return &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, nil
}

type fleetTransport struct {
	*http.Transport
	root string
}

func (p Profile) secureClient(client *http.Client) error {
	if t, ok := client.Transport.(*fleetTransport); ok {
		if t.root == p.TLSRoot {
			return nil
		}
		client.Transport = nil
	}
	if p.TLSRoot == "" {
		return nil
	}
	cfg, err := fleetTLS(p.TLSRoot)
	if err != nil {
		return err
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = cfg
	client.Transport = &fleetTransport{t, p.TLSRoot}
	return nil
}

func (a APIClient) Call(ctx context.Context, method, path string, in, out any) error {
	return a.call(ctx, method, path, in, out, nil)
}
func (a APIClient) call(ctx context.Context, method, path string, in, out any, headers http.Header) error {
	var body io.Reader
	if in != nil {
		b, e := json.Marshal(in)
		if e != nil {
			return e
		}
		body = bytes.NewReader(b)
	}
	req, e := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(a.Profile.Endpoint, "/")+"/api/v1"+path, body)
	if e != nil {
		return e
	}
	for key, values := range headers {
		for _, v := range values {
			req.Header.Add(key, v)
		}
	}
	if a.Profile.Token != "" {
		req.Header.Set("Authorization", "Bearer "+a.Profile.Token)
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 30 * time.Second}
	if a.Client != nil {
		client = *a.Client
	}
	if err := a.Profile.secureClient(&client); err != nil {
		return err
	}
	// All management endpoints respond directly. A redirect must never replay
	// a login, device code, or credential body to a different destination.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, e := client.Do(req)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		var msg struct {
			Error string `json:"error"`
		}
		json.NewDecoder(res.Body).Decode(&msg)
		if msg.Error == "" {
			msg.Error = res.Status
		}
		return errors.New(msg.Error)
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(out)
	}
	return nil
}
func (a APIClient) Wait(ctx context.Context, op Operation) (Operation, error) {
	for {
		if op.Status == "succeeded" {
			return op, nil
		}
		if op.Status == "failed" {
			return op, errors.New(op.Error)
		}
		select {
		case <-ctx.Done():
			return op, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
		if err := a.Call(ctx, "GET", "/operations/"+op.ID, nil, &op); err != nil {
			return op, err
		}
	}
}
func profilePath() string {
	if p := os.Getenv("ONE_PROFILE"); p != "" {
		return p
	}
	dir, e := os.UserConfigDir()
	if e != nil {
		dir = "."
	}
	return filepath.Join(dir, "one", "profile.json")
}
func savedProfile() (Profile, error) {
	var p Profile
	b, e := os.ReadFile(profilePath())
	if e != nil {
		return p, e
	}
	e = json.Unmarshal(b, &p)
	return p, e
}
func readProfile() (Profile, error) {
	p, err := savedProfile()
	if err != nil {
		return Profile{}, err
	}
	// Never send a saved credential to a different controller or silently
	// apply an ambient token to the next profile after a browser login.
	if endpoint := strings.TrimRight(os.Getenv("ONE_ENDPOINT"), "/"); endpoint != "" {
		token := os.Getenv("ONE_TOKEN")
		if endpoint != strings.TrimRight(p.Endpoint, "/") {
			if token == "" {
				return Profile{}, errors.New("changing ONE_ENDPOINT requires a matching ONE_TOKEN")
			}
			p = Profile{Endpoint: endpoint}
		}
		if token != "" {
			p.Token = token
		}
	}
	return p, nil
}
func saveProfile(p Profile) error {
	path := profilePath()
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	b, e := json.MarshalIndent(p, "", "  ")
	if e != nil {
		return e
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".profile-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err = temporary.Write(b); err != nil {
		temporary.Close()
		return err
	}
	if err = temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}
func RunCLI(ctx context.Context, args []string, out, errOut io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		fmt.Fprintln(out, `One — personal VMs on your bare metal

one up NAME [--config FILE] [--host user@IP --domain example.com --dns NAME --provider NAME]
            [--public-ip IP --https-port 443 --bundle DIR]
            [--cpu 1 --memory 1GiB --disk 10GiB --key ~/.ssh/id_ed25519.pub]
            [--yes | --skip-ssh-key] [--ssh-mode tunnel|direct|migration]
            [--management-ssh auto|IP[:PORT]|off] [--allow-public-management-ssh]
one serve [--provider NAME | --demo] [--listen 127.0.0.1:7080 --data .one --assets web/out]
          [--dev-ui http://127.0.0.1:3001 [--dev-login]] [--management-ssh IP:PORT]
one login one.example.com [--key PATH] [--no-browser]
one login --endpoint https://one.example.com [--key PATH] [--no-browser]
          [--skip-ssh-key] [--token-env ONE_TOKEN]
one update [--host HOST | --config FILE | --self] [--check] [--version X.Y.Z | --bundle DIR [--allow-unsigned]]
one rollback [--host HOST | --config FILE] [--check]
one providers [dns]
one version
one host status [--json]
one list [--json]
one show NAME [--json]
one create NAME [--cpu 1 --memory 1GiB --disk 10GiB]
one start|stop|restart NAME [--json]
one delete NAME --yes [--json]
one resize NAME --cpu 2 --memory 4GiB --disk 30GiB
one credentials create NAME --host HOST --secret-env VAR [--guest-env VAR] [--header Authorization]
one credentials set-env NAME VAR|--clear
one credentials list | one credentials rotate NAME --secret-env VAR | one credentials delete NAME
one egress grant NAME --credential CREDENTIAL
one egress grant NAME --host HOST --secret-env VAR [--guest-env VAR] [--header Authorization]
one egress revoke NAME --host HOST | one egress list|sync NAME
one share NAME --port 8000 --visibility private|public|disabled
one ssh-config install|status|remove  (optional hostname SSH setup offered at login)
one ssh-ca rotate --config /etc/one/config.json
one ssh NAME [-- SSH options or remote command]
one open NAME [--print]
one claim --config /etc/one/config.json
one reset-owner --config /etc/one/config.json
one bootstrap --config /etc/one/config.json

Flags may precede or follow NAME. Deployment flags override the JSON config.
Linux uses Cloudflare by default (CLOUDFLARE_API_TOKEN). The vz provider uses existing DNS.
Profile: ONE_PROFILE (default: user config directory/one/profile.json).`)
		return nil
	}
	switch args[0] {
	case "update", "rollback":
		return updateCLI(ctx, args, out, errOut)
	case "version", "--version":
		if len(args) == 2 && args[1] == "--release" {
			_, err := fmt.Fprintln(out, Version, BuildID, RuntimeID)
			return err
		}
		if len(args) == 2 && args[1] == "--runtime-id" {
			_, err := fmt.Fprintln(out, RuntimeID)
			return err
		}
		if len(args) == 2 && args[1] == "--deployment-protocol" {
			_, err := fmt.Fprintln(out, "pool-v1")
			return err
		}
		if len(args) != 1 {
			return errors.New("usage: one version")
		}
		_, err := fmt.Fprintln(out, "one", Version)
		return err
	case "ssh-ca":
		if len(args) != 4 || args[1] != "rotate" || args[2] != "--config" {
			return errors.New("usage: one ssh-ca rotate --config /etc/one/config.json")
		}
		return rotateSSHAuthority(ctx, args[3], out)
	case "ssh-proxy":
		if len(args) != 2 {
			return errSSH
		}
		return sshProxy(ctx, args[1], out)
	case "ssh-config":
		return sshConfigCLI(ctx, args[1:], out)
	case "ssh-gateway":
		return runGateway(ctx)
	case "credentials":
		return credentialsCLI(ctx, args[1:], out, errOut)
	case "egress":
		return egressCLI(ctx, args[1:], out, errOut)
	case "providers":
		if len(args) == 2 && args[1] == "dns" {
			for _, name := range slices.Sorted(maps.Keys(dnsProviders)) {
				fmt.Fprintf(out, "%s\t%s\n", name, dnsProviders[name].credentialEnv)
			}
			return nil
		}
		if len(args) != 1 {
			return errors.New("usage: one providers [dns]")
		}
		return listProviders(out)
	case "check-install":
		return checkInstallCLI(args[1:])
	case "dns-sync":
		return dnsSyncCLI(ctx, args[1:])
	case "serve":
		return serveCLI(ctx, args[1:], errOut)
	case "bootstrap", "claim", "reset-owner":
		f := flag.NewFlagSet(args[0], flag.ContinueOnError)
		path := f.String("config", "/etc/one/config.json", "configuration")
		var keyFile string
		if args[0] == "bootstrap" {
			f.StringVar(&keyFile, "key", "", "public key file approved by the installing workstation")
		}
		if e := f.Parse(args[1:]); e != nil {
			return e
		}
		c, e := loadConfig(*path)
		if e != nil {
			return e
		}
		if args[0] != "bootstrap" {
			store, err := OpenStore(c.DataDir)
			if err != nil {
				return err
			}
			defer store.Close()
			var setup string
			if args[0] == "reset-owner" {
				setup, err = store.issueOwnerReset()
			} else {
				setup, err = store.issueClaim()
			}
			if err != nil {
				return err
			}
			if setup == "" {
				return errors.New("the owner already has a second factor")
			}
			_, err = fmt.Fprintln(out, claimURL(c.browserDashboard(), setup))
			return err
		}
		engine, e := openEngine(c)
		if e != nil {
			return e
		}
		defer engine.Store.Close()
		if err := engine.prepareTransport(ctx); err != nil {
			return err
		}
		s := NewServer(engine)
		var keyID string
		if keyFile != "" {
			public, err := readPublicKey(keyFile)
			if err != nil {
				return err
			}
			key, err := engine.AddKey(Key{Name: "Installing workstation", PublicKey: public})
			if err != nil {
				return err
			}
			keyID = key.ID
		}
		setup, token, e := s.bootstrap(keyID)
		if e != nil {
			return e
		}
		authority := ""
		if engine.authority != nil && keyID != "" {
			authority = engine.authority.Public
		}
		return json.NewEncoder(out).Encode(map[string]string{"authority": authority, "claim_url": claimURL(c.browserDashboard(), setup), "setup_token": setup, "token": token, "endpoint": c.Dashboard()})
	case "login":
		f := flag.NewFlagSet("login", flag.ContinueOnError)
		endpoint := f.String("endpoint", "", "dashboard HTTPS URL")
		tokenEnv := f.String("token-env", "", "environment variable holding API token")
		keyPath := f.String("key", "", "local SSH public key path")
		f.Bool("yes", false, "accepted for compatibility with noninteractive login")
		skip := f.Bool("skip-ssh-key", false, "log in without registering SSH access")
		noBrowser := f.Bool("no-browser", false, "print the approval link without opening a browser")
		opts := args[1:]
		var address string
		if len(opts) > 0 && !strings.HasPrefix(opts[0], "-") {
			address, opts = opts[0], opts[1:]
		}
		if e := f.Parse(opts); e != nil {
			return e
		}
		if address == "" && f.NArg() == 1 {
			address = f.Arg(0)
		} else if f.NArg() != 0 {
			return errors.New("supply a single dashboard hostname")
		}
		if address != "" {
			if *endpoint != "" {
				return errors.New("choose a hostname or --endpoint")
			}
			if !strings.Contains(address, "://") {
				address = "https://" + address
			}
			*endpoint = address
		}
		u, e := url.Parse(*endpoint)
		if e != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost"))) {
			return errors.New("supply an HTTPS dashboard endpoint (loopback HTTP is allowed for demo)")
		}
		p := Profile{Endpoint: *endpoint}
		if *tokenEnv != "" {
			p.Token = os.Getenv(*tokenEnv)
			if p.Token == "" {
				return fmt.Errorf("token variable %q is empty or unset", *tokenEnv)
			}
		}
		if previous, err := savedProfile(); err == nil && strings.TrimRight(previous.Endpoint, "/") == strings.TrimRight(p.Endpoint, "/") {
			p.Identity = previous.Identity
			p.TLSRoot = previous.TLSRoot
		}
		p.Endpoint = strings.TrimRight(p.Endpoint, "/")
		if p.Token == "" {
			opener := openBrowser
			if *noBrowser {
				opener = nil
			}
			p, e = browserLogin(ctx, p, *keyPath, *skip, opener, errOut)
			if e != nil {
				return e
			}
		} else {
			var host struct {
				Domain  string
				SSHMode string `json:"ssh_mode"`
			}
			client := APIClient{Profile: p}
			if e = client.Call(ctx, "GET", "/host", nil, &host); e != nil {
				return e
			}
			p.Domain = host.Domain
			if !*skip {
				p.Identity, e = approvedIdentity(ctx, client, *keyPath)
				if e != nil {
					return e
				}
				if host.SSHMode == "tunnel" || host.SSHMode == "migration" {
					if _, e = profileFleet(p); e != nil {
						return e
					}
					var info struct{ Authority, Fingerprint string }
					if e = client.Call(ctx, "GET", "/ssh/authority", nil, &info); e != nil {
						return fmt.Errorf("device SSH enrollment failed (use --skip-ssh-key for API-only login): %w", e)
					}
					identity, err := prepareIdentity(p.Identity+".pub", p)
					if err != nil || info.Authority == "" || identity.fingerprint() != info.Fingerprint {
						return errReauth
					}
					p.Authority = info.Authority
				}
			}
		}
		if e = enrollSSH(p, sshPromptInput(errOut), errOut); e != nil {
			return e
		}
		if e = saveProfile(p); e != nil {
			return e
		}
		fmt.Fprintln(out, "Logged in; profile saved.")
		return nil
	}
	cmd := args[0]
	rest := args[1:]
	if cmd == "vm" {
		return errors.New("VM commands are top level: use one list, one show NAME, one start NAME, one stop NAME, one restart NAME, one resize NAME, or one delete NAME --yes")
	}
	if cmd == "host" {
		if len(rest) == 0 {
			return errors.New("subcommand required")
		}
		cmd = rest[0]
		rest = rest[1:]
		if cmd != "status" {
			return errors.New("use one host status")
		}
	}
	f := flag.NewFlagSet(cmd, flag.ContinueOnError)
	f.SetOutput(errOut)
	cpu := f.Int("cpu", 1, "vCPUs")
	memory := f.String("memory", "1GiB", "memory")
	disk := f.String("disk", "10GiB", "disk")
	keyPath := f.String("key", "", "SSH public key path")
	sshMode := f.String("ssh-mode", "", "guest SSH transport for host installation")
	management := f.String("management-ssh", "", "native management SSH: auto (host IP, port 22), IP[:PORT], or off")
	allowPublic := f.Bool("allow-public-management-ssh", false, "allow management SSH on a public IPv4 address")
	providerName := f.String("provider", "", "VM provider for host installation")
	host := f.String("host", "", "existing SSH destination")
	domain := f.String("domain", "", "DNS suffix")
	dns := f.String("dns", "", "DNS provider")
	configPath := f.String("config", "", "deployment JSON file")
	httpsPort := f.Int("https-port", 0, "fleet HTTPS listener port")
	port := f.Int("port", 80, "guest HTTP port")
	visibility := f.String("visibility", "private", "private, public, disabled")
	asJSON := f.Bool("json", false, "JSON output")
	printURL := f.Bool("print", false, "print the app URL without opening a browser")
	yes := f.Bool("yes", false, "approve SSH key registration or permanent disk deletion")
	skipKey := f.Bool("skip-ssh-key", false, "create without registering this computer for SSH")
	bundle := f.String("bundle", "", "local release bundle directory")
	publicIP := f.String("public-ip", "", "server IPv4, defaults to SSH host IPv4")
	wait := f.Bool("wait", true, "wait for completion")
	name := ""
	sshArgs := []string{}
	// flag's parser stops at positionals; move flags ahead of the single VM name.
	flags := []string{}
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if a == "--" {
			sshArgs = rest[i+1:]
			break
		}
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			k := strings.TrimLeft(strings.SplitN(a, "=", 2)[0], "-")
			if !strings.Contains(a, "=") && k != "json" && k != "yes" && k != "wait" && k != "skip-ssh-key" && k != "allow-public-management-ssh" && k != "print" {
				if i+1 >= len(rest) {
					return fmt.Errorf("missing value for %s", a)
				}
				i++
				flags = append(flags, rest[i])
			}
		} else if name == "" {
			name = a
		} else {
			return errors.New("unexpected positional argument")
		}
	}
	if e := f.Parse(flags); e != nil {
		return e
	}
	explicit := map[string]bool{}
	f.Visit(func(v *flag.Flag) { explicit[v.Name] = true })
	deployment := InstallOptions{Host: *host, Domain: *domain, Provider: *providerName, SSHMode: *sshMode, DNSProvider: *dns, PublicIP: *publicIP, HTTPSPort: *httpsPort, Bundle: *bundle, SkipKey: *skipKey, KeyPath: *keyPath, Yes: *yes}
	if explicit["config"] {
		if cmd != "up" {
			return errors.New("--config requires one up")
		}
		if err := deployment.loadDefaults(*configPath); err != nil {
			return err
		}
		if deployment.Host == "" {
			return errors.New("deployment config requires a host or --host")
		}
	}
	if explicit["management-ssh"] {
		if *management == "" {
			return errors.New("--management-ssh needs auto, IP[:PORT] or off")
		}
		deployment.ManagementSSH = *management
	}
	if explicit["allow-public-management-ssh"] {
		deployment.AllowPublicManagementSSH = *allowPublic
	}
	for _, key := range []string{"host", "management-ssh", "allow-public-management-ssh", "ssh-mode", "provider", "dns", "https-port", "public-ip", "bundle", "domain"} {
		if explicit[key] && (cmd != "up" || deployment.Host == "") {
			return fmt.Errorf("--%s requires one up with a deployment host", key)
		}
	}
	p, profileErr := readProfile()
	if cmd == "up" && deployment.Host != "" {
		if !validName(name) || runtimeNamePattern.MatchString(name) {
			return errors.New("supply a valid, non-reserved VM name before installing")
		}
		m, err := quantity(*memory, "memory")
		if err != nil {
			return err
		}
		d, err := quantity(*disk, "disk")
		if err != nil {
			return err
		}
		if err = (Resources{CPU: *cpu, Memory: m, Disk: d}).Validate(); err != nil {
			return err
		}
		if *keyPath != "" && !*skipKey {
			if _, err = readPublicKey(*keyPath); err != nil {
				return err
			}
		}
		if deployment.Domain == "" {
			return errors.New("first up requires a domain in the deployment config or --domain")
		}
		var e error
		p, e = Install(ctx, deployment, errOut)
		if e != nil {
			return e
		}
		if e = saveProfile(p); e != nil {
			return e
		}
		profileErr = nil
	}
	if errors.Is(profileErr, os.ErrNotExist) {
		return errors.New("no profile; run one up with --host and --domain, or one login")
	}
	if profileErr != nil {
		return profileErr
	}
	a := APIClient{Profile: p}
	if p.TLSRoot != "" {
		a.Client = &http.Client{Timeout: 30 * time.Second}
		if err := p.secureClient(a.Client); err != nil {
			return err
		}
		defer a.Client.CloseIdleConnections()
	}
	printValue := func(v any) error { enc := json.NewEncoder(out); enc.SetIndent("", "  "); return enc.Encode(v) }
	if cmd == "list" {
		var v []VM
		if e := a.Call(ctx, "GET", "/vms", nil, &v); e != nil {
			return e
		}
		if *asJSON {
			return printValue(v)
		}
		fmt.Fprintln(out, "NAME\tSTATE\tCPU\tMEMORY MiB\tDISK GiB\tURL")
		for _, x := range v {
			fmt.Fprintf(out, "%s\t%s\t%d\t%d\t%d\t%s\n", x.Name, x.State, x.Resources.CPU, x.Resources.Memory, x.Resources.Disk, x.URL)
		}
		return nil
	}
	if cmd == "status" {
		var v any
		if e := a.Call(ctx, "GET", "/host", nil, &v); e != nil {
			return e
		}
		return printValue(v)
	}
	if !validName(name) {
		return errors.New("supply a valid VM name")
	}
	// An enrolled tunnel profile can go straight to the signed challenge.
	// It checks the live VM, name, device and SSH readiness on the controller.
	if cmd == "ssh" && p.Authority != "" && p.Identity != "" && os.Getenv("ONE_ENDPOINT") == "" {
		fleet, err := profileFleet(p)
		if err != nil {
			return err
		}
		return fleet.runSSH(ctx, p, name, sshArgs, out, errOut)
	}
	path := "/vms/" + name
	if cmd == "show" || cmd == "ssh" || cmd == "open" {
		var v VM
		if e := a.Call(ctx, "GET", path, nil, &v); e != nil {
			return e
		}
		if cmd == "show" {
			return printValue(v)
		}
		if v.State != "running" {
			return fmt.Errorf("VM is not running; run one start %s", name)
		}
		if cmd == "open" {
			if v.Visibility == "disabled" {
				return fmt.Errorf("app access is disabled; enable it with one share %s --visibility private", name)
			}
			target, err := url.Parse(v.URL)
			if err != nil || target.Host == "" || target.User != nil || target.Path != "" || target.RawQuery != "" || target.Fragment != "" ||
				(target.Scheme != "https" && !(target.Scheme == "http" && target.Hostname() == name+".localhost")) {
				return errors.New("invalid app URL from controller")
			}
			fmt.Fprintln(out, v.URL)
			if *printURL {
				return nil
			}
			return openBrowser(v.URL)
		}
		if v.SSHMode == "tunnel" || v.SSHMode == "migration" {
			return runFleetSSH(ctx, p, v, sshArgs, out, errOut)
		}
		var host struct {
			Demo     bool   `json:"demo"`
			PublicIP string `json:"public_ip"`
		}
		if err := a.Call(ctx, "GET", "/host", nil, &host); err != nil {
			return err
		}
		if host.Demo {
			return errors.New("the demo simulates guest SSH; connect your CLI to an installed host to open a shell")
		}
		if v.SSHHost == "" {
			v.SSHHost = host.PublicIP // older controllers used a shared SSH host
		}
		if !ValidIP(v.SSHHost) || v.SSHPort < 1 || v.SSHPort > 65535 {
			return errors.New("invalid guest SSH endpoint from controller")
		}
		args := []string{"-p", strconv.Itoa(v.SSHPort)}
		if _, identityErr := os.Stat(p.Identity); p.Identity != "" && identityErr == nil {
			args = append(args, "-i", p.Identity, "-o", "IdentitiesOnly=yes")
		}
		args = append(args, "fleet@"+v.SSHHost)
		proc := exec.CommandContext(ctx, "ssh", append(args, sshArgs...)...)
		proc.Stdin = os.Stdin
		proc.Stdout = out
		proc.Stderr = errOut
		return proc.Run()
	}
	connectionOutput := out
	if *asJSON {
		connectionOutput = io.Discard
	}
	var body any = map[string]any{}
	action := cmd
	switch cmd {
	case "up", "create", "resize":
		m, e := quantity(*memory, "memory")
		if e != nil {
			return e
		}
		d, e := quantity(*disk, "disk")
		if e != nil {
			return e
		}
		r := Resources{CPU: *cpu, Memory: m, Disk: d}
		if e = r.Validate(); e != nil {
			return e
		}
		if cmd == "resize" {
			var current VM
			if err := a.Call(ctx, "GET", path, nil, &current); err != nil {
				return err
			}
			if !explicit["cpu"] {
				r.CPU = current.Resources.CPU
			}
			if !explicit["memory"] {
				r.Memory = current.Resources.Memory
			}
			if !explicit["disk"] {
				r.Disk = current.Resources.Disk
			}
			body = map[string]any{"resources": r}
		} else {
			action = "create"
			if !*skipKey {
				identity, err := approvedIdentity(ctx, a, *keyPath)
				if err != nil {
					return err
				}
				p.Identity = identity
				if err = saveProfile(p); err != nil {
					return err
				}
			}
			body = map[string]any{"name": name, "resources": r}
			var v VM
			if e = a.Call(ctx, "GET", path, nil, &v); e == nil {
				if cmd == "up" {
					if !explicit["cpu"] {
						r.CPU = v.Resources.CPU
					}
					if !explicit["memory"] {
						r.Memory = v.Resources.Memory
					}
					if !explicit["disk"] {
						r.Disk = v.Resources.Disk
					}
				}
				if v.Resources != r {
					return errors.New("VM already exists with different resources; use one resize")
				}
				if cmd == "up" {
					if *wait {
						var ops []Operation
						if err := a.Call(ctx, "GET", "/operations", nil, &ops); err != nil {
							return err
						}
						for _, op := range ops {
							if op.VM == name && (op.Status == "pending" || op.Status == "running") {
								if _, err := a.Wait(ctx, op); err != nil {
									return err
								}
							}
						}
						if err := a.Call(ctx, "GET", path, nil, &v); err != nil {
							return err
						}
					}
					if v.State != "running" {
						var op Operation
						if err := a.Call(ctx, "POST", path+"/start", map[string]any{}, &op); err != nil {
							return err
						}
						if !*wait {
							if *asJSON {
								return printValue(op)
							}
							fmt.Fprintln(out, "Start queued:", op.ID)
							return nil
						}
						if _, err := a.Wait(ctx, op); err != nil {
							return err
						}
						if err := a.Call(ctx, "GET", path, nil, &v); err != nil {
							return err
						}
					}
				}
				if err := a.reportConnections(ctx, connectionOutput, v, cmd == "up" && *wait); err != nil {
					return err
				}
				if *asJSON {
					return printValue(v)
				}
				return nil
			}
			path = "/vms"
		}
	case "share":
		action = "share"
		if !explicit["port"] {
			var current VM
			if err := a.Call(ctx, "GET", path, nil, &current); err != nil {
				return err
			}
			*port = current.Port
		}
		body = map[string]any{"http_port": *port, "visibility": *visibility}
	case "delete":
		if !*yes {
			return errors.New("delete removes the VM disk permanently; repeat with --yes")
		}
	case "start", "stop", "restart":
	default:
		return fmt.Errorf("unknown command %s", cmd)
	}
	if action != "create" {
		path += "/" + action
	}
	var op Operation
	var headers http.Header
	if action == "create" && *wait {
		headers = http.Header{"Prefer": {"wait=1"}}
	}
	if e := a.call(ctx, "POST", path, body, &op, headers); e != nil {
		return e
	}
	if *wait {
		job, cancel := context.WithTimeout(ctx, 25*time.Minute)
		defer cancel()
		var e error
		op, e = a.Wait(job, op)
		if e != nil {
			return e
		}
	}
	if !*asJSON {
		fmt.Fprintf(out, "%s: %s (%s)\n", name, action, op.Status)
	}
	if *wait && action != "delete" && !(cmd == "create" && *asJSON) {
		var v VM
		if e := a.Call(ctx, "GET", "/vms/"+name, nil, &v); e != nil {
			return e
		}
		if err := a.reportConnections(ctx, connectionOutput, v, cmd == "up"); err != nil {
			return err
		}
	}
	if *asJSON {
		return printValue(op)
	}
	return nil
}
func (a APIClient) reportConnections(ctx context.Context, out io.Writer, v VM, probe bool) error {
	probe = probe && v.Visibility != "disabled"
	var host struct {
		Demo             bool `json:"demo"`
		LocalDevelopment bool `json:"local_development"`
	}
	// Both the simulation and real development guests use local HTTP routes.
	if probe || (v.State == "running" && strings.HasPrefix(v.URL, "http://")) {
		if err := a.Call(ctx, "GET", "/host", nil, &host); err != nil {
			return err
		}
	}
	if probe && !host.Demo && !host.LocalDevelopment {
		if err := waitHTTPS(ctx, v.URL, a.Profile); err != nil {
			return err
		}
	}
	if v.State == "running" {
		if !host.Demo {
			switch v.AccessStatus {
			case "not_configured":
				fmt.Fprintln(out, "Connect this computer with one login to enable SSH.")
			case "pending":
				fmt.Fprintln(out, "SSH access is syncing.")
			case "error":
				fmt.Fprintln(out, "SSH access needs attention. Check Settings in the dashboard.")
			default:
				if v.SSHDestination != "" {
					f, err := profileFleet(a.Profile)
					if err == nil {
						_, err = f.installedConfig()
					}
					if err == nil {
						fmt.Fprintln(out, v.SSHCommand)
					} else {
						fmt.Fprintf(out, "To use %s, run one ssh-config install.\n", v.SSHCommand)
					}
				}
				fmt.Fprintf(out, "one ssh %s\n", v.Name)
			}
		}
		if v.Visibility != "disabled" {
			fmt.Fprintf(out, "App (%s): %s\n", v.Visibility, v.URL)
		}
	}
	fmt.Fprintln(out, "Dashboard:", a.Profile.Endpoint)
	return nil
}

func quantity(s, kind string) (int64, error) {
	units := []struct {
		suffix string
		m      int64
	}{{"GiB", 1024}, {"MiB", 1}}
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			n, e := strconv.ParseInt(strings.TrimSuffix(s, u.suffix), 10, 64)
			if e != nil || n < 1 || n > 1024*1024 {
				return 0, errors.New("resource size out of range")
			}
			n *= u.m
			if kind == "disk" {
				if n%1024 != 0 {
					return 0, errors.New("disk must use whole GiB")
				}
				n /= 1024
			}
			return n, nil
		}
	}
	return 0, errors.New("use sizes such as 512MiB, 1GiB or 30GiB")
}
func readPublicKey(path string) (string, error) {
	if path != "" {
		if strings.HasPrefix(path, "~/") {
			home, _ := os.UserHomeDir()
			path = filepath.Join(home, path[2:])
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return "", e
		}
		return normalizeKey(string(b))
	}
	home, _ := os.UserHomeDir()
	for _, name := range []string{"id_ed25519.pub", "id_rsa.pub"} {
		b, e := os.ReadFile(filepath.Join(home, ".ssh", name))
		if e == nil {
			return normalizeKey(string(b))
		}
	}
	return "", nil
}
func serveCLI(ctx context.Context, args []string, errOut io.Writer) error {
	f := flag.NewFlagSet("serve", flag.ContinueOnError)
	f.SetOutput(errOut)
	config := f.String("config", "", "configuration file")
	providerName := f.String("provider", "", "VM provider")
	demo := f.Bool("demo", false, "simulation")
	management := f.String("management-ssh", "", "SSH management listener IP:PORT")
	listen := f.String("listen", "127.0.0.1:7080", "loopback listener")
	data := f.String("data", ".one", "state directory")
	assets := f.String("assets", "web/out", "dashboard static export")
	devUI := f.String("dev-ui", "", "loopback Next.js development server URL")
	devLogin := f.Bool("dev-login", false, "automatically sign in to the local development dashboard with --dev-ui")
	if e := f.Parse(args); e != nil {
		return e
	}
	c := Config{Demo: *demo, Listen: *listen, DataDir: *data, Assets: *assets, Domain: "demo.one.test", PublicIP: "203.0.113.10", Reserve: Resources{CPU: 1, Memory: 2048, Disk: 10}}
	if *config != "" {
		var e error
		c, e = loadConfig(*config)
		if e != nil {
			return e
		}
	}
	if *providerName != "" {
		if *config != "" && c.providerName() != *providerName {
			return errors.New("--provider conflicts with the configured host provider")
		}
		c.Provider = *providerName
	}
	if *demo {
		if *config != "" && c.providerName() != "demo" {
			return errors.New("--demo conflicts with the configured host provider")
		}
		c.Demo = true
	}
	if _, err := c.selectProvider(); err != nil {
		return err
	}
	if !strings.HasPrefix(c.Listen, "127.0.0.1:") {
		return errors.New("controller must listen on 127.0.0.1")
	}
	if *management != "" {
		c.ManagementSSH = *management
	}
	c.DevUI = *devUI
	c.DevLogin = *devLogin
	if !c.Demo && ((!ValidDomain(c.Domain) && !c.localFirecracker()) || (!ValidIP(c.PublicIP) && !(c.Provider == "vz" && c.PublicIP == "127.0.0.1"))) {
		return errors.New("invalid server configuration")
	}
	return Serve(ctx, c)
}
