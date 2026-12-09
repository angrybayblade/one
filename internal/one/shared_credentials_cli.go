package one

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"text/tabwriter"
)

func credentialsCLI(ctx context.Context, args []string, out, errOut io.Writer) error {
	usage := errors.New("usage: one credentials list | create NAME --host HOST --secret-env VAR [--guest-env VAR] [--header HEADER] | set-env NAME VAR|--clear | rotate NAME --secret-env VAR | delete NAME")
	if len(args) == 0 {
		return usage
	}
	action := args[0]
	if action == "list" {
		if len(args) != 1 {
			return usage
		}
		client, err := credentialClient()
		if err != nil {
			return err
		}
		var entries []sharedCredential
		if err := client.Call(ctx, "GET", "/credentials", nil, &entries); err != nil {
			return err
		}
		table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(table, "NAME\tHOST\tHEADER\tGUEST ENV\tMACHINES")
		for _, c := range entries {
			machines := strings.Join(c.Machines, ", ")
			if machines == "" {
				machines = "—"
			}
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", c.Name, c.Host, c.Header, c.GuestEnv, machines)
		}
		return table.Flush()
	}
	if len(args) < 2 || !namePattern.MatchString(args[1]) {
		return usage
	}
	c := newSharedCredential{Name: args[1]}
	f := flag.NewFlagSet("credentials "+action, flag.ContinueOnError)
	f.SetOutput(errOut)
	var env string
	var clearEnv bool
	switch action {
	case "create", "rotate":
		f.StringVar(&env, "secret-env", "", "workstation environment variable containing the credential")
		if action == "create" {
			f.StringVar(&c.GuestEnv, "guest-env", "", "guest environment variable for the VM placeholder")
			f.StringVar(&c.Host, "host", "", "exact upstream HTTPS hostname")
			f.StringVar(&c.Header, "header", "Authorization", "upstream credential header")
		}
	case "set-env":
		f.BoolVar(&clearEnv, "clear", false, "remove the guest environment variable")
	case "delete":
	default:
		return usage
	}
	if err := f.Parse(args[2:]); err != nil {
		return err
	}
	if action == "set-env" && !clearEnv {
		if f.NArg() != 1 || f.Arg(0) == "" {
			return usage
		}
		c.GuestEnv = f.Arg(0)
	} else if f.NArg() != 0 {
		return usage
	}
	if !validGuestEnv(c.GuestEnv) {
		return errGuestEnvName
	}
	if action == "create" || action == "rotate" {
		c.Secret = os.Getenv(env)
		if c.Secret == "" {
			return errors.New("set --secret-env to a populated environment variable")
		}
		if err := validateSecret(c.Secret); err != nil {
			return err
		}
	}
	client, err := credentialClient()
	if err != nil {
		return err
	}
	if action == "create" {
		if _, err := credentialDestination(c.Host, c.Header); err != nil {
			return err
		}
		if err := client.Call(ctx, "POST", "/credentials", c, nil); err != nil {
			return err
		}
		fmt.Fprintf(out, "Created %s for %s.\n", c.Name, c.Host)
		return nil
	}
	endpoint := "/credentials/" + c.Name
	var current sharedCredential
	if err := client.Call(ctx, "GET", endpoint, nil, &current); err != nil {
		return err
	}
	headers := http.Header{"If-Match": {current.ID}}
	if action == "set-env" {
		if err := client.call(ctx, "PATCH", endpoint, map[string]string{"guest_env": c.GuestEnv}, nil, headers); err != nil {
			return err
		}
		fmt.Fprintf(out, "Saved guest environment for %s. Changes apply to new SSH sessions after guest sync.\n", c.Name)
		return nil
	}
	if action == "rotate" {
		if err := client.call(ctx, "PUT", endpoint, map[string]string{"secret": c.Secret}, nil, headers); err != nil {
			return err
		}
		fmt.Fprintf(out, "Rotated %s. New requests use the updated credential.\n", c.Name)
		return nil
	}
	if err := client.call(ctx, "DELETE", endpoint, nil, nil, headers); err != nil {
		return err
	}
	fmt.Fprintf(out, "Deleted %s.\n", c.Name)
	return nil
}
