package one

import (
	"context"
	"crypto/tls"
	"errors"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// The listener uses the address of the host end of the managed link. No
// wildcard or public listener is needed. TAPs can disappear when a guest stops.
func egressInterfaces(provider string) (map[netip.Prefix]bool, error) {
	links, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	result := map[netip.Prefix]bool{}
	for _, link := range links {
		if provider == "incus" && link.Name != "mfbr0" || provider != "incus" && !strings.HasPrefix(link.Name, "onetap") {
			continue
		}
		addrs, err := link.Addrs()
		if err != nil {
			return nil, err
		}
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() {
				result[p] = true
			}
		}
	}
	return result, nil
}

func (g *egressGateway) listenersNeeded(ctx context.Context, provider string) (map[string]bool, error) {
	rows, err := g.store.db.QueryContext(ctx, `SELECT DISTINCT json_extract(vm.data,'$.private_ip') FROM records vm
		JOIN records grantrow ON grantrow.kind='egress' AND json_extract(grantrow.data,'$.machine_id')=json_extract(vm.data,'$.id')
		WHERE vm.kind='vm' AND json_extract(vm.data,'$.state')='running' AND json_extract(vm.data,'$.desired_state')='running'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	needed := map[string]bool{}
	var links map[netip.Prefix]bool
	for rows.Next() {
		var addr string
		if err := rows.Scan(&addr); err != nil {
			return nil, err
		}
		if links == nil {
			links, err = egressInterfaces(provider)
			if err != nil {
				return nil, err
			}
		}
		ip, err := netip.ParseAddr(addr)
		if err != nil {
			return nil, err
		}
		for link := range links {
			if link.Contains(ip) {
				needed[net.JoinHostPort(link.Addr().String(), "7443")] = true
			}
		}
	}
	return needed, rows.Err()
}

func runEgress(ctx context.Context, e *Engine, wake <-chan struct{}) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	hostIP, _ := netip.ParseAddr(e.Config.PublicIP)
	tr.DialContext = func(ctx context.Context, _, address string) (net.Conn, error) {
		return dialEgress(ctx, address, hostIP)
	}
	defer tr.CloseIdleConnections()
	g := egressGateway{e.Store, tr}
	active := map[string]*http.Server{}
	var workers sync.WaitGroup
	defer func() {
		for _, s := range active {
			s.Close()
		}
		workers.Wait()
	}()
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	// Guest enrollment can spend nearly a minute inside a provider. Keep listener
	// reconciliation responsive while one or more machines are being configured.
	enroll := make(chan struct{}, 1)
	workers.Add(1)
	go func() {
		defer workers.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case <-enroll:
				e.syncPendingEgress(ctx)
			}
		}
	}()
	for ctx.Err() == nil {
		needed, err := g.listenersNeeded(ctx, e.Config.providerName())
		if err == nil {
			for addr, s := range active {
				if !needed[addr] {
					s.Close()
					delete(active, addr)
				}
			}
			for addr := range needed {
				if active[addr] != nil {
					continue
				}
				ln, err := net.Listen("tcp4", addr)
				if err != nil {
					log.Printf("egress listener %s: %v", addr, err)
					continue
				}
				cfg := &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: g.certificate, SessionTicketsDisabled: true}
				s := &http.Server{
					Handler: &g, ReadHeaderTimeout: 5 * time.Second,
					ReadTimeout: 65 * time.Second, WriteTimeout: 70 * time.Second,
					IdleTimeout: 30 * time.Second, MaxHeaderBytes: 32 << 10,
					BaseContext: func(net.Listener) context.Context { return ctx },
				}
				active[addr] = s
				workers.Add(1)
				go func() {
					defer workers.Done()
					if err := s.Serve(tls.NewListener(ln, cfg)); !errors.Is(err, http.ErrServerClosed) {
						log.Printf("egress listener: %v", err)
					}
				}()
			}
		} else if ctx.Err() == nil {
			log.Printf("egress network: %v", err)
		}
		select {
		case enroll <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-wake:
		}
	}
}
