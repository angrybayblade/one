package one

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/term"
)

type fleetFiles struct{ domain, base, config string }

func fleetPaths(domain string) (fleetFiles, error) {
	home, err := os.UserHomeDir()
	if err != nil || (!ValidDomain(domain) && domain != "localhost") || net.ParseIP(domain) != nil {
		return fleetFiles{}, errors.New("invalid SSH fleet domain or home directory")
	}
	dir := filepath.Join(home, ".ssh")
	if !safeSSHPath(dir) {
		return fleetFiles{}, errors.New("unsupported SSH directory path")
	}
	return fleetFiles{domain, filepath.Join(dir, "one", domain), filepath.Join(dir, "config")}, nil
}
func profileFleet(p Profile) (fleetFiles, error) {
	// Lima forwards this exact loopback endpoint over SSH. Never allow an
	// HTTP dashboard to supply credentials for a public fleet domain.
	if port, ok := strings.CutPrefix(p.Endpoint, "http://127.0.0.1:"); ok {
		n, err := strconv.ParseUint(port, 10, 16)
		if err == nil && n >= 1024 && strconv.Itoa(int(n)) == port {
			return fleetPaths("localhost")
		}
	}
	host, ok := strings.CutPrefix(p.Endpoint, "https://")
	if !ok {
		return fleetFiles{}, errors.New("hostname SSH requires the fleet HTTPS dashboard endpoint")
	}
	if name, port, found := strings.Cut(host, ":"); found {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 || strconv.Itoa(int(n)) != port {
			return fleetFiles{}, errors.New("invalid SSH dashboard port")
		}
		host = name
	}
	// Never trust an enrollment response to select an unrelated SSH suffix.
	// Older controllers only supported one.<domain> and omitted the domain.
	domain, prefixed := strings.CutPrefix(host, "one.")
	if p.Domain == host {
		domain = host
	} else if !prefixed || (p.Domain != "" && p.Domain != domain) {
		return fleetFiles{}, errors.New("SSH fleet domain does not match dashboard")
	}
	if domain == "localhost" || host == "one.localhost" {
		return fleetFiles{}, errors.New("reserved local SSH domain")
	}
	return fleetPaths(domain)
}
func safeSSHPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && regexp.MustCompile(`^/[a-zA-Z0-9_./ +@-]+$`).MatchString(path)
}
func atomicSSH(path string, b []byte) error {
	return writeSSHFile(path, b, os.Rename)
}

func writeSSHFile(path string, b []byte, publish func(string, string) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return errors.New("unsafe SSH directory permissions")
	}
	tmp, err := os.CreateTemp(dir, ".one-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(b)
	if err = errors.Join(writeErr, tmp.Close()); err != nil {
		return err
	}
	return publish(tmp.Name(), path)
}
func (f fleetFiles) include() string {
	return fmt.Sprintf("Include \"%s.conf\" # One %s\n", f.base, f.domain)
}
func (f fleetFiles) updateConfig(install bool) error {
	if info, err := os.Lstat(f.config); err == nil && !info.Mode().IsRegular() {
		return errors.New("refusing to replace non-regular SSH config")
	}
	raw, err := optionalFile(f.config)
	if err != nil {
		return err
	}
	line := f.include()
	var rest strings.Builder
	for _, s := range strings.SplitAfter(string(raw), "\n") {
		if s != line {
			rest.WriteString(s)
		}
	}
	next := rest.String()
	if install {
		next = line + next
	}
	if next == string(raw) {
		return nil
	}
	return atomicSSH(f.config, []byte(next))
}
func (f fleetFiles) remove() error {
	if err := f.updateConfig(false); err != nil {
		return err
	}
	// Preserve the trust pin across removal and re-enrollment.
	for _, suffix := range []string{".conf", ".json", ".revoked"} {
		if err := os.Remove(f.base + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func checkOpenSSH() error {
	data, err := exec.Command("ssh", "-V").CombinedOutput()
	match := regexp.MustCompile(`OpenSSH_([0-9]+)\.([0-9]+)`).FindSubmatch(data)
	if err == nil && match != nil {
		major, _ := strconv.Atoi(string(match[1]))
		minor, _ := strconv.Atoi(string(match[2]))
		if major > 9 || major == 9 && minor >= 6 {
			return nil
		}
	}
	return errors.New("install a patched OpenSSH client (9.6 or later)")
}
func (f fleetFiles) render(p Profile) (string, error) {
	exe, err := os.Executable()
	if err != nil || !safeSSHPath(exe) || !safeSSHPath(p.Identity) {
		return "", errors.New("unsafe SSH identity or executable path")
	}
	identity := p.Identity
	if _, err := os.Stat(identity); errors.Is(err, os.ErrNotExist) {
		identity += ".pub"
	}
	return fmt.Sprintf(`Host *.%s !one.%s
  User fleet
  Port 22
  HostName %%h
  IdentityFile "%s"
  IdentitiesOnly yes
  ForwardAgent no
  ControlPath none
  CanonicalizeHostname no
  ProxyCommand '%s' ssh-proxy '%%h'
  HostKeyAlgorithms ssh-ed25519-cert-v01@openssh.com
  StrictHostKeyChecking yes
  UpdateHostKeys no
  CheckHostIP no
  VerifyHostKeyDNS no
  UserKnownHostsFile "%s.known_hosts"
  GlobalKnownHostsFile /dev/null
  RevokedHostKeys "%s.revoked"
Host *
`, f.domain, f.domain, identity, exe, f.base, f.base), nil
}
func (f fleetFiles) pin(pub string, create bool) error {
	key, err := normalizeKey(pub)
	if err != nil || key != pub || !strings.HasPrefix(pub, "ssh-ed25519 ") {
		return errors.New("invalid SSH host authority")
	}
	path := f.base + ".known_hosts"
	expected := "@cert-authority *." + f.domain + " " + pub + "\n"
	raw, err := os.ReadFile(path)
	if create && errors.Is(err, os.ErrNotExist) {
		// Concurrent first logins must agree on the same authority. A hard
		// link publishes a complete file without replacing a competing pin.
		err = writeSSHFile(path, []byte(expected), os.Link)
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		raw, err = os.ReadFile(path)
	}
	if err != nil || string(raw) != expected {
		return errors.New("fleet host authority missing or changed; verify the fingerprint with the host administrator")
	}
	return nil
}

func (f fleetFiles) configure(p Profile, include bool) error {
	if err := checkOpenSSH(); err != nil {
		return err
	}
	conf, err := f.render(p)
	if err != nil {
		return err
	}
	if include {
		raw, err := optionalFile(f.config)
		if err != nil {
			return err
		}
		if err = f.conflicts(string(raw)); err != nil {
			return err
		}
	}
	if err = f.pin(p.Authority, true); err != nil {
		return err
	}
	if _, err = os.Stat(f.base + ".revoked"); errors.Is(err, os.ErrNotExist) {
		if err = atomicSSH(f.base+".revoked", nil); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	// one ssh has already checked the installed OpenSSH version and CA.
	// Reuse only the exact managed files for this device and executable.
	if !include && matchesSSHFile(f.base+".conf", []byte(conf)) && matchesSSHFile(f.base+".json", data) {
		return nil
	}
	if err = atomicSSH(f.base+".json", data); err != nil {
		return err
	}
	if err = atomicSSH(f.base+".conf", []byte(conf)); err != nil {
		return err
	}
	if err = exec.Command("ssh", "-G", "-F", f.base+".conf", "probe."+f.domain).Run(); err != nil {
		return fmt.Errorf("invalid generated SSH configuration: %w", err)
	}
	if include {
		return f.updateConfig(true)
	}
	return nil
}
func matchesSSHFile(path string, want []byte) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() != int64(len(want)) {
		return false
	}
	raw, err := os.ReadFile(path)
	return err == nil && bytes.Equal(raw, want)
}

func (f fleetFiles) conflicts(raw string) error {
	wildcard := true
	for _, line := range strings.Split(strings.ToLower(raw), "\n") {
		line, _, _ = strings.Cut(line, "#")
		fields := strings.Fields(strings.ReplaceAll(line, "=", " "))
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "host":
			wildcard = false
			for _, pattern := range fields[1:] {
				matched, _ := filepath.Match(pattern, "probe."+f.domain)
				if matched || strings.HasSuffix(pattern, "."+f.domain) {
					wildcard = true
				}
			}
		case "match":
			wildcard = true
		case "proxycommand", "proxyjump", "hostname", "hostkeyalias", "knownhostscommand":
			if wildcard {
				return fmt.Errorf("conflicting SSH %s rule for *.%s; narrow it before installing", fields[0], f.domain)
			}
		}
	}
	return nil
}

// Never read a response from a pipe or ask a question the user can't see.
func sshPromptInput(output io.Writer) io.Reader {
	if tty, ok := output.(*os.File); ok && term.IsTerminal(int(tty.Fd())) && term.IsTerminal(int(os.Stdin.Fd())) {
		return os.Stdin
	}
	return nil
}

func enrollSSH(p Profile, input io.Reader, output io.Writer) error {
	if p.Authority == "" || p.Identity == "" {
		return nil
	}
	f, err := profileFleet(p)
	if err != nil {
		return err
	}
	if err = f.pin(p.Authority, true); err != nil {
		return err
	}
	key, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(p.Authority))
	fmt.Fprintf(output, "Device approved · SSH identity registered\nFleet host authority %s\n", ssh.FingerprintSHA256(key))
	fmt.Fprintf(output, "\nUse SSH, SCP and VS Code with machine names like playground.%s.\n", f.domain)
	if input != nil {
		if _, err := f.installedConfig(); err == nil {
			fmt.Fprintf(output, "Refresh the saved SSH profile for *.%s in ~/.ssh/one/ with this login? [y/N] ", f.domain)
		} else {
			fmt.Fprintf(output, "One will add an Include to ~/.ssh/config for *.%s and save the device profile in ~/.ssh/one/.\n", f.domain)
			fmt.Fprint(output, "Enable hostname SSH on this computer? [y/N] ")
		}
		line, err := bufio.NewReader(input).ReadString('\n')
		answer := strings.ToLower(strings.TrimSpace(line))
		if err == nil && (answer == "y" || answer == "yes") {
			if err := f.configure(p, true); err == nil {
				fmt.Fprintf(output, "Hostname SSH enabled. Connect with ssh NAME.%s\n", f.domain)
				fmt.Fprintln(output, "Undo with one ssh-config remove.")
				return nil
			} else {
				// The approved CLI login is independent of OpenSSH integration.
				fmt.Fprintf(output, "SSH setup could not finish: %v\n", err)
			}
		}
	}
	fmt.Fprintln(output, "Connect with one ssh NAME. Enable hostname SSH later with one ssh-config install.")
	return nil
}

func (f fleetFiles) installedConfig() ([]byte, error) {
	raw, err := os.ReadFile(f.config)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if !bytes.HasPrefix(raw, []byte(f.include())) && !bytes.Contains(raw, []byte("\n"+f.include())) {
		return nil, errors.New("SSH Include missing; run one ssh-config install")
	}
	return raw, nil
}

func sshConfigCLI(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: one ssh-config install|status|remove")
	}
	p, err := readProfile()
	if err != nil {
		return err
	}
	f, err := profileFleet(p)
	if err != nil {
		return err
	}
	if args[0] == "remove" {
		return f.remove()
	}
	if args[0] != "install" && args[0] != "status" {
		return errors.New("unknown ssh-config action")
	}
	var info struct{ Authority, Fingerprint string }
	if err = (APIClient{Profile: p}).Call(ctx, "GET", "/ssh/authority", nil, &info); err != nil {
		return err
	}
	identity, err := prepareIdentity(p.Identity+".pub", p)
	if err != nil || identity.fingerprint() != info.Fingerprint {
		return errReauth
	}
	if p.Authority != "" && p.Authority != info.Authority {
		return errors.New("fleet SSH authority changed")
	}
	p.Authority = info.Authority
	if args[0] == "install" {
		if err = f.configure(p, true); err != nil {
			return err
		}
		if err = saveProfile(p); err != nil {
			return err
		}
	}
	if err = f.pin(p.Authority, false); err != nil {
		return err
	}
	if err = checkOpenSSH(); err != nil {
		return err
	}
	raw, err := f.installedConfig()
	if err != nil {
		return err
	}
	if err = f.conflicts(string(raw)); err != nil {
		return err
	}
	expected, err := f.render(p)
	if err != nil {
		return err
	}
	conf, err := os.ReadFile(f.base + ".conf")
	if err != nil || string(conf) != expected {
		return errors.New("SSH config needs repair; run one ssh-config install")
	}
	saved, err := os.ReadFile(f.base + ".json")
	var enrolled Profile
	if err != nil || json.Unmarshal(saved, &enrolled) != nil || enrolled.Endpoint != p.Endpoint || enrolled.Token != p.Token || enrolled.Identity != p.Identity || enrolled.Authority != p.Authority {
		return errors.New("device profile changed; run one ssh-config install")
	}
	_, release, err := deviceSigner(p)
	if err != nil {
		return err
	}
	release()
	ca, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(p.Authority))
	fmt.Fprintf(out, "SSH enabled for *.%s\nIdentity %s\nFleet authority %s\n", f.domain, info.Fingerprint, ssh.FingerprintSHA256(ca))
	return nil
}

func deviceSigner(p Profile) (ssh.Signer, func(), error) {
	noop := func() {}
	pub, err := readPublicKey(p.Identity + ".pub")
	if err != nil {
		return nil, noop, err
	}
	matches := func(s ssh.Signer) bool {
		return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey()))) == pub
	}
	if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
		if c, err := net.DialTimeout("unix", sock, 2*time.Second); err == nil {
			c.SetDeadline(time.Now().Add(10 * time.Second))
			signers, _ := agent.NewClient(c).Signers()
			for _, key := range signers {
				if matches(key) {
					return key, func() { c.Close() }, nil
				}
			}
			c.Close()
		}
	}
	raw, err := os.ReadFile(p.Identity)
	if err == nil {
		if signer, err := ssh.ParsePrivateKey(raw); err == nil && matches(signer) {
			return signer, noop, nil
		}
	}
	return nil, noop, errors.New("approved SSH identity unavailable; load the private key into ssh-agent")
}
func signSSH(key ssh.Signer, data []byte) ([]byte, error) {
	var sig *ssh.Signature
	var err error
	if rsa, ok := key.(ssh.AlgorithmSigner); ok && key.PublicKey().Type() == ssh.KeyAlgoRSA {
		sig, err = rsa.SignWithAlgorithm(rand.Reader, data, ssh.KeyAlgoRSASHA512)
	} else {
		sig, err = key.Sign(rand.Reader, data)
	}
	if err != nil {
		return nil, err
	}
	return ssh.Marshal(sig), nil
}

// Overlap only TCP and TLS with the signed challenge. The WebSocket upgrade
// still waits for the ticket, the redemption proof and the revocation file.
// The caller owns ctx and cancels it on every early return.
func prepareGateway(ctx context.Context, endpoint string, d *websocket.Dialer) *websocket.Dialer {
	if d.Proxy != nil || d.NetDial != nil || d.NetDialContext != nil || d.NetDialTLSContext != nil {
		return d
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return d
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	address := net.JoinHostPort(u.Hostname(), port)
	type result struct {
		conn net.Conn
		err  error
	}
	ready := make(chan result)
	tlsDialer := tls.Dialer{Config: d.TLSClientConfig}
	go func() {
		conn, err := tlsDialer.DialContext(ctx, "tcp", address)
		select {
		case ready <- result{conn, err}:
		case <-ctx.Done():
			if conn != nil {
				conn.Close()
			}
		}
	}()
	prepared := *d
	prepared.NetDialTLSContext = func(job context.Context, network, addr string) (net.Conn, error) {
		if addr != address {
			return nil, errors.New("unexpected SSH gateway address")
		}
		select {
		case r := <-ready:
			return r.conn, r.err
		case <-job.Done():
			return nil, job.Err()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &prepared
}

func sshProxy(ctx context.Context, host string, out io.Writer) error {
	return proxyConnection(ctx, host, out, nil, &websocket.Dialer{HandshakeTimeout: 10 * time.Second})
}
func proxyConnection(ctx context.Context, host string, out io.Writer, client *http.Client, dialer *websocket.Dialer) error {
	name, domain, _ := strings.Cut(host, ".")
	f, err := fleetPaths(domain)
	if err != nil || !validName(name) {
		return errSSH
	}
	var p Profile
	raw, err := os.ReadFile(f.base + ".json")
	if err != nil || json.Unmarshal(raw, &p) != nil {
		return errReauth
	}
	enrolled, err := profileFleet(p)
	if err != nil || enrolled.domain != domain {
		return errReauth
	}
	if err = f.pin(p.Authority, false); err != nil {
		return err
	}
	if p.TLSRoot != "" {
		cfg, err := fleetTLS(p.TLSRoot)
		if err != nil {
			return err
		}
		copyDialer := *dialer
		copyDialer.TLSClientConfig = cfg
		dialer = &copyDialer
	}
	signer, release, err := deviceSigner(p)
	if err != nil {
		return err
	}
	defer release()
	job, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Reuse the same profile-scoped TLS transport for both API requests.
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
		if err = p.secureClient(client); err != nil {
			return err
		}
		if p.TLSRoot != "" {
			defer client.CloseIdleConnections()
		}
	}
	dialer = prepareGateway(job, p.Endpoint, dialer)
	a := APIClient{Profile: p, Client: client}
	var q sshQuestion
	if err = a.Call(job, "POST", "/ssh/challenge", map[string]string{"host": host}, &q); err != nil {
		return err
	}
	if q.Host != host || q.Authority != p.Authority || q.VM == "" || q.Device == "" || len(q.Challenge) != 64 {
		return errors.New("invalid SSH challenge or changed fleet authority")
	}
	proof, err := signSSH(signer, q.message("issue", q.Challenge))
	if err != nil {
		return err
	}
	var reply sshTicket
	if err = a.Call(job, "POST", "/ssh/tickets", sshAnswer{q.Challenge, proof}, &reply); err != nil {
		return err
	}
	if len(reply.Ticket) != 64 {
		return errSSH
	}
	for _, key := range reply.Revoked {
		if k, err := normalizeKey(key); err != nil || k != key {
			return errors.New("invalid SSH revocation list")
		}
	}
	if err = f.updateRevocations(job, reply.Revoked); err != nil {
		return err
	}
	proof, err = signSSH(signer, q.message("redeem", reply.Ticket))
	if err != nil {
		return err
	}
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+reply.Ticket)
	headers.Set("X-One-Proof", base64.StdEncoding.EncodeToString(proof))
	endpoint := "wss://" + strings.TrimPrefix(p.Endpoint, "https://")
	if domain == "localhost" {
		endpoint = "ws://" + strings.TrimPrefix(p.Endpoint, "http://")
	}
	ws, _, err := dialer.DialContext(job, endpoint+connectPath, headers)
	if err != nil {
		return errors.New("SSH gateway unavailable or authorization rejected; retry or run one login")
	}
	defer ws.Close()
	stop := context.AfterFunc(ctx, func() { ws.Close() })
	defer stop()
	bridgeSSH(ws, os.Stdin, out)
	return nil
}

func runFleetSSH(ctx context.Context, p Profile, v VM, args []string, out, errOut io.Writer) error {
	f, err := profileFleet(p)
	if err != nil {
		return err
	}
	if v.SSHDestination != v.Name+"."+f.domain {
		return errSSH
	}
	return f.runSSH(ctx, p, v.Name, args, out, errOut)
}

func (f fleetFiles) runSSH(ctx context.Context, p Profile, name string, args []string, out, errOut io.Writer) error {
	if !validName(name) {
		return errSSH
	}
	if p.Authority == "" {
		return errors.New("enroll this device with one login or run one ssh-config install")
	}
	if err := f.pin(p.Authority, false); err != nil {
		return err
	}
	if err := f.configure(p, false); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "ssh", append([]string{"-F", f.base + ".conf", name + "." + f.domain}, args...)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = out
	cmd.Stderr = errOut
	return cmd.Run()
}

// A KRL revokes the guest key itself, including any still-valid certificate
// for that key. No raw certificate, key or ticket goes into command arguments.
func (f fleetFiles) updateRevocations(ctx context.Context, keys []string) error {
	var data []byte
	if len(keys) > 0 {
		dir, err := os.MkdirTemp(filepath.Dir(f.base), ".revocations-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		path := filepath.Join(dir, "revoked")
		cmd := exec.CommandContext(ctx, "ssh-keygen", "-q", "-k", "-f", path, "-")
		cmd.Stdin = strings.NewReader(strings.Join(keys, "\n") + "\n")
		if err = cmd.Run(); err != nil {
			return fmt.Errorf("building SSH revocation list: %w", err)
		}
		data, err = os.ReadFile(path)
		if err != nil {
			return err
		}
	}
	return atomicSSH(f.base+".revoked", data)
}
