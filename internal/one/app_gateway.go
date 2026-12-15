package one

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Admission reads the current policy and registers its cancellation before a
// route change or logout can finish retiring the requests it affects.
type appRequests struct {
	mu     sync.Mutex
	active map[*appRequest]struct{}
}

type appRequest struct {
	vmID    string
	private bool
	cancel  context.CancelFunc
}

func (a *appRequests) retirePrivate() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.retireLocked("")
}

func (a *appRequests) retireLocked(vmID string) {
	for req := range a.active {
		if (vmID == "" && req.private) || req.vmID == vmID {
			req.cancel()
		}
	}
}

func privateAppOriginAllowed(r *http.Request, origin string) bool {
	origins := r.Header.Values("Origin")
	exact := len(origins) == 1 && origins[0] == origin
	if r.Header.Get("Upgrade") != "" || r.Method == http.MethodConnect {
		return exact
	}
	safe := r.Method == http.MethodGet || r.Method == http.MethodHead
	if safe && r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document" {
		return true
	}
	site := r.Header.Get("Sec-Fetch-Site")
	if site != "" && site != "same-origin" {
		return false
	}
	if len(origins) != 0 {
		return exact
	}
	if site == "same-origin" {
		return true
	}
	// Older clients may provide a Referer instead of Fetch Metadata.
	u, err := url.Parse(r.Referer())
	return err == nil && u.Host != "" && u.Scheme+"://"+u.Host == origin
}

func (s *Server) beginAppRequest(w http.ResponseWriter, r *http.Request) (VM, *http.Request, func()) {
	tracker := &s.Engine.apps
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	v, ok := s.appForHost(r.Host)
	if !ok {
		http.NotFound(w, r)
		return VM{}, nil, nil
	}
	private := v.Visibility != "public"
	var expiry time.Time
	if private {
		w.Header().Set("Cache-Control", "private, no-store")
		origin := s.Engine.Config.appURL(v.Name).String()
		if !privateAppOriginAllowed(r, origin) {
			fail(w, http.StatusForbidden, errors.New("private app requests must originate from this app or open it in a browser tab"))
			return VM{}, nil, nil
		}
		cookie, err := r.Cookie(s.appCookieName())
		var session Credential
		if err == nil {
			session, ok = s.credential(cookie.Value, "app", r.Host+"/"+v.ID)
		}
		if err != nil || !ok {
			if r.Method != http.MethodGet || r.Header.Get("Upgrade") != "" {
				fail(w, http.StatusUnauthorized, errors.New("open the app in a browser tab to sign in"))
				return VM{}, nil, nil
			}
			nonce := randomToken()
			if previous, err := r.Cookie(s.nonceCookieName()); err == nil && validBrowserNonce(previous.Value) {
				nonce = previous.Value
			}
			s.setHandoffCookie(w, s.nonceCookieName(), nonce, 600)
			target := s.Engine.Config.browserDashboard() + "/api/v1/authorize?" + url.Values{"host": {r.Host}, "challenge": {digest(nonce)}}.Encode()
			http.Redirect(w, r, target, http.StatusSeeOther)
			return VM{}, nil, nil
		}
		expiry = session.Expires
	}
	if v.State != "running" || v.Desired == "stopped" {
		fail(w, 503, errors.New("VM is not running"))
		return VM{}, nil, nil
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if private {
		ctx, cancel = context.WithDeadline(r.Context(), expiry)
	} else {
		ctx, cancel = context.WithCancel(r.Context())
	}
	entry := &appRequest{vmID: v.ID, private: private, cancel: cancel}
	if tracker.active == nil {
		tracker.active = make(map[*appRequest]struct{})
	}
	tracker.active[entry] = struct{}{}
	return v, r.WithContext(ctx), func() {
		cancel()
		tracker.mu.Lock()
		delete(tracker.active, entry)
		tracker.mu.Unlock()
	}
}

func (s *Server) nonceCookieName() string { return s.appCookieName() + "_nonce" }

func validBrowserNonce(value string) bool {
	return len(value) == 64 && strings.Trim(value, "0123456789abcdef") == ""
}

func gatewayCookie(name string) bool {
	switch strings.TrimPrefix(strings.ToLower(name), "__host-") {
	case "one_session", "one_session_retry", "one_session_mfa", "one_app", "one_app_nonce", devCookieName:
		return true
	}
	return false
}

// The dashboard and VM names are same-site on installed hosts. Loopback
// previews use separate .localhost origins for the dashboard and the app.
func (s *Server) setHandoffCookie(w http.ResponseWriter, name, value string, maxAge int) {
	if !s.Engine.Config.localGateway() {
		s.setCookie(w, name, value, maxAge)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteNoneMode, MaxAge: maxAge})
}

// Complete the exchange from the trusted dashboard document. The guest's
// service worker does not control this fetch. No ticket enters a guest URL.
var appHandoffPage = template.Must(template.New("handoff").Parse(`<!doctype html>
<html lang="en"><meta charset="utf-8"><title>Opening your private app</title>
<p role="status">Opening your private app…</p>
<script nonce="{{.Nonce}}">
(async () => {
  const app = {{.App}};
  try {
    const response = await fetch(app + "/_one/callback", {
      method: "POST", credentials: "include", redirect: "error",
      body: new URLSearchParams({ticket: {{.Ticket}}})
    });
    if (!response.ok) throw new Error();
    location.replace(app + "/");
  } catch {
    document.querySelector("[role=status]").textContent = "Could not finish private app sign-in. Reopen the app in this browser. For a localhost preview, allow cookies between the dashboard and the app.";
  }
})();
</script></html>`))

func (s *Server) redeemAppTicket(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		fail(w, 405, errors.New("a dashboard handoff is required"))
		return
	}
	dashboard := s.Engine.Config.browserDashboard()
	if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != dashboard {
		fail(w, 403, errors.New("invalid handoff origin"))
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", dashboard)
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	w.Header().Add("Vary", "Origin")
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil {
		fail(w, 400, errors.New("invalid handoff"))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.appForHost(r.Host)
	nonce, err := r.Cookie(s.nonceCookieName())
	if !ok || v.Visibility != "private" || err != nil || !validBrowserNonce(nonce.Value) {
		fail(w, 401, errors.New("reopen the app in the browser that started sign-in"))
		return
	}
	scope := r.Host + "/" + v.ID
	ticket, ok := s.credential(r.PostForm.Get("ticket"), "ticket", scope+"/"+digest(nonce.Value))
	if !ok {
		fail(w, 401, errors.New("invalid or expired login ticket"))
		return
	}
	if err := s.Engine.Store.Delete("credential", ticket.ID); err != nil {
		fail(w, 500, err)
		return
	}
	raw, _, err := s.issue("app", "app session", scope, 24*time.Hour)
	if err != nil {
		fail(w, 500, err)
		return
	}
	s.setHandoffCookie(w, s.appCookieName(), raw, 86400)
	w.WriteHeader(http.StatusNoContent)
}
