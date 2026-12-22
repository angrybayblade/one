package one

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Account keys are authoritative for the managed fleet login. Key changes are
// durable before waking the worker; interrupted/failed synchronization is retried.
func (e *Engine) signal() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}
func (e *Engine) addKeyLocked(k Key) (Key, error) {
	key, err := normalizeKey(k.PublicKey)
	if err != nil {
		return Key{}, err
	}
	if len(k.Name) > 100 {
		return Key{}, errors.New("name too long")
	}
	keys, err := records[Key](e.Store, "key")
	if err != nil {
		return Key{}, err
	}
	for _, existing := range keys {
		if existing.PublicKey == key {
			return existing, nil
		}
	}
	parsed, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(key))
	k.ID, k.PublicKey, k.Fingerprint = id("key"), key, ssh.FingerprintSHA256(parsed)
	if k.Name == "" {
		k.Name = "SSH key"
	}
	return k, e.Store.Put("key", k.ID, k)
}
func (e *Engine) AddKey(k Key) (Key, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	k, err := e.addKeyLocked(k)
	if err == nil {
		e.signal()
	}
	return k, err
}
func (e *Engine) DeleteKey(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.Store.revokeKey(id); err != nil {
		return err
	}
	e.signal()
	return nil
}
func (e *Engine) accessKeys() ([]string, string, error) {
	saved, err := records[Key](e.Store, "key")
	if err != nil {
		return nil, "", err
	}
	keys := []string{}
	for _, k := range saved {
		keys = append(keys, k.PublicKey)
	}
	sort.Strings(keys)
	return keys, digest(strings.Join(keys, "\n")), nil
}
func (e *Engine) accessStatus(v *VM) {
	keys, revision, err := e.accessKeys()
	defer func() {
		v.SSHReady = v.State == "running" && v.Desired == "running" && v.AccessStatus == "ready" && (!e.Config.tunnels() || e.hostCurrent(*v, 0))
	}()
	switch {
	case err != nil:
		v.AccessStatus = "error"
	case v.AccessError != "":
		v.AccessStatus = "error"
	case len(keys) == 0 && v.AccessRevision == revision:
		v.AccessStatus = "not_configured"
	case v.AccessRevision != revision:
		v.AccessStatus = "pending"
	default:
		v.AccessStatus = "ready"
	}
}
func (e *Engine) syncAccess(ctx context.Context) {
	e.mu.Lock()
	vms, err := e.VMs()
	e.mu.Unlock()
	if err != nil {
		return
	}
	for _, v := range vms {
		if ctx.Err() != nil {
			return
		}
		if v.ActivationPending && v.Pooled && v.SSHPort != 0 && v.State == "error" {
			// Also repair partially published guests from an interrupted older controller.
			if err := e.withdrawActivation(ctx, v); err != nil {
				e.mu.Lock()
				e.health = fmt.Sprintf("withdrawing incomplete SSH access for %s: %v", v.Name, err)
				e.mu.Unlock()
			}
			continue
		}
		if v.State != "running" {
			continue
		}
		e.mu.Lock()
		keys, revision, err := e.accessKeys()
		e.mu.Unlock()
		if err != nil || (v.AccessRevision == revision && v.AccessError == "" && (!e.Config.tunnels() || e.hostCurrent(v, 6*time.Hour))) {
			continue
		}
		job, cancel := context.WithTimeout(ctx, 30*time.Second)
		err = e.syncSSH(job, v, keys, false)
		cancel()
		e.mu.Lock()
		// The single worker owns VM mutations. A concurrent key change leaves a
		// different desired revision and will cause another pass.
		if err == nil {
			v.AccessRevision, v.AccessError = revision, ""
		} else {
			v.AccessError = fmt.Sprintf("SSH access sync: %v", err)
		}
		var current VM
		if getErr := e.Store.Get("vm", v.Name, &current); getErr != nil {
			e.health = getErr.Error()
			e.mu.Unlock()
			continue
		}
		current.AccessRevision, current.AccessError = v.AccessRevision, v.AccessError
		if saveErr := e.Store.Put("vm", v.Name, current); saveErr != nil {
			e.health = saveErr.Error()
		}
		e.mu.Unlock()
	}
}
