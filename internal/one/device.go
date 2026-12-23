package one

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"
)

type deviceRequest struct {
	ID        string    `json:"id"`
	Created   time.Time `json:"created"`
	RequestIP string    `json:"request_ip,omitempty"`
	UserHash  string    `json:"user_hash"`
	Name      string    `json:"name"`
	PublicKey string    `json:"public_key"`
	KeyID     string    `json:"key_id,omitempty"`
	Status    string    `json:"status"`
	Expires   time.Time `json:"expires"`
}

func deviceTransport(path string) bool {
	return path == "/api/v1/device/start" || path == "/api/v1/device/poll"
}
func (s *Server) ownerSession(r *http.Request) bool {
	if r.Header.Get("Authorization") != "" {
		return false
	}
	if s.devOwner(r) {
		return true
	}
	cookie, err := r.Cookie(s.sessionCookieName())
	if err != nil {
		return false
	}
	_, ok := s.credential(cookie.Value, "session", "")
	return ok
}
func (s *Server) requireOwner(w http.ResponseWriter, r *http.Request) bool {
	if !s.ownerSession(r) {
		fail(w, http.StatusForbidden, errors.New("owner browser approval is required"))
		return false
	}
	return true
}
func (s *Server) deviceStart(w http.ResponseWriter, r *http.Request) {
	if s.limited(r) {
		fail(w, 429, errors.New("too many device requests; try again later"))
		return
	}
	var input struct {
		Name      string `json:"name"`
		PublicKey string `json:"public_key"`
	}
	if !decode(w, r, &input) {
		return
	}
	input.Name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, input.Name))
	if len(input.Name) > 100 {
		fail(w, 400, errors.New("device name too long"))
		return
	}
	if input.Name == "" {
		input.Name = "This computer"
	}
	var err error
	if input.PublicKey != "" {
		input.PublicKey, err = normalizeKey(input.PublicKey)
		if err != nil {
			fail(w, 400, err)
			return
		}
	}
	var password string
	if err = s.Engine.Store.Get("settings", "password", &password); err != nil && !(errors.Is(err, sql.ErrNoRows) && s.localDevLogin(r)) {
		if errors.Is(err, sql.ErrNoRows) {
			fail(w, 409, errors.New("finish owner setup in the browser before connecting a device"))
		} else {
			fail(w, 500, err)
		}
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	requests, err := records[deviceRequest](s.Engine.Store, "device")
	if err != nil {
		fail(w, 500, err)
		return
	}
	active := 0
	for _, d := range requests {
		if time.Now().After(d.Expires) {
			if err = s.Engine.Store.Delete("device", d.ID); err != nil {
				fail(w, 500, err)
				return
			}
		} else {
			active++
		}
	}
	if active >= 1000 {
		fail(w, 429, errors.New("too many pending device requests"))
		return
	}
	raw := randomToken()
	user := strings.ToUpper(randomToken()[:8])
	user = user[:4] + "-" + user[4:]
	now := time.Now().UTC()
	request := deviceRequest{Created: now, RequestIP: s.clientIP(r), ID: digest(raw), UserHash: digest(user), Name: input.Name, PublicKey: input.PublicKey, Status: "pending", Expires: now.Add(10 * time.Minute)}
	if err = s.Engine.Store.Put("device", request.ID, request); err != nil {
		fail(w, 500, err)
		return
	}
	respond(w, 201, map[string]any{"device_code": raw, "user_code": user, "verification_uri": s.Engine.Config.Dashboard() + "/device/", "expires_in": 600, "interval": 1})
}
func (s *Server) findDevice(code string) (deviceRequest, error) {
	requests, err := records[deviceRequest](s.Engine.Store, "device")
	if err != nil {
		return deviceRequest{}, err
	}
	for _, d := range requests {
		if d.UserHash == digest(strings.ToUpper(strings.TrimSpace(code))) && time.Now().Before(d.Expires) {
			return d, nil
		}
	}
	return deviceRequest{}, sql.ErrNoRows
}
func (s *Server) deviceInfo(w http.ResponseWriter, r *http.Request) {
	if !s.ownerSession(r) {
		fail(w, 403, errors.New("sign in as the owner to review this device"))
		return
	}
	var input struct {
		UserCode string `json:"user_code"`
	}
	if !decode(w, r, &input) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if req := s.management[strings.ToUpper(strings.TrimSpace(input.UserCode))]; req != nil && time.Now().Before(req.Expires) {
		respond(w, 200, map[string]any{"management": true, "name": "SSH management", "fingerprint": req.Fingerprint, "expires": req.Expires, "created": req.Created, "request_ip": req.RequestIP, "status": req.Status})
		return
	}
	d, err := s.findDevice(input.UserCode)
	if err != nil {
		fail(w, 410, errors.New("device request expired or was already used"))
		return
	}
	fingerprint := ""
	if d.PublicKey != "" {
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(d.PublicKey))
		if err != nil {
			fail(w, 500, err)
			return
		}
		fingerprint = ssh.FingerprintSHA256(key)
	}
	if d.Created.IsZero() {
		d.Created = d.Expires.Add(-10 * time.Minute)
	}
	respond(w, 200, map[string]any{"request_ip": d.RequestIP, "created": d.Created, "name": d.Name, "fingerprint": fingerprint, "status": d.Status, "expires": d.Expires})
}
func (s *Server) deviceApprove(w http.ResponseWriter, r *http.Request) {
	var input struct {
		UserCode   string `json:"user_code"`
		Approve    bool   `json:"approve"`
		Management bool   `json:"management,omitempty"`
	}
	if !decode(w, r, &input) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Even an existing API credential cannot silently enroll another device.
	if !s.ownerSession(r) {
		fail(w, 403, errors.New("owner browser approval is required"))
		return
	}
	if input.Management {
		req := s.management[strings.ToUpper(strings.TrimSpace(input.UserCode))]
		if req == nil || req.Status != "pending" || !time.Now().Before(req.Expires) {
			fail(w, 410, errors.New("SSH request expired or already used"))
			return
		}
		var grant Credential
		if input.Approve {
			_, grant = newCredential(managementKind, req.Fingerprint, "", 365*24*time.Hour, "")
			grant.ID = req.ID
			if err := s.Engine.Store.Put("credential", grant.ID, grant); err != nil {
				fail(w, 500, err)
				return
			}
			req.Status = "approved"
		} else {
			req.Status = "denied"
		}
		req.grant = grant
		close(req.done)
		respond(w, 200, map[string]string{"status": req.Status})
		return
	}
	d, err := s.findDevice(input.UserCode)
	if err != nil {
		fail(w, 410, errors.New("device request expired or was already used"))
		return
	}
	if d.Status != "pending" {
		fail(w, 409, errors.New("device request already decided"))
		return
	}
	d.Status = "denied"
	if input.Approve {
		if d.PublicKey != "" {
			key, err := s.Engine.AddKey(Key{Name: d.Name, PublicKey: d.PublicKey})
			if err != nil {
				fail(w, 500, err)
				return
			}
			d.KeyID = key.ID
		}
		d.Status = "approved"
	}
	if err = s.Engine.Store.Put("device", d.ID, d); err != nil {
		fail(w, 500, err)
		return
	}
	respond(w, 200, map[string]string{"status": d.Status})
}
func (s *Server) devicePoll(w http.ResponseWriter, r *http.Request) {
	var input struct {
		DeviceCode string `json:"device_code"`
	}
	if !decode(w, r, &input) {
		return
	}
	if len(input.DeviceCode) != 64 {
		fail(w, 410, errors.New("device request expired or was already used"))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var d deviceRequest
	if err := s.Engine.Store.Get("device", digest(input.DeviceCode), &d); err != nil || !time.Now().Before(d.Expires) {
		fail(w, 410, errors.New("device request expired or was already used"))
		return
	}
	if d.Status != "approved" {
		respond(w, 200, map[string]string{"status": d.Status})
		return
	}
	if d.KeyID != "" {
		var key Key
		if s.Engine.Store.Get("key", d.KeyID, &key) != nil {
			fail(w, 403, errors.New("device key was revoked"))
			return
		}
	}
	raw := randomToken()
	cred := Credential{ID: id("cred"), Name: "CLI · " + d.Name, Kind: "token", Hash: digest(raw), KeyID: d.KeyID, Device: true, Expires: time.Now().Add(365 * 24 * time.Hour), Created: time.Now().UTC()}
	if err := s.Engine.Store.ConsumeDevice(d.ID, cred); err != nil {
		fail(w, 500, err)
		return
	}
	authority := ""
	if s.Engine.authority != nil && d.KeyID != "" {
		authority = s.Engine.authority.Public
	}
	respond(w, 200, map[string]any{"status": "approved", "token": raw, "authority": authority, "domain": s.Engine.Config.Domain})
}
