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

	"golang.org/x/crypto/bcrypt"
)

type Server struct {
	Engine     *Engine
	mux        *http.ServeMux
	egressWake chan struct{}
	devSession string // scoped to the lifetime of this preview process
	mu         sync.Mutex
	attempts   map[string][]time.Time
	nextSweep  time.Time
}

func NewServer(e *Engine) *Server {
	s := &Server{Engine: e, egressWake: make(chan struct{}, 1), attempts: map[string][]time.Time{}}
	if e.Config.DevLogin {
		if _, err := developmentTarget(e.Config); err == nil {
			s.devSession = randomToken()
		}
	}
	m := http.NewServeMux()
	s.mux = m
	m.HandleFunc("POST /api/v1/device/start", s.deviceStart)
	m.HandleFunc("POST /api/v1/device/poll", s.devicePoll)
	m.HandleFunc("GET /api/v1/device/request", s.deviceInfo)
	m.HandleFunc("POST /api/v1/device/approve", s.deviceApprove)
	m.HandleFunc("GET /api/v1/session", s.session)
	m.HandleFunc("POST /api/v1/setup", s.setup)
	m.HandleFunc("POST /api/v1/login", s.login)
	m.HandleFunc("POST /api/v1/logout", s.logout)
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
	raw := randomToken()
	c := Credential{ID: id("cred"), Name: name, Kind: kind, Hash: digest(raw), Host: host, Expires: time.Now().Add(ttl), Created: time.Now().UTC()}
	e := s.Engine.Store.Put("credential", c.ID, c)
	return raw, c, e
}
func (s *Server) setCookie(w http.ResponseWriter, name, value string, max int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", Secure: !s.Engine.Config.localGateway(), HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: max})
}
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	c := s.Engine.Config
	expected := "one." + c.Domain
	if c.localGateway() {
		expected = c.Listen
	}
	if r.Host != expected {
		s.guest(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; form-action 'self'; base-uri 'self'")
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
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline' 'unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self' ws://"+c.Listen+"; frame-ancestors 'none'; form-action 'self'; base-uri 'self'")
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		// Bearer clients are exempt from browser-origin checks; cookie clients are not.
		if r.Method != "GET" && r.Method != "HEAD" && !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			if r.Header.Get("Origin") != c.Dashboard() && !(deviceTransport(r.URL.Path) && r.Header.Get("Origin") == "" && r.Header.Get("Sec-Fetch-Site") == "") {
				fail(w, 403, errors.New("invalid request origin"))
				return
			}
		}
		public := deviceTransport(r.URL.Path) || r.URL.Path == "/api/v1/session" || r.URL.Path == "/api/v1/setup" || r.URL.Path == "/api/v1/login" || r.URL.Path == "/api/v1/authorize"
		if !public && !s.admin(r) {
			fail(w, 401, errors.New("authentication required"))
			return
		}
	}
	s.mux.ServeHTTP(w, r)
}
func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	var password string
	err := s.Engine.Store.Get("settings", "password", &password)
	respond(w, 200, map[string]any{"authenticated": s.admin(r), "needs_setup": errors.Is(err, sql.ErrNoRows) && !s.devOwner(r), "demo": s.Engine.Config.Demo})
}
func (s *Server) limited(r *http.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	now := time.Now()
	if net.ParseIP(host).IsLoopback() && !s.Engine.Config.localGateway() {
		// The installed Caddy overwrites this field with its direct peer address.
		if client := net.ParseIP(r.Header.Get("X-One-Client-IP")); client != nil {
			host = client.String()
		}
	}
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
		return true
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
	if s.limited(r) {
		fail(w, 429, errors.New("too many attempts; retry in 15 minutes"))
		return
	}
	var in struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var current string
	if err := s.Engine.Store.Get("settings", "password", &current); !errors.Is(err, sql.ErrNoRows) {
		fail(w, 409, errors.New("administrator already configured"))
		return
	}
	cred, ok := s.credential(in.Token, "setup", "")
	if !ok {
		fail(w, 401, errors.New("invalid or expired setup credential"))
		return
	}
	if len(in.Password) < 12 || len(in.Password) > 72 {
		fail(w, 400, errors.New("password must contain 12–72 bytes"))
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcrypt.DefaultCost)
	if err == nil {
		err = s.Engine.Store.Put("settings", "password", string(hash))
	}
	if err != nil {
		fail(w, 500, err)
		return
	}
	s.Engine.Store.Delete("credential", cred.ID)
	s.startSession(w)
}
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if s.limited(r) {
		fail(w, 429, errors.New("too many attempts; retry in 15 minutes"))
		return
	}
	var in struct {
		Password string `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	var hash string
	if s.Engine.Store.Get("settings", "password", &hash) != nil || bcrypt.CompareHashAndPassword([]byte(hash), []byte(in.Password)) != nil {
		fail(w, 401, errors.New("invalid credentials"))
		return
	}
	s.startSession(w)
}
func (s *Server) startSession(w http.ResponseWriter) {
	raw, _, err := s.issue("session", "browser", "", 24*time.Hour)
	if err != nil {
		fail(w, 500, err)
		return
	}
	s.setCookie(w, s.sessionCookieName(), raw, 86400)
	respond(w, 200, map[string]bool{"ok": true})
}
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, e := r.Cookie(s.sessionCookieName()); e == nil {
		if cred, ok := s.credential(c.Value, "session", ""); ok {
			s.Engine.Store.Delete("credential", cred.ID)
		}
	}
	creds, err := records[Credential](s.Engine.Store, "credential")
	if err != nil {
		fail(w, 500, err)
		return
	}
	for _, c := range creds {
		if c.Kind == "app" || c.Kind == "ticket" {
			if err = s.Engine.Store.Delete("credential", c.ID); err != nil {
				fail(w, 500, err)
				return
			}
		}
	}
	s.setCookie(w, s.sessionCookieName(), "", -1)
	if s.devSession != "" {
		setDevCookie(w, "", -1)
	}
	respond(w, 200, map[string]bool{"ok": true})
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
	respond(w, 200, map[string]any{"provider": s.Engine.Config.providerName(), "credential_egress": builtinEgress(s.Engine.Config.providerName()), "provider_label": definition.Label, "provider_docs": definition.DocsURL, "resize_mode": definition.Resize, "version": Version, "build_id": BuildID, "dns": dns, "domain": s.Engine.Config.Domain, "public_ip": s.Engine.Config.PublicIP, "demo": s.Engine.Config.Demo, "local_development": s.Engine.Config.localFirecracker(), "capacity": c, "error": health, "dashboard_url": s.Engine.Config.Dashboard()})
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
		if c.Kind == "token" {
			c.Hash = ""
			out = append(out, c)
		}
	}
	respond(w, 200, out)
}
func (s *Server) addToken(w http.ResponseWriter, r *http.Request) {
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
	var c Credential
	if s.Engine.Store.Get("credential", r.PathValue("id"), &c) != nil || c.Kind != "token" {
		fail(w, 404, errors.New("token not found"))
		return
	}
	if err := s.Engine.Store.Delete("credential", c.ID); err != nil {
		fail(w, 500, err)
		return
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
	return v, err == nil && v.ID != "" && v.Visibility != "disabled"
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	host := r.URL.Query().Get("host")
	v, ok := s.appForHost(host)
	if !ok {
		fail(w, 400, errors.New("invalid app destination"))
		return
	}
	if !s.admin(r) {
		http.Redirect(w, r, "/?return_to="+url.QueryEscape(host), http.StatusSeeOther)
		return
	}
	raw, _, err := s.issue("ticket", "login", host+"/"+v.ID, time.Minute)
	if err != nil {
		fail(w, 500, err)
		return
	}
	target := s.Engine.Config.appURL(v.Name)
	target.Path = "/_one/callback"
	target.RawQuery = "ticket=" + raw
	http.Redirect(w, r, target.String(), http.StatusSeeOther)
}
func (s *Server) guest(w http.ResponseWriter, r *http.Request) {
	c := s.Engine.Config
	host := r.Host
	v, ok := s.appForHost(host)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.URL.Path == "/_one/callback" {
		w.Header().Set("Cache-Control", "no-store")
		s.mu.Lock()
		defer s.mu.Unlock()
		ticket, ok := s.credential(r.URL.Query().Get("ticket"), "ticket", host+"/"+v.ID)
		if !ok {
			fail(w, 401, errors.New("invalid or expired login ticket"))
			return
		}
		if err := s.Engine.Store.Delete("credential", ticket.ID); err != nil {
			fail(w, 500, err)
			return
		}
		raw, _, err := s.issue("app", "app session", host+"/"+v.ID, 24*time.Hour)
		if err != nil {
			fail(w, 500, err)
			return
		}
		s.setCookie(w, s.appCookieName(), raw, 86400)
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if v.Visibility != "public" {
		w.Header().Set("Cache-Control", "private, no-store")
		cookie, err := r.Cookie(s.appCookieName())
		ok := false
		if err == nil {
			_, ok = s.credential(cookie.Value, "app", host+"/"+v.ID)
		}
		if !ok {
			http.Redirect(w, r, c.Dashboard()+"/api/v1/authorize?host="+url.QueryEscape(host), http.StatusSeeOther)
			return
		}
	}
	if v.State != "running" {
		fail(w, 503, errors.New("VM is not running"))
		return
	}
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
	proxy.Transport = guestTransport
	if v.Visibility != "public" {
		proxy.ModifyResponse = func(res *http.Response) error {
			// Keep private guest content out of shared caches.
			res.Header.Del("Cache-Control")
			return nil // ServeHTTP already set private, no-store on the writer.
		}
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
			if cookie.Name != devCookieName && cookie.Name != "one_session" && cookie.Name != "one_app" && cookie.Name != "__Host-one_session" && cookie.Name != "__Host-one_app" {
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
	if host == "one."+s.Engine.Config.Domain {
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
	var password string
	setup := ""
	if err := s.Engine.Store.Get("settings", "password", &password); errors.Is(err, sql.ErrNoRows) {
		var e error
		setup, _, e = s.issue("setup", "initial setup", "", 24*time.Hour)
		if e != nil {
			return "", "", e
		}
	}
	token, _, err := s.issue("token", "installation CLI", "", 365*24*time.Hour)
	return setup, token, err
}
func Serve(ctx context.Context, c Config) error {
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
	if !c.localGateway() {
		tlsListener, err = net.Listen("tcp", "127.0.0.1:7081")
		if err != nil {
			return err
		}
		defer tlsListener.Close()
	}
	s := NewServer(engine)
	if c.Demo {
		var hash string
		if errors.Is(store.Get("settings", "password", &hash), sql.ErrNoRows) {
			setup, token, err := s.Bootstrap()
			if err != nil {
				return err
			}
			fmt.Printf("Setup credential: %s\nCLI token: %s\n", setup, token)
		}
	}
	if c.DevUI == "" {
		if _, err = os.Stat(c.Assets); err != nil {
			return fmt.Errorf("build dashboard first: %w", err)
		}
		if _, err = fs.Stat(os.DirFS(c.Assets), "index.html"); err != nil {
			return fmt.Errorf("dashboard index missing: %w", err)
		}
	}

	engine.recover(ctx)
	var workers sync.WaitGroup
	workers.Add(1)
	go func() { defer workers.Done(); engine.run(ctx) }()
	defer func() { cancelServe(); workers.Wait() }()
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
