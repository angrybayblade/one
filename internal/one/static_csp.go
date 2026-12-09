package one

import (
	"crypto/sha256"
	"encoding/base64"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"golang.org/x/net/html"
)

// Next's static export embeds a different hydration payload in each HTML file.
// Hash only scripts shipped in that file, once at startup. Guest responses and
// request data never participate in generating a policy.
func staticScriptHashes(root string) (map[string]string, error) {
	policies := map[string]string{}
	assets := os.DirFS(root)
	err := fs.WalkDir(assets, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || path.Ext(name) != ".html" {
			return nil
		}
		f, err := assets.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		z := html.NewTokenizer(f)
		var hashes strings.Builder
		for {
			switch z.Next() {
			case html.ErrorToken:
				if z.Err() != io.EOF {
					return z.Err()
				}
				policies["/"+name] = hashes.String()
				return nil
			case html.StartTagToken:
				tag, _ := z.TagName()
				if string(tag) == "script" && z.Next() == html.TextToken {
					sum := sha256.Sum256(z.Text())
					hashes.WriteString(" 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'")
				}
			}
		}
	})
	return policies, err
}

func (s *Server) dashboardCSP(urlPath string) string {
	name := path.Clean(urlPath)
	if machinePage(urlPath) {
		name = "/machines/_machine"
	}
	if path.Ext(name) == "" {
		name = path.Join(name, "index.html")
	}
	return "default-src 'self'; script-src 'self'" + s.staticHashes[name] + "; style-src 'self' 'unsafe-inline'; img-src 'self' data:; object-src 'none'; frame-ancestors 'none'; form-action 'self'; base-uri 'self'"
}
