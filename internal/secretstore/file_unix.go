//go:build unix

package secretstore

import (
	"errors"
	"os"
	"syscall"
)

func ownedByController(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && uint64(stat.Uid) == uint64(os.Geteuid())
}

func openPrivateKey(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	mode := info.Mode().Perm()
	if !info.Mode().IsRegular() || (mode != 0400 && mode != 0600) || !ownedByController(info) {
		f.Close()
		return nil, errors.New("egress key must be a regular file with mode 0400 or 0600 owned by the controller")
	}
	return f, nil
}
