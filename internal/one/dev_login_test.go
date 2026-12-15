package one

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLocalDevelopmentLogin(t *testing.T) {
	e, _, _ := fixture(t)
	ui := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ui.Close()
	e.Config.DevUI, e.Config.DevLogin = ui.URL, true
	s := NewServer(e)
	request := func(method, path string) *http.Request {
		r := httptest.NewRequest(method, e.Config.browserDashboard()+path, nil)
		r.RemoteAddr = "127.0.0.1:5000"
		return r
	}
	serve := func(s *Server, r *http.Request) *http.Response {
		t.Helper()
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w.Result()
	}
	open := request("GET", "/")
	open.Header.Set("Sec-Fetch-Mode", "navigate")
	open.Header.Set("Sec-Fetch-Dest", "document")
	res := serve(s, open)
	cookies := res.Cookies()
	if res.StatusCode != 200 || len(cookies) != 1 || cookies[0].Name != devCookieName || !cookies[0].HttpOnly || cookies[0].Path != "/api/v1/" {
		t.Fatal("dashboard navigation did not establish a scoped dev cookie")
	}
	for _, path := range []string{"/machines/?machine=atlas", "/machines/atlas-1/", "/machines/atlas-1", "/machines/atlas-1/extra/", "/network/", "/activity/", "/settings/", "/device/?code=ABCD-1234", "/design/", "/missing/", "/api/v1/vms"} {
		nav := request("GET", path)
		nav.Header = open.Header.Clone()
		got := len(serve(s, nav).Cookies()) != 0
		want := path != "/machines/atlas-1/extra/" && path != "/design/" && path != "/missing/" && path != "/api/v1/vms"
		if got != want {
			t.Errorf("dev login on %s = %v, want %v", path, got, want)
		}
	}
	fleet := request("GET", "/api/v1/vms")
	if serve(s, fleet).StatusCode != 401 {
		t.Fatal("anonymous API access")
	}
	fleet.AddCookie(cookies[0])
	if serve(s, fleet).StatusCode != 200 || !s.ownerSession(fleet) {
		t.Fatal("development browser could not use the owner session")
	}
	if serve(NewServer(e), fleet).StatusCode != 401 {
		t.Fatal("development cookie survived a restart")
	}
	logout := request("POST", "/api/v1/logout")
	logout.AddCookie(cookies[0])
	if serve(s, logout).StatusCode != 403 {
		t.Fatal("development cookie skipped the origin check")
	}
	logout.Header.Set("Origin", e.Config.browserDashboard())
	res = serve(s, logout)
	cleared := false
	for _, c := range res.Cookies() {
		if c.Name == devCookieName && c.MaxAge < 0 && c.Path == cookies[0].Path {
			cleared = true
		}
	}
	if res.StatusCode != 200 || !cleared {
		t.Fatal("sign-out did not clear the development cookie")
	}
	// A first visit to a private guest resumes the existing validated handoff.
	open.URL.RawQuery = "return_to=alpha.localhost%3A7080"
	res = serve(s, open)
	if res.StatusCode != 303 || !strings.HasPrefix(res.Header.Get("Location"), "/api/v1/authorize?host=") {
		t.Fatal("private app handoff did not resume")
	}
	open.URL.RawQuery = ""
	open.Header.Set("X-Forwarded-For", "192.0.2.5")
	fleet.Header.Set("X-Forwarded-For", "192.0.2.5")
	if len(serve(s, open).Cookies()) != 0 || serve(s, fleet).StatusCode != 401 {
		t.Fatal("proxied request used development login")
	}
	fleet.Header.Del("X-Forwarded-For")
	fleet.RemoteAddr = "192.0.2.5:5000"
	if serve(s, fleet).StatusCode != 401 {
		t.Fatal("non-loopback request used development login")
	}
	e.Config.Demo, e.Config.Provider, e.Config.Domain = false, "firecracker", "localhost"
	if NewServer(e).devSession == "" || e.Config.Dashboard() != "http://127.0.0.1:7080" || e.Config.appURL("alpha").String() != "http://alpha.localhost:7080" {
		t.Fatal("loopback Firecracker development gateway unavailable")
	}
	for _, cfg := range []Config{
		{Demo: true, DevUI: ui.URL, Listen: e.Config.Listen},
		{Demo: true, DevLogin: true, Listen: e.Config.Listen},
		{DevUI: ui.URL, DevLogin: true, Listen: e.Config.Listen},
		{Provider: "firecracker", Domain: "example.com", DevUI: ui.URL, DevLogin: true, Listen: e.Config.Listen},
		{Provider: "firecracker", Domain: "localhost", DevUI: "http://192.0.2.1:3001", DevLogin: true, Listen: e.Config.Listen},
		{Provider: "firecracker", Domain: "localhost", DevUI: ui.URL, DevLogin: true, Listen: "0.0.0.0:7080"},
		{Demo: true, DevUI: ui.URL, DevLogin: true, Listen: "0.0.0.0:7080"},
	} {
		e.Config = cfg
		if NewServer(e).devSession != "" {
			t.Fatal("created a dev session outside the local development configuration")
		}
	}
}
