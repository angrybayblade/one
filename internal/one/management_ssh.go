package one

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Management is a separate, opt-in SSH endpoint. Neither guest keys nor
// ordinary CLI credentials authorize a management session.
const managementKind = "management-ssh"

func (c Config) validateManagement() error {
	addr := c.ManagementSSH
	if addr == "" {
		return nil
	}
	a, err := netip.ParseAddrPort(addr)
	ip := a.Addr()
	if err != nil || !ip.Is4() || (!ip.IsGlobalUnicast() && !ip.IsLoopback()) ||
		ip.As4()[0] == 0 || ip.As4()[0] >= 240 || (a.Port() != 22 && a.Port() < 1024) {
		return errors.New("management_ssh must be a specific unicast IPv4 address with port 22 or 1024–65535")
	}
	if !ip.IsPrivate() && !ip.IsLoopback() && !c.AllowPublicManagementSSH {
		return errors.New("public management SSH requires --allow-public-management-ssh or allow_public_management_ssh in the deployment config")
	}
	return nil
}

func managementSigner(dir string) (ssh.Signer, error) {
	signer, err := readManagementSigner(dir)
	if !errors.Is(err, os.ErrNotExist) {
		return signer, err
	}
	seed := make([]byte, ed25519.SeedSize)
	if _, err = rand.Read(seed); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "management-ssh.seed"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	_, err = f.Write(seed)
	if err = errors.Join(err, f.Close()); err != nil {
		return nil, err
	}
	return readManagementSigner(dir)
}

func readManagementSigner(dir string) (ssh.Signer, error) {
	path := filepath.Join(dir, "management-ssh.seed")
	seed, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || len(seed) != ed25519.SeedSize {
		return nil, errors.New("invalid or unprotected management SSH host key")
	}
	return ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed))
}

// Keep the enrollment candidate local to this connection. OpenSSH tries
// public keys before keyboard-interactive. Refuse each unknown signed key so
// the client can try its next identity, then use the first proven key for
// enrollment if none is already approved. Never ask for a password.
func (s *Server) managementConfig(signer ssh.Signer) *ssh.ServerConfig {
	var candidate *ssh.Permissions
	cfg := &ssh.ServerConfig{
		MaxAuthTries: 16,
		PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if _, ok := k.(*ssh.Certificate); ok {
				return nil, errors.New("use a plain public key")
			}
			return nil, nil
		},
		VerifiedPublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey, _ *ssh.Permissions, _ string) (*ssh.Permissions, error) {
			fp := ssh.FingerprintSHA256(k)
			proof := &ssh.Permissions{Extensions: map[string]string{"fingerprint": fp}}
			if _, ok := s.managementGrant(fp); ok {
				return proof, nil
			}
			if candidate == nil {
				candidate = proof
			}
			return nil, errors.New("unapproved management key")
		},
		KeyboardInteractiveCallback: func(_ ssh.ConnMetadata, _ ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			if candidate == nil {
				return nil, errors.New("a verified public key is required")
			}
			return candidate, nil
		},
	}
	cfg.AddHostKey(signer)
	return cfg
}

func (s *Server) managementGrant(fp string) (Credential, bool) {
	var grant Credential
	id := "mgmt_" + digest(fp)
	ok := s.Engine.Store.Get("credential", id, &grant) == nil && grant.ID == id &&
		grant.Kind == managementKind && time.Now().Before(grant.Expires)
	return grant, ok
}

// Handshake capacity is released before waiting for browser approval or
// running a command. Neither long-lived pool consumes a handshake slot.
type managementHandshakes struct {
	mu    sync.Mutex
	total int
	perIP map[string]int
}

func (h *managementHandshakes) take(ip string) func() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.total >= 32 || h.perIP[ip] >= 6 {
		return nil
	}
	h.total++
	h.perIP[ip]++
	return sync.OnceFunc(func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.total--
		h.perIP[ip]--
		if h.perIP[ip] == 0 {
			delete(h.perIP, ip)
		}
	})
}

func (s *Server) serveManagement(ctx context.Context, l net.Listener, signer ssh.Signer) {
	defer l.Close()
	stop := context.AfterFunc(ctx, func() { l.Close() })
	defer stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	handshakes := managementHandshakes{perIP: make(map[string]int)}
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("management SSH stopped: %v", err)
			}
			return
		}
		ip, _, _ := net.SplitHostPort(c.RemoteAddr().String())
		release := handshakes.take(ip)
		if release == nil {
			c.Close()
			continue
		}
		wg.Go(func() {
			defer release()
			s.managementConn(ctx, c, s.managementConfig(signer), ip, release)
		})
	}
}

func (s *Server) managementConn(parent context.Context, raw net.Conn, cfg *ssh.ServerConfig, ip string, release func()) {
	ctx, cancel := context.WithTimeout(parent, time.Hour)
	defer cancel()
	defer raw.Close()
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	raw.SetDeadline(time.Now().Add(15 * time.Second))
	conn, channels, requests, err := ssh.NewServerConn(raw, cfg)
	if err != nil {
		return
	}
	defer conn.Close()
	go ssh.DiscardRequests(requests)
	first, ok := <-channels
	if !ok || first.ChannelType() != "session" {
		return
	}
	ch, reqs, err := first.Accept()
	if err != nil {
		return
	}
	defer ch.Close()
	go func() {
		for extra := range channels {
			extra.Reject(ssh.Prohibited, "one session per connection")
		}
		cancel()
	}()
	fingerprint := conn.Permissions.Extensions["fingerprint"]
	if fingerprint == "" {
		return
	}
	var pty bool
	for req := range reqs {
		var command struct{ Line string }
		switch req.Type {
		case "pty-req":
			pty = true
			req.Reply(true, nil)
			continue
		case "shell":
			if !pty || len(req.Payload) != 0 {
				req.Reply(false, nil)
				return
			}
		case "exec":
			if ssh.Unmarshal(req.Payload, &command) != nil || len(command.Line) > 4096 || strings.TrimSpace(command.Line) == "" {
				req.Reply(false, nil)
				return
			}
		default:
			req.Reply(false, nil)
			continue
		}
		req.Reply(true, nil)
		go func() { ssh.DiscardRequests(reqs); cancel() }()
		raw.SetDeadline(time.Now().Add(3 * time.Minute))
		code := uint32(1)
		grant, err := s.authorizeManagement(ctx, ch, fingerprint, ip, req.Type == "shell", release)
		if err == nil && !s.ssh.devices.allow(grant.ID, s.Engine.Config.limits().DeviceRate) {
			err = errors.New("too many management sessions. Retry shortly")
		}
		var finish func()
		if err == nil {
			finish, err = s.startManagement(grant, cancel)
		}
		if err == nil {
			defer finish()
			release()
			raw.SetDeadline(time.Time{})
			s.auditSSH("connected", "management", grant.ID)
			defer s.auditSSH("disconnected", "management", grant.ID)
			if req.Type == "shell" {
				err = s.managementPrompt(ctx, managementTerminal(ch), grant)
			} else {
				err = s.managementCommand(ctx, ch, grant, command.Line, nil)
			}
		}
		if err == nil {
			code = 0
		} else {
			fmt.Fprintln(ch.Stderr(), err)
		}
		// OpenSSH replies to CHANNEL_CLOSE before disconnecting. Dropping
		// TCP with that reply in flight can turn a successful exec into 255.
		// Bound the wait for clients that keep their transport open.
		if stop() {
			raw.SetDeadline(time.Now().Add(time.Second))
			ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
			ch.CloseWrite()
			ch.Close()
			conn.Wait()
		}
		return
	}
}

// Only an authenticated owner can turn a pending key into a grant. Pending
// requests live only while a verified SSH client is waiting, never in the database.
type managementRequest struct {
	ID, Fingerprint, RequestIP, Status string
	Created, Expires                   time.Time
	waiters                            int
	done                               chan struct{}
	grant                              Credential // published by closing done
}

// Caller holds s.mu. A retry from the same verified key and address can
// resume enrollment without restarting the clock or invalidating the code.
func (s *Server) pendingManagement(key, fp, ip string) (string, *managementRequest, error) {
	now := time.Now().UTC()
	total, source := 0, 0
	for _, pending := range s.management {
		total += pending.waiters
		if pending.RequestIP == ip {
			source += pending.waiters
		}
	}
	if total >= 32 || source >= 6 {
		return "", nil, errors.New("too many pending SSH approvals. Retry shortly")
	}
	for code, pending := range s.management {
		if pending.ID != key || pending.Status != "pending" || !now.Before(pending.Expires) {
			continue
		}
		if pending.RequestIP != ip {
			return "", nil, errors.New("approval for this key is pending from another address. Close that session or wait two minutes and reconnect")
		}
		pending.waiters++
		return code, pending, nil
	}
	raw := strings.ToUpper(randomToken()[:12])
	code := raw[:4] + "-" + raw[4:8] + "-" + raw[8:]
	req := &managementRequest{
		ID: key, Fingerprint: fp, RequestIP: ip, Status: "pending",
		Created: now, Expires: now.Add(2 * time.Minute), waiters: 1, done: make(chan struct{}),
	}
	if s.management == nil {
		s.management = make(map[string]*managementRequest)
	}
	if s.management[code] != nil {
		return "", nil, errors.New("retry enrollment")
	}
	s.management[code] = req
	return code, req, nil
}

func (s *Server) authorizeManagement(ctx context.Context, out io.Writer, fp, ip string, interactive bool, release func()) (Credential, error) {
	key := "mgmt_" + digest(fp)
	s.mu.Lock()
	if grant, ok := s.managementGrant(fp); ok {
		s.mu.Unlock()
		return grant, nil
	}
	if !interactive {
		s.mu.Unlock()
		return Credential{}, errors.New("connect without a remote command first to approve this key in your browser")
	}
	code, req, err := s.pendingManagement(key, fp, ip)
	s.mu.Unlock()
	if err != nil {
		return Credential{}, err
	}
	release()
	defer func() {
		s.mu.Lock()
		req.waiters--
		if req.waiters == 0 && s.management[code] == req {
			delete(s.management, code)
		}
		s.mu.Unlock()
	}()
	seconds := math.Ceil(time.Until(req.Expires).Seconds())
	if _, err := fmt.Fprintf(out, "Open %s/device/ in your browser and enter the code below.\r\n"+
		"Key   %s\r\nCode  %s\r\n"+
		"Keep this terminal open. Waiting for browser approval (%.0f seconds left).\r\n",
		s.Engine.Config.browserDashboard(), fp, code, seconds); err != nil {
		return Credential{}, err
	}
	select {
	case <-ctx.Done():
		return Credential{}, ctx.Err()
	case <-time.After(time.Until(req.Expires)):
		return Credential{}, errors.New("approval expired. Reconnect for a new code")
	case <-req.done:
		if !s.managementLive(req.grant) {
			return Credential{}, errors.New("access denied")
		}
		return req.grant, nil
	}
}

func (s *Server) managementLive(grant Credential) bool {
	var current Credential
	return grant.Kind == managementKind && s.Engine.Store.Get("credential", grant.ID, &current) == nil && current.Kind == managementKind && current.Hash == grant.Hash && time.Now().Before(current.Expires)
}

// Use the revocation lock so a revoked grant either fails admission or
// has a registered connection to cancel, including idle PTYs.
func (s *Server) startManagement(grant Credential, cancel context.CancelFunc) (func(), error) {
	done, ok := s.Engine.Config.beginWork()
	if !ok {
		return nil, errors.New("One is updating. Retry shortly")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.managementLive(grant) {
		done()
		return nil, errors.New("management approval expired")
	}
	h := &s.ssh
	h.mu.Lock()
	defer h.mu.Unlock()
	count := 0
	for _, session := range h.managers {
		if session.Credential == grant.ID {
			count++
		}
	}
	if len(h.managers) >= 32 || count >= 6 {
		done()
		return nil, errors.New("too many active SSH management sessions")
	}
	a := &sshSession{ID: id("ssh"), Machine: "management", Management: true, Device: grant.ID, Credential: grant.ID, Started: time.Now().UTC(), cancel: cancel}
	h.managers[a.ID] = a
	expiry := time.AfterFunc(time.Until(grant.Expires), cancel)
	return func() {
		expiry.Stop()
		h.mu.Lock()
		delete(h.managers, a.ID)
		h.mu.Unlock()
		done()
	}, nil
}

func (s *Server) disconnectManagement(credential string) {
	h := &s.ssh
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, session := range h.managers {
		if credential == "" || session.Credential == credential {
			session.cancel()
		}
	}
}
