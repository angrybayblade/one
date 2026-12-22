package one

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sync"
	"time"

	"metalfleet/provider"
)

type Engine struct {
	authority  *hostAuthority
	apps       appRequests
	Config     Config
	Store      *Store
	Backend    provider.Driver
	definition providerDefinition
	mu         sync.Mutex
	generation uint64 // changes to reservations or VM state, protected by mu
	wake       chan struct{}
	health     string
	pool       *warmPool
	finished   chan struct{}
}

func NewEngine(c Config, s *Store, b provider.Driver) *Engine {
	e := &Engine{finished: make(chan struct{}), definition: providers[c.providerName()], Config: c, Store: s, Backend: b, wake: make(chan struct{}, 1)}
	if d, ok := b.(poolDriver); ok {
		_, vz := d.(*vzDriver)
		_, linux := d.(provider.WarmActivator)
		if vz || linux {
			e.pool = &warmPool{driver: d, sessions: map[string]*warmSession{}, wake: make(chan struct{}, 1)}
			if c.WarmPool != nil {
				e.pool.target = *c.WarmPool
			}
		}
	}
	return e
}
func (e *Engine) VMs() ([]VM, error) { return records[VM](e.Store, "vm") }
func (e *Engine) Capacity(ctx context.Context) (Capacity, error) {
	job, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	physical, err := e.Backend.Capacity(job)
	if err != nil {
		return Capacity{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.capacityLocked(physical)
}
func (e *Engine) capacityLocked(physical provider.Capacity) (Capacity, error) {
	c := Capacity{Total: physical.Total, FreeDisk: physical.FreeDisk}
	c.Reserved = e.Config.Reserve
	vms, err := e.VMs()
	if err != nil {
		return c, err
	}
	for _, v := range vms {
		c.Allocated.CPU += v.Resources.CPU
		c.Allocated.Memory += v.Resources.Memory
		c.Allocated.Disk += v.Resources.Disk
	}
	if e.pool != nil {
		spares, err := records[provider.Machine](e.Store, spareKind)
		if err != nil {
			return c, err
		}
		status := &WarmPoolStatus{WarmPoolConfig: e.pool.target, Total: len(spares), LastError: e.pool.lastError}
		for _, m := range spares {
			c.Allocated.CPU += m.Resources.CPU
			c.Allocated.Memory += m.Resources.Memory
			c.Allocated.Disk += m.Resources.Disk
			if e.pool.sessions[m.ID] != nil {
				status.Ready++
			}
		}
		if status.Size > 0 || status.Total > 0 || status.LastError != "" {
			c.WarmPool = status
		}
	}
	return c, nil
}

var errPlanChanged = errors.New("fleet changed while planning")

// Called with mu held. External discovery must not stall scheduling or access
// updates. Discard a stale result and repeat admission with a fresh snapshot.
func (e *Engine) discoverLocked(ctx context.Context, fn func(context.Context) error) error {
	generation := e.generation
	job, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := func() error {
		e.mu.Unlock()
		defer e.mu.Lock()
		return fn(job)
	}()
	if job.Err() != nil {
		return job.Err()
	}
	if generation != e.generation {
		return errPlanChanged
	}
	return err
}

func (e *Engine) admit(ctx context.Context, r Resources, old Resources) error {
	if err := r.Validate(); err != nil {
		return err
	}
	var physical provider.Capacity
	if err := e.discoverLocked(ctx, func(job context.Context) error {
		var err error
		physical, err = e.Backend.Capacity(job)
		return err
	}); err != nil {
		return err
	}
	c, err := e.capacityLocked(physical)
	if err != nil {
		return err
	}
	if c.Allocated.CPU-old.CPU+r.CPU > c.Total.CPU-c.Reserved.CPU || c.Allocated.Memory-old.Memory+r.Memory > c.Total.Memory-c.Reserved.Memory || c.Allocated.Disk-old.Disk+r.Disk > c.Total.Disk-c.Reserved.Disk || r.Disk-old.Disk > c.FreeDisk-c.Reserved.Disk {
		return errors.New("insufficient unreserved host capacity")
	}
	return nil
}
func (e *Engine) Submit(ctx context.Context, action, name string, input VM) (Operation, error) {
	job, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		op, err := e.submit(job, action, name, input)
		if !errors.Is(err, errPlanChanged) {
			return op, err
		}
	}
}
func (e *Engine) submit(ctx context.Context, action, name string, input VM) (Operation, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var op Operation
	if err := ctx.Err(); err != nil {
		return op, err
	}
	if action == "create" && runtimeNamePattern.MatchString(name) {
		return op, errors.New("this name is reserved for internal VM storage")
	}
	if !validName(name) {
		return op, errors.New("use a lowercase DNS name; one, www, api and auth are reserved")
	}
	ops, err := e.Store.activeOperations()
	if err != nil {
		return op, err
	}
	for _, o := range ops {
		if o.VM == name {
			return op, errors.New("VM already has an active operation")
		}
	}
	var v VM
	err = e.Store.Get("vm", name, &v)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return op, err
	}
	previousPort, previousVisibility := v.Port, v.Visibility
	if action == "create" {
		if exists {
			return op, errors.New("VM already exists; inspect it or use resize")
		}
		spare, err := e.pickSpare(input.Resources)
		if err != nil {
			return op, err
		}
		if spare.ID != "" && spare.Pooled && e.pool.sessions[spare.ID].client == nil {
			// A key alone cannot signal a stopped or removed guest.
			if err = e.checkSpareLocked(ctx, spare); err != nil {
				return op, err
			}
		}
		// A ready guest already holds its entire allocation. Transferring
		// it consumes no additional CPU, memory or disk.
		if spare.ID == "" {
			if err = e.admit(ctx, input.Resources, Resources{}); err != nil {
				return op, err
			}
		}
		if input.PublicKey != "" {
			// Older clients include their public key in create requests. Accept
			// already approved keys without enrolling a new fleet identity.
			key, err := normalizeKey(input.PublicKey)
			if err != nil {
				return op, err
			}
			keys, _, err := e.accessKeys()
			if err != nil {
				return op, err
			}
			if !slices.Contains(keys, key) {
				return op, errors.New("SSH key needs owner approval")
			}
		}
		v = VM{ID: id("vm"), Name: name, State: "creating", Desired: "running", Resources: input.Resources, Port: welcomePort, Visibility: "private", Created: time.Now().UTC()}
		if spare.ID != "" {
			v.ID = spare.ID
			v.Pooled = spare.Pooled
			v.ActivationPending = true
			v.setNetwork(spare.Network)
		} else if planner, ok := e.Backend.(provider.NetworkPlanner); ok {
			network, err := e.planNetwork(ctx, planner)
			if err != nil {
				return op, err
			}
			v.setNetwork(network)
		}
	} else {
		if !exists {
			return op, errors.New("VM not found")
		}
		if input.ID != "" && input.ID != v.ID {
			return op, errors.New("machine identity changed; refresh the machine and retry")
		}
		switch action {
		case "start", "restart":
			v.Desired = "running"
		case "stop":
			v.Desired = "stopped"
		case "delete":
			v.Desired = "deleted"
		case "resize":
			mode := e.definition.Resize
			if mode == provider.ResizeUnsupported {
				return op, errors.New("this provider does not support resizing")
			}
			if !(v.State == "stopped" || (mode == provider.ResizeOnline && v.State == "running")) {
				return op, errors.New("stop the VM before resizing")
			}
			if input.Resources.Disk < v.Resources.Disk {
				return op, errors.New("disk shrinking is unsupported")
			}
			if err = e.admit(ctx, input.Resources, v.Resources); err != nil {
				return op, err
			}
			v.Resources = input.Resources
		case "share":
			if input.Port < 1 || input.Port > 65535 {
				return op, errors.New("HTTP port must be 1–65535")
			}
			if input.Visibility != "private" && input.Visibility != "public" && input.Visibility != "disabled" {
				return op, errors.New("visibility must be private, public, or disabled")
			}
			v.Port = input.Port
			v.Visibility = input.Visibility
		default:
			return op, errors.New("unknown action")
		}
	}
	v.Error = ""
	e.Config.endpoints(&v)
	op = Operation{Warm: action == "create" && v.ActivationPending, ID: id("op"), VM: name, Action: action, Status: "pending", Created: time.Now().UTC()}
	routeChanged := action == "delete" || action == "stop" || action == "restart" || (action == "share" && (previousPort != v.Port || previousVisibility != v.Visibility))
	if routeChanged {
		e.apps.mu.Lock()
		defer e.apps.mu.Unlock()
	}
	if err = e.Store.Schedule(v, op); err != nil {
		return Operation{}, err
	}
	e.generation++
	if routeChanged {
		e.apps.retireLocked(v.ID)
	}
	select {
	case e.wake <- struct{}{}:
	default:
	}
	return op, nil
}

// Capture the notification before reading the durable state, so a fast
// activation that finished before the HTTP handler started waiting is safe.
func (e *Engine) waitOperation(ctx context.Context, op Operation) Operation {
	for {
		e.mu.Lock()
		done := e.finished
		e.mu.Unlock()
		var current Operation
		if e.Store.Get("operation", op.ID, &current) != nil {
			return op
		}
		if current.Status == "succeeded" || current.Status == "failed" {
			return current
		}
		select {
		case <-ctx.Done():
			return current
		case <-done:
		}
	}
}

func (e *Engine) Run(ctx context.Context) {
	e.recover(ctx)
	e.run(ctx)
}
func (e *Engine) run(ctx context.Context) {
	if e.pool != nil {
		done := make(chan struct{})
		go func() { defer close(done); e.refill(ctx) }()
		defer func() {
			<-done
			e.mu.Lock()
			defer e.mu.Unlock()
			for _, s := range e.pool.sessions {
				s.close()
			}
			clear(e.pool.sessions)
		}()
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		e.drain(ctx)
		e.syncAccess(ctx)
		select {
		case <-ctx.Done():
			return
		case <-e.wake:
		case <-ticker.C:
			e.reconcile(ctx)
		}
	}
}
func (e *Engine) recover(ctx context.Context) {
	e.mu.Lock()
	vms, migrationErr := e.VMs()
	if migrationErr == nil {
		for _, v := range vms {
			if v.PublicKey == "" {
				continue
			}
			if _, migrationErr = e.addKeyLocked(Key{Name: "Migrated " + v.Name, PublicKey: v.PublicKey}); migrationErr != nil {
				break
			}
			v.PublicKey = ""
			if migrationErr = e.Store.Put("vm", v.Name, v); migrationErr != nil {
				break
			}
		}
	}
	if migrationErr != nil {
		e.health = migrationErr.Error()
	}
	ops, err := e.Store.activeOperations()
	if err == nil {
		for _, op := range ops {
			if op.Status == "running" {
				op.Status = "pending"
				if err = e.Store.Put("operation", op.ID, op); err != nil {
					break
				}
			}
		}
	}
	if err != nil {
		e.health = err.Error()
	}
	e.mu.Unlock()
	e.reconcile(ctx)
}
func (e *Engine) drain(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		e.mu.Lock()
		ops, err := e.Store.activeOperations()
		if err != nil || len(ops) == 0 {
			if err != nil {
				e.health = err.Error()
			}
			e.mu.Unlock()
			return
		}
		op := ops[0]
		op.Status = "running"
		var v VM
		err = e.Store.Get("vm", op.VM, &v)
		if err == nil {
			err = e.Store.Put("operation", op.ID, op)
		}
		if errors.Is(err, sql.ErrNoRows) {
			// An orphaned operation cannot be replayed without its original VM.
			now := time.Now().UTC()
			op.Status, op.Error, op.Finished = "failed", "machine record is missing", &now
			err = e.Store.Put("operation", op.ID, op)
			if err == nil {
				e.mu.Unlock()
				continue
			}
		}
		if err != nil {
			e.health = err.Error()
			e.mu.Unlock()
			return
		}
		e.mu.Unlock()
		job, cancel := context.WithTimeout(ctx, 20*time.Minute)
		boot := op.Action == "create" || op.Action == "start" || op.Action == "restart"
		publishing := boot && v.ActivationPending && v.Pooled && v.SSHPort != 0
		if op.Action != "share" && !(boot && v.ActivationPending) {
			err = e.apply(job, op, &v)
		}
		if err == nil && boot {
			e.mu.Lock()
			keys, revision, keyErr := e.accessKeys()
			e.mu.Unlock()
			if v.ActivationPending {
				if keyErr == nil {
					keyErr = e.activate(job, v, keys)
				}
				err = keyErr
				v.ActivationPending = err != nil
			} else if keyErr == nil {
				keyErr = e.syncSSH(job, v, keys, true)
			}
			if keyErr == nil {
				v.AccessRevision, v.AccessError = revision, ""
			} else {
				v.AccessError = keyErr.Error()
			}
		}
		cancel()
		e.mu.Lock()
		if ctx.Err() != nil {
			// The next worker will replay the durable running operation.
			e.mu.Unlock()
			if publishing && !v.ActivationPending {
				_ = e.withdrawActivation(ctx, v)
			}
			return
		}
		now := time.Now().UTC()
		op.Finished = &now
		op.Status = "succeeded"
		if err != nil {
			op.Status = "failed"
			op.Error = err.Error()
			v.Error = err.Error()
			if op.Action == "create" || (boot && v.ActivationPending) {
				v.State = "error"
			}
		} else {
			switch op.Action {
			case "create", "start", "restart":
				v.State = "running"
			case "stop":
				v.State = "stopped"
			}
			v.Error = ""
		}
		if err = e.Store.Finish(v, op, err == nil && op.Action == "delete"); err != nil {
			e.health = err.Error()
			e.mu.Unlock()
			if publishing && !v.ActivationPending {
				_ = e.withdrawActivation(ctx, v)
			}
			return
		}
		e.generation++
		close(e.finished)
		e.finished = make(chan struct{})
		if e.pool != nil && (op.Warm || op.Action == "delete") {
			select {
			case e.pool.wake <- struct{}{}:
			default:
			}
		}
		e.mu.Unlock()
	}
}
func (e *Engine) apply(ctx context.Context, op Operation, v *VM) error {
	e.Config.endpoints(v) // fill the SSH host on pre-provider VM rows
	change := provider.Change{OperationID: op.ID, Action: provider.Action(op.Action), Machine: v.machine()}
	if change.Action == provider.Delete && !v.Pooled && v.State == "error" && runtimeNamePattern.MatchString(v.Name) {
		// A legacy cold create may have collided before it created a disk. Only
		// forget its failed row when the entire inventory excludes that identity.
		raw, err := e.Backend.Inventory(ctx)
		if err != nil {
			return err
		}
		collision := false
		for _, item := range raw {
			if item.ID == v.ID {
				collision = false
				break
			}
			if item.Pooled && item.Name == v.Name && poolName(item.ID) == v.Name {
				collision = true
			}
		}
		if collision {
			return nil
		}
	}
	if change.Action == provider.Create {
		data, err := guestUserData(*v)
		if err != nil {
			return err
		}
		change.CloudInit = data
	}
	network, err := e.Backend.Apply(ctx, change)
	if err == nil && change.Action != provider.Delete {
		if err := e.Config.validateNetwork(network); err != nil {
			return err
		}
		v.setNetwork(network)
		e.Config.endpoints(v)
		if change.Action == provider.Create && v.Port == welcomePort && !e.Config.Demo {
			return checkWelcome(ctx, v.IP, v.Port, e.appTransport(*v))
		}
	}
	return err
}
func (e *Engine) reconcile(ctx context.Context) {
	job, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	e.mu.Lock()
	snapshot := map[string]*warmSession{}
	if e.pool != nil {
		for id, s := range e.pool.sessions {
			if s.client == nil {
				snapshot[id] = s
			}
		}
	}
	e.mu.Unlock()
	raw, err := e.Backend.Inventory(job)
	var inventory []provider.Instance
	if err == nil {
		inventory, err = e.visibleInventory(raw)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err == nil {
		e.generation++
		for id, s := range snapshot {
			if e.pool.sessions[id] != s {
				continue
			}
			var m provider.Machine
			if e.Store.Get(spareKind, id, &m) == nil && m.Pooled && !runningSpare(raw, m) {
				e.invalidateSpareLocked(id)
			}
		}
	}
	if err != nil {
		e.health = err.Error()
		return
	}
	names := make(map[string]bool, len(inventory))
	ids := make(map[string]bool, len(inventory))
	for _, actual := range inventory {
		// Only pre-provider Incus instances can lack a One machine ID.
		missingID := actual.ID == "" && e.Config.providerName() != "incus"
		if !validName(actual.Name) || names[actual.Name] || missingID || ids[actual.ID] || actual.State == "" {
			e.health = "provider returned an incomplete or duplicate inventory record"
			return
		}
		if err := actual.Resources.Validate(); err != nil {
			e.health = err.Error()
			return
		}
		if err := e.Config.validateNetwork(actual.Network); err != nil {
			e.health = err.Error()
			return
		}
		names[actual.Name] = true
		if actual.ID != "" {
			ids[actual.ID] = true
		}
	}
	e.health = ""
	ops, err := e.Store.activeOperations()
	if err != nil {
		e.health = err.Error()
		return
	}
	active := map[string]bool{}
	for _, o := range ops {
		active[o.VM] = true
	}
	for _, actual := range inventory {
		if active[actual.Name] {
			continue
		}
		var v VM
		err = e.Store.Get("vm", actual.Name, &v)
		if errors.Is(err, sql.ErrNoRows) {
			v = VM{Name: actual.Name, ID: actual.ID, Resources: actual.Resources}
			if v.ID == "" {
				v.ID = id("vm")
			}
			v.Created = time.Now().UTC()
			v.Desired = actual.State
			v.Port = 80
			v.Visibility = "private"
		} else if err != nil {
			e.health = err.Error()
			continue
		}
		if actual.ID != "" && actual.ID != v.ID {
			v.State = "error"
			v.Error = "provider reported a different machine ID for this name"
			if err = e.Store.Put("vm", v.Name, v); err != nil {
				e.health = err.Error()
			}
			continue
		}
		if v.State == "missing" && actual.Pooled && v.ID == actual.ID {
			v.Error = ""
		}
		v.Pooled = actual.Pooled
		v.Resources = actual.Resources
		v.setNetwork(actual.Network)
		v.State = actual.State
		if v.ActivationPending && v.State == "running" {
			v.State = "error"
		}
		if actual.AccessPending && !(v.Pooled && v.SSHPort != 0 && v.AccessRevision == digest("")) {
			v.AccessRevision = ""
		}
		e.Config.endpoints(&v)
		if v.Error == "" && v.Desired == "running" && v.State == "stopped" {
			op := Operation{ID: id("op"), VM: v.Name, Action: "start", Status: "pending", Created: time.Now().UTC()}
			err = e.Store.Schedule(v, op)
		} else {
			err = e.Store.Put("vm", v.Name, v)
		}
		if err != nil {
			e.health = err.Error()
		}
	}
	vms, err := e.VMs()
	if err != nil {
		e.health = err.Error()
		return
	}
	for _, v := range vms {
		// Earlier controllers could mistakenly adopt an internal runtime name.
		// Retain the record for inspection, but count only the real assignment.
		if !names[v.Name] && !active[v.Name] && machineIDPattern.MatchString(v.ID) && v.Name == poolName(v.ID) {
			archived, err := e.archiveRuntimeAlias(v, raw)
			if err != nil {
				e.health = err.Error()
				return
			}
			if archived {
				continue
			}
		}
		if !names[v.Name] && !active[v.Name] && v.State != "creating" && v.State != "error" {
			v.State = "missing"
			v.Error = "instance absent from provider; disk has not been recreated"
			if err = e.Store.Put("vm", v.Name, v); err != nil {
				e.health = err.Error()
			}
		}
	}
}
