package one

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"runtime"
	"time"
)

var deviceUserCode = regexp.MustCompile(`^[A-F0-9]{4}-[A-F0-9]{4}$`)

func openBrowser(target string) error {
	var command string
	var args []string
	switch runtime.GOOS {
	case "darwin":
		command, args = "open", []string{target}
	case "windows":
		command, args = "rundll32", []string{"url.dll,FileProtocolHandler", target}
	default:
		command, args = "xdg-open", []string{target}
	}
	return exec.Command(command, args...).Run()
}
func browserLogin(ctx context.Context, profile Profile, keyPath string, skipKey bool, open func(string) error, output io.Writer) (Profile, error) {
	// This is an unauthenticated enrollment. An existing token must never act as
	// permission to grant a new device access; approval happens in the owner session.
	a := APIClient{Profile: Profile{Endpoint: profile.Endpoint, TLSRoot: profile.TLSRoot}}
	var identity localSSHIdentity
	var err error
	if !skipKey {
		identity, err = prepareIdentity(keyPath, profile)
		if err != nil {
			return profile, err
		}
	}
	var request struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
	}
	if err = a.Call(ctx, "POST", "/device/start", map[string]string{"name": deviceName(), "public_key": identity.Public}, &request); err != nil {
		return profile, err
	}
	pageURL := profile.Endpoint + "/device/"
	if !deviceUserCode.MatchString(request.UserCode) || request.VerificationURI != pageURL || len(request.DeviceCode) != 64 || request.ExpiresIn < 1 || request.ExpiresIn > 600 {
		return profile, errors.New("invalid device authorization response")
	}
	fmt.Fprintf(output, "Approve this computer in One:\n%s\n\nConfirmation code: %s\n", request.VerificationURI, request.UserCode)
	if !skipKey {
		fmt.Fprintf(output, "SSH key: %s\nPrivate key stays on this computer.\n", identity.fingerprint())
	}
	fmt.Fprintln(output, "Enter this terminal’s code on the dashboard, then review the access request.")
	if open != nil {
		if err := open(request.VerificationURI); err != nil {
			fmt.Fprintln(output, "Could not open a browser. Open the link above on a device signed into One.")
		}
	}
	interval := request.Interval
	if interval < 1 {
		interval = 1
	}
	if interval > 10 {
		interval = 10
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(request.ExpiresIn)*time.Second)
	defer cancel()
	for {
		var result struct {
			Status    string `json:"status"`
			Token     string `json:"token"`
			Authority string `json:"authority"`
			Domain    string `json:"domain"`
		}
		if err = a.Call(ctx, "POST", "/device/poll", map[string]string{"device_code": request.DeviceCode}, &result); err != nil {
			return profile, err
		}
		switch result.Status {
		case "approved":
			if result.Token == "" {
				return profile, errors.New("approval did not return a credential")
			}
			if !skipKey {
				if err = identity.persist(); err != nil {
					return profile, err
				}
				profile.Identity = identity.Path
			}
			profile.Token = result.Token
			profile.Authority = result.Authority
			profile.Domain = result.Domain
			return profile, nil
		case "denied":
			return profile, errors.New("device request denied by the owner; no profile or local key was changed")
		case "pending":
		default:
			return profile, errors.New("invalid device authorization state")
		}
		timer := time.NewTimer(time.Duration(interval) * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return profile, fmt.Errorf("device approval timed out or was cancelled: %w", ctx.Err())
		case <-timer.C:
		}
	}
}
