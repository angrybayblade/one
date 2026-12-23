package one

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"metalfleet/installer"
)

func manifestFor(files releaseFiles) releaseManifest {
	m := releaseManifest{Version: "0.10.0", Platform: runtime.GOOS + "-" + runtime.GOARCH, Archive: digestBytes([]byte("archive")), Runtime: digestBytes([]byte("runtime")), Files: map[string]releaseFile{}}
	var lines []string
	for name, b := range files {
		f := releaseFile{digestBytes(b), int64(len(b))}
		m.Files[name] = f
		if strings.HasPrefix(name, "web/") {
			lines = append(lines, f.SHA+"  web/out/"+strings.TrimPrefix(name, "web/")+"\n")
		}
	}
	slices.Sort(lines)
	m.Build = digestBytes([]byte(strings.Join(lines, "")))
	return m
}

func sampleFiles() releaseFiles {
	files := releaseFiles{"one": []byte("ok")}
	for _, route := range []string{"", "machines/", "machines/_machine/", "settings/", "activity/", "network/"} {
		files["web/"+route+"index.html"] = []byte("html")
	}
	return files
}
func TestUpdateReleaseVerification(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := manifestFor(sampleFiles())
	m.Platform = "linux-arm64"
	raw, _ := json.Marshal(releaseIndex{m.Version, map[string]releaseManifest{m.Platform: m}})
	sig := ed25519.Sign(priv, raw)
	for _, tc := range []struct {
		version, platform string
		sig               []byte
		ok                bool
	}{
		{"", "linux-arm64", sig, true}, {"0.10.0", "linux-arm64", sig, true}, {"0.9.0", "linux-arm64", sig, false},
		{"", "linux-amd64", sig, false}, {"", "linux-arm64", nil, false},
	} {
		if _, err := verifyIndex(pub, raw, tc.sig, tc.version, tc.platform); (err == nil) != tc.ok {
			t.Errorf("verify %s %s: %v", tc.version, tc.platform, err)
		}
	}
	if _, err := verifyIndex(pub, append(raw, ' '), sig, "", "linux-arm64"); err == nil {
		t.Fatal("modified signed index accepted")
	}
	if !olderRelease("0.9.1", "0.10.0") || olderRelease("1.0.0", "0.10.0") {
		t.Fatal("incorrect version order")
	}
	for _, member := range []string{"one-linux-arm64/../one", "one-linux-amd64/one", "one-linux-arm64/one"} {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		if err := tw.WriteHeader(&tar.Header{Name: member, Size: 2, Mode: 0755}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte("ok"))
		tw.Close()
		gz.Close()
		files, err := readBundle(&buf, m)
		if (err == nil && string(files["one"]) == "ok") != (member == "one-linux-arm64/one") {
			t.Fatal(member, err)
		}
	}
}

func TestUpdateOptions(t *testing.T) {
	for _, args := range []string{"update --self --bundle foo", "update --allow-unsigned", "update --host=", "rollback --config=", "update --version=", "update --bundle=", "update machine", "update --host -x", "update --self --host a", "update --config fleet.json --host a", "update --version ../../bad", "update --bundle foo --version 1.2.3", "rollback --self", "rollback --bundle foo"} {
		if err := RunCLI(t.Context(), strings.Fields(args), io.Discard, io.Discard); err == nil {
			t.Errorf("accepted %s", args)
		}
	}
	t.Setenv("ONE_RELEASE_PUBLIC_KEY", filepath.Join(t.TempDir(), "missing"))
	if err := RunCLI(t.Context(), []string{"update", "--check", "--self"}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "trusted release key") {
		t.Fatal(err)
	}
	for _, p := range []string{"web/../one", "web/other\nfile", "/web/index.html", "web/a b", "config.json", "web/a/../../config.json"} {
		if validUpdatePath(p) {
			t.Errorf("allowed %q", p)
		}
	}
}

type testReleaseHTTP struct {
	assets map[string][]byte
	calls  []string
}

func (r *testReleaseHTTP) RoundTrip(req *http.Request) (*http.Response, error) {
	name := path.Base(req.URL.Path)
	r.calls = append(r.calls, name)
	b, ok := r.assets[name]
	if !ok {
		return nil, fmt.Errorf("unexpected request %q", name)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(b))}, nil
}

type updateCallback func()

func (f updateCallback) Write(p []byte) (int, error) { f(); return len(p), nil }

func compressedCLI(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAtomicSelfUpdate(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "one")
	if err := os.WriteFile(file, []byte("original"), 0700); err != nil {
		t.Fatal(err)
	}
	managed := filepath.Join(dir, ".one-vz", "releases", "server", "one")
	writeUpdateFile(t, managed, "original")
	opts := updateOptions{self: true, check: true}
	if err := updateExecutable(t.Context(), managed, opts, io.Discard); err == nil || !strings.Contains(err.Error(), "managed") {
		t.Fatal(err)
	}
	files := sampleFiles()
	m := manifestFor(files)
	src := dir + "/candidate.go"
	writeUpdateFile(t, src, fmt.Sprintf(`package main
import("fmt";"os")
func main(){if os.Args[2]=="--release"{fmt.Println(%q)}else{fmt.Println("pool-v1")}}`, m.identity()))
	if b, err := exec.CommandContext(t.Context(), "go", "build", "-o", dir+"/candidate", src).CombinedOutput(); err != nil {
		t.Fatal(err, string(b))
	}
	data, err := os.ReadFile(dir + "/candidate")
	if err != nil {
		t.Fatal(err)
	}
	files["one"] = data
	m = manifestFor(files)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	writeUpdateFile(t, dir+"/key", string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})))
	t.Setenv("ONE_RELEASE_PUBLIC_KEY", dir+"/key")
	feed := &testReleaseHTTP{assets: map[string][]byte{}}
	saved := http.DefaultTransport
	http.DefaultTransport = feed
	defer func() { http.DefaultTransport = saved }()
	sign := func(index releaseManifest) {
		raw, _ := json.Marshal(releaseIndex{index.Version, map[string]releaseManifest{index.Platform: index}})
		feed.assets["one-release.json"] = raw
		feed.assets["one-release.json.sig"] = ed25519.Sign(priv, raw)
	}
	sign(m)
	run := func(out io.Writer) error { return updateExecutable(t.Context(), file, opts, out) }
	if err := run(io.Discard); err != nil || len(feed.calls) != 2 {
		t.Fatal("metadata preview", err, feed.calls)
	}
	opts.check = false
	asset := "one-cli-" + m.Platform + ".gz"
	feed.assets[asset] = compressedCLI(t, data[:len(data)-1])
	if err := run(io.Discard); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatal("accepted truncated CLI", err)
	}
	feed.assets[asset] = compressedCLI(t, data)
	for _, field := range []string{"version", "runtime"} {
		wrong := m
		if field == "version" {
			wrong.Version = "0.11.0"
		} else {
			wrong.Runtime = digestBytes(nil)
		}
		sign(wrong)
		if err := run(io.Discard); err == nil || !strings.Contains(err.Error(), "--release") {
			t.Fatal("mislabeled release", err)
		}
	}
	sign(m)
	if got, _ := os.ReadFile(file); string(got) != "original" {
		t.Fatal("overwrote original")
	}
	fired := false
	err = run(updateCallback(func() {
		if fired {
			return
		}
		fired = true
		if e := run(io.Discard); e == nil || !strings.Contains(e.Error(), "lock") {
			t.Fatal("concurrent update", e)
		}
		writeUpdateFile(t, dir+"/other", "newer")
		if err := os.Rename(dir+"/other", file); err != nil {
			t.Fatal(err)
		}
	}))
	if err == nil || !strings.Contains(err.Error(), "changed during") {
		t.Fatal("stale plan", err)
	}
	if b, _ := os.ReadFile(file); string(b) != "newer" {
		t.Fatal("overwrote newer executable")
	}
	if err := os.Chmod(file, 0700); err != nil {
		t.Fatal(err)
	}
	if err := run(io.Discard); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(file); !bytes.Equal(got, data) {
		t.Fatal("missing update")
	}
	if stat, err := os.Stat(file); err != nil || stat.Mode().Perm() != 0700 {
		t.Fatal("permissions changed")
	}
	feed.calls = nil
	if err := run(io.Discard); err != nil || len(feed.calls) != 2 {
		t.Fatal("no-op download", err, feed.calls)
	}
}

func TestDashboardCompleteness(t *testing.T) {
	files := sampleFiles()
	m := manifestFor(files)
	if err := m.validate(m.Platform); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeUpdateFile(t, dir+"/one", "ok")
	writeUpdateFile(t, dir+"/web/index.html", "html")
	if _, err := m.fetch(t.Context(), dir); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatal("accepted index-only release", err)
	}
	files["web/index.html"] = []byte(`<script src="/_next/a.js?v=1"></script>`)
	if validateDashboard(files) == nil {
		t.Fatal("accepted missing chunk")
	}
	files["web/_next/a.js"] = []byte("js")
	if err := validateDashboard(files); err != nil {
		t.Fatal(err)
	}
	m = manifestFor(files)
	delete(m.Files, "web/_next/a.js")
	if m.validate(m.Platform) == nil {
		t.Fatal("accepted modified file list")
	}
}

func TestUpdateDrain(t *testing.T) {
	e, s, owner := fixture(t)
	e.Config.DataDir = t.TempDir()
	if err := os.Mkdir(filepath.Join(e.Config.DataDir, "update.hold"), 0700); err != nil {
		t.Fatal(err)
	}
	if r := req(s, "POST", "/api/v1/vms", e.Config.Listen, owner, map[string]string{"name": "demo"}); r.Code != http.StatusServiceUnavailable {
		t.Fatal(r.Code)
	}
	if r := req(s, "GET", "/healthz", e.Config.Listen, "", nil); r.Code != 200 {
		t.Fatal(r.Code)
	}
}

func writeUpdateFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}
}

// Exercise the actual inventory, transfer, lock, switch, health and rollback script
// against disposable releases. Never call the system's service manager or network.
func TestIncrementalRollout(t *testing.T) {
	for _, provider := range []string{"incus", "firecracker", "qemu", "vz"} {
		t.Run(provider, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			root := home + "/.one-vz"
			old := root + "/releases/initial"
			config := home + "/etc/one/config.json"
			plat := "Linux x86_64"
			if provider == "vz" {
				plat = "Darwin arm64"
				config = old + "/config.json"
			}
			writeUpdateFile(t, config, fmt.Sprintf(`{"data_dir":%q,"assets":%q,"provider":%q,"domain":"one.example","ssh_mode":"tunnel","https_port":443,"public_ip":"127.0.0.1"}`, root+"/data", root+"/current/web", provider))
			writeUpdateFile(t, home+"/etc/one/installer-owned", "")
			writeUpdateFile(t, root+"/data/state", "unchanged")
			writeUpdateFile(t, old+"/endpoint", "endpoint")
			writeUpdateFile(t, old+"/Caddyfile", "untouched")
			writeUpdateFile(t, old+"/controller.plist", "launchd")
			writeUpdateFile(t, old+"/org.one.vz.gateway.plist", "gateway")
			writeUpdateFile(t, home+"/Library/LaunchAgents/org.one.vz.gateway.plist", "gateway")
			binary := "#!/bin/sh\ncase \"$2\" in --deployment-protocol) echo pool-v1;; --runtime-id) echo same;; --release) echo test-release;; *) echo 'one 0.1.0';; esac\n"
			writeUpdateFile(t, old+"/one", binary)
			writeUpdateFile(t, old+"/web/index.html", "v1")
			writeUpdateFile(t, old+"/web/stale.js", "old")
			writeUpdateFile(t, old+"/web/unchanged.txt", "same")
			want := releaseFiles{"one": []byte(binary + "# dashboard\n"), "web/unchanged.txt": []byte("same"), "web/index.html": []byte("v2"), "web/_next/a.js": []byte("hello")}
			if provider == "incus" {
				want["one"] = bytes.ReplaceAll(want["one"], []byte("echo same"), []byte("echo different"))
			}
			if provider == "firecracker" || provider == "qemu" {
				driver := "#!/bin/sh\necho '{\"version\":1,\"result\":{\"warm_pool\":true}}'\n"
				writeUpdateFile(t, old+"/providers/"+provider+"/driver", driver)
				writeUpdateFile(t, old+"/providers/"+provider+"/egress-guest.py", "guest")
				want["linuxvm/driver.py"] = []byte(driver + "# next\n")
				want["linuxvm/egress-guest.py"] = []byte("guest")
			}
			if err := os.Symlink(old, root+"/current"); err != nil {
				t.Fatal(err)
			}
			script := strings.NewReplacer("/opt/one", root, "/etc/one", home+"/etc/one", "/var/lib/one", root+"/data", "/usr/sbin/lsof", "fake_lsof").Replace(string(installer.Update))
			if runtime.GOOS == "darwin" {
				script = strings.ReplaceAll(script, "mv -Tf", "mv -fh")
			} else {
				script = strings.ReplaceAll(script, "mv -fh", "mv -Tf")
			}
			mocks := `
uname(){ echo "$PLATFORM"; }
id(){ echo 0; }
ss(){ :; }
netstat(){ echo "tcp4 0 0 127.0.0.1.443 *.* LISTEN"; }
sleep(){ :; }
plutil(){ python3 -c 'import sys,json;print(json.load(open(sys.argv[1]))[sys.argv[2]])' "$4" "$2"; }
launchctl(){
    if [ "$1" = list ]; then
        if [ ! -f "$HOME/offline" ]; then echo "123 0 org.one.vz.gateway"; fi
        return 0
    fi
    if [ -f "$HOME/offline" ]; then
        case "$*" in kickstart*gateway|print*gateway) return 1;; esac
    fi
    echo "$*" >> "$HOME/restarts"
}
systemctl(){ if [ -f "$HOME/interrupt" ]; then kill -KILL "$$"; fi; echo "$*" >> "$HOME/restarts"; }
fake_lsof(){ echo f5; if [ -f "$HOME/busy" ]; then echo f6; fi; }
sqlite3(){ echo 0; }
curl(){
    if [ -f "$HOME/fail" ] && [ "$(readlink "$root/current")" != "$root/releases/initial" ]; then return 1; fi
    cp "$root/current/web/index.html" "$stage/index"
}
`
			cmd := exec.Command("python3", "-c", `import sqlite3,sys;sqlite3.connect(sys.argv[1]).execute("CREATE TABLE records(kind TEXT,data TEXT)")`, root+"/data/one.db")
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatal(string(b), err)
			}
			run := func(mode string, input []byte, success bool) []byte {
				t.Helper()
				c := exec.CommandContext(t.Context(), "sh", "-c", mocks+script, "one-update", mode)
				c.Env = append(os.Environ(), "HOME="+home, "PLATFORM="+plat)
				c.Dir = home
				c.Stdin = bytes.NewReader(input)
				var log bytes.Buffer
				c.Stderr = &log
				b, err := c.Output()
				if (err == nil) != success {
					t.Fatalf("%s: %v %s %s", mode, err, b, log.String())
				}
				return b
			}
			before := run("inspect", nil, true)
			h, err := parseInventory(before)
			if err != nil {
				t.Fatal(err, string(before))
			}
			plan, err := h.plan(manifestFor(want), io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			buf, err := plan.archive(want, before, "test-release")
			if err != nil {
				t.Fatal(err)
			}
			gz, _ := gzip.NewReader(bytes.NewReader(buf.Bytes()))
			tr := tar.NewReader(gz)
			for {
				hd, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if hd.Name == "patch/web/unchanged.txt" || strings.HasSuffix(hd.Name, "egress-guest.py") {
					t.Fatal("transferred unchanged file")
				}
			}
			gz.Close()
			if provider == "vz" {
				// In-flight provisioning holds a shared work lock before the journal appears.
				done, ok := (Config{DataDir: root + "/data"}).beginWork()
				if !ok {
					t.Fatal("work unexpectedly paused")
				}
				run("apply", buf.Bytes(), false)
				done()
				wrong, err := plan.archive(want, before, "wrong-release")
				if err != nil {
					t.Fatal(err)
				}
				run("apply", wrong.Bytes(), false)
				writeUpdateFile(t, home+"/busy", "")
				run("apply", buf.Bytes(), false)
				for _, name := range []string{home + "/restarts", root + "/data/update.hold", root + "/install.lock"} {
					if _, err := os.Stat(name); !os.IsNotExist(err) {
						t.Fatalf("busy host left %s", name)
					}
				}
				if err := os.Remove(home + "/busy"); err != nil {
					t.Fatal(err)
				}
				writeUpdateFile(t, home+"/fail", "")
				run("apply", buf.Bytes(), false)
				if got, _ := os.Readlink(root + "/current"); got != old {
					t.Fatal("automatic rollback failed")
				}
				if err := os.Remove(home + "/fail"); err != nil {
					t.Fatal(err)
				}
			}
			run("apply", buf.Bytes(), true)
			run("apply", buf.Bytes(), false) // stale plan
			after := run("inspect", nil, true)
			updated, err := parseInventory(after)
			if err != nil {
				t.Fatal(err)
			}
			if patch, err := updated.plan(manifestFor(want), io.Discard); err != nil || patch != nil {
				t.Fatal("expected no-op", err)
			}
			revert := run("inspect-rollback", nil, true)
			if provider == "vz" {
				run("preview", before, false)
				writeUpdateFile(t, old+"/Caddyfile", "drift")
				run("preview", revert, false)
				writeUpdateFile(t, old+"/Caddyfile", "untouched")
				writeUpdateFile(t, old+"/one", "#!/bin/sh\ntouch \"$HOME/unverified\"\n")
				run("rollback", revert, false)
				if _, err := os.Stat(home + "/unverified"); !os.IsNotExist(err) {
					t.Fatal("ran unverified rollback binary")
				}
				writeUpdateFile(t, old+"/one", binary)
			}
			run("preview", revert, true)
			run("rollback", revert, true)
			if !bytes.Equal(before, run("inspect", nil, true)) {
				t.Fatal("rollback did not restore inventory")
			}
			if state, _ := os.ReadFile(root + "/data/state"); string(state) != "unchanged" {
				t.Fatal("guest state changed")
			}
			if calls, _ := os.ReadFile(home + "/restarts"); len(calls) == 0 || strings.Contains(string(calls), "gateway") != (provider == "incus") {
				t.Fatalf("unexpected restarts %q", calls)
			}
			if provider == "vz" {
				run("apply", buf.Bytes(), true)
				writeUpdateFile(t, root+"/current/one", "#!/bin/sh\ntouch \"$HOME/broken-ran\"\nexit 1\n")
				writeUpdateFile(t, home+"/offline", "")
				recovery := run("inspect-rollback", nil, true)
				run("preview", recovery, true)
				run("rollback", recovery, true)
				if calls, _ := os.ReadFile(home + "/restarts"); !strings.Contains(string(calls), "bootstrap gui/0 ") {
					t.Fatal("offline agent was not reloaded")
				}
				if _, err := os.Stat(home + "/broken-ran"); !os.IsNotExist(err) {
					t.Fatal("executed broken current release")
				}
			}
			if provider == "incus" {
				writeUpdateFile(t, home+"/interrupt", "")
				run("apply", buf.Bytes(), false)
				if err := os.Remove(home + "/interrupt"); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(root + "/data/update.hold"); err != nil {
					t.Fatal("missing recovery journal", err)
				}
				run("inspect", nil, false)
				run("rollback", run("inspect-rollback", nil, true), true)
				if !bytes.Equal(before, run("inspect", nil, true)) {
					t.Fatal("interrupted activation recovery failed")
				}
				for i := 0; i < 3; i++ {
					live := run("inspect", nil, true)
					inv, e := parseInventory(live)
					if e != nil {
						t.Fatal(e)
					}
					want["web/index.html"] = []byte(fmt.Sprint(i))
					next, e := inv.plan(manifestFor(want), io.Discard)
					if e != nil {
						t.Fatal(e)
					}
					payload, e := next.archive(want, live, "test-release")
					if e != nil {
						t.Fatal(e)
					}
					run("apply", payload.Bytes(), true)
				}
				dirs, _ := filepath.Glob(root + "/releases/rollout.*")
				if len(dirs) != 2 {
					t.Fatal("retained", dirs)
				}
				run("rollback", run("inspect-rollback", nil, true), true)
			}
		})
	}
}

// Exercise the actual release builder output before the signing job. No
// published key or external network is required, even for foreign platforms.
func TestReleaseArtifacts(t *testing.T) {
	dir := os.Getenv("ONE_TEST_RELEASE_DIR")
	if dir == "" {
		t.Skip("requires make release output")
	}
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	raw := read("one-release.json")
	if len(raw) > manifestLimit {
		t.Fatal("release index too large")
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sig := ed25519.Sign(priv, raw)
	for _, platform := range []string{"linux-amd64", "linux-arm64", "darwin-arm64"} {
		t.Run(platform, func(t *testing.T) {
			m, err := verifyIndex(pub, raw, sig, os.Getenv("ONE_RELEASE_VERSION"), platform)
			if err != nil {
				t.Fatal(err)
			}
			name := "one-" + platform
			opts := updateOptions{InstallOptions: InstallOptions{Bundle: filepath.Join(dir, name)}}
			local, err := releaseInfo(t.Context(), opts, platform, "", io.Discard)
			if err != nil || local.identity() != m.identity() {
				t.Fatal("identity", err)
			}
			if _, err = m.fetch(t.Context(), opts.Bundle); err != nil {
				t.Fatal(err)
			}
			archive := name + ".tar.gz"
			cli := "one-cli-" + platform + ".gz"
			transport := &testReleaseHTTP{assets: map[string][]byte{archive: read(archive), cli: read(cli)}}
			original := http.DefaultTransport
			http.DefaultTransport = transport
			defer func() { http.DefaultTransport = original }()
			files, err := m.fetch(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			var b bytes.Buffer
			if err := receive(t.Context(), releaseURL+cli, m.Files["one"].Size, &b, true); err != nil || !bytes.Equal(b.Bytes(), files["one"]) {
				t.Fatal("CLI differs from server", err)
			}
			if platform == runtime.GOOS+"-"+runtime.GOARCH {
				if err := checkCandidate(t.Context(), filepath.Join(dir, name, "one"), m); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// The installer is a standalone POSIX script. Only substitute curl and the
// published public key. The platform detection and signature checks are real.
func TestCurlInstaller(t *testing.T) {
	m := manifestFor(sampleFiles())
	if m.Platform != "linux-arm64" && m.Platform != "linux-amd64" && m.Platform != "darwin-arm64" {
		t.Skip("no CLI artifact")
	}
	e, s, _ := fixture(t)
	w := req(s, "GET", "/install.sh", e.Config.Listen, "", nil)
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), installer.CLI) {
		t.Fatal("wrong installer response")
	}
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	key := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
	script := strings.Replace(w.Body.String(), "MCowBQYDK2VwAyEARmuBdjoP9Y7u4/5JiVohNUgp2oSKgs6hINrUl5nX3Es=", strings.Split(string(key), "\n")[1], 1)
	root := t.TempDir()
	t.Setenv("ONE_BIN_DIR", root+"/bin")
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", root+"/.config")
	t.Setenv("PATH", root+":"+os.Getenv("PATH"))
	write := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("curl", []byte(`#!/bin/sh
set -eu
while [ "$1" != "-o" ]; do shift; done
case "$3" in
    https://github.com/angrybayblade/one/releases/latest/download/one-release.json*) ;;
    https://github.com/angrybayblade/one/releases/download/"$TEST_VERSION"/one-cli-*.gz) ;;
    *) exit 1 ;;
esac
cp "$HOME/$(basename "$3")" "$2"
`))
	index, _ := json.Marshal(releaseIndex{m.Version, map[string]releaseManifest{m.Platform: m}})
	write("one-release.json.sig", ed25519.Sign(private, index))
	zip := func(data string) {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		io.WriteString(gz, data)
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		write("one-cli-"+m.Platform+".gz", buf.Bytes())
	}
	run := func(want string, success bool) {
		t.Helper()
		cmd := exec.Command("sh")
		cmd.Stdin = strings.NewReader(script)
		output, err := cmd.CombinedOutput()
		if bytes.Contains(output, []byte("OpenSSL 3 or newer is required")) && runtime.GOOS == "darwin" {
			t.Skip(string(output))
		}
		if (err == nil) != success || !bytes.Contains(output, []byte(want)) {
			t.Fatalf("%v %s", err, output)
		}
		if !success && want != "already exists" {
			if _, err = os.Stat(root + "/bin/one"); !os.IsNotExist(err) {
				t.Fatal("unverified CLI installed")
			}
		}
	}
	t.Setenv("TEST_VERSION", m.Version)
	write("one-release.json", append(index, ' '))
	zip("ok")
	run("Invalid release signature", false)
	write("one-release.json", index)
	zip("bad")
	run("CLI checksum mismatch", false)
	zip("ok")
	run("Installed One 0.10.0", true)
	run("already exists", false)
	got, err := os.ReadFile(root + "/bin/one")
	if err != nil || string(got) != "ok" {
		t.Fatal("wrong binary", err)
	}
	t.Setenv("ONE_RELEASE_PUBLIC_KEY", "")
	trusted, err := releaseKey()
	if err != nil || !bytes.Equal(trusted, pub) {
		t.Fatal("future self-update pin missing", err)
	}
	// CI additionally exercises the exact compressed CLI and release index
	// that will ship, without giving build jobs the production signing key.
	if dir := os.Getenv("ONE_TEST_RELEASE_DIR"); dir != "" {
		raw, err := os.ReadFile(filepath.Join(dir, "one-release.json"))
		if err != nil {
			t.Fatal(err)
		}
		sig := ed25519.Sign(private, raw)
		release, err := verifyIndex(pub, raw, sig, os.Getenv("ONE_RELEASE_VERSION"), m.Platform)
		if err != nil {
			t.Fatal(err)
		}
		name := "one-cli-" + m.Platform + ".gz"
		compressed, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		write(name, compressed)
		write("one-release.json", raw)
		write("one-release.json.sig", sig)
		t.Setenv("ONE_BIN_DIR", root+"/release-bin")
		t.Setenv("TEST_VERSION", release.Version)
		run("Installed One "+release.Version, true)
		if err := checkCandidate(t.Context(), root+"/release-bin/one", release); err != nil {
			t.Fatal(err)
		}
	}
}
