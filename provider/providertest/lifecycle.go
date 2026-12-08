// Package providertest supplies the same lifecycle checks used by One's drivers.
// Run these against an isolated fixture or a disposable provider project.
package providertest

import (
	"testing"

	"metalfleet/provider"
)

// Lifecycle creates and deletes the given machine. Supply a unique name and ID,
// a create operation ID and the guest bootstrap for your fixture. A nonzero
// grown resource set additionally exercises stopped resize. Supply a planned
// network for local drivers, or leave it empty for runtime-assigned endpoints.
func Lifecycle(t *testing.T, driver provider.Driver, create provider.Change, grown provider.Resources) {
	t.Helper()
	ctx := t.Context()
	m := create.Machine
	inspect := func() *provider.Instance {
		t.Helper()
		all, err := driver.Inventory(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var found *provider.Instance
		for _, vm := range all {
			if vm.Name == m.Name || vm.ID == m.ID {
				if found != nil || vm.Name != m.Name || vm.ID != m.ID {
					t.Fatalf("conflicting instance: %+v", vm)
				}
				found = &vm
			}
		}
		return found
	}
	if m.Name == "" || m.ID == "" || create.OperationID == "" || inspect() != nil {
		t.Fatal("supply a fresh machine identity and operation ID")
	}
	if _, err := driver.Capacity(ctx); err != nil {
		t.Fatal(err)
	}
	create.Action = provider.Create
	network, err := driver.Apply(ctx, create)
	if err != nil {
		t.Fatal(err)
	}
	if err := network.Validate(); err != nil {
		t.Fatal(err)
	}
	again, err := driver.Apply(ctx, create)
	if err != nil || again != network {
		t.Fatalf("create replay: %+v, %v", again, err)
	}
	m.Network = network

	check := func(state string) {
		t.Helper()
		got := inspect()
		if got == nil || got.State != state || got.Machine != m {
			t.Fatalf("wanted %s %+v, observed %+v", state, m, got)
		}
	}
	apply := func(action provider.Action) {
		t.Helper()
		change := provider.Change{OperationID: create.OperationID + "-" + string(action), Action: action, Machine: m}
		for range 2 {
			n, err := driver.Apply(ctx, change)
			if err != nil {
				t.Fatalf("%s: %v", action, err)
			}
			if action != provider.Delete {
				if err := n.Validate(); err != nil {
					t.Fatal(err)
				}
				m.Network = n
			}
		}
	}
	check("running")
	other := m
	other.ID += "-other"
	if _, err := driver.Apply(ctx, provider.Change{Action: provider.Delete, OperationID: create.OperationID + "-other", Machine: other}); err == nil {
		t.Fatal("delete accepted a different machine ID for the same name")
	}
	if err := driver.SyncKeys(ctx, other, nil); err == nil {
		t.Fatal("key sync accepted a different machine ID for the same name")
	}
	check("running")
	if err := driver.SyncKeys(ctx, m, nil); err != nil {
		t.Fatal(err)
	}
	apply(provider.Stop)
	check("stopped")
	if grown != (provider.Resources{}) {
		m.Resources = grown
		apply(provider.Resize)
		check("stopped")
	}
	apply(provider.Start)
	check("running")
	apply(provider.Restart)
	check("running")
	apply(provider.Delete)
	if got := inspect(); got != nil {
		t.Fatalf("deleted instance remains: %+v", got)
	}
}
