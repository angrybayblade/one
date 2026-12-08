package one

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"
)

// The gateway connects directly to provider-supplied guest addresses, including when the controller
// process has an HTTP proxy configured for its outbound internet traffic.
var guestTransport = func() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return transport
}()

func checkWelcome(ctx context.Context, ip string, port int) error {
	target := "http://" + net.JoinHostPort(ip, strconv.Itoa(port)) + "/"
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, target, nil)
	if err != nil {
		return err
	}
	client := http.Client{Transport: guestTransport, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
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
