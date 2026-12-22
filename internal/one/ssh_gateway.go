package one

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

var controlSocket = sshSocket("/run/one-ssh-control/broker.sock")
var gatewaySocket = sshSocket("/run/one-ssh-gateway/http.sock")

func sshSocket(path string) string {
	if runtime.GOOS == "darwin" {
		if dir := os.Getenv("ONE_SSH_SOCKET_DIR"); filepath.IsAbs(dir) {
			return filepath.Join(dir, filepath.Base(path))
		}
	}
	return path
}

const connectPath = "/api/v1/ssh/connect"

// The Mac reaches the development controller through its Lima SSH forward.
// Keep ticket redemption and guest sockets in the same isolated gateway as
// deployed fleets. Only the fixed Unix socket is a valid upstream.
var devSSHProxy = &httputil.ReverseProxy{
	Rewrite: func(r *httputil.ProxyRequest) {
		r.Out.URL.Scheme = "http"
		r.Out.URL.Host = "one.localhost"
		r.Out.Host = "one.localhost"
		r.Out.Header.Set("X-One-Client-IP", "127.0.0.1")
	},
	Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", gatewaySocket)
	}},
}

// A successful broker reply carries a socket. This reply carries no descriptor.
const sshRateLimitedReply byte = 2

type redemption struct {
	Probe                     bool `json:",omitempty"`
	Dashboard, Ticket, Source string
	Proof                     []byte
}

func listenSSH(path string) (*net.UnixListener, error) {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSocket == 0 {
		return nil, errors.New("refusing to replace non-socket")
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(path, 0660); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}
func gatewayAvailable() bool {
	c, err := net.DialTimeout("unix", gatewaySocket, time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func (s *Server) broker(ctx context.Context, l *net.UnixListener) {
	defer l.Close()
	var workers sync.WaitGroup
	defer workers.Wait()
	stop := context.AfterFunc(ctx, func() { l.Close() })
	defer stop()
	slots := make(chan struct{}, s.Engine.Config.limits().Host+32)
	for {
		c, err := l.AcceptUnix()
		if err != nil {
			return
		}
		select {
		case slots <- struct{}{}:
			workers.Go(func() { defer func() { <-slots }(); s.redeem(ctx, c) })
		default:
			c.Close()
		}
	}
}
func (s *Server) redeem(parent context.Context, control *net.UnixConn) {
	defer control.Close()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	job, stop := context.WithTimeout(ctx, time.Duration(s.Engine.Config.limits().Timeout)*time.Second)
	defer stop()
	deadline, _ := job.Deadline()
	control.SetDeadline(deadline)
	var req redemption
	c := s.Engine.Config
	if json.NewDecoder(io.LimitReader(control, 16384)).Decode(&req) != nil || req.Dashboard != c.httpsHost(c.dashboardName()) {
		return
	}
	if req.Probe {
		_, _ = control.Write([]byte("ready"))
		return
	}
	h := &s.ssh
	g, ok := h.consume(h.tickets, req.Ticket)
	if !ok || !s.verifyProof(g, "redeem", req.Ticket, req.Proof) || !s.live(g) {
		if s.sshFailureLimited(req.Source) {
			_, _ = control.Write([]byte{sshRateLimitedReply})
		}
		return
	}
	done, ok := c.beginWork()
	if !ok {
		return
	}
	defer done()
	a := s.reserve(g, cancel)
	if a == nil {
		s.auditSSH("limit reached", "", g.Device)
		return
	}
	defer func() { h.mu.Lock(); delete(h.active, a.ID); h.mu.Unlock() }()
	guest, err := s.dialSSH(job, a)
	if err != nil {
		s.auditSSH("rejected", a.Machine, g.Device)
		return
	}
	defer guest.Close()
	if job.Err() != nil || sendGuest(control, guest) != nil {
		return
	}
	stop()
	event := "disconnected"
	defer func() { s.auditSSH(event, a.Machine, g.Device) }()
	// Shut down the shared socket before writing audit data, even when the
	// gateway still holds its copy of the descriptor.
	defer guest.(*net.TCPConn).CloseWrite()
	defer guest.(*net.TCPConn).CloseRead()
	s.auditSSH("connected", a.Machine, g.Device)
	control.SetReadDeadline(time.Time{})
	go func() { var b [1]byte; control.Read(b[:]); cancel() }()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !s.live(g) {
				event = "revoked"
				return
			}
			control.SetWriteDeadline(time.Now().Add(time.Second))
			if _, err = control.Write([]byte{1}); err != nil {
				return
			}
		}
	}
}

func runGateway(ctx context.Context) error {
	l, err := listenSSH(gatewaySocket)
	if err != nil {
		return err
	}
	defer l.Close()
	server := &http.Server{Handler: sshGateway{controlSocket}, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 16384}
	stop := context.AfterFunc(ctx, func() { server.Close() })
	defer stop()
	err = server.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

type sshGateway struct{ socket string }

func (gateway sshGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// This path is only on the private Unix listener. Ingress routes the
	// exact connect path, never this probe. It issues no tickets or guest FDs.
	if r.Method == http.MethodGet && r.URL.Path == "/ready" {
		ctl, err := net.DialTimeout("unix", gateway.socket, time.Second)
		if err == nil {
			defer ctl.Close()
			ctl.SetDeadline(time.Now().Add(time.Second))
			var reply [5]byte
			if json.NewEncoder(ctl).Encode(redemption{Dashboard: r.Host, Probe: true}) == nil {
				if _, err = io.ReadFull(ctl, reply[:]); err == nil && string(reply[:]) == "ready" {
					w.WriteHeader(http.StatusNoContent)
					return
				}
			}
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	ticket, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	proof, err := base64.StdEncoding.DecodeString(r.Header.Get("X-One-Proof"))
	if !nonBrowser(r) || r.Method != "GET" || r.URL.Path != connectPath || !websocket.IsWebSocketUpgrade(r) || !ok || len(ticket) != 64 || err != nil || len(proof) == 0 || len(proof) > 4096 {
		http.Error(w, "SSH authorization required", 403)
		return
	}
	ctl, err := net.DialTimeout("unix", gateway.socket, 2*time.Second)
	if err != nil {
		http.Error(w, "SSH controller unavailable", 503)
		return
	}
	defer ctl.Close()
	ctl.SetDeadline(time.Now().Add(10 * time.Second))
	// The trusted ingress overwrites this header on the private Unix socket.
	// Missing or invalid addresses share one failure bucket.
	source := net.ParseIP(r.Header.Get("X-One-Client-IP")).String()
	req := redemption{Dashboard: r.Host, Ticket: ticket, Proof: proof, Source: source}
	if json.NewEncoder(ctl).Encode(req) != nil {
		http.Error(w, "SSH controller unavailable", 503)
		return
	}
	guest, err := receiveGuest(ctl.(*net.UnixConn))
	if errors.Is(err, errSSHRate) {
		http.Error(w, err.Error(), http.StatusTooManyRequests)
		return
	}
	if err != nil {
		http.Error(w, "SSH authorization expired or rejected", 403)
		return
	}
	defer guest.Close()
	up := websocket.Upgrader{HandshakeTimeout: 5 * time.Second, EnableCompression: false}
	ws, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	go func() {
		defer ws.Close()
		var b [1]byte
		for {
			ctl.SetReadDeadline(time.Now().Add(4 * time.Second))
			if _, err := io.ReadFull(ctl, b[:]); err != nil || b[0] != 1 {
				return
			}
		}
	}()
	bridgeSSH(ws, guest, guest)
}

// Stream bounded binary frames. A slow peer applies backpressure directly
// to the reader. The caller owns both endpoints and closes them on return.
func bridgeSSH(ws *websocket.Conn, src io.Reader, dst io.Writer) error {
	ws.SetReadLimit(64 << 10)
	refresh := func(string) error { return ws.SetReadDeadline(time.Now().Add(75 * time.Second)) }
	ws.SetPongHandler(refresh)
	refresh("")
	done := make(chan error, 2)
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				ws.SetWriteDeadline(time.Now().Add(time.Minute))
				if e := ws.WriteMessage(websocket.BinaryMessage, buf[:n]); e != nil {
					done <- e
					return
				}
			}
			if err != nil {
				done <- err
				return
			}
		}
	}()
	go func() {
		for {
			kind, reader, err := ws.NextReader()
			if err != nil {
				done <- err
				return
			}
			if kind != websocket.BinaryMessage {
				done <- errors.New("invalid tunnel frame")
				return
			}
			if _, err = io.Copy(dst, reader); err != nil {
				done <- err
				return
			}
		}
	}()
	tick := time.NewTicker(20 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			if err := ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
				return err
			}
		case err := <-done:
			return err
		}
	}
}
