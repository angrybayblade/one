package one

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func TestInstallationIdentityBoundary(t *testing.T) {
	e, s, _ := fixture(t)
	key, err := e.AddKey(Key{Name: "installer", PublicKey: testPublicKey(t)})
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := s.bootstrap(key.ID)
	if err != nil {
		t.Fatal(err)
	}
	owner := ownerCookie(t, s)
	for _, route := range []string{"/tokens", "/keys"} {
		w := req(s, "POST", "/api/v1"+route, e.Config.Listen, token, nil, owner)
		if w.Code != 403 {
			t.Fatalf("%s with mixed credentials: %d", route, w.Code)
		}
	}
	create := VM{PublicKey: testPublicKey(t), Resources: Resources{CPU: 1, Memory: 1024, Disk: 10}}
	if _, err := e.Submit(context.Background(), "create", "legacy", create); err == nil {
		t.Fatal("unapproved key accepted")
	}
	create.PublicKey = key.PublicKey
	if _, err := e.Submit(context.Background(), "create", "legacy", create); err != nil {
		t.Fatal(err)
	}
	if err := e.DeleteKey(key.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.credential(token, "token", ""); ok {
		t.Fatal("installation credential remained valid")
	}
}
func TestOwnerAccountSecurity(t *testing.T) {
	for _, route := range []string{"logout-all", "password"} {
		t.Run(route, func(t *testing.T) {
			e, s, token := fixture(t)
			d := startTestDevice(t, e, s)
			approveTestDevice(t, e, s, d, true)
			const password = "original-owner-password"
			const next = "replacement-owner-password"
			hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.Store.Put("settings", "password", string(hash)); err != nil {
				t.Fatal(err)
			}
			cookie := ownerCookie(t, s)
			input := map[string]string{"current_password": "wrong"}
			if route == "password" {
				input["new_password"] = next
			}
			call := func() int { return req(s, "POST", "/api/v1/"+route, e.Config.Listen, "", input, cookie).Code }
			if call() != 403 {
				t.Fatal("current password check missing")
			}
			input["current_password"] = password
			if got := call(); got != 200 {
				t.Fatal(got)
			}
			if got := req(s, "GET", "/api/v1/vms", e.Config.Listen, "", nil, cookie).Code; got != 401 {
				t.Fatal("old session", got)
			}
			if _, ok := s.credential(token, "token", ""); ok {
				t.Fatal("old API token")
			}
			if got := pollTestDevice(s, e, d).Code; got != 410 {
				t.Fatal("pending device", got)
			}
			if keys, err := records[Key](e.Store, "key"); err != nil || len(keys) != 1 {
				t.Fatal("SSH keys changed", err)
			}
			login := func(p string) int {
				return req(s, "POST", "/api/v1/login", e.Config.Listen, "", map[string]string{"password": p}).Code
			}
			if route == "password" {
				if login(password) != 401 || login(next) != 200 {
					t.Fatal("password rotation failed")
				}
			} else if login(password) != 200 {
				t.Fatal("sign-out changed password")
			}
		})
	}
}
func TestLoginTableAdmissionAndPasswordBudget(t *testing.T) {
	_, s, _ := fixture(t)
	r := httptest.NewRequest("POST", "/api/v1/login", nil)
	r.RemoteAddr = "198.51.100.1:1234"
	now := time.Now()
	for i := 0; i < 10000; i++ {
		s.attempts[fmt.Sprint(i)] = []time.Time{now}
	}
	if s.limited(r) || len(s.attempts) != 10000 {
		t.Fatal("new origin denied at capacity")
	}
	for i := 0; i < 10; i++ {
		s.limited(r)
	}
	if !s.allowPasswordCheck(r) || s.allowPasswordCheck(r) {
		t.Fatal("expected a single recovery slot")
	}
	for i := 0; i < 30; i++ {
		r.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", i+1)
		if !s.allowPasswordCheck(r) {
			t.Fatalf("shared budget exhausted early at %d", i)
		}
	}
	r.RemoteAddr = "192.0.2.201:1234"
	if s.allowPasswordCheck(r) {
		t.Fatal("shared budget exceeded")
	}
}
func TestDashboardHeadersFollowServedDocument(t *testing.T) {
	e, s, _ := fixture(t)
	dir := t.TempDir()
	for _, file := range []string{"index.html", "machines/_machine/index.html"} {
		name := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("<script>"+file+"</script>"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	s.staticHashes, err = staticScriptHashes(dir)
	if err != nil {
		t.Fatal(err)
	}
	common := s.dashboardCSP("/")
	detail := s.dashboardCSP("/machines/example/")
	if common == detail || !strings.Contains(detail, "'sha256-") || strings.Contains(strings.Split(detail, "; style-src")[0], "unsafe-inline") {
		t.Fatal(detail)
	}
	e.Config.Demo = false
	if h := req(s, "GET", "/healthz", "one."+e.Config.Domain, "", nil).Header().Get("Strict-Transport-Security"); h != "max-age=31536000" {
		t.Fatal(h)
	}
	if h := req(s, "GET", "/", "unknown."+e.Config.Domain, "", nil).Header().Get("Strict-Transport-Security"); h != "" {
		t.Fatal("dashboard policy sent to guest")
	}
}
