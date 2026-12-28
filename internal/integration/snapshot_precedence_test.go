package integration

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestSnapshotBoundMismatchVsIntendedCreateIsPreserved(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	plan := mustPlan(t, m, recoveryDesired())
	w.resetInspects()
	boom := errors.New("boom-partial-create")
	inspectBoom := errors.New("inspect-transient")
	partial := recoveryItem("snapshot-partial")
	intended := recoveryItem("ow|en|")
	snapshot := partial
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationCreate {
			a.setItem(partial)
			return &PartialMutationError{Err: boom, Residual: &snapshot}
		}
		return nil
	}
	w.setInspectHook(func(n int) error {
		if n == 3 {
			a.setItem(intended)
			return inspectBoom
		}
		return nil
	})
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || !errors.Is(err, inspectBoom) || !errors.Is(err, ErrPrecondition) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, inspectBoom, ErrPrecondition and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 1 || items[0] != intended {
		t.Fatalf("live after snapshot-vs-intended create mismatch = %+v, want preserved %+v", items, intended)
	}
	if log := a.mutationLog(); len(log) != 0 {
		t.Fatalf("snapshot mismatch wrote to intended-valued third-party item: %+v", log)
	}
	if entries := recoveryOwnershipEntries(t, stateDir); len(entries) != 0 {
		t.Fatalf("snapshot mismatch claimed third-party item: %+v", entries)
	}
	if !hasFinding(res.Blockers, CodeUnownedItem, "openwith") {
		t.Fatalf("snapshot mismatch blockers = %+v, want unownedItem", res.Blockers)
	}
}

func TestSnapshotBoundMismatchVsIntendedUpdateIsPreserved(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	base := recoveryItem("ow|en|")
	target := recoveryItem("ow|zh-Hans|")
	a.setCompileOverride(base)
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	mustApply(t, m, mustPlan(t, m, recoveryDesired()))
	a.setCompileOverride(target)
	plan := mustPlan(t, m, Desired{OpenWith: true, Language: LanguageChineseSimplified})
	a.resetLog()
	w.resetInspects()
	boom := errors.New("boom-partial-update")
	inspectBoom := errors.New("inspect-transient")
	partial := recoveryItem("snapshot-partial")
	snapshot := partial
	var once sync.Once
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op != MutationUpdate {
			return nil
		}
		first := false
		once.Do(func() {
			first = true
			a.setItem(partial)
		})
		if first {
			return &PartialMutationError{Err: boom, Residual: &snapshot}
		}
		return nil
	}
	w.setInspectHook(func(n int) error {
		if n == 3 {
			a.setItem(target)
			return inspectBoom
		}
		return nil
	})
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || !errors.Is(err, inspectBoom) || !errors.Is(err, ErrPrecondition) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, inspectBoom, ErrPrecondition and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 1 || items[0] != target {
		t.Fatalf("live after snapshot-vs-intended update mismatch = %+v, want preserved %+v", items, target)
	}
	if log := a.mutationLog(); len(log) != 0 {
		t.Fatalf("snapshot mismatch wrote to intended-valued third-party update target: %+v", log)
	}
	if entries := recoveryOwnershipEntries(t, stateDir); len(entries) != 0 {
		t.Fatalf("snapshot mismatch retained/created claim: %+v", entries)
	}
	if !hasFinding(res.Blockers, CodeOwnershipChanged, "openwith") {
		t.Fatalf("snapshot mismatch blockers = %+v, want ownershipChanged", res.Blockers)
	}
}

func TestSnapshotBoundMatchUpdateCompensates(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	base := recoveryItem("ow|en|")
	a.setCompileOverride(base)
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	mustApply(t, m, mustPlan(t, m, recoveryDesired()))
	a.setCompileOverride(recoveryItem("ow|zh-Hans|"))
	plan := mustPlan(t, m, Desired{OpenWith: true, Language: LanguageChineseSimplified})
	a.resetLog()
	w.resetInspects()
	boom := errors.New("boom-partial-update")
	inspectBoom := errors.New("inspect-transient")
	partial := recoveryItem("snapshot-partial")
	snapshot := partial
	var once sync.Once
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op != MutationUpdate {
			return nil
		}
		first := false
		once.Do(func() {
			first = true
			a.setItem(partial)
		})
		if first {
			return &PartialMutationError{Err: boom, Residual: &snapshot}
		}
		return nil
	}
	w.setInspectHook(func(n int) error {
		if n == 3 {
			return inspectBoom
		}
		return nil
	})
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || !errors.Is(err, inspectBoom) || errors.Is(err, ErrPrecondition) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, inspectBoom only and incomplete", err, res.Complete)
	}
	got, ok := a.liveItem(ComponentOpenWith, "openwith")
	if !ok || got != base {
		t.Fatalf("live after snapshot-matched update recovery = %+v present=%v, want restored %+v", got, ok, base)
	}
	entries := recoveryOwnershipEntries(t, stateDir)
	if len(entries) != 1 || entries[0].Fingerprint != itemFingerprint(base) {
		t.Fatalf("ownership after snapshot-matched update recovery = %+v, want old base claim", entries)
	}
	if log := a.mutationLog(); len(log) != 1 || log[0].Op != MutationUpdate || log[0].Item != base || log[0].Expect.Value != partial.Value {
		t.Fatalf("compensation mutations = %+v, want conditional restore of base from observed snapshot", log)
	}
	if res.Steps[0].Status != StepFailed {
		t.Fatalf("failed mutation status = %q, want failed", res.Steps[0].Status)
	}
}

func TestSnapshotBoundMismatchVsIntendedAfterTwoInspectFailures(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	plan := mustPlan(t, m, recoveryDesired())
	w.resetInspects()
	boom := errors.New("boom-partial-create")
	inspectBoom := errors.New("inspect-unavailable")
	partial := recoveryItem("snapshot-partial")
	intended := recoveryItem("ow|en|")
	snapshot := partial
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationCreate {
			a.setItem(partial)
			return &PartialMutationError{Err: boom, Residual: &snapshot}
		}
		return nil
	}
	w.setInspectHook(func(n int) error {
		switch n {
		case 3:
			a.setItem(intended)
			return inspectBoom
		case 4:
			return inspectBoom
		}
		return nil
	})
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || !errors.Is(err, inspectBoom) || !errors.Is(err, ErrPrecondition) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, inspectBoom, ErrPrecondition and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 1 || items[0] != intended {
		t.Fatalf("live after two-failure snapshot mismatch = %+v, want preserved %+v", items, intended)
	}
	if log := a.mutationLog(); len(log) != 0 {
		t.Fatalf("two-failure snapshot mismatch wrote to intended-valued third-party item: %+v", log)
	}
	if entries := recoveryOwnershipEntries(t, stateDir); len(entries) != 0 {
		t.Fatalf("two-failure snapshot mismatch claimed third-party item: %+v", entries)
	}
	if !hasFinding(res.Blockers, CodeUnownedItem, "openwith") {
		t.Fatalf("two-failure snapshot mismatch blockers = %+v, want unownedItem", res.Blockers)
	}
}

func TestSnapshotBoundFrozenProofMismatchVsIntended(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	plan := mustPlan(t, m, recoveryDesired())
	w.resetInspects()
	boom := errors.New("boom-partial-create")
	inspectBoom := errors.New("inspect-transient")
	partial := recoveryItem("snapshot-partial")
	intended := recoveryItem("ow|en|")
	snapshot := partial
	var attestation *PartialMutationError
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationCreate {
			a.setItem(partial)
			attestation = &PartialMutationError{Err: boom, Residual: &snapshot}
			return attestation
		}
		return nil
	}
	w.setInspectHook(func(n int) error {
		if n == 3 {
			// Mutate the error's residual pointers and live value to the
			// strict intended target. The proof was frozen at failure time as
			// snapshot-partial, which differs from both.
			snapshot = intended
			if attestation != nil {
				attestation.Residual = &intended
			}
			a.setItem(intended)
			return inspectBoom
		}
		return nil
	})
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || !errors.Is(err, inspectBoom) || !errors.Is(err, ErrPrecondition) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, inspectBoom, ErrPrecondition and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 1 || items[0] != intended {
		t.Fatalf("live after frozen-proof mismatch = %+v, want preserved %+v", items, intended)
	}
	if log := a.mutationLog(); len(log) != 0 {
		t.Fatalf("frozen proof mismatch wrote to third-party intended value: %+v", log)
	}
	if entries := recoveryOwnershipEntries(t, stateDir); len(entries) != 0 {
		t.Fatalf("frozen proof mismatch claimed third-party intended value: %+v", entries)
	}
	if !hasFinding(res.Blockers, CodeUnownedItem, "openwith") {
		t.Fatalf("frozen proof mismatch blockers = %+v, want unownedItem", res.Blockers)
	}
}

func TestSnapshotBoundCurrentPreStateRetainsClaimWithoutConflict(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	base := recoveryItem("ow|en|")
	a.setCompileOverride(base)
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	mustApply(t, m, mustPlan(t, m, recoveryDesired()))
	a.setCompileOverride(recoveryItem("ow|zh-Hans|"))
	plan := mustPlan(t, m, Desired{OpenWith: true, Language: LanguageChineseSimplified})
	a.resetLog()
	w.resetInspects()
	boom := errors.New("boom-partial-update")
	inspectBoom := errors.New("inspect-transient")
	partial := recoveryItem("snapshot-partial")
	snapshot := partial
	var once sync.Once
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op != MutationUpdate {
			return nil
		}
		first := false
		once.Do(func() {
			first = true
			a.setItem(partial)
		})
		if first {
			return &PartialMutationError{Err: boom, Residual: &snapshot}
		}
		return nil
	}
	w.setInspectHook(func(n int) error {
		if n == 3 {
			// The item is back in its pre-state by the first successful
			// observation; there is no residual to attribute or claim.
			a.setItem(base)
			return inspectBoom
		}
		return nil
	})
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || !errors.Is(err, inspectBoom) || errors.Is(err, ErrPrecondition) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, inspectBoom only and incomplete", err, res.Complete)
	}
	got, ok := a.liveItem(ComponentOpenWith, "openwith")
	if !ok || got != base {
		t.Fatalf("live after pre-state observation = %+v present=%v, want base", got, ok)
	}
	if log := a.mutationLog(); len(log) != 0 {
		t.Fatalf("pre-state observation caused writes: %+v", log)
	}
	entries := recoveryOwnershipEntries(t, stateDir)
	if len(entries) != 1 || entries[0].Fingerprint != itemFingerprint(base) {
		t.Fatalf("ownership after pre-state observation = %+v, want original base claim", entries)
	}
	if len(res.Blockers) != 0 {
		t.Fatalf("pre-state observation unexpectedly reported blockers: %+v", res.Blockers)
	}
}

func TestNoSnapshotBoolAttestationAndStrictIntendedStillAttribute(t *testing.T) {
	t.Run("bool-only", func(t *testing.T) {
		ctx := context.Background()
		a := newFakeAdapter()
		a.setCompileOverride(recoveryItem("ow|en|"))
		w := &observationInspectAdapter{fakeAdapter: a}
		m, stateDir := newObservationManager(t, w)
		plan := mustPlan(t, m, recoveryDesired())
		boom := errors.New("boom")
		partial := recoveryItem("bool-partial")
		a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
			if mu.Op == MutationCreate {
				a.setItem(partial)
				return &PartialMutationError{Err: boom}
			}
			return nil
		}
		res, err := m.Apply(ctx, plan, confirmFor(plan))
		if !errors.Is(err, boom) || errors.Is(err, ErrPrecondition) || res.Complete {
			t.Fatalf("Apply error=%v complete=%v, want boom only and incomplete", err, res.Complete)
		}
		if items := a.snapshot().Items; len(items) != 0 {
			t.Fatalf("bool-only residual = %+v, want compensated", items)
		}
		if _, ok := stateBytes(t, stateDir); ok {
			t.Fatal("bool-only compensation wrote state")
		}
	})
	t.Run("strict-intended-no-snapshot", func(t *testing.T) {
		ctx := context.Background()
		a := newFakeAdapter()
		a.setCompileOverride(recoveryItem("ow|en|"))
		w := &observationInspectAdapter{fakeAdapter: a}
		m, stateDir := newObservationManager(t, w)
		plan := mustPlan(t, m, recoveryDesired())
		ioErr := errors.New("io")
		a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
			if mu.Op == MutationCreate {
				a.setItem(mu.Item)
				return ioErr
			}
			return nil
		}
		res, err := m.Apply(ctx, plan, confirmFor(plan))
		if !errors.Is(err, ioErr) || errors.Is(err, ErrPrecondition) || res.Complete {
			t.Fatalf("Apply error=%v complete=%v, want ioErr only and incomplete", err, res.Complete)
		}
		if items := a.snapshot().Items; len(items) != 0 {
			t.Fatalf("strict-intended residual = %+v, want compensated", items)
		}
		if _, ok := stateBytes(t, stateDir); ok {
			t.Fatal("strict-intended compensation wrote state")
		}
	})
}

func TestSnapshotBoundCanceledApplyStillRecovers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	plan := mustPlan(t, m, recoveryDesired())
	w.resetInspects()
	boom := errors.New("boom-partial-create")
	inspectBoom := errors.New("inspect-transient")
	partial := recoveryItem("snapshot-partial")
	snapshot := partial
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationCreate {
			cancel()
			a.setItem(partial)
			return &PartialMutationError{Err: boom, Residual: &snapshot}
		}
		return nil
	}
	w.setInspectHook(func(n int) error {
		if n == 3 {
			return inspectBoom
		}
		return nil
	})
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || !errors.Is(err, inspectBoom) || !errors.Is(err, context.Canceled) || errors.Is(err, ErrPrecondition) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, inspectBoom, context.Canceled and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("cancelled snapshot match did not compensate residual: %+v", items)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("state file written after cancelled snapshot compensation")
	}
}

func TestSnapshotBoundDeleteAbsenceStillReleasesClaim(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	mustApply(t, m, mustPlan(t, m, recoveryDesired()))
	cleanup := mustCleanupPlan(t, m)
	a.resetLog()
	boom := errors.New("delete-failed-after-removal")
	snapshot := recoveryItem("irrelevant-present-snapshot")
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationDelete {
			a.removeItem(mu.Item.Component, mu.Item.ID)
			return &PartialMutationError{Err: boom, Residual: &snapshot}
		}
		return nil
	}
	res, err := m.Cleanup(ctx, cleanup, confirmFor(cleanup))
	if !errors.Is(err, boom) || errors.Is(err, ErrPrecondition) || res.Complete {
		t.Fatalf("Cleanup error=%v complete=%v, want boom only and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("items after snapshot-bound delete absence = %+v, want deleted", items)
	}
	if entries := recoveryOwnershipEntries(t, stateDir); len(entries) != 0 {
		t.Fatalf("ownership after snapshot-bound delete absence = %+v, want claim released", entries)
	}
}
