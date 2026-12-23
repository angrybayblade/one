package one

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"metalfleet/installer"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

type Server struct {
	management            map[string]*managementRequest
	managementFingerprint string
	managementError       string
	ssh                   sshHub
	Engine                *Engine
	mux                   *http.ServeMux
	egressWake            chan struct{}
	devSession            string // scoped to the lifetime of this preview process
	mu                    sync.Mutex
	attempts              map[string][]time.Time
	nextSweep             time.Time
	staticHashes          map[string]string
	loginBudget           []time.Time
	nextSlowLogin         time.Time
	nextOwnerRetry        time.Time
	flows                 map[string]*factorFlow
}

func NewServer(e *Engine) *Server {
	s := &Server{Engine: e, egressWake: make(chan struct{}, 1), attempts: map[string][]time.Time{}, flows: map[string]*factorFlow{}}
	if e.Config.DevLogin {
		if _, err := developmentTarget(e.Config); err == nil {
			s.devSession = randomToken()
		}
	}
	m := http.NewServeMux()
	s.mux = m
	s.registerSSH(m)
	m.HandleFunc("GET /install.sh", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write(installer.CLI)
	})
	m.HandleFunc("POST /api/v1/device/start", s.deviceStart)
	m.HandleFunc("POST /api/v1/device/poll", s.devicePoll)
	m.HandleFunc("POST /api/v1/device/request", s.deviceInfo)
	m.HandleFunc("POST /api/v1/device/approve", s.deviceApprove)
	m.HandleFunc("GET /api/v1/session", s.session)
	m.HandleFunc("POST /api/v1/setup", s.setup)
	m.HandleFunc("POST /api/v1/login", s.login)
	m.HandleFunc("POST /api/v1/mfa/{method}/{step}", s.factor)
	m.HandleFunc("POST /api/v1/factors", s.manageFactors)
	m.HandleFunc("POST /api/v1/logout", s.logout)
	m.HandleFunc("POST /api/v1/logout-all", s.accountSecurity)
	m.HandleFunc("POST /api/v1/password", s.accountSecurity)
	m.HandleFunc("GET /api/v1/authorize", s.authorize)
	m.HandleFunc("GET /api/v1/host", s.host)
	m.HandleFunc("GET /api/v1/vms", s.vms)
	m.HandleFunc("POST /api/v1/vms", s.create)
	m.HandleFunc("GET /api/v1/vms/{name}", s.vm)
	m.HandleFunc("POST /api/v1/vms/{name}/{action}", s.action)
	m.HandleFunc("GET /api/v1/vms/{name}/egress", s.egressRules)
	m.HandleFunc("POST /api/v1/vms/{name}/egress/sync", s.egressRules)
	m.HandleFunc("PUT /api/v1/vms/{name}/egress/{host}", s.egressRules)
	m.HandleFunc("DELETE /api/v1/vms/{name}/egress/{host}", s.egressRules)
	m.HandleFunc("GET /api/v1/credentials", s.sharedCredentials)
	m.HandleFunc("POST /api/v1/credentials", s.sharedCredentials)
	m.HandleFunc("GET /api/v1/credentials/{name}", s.sharedCredentials)
	m.HandleFunc("PUT /api/v1/credentials/{name}", s.sharedCredentials)
	m.HandleFunc("PATCH /api/v1/credentials/{name}", s.sharedCredentials)
	m.HandleFunc("DELETE /api/v1/credentials/{name}", s.sharedCredentials)
	m.HandleFunc("GET /api/v1/operations", s.operations)
	m.HandleFunc("GET /api/v1/operations/{id}", s.operation)
	m.HandleFunc("GET /api/v1/keys", s.keys)
	m.HandleFunc("POST /api/v1/keys", s.addKey)
	m.HandleFunc("DELETE /api/v1/keys/{id}", s.deleteKey)
	m.HandleFunc("GET /api/v1/tokens", s.tokens)
	m.HandleFunc("POST /api/v1/tokens", s.addToken)
	m.HandleFunc("DELETE /api/v1/tokens/{id}", s.deleteToken)
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { respond(w, 200, map[string]any{"ok": true}) })
	if e.Config.DevUI != "" {
		m.Handle("/", developmentProxy(e.Config))
	} else {
		files := http.FileServer(http.Dir(e.Config.Assets))
		m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if !machinePage(r.URL.Path) || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
				files.ServeHTTP(w, r)
				return
			}
			if !strings.HasSuffix(r.URL.Path, "/") {
				target := *r.URL
				target.Path += "/"
				http.Redirect(w, r, target.RequestURI(), http.StatusPermanentRedirect)
				return
			}
			// VM names are assigned after the Next.js static export is built.
			http.ServeFile(w, r, filepath.Join(e.Config.Assets, "machines", "_machine", "index.html"))
		})
	}
	return s
}
func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, status int, e error) {
	respond(w, status, map[string]string{"error": e.Error()})
}
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 32*1024)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		fail(w, 400, fmt.Errorf("invalid JSON: %w", e))
		return false
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		fail(w, 400, errors.New("expected one JSON object"))
		return false
	}
	return true
}
func (s *Server) credential(raw, kind, host string) (Credential, bool) {
	var empty Credential
	if raw == "" {
		return empty, false
	}
	var encoded string
	err := s.Engine.Store.db.QueryRow(`SELECT data FROM records WHERE kind='credential' AND json_extract(data,'$.hash')=?`, digest(raw)).Scan(&encoded)
	var c Credential
	if err != nil || json.Unmarshal([]byte(encoded), &c) != nil || c.Kind != kind || c.Host != host || !time.Now().Before(c.Expires) {
		return empty, false
	}
	if c.KeyID != "" {
		var key Key
		if s.Engine.Store.Get("key", c.KeyID, &key) != nil {
			return empty, false
		}
	}
	return c, true
}
func (s *Server) admin(r *http.Request) bool {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		_, ok := s.credential(strings.TrimPrefix(h, "Bearer "), "token", "")
		return ok
	}
	return s.ownerSession(r)
}
func (s *Server) issue(kind, name, host string, ttl time.Duration) (string, Credential, error) {
	return s.issueForKey(kind, name, host, ttl, "")
}
func (s *Server) issueForKey(kind, name, host string, ttl time.Duration, keyID string) (string, Credential, error) {
	raw, c := newCredential(kind, name, host, ttl, keyID)
	return raw, c, s.Engine.Store.Put("credential", c.ID, c)
}
func newCredential(kind, name, host string, ttl time.Duration, keyID string) (string, Credential) {
	raw := randomToken()
	now := time.Now().UTC()
	return raw, Credential{KeyID: keyID, ID: id("cred"), Name: name, Kind: kind, Hash: digest(raw), Host: host, Expires: now.Add(ttl), Created: now}
}
func (s *Server) setCookie(w http.ResponseWriter, name, value string, max int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", Secure: !s.Engine.Config.localGateway(), HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: max})
}

// Take a shared lock before checking the journal. The updater publishes the
// journal before acquiring its exclusive lock, so in-flight work must finish
// and new work cannot enter during the switch. Process exit releases both.
func (c Config) beginWork() (func(), bool) {
	if c.DataDir == "" {
		return func() {}, true
	}
	f, err := os.OpenFile(filepath.Join(c.DataDir, "update.work"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, false
	}
	if unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB) == nil {
		if _, err = os.Lstat(filepath.Join(c.DataDir, "update.hold")); errors.Is(err, fs.ErrNotExist) {
			return func() { f.Close() }, true
		}
	}
	f.Close()
	return nil, false
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	c := s.Engine.Config
	expected := c.httpsHost(c.dashboardName())
	if c.localGateway() {
		expected = strings.TrimPrefix(c.browserDashboard(), "http://")
		if r.Host == c.Listen {
			if r.Method == "GET" && r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document" {
				http.Redirect(w, r, c.browserDashboard()+r.URL.RequestURI(), http.StatusTemporaryRedirect)
				return
			}
			expected = c.Listen
		}
	}
	if r.Host != expected {
		s.guest(w, r)
		return
	}
	if !c.localGateway() {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", s.dashboardCSP(r.URL.Path))
	if r.Method == http.MethodGet && consolePage(r.URL.Path) && s.localDevLogin(r) && r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document" {
		setDevCookie(w, s.devSession, 0)
		if host := r.URL.Query().Get("return_to"); r.URL.Path == "/" && host != "" {
			http.Redirect(w, r, "/api/v1/authorize?host="+url.QueryEscape(host), http.StatusSeeOther)
			return
		}
	}
	if c.DevUI != "" && !strings.HasPrefix(r.URL.Path, "/api/") {
		// Next.js dev tooling needs eval and its same-origin HMR websocket.
		// This applies only to an explicitly enabled loopback development frontend.
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline' 'unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self' ws://"+r.Host+"; frame-ancestors 'none'; form-action 'self'; base-uri 'self'")
	}
	if c.localFirecracker() && c.tunnels() && r.URL.Path == connectPath {
		// Only the loopback development listener substitutes for Caddy.
		// Check browser headers before ReverseProxy strips hop-by-hop fields.
		if r.Host != c.Listen || !nonBrowser(r) || r.Method != http.MethodGet {
			fail(w, 403, errSSH)
			return
		}
		devSSHProxy.ServeHTTP(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		origin := c.Dashboard()
		if c.localGateway() {
			origin = "http://" + expected
		}
		browserAuth := r.URL.Path == "/api/v1/setup" || r.URL.Path == "/api/v1/login" || strings.HasPrefix(r.URL.Path, "/api/v1/mfa/")
		if browserAuth && (r.Header.Get("Origin") != origin || r.Header.Get("Authorization") != "") {
			fail(w, 403, errors.New("use the dashboard to sign in"))
			return
		}
		// Bearer clients are exempt from browser-origin checks; cookie clients are not.
		if r.Method != "GET" && r.Method != "HEAD" && !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			if r.Header.Get("Origin") != origin && !(deviceTransport(r.URL.Path) && r.Header.Get("Origin") == "" && r.Header.Get("Sec-Fetch-Site") == "") {
				fail(w, 403, errors.New("invalid request origin"))
				return
			}
		}
		public := r.URL.Path == "/api/v1/ssh/challenge" || r.URL.Path == "/api/v1/ssh/tickets" || r.URL.Path == "/api/v1/ssh/authority" || deviceTransport(r.URL.Path) || browserAuth || r.URL.Path == "/api/v1/session" || r.URL.Path == "/api/v1/authorize"
		if !public && !s.admin(r) {
			fail(w, 401, errors.New("authentication required"))
			return
		}
	}
	if strings.HasPrefix(r.URL.Path, "/api/") && r.Method != http.MethodGet && r.Method != http.MethodHead {
		done, ok := c.beginWork()
		if !ok {
			fail(w, http.StatusServiceUnavailable, errors.New("One is updating; retry shortly"))
			return
		}
		defer done()
	}
	s.mux.ServeHTTP(w, r)
}
func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	var password string
	err := s.Engine.Store.Get("settings", "password", &password)
	owner, factorErr := s.factors()
	if (err != nil && !errors.Is(err, sql.ErrNoRows)) || (factorErr != nil && !errors.Is(factorErr, sql.ErrNoRows)) {
		fail(w, 500, errors.New("could not load owner settings"))
		return
	}
	state := map[string]any{"claim_available": errors.Is(factorErr, sql.ErrNoRows), "authenticated": s.admin(r), "password_configured": err == nil, "needs_setup": errors.Is(factorErr, sql.ErrNoRows) && !s.devOwner(r), "demo": s.Engine.Config.Demo}
	if s.ownerSession(r) {
		state["totp"] = owner.Seed != ""
		state["passkeys"] = len(owner.Passkeys)
		ids := make([]string, 0, len(owner.Passkeys))
		for _, key := range owner.Passkeys {
			ids = append(ids, digest(string(key.ID)))
		}
		state["passkey_ids"] = ids
		state["passkey_last_used"] = owner.LastUsed
		state["recovery_remaining"] = len(owner.Recovery)
	}
	respond(w, 200, state)
}
func (s *Server) clientIP(r *http.Request) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if net.ParseIP(host).IsLoopback() && !s.Engine.Config.localGateway() {
		// The installed Caddy overwrites this field with its direct peer address.
		if client := net.ParseIP(r.Header.Get("X-One-Client-IP")); client != nil {
			host = client.String()
		}
	}
	return host
}
func (s *Server) limited(r *http.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	host := s.clientIP(r)
	now := time.Now()
	cutoff := now.Add(-15 * time.Minute)
	if !now.Before(s.nextSweep) {
		for key, times := range s.attempts {
			if !times[len(times)-1].After(cutoff) {
				delete(s.attempts, key)
			}
		}
		s.nextSweep = now.Add(time.Minute)
	}
	key := r.URL.Path + "|" + host
	times := s.attempts[key]
	if len(times) == 0 && len(s.attempts) >= 10000 {
		// The shared password-check budget also applies after eviction.
		for old := range s.attempts {
			delete(s.attempts, old)
			break
		}
	}
	for len(times) > 0 && !times[0].After(cutoff) {
		times = times[1:]
	}
	if len(times) >= 10 {
		return true
	}
	s.attempts[key] = append(times, now)
	return false
}
func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	// Only a high-entropy host-issued reset can bypass the normal setup budget.
	token, reset := strings.CutPrefix(in.Token, resetPrefix)
	if !reset && s.limited(r) {
		fail(w, 429, errors.New("too many attempts, retry in 15 minutes"))
		return
	}
	if reset && !validBrowserNonce(token) {
		fail(w, 401, errors.New("invalid or expired owner link"))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	mode, kind := "claim", "setup"
	if reset {
		mode, kind = "reset", "owner-reset"
	} else if _, err := s.factors(); !errors.Is(err, sql.ErrNoRows) {
		fail(w, 409, errors.New("owner already configured"))
		return
	}
	cred, ok := s.credential(token, kind, "")
	if !ok {
		fail(w, 401, errors.New("invalid or expired owner link"))
		return
	}
	var current string
	switch err := s.Engine.Store.Get("settings", "password", &current); {
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		fail(w, 500, errors.New("could not load owner settings"))
		return
	case reset || errors.Is(err, sql.ErrNoRows):
		if !validNewPassword(in.Password) {
			fail(w, 400, errors.New("use at least 12 characters and at most 72 UTF-8 bytes"))
			return
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcrypt.DefaultCost)
		if err != nil {
			fail(w, 500, err)
			return
		}
		current = string(hash)
	default:
		if len(in.Password) > 72 || bcrypt.CompareHashAndPassword([]byte(current), []byte(in.Password)) != nil {
			fail(w, 401, errors.New("incorrect owner password"))
			return
		}
	}
	s.beginFactorFlow(w, r, factorFlow{mode: mode, passwordHash: current, claim: cred}, ownerFactors{})
}

func validNewPassword(password string) bool {
	return len(password) <= 72 && utf8.RuneCountInString(password) >= 12
}

func (s *Server) passwordMatches(password string, hash *string) bool {
	return len(password) <= 72 && s.Engine.Store.Get("settings", "password", hash) == nil && bcrypt.CompareHashAndPassword([]byte(*hash), []byte(password)) == nil
}

// Cap password verification across source IPs. A separate, slower slot lets
// a previously throttled source retry without waiting the full fifteen minutes.
func (s *Server) allowPasswordCheck(r *http.Request) bool {
	throttled := s.limited(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for len(s.loginBudget) > 0 && !s.loginBudget[0].After(now.Add(-time.Minute)) {
		s.loginBudget = s.loginBudget[1:]
	}
	if throttled || len(s.loginBudget) >= 30 {
		if now.Before(s.nextSlowLogin) {
			// A returning owner's browser has one independent slot even when
			// distributed requests consume the public password-check budget.
			marker, err := r.Cookie(s.sessionCookieName() + "_retry")
			if err != nil || now.Before(s.nextOwnerRetry) || !validBrowserNonce(marker.Value) {
				return false
			}
			if _, ok := s.credential(marker.Value, "login_retry", ""); !ok {
				return false
			}
			s.nextOwnerRetry = now.Add(10 * time.Second)
			return true
		}
		s.nextSlowLogin = now.Add(10 * time.Second)
		return true
	}
	s.loginBudget = append(s.loginBudget, now)
	return true
}
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !s.allowPasswordCheck(r) {
		w.Header().Set("Retry-After", "10")
		fail(w, 429, errors.New("too many password checks; retry shortly"))
		return
	}
	var hash string
	if !s.passwordMatches(in.Password, &hash) {
		fail(w, 401, errors.New("invalid credentials"))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var current string
	if s.Engine.Store.Get("settings", "password", &current) != nil || current != hash {
		fail(w, 401, errors.New("credentials changed; sign in again"))
		return
	}
	owner, err := s.factors()
	if err != nil {
		fail(w, 409, errors.New("use the host claim link to enroll your first second factor"))
		return
	}
	s.beginFactorFlow(w, r, factorFlow{mode: "login", passwordHash: hash}, owner)
}

const retryCookieTTL = 30 * 24 * time.Hour

func newRetryMarker() (string, Credential) {
	return newCredential("login_retry", "browser retry", "", retryCookieTTL, "")
}

func (s *Server) ensureRetryCookie(w http.ResponseWriter, r *http.Request) {
	name := s.sessionCookieName() + "_retry"
	if cookie, err := r.Cookie(name); err == nil {
		if _, ok := s.credential(cookie.Value, "login_retry", ""); ok {
			return
		}
	}
	raw, marker := newRetryMarker()
	if err := s.Engine.Store.Put("credential", marker.ID, marker); err == nil {
		s.setCookie(w, name, raw, int(retryCookieTTL/time.Second))
	}
}
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.requireOwner(w, r) {
		return
	}
	var sessionHash string
	if cookie, err := r.Cookie(s.sessionCookieName()); err == nil {
		sessionHash = digest(cookie.Value)
	}
	if err := s.Engine.Store.logoutBrowser(sessionHash); err != nil {
		fail(w, 500, err)
		return
	}
	s.Engine.apps.retirePrivate()
	s.setCookie(w, s.sessionCookieName(), "", -1)
	if s.devSession != "" {
		setDevCookie(w, "", -1)
	}
	respond(w, 200, map[string]bool{"ok": true})
}

// Password changes and global sign-out invalidate issued web/API credentials
// and unclaimed device approvals in the same transaction. Authorized SSH keys
// are managed separately by the fleet owner.
func (s *Server) accountSecurity(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	var in struct {
		Password    string `json:"current_password"`
		NewPassword string `json:"new_password"`
	}
	if !decode(w, r, &in) {
		return
	}
	change := r.URL.Path == "/api/v1/password"
	if change && !validNewPassword(in.NewPassword) {
		fail(w, 400, errors.New("use at least 12 characters and at most 72 UTF-8 bytes"))
		return
	}
	if !s.allowPasswordCheck(r) {
		w.Header().Set("Retry-After", "10")
		fail(w, 429, errors.New("too many password checks; retry shortly"))
		return
	}
	var hash string
	if !s.passwordMatches(in.Password, &hash) {
		fail(w, 403, errors.New("current password is incorrect"))
		return
	}
	newHash := ""
	if change {
		b, err := bcrypt.GenerateFromPassword([]byte(in.NewPassword), bcrypt.DefaultCost)
		if err != nil {
			fail(w, 500, err)
			return
		}
		newHash = string(b)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.requireOwner(w, r) {
		return
	}
	raw, marker := newRetryMarker()
	if err := s.Engine.Store.resetSessions(hash, newHash, marker); err != nil {
		fail(w, 409, err)
		return
	}
	s.endOwnerSessions(w, raw)
	respond(w, 200, map[string]bool{"ok": true})
}

func (s *Server) endOwnerSessions(w http.ResponseWriter, raw string) {
	clear(s.flows)
	for _, req := range s.management {
		if req.Status == "pending" {
			close(req.done)
		}
	}
	clear(s.management)
	s.disconnectManagement("")
	// Only the freshly verified browser owns a retry slot after the reset.
	s.nextOwnerRetry = time.Time{}
	s.setCookie(w, s.sessionCookieName()+"_retry", raw, int(retryCookieTTL/time.Second))
	s.Engine.apps.retirePrivate()
	s.setCookie(w, s.sessionCookieName(), "", -1)
	if s.devSession != "" {
		setDevCookie(w, "", -1)
	}
}
func (s *Server) host(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	c, err := s.Engine.Capacity(ctx)
	if err != nil {
		fail(w, 503, err)
		return
	}
	s.Engine.mu.Lock()
	health := s.Engine.health
	s.Engine.mu.Unlock()
	var dns any
	s.Engine.Store.Get("settings", "dns_status", &dns)
	definition := s.Engine.definition
	respond(w, 200, map[string]any{
		"management_ssh":         s.Engine.Config.ManagementSSH,
		"management_fingerprint": s.managementFingerprint,
		"management_error":       s.managementError,
		"ssh_mode":               s.Engine.Config.mode(), "provider": s.Engine.Config.providerName(),
		"credential_egress": builtinEgress(s.Engine.Config.providerName()),
		"provider_label":    definition.Label, "provider_docs": definition.DocsURL,
		"resize_mode": definition.Resize, "version": Version, "build_id": BuildID,
		"dns": dns, "domain": s.Engine.Config.Domain, "public_ip": s.Engine.Config.PublicIP,
		"demo": s.Engine.Config.Demo, "local_development": s.Engine.Config.localFirecracker(),
		"capacity": c, "error": health, "dashboard_url": s.Engine.Config.Dashboard(),
	})
}
func (s *Server) vms(w http.ResponseWriter, r *http.Request) {
	v, err := s.Engine.VMs()
	if err != nil {
		fail(w, 500, err)
		return
	}
	for i := range v {
		s.Engine.Config.endpoints(&v[i])
		s.Engine.accessStatus(&v[i])
	}
	respond(w, 200, v)
}
func (s *Server) vm(w http.ResponseWriter, r *http.Request) {
	var v VM
	if err := s.Engine.Store.Get("vm", r.PathValue("name"), &v); err != nil {
		fail(w, 404, errors.New("VM not found"))
		return
	}
	s.Engine.Config.endpoints(&v)
	s.Engine.accessStatus(&v)
	respond(w, 200, v)
}
func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name      string    `json:"name"`
		Resources Resources `json:"resources"`
		PublicKey string    `json:"public_key"`
	}
	if !decode(w, r, &in) {
		return
	}
	s.submit(w, r, "create", in.Name, VM{Resources: in.Resources, PublicKey: in.PublicKey})
}
func (s *Server) action(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Resources  Resources `json:"resources"`
		Port       int       `json:"http_port"`
		Visibility string    `json:"visibility"`
	}
	if !decode(w, r, &in) {
		return
	}
	s.submit(w, r, r.PathValue("action"), r.PathValue("name"), VM{ID: r.Header.Get("If-Match"), Resources: in.Resources, Port: in.Port, Visibility: in.Visibility})
}
func (s *Server) submit(w http.ResponseWriter, r *http.Request, action, name string, in VM) {
	op, err := s.Engine.Submit(r.Context(), action, name, in)
	if err != nil {
		fail(w, 409, err)
		return
	}
	if op.Warm && r.Header.Get("Prefer") == "wait=1" {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		op = s.Engine.waitOperation(ctx, op)
	}
	respond(w, 202, op)
}
func (s *Server) operations(w http.ResponseWriter, r *http.Request) {
	v, err := records[Operation](s.Engine.Store, "operation")
	if err != nil {
		fail(w, 500, err)
		return
	}
	respond(w, 200, v)
}
func (s *Server) operation(w http.ResponseWriter, r *http.Request) {
	var o Operation
	if s.Engine.Store.Get("operation", r.PathValue("id"), &o) != nil {
		fail(w, 404, errors.New("operation not found"))
		return
	}
	respond(w, 200, o)
}
func (s *Server) keys(w http.ResponseWriter, r *http.Request) {
	v, err := records[Key](s.Engine.Store, "key")
	if err != nil {
		fail(w, 500, err)
		return
	}
	respond(w, 200, v)
}
func (s *Server) addKey(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.requireOwner(w, r) {
		return
	}
	var k Key
	if !decode(w, r, &k) {
		return
	}
	k, err := s.Engine.AddKey(k)
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, 201, k)
}
func (s *Server) deleteKey(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.requireOwner(w, r) {
		return
	}
	if err := s.Engine.DeleteKey(r.PathValue("id")); err != nil {
		fail(w, 500, err)
		return
	}
	respond(w, 200, map[string]bool{"ok": true})
}
func (s *Server) tokens(w http.ResponseWriter, r *http.Request) {
	creds, err := records[Credential](s.Engine.Store, "credential")
	if err != nil {
		fail(w, 500, err)
		return
	}
	out := []Credential{}
	for _, c := range creds {
		if c.Kind == "token" || c.Kind == managementKind {
			c.Hash = ""
			out = append(out, c)
		}
	}
	respond(w, 200, out)
}
func (s *Server) addToken(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.requireOwner(w, r) {
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &in) {
		return
	}
	raw, c, err := s.issue("token", in.Name, "", 365*24*time.Hour)
	if err != nil {
		fail(w, 500, err)
		return
	}
	respond(w, 201, map[string]string{"id": c.ID, "token": raw})
}
func (s *Server) deleteToken(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.requireOwner(w, r) {
		return
	}
	var c Credential
	if s.Engine.Store.Get("credential", r.PathValue("id"), &c) != nil || (c.Kind != "token" && c.Kind != managementKind) {
		fail(w, 404, errors.New("token not found"))
		return
	}
	if err := s.Engine.Store.Delete("credential", c.ID); err != nil {
		fail(w, 500, err)
		return
	}
	if c.Kind == managementKind {
		s.disconnectManagement(c.ID)
	}
	respond(w, 200, map[string]bool{"ok": true})
}

// Resolve the authority against the configured suffix (including the demo port)
// before issuing an app ticket or accepting a guest request.
func (s *Server) appForHost(host string) (VM, bool) {
	name, _, _ := strings.Cut(host, ".")
	var v VM
	if !validName(name) || s.Engine.Config.appURL(name).Host != host {
		return v, false
	}
	err := s.Engine.Store.Get("vm", name, &v)
	return v, err == nil && v.ID != "" && v.Desired != "deleted" && v.Visibility != "disabled"
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	if !privateAppOriginAllowed(r, s.Engine.Config.Dashboard()) {
		fail(w, 403, errors.New("open the app in a browser tab"))
		return
	}
	host := r.URL.Query().Get("host")
	v, ok := s.appForHost(host)
	if !ok {
		fail(w, 400, errors.New("invalid app destination"))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ownerSession(r) {
		http.Redirect(w, r, "/?return_to="+url.QueryEscape(host), http.StatusSeeOther)
		return
	}
	challenge := r.URL.Query().Get("challenge")
	if v.Visibility != "private" || !validBrowserNonce(challenge) {
		// After an owner login, start a fresh handoff on the validated app host.
		http.Redirect(w, r, s.Engine.Config.appURL(v.Name).String(), http.StatusSeeOther)
		return
	}
	raw, _, err := s.issue("ticket", "login", host+"/"+v.ID+"/"+challenge, time.Minute)
	if err != nil {
		fail(w, 500, err)
		return
	}
	app := s.Engine.Config.appURL(v.Name).String()
	nonce := randomToken()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; connect-src "+app+"; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	_ = appHandoffPage.Execute(w, struct{ Nonce, App, Ticket string }{nonce, app, raw})
}
func (s *Server) guest(w http.ResponseWriter, r *http.Request) {
	c := s.Engine.Config
	host := r.Host
	if r.URL.Path == "/_one/callback" {
		s.redeemAppTicket(w, r)
		return
	}
	v, r, release := s.beginAppRequest(w, r)
	if release == nil {
		return
	}
	defer release()
	if c.Demo {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if err := renderWelcome(w, v, true); err != nil {
			log.Printf("render demo app: %v", err)
		}
		return
	}
	target := &url.URL{Scheme: "http", Host: net.JoinHostPort(v.IP, fmt.Sprint(v.Port))}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = s.Engine.appTransport(v)
	proxy.ModifyResponse = func(res *http.Response) error {
		if v.Visibility != "public" {
			res.Header.Del("Cache-Control")
		}
		cookies := res.Header.Values("Set-Cookie")
		res.Header.Del("Set-Cookie")
		for _, raw := range cookies {
			name, _, _ := strings.Cut(raw, "=")
			if !gatewayCookie(strings.TrimSpace(name)) {
				res.Header.Add("Set-Cookie", raw)
			}
		}
		return nil
	}
	original := proxy.Director
	proxy.Director = func(req *http.Request) {
		original(req)
		req.Header.Del("X-One-Client-IP")
		req.Header.Del("X-Forwarded-For")
		req.Header.Set("X-Forwarded-Proto", c.appURL(v.Name).Scheme)
		req.Header.Set("X-Forwarded-Host", host)
		cookies := req.Cookies()
		req.Header.Del("Cookie")
		for _, cookie := range cookies {
			if !gatewayCookie(cookie.Name) {
				req.AddCookie(cookie)
			}
		}
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		fail(w, 502, errors.New("app unavailable; verify its port and listen address (0.0.0.0)"))
	}
	proxy.ServeHTTP(w, r)
}

// TLS on-demand permission endpoint runs on a separate loopback listener.
func (s *Server) TLSAllowed(w http.ResponseWriter, r *http.Request) {
	host := r.URL.Query().Get("domain")
	if host == s.Engine.Config.dashboardName() {
		w.WriteHeader(200)
		return
	}
	name := strings.TrimSuffix(host, "."+s.Engine.Config.Domain)
	var v VM
	if validName(name) && name+"."+s.Engine.Config.Domain == host && s.Engine.Store.Get("vm", name, &v) == nil && v.Visibility != "disabled" {
		w.WriteHeader(200)
		return
	}
	w.WriteHeader(403)
}
func (s *Server) Bootstrap() (string, string, error) {
	return s.bootstrap("")
}
func (s *Server) bootstrap(keyID string) (string, string, error) {
	setup, err := s.Engine.Store.issueClaim()
	if err != nil {
		return "", "", err
	}
	token, cred := newCredential("token", "installation CLI", "", 365*24*time.Hour, keyID)
	cred.Device = keyID != ""
	err = s.Engine.Store.Put("credential", cred.ID, cred)
	return setup, token, err
}
func Serve(ctx context.Context, c Config) error {
	if err := validateManagement(c.ManagementSSH); err != nil {
		return err
	}
	if c.ManagementSSH != "" && (c.Demo || c.DevLogin || c.DevUI != "") && !strings.HasPrefix(c.ManagementSSH, "127.") {
		return errors.New("development SSH management must use loopback")
	}
	if c.DevLogin && c.DevUI == "" {
		return errors.New("--dev-login requires --dev-ui on the local development server")
	}
	if c.DevUI != "" {
		if _, err := developmentTarget(c); err != nil {
			return err
		}
	}
	ctx, cancelServe := context.WithCancel(ctx)
	defer cancelServe()
	listener, err := net.Listen("tcp", c.Listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	release, err := holdController(ctx, c.DataDir)
	if err != nil {
		return err
	}
	defer release()
	engine, err := openEngine(c)
	if err != nil {
		return err
	}
	store := engine.Store
	defer store.Close()
	c = engine.Config
	var tlsListener net.Listener
	if !c.localGateway() && c.Provider != "vz" {
		tlsListener, err = net.Listen("tcp", "127.0.0.1:7081")
		if err != nil {
			return err
		}
		defer tlsListener.Close()
	}
	s := NewServer(engine)
	if c.Demo {
		if _, err := s.factors(); errors.Is(err, sql.ErrNoRows) {
			setup, token, err := s.Bootstrap()
			if err != nil {
				return err
			}
			fmt.Printf("Owner claim URL: %s\nCLI token: %s\n", claimURL(c.browserDashboard(), setup), token)
		}
	}
	if c.DevUI == "" {
		if _, err = os.Stat(c.Assets); err != nil {
			return fmt.Errorf("build dashboard first: %w", err)
		}
		if _, err = fs.Stat(os.DirFS(c.Assets), "index.html"); err != nil {
			return fmt.Errorf("dashboard index missing: %w", err)
		}
		s.staticHashes, err = staticScriptHashes(c.Assets)
		if err != nil {
			return fmt.Errorf("loading dashboard script policies: %w", err)
		}
	}

	engine.recover(ctx)
	var workers sync.WaitGroup
	workers.Add(1)
	go func() { defer workers.Done(); engine.run(ctx) }()
	defer func() { cancelServe(); workers.Wait() }()
	if c.ManagementSSH != "" {
		signer, err := managementSigner(c.DataDir)
		if err != nil {
			return err
		}
		l, err := net.Listen("tcp4", c.ManagementSSH)
		if err != nil {
			log.Printf("management SSH unavailable: %v", err)
			s.managementError = "SSH management unavailable. Check the configured address and port, then restart the controller."
		} else {
			s.managementFingerprint = ssh.FingerprintSHA256(signer.PublicKey())
			log.Printf("SSH management at %s (host key %s)", l.Addr(), s.managementFingerprint)
			workers.Go(func() { s.serveManagement(ctx, l, signer) })
		}
	}
	if c.tunnels() {
		l, err := listenSSH(controlSocket)
		if err != nil {
			return err
		}
		workers.Add(1)
		go func() { defer workers.Done(); s.broker(ctx, l) }()
	}
	if builtinEgress(c.providerName()) {
		workers.Add(1)
		go func() { defer workers.Done(); runEgress(ctx, engine, s.egressWake) }()
	}
	if c.DNSFile != "" && !c.Demo {
		workers.Add(1)
		go func() {
			defer workers.Done()
			ticker := time.NewTicker(5 * time.Minute)
			defer ticker.Stop()
			for {
				engine.reconcileDNS(ctx)
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
	}
	baseContext := func(net.Listener) context.Context { return ctx }
	server := &http.Server{Addr: c.Listen, Handler: s, BaseContext: baseContext, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 90 * time.Second}
	var tlsCheck *http.Server
	if tlsListener != nil {
		tlsCheck = &http.Server{Handler: http.HandlerFunc(s.TLSAllowed), BaseContext: baseContext, ReadHeaderTimeout: 5 * time.Second}
		go func() {
			if err := tlsCheck.Serve(tlsListener); err != nil && err != http.ErrServerClosed {
				log.Print(err)
			}
		}()
	}
	httpDone := make(chan struct{})
	go func() {
		defer close(httpDone)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, srv := range []*http.Server{server, tlsCheck} {
			if srv != nil && srv.Shutdown(shutdown) != nil {
				srv.Close()
			}
		}
	}()
	defer func() { cancelServe(); <-httpDone }()
	fmt.Printf("One dashboard: %s\n", c.Dashboard())
	err = server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
func SaveConfig(path string, c Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0600)
}

func (s *Server) sessionCookieName() string {
	if s.Engine.Config.localGateway() {
		return "one_session"
	}
	return "__Host-one_session"
}
func (s *Server) appCookieName() string {
	if s.Engine.Config.localGateway() {
		return "one_app"
	}
	return "__Host-one_app"
}

// Development uses the same public origin, cookies and API origin checks as the
// backend. Only non-API traffic (including websocket upgrades) reaches Next.js.
func developmentTarget(c Config) (*url.URL, error) {
	host, _, err := net.SplitHostPort(c.Listen)
	if !c.localGateway() || err != nil || host != "127.0.0.1" {
		return nil, errors.New("--dev-ui requires a loopback demo or localhost Firecracker backend")
	}
	target, err := url.Parse(c.DevUI)
	if err != nil {
		return nil, err
	}
	if target.Scheme != "http" || target.Hostname() != "127.0.0.1" || target.Port() == "" || target.User != nil || target.RawQuery != "" || target.Fragment != "" || (target.Path != "" && target.Path != "/") {
		return nil, errors.New("--dev-ui must be an HTTP URL on 127.0.0.1 with an explicit port")
	}
	if target.Host == c.Listen {
		return nil, errors.New("development frontend and backend must use different ports")
	}
	return target, nil
}
func developmentProxy(c Config) http.Handler {
	target, err := developmentTarget(c)
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fail(w, 500, err) })
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		fail(w, 502, errors.New("Next.js development server unavailable; run make dev"))
	}
	return proxy
}
