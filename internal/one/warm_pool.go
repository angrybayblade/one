package one

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"metalfleet/provider"
)

type WarmPoolConfig struct {
	Size      int       `json:"size"`
	Resources Resources `json:"resources"`
}

type WarmPoolStatus struct {
	WarmPoolConfig
	Total     int    `json:"total"`
	Ready     int    `json:"ready"`
	LastError string `json:"last_error,omitempty"`
}

var runtimeNamePattern = regexp.MustCompile(`^vm-[0-9a-f]{16}$`)
var machineIDPattern = regexp.MustCompile(`^vm_[0-9a-f]{16}$`)

type warmSSHDriver interface {
	WarmSSH(context.Context, provider.Machine) (*ssh.Client, string, error)
}
type poolDriver interface {
	provider.Driver
	provider.NetworkPlanner
	provider.HostEnrollment
}

// Linux drivers keep the original runtime name for the disk, systemd unit
// or Incus instance. Only a committed binding gives it a public fleet name.
func poolName(id string) string { return strings.Replace(id, "_", "-", 1) }
func (e *Engine) inventory(ctx context.Context) ([]provider.Instance, error) {
	items, err := e.Backend.Inventory(ctx)
	if err != nil {
		return nil, err
	}
	return e.visibleInventory(items)
}
func (e *Engine) visibleInventory(items []provider.Instance) ([]provider.Instance, error) {
	visible := make([]provider.Instance, 0, len(items))
	for _, item := range items {
		if item.Pooled {
			if !machineIDPattern.MatchString(item.ID) || item.Name != poolName(item.ID) {
				return nil, errors.New("invalid pool instance identity")
			}
			var name string
			err := e.Store.Get(bindingKind, item.ID, &name)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil || !validName(name) {
				return nil, errors.New("invalid pool binding")
			}
			item.Name = name
		}
		visible = append(visible, item)
	}
	return visible, nil
}

// Require both physical identity and a distinct durable owner. Never retire
// SSH keys, touch the disk or remove the binding when archiving an alias.
func (e *Engine) archiveRuntimeAlias(v VM, raw []provider.Instance) (bool, error) {
	for _, item := range raw {
		if !item.Pooled || item.ID != v.ID || item.Name != v.Name {
			continue
		}
		var name string
		var owner VM
		var spare provider.Machine
		err := e.Store.Get(bindingKind, v.ID, &name)
		if errors.Is(err, sql.ErrNoRows) {
			if e.Store.Get(spareKind, v.ID, &spare) != nil || spare.ID != v.ID || spare.Name != v.Name {
				return false, nil
			}
		} else if err != nil || name == v.Name || e.Store.Get("vm", name, &owner) != nil || owner.ID != v.ID {
			return false, err
		}
		_, err = e.Store.db.Exec(`UPDATE records SET kind='archived-pool-alias',id=? WHERE kind='vm' AND id=? AND json_extract(data,'$.id')=?`, v.ID, v.Name, v.ID)
		return err == nil, err
	}
	return false, nil
}

// Engine.mu protects scheduling and the session cache. Disk ownership lives
// in SQLite. A session by itself never authorizes an assignment or deletion.
type warmPool struct {
	driver       poolDriver
	target       WarmPoolConfig
	sessions     map[string]*warmSession
	wake         chan struct{}
	lastError    string
	failures     map[string]spareFailure
	replaceAfter time.Time
}

type spareFailure struct {
	attempts int
	retry    time.Time
	message  string
}

type warmSession struct {
	client *ssh.Client
	key    string
}

func (s *warmSession) close() {
	if s.client != nil {
		s.client.Close()
	}
}

func (e *Engine) planNetwork(ctx context.Context, planner provider.NetworkPlanner) (provider.Network, error) {
	vms, err := e.VMs()
	if err != nil {
		return provider.Network{}, err
	}
	reserved := make([]provider.Network, 0, len(vms))
	for _, v := range vms {
		reserved = append(reserved, v.machine().Network)
	}
	if e.pool != nil {
		spares, err := records[provider.Machine](e.Store, spareKind)
		if err != nil {
			return provider.Network{}, err
		}
		for _, m := range spares {
			reserved = append(reserved, m.Network)
		}
	}
	var n provider.Network
	err = e.discoverLocked(ctx, func(job context.Context) error {
		var planErr error
		n, planErr = planner.PlanNetwork(job, reserved)
		return planErr
	})
	if err != nil {
		return n, err
	}
	return n, e.Config.validateNetwork(n)
}

func runningSpare(items []provider.Instance, m provider.Machine) bool {
	for _, item := range items {
		if item.Machine == m && item.State == "running" {
			return true
		}
	}
	return false
}
func (e *Engine) invalidateSpareLocked(id string) {
	delete(e.pool.sessions, id)
	e.generation++
	select {
	case e.pool.wake <- struct{}{}:
	default:
	}
}
func (e *Engine) checkSpareLocked(ctx context.Context, m provider.Machine) error {
	var items []provider.Instance
	err := e.discoverLocked(ctx, func(job context.Context) error {
		var err error
		items, err = e.Backend.Inventory(job)
		return err
	})
	if err != nil {
		return err
	}
	if !runningSpare(items, m) {
		e.invalidateSpareLocked(m.ID)
		return errPlanChanged
	}
	return nil
}

func (e *Engine) pickSpare(r Resources) (provider.Machine, error) {
	if e.pool == nil || e.pool.target.Size == 0 || e.pool.target.Resources != r {
		return provider.Machine{}, nil
	}
	spares, err := records[provider.Machine](e.Store, spareKind)
	for _, m := range spares {
		if m.Resources == r && e.pool.sessions[m.ID] != nil {
			return m, nil
		}
	}
	return provider.Machine{}, err
}

// Reserve capacity and a private address before starting a guest. A restart
// can therefore finish an interrupted provision without allocating twice.
func (e *Engine) nextSpare(ctx context.Context) (m provider.Machine, discard bool, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.pool
	spares, err := records[provider.Machine](e.Store, spareKind)
	if err != nil {
		return m, false, err
	}
	now := time.Now()
	for i, s := range spares {
		if !machineIDPattern.MatchString(s.ID) || s.Name != poolName(s.ID) || s.Resources.Validate() != nil {
			return m, false, errors.New("invalid spare reservation")
		}
		f := p.failures[s.ID]
		if now.Before(f.retry) {
			continue
		}
		if f.attempts >= 3 || s.Resources != p.target.Resources || e.Config.validateNetwork(s.Network) != nil || i >= p.target.Size {
			return s, true, nil
		}
	}
	for _, s := range spares {
		if p.sessions[s.ID] == nil && !now.Before(p.failures[s.ID].retry) {
			return s, false, nil
		}
	}
	if len(spares) >= p.target.Size || now.Before(p.replaceAfter) {
		return m, false, nil
	}
	if err = e.admit(ctx, p.target.Resources, Resources{}); err != nil {
		return m, false, err
	}
	n, err := e.planNetwork(ctx, p.driver)
	if err != nil {
		return m, false, err
	}
	m.ID = id("vm")
	m.Name, m.Resources, m.Network = poolName(m.ID), p.target.Resources, n
	_, m.Pooled = p.driver.(provider.WarmActivator)
	if err = e.Store.reserveSpare(m); err != nil {
		return provider.Machine{}, false, err
	}
	e.generation++
	return m, false, nil
}

func (e *Engine) applySpare(ctx context.Context, change provider.Change) error {
	m := change.Machine
	var reserved provider.Machine
	var binding string
	if e.Store.Get(spareKind, m.ID, &reserved) != nil || reserved != m || !errors.Is(e.Store.Get(bindingKind, m.ID, &binding), sql.ErrNoRows) {
		return errors.New("refusing to manage an unreserved or assigned disk as a spare")
	}
	d := e.pool.driver
	if vz, ok := d.(*vzDriver); ok {
		_, err := vz.apply(ctx, change, true)
		return err
	}
	if !m.Pooled {
		return errors.New("missing pool marker")
	}
	n, err := d.Apply(ctx, change)
	if err == nil && change.Action != provider.Delete && n != m.Network {
		return errors.New("unexpected pool network")
	}
	return err
}

// Retry independently so a broken guest cannot monopolize the worker.
// Only forget an unclaimed reservation after its provider confirmed deletion.
func (e *Engine) finishSpare(m provider.Machine, discard bool, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.pool
	if discard && err == nil {
		err = e.Store.Delete(spareKind, m.ID)
		if err == nil {
			e.generation++
			if p.failures[m.ID].attempts > 0 {
				p.replaceAfter = time.Now().Add(30 * time.Second)
			}
		}
	}
	if err == nil {
		delete(p.failures, m.ID)
		p.lastError = ""
		for _, f := range p.failures {
			p.lastError = f.message
			break
		}
		return
	}
	p.lastError = err.Error()
	if m.ID == "" {
		return
	}
	if p.failures == nil {
		p.failures = make(map[string]spareFailure)
	}
	f := p.failures[m.ID]
	f.attempts++
	f.retry = time.Now().Add(time.Duration(min(f.attempts, 4)) * 15 * time.Second)
	f.message = err.Error()
	p.failures[m.ID] = f
}

func (e *Engine) refill(ctx context.Context) {
	p := e.pool
	// A macOS release is provisional until its services and bootstrap have
	// passed. Keep the old database format usable by rollback until then.
	if hold := os.Getenv("ONE_POOL_HOLD"); hold != "" {
		for {
			if _, err := os.Stat(hold); errors.Is(err, os.ErrNotExist) {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
	if err := e.Store.protectPool(); err != nil {
		e.mu.Lock()
		p.lastError = err.Error()
		e.mu.Unlock()
		return
	}
	for ctx.Err() == nil {
		done, ok := e.Config.beginWork()
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
				continue
			}
		}
		m, discard, err := e.nextSpare(ctx)
		if errors.Is(err, errPlanChanged) {
			done()
			continue
		}
		if err == nil && m.ID != "" {
			job, cancel := context.WithTimeout(ctx, 20*time.Minute)
			if discard {
				err = e.applySpare(job, provider.Change{Action: provider.Delete, Machine: m})
			} else {
				err = e.prepareSpare(job, m)
			}
			cancel()
		}
		if ctx.Err() != nil {
			done()
			return
		}
		e.finishSpare(m, discard, err)
		done()
		if m.ID != "" {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-p.wake:
		case <-time.After(15 * time.Second):
		}
	}
}

func (e *Engine) prepareSpare(ctx context.Context, m provider.Machine) error {
	p := e.pool
	v := VM{Name: m.Name, ID: m.ID, Resources: m.Resources, Port: welcomePort}
	v.setNetwork(m.Network)
	data, err := guestUserData(v)
	if err != nil {
		return err
	}
	if err = e.applySpare(ctx, provider.Change{Action: provider.Create, Machine: m, CloudInit: data}); err != nil {
		return err
	}
	session := &warmSession{}
	if vz, ok := p.driver.(*vzDriver); ok {
		session.client, session.key, err = vz.connect(ctx, m)
		if err == nil {
			err = runAdmin(ctx, session.client, syncKeysScript, "")
		}
		if err == nil {
			err = warmWelcome(ctx, session.client, v)
		}
	} else {
		// Private TAP guests can keep a pinned management channel open.
		// Incus uses its guest agent. Direct mode also needs port publication.
		if d, ok := p.driver.(warmSSHDriver); ok && e.Config.SSHMode == "tunnel" {
			session.client, session.key, err = d.WarmSSH(ctx, m)
		} else {
			session.key, err = p.driver.HostKey(ctx, m)
		}
		if err == nil {
			err = checkWelcome(ctx, m.IP, welcomePort, guestTransport)
		}
	}
	if err != nil {
		session.close()
		return err
	}
	e.mu.Lock()
	p.sessions[m.ID] = session
	e.generation++
	e.mu.Unlock()
	client := session.client
	if client == nil {
		return nil
	}
	go func() {
		client.Wait()
		e.mu.Lock()
		defer e.mu.Unlock()
		if p.sessions[m.ID] == session {
			delete(p.sessions, m.ID)
		}
	}()
	return nil
}

func warmWelcome(ctx context.Context, c *ssh.Client, v VM) error {
	t := guestTransport.Clone()
	t.DisableKeepAlives = true
	t.DialContext = c.DialContext
	return checkWelcome(ctx, v.IP, welcomePort, t)
}

func (e *Engine) activate(ctx context.Context, v VM, keys []string) error {
	p := e.pool
	var binding string
	if p == nil || !validName(v.Name) || !machineIDPattern.MatchString(v.ID) || e.Store.Get(bindingKind, v.ID, &binding) != nil || binding != v.Name {
		return errors.New("invalid activation binding")
	}
	// Keep both direct and migration ports closed until the welcome check and
	// certificate persistence have completed. Replay uses the same order.
	if v.Pooled && v.SSHPort != 0 {
		err := e.stageActivation(ctx, v, []string{})
		if err == nil {
			// An owner may revoke access while the guest is being prepared.
			current, _, readErr := e.accessKeys()
			if readErr != nil {
				err = readErr
			} else if !slices.Equal(keys, current) {
				err = errors.New("SSH access changed during activation, retry start")
			} else {
				err = e.Backend.SyncKeys(ctx, v.machine(), keys)
			}
		}
		if err != nil || ctx.Err() != nil {
			return errors.Join(err, ctx.Err(), e.withdrawActivation(ctx, v))
		}
		return nil
	}
	return e.stageActivation(ctx, v, keys)
}

func (e *Engine) withdrawActivation(ctx context.Context, v VM) error {
	job, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	return e.Backend.SyncKeys(job, v.machine(), nil)
}

func (e *Engine) stageActivation(ctx context.Context, v VM, keys []string) error {
	p := e.pool
	e.mu.Lock()
	s := p.sessions[v.ID]
	delete(p.sessions, v.ID)
	e.mu.Unlock()
	if s != nil {
		defer s.close()
		attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := e.personalize(attempt, s, v, keys)
		cancel()
		if err == nil || ctx.Err() != nil {
			return err
		}
	}
	// Controller restart or lost admin connection. Only start the assigned
	// disk. Never provision a replacement during activation recovery.
	if _, err := p.driver.Apply(ctx, provider.Change{Action: provider.Start, Machine: v.machine()}); err != nil {
		return err
	}
	if v.Pooled {
		key, err := p.driver.HostKey(ctx, v.machine())
		if err != nil {
			return err
		}
		return e.personalize(ctx, &warmSession{key: key}, v, keys)
	}
	vz, ok := p.driver.(*vzDriver)
	if !ok {
		return errors.New("missing provider pool identity")
	}
	client, key, err := vz.connect(ctx, v.machine())
	if err != nil {
		return err
	}
	defer client.Close()
	return e.personalize(ctx, &warmSession{client, key}, v, keys)
}

func (e *Engine) personalize(ctx context.Context, s *warmSession, v VM, keys []string) error {
	for _, key := range keys {
		if _, err := normalizeKey(key); err != nil {
			return err
		}
	}
	var page bytes.Buffer
	if err := renderWelcome(&page, v, false); err != nil {
		return err
	}
	install := func(cert string) error {
		script := `set -eu
umask 022
printf '%s\n' ` + quote(v.Name) + ` > /etc/hostname
hostname ` + quote(v.Name) + `
printf 'preserve_hostname: true\n' > /etc/cloud/cloud.cfg.d/99-one-hostname.cfg
printf '%s' ` + quote(page.String()) + ` > /usr/local/share/one-welcome/index.html
cat > /etc/ssh/one_authorized_keys.new
chmod 644 /etc/ssh/one_authorized_keys.new
mv /etc/ssh/one_authorized_keys.new /etc/ssh/one_authorized_keys
`
		if cert != "" {
			script += `printf '%s' ` + quote(cert) + ` | (
` + provider.InstallHostCertificate + `
)`
		}
		if v.Pooled && s.client == nil {
			d, ok := e.Backend.(provider.WarmActivator)
			if !ok {
				return errors.New("provider cannot activate warm guests")
			}
			if err := d.ActivateWarm(ctx, v.machine(), script, keys); err != nil {
				return err
			}
			return checkWelcome(ctx, v.IP, welcomePort, guestTransport)
		}
		if s.client == nil {
			return errors.New("missing guest management connection")
		}
		if err := runAdmin(ctx, s.client, script, strings.Join(keys, "\n")+"\n"); err != nil {
			return fmt.Errorf("activating guest: %w", err)
		}
		if v.Pooled {
			return checkWelcome(ctx, v.IP, welcomePort, guestTransport)
		}
		return warmWelcome(ctx, s.client, v)
	}
	if !e.Config.tunnels() {
		return install("")
	}
	return e.enrollHost(v, s.key, install)
}
