package one

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"
)

func localIdentity(path string) (string, string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", err
	}
	if strings.HasPrefix(path, "~/") {
		path = filepath.Join(home, path[2:])
	}
	if path != "" {
		key, err := readPublicKey(path)
		return key, strings.TrimSuffix(path, ".pub"), err
	}
	for _, name := range []string{"one_ed25519", "id_ed25519", "id_rsa"} {
		identity := filepath.Join(home, ".ssh", name)
		raw, err := os.ReadFile(identity + ".pub")
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", "", err
		}
		key, err := normalizeKey(string(raw))
		return key, identity, err
	}
	return "", filepath.Join(home, ".ssh", "one_ed25519"), nil
}

type localSSHIdentity struct {
	Public  string
	Path    string
	private ed25519.PrivateKey
}

func prepareIdentity(path string, profile Profile) (localSSHIdentity, error) {
	if path == "" && profile.Identity != "" {
		if _, err := os.Stat(profile.Identity + ".pub"); err == nil {
			path = profile.Identity + ".pub"
		}
	}
	key, identity, err := localIdentity(path)
	if err != nil {
		return localSSHIdentity{}, err
	}
	identity, err = filepath.Abs(identity)
	if err != nil {
		return localSSHIdentity{}, err
	}
	result := localSSHIdentity{Public: key, Path: identity}
	if key == "" {
		pub, secret, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return result, err
		}
		public, err := ssh.NewPublicKey(pub)
		if err != nil {
			return result, err
		}
		result.Public = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(public)))
		result.private = secret
	}
	return result, nil
}
func (identity localSSHIdentity) fingerprint() string {
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(identity.Public))
	if err != nil {
		return ""
	}
	return ssh.FingerprintSHA256(key)
}
func (identity localSSHIdentity) persist() error {
	if identity.private == nil {
		return nil
	}
	block, err := ssh.MarshalPrivateKey(identity.private, "One CLI")
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(identity.Path), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(identity.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("create SSH identity without overwriting: %w", err)
	}
	_, writeErr := file.Write(pem.EncodeToMemory(block))
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.WriteFile(identity.Path+".pub", []byte(identity.Public+"\n"), 0644)
}
func deviceName() string {
	name, _ := os.Hostname()
	if name == "" {
		name = "One CLI"
	}
	if len(name) > 100 {
		name = name[:100]
	}
	return name
}

// Fleet tokens can use an already approved identity. New keys are enrolled
// in the owner browser or through the host installer over privileged SSH.
func approvedIdentity(ctx context.Context, a APIClient, path string) (string, error) {
	identity, err := prepareIdentity(path, a.Profile)
	if err != nil {
		return "", err
	}
	var keys []Key
	if err := a.Call(ctx, "GET", "/keys", nil, &keys); err != nil {
		return "", err
	}
	for _, key := range keys {
		if key.PublicKey == identity.Public {
			return identity.Path, nil
		}
	}
	return "", errors.New("this SSH key needs owner approval; use browser-based one login without a token, or --skip-ssh-key for API-only access")
}

func installIdentity(endpoint, path string, yes bool, input io.Reader, output io.Writer) (localSSHIdentity, error) {
	identity, err := prepareIdentity(path, Profile{})
	if err != nil {
		return identity, err
	}
	verb := "Register"
	if identity.private != nil {
		verb = "Generate and register"
	}
	fmt.Fprintf(output, "%s SSH key for %s\n  %s\n  %s\nThis key will grant access to all One VMs. Private key stays on this computer.\n", verb, endpoint, identity.Path+".pub", identity.fingerprint())
	if !yes {
		fmt.Fprint(output, "Allow? [y/N] ")
		line, _ := bufio.NewReader(input).ReadString('\n')
		if strings.ToLower(strings.TrimSpace(line)) != "y" && strings.ToLower(strings.TrimSpace(line)) != "yes" {
			return identity, errors.New("SSH key registration declined; use --skip-ssh-key to continue without SSH access, or --yes to approve in automation")
		}
	}
	return identity, identity.persist()
}
