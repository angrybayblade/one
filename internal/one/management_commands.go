package one

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"golang.org/x/term"
)

const managementHelp = `ls                       List machines
status                   Show host capacity
info NAME                Show a machine and its app URL
up NAME                  Create or start a machine
start|stop|restart NAME  Change machine state
resize NAME              Change resources
delete NAME              Delete a machine and its disk (exec requires --yes)
help | exit

Sizing for up and resize: --cpu 2 --memory 2GiB --disk 20GiB
`

func (s *Server) managementPrompt(ctx context.Context, t *term.Terminal, grant Credential) error {
	fmt.Fprintf(t, "one.  %s\nType help for commands.\n", s.Engine.Config.dashboardName())
	if vms, err := s.Engine.VMs(); err == nil {
		running := 0
		for _, v := range vms {
			if v.State == "running" {
				running++
			}
		}
		fmt.Fprintf(t, "%d total · %d running\n", len(vms), running)
	}
	t.AutoCompleteCallback = func(line string, pos int, key rune) (string, int, bool) {
		if key != '\t' || pos != len(line) {
			return "", 0, false
		}
		prefix, part, hasSpace := strings.Cut(line, " ")
		options := []string{"ls", "info", "status", "up", "start", "stop", "restart", "resize", "delete", "help", "exit"}
		if hasSpace {
			vms, err := s.Engine.VMs()
			if err != nil {
				return "", 0, false
			}
			options = nil
			for _, v := range vms {
				if validName(v.Name) {
					options = append(options, v.Name)
				}
			}
		} else {
			part = prefix
		}
		match := ""
		for _, option := range options {
			if strings.HasPrefix(option, part) {
				if match != "" {
					return "", 0, false
				}
				match = option
			}
		}
		if match == "" {
			return "", 0, false
		}
		line = strings.TrimSuffix(line, part) + match + " "
		return line, len(line), true
	}
	for {
		line, err := t.ReadLine()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if line == "exit" || line == "quit" {
			return nil
		}
		if err := s.managementCommand(ctx, t, grant, line, t); err != nil {
			fmt.Fprintln(t, "Error:", err)
		}
	}
}

// Parse a closed command language. Never pass input to the workstation CLI,
// a shell, a filesystem API, or a provider executable.
func (s *Server) managementCommand(ctx context.Context, out io.Writer, grant Credential, line string, t *term.Terminal) error {
	if ctx.Err() != nil || !s.managementLive(grant) {
		return errors.New("management approval expired")
	}
	if len(line) > 4096 || strings.IndexFunc(line, unicode.IsControl) >= 0 {
		return errors.New("invalid command")
	}
	args := strings.Fields(line)
	if len(args) == 0 {
		return errors.New("command required")
	}
	action := args[0]
	e := s.Engine
	if len(args) == 1 {
		switch action {
		case "help":
			_, err := io.WriteString(out, managementHelp)
			return err
		case "ls", "list":
			vms, err := e.VMs()
			if err != nil {
				return errors.New("cannot read inventory")
			}
			w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "NAME\tSTATE\tVCPU\tMEMORY MiB\tDISK GiB")
			slices.SortFunc(vms, func(a, b VM) int { return strings.Compare(a.Name, b.Name) })
			for _, v := range vms {
				fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%d\n", v.Name, cleanTerminal(v.State), v.Resources.CPU, v.Resources.Memory, v.Resources.Disk)
			}
			return w.Flush()
		case "status":
			c, err := e.Capacity(ctx)
			if err != nil {
				return errors.New("cannot read host capacity")
			}
			fmt.Fprintf(out, "%s   %s\nAllocated / usable\nCPU     %d / %d vCPU\nMemory  %d / %d MiB\nDisk    %d / %d GiB\n", e.Config.dashboardName(), e.Config.providerName(), c.Allocated.CPU, c.Total.CPU-c.Reserved.CPU, c.Allocated.Memory, c.Total.Memory-c.Reserved.Memory, c.Allocated.Disk, c.Total.Disk-c.Reserved.Disk)
			return nil
		}
	}
	if !slices.Contains([]string{"info", "up", "start", "stop", "restart", "resize", "delete"}, action) {
		return errors.New("unknown command or extra arguments. Type help")
	}
	if len(args) < 2 || !validName(args[1]) {
		return errors.New("supply a valid machine name")
	}
	name := args[1]
	args = args[2:]
	var v VM
	err := e.Store.Get("vm", name, &v)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return errors.New("cannot read machine")
	}
	exists := err == nil
	if !exists && action != "up" {
		return errors.New("machine not found")
	}
	if len(args) > 0 && action != "up" && action != "resize" && !(action == "delete" && len(args) == 1 && args[0] == "--yes") {
		return errors.New("unexpected arguments")
	}
	switch action {
	case "info":
		e.Config.endpoints(&v)
		fmt.Fprintf(out, "%s  %s  %d vCPU  %d MiB  %d GiB disk\n%s  %s\n", name, cleanTerminal(v.State), v.Resources.CPU, v.Resources.Memory, v.Resources.Disk, v.URL, v.Visibility)
		return nil
	case "delete":
		if len(args) == 0 || t != nil {
			if t == nil {
				return errors.New("permanent disk deletion requires delete NAME --yes")
			}
			fmt.Fprintf(t, "Permanently delete %s and its disk? Type the machine name to confirm.\n", name)
			answer, err := t.ReadLine()
			if err != nil || answer != name {
				return errors.New("deletion cancelled")
			}
		}
	case "up", "resize":
		resources := v.Resources
		if !exists {
			resources = Resources{CPU: 1, Memory: 1024, Disk: 10}
		}
		if action == "resize" && len(args) == 0 {
			return errors.New("choose --cpu, --memory or --disk")
		}
		f := flag.NewFlagSet(action, flag.ContinueOnError)
		f.SetOutput(io.Discard)
		f.IntVar(&resources.CPU, "cpu", resources.CPU, "")
		memory := f.String("memory", fmt.Sprintf("%dMiB", resources.Memory), "")
		disk := f.String("disk", fmt.Sprintf("%dGiB", resources.Disk), "")
		if f.Parse(args) != nil || f.NArg() != 0 {
			return errors.New("invalid sizing options. Type help")
		}
		if resources.Memory, err = quantity(*memory, "memory"); err != nil {
			return err
		}
		if resources.Disk, err = quantity(*disk, "disk"); err != nil {
			return err
		}
		if err := resources.Validate(); err != nil {
			return err
		}
		if action == "up" {
			if !exists {
				action = "create"
			} else if resources != v.Resources {
				return errors.New("machine exists with different resources. Use resize")
			} else if v.State == "running" && v.Desired == "running" {
				fmt.Fprintln(out, name, "already running")
				return nil
			} else {
				action = "start"
			}
		}
		v.Resources = resources
	}
	done, ok := e.Config.beginWork()
	if !ok {
		return errors.New("One is updating. Retry shortly")
	}
	defer done()
	if !s.managementLive(grant) {
		return errors.New("management approval expired")
	}
	op, err := e.Submit(ctx, action, name, VM{ID: v.ID, Resources: v.Resources})
	if err != nil {
		return errors.New(cleanTerminal(err.Error()))
	}
	wait, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	result := e.waitOperation(wait, op)
	switch result.Status {
	case "succeeded":
		fmt.Fprintln(out, action, name, "succeeded")
		return nil
	case "failed":
		return fmt.Errorf("%s failed. Check Activity for %s", action, op.ID)
	default:
		return fmt.Errorf("result unknown. Check Activity for %s", op.ID)
	}
}

func cleanTerminal(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s)
}
