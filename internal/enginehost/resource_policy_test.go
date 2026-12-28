package enginehost

import (
	"testing"

	"mygozip/internal/resourcebudget"
)

func TestEngineRunPolicyGetterCopiesFixedSnapshot(t *testing.T) {
	// A nil RunPolicy option opens with the Auto defaults, never unlimited.
	defaultSetup, _ := newPagedSetup(t, "", 2, 1)
	engine := resourceOpenFakeEngine(t, defaultSetup, nil)
	if got := engine.RunPolicy(); got != resourcebudget.DefaultPolicy() {
		t.Fatalf("RunPolicy with nil option = %+v, want Auto defaults", got)
	}

	policy := resourcePolicy(4<<20, 64<<10, 37, 2<<20)
	setup, _ := newPagedSetup(t, "", 2, 1)
	engine = resourceOpenFakeEngine(t, setup, &policy)
	if got := engine.RunPolicy(); got != policy {
		t.Fatalf("RunPolicy = %+v, want %+v", got, policy)
	}
	// Mutating the caller's policy after OpenEngine changes nothing.
	policy.MaxRunBytes = 1 << 20
	policy.SharedBytes = 1 << 20
	policy.MaxEntries = 3
	if got := engine.RunPolicy(); got.MaxRunBytes != 4<<20 || got.MaxEntries != 37 || got.MaxListingBytes != 2<<20 {
		t.Fatalf("caller mutation changed the fixed RunPolicy: %+v", got)
	}
	// Mutating the returned copy changes nothing either.
	returned := engine.RunPolicy()
	returned.MaxRunBytes = 8 << 20
	returned.MaxEntries = 999
	if got := engine.RunPolicy(); got.MaxRunBytes != 4<<20 || got.MaxEntries != 37 {
		t.Fatalf("returned policy copy shares engine storage: %+v", got)
	}

	var nilEngine *Engine
	if got := nilEngine.RunPolicy(); got != resourcebudget.DefaultPolicy() {
		t.Fatalf("nil Engine RunPolicy = %+v, want Auto defaults", got)
	}
}
