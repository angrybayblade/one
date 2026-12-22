package one

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"

	"path"

	"regexp"

	"slices"
	"strings"

	"metalfleet/installer"
)

type updateOptions struct {
	InstallOptions
	check, self, rollback, allowUnsigned bool
	version                              string
}

func updateCLI(ctx context.Context, args []string, out, log io.Writer) error {
	o := updateOptions{rollback: args[0] == "rollback"}
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(log)
	config := f.String("config", "", "existing deployment JSON")
	f.StringVar(&o.Host, "host", "", "installed SSH host")
	f.BoolVar(&o.check, "check", false, "preview without changing the installation")
	if !o.rollback {
		f.StringVar(&o.Bundle, "bundle", "", "trusted local platform bundle directory")
		f.StringVar(&o.version, "version", "", "published release version (default latest)")
		f.BoolVar(&o.allowUnsigned, "allow-unsigned", false, "trust an unsigned local CLI bundle")
		f.BoolVar(&o.self, "self", false, "update this workstation CLI only")
	}
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	var empty string
	f.Visit(func(v *flag.Flag) {
		if strings.TrimSpace(v.Value.String()) == "" {
			empty = v.Name
		}
	})
	if empty != "" {
		return fmt.Errorf("--%s cannot be empty", empty)
	}
	if o.allowUnsigned && (!o.self || o.Bundle == "") {
		return errors.New("--allow-unsigned requires --self --bundle DIR")
	}
	if o.self && o.Bundle != "" && !o.allowUnsigned {
		return errors.New("unsigned CLI bundle requires explicit --allow-unsigned")
	}
	if f.NArg() != 0 {
		return errors.New("updates take no VM name or positional arguments")
	}
	if *config != "" && o.Host != "" {
		return errors.New("select one target with --config or --host")
	}
	if o.self && (*config != "" || o.Host != "") {
		return errors.New("--self cannot target a host")
	}
	if *config != "" {
		// Deployment files may refer to an old unsigned installer bundle.
		// Only an explicit --bundle flag may select a local update.
		bundle := o.Bundle
		if err := o.loadDefaults(*config); err != nil {
			return err
		}
		o.Bundle = bundle
		if o.Host == "" {
			return errors.New("deployment config requires an SSH host")
		}
	}
	if o.version != "" && (o.Bundle != "" || !releaseVersion.MatchString(o.version)) {
		return errors.New("use --version X.Y.Z for a published release or --bundle DIR for a local build")
	}
	if o.self {
		return selfUpdate(ctx, o, out)
	}
	if o.Host == "" {
		if os.Getenv("ONE_ENDPOINT") != "" {
			return errors.New("ONE_ENDPOINT selects an API endpoint, specify --host or --config for deployment operations")
		}
		p, err := readProfile()
		if err != nil || p.Host == "" {
			return errors.New("no deployment host in profile; supply --host or --config")
		}
		o.Host, o.Domain = p.Host, p.Domain
	}
	if !sshTarget.MatchString(o.Host) {
		return errors.New("invalid deployment SSH host")
	}
	run := func(mode string, in io.Reader) ([]byte, error) {
		cmd := "set --; if [ \"$(uname -s)\" = Linux ] && [ \"$(id -u)\" != 0 ]; then set -- sudo -n; fi; " +
			"exec \"$@\" sh -c " + quote(string(installer.Update)) + " one-update " + mode
		return remote(ctx, o.Host, cmd, in, log)
	}
	inspect := "inspect"
	if o.rollback {
		inspect = "inspect-rollback"
	}
	raw, err := run(inspect, nil)
	if err != nil {
		return err
	}
	host, err := parseInventory(raw)
	if err != nil {
		return err
	}
	if (o.Domain != "" && host.domain != o.Domain) || (o.Provider != "" && host.provider != o.Provider) ||
		(o.PublicIP != "" && host.address != o.PublicIP) || (o.HTTPSPort != 0 && host.port != fmt.Sprint(o.HTTPSPort)) ||
		(o.SSHMode != "" && o.SSHMode != "auto" && host.mode != o.SSHMode) {
		return errors.New("deployment target differs from installed endpoint, provider or SSH mode")
	}
	fmt.Fprintf(out, "%s  %s  %s  %s  %s\n", o.Host, host.domain, host.provider, host.platform, host.version)
	if o.rollback {
		mode := "rollback"
		if o.check {
			mode = "preview"
		}
		result, err := run(mode, bytes.NewReader(raw))
		out.Write(result)
		return err
	}
	m, err := releaseInfo(ctx, o, host.platform, strings.TrimPrefix(host.version, "one "), out)
	if err != nil {
		return err
	}
	plan, err := host.plan(m, out)
	if err != nil {
		return err
	}
	// Local previews validate the actual folder. Published previews need only the signed index.
	var files releaseFiles
	if o.Bundle != "" || (!o.check && plan != nil) {
		files, err = m.fetch(ctx, o.Bundle)
		if err != nil {
			return err
		}
	}
	if plan == nil || o.check {
		return nil
	}
	patch, err := plan.archive(files, raw, m.identity())
	if err != nil {
		return err
	}
	result, err := run("apply", patch)
	out.Write(result)
	return err
}

type inventory struct {
	platform, provider, domain, version string
	address, port, mode                 string
	hashes                              map[string]string
}

var digestPattern = regexp.MustCompile("^[a-f0-9]{64}$")
var updateName = regexp.MustCompile(`^[a-zA-Z0-9_./!$@+-]+$`)

func digestBytes(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func parseInventory(raw []byte) (inventory, error) {
	var h inventory
	header, body, ok := strings.Cut(string(raw), "\n")
	fields := strings.Split(header, "\t")
	if !ok || len(fields) != 9 || !ValidDomain(fields[2]) || !digestPattern.MatchString(fields[8]) {
		return h, errors.New("invalid installed release inventory")
	}
	h.platform, h.provider, h.domain, h.version = fields[0], fields[1], fields[2], fields[3]
	h.address, h.port, h.mode = fields[5], fields[6], fields[7]
	switch h.platform + "/" + h.provider {
	case "darwin-arm64/vz", "linux-amd64/incus", "linux-arm64/incus",
		"linux-amd64/firecracker", "linux-arm64/firecracker", "linux-amd64/qemu", "linux-arm64/qemu":
	default:
		return h, errors.New("unsupported host platform or provider")
	}
	h.hashes = map[string]string{}
	for line := range strings.Lines(body) {
		hash, name, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "  ")
		if !ok || !digestPattern.MatchString(hash) || !validUpdatePath(name) || h.hashes[name] != "" {
			return h, errors.New("invalid installed file inventory")
		}
		h.hashes[name] = hash
	}
	if h.hashes["one"] == "" || h.hashes["web/index.html"] == "" {
		return h, errors.New("incomplete installed release")
	}
	return h, nil
}

func validUpdatePath(name string) bool {
	return fs.ValidPath(name) && updateName.MatchString(name) &&
		(name == "one" || strings.HasPrefix(name, "web/") || strings.HasPrefix(name, "providers/"))
}

type releaseFiles map[string][]byte

func bundleMember(name string) bool {
	return name == "one" || strings.HasPrefix(name, "web/") || name == "linuxvm/driver.py" || name == "linuxvm/egress-guest.py"
}

type updatePlan struct {
	changes           map[string]string // destination to bundle path
	manifest, removed string
}

func (h inventory) plan(m releaseManifest, out io.Writer) (*updatePlan, error) {
	want := map[string]string{}
	for name := range m.Files {
		if name == "one" || strings.HasPrefix(name, "web/") {
			want[name] = name
		}
	}
	if h.provider == "firecracker" || h.provider == "qemu" {
		for src, dst := range map[string]string{"driver.py": "driver", "egress-guest.py": "egress-guest.py"} {
			name := path.Join("providers", h.provider, dst)
			if m.Files["linuxvm/"+src].Size == 0 || h.hashes[name] == "" {
				return nil, fmt.Errorf("missing %s driver files", h.provider)
			}
			want[name] = "linuxvm/" + src
		}
	}
	hashes := maps.Clone(h.hashes)
	var removed, manifest strings.Builder
	for _, name := range slices.Sorted(maps.Keys(hashes)) {
		if _, ok := want[name]; !ok && strings.HasPrefix(name, "web/") {
			fmt.Fprintln(&removed, name)
			delete(hashes, name)
		}
	}
	changed := map[string]string{}
	var size int64
	for name, source := range want {
		data := m.Files[source]
		if !validUpdatePath(name) {
			return nil, fmt.Errorf("invalid bundle path %q", name)
		}
		sum := data.SHA
		if sum != hashes[name] {
			hashes[name] = sum
			changed[name] = source
			size += data.Size
		}
	}
	if len(changed) == 0 && removed.Len() == 0 {
		fmt.Fprintln(out, "Already up to date.")
		return nil, nil
	}
	for _, name := range slices.Sorted(maps.Keys(hashes)) {
		fmt.Fprintf(&manifest, "%s  %s\n", hashes[name], name)
	}
	fmt.Fprintf(out, "Update %d files (%d bytes), remove %d obsolete dashboard files.\n", len(changed), size, strings.Count(removed.String(), "\n"))
	for _, prefix := range []string{"one", "web/", "providers/"} {
		n := 0
		for k := range changed {
			if strings.HasPrefix(k, prefix) {
				n++
			}
		}
		if n > 0 {
			fmt.Fprintf(out, "  %s  %d\n", prefix, n)
		}
	}
	return &updatePlan{changed, manifest.String(), removed.String()}, nil
}

func (p *updatePlan) archive(files releaseFiles, original []byte, identity string) (*bytes.Buffer, error) {
	changed := releaseFiles{"before": original, "after": []byte(p.manifest), "removed": []byte(p.removed), "identity": []byte(identity + "\n")}
	for dest, source := range p.changes {
		changed["patch/"+dest] = files[source]
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range slices.Sorted(maps.Keys(changed)) {
		data := changed[name]
		if err := tw.WriteHeader(&tar.Header{Name: name, Size: int64(len(data)), Mode: 0600}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return &buf, nil
}
