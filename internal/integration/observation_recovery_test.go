package integration

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// observationInspectAdapter adds an erroring Inspect hook and a resettable
// call counter to the in-memory fake adapter for transient-observation tests.
type observationInspectAdapter struct {
	*fakeAdapter
	mu           sync.Mutex
	inspectCalls int
	inspectHook  func(n int) error
}

func (a *observationInspectAdapter) Inspect(ctx context.Context) (Snapshot, error) {
	a.mu.Lock()
	a.inspectCalls++
	n := a.inspectCalls
	hook := a.inspectHook
	a.mu.Unlock()
	if hook != nil {
		if err := hook(n); err != nil {
			return Snapshot{}, err
		}
	}
	return a.fakeAdapter.Inspect(ctx)
}

func (a *observationInspectAdapter) resetInspects() {
	a.mu.Lock()
	a.inspectCalls = 0
	a.mu.Unlock()
}

func (a *observationInspectAdapter) inspectCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.inspectCalls
}

func (a *observationInspectAdapter) setInspectHook(hook func(n int) error) {
	a.mu.Lock()
	a.inspectHook = hook
	a.mu.Unlock()
}

func newObservationManager(t *testing.T, w *observationInspectAdapter) (*Manager, string) {
	t.Helper()
	stateDir := filepath.Join(t.TempDir(), "state")
	m, err := New(w, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	return m, stateDir
}

func TestTransientInspectFailureAttestedPartialCreateRecovers(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	plan := mustPlan(t, m, recoveryDesired())
	w.resetInspects()
	boom := errors.New("boom-partial-create")
	inspectBoom := errors.New("inspect-after-failed-create")
	partial := recoveryItem("partial-attested")
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationCreate {
			a.setItem(partial)
			return &PartialMutationError{Err: boom}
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
	if !errors.Is(err, boom) || !errors.Is(err, inspectBoom) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, inspectBoom and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("attested partial create residual after transient inspect failure = %+v, want compensated", items)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("state file written after fully compensated partial create")
	}
	if res.Steps[0].Status != StepFailed {
		t.Fatalf("failed mutation status = %q, want failed", res.Steps[0].Status)
	}
}

func TestTransientInspectFailureAttestedPartialUpdateRecovers(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	base := recoveryItem("ow|en|")
	a.setCompileOverride(base)
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	mustApply(t, m, mustPlan(t, m, recoveryDesired()))
	a.setCompileOverride(recoveryItem("ow|zh-Hans|"))
	plan := mustPlan(t, m, Desired{OpenWith: true, Language: LanguageChineseSimplified})
	w.resetInspects()
	boom := errors.New("boom-partial-update")
	inspectBoom := errors.New("inspect-after-failed-update")
	partial := recoveryItem("partial-update")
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
			return &PartialMutationError{Err: boom}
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
	if !errors.Is(err, boom) || !errors.Is(err, inspectBoom) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, inspectBoom and incomplete", err, res.Complete)
	}
	got, ok := a.liveItem(ComponentOpenWith, "openwith")
	if !ok || got != base {
		t.Fatalf("live item after transient update recovery = %+v (present=%v), want restored %+v", got, ok, base)
	}
	entries := recoveryOwnershipEntries(t, stateDir)
	if len(entries) != 1 || entries[0].Fingerprint != itemFingerprint(base) {
		t.Fatalf("ownership after transient update recovery = %+v, want old claim", entries)
	}
	if res.Steps[0].Status != StepFailed {
		t.Fatalf("failed mutation status = %q, want failed", res.Steps[0].Status)
	}
}

func TestTransientInspectFailureStrictIntendedCreateRecovers(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	plan := mustPlan(t, m, recoveryDesired())
	w.resetInspects()
	ioErr := errors.New("io-after-writing-intended")
	inspectBoom := errors.New("inspect-transient")
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationCreate {
			a.setItem(mu.Item)
			return ioErr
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
	if !errors.Is(err, ioErr) || !errors.Is(err, inspectBoom) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want ioErr, inspectBoom and incomplete", err, res.Complete)
	}
	if errors.Is(err, ErrPrecondition) {
		t.Fatalf("strict intended recovery reported a third-party conflict: %v", err)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("strict-intended create residual = %+v, want compensated", items)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("state file written after strict-intended create compensation")
	}
}

func TestTwoInspectFailuresThenFinalObservationCompensates(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	plan := mustPlan(t, m, recoveryDesired())
	w.resetInspects()
	boom := errors.New("boom-partial-create")
	inspectBoom := errors.New("inspect-unavailable")
	partial := recoveryItem("partial-attested")
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationCreate {
			a.setItem(partial)
			return &PartialMutationError{Err: boom}
		}
		return nil
	}
	w.setInspectHook(func(n int) error {
		if n == 3 || n == 4 {
			return inspectBoom
		}
		return nil
	})
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || !errors.Is(err, inspectBoom) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, inspectBoom and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("residual after final-observation reattribution = %+v, want compensated", items)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("state file written after final-observation compensation")
	}
}

func TestTwoInspectFailuresThenFinalObservationRecordsRetryableClaim(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	mustApply(t, m, mustPlan(t, m, recoveryDesired()))
	a.setCompileOverride(recoveryItem("ow|zh-Hans|"))
	plan := mustPlan(t, m, Desired{OpenWith: true, Language: LanguageChineseSimplified})
	w.resetInspects()
	boom := errors.New("boom-partial-update")
	compBoom := errors.New("compensation-update-boom")
	inspectBoom := errors.New("inspect-unavailable")
	partial := recoveryItem("partial-update")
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
			return &PartialMutationError{Err: boom}
		}
		return compBoom
	}
	w.setInspectHook(func(n int) error {
		if n == 3 || n == 4 {
			return inspectBoom
		}
		return nil
	})
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || !errors.Is(err, inspectBoom) || !errors.Is(err, ErrRollbackFailed) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, inspectBoom, ErrRollbackFailed and incomplete", err, res.Complete)
	}
	entries := recoveryOwnershipEntries(t, stateDir)
	if len(entries) != 1 || entries[0].ID != partial.ID || entries[0].Fingerprint != itemFingerprint(partial) {
		t.Fatalf("ownership after final-observation claim = %+v, want observed partial fingerprint", entries)
	}
	cp := mustCleanupPlan(t, m)
	if len(cp.Steps) != 1 || cp.Steps[0].Op != StepDelete || cp.Steps[0].Item != partial {
		t.Fatalf("cleanup plan after final-observation claim = %+v", cp.Steps)
	}
	w.setInspectHook(nil)
	a.beforeMutate = nil
	mustCleanup(t, m, cp)
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("residual item after cleanup = %+v", items)
	}
	if entries := recoveryOwnershipEntries(t, stateDir); len(entries) != 0 {
		t.Fatalf("ownership entries after cleanup = %+v", entries)
	}
}

func TestPersistentInspectFailureReportsUnknownWithoutClaim(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	plan := mustPlan(t, m, recoveryDesired())
	w.resetInspects()
	boom := errors.New("boom-partial-create")
	inspectBoom := errors.New("inspect-persistent-failure")
	partial := recoveryItem("partial-attested")
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationCreate {
			a.setItem(partial)
			return &PartialMutationError{Err: boom}
		}
		return nil
	}
	w.setInspectHook(func(n int) error {
		if n >= 3 {
			return inspectBoom
		}
		return nil
	})
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || !errors.Is(err, inspectBoom) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, inspectBoom and incomplete", err, res.Complete)
	}
	if calls := w.inspectCount(); calls > 6 {
		t.Fatalf("post-failure observation retries were unbounded: %d Inspect calls", calls)
	}
	if !strings.Contains(err.Error(), "residual state is unknown") || !strings.Contains(err.Error(), "manual inspection required") {
		t.Fatalf("Apply error does not report unknown residual clearly: %v", err)
	}
	if items := a.snapshot().Items; len(items) != 1 || items[0] != partial {
		t.Fatalf("live residual changed during persistent observation failure: %+v", items)
	}
	if log := a.mutationLog(); len(log) != 0 {
		t.Fatalf("persistent observation failure wrote to the item: %+v", log)
	}
	if entries := recoveryOwnershipEntries(t, stateDir); len(entries) != 0 {
		t.Fatalf("persistent observation failure claimed unobserved item: %+v", entries)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("state file created for an unobserved residual")
	}
	if res.Steps[0].Status != StepFailed {
		t.Fatalf("failed step status = %q, want failed", res.Steps[0].Status)
	}
	w.setInspectHook(nil)
	if cp := mustCleanupPlan(t, m); len(cp.Steps) != 0 {
		t.Fatalf("cleanup after unknown observation = %+v, want no steps (not claimed)", cp.Steps)
	}
	next := mustPlan(t, m, recoveryDesired())
	if !hasFinding(next.Blockers, CodeUnownedItem, "openwith") {
		t.Fatalf("next Plan blockers = %+v, want unownedItem", next.Blockers)
	}
}

func TestSnapshotBoundAttestationMatchingRecoversTransientFailure(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	plan := mustPlan(t, m, recoveryDesired())
	w.resetInspects()
	boom := errors.New("boom-partial-create")
	inspectBoom := errors.New("inspect-transient")
	partial := recoveryItem("partial-attested")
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
			return inspectBoom
		}
		return nil
	})
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || !errors.Is(err, inspectBoom) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, inspectBoom and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("snapshot-matched residual after transient failure = %+v, want compensated", items)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("state file written after snapshot-matched compensation")
	}
}

func TestSnapshotBoundAttestationRejectsReplacementBeforeObservation(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	plan := mustPlan(t, m, recoveryDesired())
	w.resetInspects()
	boom := errors.New("boom-partial-create")
	inspectBoom := errors.New("inspect-transient")
	partial := recoveryItem("partial-attested")
	third := recoveryItem("third-party-replacement")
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
			// External actor replaces the item before any successful
			// observation of the attested residual.
			a.setItem(third)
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
	if items := a.snapshot().Items; len(items) != 1 || items[0] != third {
		t.Fatalf("third-party item after snapshot mismatch = %+v, want preserved %+v", items, third)
	}
	if log := a.mutationLog(); len(log) != 0 {
		t.Fatalf("snapshot mismatch wrote to third-party item: %+v", log)
	}
	if entries := recoveryOwnershipEntries(t, stateDir); len(entries) != 0 {
		t.Fatalf("snapshot mismatch claimed third-party item: %+v", entries)
	}
	if !hasFinding(res.Blockers, CodeUnownedItem, "openwith") {
		t.Fatalf("snapshot mismatch blockers = %+v, want unownedItem", res.Blockers)
	}
}

func TestBoolAttestationDoesNotClaimLaterReplacement(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	plan := mustPlan(t, m, recoveryDesired())
	w.resetInspects()
	boom := errors.New("boom-partial-create")
	inspectBoom := errors.New("inspect-transient")
	partial := recoveryItem("partial-attested")
	third := recoveryItem("third-party-after-binding")
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		switch mu.Op {
		case MutationCreate:
			a.setItem(partial)
			return &PartialMutationError{Err: boom}
		case MutationDelete:
			// The bool attestation covered the partial value observed once;
			// a later different value is third-party and must not be removed.
			a.setItem(third)
			return nil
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
	if !errors.Is(err, boom) || !errors.Is(err, inspectBoom) || !errors.Is(err, ErrRollbackFailed) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, inspectBoom, ErrRollbackFailed and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 1 || items[0] != third {
		t.Fatalf("later third-party value after bool attestation = %+v, want preserved %+v", items, third)
	}
	if log := a.mutationLog(); len(log) != 0 {
		t.Fatalf("later third-party value was written by rollback: %+v", log)
	}
	if entries := recoveryOwnershipEntries(t, stateDir); len(entries) != 0 {
		t.Fatalf("later third-party value was claimed: %+v", entries)
	}
	if res.Steps[0].Status != StepRollbackFailed {
		t.Fatalf("failed step status = %q, want rollbackFailed", res.Steps[0].Status)
	}
}

func TestCanceledApplyStillRecoversTransientFailedMutation(t *testing.T) {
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
	partial := recoveryItem("partial-attested")
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationCreate {
			cancel()
			a.setItem(partial)
			return &PartialMutationError{Err: boom}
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
	if !errors.Is(err, boom) || !errors.Is(err, inspectBoom) || !errors.Is(err, context.Canceled) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, inspectBoom, context.Canceled and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("cancelled apply did not recover transient attested residual: %+v", items)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("state file written after cancelled apply compensated its residual")
	}
}

func TestTwoInspectFailuresThenFinalStrictIntendedRecovers(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	plan := mustPlan(t, m, recoveryDesired())
	w.resetInspects()
	ioErr := errors.New("io-after-writing-intended")
	inspectBoom := errors.New("inspect-unavailable")
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationCreate {
			a.setItem(mu.Item)
			return ioErr
		}
		return nil
	}
	w.setInspectHook(func(n int) error {
		if n == 3 || n == 4 {
			return inspectBoom
		}
		return nil
	})
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, ioErr) || !errors.Is(err, inspectBoom) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want ioErr, inspectBoom and incomplete", err, res.Complete)
	}
	if errors.Is(err, ErrPrecondition) {
		t.Fatalf("strict intended final recovery reported a third-party conflict: %v", err)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("strict-intended residual after final observation = %+v, want compensated", items)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("state file written after strict-intended final compensation")
	}
}

func TestCleanupTransientInspectFailureResolvesDeletedResidual(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	mustApply(t, m, mustPlan(t, m, recoveryDesired()))
	cp := mustCleanupPlan(t, m)
	w.resetInspects()
	boom := errors.New("delete-failed-after-removal")
	inspectBoom := errors.New("inspect-transient")
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationDelete {
			a.removeItem(mu.Item.Component, mu.Item.ID)
			return boom
		}
		return nil
	}
	w.setInspectHook(func(n int) error {
		if n == 3 {
			return inspectBoom
		}
		return nil
	})
	res, err := m.Cleanup(ctx, cp, confirmFor(cp))
	if !errors.Is(err, boom) || !errors.Is(err, inspectBoom) || res.Complete {
		t.Fatalf("Cleanup error=%v complete=%v, want boom, inspectBoom and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("items after transient cleanup failure = %+v, want deletion kept", items)
	}
	if entries := recoveryOwnershipEntries(t, stateDir); len(entries) != 0 {
		t.Fatalf("ownership after transient cleanup failure = %+v, want claim released for deleted item", entries)
	}
	if res.Steps[0].Status != StepFailed {
		t.Fatalf("cleanup step status = %q, want failed", res.Steps[0].Status)
	}
}

func TestPendingResidualSnapshotIsFrozenAtFailureTime(t *testing.T) {
	ctx := context.Background()
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &observationInspectAdapter{fakeAdapter: a}
	m, stateDir := newObservationManager(t, w)
	plan := mustPlan(t, m, recoveryDesired())
	w.resetInspects()
	boom := errors.New("boom-partial-create")
	inspectBoom := errors.New("inspect-unavailable")
	partial := recoveryItem("partial-attested")
	third := recoveryItem("third-party-at-final")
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
		switch n {
		case 3:
			return inspectBoom
		case 4:
			// Mutate the error's snapshot target and the live item before the
			// final observation. The proof captured at failure time is a value
			// copy and must still be the original partial item, not these later
			// values.
			if attestation != nil {
				snapshot = third
				attestation.Residual = &third
			}
			a.setItem(third)
			return inspectBoom
		}
		return nil
	})
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || !errors.Is(err, inspectBoom) || !errors.Is(err, ErrPrecondition) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, inspectBoom, ErrPrecondition and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 1 || items[0] != third {
		t.Fatalf("item after frozen-snapshot mismatch = %+v, want third-party %+v", items, third)
	}
	if log := a.mutationLog(); len(log) != 0 {
		t.Fatalf("mutable Residual pointer caused a write to third-party item: %+v", log)
	}
	if entries := recoveryOwnershipEntries(t, stateDir); len(entries) != 0 {
		t.Fatalf("mutable Residual pointer claimed third-party item: %+v", entries)
	}
	if !hasFinding(res.Blockers, CodeUnownedItem, "openwith") {
		t.Fatalf("frozen-snapshot mismatch blockers = %+v, want unownedItem", res.Blockers)
	}
}
