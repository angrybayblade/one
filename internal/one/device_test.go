package one

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"

	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type deviceStartResult struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
}

func startTestDevice(t *testing.T, e *Engine, s *Server) deviceStartResult {
	t.Helper()
	var password string
	if err := e.Store.Get("settings", "password", &password); errors.Is(err, sql.ErrNoRows) {
		e.Store.Put("settings", "password", "owner-configured")
	}
	w := req(s, "POST", "/api/v1/device/start", e.Config.Listen, "", map[string]string{"name": "laptop", "public_key": testPublicKey(t)})
	if w.Code != 201 {
		t.Fatalf("device start: %d %s", w.Code, w.Body.String())
	}
	var result deviceStartResult
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.DeviceCode == "" || result.UserCode == "" || result.VerificationURI == "" {
		t.Fatal(result)
	}
	return result
}
func ownerCookie(t *testing.T, s *Server) *http.Cookie {
	t.Helper()
	raw, _, err := s.issue("session", "owner", "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: s.sessionCookieName(), Value: raw}
}
func approveTestDevice(t *testing.T, e *Engine, s *Server, d deviceStartResult, approve bool) {
	t.Helper()
	w := req(s, "POST", "/api/v1/device/approve", e.Config.Listen, "", map[string]any{"user_code": d.UserCode, "approve": approve}, ownerCookie(t, s))
	if w.Code != 200 {
		t.Fatalf("approve: %d %s", w.Code, w.Body.String())
	}
}
func pollTestDevice(s *Server, e *Engine, d deviceStartResult) *httptest.ResponseRecorder {
	return req(s, "POST", "/api/v1/device/poll", e.Config.Listen, "", map[string]string{"device_code": d.DeviceCode})
}
func TestDeviceBrowserApproval(t *testing.T) {
	e, s, _ := fixture(t)
	d := startTestDevice(t, e, s)
	if d.VerificationURI != e.Config.Dashboard()+"/device/" {
		t.Fatal("expected code-free verification link")
	}
	if strings.Contains(d.VerificationURI, d.DeviceCode) {
		t.Fatal("polling secret leaked into approval link")
	}
	w := req(s, "POST", "/api/v1/device/request", e.Config.Listen, "", map[string]string{"user_code": d.UserCode}, ownerCookie(t, s))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "SHA256:") {
		t.Fatal(w.Code, w.Body.String())
	}
	if keys, _ := records[Key](e.Store, "key"); len(keys) != 0 {
		t.Fatal("unapproved key registered")
	}
	if w = pollTestDevice(s, e, d); w.Code != 200 || !strings.Contains(w.Body.String(), "pending") {
		t.Fatal(w.Body.String())
	}
	approveTestDevice(t, e, s, d, true)
	w = pollTestDevice(s, e, d)
	var result struct {
		Token string `json:"token"`
	}
	json.Unmarshal(w.Body.Bytes(), &result)
	if w.Code != 200 || result.Token == "" {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = req(s, "GET", "/api/v1/vms", e.Config.Listen, result.Token, nil); w.Code != 200 {
		t.Fatal(w.Code)
	}
	keys, _ := records[Key](e.Store, "key")
	if len(keys) != 1 {
		t.Fatal(keys)
	}
}
func TestDeviceApprovalRequiresOwner(t *testing.T) {
	e, s, token := fixture(t)
	d := startTestDevice(t, e, s)
	for _, bearer := range []string{"", token} {
		w := req(s, "POST", "/api/v1/device/approve", e.Config.Listen, bearer, map[string]any{"user_code": d.UserCode, "approve": true})
		if w.Code != 401 && w.Code != 403 {
			t.Fatal("non-owner approval accepted", w.Code, w.Body.String())
		}
	}
	r := httptest.NewRequest("POST", "http://"+e.Config.Listen+"/api/v1/device/approve", strings.NewReader(`{"user_code":"`+d.UserCode+`","approve":true}`))
	r.Header.Set("Origin", "https://evil.test")
	r.AddCookie(ownerCookie(t, s))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross-origin approval accepted", w.Code)
	}
}
func TestDeviceSingleUseAndExpiry(t *testing.T) {
	e, s, _ := fixture(t)
	d := startTestDevice(t, e, s)
	approveTestDevice(t, e, s, d, true)
	if w := pollTestDevice(s, e, d); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := pollTestDevice(s, e, d); w.Code != 410 {
		t.Fatal("poll replay accepted", w.Code, w.Body.String())
	}
	expired := startTestDevice(t, e, s)
	var row map[string]any
	if err := e.Store.Get("device", digest(expired.DeviceCode), &row); err != nil {
		t.Fatal(err)
	}
	row["expires"] = time.Now().Add(-time.Minute)
	e.Store.Put("device", digest(expired.DeviceCode), row)
	if w := pollTestDevice(s, e, expired); w.Code != 410 {
		t.Fatal("expired device accepted", w.Code)
	}
}
func TestDeviceDenialGrantsNothing(t *testing.T) {
	e, s, _ := fixture(t)
	d := startTestDevice(t, e, s)
	approveTestDevice(t, e, s, d, false)
	w := pollTestDevice(s, e, d)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "denied") {
		t.Fatal(w.Code, w.Body.String())
	}
	keys, _ := records[Key](e.Store, "key")
	if len(keys) != 0 {
		t.Fatal("denied device got SSH access")
	}
	creds, _ := records[Credential](e.Store, "credential")
	for _, c := range creds {
		if c.Name == "CLI · laptop" {
			t.Fatal("denied device got API access")
		}
	}
}
func TestDeviceKeyRevocationRevokesCLI(t *testing.T) {
	e, s, _ := fixture(t)
	d := startTestDevice(t, e, s)
	approveTestDevice(t, e, s, d, true)
	w := pollTestDevice(s, e, d)
	var result struct {
		Token string `json:"token"`
	}
	json.Unmarshal(w.Body.Bytes(), &result)
	keys, _ := records[Key](e.Store, "key")
	if len(keys) != 1 {
		t.Fatal(keys)
	}
	e.DeleteKey(keys[0].ID)
	w = req(s, "GET", "/api/v1/vms", e.Config.Listen, result.Token, nil)
	if w.Code != 401 {
		t.Fatal("revoked device still authorized", w.Code)
	}
}

func TestCLIUsesOwnerBrowserWithoutToken(t *testing.T) {
	e, s, _ := fixture(t)
	e.Store.Put("settings", "password", "owner-configured")
	cookie := ownerCookie(t, s)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originalHost := r.Host
		r.Host = e.Config.Listen
		if r.URL.Path != "/api/v1/device/start" {
			s.ServeHTTP(w, r)
			return
		}
		response := httptest.NewRecorder()
		s.ServeHTTP(response, r)
		if response.Code == 201 {
			var d deviceStartResult
			json.Unmarshal(response.Body.Bytes(), &d)
			approval := req(s, "POST", "/api/v1/device/approve", e.Config.Listen, "", map[string]any{"user_code": d.UserCode, "approve": true}, cookie)
			if approval.Code != 200 {
				http.Error(w, "test approval failed", 500)
				return
			}
			// Preserve the actual transport origin in the verification link.
			var body map[string]any
			json.Unmarshal(response.Body.Bytes(), &body)
			body["verification_uri"] = "http://" + originalHost + strings.TrimPrefix(d.VerificationURI, e.Config.Dashboard())
			for k, values := range response.Header() {
				w.Header()[k] = values
			}
			w.WriteHeader(response.Code)
			json.NewEncoder(w).Encode(body)
			return
		}
		for k, values := range response.Header() {
			w.Header()[k] = values
		}
		w.WriteHeader(response.Code)
		w.Write(response.Body.Bytes())
	}))
	defer srv.Close()
	t.Setenv("ONE_PROFILE", filepath.Join(t.TempDir(), "profile.json"))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ONE_TOKEN", "")
	t.Setenv("ONE_ENDPOINT", "")
	var out, errOut bytes.Buffer
	if err := RunCLI(context.Background(), []string{"login", "--endpoint", srv.URL, "--no-browser"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	profile, err := readProfile()
	if !strings.Contains(errOut.String(), srv.URL+"/device/\n") {
		t.Fatal("CLI did not use the device approval page")
	}
	if err != nil || profile.Token == "" || profile.Identity == "" {
		t.Fatal("profile not saved", err)
	}
	if strings.Contains(out.String()+errOut.String(), profile.Token) {
		t.Fatal("credential printed in CLI output")
	}
	info, err := os.Stat(profilePath())
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("unsafe profile permissions", err)
	}
	var keys []Key
	if err = (APIClient{Profile: profile}).Call(context.Background(), "GET", "/keys", nil, &keys); err != nil || len(keys) != 1 {
		t.Fatal("device key not registered", err)
	}
}
func TestDeviceEnrollmentTransportGuards(t *testing.T) {
	e, s, _ := fixture(t)
	e.Store.Put("settings", "password", "owner-configured")
	for _, origin := range []string{"", "https://evil.test"} {
		r := httptest.NewRequest("POST", "http://"+e.Config.Listen+"/api/v1/device/start", strings.NewReader(`{"name":"laptop"}`))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if origin == "" && w.Code != 201 {
			t.Fatal("non-browser CLI enrollment blocked", w.Code, w.Body.String())
		}
		if origin != "" && w.Code != 403 {
			t.Fatal("cross-origin enrollment accepted", w.Code)
		}
	}
}
func TestDeniedBrowserLoginDoesNotWriteSecrets(t *testing.T) {
	e, s, _ := fixture(t)
	e.Store.Put("settings", "password", "owner-configured")
	var terminal bytes.Buffer
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originalHost := r.Host
		r.Host = e.Config.Listen
		if r.URL.Path != "/api/v1/device/start" {
			s.ServeHTTP(w, r)
			return
		}
		response := httptest.NewRecorder()
		s.ServeHTTP(response, r)
		var body map[string]any
		json.Unmarshal(response.Body.Bytes(), &body)
		body["verification_uri"] = "http://" + originalHost + "/device/"
		for k, values := range response.Header() {
			w.Header()[k] = values
		}
		w.WriteHeader(response.Code)
		json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	open := func(target string) error {
		if target != srv.URL+"/device/" {
			return fmt.Errorf("unexpected page")
		}
		_, tail, _ := strings.Cut(terminal.String(), "Confirmation code: ")
		code, _, _ := strings.Cut(tail, "\n")
		w := req(s, "POST", "/api/v1/device/approve", e.Config.Listen, "", map[string]any{"user_code": code, "approve": false}, ownerCookie(t, s))
		if w.Code != 200 {
			return fmt.Errorf("test denial failed: %d", w.Code)
		}
		return nil
	}
	_, err := browserLogin(context.Background(), Profile{Endpoint: srv.URL}, "", false, open, &terminal)
	if err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(home, ".ssh")); !os.IsNotExist(err) {
		t.Fatal("denial created a private key")
	}
}

func TestKeyRevocationRollsBackTogether(t *testing.T) {
	e, s, _ := fixture(t)
	d := startTestDevice(t, e, s)
	approveTestDevice(t, e, s, d, true)
	keys, err := records[Key](e.Store, "key")
	if err != nil || len(keys) != 1 {
		t.Fatal(keys, err)
	}
	_, err = e.Store.db.Exec(`CREATE TRIGGER fail_revoke BEFORE DELETE ON records WHEN OLD.kind='device' BEGIN SELECT RAISE(ABORT,'injected write failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.DeleteKey(keys[0].ID); err == nil {
		t.Fatal("partial revocation succeeded")
	}
	var key Key
	if err := e.Store.Get("key", keys[0].ID, &key); err != nil {
		t.Fatal("key deletion was not rolled back", err)
	}
	if _, err := e.Store.db.Exec("DROP TRIGGER fail_revoke"); err != nil {
		t.Fatal(err)
	}
	if err := e.DeleteKey(key.ID); err != nil {
		t.Fatal(err)
	}
	if w := pollTestDevice(s, e, d); w.Code != 410 {
		t.Fatal("unclaimed approval survived revocation", w.Code)
	}
}

func TestLoginHostname(t *testing.T) {
	t.Setenv("ONE_TOKEN", "test")
	t.Setenv("ONE_ENDPOINT", "")
	t.Setenv("ONE_PROFILE", filepath.Join(t.TempDir(), "login.json"))
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = loginTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://one.personal/api/v1/host" {
			t.Fatal(r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"domain":"one.personal"}`))}, nil
	})
	for _, args := range [][]string{{"login", "one.personal", "--skip-ssh-key", "--token-env", "ONE_TOKEN"}, {"login", "--skip-ssh-key", "--token-env", "ONE_TOKEN", "one.personal"}} {
		if err := RunCLI(t.Context(), args, io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
		if p, err := readProfile(); err != nil || p.Endpoint != "https://one.personal" {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"login", "http://one.personal"}, {"login", "one.personal", "--endpoint", "https://other.test"}, {"login", "two", "hosts"}, {"login", "foo@one.personal"}, {"login", "one.personal/other"}} {
		if err := RunCLI(t.Context(), args, io.Discard, io.Discard); err == nil {
			t.Error(args)
		}
	}
}

func TestLoginDoesNotForwardAmbientToken(t *testing.T) {
	t.Setenv("ONE_PROFILE", filepath.Join(t.TempDir(), "profile"))
	t.Setenv("ONE_ENDPOINT", "")
	t.Setenv("ONE_TOKEN", "unrelated")
	if err := saveProfile(Profile{Endpoint: "https://one.old", Token: "saved"}); err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	calls := 0
	http.DefaultTransport = loginTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path != "/api/v1/device/start" || r.Header.Get("Authorization") != "" {
			t.Fatal("credential forwarded")
		}
		return nil, errors.New("stop after device request")
	})
	for _, args := range [][]string{{"login", "one.new", "--skip-ssh-key"}, {"login", "--endpoint", "https://one.new", "--skip-ssh-key"}} {
		if err := RunCLI(t.Context(), args, io.Discard, io.Discard); err == nil {
			t.Fatal("unexpected success")
		}
	}
	if calls != 2 {
		t.Fatal(calls)
	}
	if p, err := readProfile(); err != nil || p.Token != "saved" {
		t.Fatal("unpaired override")
	}
	t.Setenv("ONE_ENDPOINT", "https://one.new")
	t.Setenv("ONE_TOKEN", "")
	if _, err := readProfile(); err == nil {
		t.Fatal("saved token crossed endpoints")
	}
}
