package one

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"metalfleet/provider"
)

func (i *vzInfo) dial(ctx context.Context) (net.Conn, error) {
	if i == nil || i.Status != "Running" || i.SSHAddress != "127.0.0.1" || i.SSHLocalPort < 1 || i.SSHLocalPort > 65535 {
		return nil, errors.New("no private Lima SSH listener")
	}
	return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp4", net.JoinHostPort(i.SSHAddress, strconv.Itoa(i.SSHLocalPort)))
}

// Each redemption gets one fresh Lima snapshot for both the broker's
// inventory checks and the socket lookup. Never cache ports across sessions.
func (d *vzDriver) sshInventory(ctx context.Context) ([]provider.Instance, guestSSHDial, error) {
	items, err := d.list(ctx)
	if err != nil {
		return nil, nil, err
	}
	instances, err := d.inventoryFrom(items)
	if err != nil {
		return nil, nil, err
	}
	return instances, func(ctx context.Context, m provider.Machine) (net.Conn, error) {
		i, err := d.lookupIn(items, m)
		if err != nil {
			return nil, err
		}
		return i.dial(ctx)
	}, nil
}

func vzProof(secret, key, proof string) bool {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(key))
	raw, err := hex.DecodeString(strings.TrimSpace(proof))
	return err == nil && hmac.Equal(raw, mac.Sum(nil))
}

func (d *vzDriver) connect(ctx context.Context, m provider.Machine) (*ssh.Client, string, error) {
	i, err := d.lookup(ctx, m)
	if err != nil {
		return nil, "", err
	}
	if i == nil {
		return nil, "", errors.New("missing VZ machine")
	}
	known, err := os.ReadFile(filepath.Join(d.home, i.Name, "ssh.known_hosts"))
	if err != nil {
		return nil, "", err
	}
	_, _, pub, _, _, err := ssh.ParseKnownHosts(known)
	if err != nil || pub.Type() != ssh.KeyAlgoED25519 {
		return nil, "", errors.New("missing Lima Ed25519 host key")
	}
	raw, err := os.ReadFile(filepath.Join(d.home, "_config", "user"))
	if err != nil {
		return nil, "", err
	}
	signer, err := ssh.ParsePrivateKey(raw)
	if err != nil {
		return nil, "", err
	}
	sock, err := i.dial(ctx)
	if err != nil {
		return nil, "", err
	}
	stop := context.AfterFunc(ctx, func() { sock.Close() })
	defer stop()
	sock.SetDeadline(time.Now().Add(15 * time.Second))
	conn, chans, reqs, err := ssh.NewClientConn(sock, sock.RemoteAddr().String(), &ssh.ClientConfig{
		User: "oneadmin", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: ssh.FixedHostKey(pub), HostKeyAlgorithms: []string{ssh.KeyAlgoED25519},
	})
	if err != nil {
		sock.Close()
		return nil, "", err
	}
	client := ssh.NewClient(conn, chans, reqs)
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
	// The forwarded port is ephemeral. Only accept a key vouched for by this
	// machine's seed disk, even if Lima rebuilt its local known_hosts file.
	proof, err := readAdmin(ctx, client, "cat /etc/one-host-proof", "", 65)
	if err != nil || !vzProof(i.Config.Param["oneSecret"], key, proof) {
		client.Close()
		return nil, "", errors.New("VZ guest has not proved its provisioned SSH identity")
	}
	sock.SetDeadline(time.Time{})
	return client, key, nil
}

// Drain the channel on overflow so Session.Wait cannot block on a full SSH
// window. Never buffer arbitrary guest output or propagate it in errors.
type adminOutput struct {
	buf      strings.Builder
	limit    int
	exceeded bool
}

func (w *adminOutput) Write(p []byte) (int, error) {
	n := min(len(p), w.limit-w.buf.Len())
	w.buf.Write(p[:n])
	w.exceeded = w.exceeded || n < len(p)
	return len(p), nil
}
func runAdmin(ctx context.Context, c *ssh.Client, script, input string) error {
	_, err := readAdmin(ctx, c, script, input, 0)
	return err
}
func readAdmin(ctx context.Context, c *ssh.Client, script, input string, limit int) (string, error) {
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	s, err := c.NewSession()
	if err != nil {
		return "", err
	}
	defer s.Close()
	s.Stdin = strings.NewReader(input)
	out := adminOutput{limit: limit}
	s.Stdout, s.Stderr = io.Discard, io.Discard
	if limit > 0 {
		s.Stdout = &out
	}
	if err := s.Run("sudo -n sh -c " + quote(script)); err != nil {
		return "", err
	}
	if out.exceeded {
		return "", errors.New("unexpectedly long SSH management response")
	}
	return out.buf.String(), nil
}

func (d *vzDriver) HostKey(ctx context.Context, m provider.Machine) (string, error) {
	c, key, err := d.connect(ctx, m)
	if err != nil {
		return "", err
	}
	c.Close()
	return key, nil
}

func (d *vzDriver) configure(ctx context.Context, m provider.Machine, script, input string) error {
	c, _, err := d.connect(ctx, m)
	if err != nil {
		return err
	}
	defer c.Close()
	return runAdmin(ctx, c, script, input)
}

func (d *vzDriver) SyncKeys(ctx context.Context, m provider.Machine, keys []string) error {
	for _, key := range keys {
		if _, err := normalizeKey(key); err != nil {
			return err
		}
	}
	return d.configure(ctx, m, syncKeysScript, strings.Join(keys, "\n")+"\n")
}

func (d *vzDriver) InstallCertificate(ctx context.Context, m provider.Machine, cert string) error {
	return d.configure(ctx, m, provider.InstallHostCertificate, cert)
}

type vzAppConn struct {
	net.Conn
	client *ssh.Client
}

func (c *vzAppConn) Close() error {
	defer c.client.Close()
	return c.Conn.Close()
}

// Resolve the app inside this guest's network. The destination comes solely
// from the stored machine record, never the incoming HTTP request.
func (d *vzDriver) dialApp(ctx context.Context, m provider.Machine, port int) (net.Conn, error) {
	c, _, err := d.connect(ctx, m)
	if err != nil {
		return nil, err
	}
	conn, err := c.DialContext(ctx, "tcp", net.JoinHostPort(m.IP, strconv.Itoa(port)))
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("connecting to VZ guest app: %w", err)
	}
	return &vzAppConn{conn, c}, nil
}
