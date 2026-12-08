package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	firstVMPort = 2201
	lastVMPort  = 2299
	demoIPv4    = "203.0.113.10"
)

var vmNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

type virtualMachine struct {
	Name       string `json:"name"`
	State      string `json:"state"`
	SSHPort    int    `json:"ssh_port"`
	SSHCommand string `json:"ssh_command"`
}

type vmAction struct {
	kind      string
	name      string
	publicKey string
}

type fleetOperation func(context.Context, string, vmAction) ([]virtualMachine, error)

func sshCommand(name, ip, domain string, port int) string {
	dest := ip
	if domain != "" {
		dest = name + "." + domain
	}
	return fmt.Sprintf("ssh -4 -p %d fleet@%s", port, dest)
}

func validIPv4(value string) bool {
	address, err := netip.ParseAddr(value)
	return err == nil && address.Is4() && address.IsGlobalUnicast()
}

func validVMDomain(domain string) bool {
	if domain == "" {
		return true
	}
	if len(domain) > 189 {
		return false
	}
	for label := range strings.SplitSeq(domain, ".") {
		if !vmNamePattern.MatchString(label) {
			return false
		}
	}
	return true
}

func authorizedKey(value string) (string, bool) {
	if strings.ContainsAny(value, "\r\n") {
		return "", false
	}
	parts := strings.Fields(value)
	if len(parts) < 2 {
		return "", false
	}
	switch parts[0] {
	case "ssh-ed25519", "ssh-rsa", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521", "sk-ssh-ed25519@openssh.com", "sk-ecdsa-sha2-nistp256@openssh.com":
	default:
		return "", false
	}
	key, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil || len(key) <= 4+len(parts[0]) || int(binary.BigEndian.Uint32(key[:4])) != len(parts[0]) || string(key[4:4+len(parts[0])]) != parts[0] {
		return "", false
	}
	return parts[0] + " " + parts[1], true
}

func shellArgument(arg string) string {
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

func newIncusFleet(binary, publicIP, domain string) fleetOperation {
	script, err := files.ReadFile("installer/vms.sh")
	if err != nil {
		panic(err)
	}
	return func(ctx context.Context, target string, action vmAction) ([]virtualMachine, error) {
		args := []string{action.kind}
		if action.kind != "list" {
			args = append(args, action.name)
		}
		if action.kind == "create" {
			if publicIP == "" {
				return nil, errors.New("Restart the dashboard with -public-ip set to the host's public IPv4.")
			}
			args = append(args, publicIP, action.publicKey)
		}
		for i := range args {
			args[i] = shellArgument(args[i])
		}
		commandArgs := " /bin/sh -s -- " + strings.Join(args, " ")
		command := `if [ "$(id -u)" -eq 0 ]; then exec` + commandArgs + `; else exec sudo -n` + commandArgs + `; fi`
		result, err := sshProcess(ctx, binary, target, command, string(script)).Output()
		if ctx.Err() != nil {
			return nil, fmt.Errorf("VM operation interrupted: %w", ctx.Err())
		}
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) && len(exit.Stderr) > 0 {
				detail := strings.TrimSpace(string(exit.Stderr))
				if len(detail) > 2000 {
					detail = detail[len(detail)-2000:]
				}
				return nil, fmt.Errorf("Incus operation failed: %s", detail)
			}
			return nil, fmt.Errorf("VM operation over SSH: %w", err)
		}
		return parseVMList(string(result), domain)
	}
}

func parseVMList(output, domain string) ([]virtualMachine, error) {
	csvReader := csv.NewReader(strings.NewReader(output))
	csvReader.FieldsPerRecord = 4
	records, err := csvReader.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("read Incus VM inventory: %w", err)
	}
	vms := make([]virtualMachine, 0, len(records))
	for _, record := range records {
		name, state, rawPort, ip := record[0], record[1], record[2], record[3]
		port, err := strconv.Atoi(rawPort)
		if err != nil || port < firstVMPort || port > lastVMPort || !vmNamePattern.MatchString(name) || !validIPv4(ip) {
			return nil, fmt.Errorf("invalid SSH endpoint in the Incus inventory for %q", name)
		}
		vms = append(vms, virtualMachine{name, strings.ToLower(state), port, sshCommand(name, ip, domain, port)})
	}
	return vms, nil
}

func newDemoFleet() fleetOperation {
	hosts := make(map[string][]virtualMachine)
	return func(_ context.Context, target string, action vmAction) ([]virtualMachine, error) {
		vms := hosts[target]
		index := slices.IndexFunc(vms, func(vm virtualMachine) bool { return vm.Name == action.name })
		switch action.kind {
		case "list":
		case "create":
			if index >= 0 {
				return nil, fmt.Errorf("A VM named %s already exists.", action.name)
			}
			port := firstVMPort
			for ; port <= lastVMPort; port++ {
				if !slices.ContainsFunc(vms, func(vm virtualMachine) bool { return vm.SSHPort == port }) {
					break
				}
			}
			if port > lastVMPort {
				return nil, errors.New("No SSH ports are available.")
			}
			vms = append(vms, virtualMachine{action.name, "running", port, sshCommand(action.name, demoIPv4, "", port)})
		default:
			if index < 0 {
				return nil, fmt.Errorf("VM %s does not exist.", action.name)
			}
			switch action.kind {
			case "start":
				vms[index].State = "running"
			case "stop":
				vms[index].State = "stopped"
			case "delete":
				vms = slices.Delete(vms, index, index+1)
			}
		}
		hosts[target] = vms
		return append([]virtualMachine{}, vms...), nil
	}
}

func (ui *installerUI) vmRequest(w http.ResponseWriter, r *http.Request) {
	action := vmAction{kind: "list"}
	if r.Method == http.MethodPost {
		if !ui.validOrigin(w, r) {
			return
		}
		action.kind = r.PathValue("action")
		switch action.kind {
		case "":
			action.kind = "create"
			r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid VM form", http.StatusBadRequest)
				return
			}
			action.name = strings.TrimSpace(r.PostForm.Get("name"))
			if !ui.demo {
				var ok bool
				action.publicKey, ok = authorizedKey(strings.TrimSpace(r.PostForm.Get("public_key")))
				if !ok {
					http.Error(w, "Paste a single OpenSSH public key, such as the contents of id_ed25519.pub.", http.StatusBadRequest)
					return
				}
			}
		case "start", "stop", "delete":
			action.name = r.PathValue("name")
		default:
			http.NotFound(w, r)
			return
		}
		if !vmNamePattern.MatchString(action.name) {
			http.Error(w, "Use a VM name with up to 63 lowercase letters, digits, or hyphens, starting and ending with a letter or digit.", http.StatusBadRequest)
			return
		}
	}

	ui.mu.Lock()
	current := ui.current
	if ui.vmActive || current.Active || current.Stage != "ready" || ui.fleet == nil {
		ui.mu.Unlock()
		http.Error(w, "Finish the current operation and connect an Incus host first.", http.StatusConflict)
		return
	}
	ui.vmActive = true
	ui.mu.Unlock()
	defer func() {
		ui.mu.Lock()
		ui.vmActive = false
		ui.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Minute)
	defer cancel()
	vms, err := ui.fleet(ctx, current.Target, action)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(vms)
}
