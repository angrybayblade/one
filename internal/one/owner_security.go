package one

import (
	"database/sql"
	"errors"
	"slices"
	"time"
)

const resetPrefix = "reset-"

// Only the local CLI can issue this link. Rotation cancels pending redemptions
// without changing any sign-in method or session on the active account.
func (s *Store) issueOwnerReset() (string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("DELETE FROM records WHERE kind='credential' AND json_extract(data,'$.kind')='owner-reset'"); err != nil {
		return "", err
	}
	var configured bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM records WHERE kind='settings' AND id='password')").Scan(&configured); err != nil {
		return "", err
	}
	if !configured {
		return "", errors.New("owner not configured yet, use one claim")
	}
	raw, credential := newCredential("owner-reset", "owner recovery", "", 15*time.Minute, "")
	if err = insertCredential(tx, credential); err != nil {
		return "", err
	}
	return resetPrefix + raw, tx.Commit()
}

// Consume the exact link in the same transaction that replaces the account.
// Another host CLI process may have rotated it during factor enrollment.
func resetOwner(tx *sql.Tx, f *factorFlow, data string) error {
	result, err := tx.Exec("DELETE FROM records WHERE kind='credential' AND id=? AND json_extract(data,'$.kind')='owner-reset'", f.claim.ID)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 || !time.Now().Before(f.claim.Expires) {
		return errors.New("owner reset expired or replaced")
	}
	if _, err = tx.Exec("DELETE FROM records WHERE kind IN ('credential','device')"); err != nil {
		return err
	}
	_, err = tx.Exec("INSERT OR REPLACE INTO records VALUES('settings','password',json_quote(?)),('settings','owner-factors',?)", f.passwordHash, data)
	return err
}

func (o *ownerFactors) regenerateCodes() []string {
	o.Recovery = nil
	codes := make([]string, 8)
	for i := range codes {
		raw := randomToken()[:24]
		codes[i] = raw[:8] + "-" + raw[8:16] + "-" + raw[16:]
		o.Recovery = append(o.Recovery, digest(codes[i]))
	}
	return codes
}

func (o *ownerFactors) markPasskeyUsed(id []byte) {
	if o.LastUsed == nil {
		o.LastUsed = make(map[string]time.Time)
	}
	o.LastUsed[digest(string(id))] = time.Now().UTC()
}

func (o *ownerFactors) passkeyIndex(id string) int {
	for i, key := range o.Passkeys {
		if digest(string(key.ID)) == id {
			return i
		}
	}
	return -1
}

func (o *ownerFactors) validateChange(action, target string) error {
	switch action {
	case "add", "regenerate":
		return nil
	case "remove-totp":
		if o.Seed == "" {
			return errors.New("no authenticator app enrolled")
		}
		if len(o.Passkeys) > 0 {
			return nil
		}
	case "remove-passkey":
		if o.passkeyIndex(target) < 0 {
			return errors.New("unknown passkey")
		}
		if o.Seed != "" || len(o.Passkeys) > 1 {
			return nil
		}
	default:
		return errors.New("unknown factor action")
	}
	return errors.New("set up another sign-in method before removing the last one")
}

func (o *ownerFactors) applyChange(action, target string) ([]string, error) {
	if err := o.validateChange(action, target); err != nil {
		return nil, err
	}
	switch action {
	case "remove-totp":
		o.Seed, o.LastStep = "", 0
	case "remove-passkey":
		i := o.passkeyIndex(target)
		o.Passkeys = slices.Delete(o.Passkeys, i, i+1)
		delete(o.LastUsed, target)
	case "regenerate":
		return o.regenerateCodes(), nil
	}
	return nil, nil
}

// Consecutive failures span challenges, source addresses and restarts.
// After two retries, wait 30s, 60s, 120s, ... up to one hour.
func (o *ownerFactors) failedTOTP(now time.Time) {
	o.Failures = min(o.Failures+1, 10)
	if o.Failures >= 3 {
		o.RetryAfter = now.Add(min(30*time.Second<<(o.Failures-3), time.Hour))
	}
}
