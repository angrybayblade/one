package one

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func selfUpdate(ctx context.Context, o updateOptions, out io.Writer) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return updateExecutable(ctx, exe, o, out)
}

func fileHash(f *os.File) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(f, 0, 1<<62)); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func updateExecutable(ctx context.Context, exe string, o updateOptions, out io.Writer) error {
	exe, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return err
	}
	if strings.HasPrefix(exe, "/opt/one/releases/") || strings.Contains(exe, "/.one-vz/releases/") {
		return errors.New("cannot self-update a managed host executable; run one update from your workstation")
	}
	dir := filepath.Dir(exe)
	parent, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if parent.Mode().Perm()&0022 != 0 {
		return errors.New("refusing self-update in a group or world writable directory")
	}
	old, err := os.Open(exe)
	if err != nil {
		return err
	}
	defer old.Close()
	info, err := old.Stat()
	if err != nil {
		return err
	}
	owner := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode()&(os.ModeSetuid|os.ModeSetgid|0022) != 0 || int(owner.Uid) != os.Geteuid() {
		return errors.New("self-update requires a privately controlled, user-owned executable")
	}
	// Take this before any network I/O. A second process can hold an open
	// descriptor to an older inode, so also check the directory entry twice.
	if err = unix.Flock(int(old.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("cannot lock CLI for update: %w", err)
	}
	current := func() bool {
		p, e := os.Stat(dir)
		if e != nil || !os.SameFile(parent, p) || p.Mode() != parent.Mode() {
			return false
		}
		now, e := os.Lstat(exe)
		return e == nil && os.SameFile(info, now) && now.Mode() == info.Mode() && now.ModTime() == info.ModTime() && now.Size() == info.Size()
	}
	if !current() {
		return errors.New("CLI changed before update")
	}
	original, err := fileHash(old)
	if err != nil {
		return err
	}
	platform := runtime.GOOS + "-" + runtime.GOARCH
	m, err := releaseInfo(ctx, o, platform, Version, out)
	if err != nil {
		return err
	}
	target := m.Files["one"]
	if original == target.SHA {
		fmt.Fprintln(out, "CLI already up to date.")
		return nil
	}
	fmt.Fprintf(out, "CLI %s  %s -> %s\n", exe, original[:12], target.SHA[:12])
	if o.check && o.Bundle == "" {
		return nil
	}
	if o.check {
		f, err := openBundleCLI(o.Bundle)
		if err != nil {
			return err
		}
		defer f.Close()
		sum, err := fileHash(f)
		if err != nil || sum != target.SHA {
			return errors.New("CLI checksum mismatch")
		}
		return nil
	}
	tmp, err := os.CreateTemp(dir, ".one-update-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	h := sha256.New()
	dst := io.MultiWriter(tmp, h)
	if o.Bundle == "" {
		err = receive(ctx, releaseURL+"download/"+m.Version+"/one-cli-"+platform+".gz", target.Size, dst, true)
	} else {
		f, e := openBundleCLI(o.Bundle)
		if e != nil {
			return e
		}
		defer f.Close()
		_, err = io.Copy(dst, io.LimitReader(f, target.Size+1))
	}
	if err != nil {
		return err
	}
	staged, err := tmp.Stat()
	if err != nil {
		return err
	}
	if staged.Size() != target.Size || fmt.Sprintf("%x", h.Sum(nil)) != target.SHA {
		return errors.New("CLI checksum or size mismatch")
	}
	if err = validateReleaseReader(platform, tmp); err != nil {
		return err
	}
	if staged.Sys().(*syscall.Stat_t).Gid != owner.Gid {
		if err = tmp.Chown(-1, int(owner.Gid)); err != nil {
			return err
		}
	}
	if err = tmp.Chmod(info.Mode().Perm()); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = checkCandidate(ctx, tmp.Name(), m); err != nil {
		return err
	}
	now, err := os.Lstat(tmp.Name())
	if err != nil || !os.SameFile(staged, now) {
		return errors.New("staged executable changed")
	}
	if hash, e := fileHash(old); e != nil || hash != original || !current() {
		return errors.New("CLI changed during update; retry")
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), exe)
}

func openBundleCLI(dir string) (*os.File, error) {
	file := filepath.Join(dir, "one")
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular CLI file")
	}
	return os.Open(file)
}

func checkCandidate(ctx context.Context, name string, m releaseManifest) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, q := range []struct{ flag, want string }{{"--deployment-protocol", "pool-v1"}, {"--release", m.identity()}} {
		cmd := exec.CommandContext(ctx, name, "version", q.flag)
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		v, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(v)) != q.want {
			return fmt.Errorf("CLI %s mismatch; original left unchanged", q.flag)
		}
	}
	return nil
}
