package one

import (
	"bytes"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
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
	ID         string
	Seed       string // encrypted with the fleet keyring
	LastStep   int64
	Failures   int
	RetryAfter time.Time
	Passkeys   []webauthn.Credential
	LastUsed   map[string]time.Time `json:",omitempty"`
	Recovery   []string             // digests only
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
	mode         string // claim, reset, login, verify (existing factor), or add (new factor)
	changeID     string
	action       string
	target       string
	passwordHash string
	claim        Credential
	browser      string
	userID       string
	seed         string
	passkey      *webauthn.SessionData
	expires      time.Time
	tries        int
}

func (f *factorFlow) enrolling() bool {
	return f.mode == "claim" || f.mode == "reset" || f.mode == "add"
}

const flowTTL = 5 * time.Minute

func (s *Server) beginFactorFlow(w http.ResponseWriter, r *http.Request, f factorFlow, owner ownerFactors) {
	now := time.Now()
	for key, pending := range s.flows {
		if !now.Before(pending.expires) || (f.mode == "reset" && pending.mode == "reset") {
			delete(s.flows, key)
		}
	}
	name := s.sessionCookieName() + "_mfa"
	if old, err := r.Cookie(name); err == nil {
		delete(s.flows, old.Value)
	}
	// One reserved slot for a verified host link even under sign-in pressure.
	if len(s.flows) >= 128 && f.mode != "reset" && f.mode != "add" {
		fail(w, 429, errors.New("too many pending sign-ins; try again shortly"))
		return
	}
	token := randomToken()
	f.expires = now.Add(flowTTL)
	f.userID = owner.ID
	if f.mode == "claim" || f.mode == "reset" {
		f.userID = randomToken()
	}
	if f.browser != "" {
		// Tabs share cookies. Bind a Settings confirmation to its own action.
		f.changeID = randomToken()
	}
	s.flows[token] = &f
	s.setCookie(w, name, token, int(flowTTL/time.Second))
	respond(w, 200, map[string]any{"mode": f.mode, "change_id": f.changeID, "totp": owner.Seed != "", "passkeys": len(owner.Passkeys), "recovery": len(owner.Recovery) > 0})
}

func (s *Server) manageFactors(w http.ResponseWriter, r *http.Request) {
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
		Action   string `json:"action"`
		Target   string `json:"target"`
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
	if in.Action == "" {
		in.Action = "add"
	}
	if err := owner.validateChange(in.Action, in.Target); err != nil {
		fail(w, 400, err)
		return
	}
	s.beginFactorFlow(w, r, factorFlow{mode: "verify", action: in.Action, target: in.Target, passwordHash: hash, browser: digest(browser.Value)}, owner)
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

	if r.Header.Get("X-One-Change") != f.changeID {
		fail(w, 409, errors.New("another change was started, cancel and try again"))
		return
	}
	owner, err := s.factors()
	if f.mode == "claim" || f.mode == "reset" {
		var claim Credential
		if (f.mode == "claim" && !errors.Is(err, sql.ErrNoRows)) || !time.Now().Before(f.claim.Expires) || s.Engine.Store.Get("credential", f.claim.ID, &claim) != nil {
			fail(w, 409, errors.New("claim expired or already completed"))
			return
		}
		owner = ownerFactors{ID: f.userID}
	} else {
		var hash string
		if err != nil || owner.ID != f.userID || s.Engine.Store.Get("settings", "password", &hash) != nil || hash != f.passwordHash {
			fail(w, 401, errors.New("account changed; sign in again"))
			return
		}
		if f.mode == "add" || f.mode == "verify" {
			browser, err := r.Cookie(s.sessionCookieName())
			if err != nil || digest(browser.Value) != f.browser {
				fail(w, 401, errors.New("use the browser that started this change"))
				return
			}
			if _, ok := s.credential(browser.Value, "session", ""); !ok {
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
		if method == "totp" && !f.enrolling() {
			if wait := time.Until(owner.RetryAfter); wait > 0 {
				seconds := int((wait + time.Second - 1) / time.Second)
				w.Header().Set("Retry-After", strconv.Itoa(seconds))
				fail(w, 429, fmt.Errorf("wait %d seconds before trying the authenticator again or use another method", seconds))
				return
			}
		}
		f.tries++
		if !s.verifyFactor(w, r, f, &owner, method) {
			return
		}
		owner.Failures, owner.RetryAfter = 0, time.Time{}
		var codes []string
		var raw string
		var issued Credential
		switch f.mode {
		case "verify":
			codes, err = owner.applyChange(f.action, f.target)
			if err != nil {
				fail(w, 409, err)
				return
			}
		case "reset":
			codes = owner.regenerateCodes()
			raw, issued = newRetryMarker()
		case "claim":
			codes = owner.regenerateCodes()
			fallthrough
		case "login":
			raw, issued = newCredential("session", "browser", "", 24*time.Hour, "")
		}
		if err = s.Engine.Store.saveVerification(f, owner, issued); err != nil {
			fail(w, 500, errors.New("could not save verification; start again"))
			return
		}
		delete(s.flows, cookie.Value)
		if f.mode == "verify" && f.action == "add" {
			// Rotate the challenge after consuming the proof, before issuing a new seed.
			s.beginFactorFlow(w, r, factorFlow{mode: "add", passwordHash: f.passwordHash, browser: f.browser}, owner)
			return
		}
		s.setCookie(w, name, "", -1)
		switch f.mode {
		case "reset":
			s.endOwnerSessions(w, raw)
		case "claim", "login":
			s.ensureRetryCookie(w, r)
			s.setCookie(w, s.sessionCookieName(), raw, 86400)
		default:
			// Retire pending assertions and enrollment grants for the old factor set.
			for token, pending := range s.flows {
				if pending.userID == owner.ID {
					delete(s.flows, token)
				}
			}
		}
		respond(w, 200, map[string]any{"ok": true, "recovery_codes": codes})
	default:
		http.NotFound(w, r)
	}
}

// Commit the proof, the factor change and any new credential together.
func (s *Store) saveVerification(f *factorFlow, owner ownerFactors, issued Credential) error {
	data, err := json.Marshal(owner)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if f.mode == "reset" {
		if err := resetOwner(tx, f, string(data)); err != nil {
			return err
		}
	} else if f.mode == "claim" {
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
	if issued.ID != "" {
		if err = insertCredential(tx, issued); err != nil {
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
	enroll := f.enrolling()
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
	enroll := f.enrolling()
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
				if !enroll {
					owner.failedTOTP(time.Now())
					if err := s.Engine.Store.Put("settings", "owner-factors", owner); err != nil {
						fail(w, 500, errors.New("could not save verification attempt"))
						return false
					}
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
				owner.markPasskeyUsed(key.ID)
				return true
			}
		} else {
			key, err := wa.FinishLogin(owner, *session, r)
			if err == nil && !key.Authenticator.CloneWarning {
				for i, k := range owner.Passkeys {
					if bytes.Equal(k.ID, key.ID) {
						owner.Passkeys[i] = *key
						owner.markPasskeyUsed(key.ID)
						return true
					}
				}
			}
		}
	}
	fail(w, 403, errors.New("verification failed; use a fresh code or try another method"))
	return false
}
