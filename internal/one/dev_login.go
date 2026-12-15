package one

import (
	"crypto/subtle"
	"net"
	"net/http"
	"strings"
)

const devCookieName = "one_dev_session"

// The development owner is available only on a direct loopback connection to
// the dashboard. Guest origins and reverse-proxied requests use normal auth.
func (s *Server) localDevLogin(r *http.Request) bool {
	if s.devSession == "" || (r.Host != s.Engine.Config.Listen && "http://"+r.Host != s.Engine.Config.browserDashboard()) {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return false
	}
	for name := range r.Header {
		name = strings.ToLower(name)
		if name == "forwarded" || name == "x-real-ip" || strings.HasPrefix(name, "x-forwarded-") {
			return false
		}
	}
	return true
}

func machinePage(path string) bool {
	name, ok := strings.CutPrefix(path, "/machines/")
	return ok && validName(strings.TrimSuffix(name, "/"))
}

func consolePage(path string) bool {
	switch strings.TrimSuffix(path, "/") {
	case "", "/machines", "/network", "/activity", "/settings", "/device":
		return true
	default:
		return machinePage(path)
	}
}

func (s *Server) devOwner(r *http.Request) bool {
	cookie, err := r.Cookie(devCookieName)
	return err == nil && s.localDevLogin(r) && subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(s.devSession)) == 1
}

func setDevCookie(w http.ResponseWriter, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: devCookieName, Value: token, Path: "/api/v1/", HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: maxAge})
}
