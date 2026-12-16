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
	wake       chan struct{}
	health     string
}

func NewEngine(c Config, s *Store, b provider.Driver) *Engine {
	return &Engine{definition: providers[c.providerName()], Config: c, Store: s, Backend: b, wake: make(chan struct{}, 1)}
}
func (e *Engine) VMs() ([]VM, error) { return records[VM](e.Store, "vm") }
func (e *Engine) Capacity(ctx context.Context) (Capacity, error) {
	physical, err := e.Backend.Capacity(ctx)
	c := Capacity{Total: physical.Total, FreeDisk: physical.FreeDisk}
	if err != nil {
		return c, err
	}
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
	return c, nil
}
func (e *Engine) admit(ctx context.Context, r Resources, old Resources) error {
	if err := r.Validate(); err != nil {
		return err
	}
	c, err := e.Capacity(ctx)
	if err != nil {
		return err
	}
	if c.Allocated.CPU-old.CPU+r.CPU > c.Total.CPU-c.Reserved.CPU || c.Allocated.Memory-old.Memory+r.Memory > c.Total.Memory-c.Reserved.Memory || c.Allocated.Disk-old.Disk+r.Disk > c.Total.Disk-c.Reserved.Disk || r.Disk-old.Disk > c.FreeDisk-c.Reserved.Disk {
		return errors.New("insufficient unreserved host capacity")
	}
	return nil
}
func (e *Engine) Submit(ctx context.Context, action, name string, input VM) (Operation, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var op Operation
	if !validName(name) {
		return op, errors.New("use a lowercase DNS name; one, www, api and auth are reserved")
	}
	ops, err := records[Operation](e.Store, "operation")
	if err != nil {
		return op, err
	}
	for _, o := range ops {
		if o.VM == name && (o.Status == "pending" || o.Status == "running") {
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
		if err = e.admit(ctx, input.Resources, Resources{}); err != nil {
			return op, err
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
		if planner, ok := e.Backend.(provider.NetworkPlanner); ok {
			vms, err := e.VMs()
			if err != nil {
				return op, err
			}
			reserved := make([]provider.Network, 0, len(vms))
			for _, vm := range vms {
				reserved = append(reserved, vm.machine().Network)
			}
			network, err := planner.PlanNetwork(ctx, reserved)
			if err != nil {
				return op, err
			}
			if err := e.Config.validateNetwork(network); err != nil {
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
	op = Operation{ID: id("op"), VM: name, Action: action, Status: "pending", Created: time.Now().UTC()}
	routeChanged := action == "delete" || action == "stop" || action == "restart" || (action == "share" && (previousPort != v.Port || previousVisibility != v.Visibility))
	if routeChanged {
		e.apps.mu.Lock()
		defer e.apps.mu.Unlock()
	}
	if err = e.Store.Schedule(v, op); err != nil {
		return Operation{}, err
	}
	if routeChanged {
		e.apps.retireLocked(v.ID)
	}
	select {
	case e.wake <- struct{}{}:
	default:
	}
	return op, nil
}
func (e *Engine) Run(ctx context.Context) {
	e.recover(ctx)
	e.run(ctx)
}
func (e *Engine) run(ctx context.Context) {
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
	ops, err := records[Operation](e.Store, "operation")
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
		ops, err := records[Operation](e.Store, "operation")
		var next *Operation
		if err == nil {
			for i := range ops {
				if ops[i].Status == "pending" || ops[i].Status == "running" {
					next = &ops[i]
					break
				}
			}
		}
		if next == nil {
			if err != nil {
				e.health = err.Error()
			}
			e.mu.Unlock()
			return
		}
		op := *next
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
		if op.Action != "share" {
			err = e.apply(job, op, &v)
		}
		if err == nil && (op.Action == "create" || op.Action == "start" || op.Action == "restart") {
			e.mu.Lock()
			keys, revision, keyErr := e.accessKeys()
			e.mu.Unlock()
			if keyErr == nil {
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
			return
		}
		now := time.Now().UTC()
		op.Finished = &now
		op.Status = "succeeded"
		if err != nil {
			op.Status = "failed"
			op.Error = err.Error()
			v.Error = err.Error()
			if op.Action == "create" {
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
			return
		}
		e.mu.Unlock()
	}
}
func (e *Engine) apply(ctx context.Context, op Operation, v *VM) error {
	e.Config.endpoints(v) // fill the SSH host on pre-provider VM rows
	change := provider.Change{OperationID: op.ID, Action: provider.Action(op.Action), Machine: v.machine()}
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
			return checkWelcome(ctx, v.IP, v.Port)
		}
	}
	return err
}
func (e *Engine) reconcile(ctx context.Context) {
	job, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	inventory, err := e.Backend.Inventory(job)
	e.mu.Lock()
	defer e.mu.Unlock()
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
	ops, err := records[Operation](e.Store, "operation")
	if err != nil {
		e.health = err.Error()
		return
	}
	active := map[string]bool{}
	for _, o := range ops {
		if o.Status == "pending" || o.Status == "running" {
			active[o.VM] = true
		}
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
		v.Resources = actual.Resources
		v.setNetwork(actual.Network)
		v.State = actual.State
		if actual.AccessPending {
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
		if !names[v.Name] && !active[v.Name] && v.State != "creating" && v.State != "error" {
			v.State = "missing"
			v.Error = "instance absent from provider; disk has not been recreated"
			if err = e.Store.Put("vm", v.Name, v); err != nil {
				e.health = err.Error()
			}
		}
	}
}
