package one

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

type credentialUpstream func(*http.Request) (*http.Response, error)

func (f credentialUpstream) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSharedCredentialAcrossMachines(t *testing.T) {
	e, server, owner := fixture(t)
	alpha := createVM(t, e, "alpha")
	beta := createVM(t, e, "beta")
	e.Config.Provider = "firecracker"
	const first, second = "first-test-value", "rotated-test-value"
	const host = "api.example.com"
	const registry = "/api/v1/credentials"
	const entry = registry + "/reader"

	call := func(method, path, match string, body any, want int) []byte {
		t.Helper()
		var b bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&b).Encode(body); err != nil {
				t.Fatal(err)
			}
		}
		r := httptest.NewRequest(method, "http://"+e.Config.Listen+path, &b)
		r.Header.Set("If-Match", match)
		r.Header.Set("Authorization", "Bearer "+owner)
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d", method, path, w.Code, want)
		}
		response := w.Body.String()
		if strings.Contains(response, first) || strings.Contains(response, second) || strings.Contains(response, "PRIVATE KEY") || strings.Contains(response, `"secret"`) {
			t.Fatal("management response exposed secret material")
		}
		return w.Body.Bytes()
	}

	if req(server, "GET", registry, e.Config.Listen, "", nil).Code != 401 {
		t.Fatal("registry exposed without owner auth")
	}
	create := newSharedCredential{Name: "reader", Host: host, Header: "X-Api-Key", Secret: first, GuestEnv: "READER_TOKEN"}
	var c sharedCredential
	if err := json.Unmarshal(call("POST", registry, "", create, 201), &c); err != nil || c.ID == "" {
		t.Fatal("missing credential identity")
	}
	call("POST", registry, "", create, 409)
	listMachines := func(want ...string) {
		t.Helper()
		var entries []sharedCredential
		if err := json.Unmarshal(call("GET", registry, "", nil, 200), &entries); err != nil || len(entries) != 1 || !slices.Equal(entries[0].Machines, want) {
			t.Fatal("incorrect machine links in registry")
		}
	}
	listMachines()
	grantURL := func(vm VM) string { return "/api/v1/vms/" + vm.Name + "/egress/" + host }
	grant := map[string]string{"credential": "reader", "credential_id": c.ID}
	call("PUT", grantURL(alpha), alpha.ID, map[string]string{"credential": "reader", "credential_id": "old-id"}, 409)
	policy := strings.TrimSuffix(grantURL(alpha), "/"+host)
	call("HEAD", policy, "", nil, 200)
	call("HEAD", policy, alpha.ID, nil, 200)
	if states, err := records[egressSync](e.Store, "egress-sync"); err != nil || len(states) != 0 {
		t.Fatal("read-only policy request queued a guest write")
	}
	call("PUT", strings.TrimSuffix(grantURL(alpha), host)+"other.example.com", alpha.ID, grant, 400)
	call("PUT", grantURL(alpha), alpha.ID, map[string]string{"credential": "reader", "header": "Authorization"}, 400)
	call("PUT", grantURL(alpha), alpha.ID, map[string]string{"credential": "reader", "secret": first}, 400)
	call("PUT", grantURL(alpha), alpha.ID, map[string]string{"credential": "missing"}, 404)
	// Old clients specifying a narrower grant must not silently create a host-wide one.
	call("PUT", grantURL(alpha), alpha.ID, map[string]any{"credential": "reader", "method": "GET", "paths": []string{"/alpha"}}, 400)

	// Replace an existing inline grant. Its old upstream value must leave the grant.
	call("PUT", grantURL(alpha), alpha.ID, map[string]string{"header": "X-Api-Key", "secret": "old-inline"}, 200)
	call("PUT", grantURL(alpha), alpha.ID, grant, 200)
	call("PUT", grantURL(beta), beta.ID, grant, 200)
	listMachines("alpha", "beta")
	checkEnv := func(vm VM, want string) {
		t.Helper()
		entries, err := e.enrollments(vm.ID)
		if err != nil || len(entries) != 1 || entries[0].GuestEnv != want {
			t.Fatalf("wrong environment for %s, want %q", vm.Name, want)
		}
	}
	checkEnv(alpha, "READER_TOKEN")
	call("PATCH", entry, c.ID, map[string]string{"guest_env": "BAD=NAME"}, 400)
	call("PATCH", entry, c.ID, map[string]string{"guest_env": "PATH"}, 400)
	call("PATCH", entry, "stale", map[string]string{"guest_env": "RENAMED"}, 409)
	other := strings.TrimSuffix(grantURL(beta), host) + "other.example.com"
	inline := map[string]string{"secret": "test-inline", "header": "Authorization", "guest_env": "READER_TOKEN"}
	call("PUT", other, beta.ID, inline, 409)
	inline["guest_env"] = "OTHER_TOKEN"
	call("PUT", other, beta.ID, inline, 200)
	call("PATCH", entry, c.ID, map[string]string{"guest_env": "OTHER_TOKEN"}, 409)
	checkEnv(alpha, "READER_TOKEN")
	call("DELETE", other, beta.ID, nil, 200)
	for _, variable := range []string{"", "GITHUB_TOKEN"} {
		call("PATCH", entry, c.ID, map[string]string{"guest_env": variable}, 200)
		checkEnv(alpha, variable)
		checkEnv(beta, variable)
	}
	var grants []egressGrant
	for _, vm := range []VM{alpha, beta} {
		var row storedGrant
		if err := e.Store.Get("egress", vm.ID+"/"+host, &row); err != nil || row.Credential != c.Name || row.Secret != "" {
			t.Fatal("grant must store a reference only")
		}
		g, err := e.Store.grantForUpdate(vm.ID + "/" + host)
		if err != nil {
			t.Fatal(err)
		}
		grants = append(grants, g)
	}
	if grants[0].Placeholder == grants[1].Placeholder || grants[0].CA == grants[1].CA {
		t.Fatal("machines share guest enrollment material")
	}
	expected := first
	var upstreamCalls int
	gateway := egressGateway{e.Store, credentialUpstream(func(r *http.Request) (*http.Response, error) {
		upstreamCalls++
		if r.URL.Scheme != "https" || r.Host != host || r.Header.Get("X-Api-Key") != expected {
			t.Fatal("incorrect upstream credential or destination")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})}
	send := func(vm VM, path, placeholder string, want int) {
		t.Helper()
		r := httptest.NewRequest("GET", "/"+path, nil)
		r.Host = host
		r.RemoteAddr = vm.IP + ":3210"
		r.TLS = &tls.ConnectionState{ServerName: host}
		r.Header.Set("X-Api-Key", placeholder)
		w := httptest.NewRecorder()
		gateway.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("gateway for %s: got %d, want %d", vm.Name, w.Code, want)
		}
	}
	send(alpha, "alpha", grants[0].Placeholder, 200)
	send(beta, "beta", grants[1].Placeholder, 200)
	send(beta, "beta", grants[0].Placeholder, 403)
	send(alpha, "beta", grants[0].Placeholder, 200)
	call("DELETE", entry, c.ID, nil, 409)
	call("PUT", entry, "stale", map[string]string{"secret": second}, 409)
	call("PUT", entry, c.ID, map[string]string{"secret": second}, 200)
	expected = second
	send(alpha, "alpha", grants[0].Placeholder, 200)
	send(beta, "beta", grants[1].Placeholder, 200)
	call("DELETE", grantURL(alpha), alpha.ID, nil, 200)
	listMachines("beta")
	send(alpha, "alpha", grants[0].Placeholder, 403)
	send(beta, "beta", grants[1].Placeholder, 200)
	if upstreamCalls != 6 {
		t.Fatal("incorrect number of allowed requests")
	}

	// Deleting the last linked machine releases its grant, leaving the reusable credential.
	if err := e.Store.Finish(beta, Operation{}, true); err != nil {
		t.Fatal(err)
	}
	listMachines()
	call("DELETE", entry, c.ID, nil, 200)
	call("GET", entry, "", nil, 404)
	call("POST", registry, "", create, 201)
	call("DELETE", entry, c.ID, nil, 409)
}
