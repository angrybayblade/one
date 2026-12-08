package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testAddress = "127.0.0.1:8080"

func newFixture(t *testing.T, distro string, kvm bool) (string, http.Handler) {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, root, "release", distro)
	command, err := os.ReadFile("testdata/host-command.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ssh", "uname", "id", "sudo", "df", "flock", "apt-get", "dpkg-query", "systemctl", "incus"} {
		if err := os.WriteFile(filepath.Join(bin, name), command, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("METALFLEET_FIXTURE", root)
	kvmDevice := filepath.Join(root, "missing-kvm")
	if kvm {
		kvmDevice = "/dev/null"
	}
	installer := newSSHInstaller(filepath.Join(bin, "ssh"))
	installer.script = strings.NewReplacer(
		"/etc/os-release", filepath.Join(root, "release"),
		"/dev/kvm", kvmDevice,
		"/run/lock/metal-fleet.lock", filepath.Join(root, "lock"),
		"/var/lib/metal-fleet-installer", filepath.Join(root, "state"),
		"/var/lib", root,
	).Replace(installer.script)
	ui := installerUI{address: testAddress, enroll: installer.enroll}
	return root, ui.handler()
}

func writeFixture(t *testing.T, root, file, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, file), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func fixtureFile(t *testing.T, root, file string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, file))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func request(handler http.Handler, method, path, origin, target string) *httptest.ResponseRecorder {
	body := url.Values{"target": {target}}.Encode()
	req := httptest.NewRequest(method, "http://"+testAddress+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	result := httptest.NewRecorder()
	handler.ServeHTTP(result, req)
	return result
}

func runEnrollment(t *testing.T, handler http.Handler) progress {
	t.Helper()
	start := request(handler, http.MethodPost, "/enroll", "http://"+testAddress, "admin@metal.example")
	if start.Code != http.StatusAccepted {
		t.Fatalf("start: %d, %s", start.Code, start.Body)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		status := request(handler, http.MethodGet, "/status", "", "")
		var state progress
		if err := json.Unmarshal(status.Body.Bytes(), &state); err != nil {
			t.Fatal(err)
		}
		if !state.Active {
			return state
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("enrollment did not finish")
	return progress{}
}

const debian = "ID=debian\nVERSION_ID=13\n"

func TestEnrollmentSSHSessionCount(t *testing.T) {
	root, handler := newFixture(t, debian, true)
	state := runEnrollment(t, handler)
	if state.Stage != "ready" || state.Error != "" {
		t.Fatalf("measurement requires successful enrollment: %+v", state)
	}
	sessions := strings.FieldsFunc(fixtureFile(t, root, "sessions"), func(r rune) bool { return r == '\n' })
	if len(sessions) == 0 {
		t.Fatal("no SSH sessions recorded")
	}
	t.Logf("installer SSH sessions for one successful clean enrollment: %d", len(sessions))
}

func TestEnrollmentRetry(t *testing.T) {
	root, handler := newFixture(t, "ID=ubuntu\nVERSION_ID=24.04\n", true)
	writeFixture(t, root, "configure-fails", "")
	failed := runEnrollment(t, handler)
	if failed.Stage != "configure" || !strings.Contains(failed.Error, "configuration interrupted") {
		t.Fatalf("first attempt: %+v", failed)
	}
	for i := 0; i < 2; i++ {
		state := runEnrollment(t, handler)
		if state.Stage != "ready" || state.Error != "" {
			t.Fatalf("retry: %+v", state)
		}
	}
	aptOperations := fixtureFile(t, root, "mutations")
	if strings.Count(aptOperations, "apt-get update\n") != 1 ||
		strings.Count(aptOperations, "apt-get install -y incus qemu-system\n") != 1 {
		t.Fatalf("unexpected package operations: %s", aptOperations)
	}
	if !strings.Contains(fixtureFile(t, root, "preseed"), `ipv4.address: "10.42.0.1/24"`) {
		t.Fatal("re-enrollment changed the guest subnet")
	}
}

func TestEnrollmentPreflightFailures(t *testing.T) {
	for _, test := range []struct {
		name  string
		os    string
		kvm   bool
		flag  string
		cause string
	}{
		{"KVM unavailable", debian, false, "", "KVM is unavailable"},
		{"Unsupported OS", "ID=debian\nVERSION_ID=12\n", true, "", "Unsupported target"},
		{"Sudo denied", debian, true, "no-sudo", "password is required"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, handler := newFixture(t, test.os, test.kvm)
			if test.flag != "" {
				writeFixture(t, root, test.flag, "")
			}
			state := runEnrollment(t, handler)
			if !strings.Contains(state.Error, test.cause) {
				t.Fatalf("expected diagnostic %q, got %+v", test.cause, state)
			}
			if _, err := os.Stat(filepath.Join(root, "mutations")); !os.IsNotExist(err) {
				t.Fatalf("preflight failure modified the target: %v", err)
			}
		})
	}
}

func TestEnrollmentRejectsResourceCollision(t *testing.T) {
	root, handler := newFixture(t, debian, true)
	writeFixture(t, root, "conflict", "")
	state := runEnrollment(t, handler)
	if state.Stage != "configure" || !strings.Contains(state.Error, "already in use") {
		t.Fatalf("collision: %+v", state)
	}
	if _, err := os.Stat(filepath.Join(root, "preseed")); !os.IsNotExist(err) {
		t.Fatalf("installer configured a host with a resource collision: %v", err)
	}
}

func TestInstallerRejectsExternalOriginAndMalformedDestination(t *testing.T) {
	ui := installerUI{address: testAddress}
	handler := ui.handler()
	crossOrigin := request(handler, http.MethodPost, "/enroll", "http://elsewhere.example", "root@host")
	if crossOrigin.Code != http.StatusForbidden {
		t.Fatalf("cross-origin status: %d", crossOrigin.Code)
	}
	badTarget := request(handler, http.MethodPost, "/enroll", "http://"+testAddress, "-oProxyCommand=unexpected")
	if badTarget.Code != http.StatusBadRequest {
		t.Fatalf("invalid SSH target status: %d", badTarget.Code)
	}
}
