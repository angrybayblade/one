package one

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
)

// Resolve deployment shorthand once. The controller always gets a concrete
// address so a later DNS or network change cannot move the listener.
func (c *Config) configureManagement(setting string, allowPublic bool) error {
	switch setting {
	case "", "off":
		c.ManagementSSH = ""
		c.AllowPublicManagementSSH = false
		return nil
	case "auto":
		if c.PublicIP == "" {
			return errors.New("management SSH auto requires a host IPv4 address")
		}
		setting = c.PublicIP
	}
	if ip, err := netip.ParseAddr(setting); err == nil {
		setting = netip.AddrPortFrom(ip, 22).String()
	}
	c.ManagementSSH = setting
	c.AllowPublicManagementSSH = allowPublic
	if err := c.validateManagement(); err != nil {
		return err
	}
	addr := netip.MustParseAddrPort(setting)
	c.ManagementSSH = addr.String()
	c.AllowPublicManagementSSH = allowPublic && !addr.Addr().IsPrivate() && !addr.Addr().IsLoopback()
	return nil
}

// Both installers run this under the deployment lock, as the account that
// will run the controller. Binding also detects wildcard listeners and
// insufficient privileges without disturbing the admin SSH connection.
func checkManagementListener(c Config, existing string) error {
	if err := c.validateManagement(); err != nil || c.ManagementSSH == "" {
		return err
	}
	addr := netip.MustParseAddrPort(c.ManagementSSH)
	if reason := c.managementPortConflict(addr); reason != "" {
		return managementConflict(c, addr, reason)
	}
	listener, err := net.Listen("tcp4", addr.String())
	if err == nil {
		return listener.Close()
	}
	if errors.Is(err, syscall.EADDRINUSE) {
		// An earlier failed bind can leave the same endpoint in config.
		// Only exempt a live listener with our existing management host key.
		current, loadErr := loadConfig(existing)
		if loadErr == nil && current.ManagementSSH == addr.String() && current.DataDir == c.DataDir && current.ownsManagementListener() {
			return nil
		}
	}
	if errors.Is(err, syscall.EADDRNOTAVAIL) {
		return fmt.Errorf("management SSH address %s is not assigned to this host; use an assigned IPv4 or --management-ssh off", addr.Addr())
	}
	return managementConflict(c, addr, err.Error())
}

func (c Config) managementPortConflict(addr netip.AddrPort) string {
	port := addr.Port()
	switch {
	case c.mode() != "tunnel" && port >= 2201 && port <= 2299:
		return "reserved for direct guest SSH"
	case port == c.HTTPSPort && addr.Addr().String() == c.PublicIP:
		return "reserved for HTTPS"
	case c.providerName() != "vz" && (port == 2019 || port == 7080 || port == 7081):
		return "reserved for the controller or Caddy"
	case addr.String() == c.Listen || (c.providerName() == "vz" && c.HTTPSPort == 443 && addr.String() == "127.0.0.1:19443"):
		return "reserved for the controller or Caddy"
	}
	return ""
}

func managementConflict(c Config, addr netip.AddrPort, reason string) error {
	for _, port := range []uint16{2222, 2022, 22222} {
		alt := netip.AddrPortFrom(addr.Addr(), port)
		if alt == addr || c.managementPortConflict(alt) != "" {
			continue
		}
		if probe, err := net.Listen("tcp4", alt.String()); err == nil {
			probe.Close()
			return fmt.Errorf("management SSH cannot use %s (%s). Host SSH left unchanged. Try --management-ssh %s, a dedicated IPv4 on port 22, or --management-ssh off", addr, reason, alt)
		}
	}
	return fmt.Errorf("management SSH cannot use %s (%s). Host SSH left unchanged. Use another address or port, or --management-ssh off", addr, reason)
}

func (c Config) ownsManagementListener() bool {
	signer, err := readManagementSigner(c.DataDir)
	if err != nil {
		return false
	}
	const timeout = 2 * time.Second
	conn, err := net.DialTimeout("tcp4", c.ManagementSSH, timeout)
	if err != nil {
		return false
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return false
	}
	// End the exchange at host verification. Never submit user credentials.
	matched := errors.New("verified existing One management host")
	_, _, _, err = ssh.NewClientConn(conn, c.ManagementSSH, &ssh.ClientConfig{
		User: "one",
		HostKeyCallback: func(host string, remote net.Addr, key ssh.PublicKey) error {
			if err := ssh.FixedHostKey(signer.PublicKey())(host, remote, key); err != nil {
				return err
			}
			return matched
		},
	})
	return errors.Is(err, matched)
}

type managementStatus struct {
	Address     string `json:"management_ssh"`
	Fingerprint string `json:"management_fingerprint"`
	Error       string `json:"management_error"`
}

func (s managementStatus) report(c Config, log io.Writer) error {
	if c.ManagementSSH == "" {
		return nil
	}
	if s.Address != c.ManagementSSH || s.Fingerprint == "" || s.Error != "" {
		return fmt.Errorf("controller installed but management SSH on %s is unavailable; check Network and the controller logs", c.ManagementSSH)
	}
	host, port, _ := net.SplitHostPort(s.Address)
	if host == c.PublicIP {
		host = c.dashboardName()
	}
	if port != "22" {
		host = "-p " + port + " " + host
	}
	fmt.Fprintf(log, "Management SSH: ssh %s (verify %s in Settings → SSH access → Add device)\n", host, s.Fingerprint)
	return nil
}
