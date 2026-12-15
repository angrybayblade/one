package one

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
)

const testOwnerPassword = "original-test-password"

func testOwner(t *testing.T, s *Server) ([]*http.Cookie, []string) {
	t.Helper()
	claim, err := s.Engine.Store.issueClaim()
	if err != nil {
		t.Fatal(err)
	}
	w, _ := enrollTestOwner(t, s, claim, testOwnerPassword)
	return w.Result().Cookies(), recoveryReceipt(t, w)
}

func recoveryReceipt(t *testing.T, w *httptest.ResponseRecorder) []string {
	t.Helper()
	var result struct {
		Codes []string `json:"recovery_codes"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Codes) != 8 {
		t.Fatalf("expected eight codes, got status %d", w.Code)
	}
	return result.Codes
}

func TestOwnerFactorChanges(t *testing.T) {
	e, s, token := fixture(t)
	host := e.Config.Listen
	cookies, codes := testOwner(t, s)
	var session *http.Cookie
	for _, c := range cookies {
		if c.Name == s.sessionCookieName() {
			session = c
		}
	}
	if session == nil {
		t.Fatal("expected session")
	}
	const path = "/api/v1/factors"
	input := map[string]string{"action": "add", "password": testOwnerPassword}
	for _, bearer := range []string{"", token} {
		if w := req(s, "POST", path, host, bearer, input); w.Code != 401 && w.Code != 403 {
			t.Fatal("management without browser session")
		}
	}
	start := func(action, target string, want int) *httptest.ResponseRecorder {
		t.Helper()
		input["action"], input["target"] = action, target
		w := req(s, "POST", path, host, "", input, session)
		if w.Code != want {
			t.Fatalf("start %s: got %d, want %d", action, w.Code, want)
		}
		return w
	}
	proof := func(flow *httptest.ResponseRecorder, method, code string, browser *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		var info struct {
			Change string `json:"change_id"`
		}
		if json.Unmarshal(flow.Body.Bytes(), &info) != nil || info.Change == "" {
			t.Fatal("missing action binding")
		}
		r := httptest.NewRequest("POST", "http://"+host+"/api/v1/mfa/"+method, strings.NewReader(`{"code":"`+code+`"}`))
		r.Header.Set("Origin", "http://"+host)
		r.Header.Set("X-One-Change", info.Change)
		if browser != nil {
			r.AddCookie(browser)
		}
		for _, c := range flow.Result().Cookies() {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	input["password"] = "incorrect"
	start("add", "", 403)
	input["password"] = testOwnerPassword
	start("remove-totp", "", 400)
	start("remove-passkey", "unknown", 400)
	verify := start("add", "", 200)
	if w := proof(verify, "totp/start", "", session); w.Code != 400 {
		t.Fatal("password alone opened enrollment")
	}
	if w := proof(verify, "recovery/finish", codes[0], nil); w.Code != 401 {
		t.Fatal("accepted detached verification")
	}
	if w := proof(verify, "recovery/finish", "wrong", session); w.Code != 403 {
		t.Fatal("incorrect proof accepted")
	}
	add := proof(verify, "recovery/finish", codes[0], session)
	if add.Code != 200 || proof(add, "totp/start", "", session).Code != 200 {
		t.Fatal("existing proof did not unlock enrollment")
	}
	if proof(verify, "recovery/finish", codes[1], session).Code != 401 {
		t.Fatal("old verification remains usable")
	}
	regenerate := start("regenerate", "", 200)
	if proof(regenerate, "recovery/finish", codes[0], session).Code != 403 {
		t.Fatal("enrollment did not consume recovery proof")
	}
	fresh := recoveryReceipt(t, proof(regenerate, "recovery/finish", codes[1], session))
	if proof(add, "totp/start", "", session).Code != 401 {
		t.Fatal("stale enrollment after factor change")
	}
	owner, err := s.factors()
	if err != nil || slices.Contains(owner.Recovery, digest(codes[2])) || len(owner.Recovery) != 8 {
		t.Fatal("old recovery set retained")
	}

	// Target a stable ID, not a mutable position in the passkey list.
	owner.Passkeys = []webauthn.Credential{{ID: []byte("keep")}, {ID: []byte("lost")}}
	owner.markPasskeyUsed([]byte("lost"))
	if err := e.Store.Put("settings", "owner-factors", owner); err != nil {
		t.Fatal(err)
	}
	remove := start("remove-passkey", digest("lost"), 200)
	if proof(remove, "recovery/finish", codes[2], session).Code != 403 {
		t.Fatal("old code worked after rotation")
	}
	if proof(remove, "recovery/finish", fresh[0], session).Code != 200 {
		t.Fatal("could not revoke passkey")
	}
	owner, err = s.factors()
	if err != nil || len(owner.Passkeys) != 1 || string(owner.Passkeys[0].ID) != "keep" || len(owner.LastUsed) != 0 {
		t.Fatal("wrong passkey removed")
	}
	remove = start("remove-totp", "", 200)
	if proof(remove, "recovery/finish", fresh[1], session).Code != 200 {
		t.Fatal("could not remove TOTP")
	}
	start("remove-passkey", digest("keep"), 400)
}

func TestAuthenticatorBackoff(t *testing.T) {
	e, s, _ := fixture(t)
	_, codes := testOwner(t, s)
	host := e.Config.Listen
	login := func() []*http.Cookie {
		w := req(s, "POST", "/api/v1/login", host, "", map[string]string{"password": testOwnerPassword})
		if w.Code != 200 {
			t.Fatalf("login: %d", w.Code)
		}
		return w.Result().Cookies()
	}
	attempt := func(flow []*http.Cookie) *httptest.ResponseRecorder {
		return req(s, "POST", "/api/v1/mfa/totp/finish", host, "", map[string]string{"code": "invalid"}, flow...)
	}
	first := login()
	for range 3 {
		if attempt(first).Code != 403 {
			t.Fatal("unexpected initial limit")
		}
	}
	s = NewServer(e)
	second := login()
	for range 6 {
		w := attempt(second)
		if w.Code != 429 || w.Header().Get("Retry-After") == "" {
			t.Fatal("cooldown did not survive restart")
		}
	}
	owner, err := s.factors()
	if err != nil || owner.Failures != 3 || time.Until(owner.RetryAfter) > 30*time.Second {
		t.Fatal("throttled requests extended lockout")
	}
	owner.RetryAfter = time.Now().Add(-time.Second)
	if err = e.Store.Put("settings", "owner-factors", owner); err != nil {
		t.Fatal(err)
	}
	if attempt(second).Code != 403 {
		t.Fatal("could not retry after cooldown")
	}
	owner, err = s.factors()
	if err != nil || time.Until(owner.RetryAfter) < 55*time.Second {
		t.Fatal("cooldown did not double")
	}
	now := time.Now()
	for range 50 {
		owner.failedTOTP(now)
	}
	if owner.RetryAfter.Sub(now) != time.Hour {
		t.Fatal("incorrect maximum cooldown")
	}
	if w := req(s, "POST", "/api/v1/mfa/recovery/finish", host, "", map[string]string{"code": codes[0]}, second...); w.Code != 200 {
		t.Fatal("cooldown blocked alternate proof")
	}
	owner, err = s.factors()
	if err != nil || owner.Failures != 0 || !owner.RetryAfter.IsZero() {
		t.Fatal("successful proof did not clear cooldown")
	}
}

func TestHostOwnerReset(t *testing.T) {
	e, s, token := fixture(t)
	host := e.Config.Listen
	if _, err := e.Store.issueOwnerReset(); err == nil {
		t.Fatal("issued reset before setup")
	}
	old, codes := testOwner(t, s)
	issue := func() string {
		raw, err := e.Store.issueOwnerReset()
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	const replacement = "replacement-test-password"
	begin := func(raw string) *httptest.ResponseRecorder {
		return req(s, "POST", "/api/v1/setup", host, "", map[string]string{"token": raw, "password": replacement})
	}
	expired := issue()
	c, ok := s.credential(strings.TrimPrefix(expired, resetPrefix), "owner-reset", "")
	if !ok || time.Until(c.Expires) > 15*time.Minute {
		t.Fatal("bad reset link lifetime")
	}
	c.Expires = time.Now().Add(-time.Second)
	if err := e.Store.Put("credential", c.ID, c); err != nil {
		t.Fatal(err)
	}
	if begin(expired).Code != 401 {
		t.Fatal("expired link accepted")
	}
	first := issue()
	pending := begin(first)
	current := issue()
	if pending.Code != 200 || begin(first).Code != 401 || req(s, "POST", "/api/v1/mfa/totp/start", host, "", nil, pending.Result().Cookies()...).Code != 409 {
		t.Fatal("rotation left earlier link usable")
	}
	if !s.ownerSession(requestWithCookies(old)) {
		t.Fatal("issuance ended active session")
	}
	if _, ok := s.credential(token, "token", ""); !ok {
		t.Fatal("issuance revoked API token")
	}
	for range 30 {
		s.loginBudget = append(s.loginBudget, time.Now())
	}
	s.nextSlowLogin = time.Now().Add(time.Minute)
	for range 128 {
		s.flows[randomToken()] = &factorFlow{mode: "login", expires: time.Now().Add(time.Minute)}
	}
	w, _ := enrollTestOwner(t, s, current, replacement)
	recoveryReceipt(t, w)
	if begin(current).Code != 401 || len(s.flows) != 0 {
		t.Fatal("reset link or pending challenges survived completion")
	}
	if s.ownerSession(requestWithCookies(old)) || s.ownerSession(requestWithCookies(w.Result().Cookies())) {
		t.Fatal("expected sign-in after reset")
	}
	if _, ok := s.credential(token, "token", ""); ok {
		t.Fatal("API token survived reset")
	}
	var hash string
	if s.passwordMatches(testOwnerPassword, &hash) {
		t.Fatal("old password retained")
	}
	login := req(s, "POST", "/api/v1/login", host, "", map[string]string{"password": replacement}, w.Result().Cookies()...)
	if login.Code != 200 {
		t.Fatal("recovered browser blocked by public budget")
	}
	if req(s, "POST", "/api/v1/mfa/recovery/finish", host, "", map[string]string{"code": codes[0]}, login.Result().Cookies()...).Code != 403 {
		t.Fatal("old recovery code survived")
	}
}
