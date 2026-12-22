package one

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"metalfleet/provider"
)

type guestSSHDial func(context.Context, provider.Machine) (net.Conn, error)

// Some runtimes give each VM an isolated network namespace. Both routes
// must reach the same immutable machine, even when a NAT address is reused.
// The SSH broker passes the returned TCP socket to a separate process.
type privateGuestDialer interface {
	sshInventory(context.Context) ([]provider.Instance, guestSSHDial, error)
	dialApp(context.Context, provider.Machine, int) (net.Conn, error)
}

// The gateway connects directly to provider-supplied guest addresses, including when the controller
// process has an HTTP proxy configured for its outbound internet traffic.
var guestTransport = func() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return transport
}()

func (e *Engine) appTransport(v VM) *http.Transport {
	d, ok := e.Backend.(privateGuestDialer)
	if !ok {
		return guestTransport
	}
	t := guestTransport.Clone()
	t.DisableKeepAlives = true
	t.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return d.dialApp(ctx, v.machine(), v.Port)
	}
	return t
}

func checkWelcome(ctx context.Context, ip string, port int, transport *http.Transport) error {
	target := "http://" + net.JoinHostPort(ip, strconv.Itoa(port)) + "/"
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, target, nil)
	if err != nil {
		return err
	}
	client := http.Client{Transport: transport, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("VM booted but its welcome page is unreachable from the host: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("guest welcome page returned HTTP %d", res.StatusCode)
	}
	return nil
}
