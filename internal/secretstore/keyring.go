// Package secretstore seals controller credentials using a host-provisioned key.
// It has no network endpoint, database dependency, or logging facility.
package secretstore

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

type Keyring struct{ cipher cipher.AEAD }

// Open reads a raw 256-bit key. Creation is permitted only during initialization
// of a new or legacy fleet, and only for a One-managed path.
func Open(path string, create bool) (*Keyring, error) {
	file, err := openPrivateKey(path)
	if create && errors.Is(err, os.ErrNotExist) {
		if err := createKey(path); err != nil {
			return nil, err
		}
		file, err = openPrivateKey(path)
	}
	if err != nil {
		return nil, fmt.Errorf("cannot open egress key %s: %w", path, err)
	}
	defer file.Close()
	key, err := io.ReadAll(io.LimitReader(file, 33))
	defer clear(key)
	if err != nil || len(key) != 32 {
		return nil, errors.New("egress key file must contain exactly 32 raw bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Keyring{aead}, nil
}

// Publish a fully written key without replacing another process's key.
func createKey(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 || !ownedByController(info) {
		return errors.New("managed egress key directory must be private and owned by the controller")
	}
	tmp, err := os.CreateTemp(dir, ".egress-key-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	var key [32]byte
	rand.Read(key[:])
	_, err = tmp.Write(key[:])
	clear(key[:])
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Link(tmp.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	// Persist both the key link and a newly created key directory before SQLite
	// can commit data that depends on them. Both parents already exist.
	if err := syncDirectory(dir); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(dir))
}

func syncDirectory(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (k *Keyring) Seal(value string, scope []byte) string {
	sealed := k.cipher.Seal(nil, nil, []byte(value), scope)
	return base64.RawStdEncoding.EncodeToString(sealed)
}

func (k *Keyring) Unseal(value string, scope []byte) (string, error) {
	sealed, err := base64.RawStdEncoding.Strict().DecodeString(value)
	if err == nil && len(sealed) >= k.cipher.Overhead() {
		if plain, err := k.cipher.Open(nil, nil, sealed, scope); err == nil {
			defer clear(plain)
			return string(plain), nil
		}
	}
	return "", errors.New("cannot authenticate encrypted egress material")
}
