package one

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"metalfleet/provider"
)

func (c Config) mode() string {
	if c.SSHMode == "" {
		return "direct"
	}
	return c.SSHMode
}
func (c Config) tunnels() bool { return c.SSHMode == "migration" || c.SSHMode == "tunnel" }
func (c Config) validateNetwork(n provider.Network) error {
	if c.tunnels() {
		a, err := netip.ParseAddr(n.IP)
		if err != nil || !a.Is4() || !a.IsPrivate() {
			return errors.New("expected a private guest IPv4 address")
		}
		if c.SSHMode == "tunnel" {
			if n.SSHHost != "" || n.SSHPort != 0 {
				return errors.New("provider returned a published endpoint in tunnel mode")
			}
			return nil
		}
	}
	return n.Validate()
}

type hostAuthority struct {
	ssh.Signer
	Public string
}
type hostRecord struct {
	Key, Authority, Host, IP string
	Expires                  time.Time
	Retired                  bool
}

func (e *Engine) initSSH() error {
	c := e.Config
	if c.mode() == "direct" {
		return nil
	}
	if !c.tunnels() || (!ValidDomain(c.Domain) && !c.localFirecrackerConfig()) {
		return errors.New("invalid SSH mode or fleet domain")
	}
	if _, ok := e.Backend.(provider.HostEnrollment); !ok {
		return errors.New("provider lacks trusted SSH enrollment")
	}
	if driver, ok := e.Backend.(interface{ CheckEnrollment(context.Context) error }); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := driver.CheckEnrollment(ctx); err != nil {
			return err
		}
	}
	path := filepath.Join(c.DataDir, "ssh-host-ca.seed")
	seed, err := os.ReadFile(path)
	var pin string
	check := e.Store.Get("settings", "ssh-ca", &pin)
	if check != nil && !errors.Is(check, sql.ErrNoRows) {
		return check
	}
	if errors.Is(err, os.ErrNotExist) && pin == "" {
		seed = make([]byte, ed25519.SeedSize)
		rand.Read(seed)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = f.Write(seed)
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	} else if err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || len(seed) != ed25519.SeedSize {
		return errors.New("invalid SSH host CA file or permissions")
	}
	signer, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed))
	if err != nil {
		return err
	}
	pub := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	if pin != "" && pin != pub {
		return errors.New("fleet SSH authority changed")
	}
	if err = e.Store.Put("settings", "ssh-ca", pub); err != nil {
		return err
	}
	e.authority = &hostAuthority{signer, pub}
	return nil
}

func (e *Engine) hostCurrent(v VM, margin time.Duration) bool {
	var rec hostRecord
	return e.authority != nil && e.Store.Get("ssh-host", v.ID, &rec) == nil && !rec.Retired && rec.Authority == e.authority.Public && rec.Host == v.Name+"."+e.Config.Domain && rec.IP == v.IP && rec.Expires.After(time.Now().Add(margin))
}

func (e *Engine) syncSSH(ctx context.Context, v VM, keys []string, boot bool) error {
	if err := e.Backend.SyncKeys(ctx, v.machine(), keys); err != nil {
		return err
	}
	if !e.Config.tunnels() || (!boot && e.hostCurrent(v, 6*time.Hour)) {
		return nil
	}
	d := e.Backend.(provider.HostEnrollment)
	raw, err := d.HostKey(ctx, v.machine())
	if err != nil {
		return err
	}
	return e.enrollHost(v, raw, func(cert string) error { return d.InstallCertificate(ctx, v.machine(), cert) })
}
func (e *Engine) enrollHost(v VM, raw string, install func(string) error) error {
	key, err := normalizeKey(raw)
	if err != nil {
		return err
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key))
	if err != nil || pub.Type() != ssh.KeyAlgoED25519 {
		return errors.New("expected provisioned Ed25519 host identity")
	}
	name := v.Name + "." + e.Config.Domain
	var old hostRecord
	if err = e.Store.Get("ssh-host", v.ID, &old); err == nil {
		if old.Key != key || old.Retired || old.Host != name {
			return errors.New("provisioned SSH identity changed")
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var serial uint64
	// The controller has a single certificate writer. Commit before signing, even on a retry.
	if err = e.Store.Get("settings", "ssh-serial", &serial); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	serial++
	if err = e.Store.Put("settings", "ssh-serial", serial); err != nil {
		return err
	}
	now := time.Now()
	expires := now.Add(24 * time.Hour)
	cert := &ssh.Certificate{Key: pub, Serial: serial, CertType: ssh.HostCert, KeyId: v.ID, ValidPrincipals: []string{name}, ValidAfter: uint64(now.Add(-time.Minute).Unix()), ValidBefore: uint64(expires.Unix())}
	if err = cert.SignCert(rand.Reader, e.authority); err != nil {
		return err
	}
	rec := hostRecord{Key: key, Host: name, IP: v.IP, Authority: e.authority.Public}
	// Record the binding before delivery so an interrupted install can still be revoked.
	if err = e.Store.Put("ssh-host", v.ID, rec); err != nil {
		return err
	}
	if err = install(string(ssh.MarshalAuthorizedKey(cert))); err != nil {
		return err
	}
	rec.Expires = expires
	return e.Store.Put("ssh-host", v.ID, rec)
}

// Rotate offline under the same exclusive lock as the controller. If interrupted
// after committing the new pin, startup fails closed until the staged seed is moved.
func rotateSSHAuthority(ctx context.Context, path string, out io.Writer) error {
	c, err := loadConfig(path)
	if err != nil {
		return err
	}
	if !c.tunnels() {
		return errors.New("SSH host authority is disabled")
	}
	release, err := holdController(ctx, c.DataDir)
	if err != nil {
		return err
	}
	defer release()
	store, err := OpenStore(c.DataDir)
	if err != nil {
		return err
	}
	defer store.Close()
	var previous string
	if err = store.Get("settings", "ssh-ca", &previous); err != nil {
		return err
	}
	seed := make([]byte, ed25519.SeedSize)
	rand.Read(seed)
	signer, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed))
	if err != nil {
		return err
	}
	dst := filepath.Join(c.DataDir, "ssh-host-ca.seed")
	stage := dst + ".next"
	if err = atomicSSH(stage, seed); err != nil {
		return err
	}
	pub := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	if err = store.Put("settings", "ssh-ca", pub); err != nil {
		return err
	}
	if err = os.Rename(stage, dst); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, ssh.FingerprintSHA256(signer.PublicKey()))
	return err
}
