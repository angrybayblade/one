package main

import (
	"context"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

//go:embed installer/*.sh ui/index.html ui/app.js ui/style.css ui/vms.js
var files embed.FS

var destinationPattern = regexp.MustCompile(`^([a-zA-Z0-9_][a-zA-Z0-9_.-]*@)?[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

type progress struct {
	Target string `json:"target"`
	Stage  string `json:"stage"`
	Detail string `json:"detail,omitempty"`
	Active bool   `json:"active"`
	Error  string `json:"error,omitempty"`
}

type enrollment func(context.Context, string, func(string, string)) error

type installerUI struct {
	address  string
	demo     bool
	enroll   enrollment
	fleet    fleetOperation
	mu       sync.Mutex
	current  progress
	vmActive bool
}

func (ui *installerUI) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		ui.serveFile(w, "ui/index.html", "text/html; charset=utf-8")
	})
	mux.HandleFunc("GET /app.js", func(w http.ResponseWriter, r *http.Request) {
		ui.serveFile(w, "ui/app.js", "text/javascript; charset=utf-8")
	})
	mux.HandleFunc("GET /vms.js", func(w http.ResponseWriter, r *http.Request) {
		ui.serveFile(w, "ui/vms.js", "text/javascript; charset=utf-8")
	})
	mux.HandleFunc("GET /style.css", func(w http.ResponseWriter, r *http.Request) {
		ui.serveFile(w, "ui/style.css", "text/css; charset=utf-8")
	})
	mux.HandleFunc("GET /status", ui.status)
	mux.HandleFunc("POST /enroll", ui.start)
	mux.HandleFunc("GET /vms", ui.vmRequest)
	mux.HandleFunc("POST /vms", ui.vmRequest)
	mux.HandleFunc("POST /vms/{name}/{action}", ui.vmRequest)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != ui.address {
			http.Error(w, "Invalid host", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; form-action 'self'")
		mux.ServeHTTP(w, r)
	})
}

func (ui *installerUI) serveFile(w http.ResponseWriter, name, contentType string) {
	body, err := files.ReadFile(name)
	if err != nil {
		http.Error(w, "Cannot load installer page", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", contentType)
	_, _ = w.Write(body)
}

func (ui *installerUI) status(w http.ResponseWriter, r *http.Request) {
	ui.mu.Lock()
	current := ui.current
	ui.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		progress
		Demo bool `json:"demo"`
	}{current, ui.demo})
}

func (ui *installerUI) validOrigin(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Origin") != "http://"+ui.address {
		http.Error(w, "Invalid request origin", http.StatusForbidden)
		return false
	}
	return true
}

func (ui *installerUI) start(w http.ResponseWriter, r *http.Request) {
	if !ui.validOrigin(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	target := r.PostForm.Get("target")
	if len(target) > 253 || !destinationPattern.MatchString(target) {
		http.Error(w, "Enter an SSH host or user@host", http.StatusBadRequest)
		return
	}

	ui.mu.Lock()
	if ui.current.Active || ui.vmActive {
		ui.mu.Unlock()
		http.Error(w, "A host operation is already running", http.StatusConflict)
		return
	}
	ui.current = progress{Target: target, Stage: "connecting", Active: true}
	ui.mu.Unlock()

	go ui.run(target)
	w.WriteHeader(http.StatusAccepted)
}

func (ui *installerUI) run(target string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	err := ui.enroll(ctx, target, func(stage, detail string) {
		ui.mu.Lock()
		defer ui.mu.Unlock()
		if stage != "" {
			ui.current.Stage = stage
		}
		ui.current.Detail = detail
	})

	ui.mu.Lock()
	defer ui.mu.Unlock()
	ui.current.Active = false
	if err != nil {
		ui.current.Error = err.Error()
		return
	}
	ui.current.Stage = "ready"
	ui.current.Detail = "Incus, storage, guest bridge, and VM profile verified."
}

func demoEnrollment(ctx context.Context, target string, report func(string, string)) error {
	for _, stage := range []string{"preflight", "packages", "configure", "verify"} {
		report(stage, "Simulating this step locally.")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(450 * time.Millisecond):
		}
	}
	return nil
}

func main() {
	port := flag.Int("port", 0, "loopback installer port (0 picks an available port)")
	demo := flag.Bool("demo", false, "simulate enrollment and VM management without opening an SSH connection")
	host := flag.String("host", "", "SSH destination of an already prepared host")
	publicIP := flag.String("public-ip", "", "public IPv4 assigned to the Incus host, required to create real VMs")
	domain := flag.String("vm-domain", "", "optional wildcard DNS suffix pointing at the public IPv4")
	flag.Parse()
	if *host != "" && (len(*host) > 253 || !destinationPattern.MatchString(*host)) {
		log.Fatal("-host must be an SSH host or user@host")
	}
	if *publicIP != "" && !validIPv4(*publicIP) {
		log.Fatal("-public-ip must be an IPv4 address")
	}
	vmDomain := strings.ToLower(strings.TrimSuffix(*domain, "."))
	if !validVMDomain(vmDomain) {
		log.Fatal("-vm-domain must be a DNS suffix without a wildcard")
	}

	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		log.Fatal(err)
	}
	ui := installerUI{
		address: listener.Addr().String(),
		demo:    *demo,
		enroll:  newSSHInstaller("ssh").enroll,
		fleet:   newIncusFleet("ssh", *publicIP, vmDomain),
	}
	if *demo {
		ui.enroll = demoEnrollment
		ui.fleet = newDemoFleet()
	}
	if *host != "" {
		ui.current = progress{Target: *host, Stage: "ready", Detail: "Using an already prepared Incus host."}
	}
	fmt.Fprintf(os.Stdout, "Open http://%s\n", ui.address)
	server := http.Server{Handler: ui.handler(), ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(server.Serve(listener))
}
