package one

import (
	"bytes"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/pquerna/otp/totp"
)

func claimURL(endpoint, token string) string {
	if token == "" {
		return ""
	}
	return strings.TrimRight(endpoint, "/") + "/claim/#" + token
}

// Reissuing a claim retires earlier links, including unfinished enrollments.
func (s *Store) issueClaim() (string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`DELETE FROM records WHERE kind='credential' AND json_extract(data,'$.kind')='setup'`); err != nil {
		return "", err
	}
	var configured bool
	if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM records WHERE kind='settings' AND id='owner-factors')`).Scan(&configured); err != nil {
		return "", err
	}
	if configured {
		return "", tx.Commit()
	}
	raw, credential := newCredential("setup", "owner claim", "", 24*time.Hour, "")
	if err = insertCredential(tx, credential); err != nil {
		return "", err
	}
	return raw, tx.Commit()
}

type ownerFactors struct {
	ID       string
	Seed     string // encrypted with the fleet keyring
	LastStep int64
	Passkeys []webauthn.Credential
	Recovery []string // digests only
}

func (o ownerFactors) WebAuthnID() []byte                         { return []byte(o.ID) }
func (o ownerFactors) WebAuthnName() string                       { return "owner" }
func (o ownerFactors) WebAuthnDisplayName() string                { return "One owner" }
func (o ownerFactors) WebAuthnCredentials() []webauthn.Credential { return o.Passkeys }

func (s *Server) factors() (ownerFactors, error) {
	var owner ownerFactors
	err := s.Engine.Store.Get("settings", "owner-factors", &owner)
	return owner, err
}

// All pending ceremonies are process-local, bounded and guarded by Server.mu.
// A pending password proof is never an API credential or a browser session.
type factorFlow struct {
	mode         string // claim, login, or add
	passwordHash string
	claim        Credential
	browser      string
	userID       string
	seed         string
	passkey      *webauthn.SessionData
	expires      time.Time
	tries        int
}

const flowTTL = 5 * time.Minute

func (s *Server) beginFactorFlow(w http.ResponseWriter, r *http.Request, f factorFlow, owner ownerFactors) {
	now := time.Now()
	for key, pending := range s.flows {
		if !now.Before(pending.expires) {
			delete(s.flows, key)
		}
	}
	name := s.sessionCookieName() + "_mfa"
	if old, err := r.Cookie(name); err == nil {
		delete(s.flows, old.Value)
	}
	if len(s.flows) >= 128 {
		fail(w, 429, errors.New("too many pending sign-ins; try again shortly"))
		return
	}
	token := randomToken()
	f.expires = now.Add(flowTTL)
	f.userID = owner.ID
	if f.mode == "claim" {
		f.userID = randomToken()
	}
	s.flows[token] = &f
	s.setCookie(w, name, token, int(flowTTL/time.Second))
	respond(w, 200, map[string]any{"mode": f.mode, "totp": owner.Seed != "", "passkeys": len(owner.Passkeys), "recovery": len(owner.Recovery) > 0})
}

func (s *Server) addFactor(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	// A loopback development session is deliberately weaker than a verified owner.
	browser, err := r.Cookie(s.sessionCookieName())
	if err != nil {
		fail(w, 403, errors.New("sign in with your password and second factor first"))
		return
	}
	var in struct {
		Password string `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !s.allowPasswordCheck(r) {
		fail(w, 429, errors.New("too many password checks; retry shortly"))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var hash string
	if _, ok := s.credential(browser.Value, "session", ""); !ok || !s.passwordMatches(in.Password, &hash) {
		fail(w, 403, errors.New("current password and owner session required"))
		return
	}
	owner, err := s.factors()
	if err != nil {
		fail(w, 409, errors.New("complete owner setup first"))
		return
	}
	s.beginFactorFlow(w, r, factorFlow{mode: "add", passwordHash: hash, browser: digest(browser.Value)}, owner)
}

func (s *Server) factor(w http.ResponseWriter, r *http.Request) {
	name := s.sessionCookieName() + "_mfa"
	cookie, err := r.Cookie(name)
	if err != nil || !validBrowserNonce(cookie.Value) {
		fail(w, 401, errors.New("verification expired; start again"))
		return
	}
	// Read the bounded input before taking the owner-state lock.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128*1024))
	if err != nil {
		fail(w, 400, errors.New("invalid verification response"))
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.flows[cookie.Value]
	if f == nil || !time.Now().Before(f.expires) || f.tries >= 5 {
		delete(s.flows, cookie.Value)
		fail(w, 401, errors.New("verification expired; start again"))
		return
	}

	owner, err := s.factors()
	if f.mode == "claim" {
		var claim Credential
		if !errors.Is(err, sql.ErrNoRows) || !time.Now().Before(f.claim.Expires) || s.Engine.Store.Get("credential", f.claim.ID, &claim) != nil {
			fail(w, 409, errors.New("claim expired or already completed"))
			return
		}
		owner.ID = f.userID
	} else {
		var hash string
		if err != nil || owner.ID != f.userID || s.Engine.Store.Get("settings", "password", &hash) != nil || hash != f.passwordHash {
			fail(w, 401, errors.New("account changed; sign in again"))
			return
		}
		if f.mode == "add" {
			browser, err := r.Cookie(s.sessionCookieName())
			if err != nil || digest(browser.Value) != f.browser || !s.ownerSession(r) {
				fail(w, 401, errors.New("owner session expired"))
				return
			}
		}
	}
	method := r.PathValue("method")
	switch r.PathValue("step") {
	case "start":
		s.startFactor(w, f, owner, method)
	case "finish":
		f.tries++
		if !s.verifyFactor(w, r, f, &owner, method) {
			return
		}
		var codes []string
		if f.mode == "claim" {
			for range 8 {
				raw := randomToken()[:24]
				code := raw[:8] + "-" + raw[8:16] + "-" + raw[16:]
				codes = append(codes, code)
				owner.Recovery = append(owner.Recovery, digest(code))
			}
		}
		var raw string
		var session Credential
		if f.mode != "add" {
			raw, session = newCredential("session", "browser", "", 24*time.Hour, "")
		}
		err = s.Engine.Store.saveVerification(f, owner, session)
		if err != nil {
			fail(w, 500, errors.New("could not save verification; start again"))
			return
		}
		delete(s.flows, cookie.Value)
		s.setCookie(w, name, "", -1)
		if f.mode == "add" {
			respond(w, 200, map[string]bool{"ok": true})
			return
		}
		s.ensureRetryCookie(w, r)
		s.setCookie(w, s.sessionCookieName(), raw, 86400)
		respond(w, 200, map[string]any{"ok": true, "recovery_codes": codes})
	default:
		http.NotFound(w, r)
	}
}

// A used recovery code or TOTP step and its resulting session commit together.
func (s *Store) saveVerification(f *factorFlow, owner ownerFactors, session Credential) error {
	data, err := json.Marshal(owner)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if f.mode == "claim" {
		result, err := tx.Exec(`DELETE FROM records WHERE kind='credential' AND id=? AND json_extract(data,'$.kind')='setup'`, f.claim.ID)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return errors.New("claim already used")
		}
		if _, err = tx.Exec(`INSERT INTO records VALUES('settings','owner-factors',?)`, string(data)); err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO records VALUES('settings','password',json_quote(?)) ON CONFLICT(kind,id) DO NOTHING`, f.passwordHash); err != nil {
			return err
		}
		if _, err = tx.Exec(`DELETE FROM records WHERE kind='credential' AND json_extract(data,'$.kind')='setup'`); err != nil {
			return err
		}
	} else if _, err = tx.Exec(`UPDATE records SET data=? WHERE kind='settings' AND id='owner-factors'`, string(data)); err != nil {
		return err
	}
	if session.ID != "" {
		if err = insertCredential(tx, session); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Server) webAuthn() (*webauthn.WebAuthn, error) {
	origin := s.Engine.Config.browserDashboard()
	u, err := url.Parse(origin)
	if err != nil {
		return nil, err
	}
	return webauthn.New(&webauthn.Config{RPID: u.Hostname(), RPDisplayName: "One", RPOrigins: []string{origin},
		AuthenticatorSelection: protocol.AuthenticatorSelection{UserVerification: protocol.VerificationRequired, ResidentKey: protocol.ResidentKeyRequirementPreferred}})
}

func (s *Server) startFactor(w http.ResponseWriter, f *factorFlow, owner ownerFactors, method string) {
	enroll := f.mode != "login"
	switch method {
	case "totp":
		if !enroll {
			fail(w, 400, errors.New("enter a code from your authenticator"))
			return
		}
		origin, _ := url.Parse(s.Engine.Config.browserDashboard())
		key, err := totp.Generate(totp.GenerateOpts{Issuer: "One", AccountName: "owner@" + origin.Host})
		if err != nil {
			fail(w, 500, errors.New("could not generate a setup key"))
			return
		}
		img, err := key.Image(192, 192)
		var buf bytes.Buffer
		if err != nil || png.Encode(&buf, img) != nil {
			fail(w, 500, errors.New("could not generate QR code"))
			return
		}
		f.seed = key.Secret()
		respond(w, 200, map[string]string{"secret": f.seed, "qr": "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())})
	case "passkey":
		wa, err := s.webAuthn()
		if err != nil {
			fail(w, 400, errors.New("passkeys require a valid dashboard origin"))
			return
		}
		var options any
		if enroll {
			if len(owner.Passkeys) >= 16 {
				fail(w, 400, errors.New("passkey limit reached"))
				return
			}
			options, f.passkey, err = wa.BeginRegistration(owner, webauthn.WithExclusions(webauthn.Credentials(owner.Passkeys).CredentialDescriptors()))
		} else {
			options, f.passkey, err = wa.BeginLogin(owner, webauthn.WithUserVerification(protocol.VerificationRequired))
		}
		if err != nil {
			fail(w, 400, errors.New("could not start passkey verification"))
			return
		}
		respond(w, 200, options)
	default:
		fail(w, 400, errors.New("unknown verification method"))
	}
}

func totpStep(code, seed string, last int64, now time.Time) (int64, bool) {
	if len(code) != 6 {
		return 0, false
	}
	step := now.Unix() / 30
	for _, candidate := range []int64{step, step - 1, step + 1} {
		if candidate <= last {
			continue
		}
		expected, err := totp.GenerateCode(seed, time.Unix(candidate*30, 0))
		if err == nil && subtle.ConstantTimeCompare([]byte(expected), []byte(code)) == 1 {
			return candidate, true
		}
	}
	return 0, false
}

func (s *Server) verifyFactor(w http.ResponseWriter, r *http.Request, f *factorFlow, owner *ownerFactors, method string) bool {
	enroll := f.mode != "login"
	switch method {
	case "totp", "recovery":
		var in struct {
			Code string `json:"code"`
		}
		if !decode(w, r, &in) {
			return false
		}
		if method == "recovery" && !enroll {
			i := slices.Index(owner.Recovery, digest(strings.ToLower(strings.TrimSpace(in.Code))))
			if i >= 0 {
				owner.Recovery = slices.Delete(owner.Recovery, i, i+1)
				return true
			}
		} else if method == "totp" {
			scope := []byte("one/owner/totp/" + owner.ID)
			seed, last := f.seed, int64(0)
			if !enroll {
				if !s.allowTOTP(time.Now()) {
					fail(w, 429, errors.New("too many authenticator checks; wait a minute or use another method"))
					return false
				}
				var err error
				seed, err = s.Engine.Store.keys.Unseal(owner.Seed, scope)
				if err != nil {
					seed = ""
				}
				last = owner.LastStep
			}
			if seed != "" {
				if step, ok := totpStep(in.Code, seed, last, time.Now()); ok {
					if enroll {
						owner.Seed = s.Engine.Store.keys.Seal(seed, scope)
					}
					owner.LastStep = step
					return true
				}
			}
		}
	case "passkey":
		session := f.passkey
		f.passkey = nil
		if session == nil {
			break
		}
		wa, err := s.webAuthn()
		if err != nil {
			break
		}
		r.Body = http.MaxBytesReader(w, r.Body, 128*1024)
		if enroll {
			key, err := wa.FinishRegistration(owner, *session, r)
			if err == nil && !slices.ContainsFunc(owner.Passkeys, func(k webauthn.Credential) bool { return bytes.Equal(k.ID, key.ID) }) {
				owner.Passkeys = append(owner.Passkeys, *key)
				return true
			}
		} else {
			key, err := wa.FinishLogin(owner, *session, r)
			if err == nil && !key.Authenticator.CloneWarning {
				for i, k := range owner.Passkeys {
					if bytes.Equal(k.ID, key.ID) {
						owner.Passkeys[i] = *key
						return true
					}
				}
			}
		}
	}
	fail(w, 403, errors.New("verification failed; use a fresh code or try another method"))
	return false
}

// Apply one owner's budget across password challenges and source addresses.
func (s *Server) allowTOTP(now time.Time) bool {
	s.otpChecks = slices.DeleteFunc(s.otpChecks, func(t time.Time) bool { return !t.After(now.Add(-time.Minute)) })
	if len(s.otpChecks) >= 10 {
		return false
	}
	s.otpChecks = append(s.otpChecks, now)
	return true
}
