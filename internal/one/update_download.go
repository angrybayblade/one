package one

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
)

const releaseURL = "https://github.com/angrybayblade/one/releases/"

var releaseVersion = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

type releaseIndex struct {
	Version  string                     `json:"version"`
	Releases map[string]releaseManifest `json:"releases"`
}

type releaseFile struct {
	SHA  string `json:"sha256"`
	Size int64  `json:"size"`
}

type releaseManifest struct {
	Version  string                 `json:"version"`
	Platform string                 `json:"platform"`
	Build    string                 `json:"build"`
	Runtime  string                 `json:"runtime"`
	Archive  string                 `json:"archive"`
	Files    map[string]releaseFile `json:"files"`
}

func (m releaseManifest) identity() string { return m.Version + " " + m.Build + " " + m.Runtime }

func (m releaseManifest) validate(platform string) error {
	if !releaseVersion.MatchString(m.Version) || m.Platform != platform || !digestPattern.MatchString(m.Runtime) || !digestPattern.MatchString(m.Build) {
		return errors.New("invalid release identity or platform")
	}
	var total int64
	var lines []string
	for name, f := range m.Files {
		if !bundleMember(name) || !fs.ValidPath(name) || !updateName.MatchString(name) || !digestPattern.MatchString(f.SHA) || f.Size < 0 || f.Size > 128<<20 {
			return fmt.Errorf("invalid release member %q", name)
		}
		total += f.Size
		if strings.HasPrefix(name, "web/") {
			lines = append(lines, f.SHA+"  web/out/"+strings.TrimPrefix(name, "web/")+"\n")
		}
	}
	if total > 256<<20 {
		return errors.New("release exceeds size limit")
	}
	for _, name := range []string{"one", "web/index.html", "web/machines/index.html", "web/machines/_machine/index.html", "web/settings/index.html", "web/activity/index.html", "web/network/index.html"} {
		if m.Files[name].Size == 0 {
			return fmt.Errorf("missing release member %s", name)
		}
	}
	slices.Sort(lines)
	if digestBytes([]byte(strings.Join(lines, ""))) != m.Build {
		return errors.New("dashboard file list does not match build ID")
	}
	return nil
}

func olderRelease(candidate, installed string) bool {
	if !releaseVersion.MatchString(candidate) || !releaseVersion.MatchString(installed) {
		return false
	}
	a, b := strings.Split(candidate, "."), strings.Split(installed, ".")
	for i := range a {
		x, _ := strconv.Atoi(a[i])
		y, _ := strconv.Atoi(b[i])
		if x != y {
			return x < y
		}
	}
	return false
}

func releaseKey() (ed25519.PublicKey, error) {
	filename := os.Getenv("ONE_RELEASE_PUBLIC_KEY")
	if filename == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return nil, err
		}
		filename = filepath.Join(dir, "one", "release.pub")
	}
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, fmt.Errorf("trusted release key unavailable: %w; set ONE_RELEASE_PUBLIC_KEY or supply a trusted local --bundle", err)
	}
	block, _ := pem.Decode(data)
	if block != nil && block.Type == "PUBLIC KEY" {
		pub, err := x509.ParsePKIXPublicKey(block.Bytes)
		if key, ok := pub.(ed25519.PublicKey); err == nil && ok {
			return key, nil
		}
	}
	return nil, errors.New("expected a PEM Ed25519 release public key")
}

func downloadTo(ctx context.Context, url string, limit int64, dst io.Writer) error {
	return receive(ctx, url, limit, dst, false)
}

func receive(ctx context.Context, url string, limit int64, dst io.Writer, compressed bool) error {
	client := http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || len(via) > 5 {
			return errors.New("invalid release redirect")
		}
		return nil
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept-Encoding", "identity")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("release download %s: %s", url, res.Status)
	}
	var src io.Reader = res.Body
	if compressed {
		gz, err := gzip.NewReader(io.LimitReader(res.Body, 128<<20))
		if err != nil {
			return err
		}
		defer gz.Close()
		src = gz
	}
	n, err := io.Copy(dst, io.LimitReader(src, limit+1))
	if n > limit {
		return errors.New("release download exceeds size limit")
	}
	return err
}

func download(ctx context.Context, url string, limit int64) ([]byte, error) {
	var buf bytes.Buffer
	err := downloadTo(ctx, url, limit, &buf)
	return buf.Bytes(), err
}

func verifyIndex(key ed25519.PublicKey, raw, sig []byte, version, platform string) (releaseManifest, error) {
	var index releaseIndex
	if !ed25519.Verify(key, raw, sig) {
		return releaseManifest{}, errors.New("release signature verification failed")
	}
	if err := json.Unmarshal(raw, &index); err != nil {
		return releaseManifest{}, err
	}
	m := index.Releases[platform]
	if index.Version != m.Version || (version != "" && version != m.Version) || !digestPattern.MatchString(m.Archive) {
		return releaseManifest{}, errors.New("invalid release manifest, version or platform")
	}
	return m, m.validate(platform)
}

const manifestLimit = 2 << 20

func releaseInfo(ctx context.Context, o updateOptions, platform, installed string, out io.Writer) (releaseManifest, error) {
	var m releaseManifest
	if platform != "darwin-arm64" && platform != "linux-amd64" && platform != "linux-arm64" {
		return m, errors.New("unsupported platform")
	}
	if o.Bundle != "" {
		f, err := os.Open(filepath.Join(o.Bundle, "one-manifest.json"))
		if err != nil {
			return m, fmt.Errorf("rebuild the bundle with make release: %w", err)
		}
		defer f.Close()
		raw, err := io.ReadAll(io.LimitReader(f, manifestLimit+1))
		if err != nil || len(raw) > manifestLimit || json.Unmarshal(raw, &m) != nil {
			return m, errors.New("invalid local manifest")
		}
		if err = m.validate(platform); err != nil {
			return m, err
		}
		fmt.Fprintln(out, "Unsigned local build", m.Version)
		return m, nil
	}
	key, err := releaseKey()
	if err != nil {
		return m, err
	}
	base := releaseURL + "latest/download/"
	if o.version != "" {
		base = releaseURL + "download/" + o.version + "/"
	}
	raw, err := download(ctx, base+"one-release.json", manifestLimit)
	if err != nil {
		return m, err
	}
	sig, err := download(ctx, base+"one-release.json.sig", ed25519.SignatureSize)
	if err != nil {
		return m, err
	}
	m, err = verifyIndex(key, raw, sig, o.version, platform)
	if err != nil {
		return m, err
	}
	if !releaseVersion.MatchString(installed) || olderRelease(m.Version, installed) {
		return m, fmt.Errorf("refusing release %s over installed version %q", m.Version, installed)
	}
	fmt.Fprintln(out, "Verified release", m.Version)
	return m, nil
}

func (m releaseManifest) fetch(ctx context.Context, bundle string) (releaseFiles, error) {
	files := releaseFiles{}
	if bundle != "" {
		err := fs.WalkDir(os.DirFS(bundle), ".", func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if name != "." && name != "web" && !strings.HasPrefix(name, "web/") && name != "linuxvm" {
					return fs.SkipDir
				}
				return nil
			}
			if !bundleMember(name) && name != "web" && name != "linuxvm" {
				return nil
			}
			entry, ok := m.Files[name]
			if !ok || !d.Type().IsRegular() {
				return fmt.Errorf("unexpected local bundle member %q", name)
			}
			f, err := os.Open(filepath.Join(bundle, name))
			if err != nil {
				return err
			}
			defer f.Close()
			return readMember(files, name, entry, f)
		})
		if err != nil {
			return nil, err
		}
	} else {
		// Verify the compressed archive on disk before parsing any of its contents.
		tmp, err := os.CreateTemp("", "one-archive-*")
		if err != nil {
			return nil, err
		}
		defer os.Remove(tmp.Name())
		defer tmp.Close()
		h := sha256.New()
		if err = downloadTo(ctx, releaseURL+"download/"+m.Version+"/one-"+m.Platform+".tar.gz", 128<<20, io.MultiWriter(tmp, h)); err != nil {
			return nil, err
		}
		if fmt.Sprintf("%x", h.Sum(nil)) != m.Archive {
			return nil, errors.New("downloaded bundle checksum mismatch")
		}
		if _, err = tmp.Seek(0, 0); err != nil {
			return nil, err
		}
		files, err = readBundle(tmp, m)
		if err != nil {
			return nil, err
		}
	}
	if len(files) != len(m.Files) {
		return nil, errors.New("incomplete release, rebuild with make release")
	}
	if err := validateRelease(m.Platform, files["one"]); err != nil {
		return nil, err
	}
	return files, validateDashboard(files)
}

func readMember(files releaseFiles, name string, f releaseFile, r io.Reader) error {
	b := make([]byte, f.Size)
	if _, err := io.ReadFull(r, b); err != nil {
		return fmt.Errorf("incomplete %s: %w", name, err)
	}
	if n, err := r.Read(make([]byte, 1)); n != 0 || err != io.EOF || digestBytes(b) != f.SHA {
		return fmt.Errorf("invalid release checksum or size for %s", name)
	}
	files[name] = b
	return nil
}

func readBundle(r io.Reader, m releaseManifest) (releaseFiles, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	limit := &io.LimitedReader{R: gz, N: 300 << 20}
	tr := tar.NewReader(limit)
	files := releaseFiles{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			if _, err = io.Copy(io.Discard, limit); err != nil || limit.N == 0 {
				return nil, errors.New("corrupt or oversized archive")
			}
			return files, nil
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		name, ok := strings.CutPrefix(h.Name, "one-"+m.Platform+"/")
		if !ok || !fs.ValidPath(name) || h.Typeflag != tar.TypeReg {
			return nil, errors.New("invalid release archive entry")
		}
		if !bundleMember(name) {
			continue
		}
		f, ok := m.Files[name]
		if !ok || files[name] != nil || h.Size != f.Size {
			return nil, fmt.Errorf("unexpected release member %q", name)
		}
		if err = readMember(files, name, f, tr); err != nil {
			return nil, err
		}
	}
}

func validateDashboard(files releaseFiles) error {
	for name, b := range files {
		if !strings.HasPrefix(name, "web/") || !strings.HasSuffix(name, ".html") {
			continue
		}
		z := html.NewTokenizer(bytes.NewReader(b))
		for {
			kind := z.Next()
			if kind == html.ErrorToken {
				if z.Err() != io.EOF {
					return z.Err()
				}
				break
			}
			if kind != html.StartTagToken && kind != html.SelfClosingTagToken {
				continue
			}
			tag := z.Token()
			if tag.Data != "script" && tag.Data != "link" {
				continue
			}
			for _, a := range tag.Attr {
				if a.Key != "src" && a.Key != "href" {
					continue
				}
				u, err := url.Parse(a.Val)
				if err != nil {
					return err
				}
				if u.IsAbs() || u.Host != "" {
					continue
				}
				ref := (&url.URL{Path: "/" + strings.TrimPrefix(name, "web/")}).ResolveReference(u).Path
				if (strings.HasPrefix(ref, "/_next/") || strings.HasSuffix(ref, ".js") || strings.HasSuffix(ref, ".css")) && len(files["web"+ref]) == 0 {
					return fmt.Errorf("%s references missing dashboard asset %s", name, ref)
				}
			}
		}
	}
	return nil
}
