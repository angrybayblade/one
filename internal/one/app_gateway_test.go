package one

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

func TestPrivateAppBrowserPolicy(t *testing.T) {
	const app = "https://alpha.example.com"
	for _, tc := range []struct {
		name, method, origin, site, mode, dest, upgrade string
		allow                                           bool
	}{
		{"same-origin submit", "POST", app, "same-origin", "cors", "empty", "", true},
		{"same-origin asset", "GET", "", "same-origin", "no-cors", "image", "", true},
		{"open from dashboard", "GET", "", "same-site", "navigate", "document", "", true},
		{"external bookmark", "GET", "", "cross-site", "navigate", "document", "", true},
		{"sibling submit", "POST", "https://other.example.com", "same-site", "navigate", "document", "", false},
		{"sibling asset", "GET", "", "same-site", "no-cors", "image", "", false},
		{"sibling frame", "GET", "", "same-site", "navigate", "iframe", "", false},
		{"cross-site fetch", "GET", "", "cross-site", "cors", "empty", "", false},
		{"unknown origin", "POST", "", "", "", "", "", false},
		{"null origin", "POST", "null", "same-origin", "", "", "", false},
		{"socket", "GET", app, "", "websocket", "", "websocket", true},
		{"foreign socket", "GET", "https://other.example.com", "same-site", "websocket", "", "websocket", false},
		{"socket missing origin", "GET", "", "same-origin", "websocket", "", "websocket", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, app+"/", nil)
			for k, v := range map[string]string{"Origin": tc.origin, "Sec-Fetch-Site": tc.site, "Sec-Fetch-Mode": tc.mode, "Sec-Fetch-Dest": tc.dest, "Upgrade": tc.upgrade} {
				if v != "" {
					r.Header.Set(k, v)
				}
			}
			if got := privateAppOriginAllowed(r, app); got != tc.allow {
				t.Fatalf("allowed=%v", got)
			}
		})
	}
}

// Open ordinary application streams through the real reverse proxy and check
// the connection lifetime at the client after changing the owning policy.
func TestAppConnectionsRetired(t *testing.T) {
	for _, tc := range []struct {
		visibility, action string
		socket             bool
	}{
		{"public", "private", false}, {"private", "disabled", true}, {"private", "logout", false}, {"public", "disabled", true},
	} {
		t.Run(tc.visibility+"-"+tc.action, func(t *testing.T) {
			e, s, _ := fixture(t)
			v := createVM(t, e, "notebook")
			e.Config.Demo = false
			mux := http.NewServeMux()
			mux.Handle("/socket", websocket.Handler(func(ws *websocket.Conn) { defer ws.Close(); io.Copy(io.Discard, ws) }))
			mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(200)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			})
			up := httptest.NewServer(mux)
			defer up.Close()
			u, _ := url.Parse(up.URL)
			v.IP = u.Hostname()
			fmt.Sscanf(u.Port(), "%d", &v.Port)
			v.Visibility = tc.visibility
			if err := e.Store.Put("vm", v.Name, v); err != nil {
				t.Fatal(err)
			}
			origin := e.Config.appURL(v.Name)
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.Host = origin.Host; s.ServeHTTP(w, r) }))
			defer gateway.Close()
			raw, _, err := s.issue("app", "test", origin.Host+"/"+v.ID, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			cookie := &http.Cookie{Name: s.appCookieName(), Value: raw}
			var body io.ReadCloser
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			if tc.socket {
				cfg, err := websocket.NewConfig("ws"+strings.TrimPrefix(gateway.URL, "http")+"/socket", origin.String())
				if err != nil {
					t.Fatal(err)
				}
				cfg.Header.Set("Cookie", cookie.String())
				ws, err := cfg.DialContext(ctx)
				if err != nil {
					t.Fatal(err)
				}
				body = ws
			} else {
				r, err := http.NewRequestWithContext(ctx, "GET", gateway.URL, nil)
				if err != nil {
					t.Fatal(err)
				}
				r.Header.Set("Origin", origin.String())
				r.AddCookie(cookie)
				res, err := gateway.Client().Do(r)
				if err != nil {
					t.Fatal(err)
				}
				body = res.Body
				if res.StatusCode != 200 {
					body.Close()
					t.Fatal(res.StatusCode)
				}
			}
			defer body.Close()
			if tc.action == "logout" {
				r := httptest.NewRequest("POST", e.Config.Dashboard()+"/api/v1/logout", nil)
				r.Header.Set("Origin", e.Config.Dashboard())
				r.AddCookie(ownerCookie(t, s))
				w := httptest.NewRecorder()
				s.ServeHTTP(w, r)
				if w.Code != 200 {
					t.Fatal(w.Code)
				}
			} else if _, err := e.Submit(t.Context(), "share", v.Name, VM{Port: v.Port, Visibility: tc.action}); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { _, err := io.Copy(io.Discard, body); done <- err }()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("revoked connection remained open")
			}
		})
	}
}

func TestReturningOwnerHasReservedPasswordCheck(t *testing.T) {
	for _, action := range []string{"logout-all", "password"} {
		t.Run(action, func(t *testing.T) {
			e, s, _ := fixture(t)
			setup, _, err := s.Bootstrap()
			if err != nil {
				t.Fatal(err)
			}
			post := func(action string, in map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
				return req(s, "POST", "/api/v1/"+action, e.Config.Listen, "", in, cookies...)
			}
			retryCookie := func(res *httptest.ResponseRecorder) *http.Cookie {
				t.Helper()
				for _, c := range res.Result().Cookies() {
					if c.Name == s.sessionCookieName()+"_retry" && c.MaxAge > 0 {
						return c
					}
				}
				t.Fatal("missing retry marker")
				return nil
			}
			password := "initial-fixture-password"
			signedIn := post("setup", map[string]string{"password": password, "token": setup})
			oldMarker := retryCookie(signedIn)

			// Both public budgets are exhausted before the owner resets the account.
			for range 30 {
				s.loginBudget = append(s.loginBudget, time.Now())
			}
			s.nextSlowLogin = time.Now().Add(time.Minute)
			reset := map[string]string{"current_password": password}
			if action == "password" {
				password = "replacement-owner-password"
				reset["new_password"] = password
			}
			result := post(action, reset, signedIn.Result().Cookies()...)
			if result.Code != http.StatusOK {
				t.Fatal("owner could not reset with the reserved check", result.Code)
			}
			fresh := retryCookie(result)
			if fresh.Value == oldMarker.Value {
				t.Fatal("reset reused retry marker")
			}
			if w := req(s, "GET", "/api/v1/vms", e.Config.Listen, "", nil, fresh); w.Code != http.StatusUnauthorized {
				t.Fatal("retry marker authenticated a management request", w.Code)
			}
			login := map[string]string{"password": password}
			if w := post("login", login); w.Code != http.StatusTooManyRequests {
				t.Fatal("public budget was reset", w.Code)
			}
			if w := post("login", login, oldMarker); w.Code != http.StatusTooManyRequests {
				t.Fatal("revoked retry marker obtained a check", w.Code)
			}
			if w := post("login", login, fresh); w.Code != http.StatusOK {
				t.Fatal("fresh marker could not sign in", w.Code)
			}
			if w := post("login", login, fresh); w.Code != http.StatusTooManyRequests {
				t.Fatal("retry budget exceeded", w.Code)
			}
		})
	}
}
