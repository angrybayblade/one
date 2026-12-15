package one

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/bcrypt"
)

func enrollTestOwner(t *testing.T, s *Server, setup, password string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	host := s.Engine.Config.Listen
	w := req(s, "POST", "/api/v1/setup", host, "", map[string]string{"token": setup, "password": password})
	if w.Code != 200 {
		t.Fatalf("start claim: %d", w.Code)
	}
	cookies := w.Result().Cookies()
	if s.ownerSession(requestWithCookies(cookies)) {
		t.Fatal("unverified claim authenticated")
	}
	w = req(s, "POST", "/api/v1/mfa/totp/start", host, "", nil, cookies...)
	var key struct{ Secret string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &key) != nil || key.Secret == "" {
		t.Fatal("missing authenticator setup")
	}
	// Use the preceding valid window so the next login can prove a fresh code.
	code, err := totp.GenerateCode(key.Secret, time.Now().Add(-30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	w = req(s, "POST", "/api/v1/mfa/totp/finish", host, "", map[string]string{"code": code}, cookies...)
	if w.Code != 200 {
		t.Fatalf("finish claim: %d", w.Code)
	}
	return w, key.Secret
}

func requestWithCookies(cookies []*http.Cookie) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	return r
}

func TestOwnerSecondFactorAndRecovery(t *testing.T) {
	e, s, _ := fixture(t)
	const password = "valid-owner-password"
	host := e.Config.Listen
	claim, _, err := s.Bootstrap()
	if err != nil {
		t.Fatal(err)
	}
	setup, secret := enrollTestOwner(t, s, claim, password)
	var receipt struct {
		Codes []string `json:"recovery_codes"`
	}
	if json.Unmarshal(setup.Body.Bytes(), &receipt) != nil || len(receipt.Codes) != 8 {
		t.Fatal("missing recovery codes")
	}
	var stored string
	if err := e.Store.db.QueryRow(`SELECT data FROM records WHERE kind='settings' AND id='owner-factors'`).Scan(&stored); err != nil || strings.Contains(stored, secret) || strings.Contains(stored, receipt.Codes[0]) {
		t.Fatal("unsafe factor storage")
	}
	login := func() []*http.Cookie {
		w := req(s, "POST", "/api/v1/login", host, "", map[string]string{"password": password})
		if w.Code != 200 || s.ownerSession(requestWithCookies(w.Result().Cookies())) {
			t.Fatal("invalid password step")
		}
		return w.Result().Cookies()
	}
	verify := func(method, code string, cookies []*http.Cookie) int {
		return req(s, "POST", "/api/v1/mfa/"+method+"/finish", host, "", map[string]string{"code": code}, cookies...).Code
	}
	current, _ := totp.GenerateCode(secret, time.Now())
	pending := login()
	if verify("totp", "invalid", pending) != 403 || verify("totp", current, pending) != 200 || verify("totp", current, pending) != 401 {
		t.Fatal("unexpected TOTP ceremony outcome")
	}
	pending = login()
	if verify("totp", current, pending) != 403 || verify("recovery", receipt.Codes[0], pending) != 200 {
		t.Fatal("invalid TOTP replay or recovery result")
	}
	if verify("recovery", receipt.Codes[0], login()) != 403 {
		t.Fatal("recovery code reused")
	}
	pending = login()
	reset := req(s, "POST", "/api/v1/logout-all", host, "", map[string]string{"current_password": password}, setup.Result().Cookies()...)
	if reset.Code != 200 || verify("recovery", receipt.Codes[1], pending) != 401 {
		t.Fatal("pending login survived global signout")
	}
}

func TestLegacyOwnerClaim(t *testing.T) {
	e, s, _ := fixture(t)
	const password = "existing-owner-password"
	hash, _ := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err := e.Store.Put("settings", "password", string(hash)); err != nil {
		t.Fatal(err)
	}
	token, _, err := s.Bootstrap()
	if err != nil || token == "" {
		t.Fatal("missing upgrade claim")
	}
	host := e.Config.Listen
	if w := req(s, "POST", "/api/v1/setup", host, "", map[string]string{"password": "another-password", "token": token}); w.Code != 401 {
		t.Fatal("upgrade did not require previous password")
	}
	if w := req(s, "POST", "/api/v1/login", host, "", map[string]string{"password": password}); w.Code != 409 {
		t.Fatal("password-only login on upgrade")
	}
	if _, err = s.factors(); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("unexpected factors")
	}
	enrollTestOwner(t, s, token, password)
	if claim, _, err := s.Bootstrap(); err != nil || claim != "" {
		t.Fatal("issued claim to configured owner")
	}
}

func TestReissuedClaimRetiresPendingEnrollment(t *testing.T) {
	e, s, _ := fixture(t)
	original, err := e.Store.issueClaim()
	if err != nil {
		t.Fatal(err)
	}
	w := req(s, "POST", "/api/v1/setup", e.Config.Listen, "", map[string]string{"token": original, "password": "one-test-password"})
	if w.Code != 200 {
		t.Fatal("could not begin enrollment")
	}
	pending := w.Result().Cookies()
	current, err := e.Store.issueClaim()
	if err != nil || current == original {
		t.Fatal("could not replace claim")
	}
	if w = req(s, "POST", "/api/v1/mfa/totp/start", e.Config.Listen, "", nil, pending...); w.Code != 409 {
		t.Fatal("old enrollment survived new claim")
	}
	if w = req(s, "POST", "/api/v1/setup", e.Config.Listen, "", map[string]string{"token": original, "password": "one-test-password"}); w.Code != 401 {
		t.Fatal("old claim accepted")
	}
	enrollTestOwner(t, s, current, "one-test-password")
}

func TestNewPasswordUsesCharactersAndBcryptByteLimit(t *testing.T) {
	for _, tc := range []struct {
		value string
		valid bool
	}{
		{strings.Repeat("é", 6), false}, {strings.Repeat("é", 12), true},
		{strings.Repeat("a", 72), true}, {strings.Repeat("é", 37), false},
	} {
		if validNewPassword(tc.value) != tc.valid {
			t.Fatal("incorrect password length validation")
		}
	}
}
