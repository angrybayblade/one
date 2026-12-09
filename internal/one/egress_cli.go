package one

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"
)

func egressCLI(ctx context.Context, args []string, out, errOut io.Writer) error {
	usage := "one egress grant|revoke|list|sync MACHINE [--host HOST --header Authorization --secret-env VAR [--guest-env VAR] | --credential NAME]"
	if len(args) < 2 {
		return errors.New(usage)
	}
	action, name := args[0], args[1]
	if !validName(name) {
		return errors.New("invalid machine name")
	}
	f := flag.NewFlagSet("egress "+action, flag.ContinueOnError)
	f.SetOutput(errOut)
	rule := egressRule{}
	f.StringVar(&rule.Host, "host", "", "exact upstream HTTPS hostname")
	f.StringVar(&rule.Header, "header", "", "Authorization or an API key header")
	f.StringVar(&rule.Credential, "credential", "", "name of a shared credential")
	f.StringVar(&rule.GuestEnv, "guest-env", "", "guest environment variable for a machine-only placeholder")
	secretEnv := f.String("secret-env", "", "workstation environment variable holding the real credential")
	if err := f.Parse(args[2:]); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New(usage)
	}
	client, err := credentialClient()
	if err != nil {
		return err
	}
	method := "GET"
	var body any
	switch action {
	case "grant":
		var secret, credentialID string
		if rule.Credential != "" {
			if *secretEnv != "" || rule.Host != "" || rule.Header != "" || rule.GuestEnv != "" || !namePattern.MatchString(rule.Credential) {
				return errors.New("the shared credential supplies the host, header and secret; use --credential NAME on its own")
			}
			var c sharedCredential
			if err := client.Call(ctx, "GET", "/credentials/"+rule.Credential, nil, &c); err != nil {
				return err
			}
			rule.Host, rule.Header = c.Host, c.Header
			credentialID = c.ID
		} else {
			if rule.Header == "" {
				rule.Header = "Authorization"
			}
			secret = os.Getenv(*secretEnv)
			if secret == "" {
				return errors.New("supply --credential or set --secret-env to a populated environment variable")
			}
		}
		if _, err := credentialDestination(rule.Host, rule.Header); err != nil {
			return err
		}
		method = "PUT"
		body = struct {
			egressRule
			Secret       string `json:"secret,omitempty"`
			CredentialID string `json:"credential_id,omitempty"`
		}{rule, secret, credentialID}
	case "revoke":
		if !ValidDomain(rule.Host) {
			return errors.New("supply the granted --host")
		}
		method = "DELETE"
	case "list", "sync":
		if f.NFlag() != 0 {
			return errors.New(usage)
		}
	default:
		return errors.New(usage)
	}
	var vm VM
	endpoint := "/vms/" + name
	if err := client.Call(ctx, "GET", endpoint, nil, &vm); err != nil {
		return err
	}
	endpoint += "/egress"
	if method != "GET" {
		endpoint += "/" + rule.Host
	}
	if action == "sync" {
		method = "POST"
		endpoint += "/sync"
	}
	var status egressView
	if err := client.call(ctx, method, endpoint, body, &status, http.Header{"If-Match": {vm.ID}}); err != nil {
		return err
	}
	if action == "list" {
		fmt.Fprintln(out, "Guest sync:", status.State)
		for _, entry := range status.Rules {
			source := entry.Credential
			if source == "" {
				source = "(machine only)"
			}
			fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", entry.Host, entry.Header, source, entry.GuestEnv)
		}
		return nil
	}
	if vm.State != "running" {
		fmt.Fprintln(out, "Policy saved. Guest enrollment will synchronize when the machine is running.")
		return nil
	}
	revision := status.Revision
	wait, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	for status.State == "pending" {
		select {
		case <-wait.Done():
			return fmt.Errorf("policy saved; inspect one egress list %s for synchronization status: %w", name, wait.Err())
		case <-time.After(300 * time.Millisecond):
		}
		if err := client.Call(wait, "GET", "/vms/"+name+"/egress", nil, &status); err != nil {
			return err
		}
		if status.Revision != revision {
			return errors.New("the policy changed during enrollment; inspect the current grants")
		}
	}
	if status.State == "error" {
		return fmt.Errorf("policy saved; guest setup failed; retry with one egress sync %s", name)
	}

	if action == "grant" {
		fmt.Fprintf(out, "Granted %s access to %s. Guest placeholder: /etc/one/egress/%s.token\n", name, rule.Host, rule.Host)
	} else {
		fmt.Fprintln(out, "Guest egress configuration synchronized.")
	}
	return nil
}

func credentialClient() (APIClient, error) {
	p, err := readProfile()
	if err != nil {
		return APIClient{}, err
	}
	u, err := url.Parse(p.Endpoint)
	if err != nil || u.Host == "" || u.User != nil || !(u.Scheme == "https" || (u.Scheme == "http" && (net.ParseIP(u.Hostname()).IsLoopback() || u.Hostname() == "localhost"))) {
		return APIClient{}, errors.New("credential management requires HTTPS or a loopback endpoint")
	}
	return APIClient{Profile: p}, nil
}
