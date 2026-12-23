package one

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
	"metalfleet/provider"
)

type SSHLimits struct {
	Device     int `json:"device"`
	Host       int `json:"host"`
	Timeout    int `json:"timeout_seconds"`
	SourceRate int `json:"source_per_minute"`
	DeviceRate int `json:"device_per_minute"`
	Retention  int `json:"retention_days"`
}

func (c Config) limits() SSHLimits {
	l := c.SSHLimits
	if l.Device <= 0 {
		l.Device = 32
	}
	if l.Host <= 0 {
		l.Host = 256
	}
	if l.Timeout <= 0 {
		l.Timeout = 10
	}
	if l.SourceRate <= 0 {
		l.SourceRate = 600
	}
	if l.DeviceRate <= 0 {
		l.DeviceRate = 180
	}
	if l.Retention <= 0 {
		l.Retention = 30
	}
	return l
}

type sshScope struct {
	Host      string `json:"host"`
	VM        string `json:"vm"`
	Device    string `json:"device"`
	Authority string `json:"authority"`
}

func (b sshScope) message(op, nonce string) []byte {
	data, _ := json.Marshal([]string{"one:ssh:v1", op, b.Authority, b.Device, b.Host, b.VM, nonce})
	return data
}

type sshGrant struct {
	sshScope
	ip, keyID, credential string
	expires               time.Time
}
type sshQuestion struct {
	sshScope
	Challenge string `json:"challenge"`
}
type sshAnswer struct {
	Challenge string `json:"challenge"`
	Proof     []byte `json:"proof"`
}
type sshTicket struct {
	Ticket  string   `json:"ticket"`
	Revoked []string `json:"revoked"`
}
type sshSession struct {
	Management bool      `json:"management,omitempty"`
	ID         string    `json:"id"`
	Machine    string    `json:"machine"`
	Device     string    `json:"device"`
	Credential string    `json:"credential"`
	Started    time.Time `json:"started"`
	grant      sshGrant
	cancel     context.CancelFunc
}
type sshEvent struct {
	Machine string    `json:"machine"`
	Device  string    `json:"device"`
	Event   string    `json:"event"`
	Time    time.Time `json:"time"`
}
type sshHub struct {
	dial                func(context.Context, string, string) (net.Conn, error)
	mu                  sync.Mutex
	challenges, tickets map[string]sshGrant
	active, managers    map[string]*sshSession
	auditSweep          atomic.Int64
	// Untrusted addresses never compete for space with approved keys.
	failedSources   sshRateWindow
	devices         sshRateWindow
	unauthenticated atomic.Uint64
}

func (s *Server) registerSSH(m *http.ServeMux) {
	s.ssh.dial = (&net.Dialer{}).DialContext
	s.ssh.challenges = make(map[string]sshGrant)
	s.ssh.tickets = make(map[string]sshGrant)
	s.ssh.active = make(map[string]*sshSession)
	s.ssh.managers = make(map[string]*sshSession)
	m.HandleFunc("POST /api/v1/ssh/challenge", s.authorizeSSH)
	m.HandleFunc("POST /api/v1/ssh/tickets", s.authorizeSSH)
	m.HandleFunc("GET /api/v1/ssh/authority", s.authorizeSSH)
	m.HandleFunc("GET /api/v1/ssh/sessions", s.sshSessions)
	m.HandleFunc("DELETE /api/v1/ssh/sessions/{id}", s.sshSessions)
}

const sshRateCapacity = 8192

type sshRateWindow struct {
	mu     sync.Mutex
	reset  time.Time
	counts map[string]int
}

func (w *sshRateWindow) allow(key string, limit int) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if now := time.Now(); !now.Before(w.reset) {
		w.counts = make(map[string]int)
		w.reset = now.Add(time.Minute)
	}
	if w.counts[key] >= limit {
		return false
	}
	if len(w.counts) >= sshRateCapacity && w.counts[key] == 0 {
		// Bound memory without denying every previously unseen key.
		for old := range w.counts {
			delete(w.counts, old)
			break
		}
	}
	w.counts[key]++
	return true
}

// Count failed authentication without writing an event or pruning history.
// Only consult the source budget after authentication has failed.
func (s *Server) sshFailureLimited(source string) bool {
	s.ssh.unauthenticated.Add(1)
	return !s.ssh.failedSources.allow(source, s.Engine.Config.limits().SourceRate)
}

func (h *sshHub) issue(pool map[string]sshGrant, g sshGrant) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	for k, v := range pool {
		if !now.Before(v.expires) {
			delete(pool, k)
		}
	}
	if len(pool) >= 4096 {
		return ""
	}
	raw := randomToken()
	g.expires = now.Add(30 * time.Second)
	pool[digest(raw)] = g
	return raw
}
func (h *sshHub) consume(pool map[string]sshGrant, raw string) (sshGrant, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	k := digest(raw)
	g, ok := pool[k]
	delete(pool, k)
	return g, ok && time.Now().Before(g.expires)
}

func (s *Server) auditSSH(event, machine, device string) {
	if device == "" {
		return
	}
	now := time.Now().UTC()
	store := s.Engine.Store
	if err := store.Put("ssh-event", id("event"), sshEvent{machine, device, event, now}); err != nil {
		log.Printf("record SSH event: %v", err)
		return
	}
	// The partial index orders events by rowid. Keep the strict cap without
	// parsing every retained JSON payload on each connect and disconnect.
	if _, err := store.db.Exec(`DELETE FROM records WHERE kind='ssh-event' AND rowid <=
		(SELECT rowid FROM records INDEXED BY ssh_event_order WHERE kind='ssh-event' ORDER BY rowid DESC LIMIT 1 OFFSET 2000)`); err != nil {
		log.Printf("trim SSH events: %v", err)
	}
	s.cleanAudit()
}

func (s *Server) cleanAudit() {
	now := time.Now().UTC()
	next := s.ssh.auditSweep.Load()
	if now.Unix() < next || !s.ssh.auditSweep.CompareAndSwap(next, now.Add(time.Minute).Unix()) {
		return
	}
	cutoff := now.AddDate(0, 0, -s.Engine.Config.limits().Retention)
	if _, err := s.Engine.Store.db.Exec(`DELETE FROM records WHERE kind='ssh-event' AND
		julianday(json_extract(data,'$.time')) < julianday(?)`, cutoff.Format(time.RFC3339)); err != nil {
		s.ssh.auditSweep.Store(0)
		log.Printf("expire SSH events: %v", err)
	}
}
func (s *Server) sshSessions(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	h := &s.ssh
	h.mu.Lock()
	if r.Method == "DELETE" {
		session := h.active[r.PathValue("id")]
		if session == nil {
			session = h.managers[r.PathValue("id")]
		}
		if session != nil {
			session.cancel()
		}
		h.mu.Unlock()
		if session == nil {
			fail(w, 404, errors.New("session ended"))
			return
		}
		respond(w, 200, map[string]bool{"ok": true})
		return
	}
	sessions := []*sshSession{}
	for _, session := range h.active {
		sessions = append(sessions, session)
	}
	for _, session := range h.managers {
		sessions = append(sessions, session)
	}
	h.mu.Unlock()
	s.cleanAudit()
	events, err := records[sshEvent](s.Engine.Store, "ssh-event")
	if err != nil {
		fail(w, 500, err)
		return
	}
	last := map[string]time.Time{}
	for _, ev := range events {
		if ev.Event == "connected" {
			last[ev.Device] = ev.Time
		}
	}
	if len(events) > 100 {
		events = events[len(events)-100:]
	}
	fp := ""
	if a := s.Engine.authority; a != nil {
		fp = ssh.FingerprintSHA256(a.PublicKey())
	}
	respond(w, 200, map[string]any{
		"sessions": sessions, "events": events, "last": last, "authority": fp,
		"mode": s.Engine.Config.mode(), "available": fp != "" && gatewayAvailable(),
		"unauthenticated_rejections": h.unauthenticated.Load(),
	})
}

var errReauth = errors.New("SSH device unavailable or revoked; run one login with an approved SSH key")
var errSSH = errors.New("SSH destination unavailable")
var errSSHRate = errors.New("too many failed SSH requests")

func nonBrowser(r *http.Request) bool {
	return r.Header.Values("Origin") == nil && r.Header.Values("Cookie") == nil && r.Header.Values("Sec-Fetch-Site") == nil && r.Header.Values("Sec-Fetch-Mode") == nil && r.URL.RawQuery == ""
}
func (s *Server) authorizeSSH(w http.ResponseWriter, r *http.Request) {
	e := s.Engine
	h := &s.ssh
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	var cred Credential
	var valid bool
	if e.authority != nil && nonBrowser(r) && ok && len(raw) == 64 {
		cred, valid = s.credential(raw, "token", "")
	}
	if !valid || !cred.Device || cred.KeyID == "" {
		if s.sshFailureLimited(s.clientIP(r)) {
			fail(w, http.StatusTooManyRequests, errSSHRate)
		} else {
			fail(w, http.StatusForbidden, errReauth)
		}
		return
	}
	if !h.devices.allow(cred.KeyID, e.Config.limits().DeviceRate) {
		fail(w, 429, errors.New("too many device requests"))
		return
	}
	if r.Method == "GET" {
		var key Key
		if e.Store.Get("key", cred.KeyID, &key) != nil {
			fail(w, 403, errReauth)
			return
		}
		respond(w, 200, map[string]string{"authority": e.authority.Public, "fingerprint": key.Fingerprint})
		return
	}
	reject := func(err error) { s.auditSSH("rejected", "", cred.ID); fail(w, 403, err) }
	if strings.HasSuffix(r.URL.Path, "/challenge") {
		var req struct {
			Host string `json:"host"`
		}
		if !decode(w, r, &req) {
			return
		}
		name, domain, _ := strings.Cut(req.Host, ".")
		var vm VM
		if !validName(name) || domain != e.Config.Domain || e.Store.Get("vm", name, &vm) != nil {
			reject(errSSH)
			return
		}
		if vm.State == "stopped" || vm.Desired == "stopped" {
			reject(fmt.Errorf("machine stopped; run one start %s", name))
			return
		}
		e.accessStatus(&vm)
		if !vm.SSHReady {
			reject(errSSH)
			return
		}
		scope := sshScope{req.Host, vm.ID, cred.ID, e.authority.Public}
		g := sshGrant{sshScope: scope, ip: vm.IP, keyID: cred.KeyID, credential: cred.Hash}
		nonce := h.issue(h.challenges, g)
		if nonce == "" {
			reject(errSSH)
			return
		}
		respond(w, 200, sshQuestion{scope, nonce})
		return
	}
	var req sshAnswer
	if !decode(w, r, &req) {
		return
	}
	g, ok := h.consume(h.challenges, req.Challenge)
	if !ok || cred.ID != g.Device || !s.verifyProof(g, "issue", req.Challenge, req.Proof) || !s.live(g) {
		reject(errSSH)
		return
	}
	history, err := records[hostRecord](e.Store, "ssh-host")
	if err != nil {
		reject(errSSH)
		return
	}
	var revoked []string
	for _, rec := range history {
		if rec.Retired && rec.Expires.After(time.Now().Add(-time.Hour)) {
			revoked = append(revoked, rec.Key)
		}
	}
	ticket := h.issue(h.tickets, g)
	if ticket == "" {
		reject(errSSH)
		return
	}
	respond(w, 200, sshTicket{ticket, revoked})
}
func (s *Server) verifyProof(g sshGrant, op, nonce string, proof []byte) bool {
	var k Key
	var sig ssh.Signature
	if s.Engine.Store.Get("key", g.keyID, &k) != nil || ssh.Unmarshal(proof, &sig) != nil {
		return false
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.PublicKey))
	return err == nil && key.Verify(g.message(op, nonce), &sig) == nil
}
func (s *Server) live(g sshGrant) bool {
	var c Credential
	var k Key
	var v VM
	name, domain, _ := strings.Cut(g.Host, ".")
	e := s.Engine
	return validName(name) && domain == e.Config.Domain && e.authority != nil && g.Authority == e.authority.Public &&
		e.Store.Get("credential", g.Device, &c) == nil && c.Device && c.Kind == "token" && c.Hash == g.credential && c.KeyID == g.keyID && time.Now().Before(c.Expires) &&
		e.Store.Get("key", c.KeyID, &k) == nil && e.Store.Get("vm", name, &v) == nil && v.ID == g.VM && v.IP == g.ip && v.State == "running" && v.Desired == "running"
}

func (s *Server) reserve(g sshGrant, cancel context.CancelFunc) *sshSession {
	h := &s.ssh
	h.mu.Lock()
	defer h.mu.Unlock()
	limits := s.Engine.Config.limits()
	if len(h.active) >= limits.Host {
		return nil
	}
	count := 0
	for _, a := range h.active {
		if a.grant.keyID == g.keyID {
			count++
		}
	}
	if count >= limits.Device {
		return nil
	}
	name, _, _ := strings.Cut(g.Host, ".")
	a := &sshSession{ID: id("ssh"), Machine: name, Device: g.keyID, Credential: g.Device, Started: time.Now().UTC(), grant: g, cancel: cancel}
	h.active[a.ID] = a
	return a
}
func (s *Server) dialSSH(ctx context.Context, a *sshSession) (net.Conn, error) {
	e := s.Engine
	g := a.grant
	var items []provider.Instance
	var dial guestSSHDial
	var err error
	if d, ok := e.Backend.(privateGuestDialer); ok {
		items, dial, err = d.sshInventory(ctx)
		if dial == nil {
			return nil, errSSH
		}
	} else {
		items, err = e.inventory(ctx)
	}
	if err != nil {
		return nil, errSSH
	}
	found := false
	for _, item := range items {
		if item.IP != g.ip {
			continue
		}
		if found || item.ID != g.VM || item.Name != a.Machine || item.State != "running" || e.Config.validateNetwork(item.Network) != nil {
			return nil, errSSH
		}
		found = true
	}
	var v VM
	if !found || e.Store.Get("vm", a.Machine, &v) != nil || !e.hostCurrent(v, 0) || !s.live(g) {
		return nil, errSSH
	}
	var conn net.Conn
	if dial != nil {
		conn, err = dial(ctx, v.machine())
	} else {
		conn, err = s.ssh.dial(ctx, "tcp4", net.JoinHostPort(g.ip, "22"))
	}
	if err != nil {
		return nil, errSSH
	}
	if !s.live(g) {
		conn.Close()
		return nil, errSSH
	}
	return conn, nil
}
