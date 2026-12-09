package one

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"time"
)

// Only the public portion of a grant is returned to the owner or installed in a guest.
type egressRule struct {
	Credential string `json:"credential,omitempty"`
	Host       string `json:"host"`
	Header     string `json:"header"`
	GuestEnv   string `json:"guest_env,omitempty"`
}
type egressEnrollment struct {
	egressRule
	Placeholder string `json:"placeholder"`
	CA          string `json:"ca"`
}
type egressGrant struct {
	egressEnrollment
	MachineID string `json:"machine_id"`
	Secret    string `json:"secret,omitempty"`
	Cert      string `json:"cert"`
	Key       string `json:"key"`
}

var keyHeader = regexp.MustCompile(`(?i)^([a-z0-9]+-)*(api-?key|token|subscription-key)$`)

func credentialDestination(host, header string) (string, error) {
	if !ValidDomain(host) || net.ParseIP(host) != nil || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return "", errors.New("supply one exact API hostname")
	}
	header = http.CanonicalHeaderKey(header)
	if header != "Authorization" && (len(header) > 64 || !keyHeader.MatchString(header) || strings.HasPrefix(header, "Proxy-") || strings.HasPrefix(header, "Sec-")) {
		return "", errors.New("use Authorization or an API key header such as X-Api-Key")
	}
	return header, nil
}

// Each grant has its own trust anchor. Discard the CA signing key after issuing the
// single leaf, so even a compromised gateway key can only serve the configured name.
func (g *egressGrant) issueCertificate() error {
	now := time.Now()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	ca := &x509.Certificate{
		Subject:   pkix.Name{CommonName: "One egress " + g.Host},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(2, 0, 0),
		IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true, KeyUsage: x509.KeyUsageCertSign,
		PermittedDNSDomainsCritical: true, PermittedDNSDomains: []string{g.Host},
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		return err
	}
	leaf := &x509.Certificate{
		DNSNames: []string{g.Host}, NotBefore: ca.NotBefore, NotAfter: now.AddDate(1, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	encode := func(kind string, b []byte) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: b}))
	}
	g.CA, g.Cert, g.Key = encode("CERTIFICATE", caDER), encode("CERTIFICATE", der), encode("EC PRIVATE KEY", keyDER)
	return nil
}

func (s *Server) egressRules(w http.ResponseWriter, r *http.Request) {
	e := s.Engine
	if !builtinEgress(e.Config.providerName()) {
		fail(w, 400, errors.New("credential egress requires an Incus, Firecracker, or QEMU host"))
		return
	}
	var in struct {
		egressRule
		Secret       string `json:"secret"`
		CredentialID string `json:"credential_id,omitempty"`
	}
	if r.Method == "PUT" && !decode(w, r, &in) {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var vm VM
	if err := e.Store.Get("vm", r.PathValue("name"), &vm); err != nil {
		fail(w, 404, errors.New("machine not found"))
		return
	}
	host := r.PathValue("host")
	id := vm.ID + "/" + host
	mutating := r.Method == http.MethodPut || r.Method == http.MethodDelete || r.Method == http.MethodPost
	if mutating && r.Header.Get("If-Match") != vm.ID {
		fail(w, 409, errors.New("machine identity changed; refresh the machine and retry"))
		return
	}
	var updated *egressGrant
	switch r.Method {
	case "PUT":
		in.Host = host
		guestEnv := in.GuestEnv
		if in.Credential != "" {
			if in.Secret != "" || in.GuestEnv != "" {
				fail(w, 400, errors.New("the shared credential supplies the secret and guest environment variable"))
				return
			}
			entries, err := e.Store.sharedCredentials(in.Credential)
			if err != nil {
				fail(w, 500, errors.New("cannot read shared credential"))
				return
			}
			if len(entries) == 0 {
				fail(w, 404, errors.New("shared credential not found"))
				return
			}
			c := entries[0]
			if in.CredentialID != "" && in.CredentialID != c.ID {
				fail(w, 409, errors.New("shared credential changed; reopen the grant editor or retry the CLI command"))
				return
			}
			if c.Host != host || (in.Header != "" && http.CanonicalHeaderKey(in.Header) != c.Header) {
				fail(w, 400, errors.New("grant must use the shared credential's hostname and header"))
				return
			}
			in.Header = c.Header
			guestEnv = c.GuestEnv
		} else if in.CredentialID != "" {
			fail(w, 400, errors.New("credential_id requires a shared credential name"))
			return
		} else if err := validateSecret(in.Secret); err != nil {
			fail(w, 400, err)
			return
		}
		if !validGuestEnv(guestEnv) {
			fail(w, 400, errGuestEnvName)
			return
		}
		if err := e.checkGuestEnv(vm, host, guestEnv); err != nil {
			if errors.Is(err, errGuestEnvConflict) {
				fail(w, 409, err)
			} else {
				fail(w, 500, errors.New("cannot check machine grants"))
			}
			return
		}
		header, err := credentialDestination(host, in.Header)
		if err != nil {
			fail(w, 400, err)
			return
		}
		in.Header = header
		g, err := e.Store.grantForUpdate(id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			fail(w, 500, errors.New("cannot read grant"))
			return
		}
		g.MachineID, g.egressRule, g.Secret = vm.ID, in.egressRule, in.Secret
		if g.Placeholder == "" {
			g.Placeholder = "one_" + randomToken()
		}
		pair, certErr := tls.X509KeyPair([]byte(g.Cert), []byte(g.Key))
		if certErr != nil || pair.Leaf == nil || time.Until(pair.Leaf.NotAfter) < 30*24*time.Hour {
			if err := g.issueCertificate(); err != nil {
				fail(w, 500, errors.New("cannot issue grant certificate"))
				return
			}
		}
		updated = &g
	}
	if mutating {
		if err := e.saveEgressPolicy(vm, id, r.Method, updated); err != nil {
			fail(w, 500, errors.New("cannot save egress policy"))
			return
		}
		select {
		case s.egressWake <- struct{}{}:
		default:
		}
	}
	status, err := e.egressStatus(vm)
	if err != nil {
		fail(w, 500, errors.New("cannot read egress policy"))
		return
	}
	respond(w, 200, status)
}

func builtinEgress(name string) bool {
	return name == "incus" || name == "firecracker" || name == "qemu"
}

type egressGateway struct {
	store     *Store
	transport http.RoundTripper
}

// Bind both TLS and HTTP to the live machine identity, including on reused
// connections. Each stage selects only the material it consumes.
const egressJoin = ` FROM records vm JOIN records rule ON rule.kind='egress'
    AND rule.id=json_extract(vm.data,'$.id') || '/' || ?`
const egressPeer = ` WHERE vm.kind='vm' AND json_extract(vm.data,'$.private_ip')=?
    AND json_extract(vm.data,'$.state')='running' AND json_extract(vm.data,'$.desired_state')='running'`

const liveEgressGrant = egressJoin + egressPeer
const liveEgressGrantWithShared = egressJoin + ` LEFT JOIN records c ON c.kind='egress-credential'
	AND c.id=json_extract(rule.data,'$.credential') AND json_extract(c.data,'$.host')=json_extract(rule.data,'$.host')
	AND json_extract(c.data,'$.header')=json_extract(rule.data,'$.header')` + egressPeer

type requestCredential struct {
	Header, Placeholder, SealedSecret string
	secretScope                       egressScope
}

func (g *egressGateway) lookup(peer, host string) (requestCredential, error) {
	var cred requestCredential
	ip, _, err := net.SplitHostPort(peer)
	if err != nil {
		return cred, err
	}
	var id, shared, sharedID, placeholder string
	err = g.store.db.QueryRow(`SELECT rule.id, json_extract(rule.data,'$.header'), json_extract(rule.data,'$.sealed_placeholder'),
		coalesce(json_extract(rule.data,'$.credential'),''), coalesce(json_extract(c.data,'$.id'),''),
		CASE WHEN coalesce(json_extract(rule.data,'$.credential'),'')='' THEN json_extract(rule.data,'$.sealed_secret')
		ELSE json_extract(c.data,'$.sealed_secret') END`+liveEgressGrantWithShared, host, ip).
		Scan(&id, &cred.Header, &placeholder, &shared, &sharedID, &cred.SealedSecret)
	if err != nil {
		return cred, err
	}
	grant := grantScope(id, host, cred.Header, shared)
	cred.Placeholder, err = g.store.keys.Unseal(placeholder, grant.field("placeholder"))
	cred.secretScope = grant
	if shared != "" {
		cred.secretScope = sharedScope(shared, sharedID, host, cred.Header)
	}
	return cred, err
}

func (g *egressGateway) certificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	ip, _, err := net.SplitHostPort(hello.Conn.RemoteAddr().String())
	var id, header, shared, cert, sealed string
	if err != nil || g.store.db.QueryRowContext(hello.Context(), `SELECT rule.id, json_extract(rule.data,'$.header'),
	    coalesce(json_extract(rule.data,'$.credential'),''), json_extract(rule.data,'$.cert'), json_extract(rule.data,'$.sealed_key')`+liveEgressGrant, hello.ServerName, ip).Scan(&id, &header, &shared, &cert, &sealed) != nil {
		return nil, errors.New("no egress grant")
	}
	key, err := g.store.keys.Unseal(sealed, grantScope(id, hello.ServerName, header, shared).field("key"))
	if err != nil {
		return nil, err
	}
	pair, err := tls.X509KeyPair([]byte(cert), []byte(key))
	return &pair, err
}
func (g *egressGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	deny := func() { http.Error(w, "egress request is outside this machine's grant", http.StatusForbidden) }
	host := strings.TrimSuffix(r.Host, ":443")
	if r.TLS == nil || r.TLS.ServerName != host || r.URL.IsAbs() || r.URL.Host != "" {
		deny()
		return
	}
	// This gateway serves API requests. CONNECT opens a tunnel and TRACE can echo
	// the upstream Authorization header in its response.
	if strings.EqualFold(r.Method, http.MethodConnect) || strings.EqualFold(r.Method, http.MethodTrace) {
		deny()
		return
	}
	grant, err := g.lookup(r.RemoteAddr, host)
	if err != nil {
		deny()
		return
	}
	values := r.Header.Values(grant.Header)
	if len(values) != 1 {
		deny()
		return
	}
	value := values[0]
	if grant.Header == "Authorization" {
		scheme, token, ok := strings.Cut(value, " ")
		if !ok || !(strings.EqualFold(scheme, "bearer") || strings.EqualFold(scheme, "token")) {
			deny()
			return
		}
		value = token
	}
	if subtle.ConstantTimeCompare([]byte(value), []byte(grant.Placeholder)) != 1 {
		deny()
		return
	}
	// Construct a fresh request. Never forward guest cookies, alternate authority,
	// routing overrides, or other credentials to a credentialed upstream.
	target := *r.URL
	target.Scheme, target.Host = "https", host
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	out, err := http.NewRequestWithContext(ctx, r.Method, target.String(), r.Body)
	if err != nil {
		deny()
		return
	}
	out.ContentLength = r.ContentLength
	for _, key := range []string{"Accept", "Content-Type", "User-Agent", "If-None-Match", "X-Github-Api-Version"} {
		if v := r.Header.Get(key); v != "" {
			out.Header.Set(key, v)
		}
	}
	secret, err := g.store.keys.Unseal(grant.SealedSecret, grant.secretScope.field("secret"))
	if err != nil {
		deny()
		return
	}
	if grant.Header == "Authorization" {
		secret = "Bearer " + secret
	}
	out.Header.Set(grant.Header, secret)
	res, err := g.transport.RoundTrip(out)
	if err != nil {
		http.Error(w, "egress upstream unavailable", http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	for _, key := range []string{"Content-Type", "Content-Encoding", "ETag", "Location", "Retry-After", "Link", "X-Doppler-CLI-Version"} {
		for _, v := range res.Header.Values(key) {
			w.Header().Add(key, v)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(res.StatusCode)
	if _, err := io.Copy(w, res.Body); err != nil {
		panic(http.ErrAbortHandler)
	}
}

// Resolve at dial time and connect to the checked address. A configured hostname
// cannot route authenticated requests back into the host or its private network.
func dialEgress(ctx context.Context, address string, hostIP netip.Addr) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port != "443" {
		return nil, errors.New("egress requires HTTPS")
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
	if err != nil {
		return nil, err
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	local := map[netip.Addr]bool{hostIP.Unmap(): true}
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil {
			local[p.Addr().Unmap()] = true
		}
	}
	var dialer net.Dialer
	for _, ip := range ips {
		ip = ip.Unmap()
		if !publicEgressIP(ip, local) {
			continue
		}
		conn, err := dialer.DialContext(ctx, "tcp4", net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, fmt.Errorf("no reachable public IPv4 for %s", host)
}

var specialEgressRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
}

func publicEgressIP(ip netip.Addr, local map[netip.Addr]bool) bool {
	if local[ip] || !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, reserved := range specialEgressRanges {
		if reserved.Contains(ip) {
			return false
		}
	}
	return true
}
