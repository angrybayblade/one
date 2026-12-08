package one

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"metalfleet/provider"
)

type DemoBackend struct {
	store    *Store
	publicIP string
}

func openDemo(c Config, store *Store) (provider.Driver, error) {
	// Before drivers had separate inventory, the VM table was the simulated
	// runtime. Import it once, atomically, including across interrupted upgrades.
	tx, err := store.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`INSERT OR IGNORE INTO records VALUES('settings','demo_inventory','true')`)
	if err != nil {
		return nil, err
	}
	added, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if added == 1 {
		_, err = tx.Exec(`INSERT OR IGNORE INTO records(kind,id,data)
			SELECT 'demo_instance',id,data FROM records
			WHERE kind='vm' AND json_extract(data,'$.state') IN ('running','stopped')`)
		if err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return DemoBackend{store: store, publicIP: c.PublicIP}, nil
}

func (DemoBackend) Capacity(ctx context.Context) (provider.Capacity, error) {
	return provider.Capacity{Total: Resources{CPU: 16, Memory: 32768, Disk: 500}, FreeDisk: 450}, ctx.Err()
}

func (b DemoBackend) Inventory(ctx context.Context) ([]provider.Instance, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	vms, err := records[VM](b.store, "demo_instance")
	if err != nil {
		return nil, err
	}
	instances := make([]provider.Instance, 0, len(vms))
	for _, v := range vms {
		if v.SSHHost == "" {
			v.SSHHost = b.publicIP
		}
		instances = append(instances, provider.Instance{Machine: v.machine(), State: v.State})
	}
	return instances, nil
}

func (b DemoBackend) Apply(ctx context.Context, c provider.Change) (provider.Network, error) {
	if err := ctx.Err(); err != nil {
		return provider.Network{}, err
	}
	var v VM
	err := b.store.Get("demo_instance", c.Name, &v)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if c.Action == provider.Delete {
			return provider.Network{}, nil
		}
		if c.Action != provider.Create {
			return provider.Network{}, fmt.Errorf("simulated machine %s is missing", c.Name)
		}
		v = VM{ID: c.Machine.ID, Name: c.Name, Resources: c.Resources}
		v.setNetwork(c.Network)
	case err != nil:
		return provider.Network{}, err
	case v.ID != c.Machine.ID:
		return provider.Network{}, fmt.Errorf("simulated machine %s has a different ID", c.Name)
	}
	switch c.Action {
	case provider.Create, provider.Start, provider.Restart:
		v.State = "running"
	case provider.Stop:
		v.State = "stopped"
	case provider.Resize:
		if v.State != "stopped" {
			return provider.Network{}, errors.New("stop the VM before resizing")
		}
		v.Resources = c.Resources
	case provider.Delete:
		return provider.Network{}, b.store.Delete("demo_instance", c.Name)
	default:
		return provider.Network{}, fmt.Errorf("unknown runtime action %q", c.Action)
	}
	if v.SSHHost == "" {
		v.SSHHost = b.publicIP
	}
	return v.machine().Network, b.store.Put("demo_instance", v.Name, v)
}

func (b DemoBackend) SyncKeys(ctx context.Context, machine provider.Machine, _ []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var v VM
	if err := b.store.Get("demo_instance", machine.Name, &v); err != nil {
		return err
	}
	if v.ID != machine.ID {
		return fmt.Errorf("simulated machine %s has a different ID", machine.Name)
	}
	return nil
}

func (b DemoBackend) PlanNetwork(ctx context.Context, reserved []provider.Network) (provider.Network, error) {
	if err := ctx.Err(); err != nil {
		return provider.Network{}, err
	}
	return selectBridgeNetwork(b.publicIP, "10.42.0", reserved, nil)
}
