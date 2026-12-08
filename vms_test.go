package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func vmRequest(handler http.Handler, method, path, origin string, body url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://"+testAddress+path, strings.NewReader(body.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	result := httptest.NewRecorder()
	handler.ServeHTTP(result, req)
	return result
}

func fleetRequest(t *testing.T, handler http.Handler, method, path, name, publicKey string) []virtualMachine {
	t.Helper()
	result := vmRequest(handler, method, path, "http://"+testAddress, url.Values{"name": {name}, "public_key": {publicKey}})
	if result.Code != http.StatusOK {
		t.Fatalf("%s %s: status %d, %s", method, path, result.Code, result.Body)
	}
	var vms []virtualMachine
	if err := json.Unmarshal(result.Body.Bytes(), &vms); err != nil {
		t.Fatal(err)
	}
	return vms
}

func TestDemoFleetLifecycle(t *testing.T) {
	ui := installerUI{address: testAddress, demo: true, fleet: newDemoFleet()}
	handler := ui.handler()
	if result := vmRequest(handler, http.MethodGet, "/vms", "", nil); result.Code != http.StatusConflict {
		t.Fatalf("VMs were accessible before enrollment: %d", result.Code)
	}
	ui.current = progress{Target: "demo@server.example.com", Stage: "ready"}
	first := fleetRequest(t, handler, http.MethodPost, "/vms", "alpha", "")
	if len(first) != 1 || first[0].State != "running" {
		t.Fatalf("create alpha: %+v", first)
	}
	both := fleetRequest(t, handler, http.MethodPost, "/vms", "beta", "")
	if len(both) != 2 || both[0].SSHCommand != "ssh -4 -p 2201 fleet@203.0.113.10" ||
		both[1].SSHCommand != "ssh -4 -p 2202 fleet@203.0.113.10" {
		t.Fatalf("unexpected SSH endpoints: %+v", both)
	}
	stopped := fleetRequest(t, handler, http.MethodPost, "/vms/alpha/stop", "", "")
	if stopped[0].State != "stopped" || stopped[0].SSHPort != first[0].SSHPort || stopped[1].State != "running" {
		t.Fatalf("stop alpha: %+v", stopped)
	}
	started := fleetRequest(t, handler, http.MethodPost, "/vms/alpha/start", "", "")
	if started[0] != first[0] {
		t.Fatalf("start alpha: %+v", started)
	}
	left := fleetRequest(t, handler, http.MethodPost, "/vms/alpha/delete", "", "")
	if len(left) != 1 || left[0].Name != "beta" {
		t.Fatalf("delete alpha: %+v", left)
	}
	newVMs := fleetRequest(t, handler, http.MethodPost, "/vms", "gamma", "")
	if newVMs[1].SSHPort != first[0].SSHPort {
		t.Fatalf("delete did not release the SSH port: %+v", newVMs)
	}
}

func TestVMRequestsRejectInvalidInputs(t *testing.T) {
	ui := installerUI{address: testAddress, fleet: newDemoFleet(), current: progress{Target: "test", Stage: "ready"}}
	handler := ui.handler()
	for _, tc := range []struct {
		path   string
		origin string
		body   url.Values
		status int
	}{
		{"/vms/alpha/delete", "https://other.example", nil, http.StatusForbidden},
		{"/vms", "http://" + testAddress, url.Values{"name": {"alpha"}, "public_key": {"not a public key"}}, http.StatusBadRequest},
		{"/vms/--all/delete", "http://" + testAddress, nil, http.StatusBadRequest},
		{"/vms/alpha/publish", "http://" + testAddress, nil, http.StatusNotFound},
	} {
		if result := vmRequest(handler, http.MethodPost, tc.path, tc.origin, tc.body); result.Code != tc.status {
			t.Errorf("%s: expected %d, got %d (%s)", tc.path, tc.status, result.Code, result.Body)
		}
	}
}

func fixturePublicKey() string {
	key := []byte{0, 0, 0, 11}
	key = append(key, "ssh-ed25519"...)
	key = append(key, 0, 0, 0, 32)
	key = append(key, make([]byte, 32)...)
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(key)
}

func TestIncusFleetOverSSH(t *testing.T) {
	root, _ := newFixture(t, debian, true)
	bin := filepath.Join(root, "bin")
	fixture, err := os.ReadFile("testdata/fleet-command.sh")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "vms"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ssh", "incus", "ip", "ss", "flock"} {
		if err := os.WriteFile(filepath.Join(bin, name), fixture, 0700); err != nil {
			t.Fatal(err)
		}
	}
	newDashboard := func() http.Handler {
		ui := installerUI{address: testAddress,
			fleet:   newIncusFleet(filepath.Join(bin, "ssh"), demoIPv4, "vm.example.com"),
			current: progress{Target: "root@metal.example", Stage: "ready"}}
		return ui.handler()
	}
	handler := newDashboard()
	key := fixturePublicKey()
	first := fleetRequest(t, handler, http.MethodPost, "/vms", "alpha", key+" comment with 'quotes'")
	both := fleetRequest(t, handler, http.MethodPost, "/vms", "beta", key)
	if len(first) != 1 || len(both) != 2 || first[0].SSHPort != 2203 || both[1].SSHPort != 2204 ||
		first[0].SSHCommand != "ssh -4 -p 2203 fleet@alpha.vm.example.com" {
		t.Fatalf("unexpected endpoint allocation: %+v, %+v", first, both)
	}
	config := fixtureFile(t, root, "vms/alpha/config")
	for _, line := range []string{`listen: "tcp:203.0.113.10:2203"`, `connect: "tcp:10.42.0.103:22"`,
		`nat: "true"`, `source: cloud-init:config`, `ssh_pwauth: false`, `- "` + key + `"`, "address: 10.42.0.103/24"} {
		if !strings.Contains(config, line) {
			t.Fatalf("VM config missing %q\n%s", line, config)
		}
	}
	if strings.Contains(config, "comment with") {
		t.Fatal("SSH key comment was passed to the host")
	}

	handler = newDashboard()
	reloaded := fleetRequest(t, handler, http.MethodGet, "/vms", "", "")
	if len(reloaded) != 2 || reloaded[0] != first[0] {
		t.Fatalf("inventory after reconnect: %+v", reloaded)
	}
	stopped := fleetRequest(t, handler, http.MethodPost, "/vms/alpha/stop", "", "")
	if stopped[0].State != "stopped" || stopped[0].SSHPort != first[0].SSHPort {
		t.Fatalf("stop alpha: %+v", stopped)
	}
	started := fleetRequest(t, handler, http.MethodPost, "/vms/alpha/start", "", "")
	if started[0] != first[0] {
		t.Fatalf("start alpha: %+v", started)
	}
	left := fleetRequest(t, handler, http.MethodPost, "/vms/alpha/delete", "", "")
	if len(left) != 1 || left[0].Name != "beta" {
		t.Fatalf("delete alpha: %+v", left)
	}

	writeFixture(t, root, "fail-start", "")
	result := vmRequest(handler, http.MethodPost, "/vms", "http://"+testAddress, url.Values{"name": {"gamma"}, "public_key": {key}})
	if result.Code != http.StatusBadGateway || !strings.Contains(result.Body.String(), "Created gamma, but it did not start") {
		t.Fatalf("expected boot error, got %d %s", result.Code, result.Body)
	}
	recoverable := fleetRequest(t, handler, http.MethodGet, "/vms", "", "")
	if len(recoverable) != 2 || recoverable[1].State != "stopped" || recoverable[1].SSHPort != 2203 {
		t.Fatalf("failed VM boot did not leave a recoverable VM with a stable port: %+v", recoverable)
	}
}
