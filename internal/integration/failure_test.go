package integration

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestApplyFailureRollsBackVerifiedSteps(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, fullDesired())
	boom := errors.New("boom-at-third-mutation")
	hookCalls := 0
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		hookCalls++
		if hookCalls == 3 {
			return boom
		}
		return nil
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) {
		t.Fatalf("Apply error = %v, want boom", err)
	}
	if errors.Is(err, ErrRollbackFailed) {
		t.Fatalf("Apply unexpectedly reported rollback failure: %v", err)
	}
	if res.Complete {
		t.Fatalf("failed apply reported complete: %+v", res)
	}
	wantStatus := []StepStatus{StepRolledBack, StepRolledBack, StepFailed, StepNotRun, StepNotRun, StepNotRun, StepNotRun, StepNotRun}
	if len(res.Steps) != len(wantStatus) {
		t.Fatalf("result steps = %d, want %d", len(res.Steps), len(wantStatus))
	}
	for i, want := range wantStatus {
		if res.Steps[i].Status != want {
			t.Fatalf("step %d status = %q, want %q (error %q)", i, res.Steps[i].Status, want, res.Steps[i].Error)
		}
	}
	if res.Steps[2].Error == "" {
		t.Fatal("failed step has empty error text")
	}
	log := a.mutationLog()
	if len(log) != 4 {
		t.Fatalf("mutation log = %d entries, want 4: %+v", len(log), log)
	}
	if log[0].Op != MutationCreate || log[1].Op != MutationCreate || log[2].Op != MutationDelete || log[3].Op != MutationDelete {
		t.Fatalf("mutation ops = %+v", log)
	}
	if log[2].Item.ID != plan.Steps[1].Item.ID || log[3].Item.ID != plan.Steps[0].Item.ID {
		t.Fatalf("rollback order is not reverse: %+v", log)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("items remain after rollback: %+v", items)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("ownership state written after fully rolled-back apply")
	}
	if res.State.Enabled || res.State.OpenWith.Status != StatusOff {
		t.Fatalf("state after rollback = %+v", res.State)
	}
	// Retrying with a fresh plan succeeds.
	a.beforeMutate = nil
	mustApply(t, m, mustPlan(t, m, fullDesired()))
}

func TestApplyRollbackFailureKeepsOwnedResidual(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, fullDesired())
	boom := errors.New("boom-second-create")
	rbBoom := errors.New("boom-rollback-delete")
	creates := 0
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationDelete {
			return rbBoom
		}
		creates++
		if creates == 2 {
			return boom
		}
		return nil
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || !errors.Is(err, ErrRollbackFailed) {
		t.Fatalf("Apply error = %v, want boom and ErrRollbackFailed", err)
	}
	if !errors.Is(err, rbBoom) {
		t.Fatalf("rollback adapter error not joined into Apply error: %v", err)
	}
	if res.Complete {
		t.Fatalf("failed apply reported complete: %+v", res)
	}
	if res.Steps[0].Status != StepRollbackFailed || res.Steps[1].Status != StepFailed || res.Steps[2].Status != StepNotRun {
		t.Fatalf("step statuses = %q/%q/%q", res.Steps[0].Status, res.Steps[1].Status, res.Steps[2].Status)
	}
	if res.Steps[0].Error == "" {
		t.Fatal("rollbackFailed step has no diagnostic error")
	}
	items := a.snapshot().Items
	if len(items) != 1 || items[0] != plan.Steps[0].Item {
		t.Fatalf("residual items = %+v, want first created item", items)
	}
	st := parseStateFile(t, stateDir)
	if len(st.Entries) != 1 || st.Entries[0].ID != plan.Steps[0].Item.ID || st.Entries[0].Fingerprint != itemFingerprint(plan.Steps[0].Item) {
		t.Fatalf("residual ownership entries = %+v", st.Entries)
	}
	if st.AppVersion != "1.3.0" || st.ManifestVersion != "manifest-1" {
		t.Fatalf("residual state metadata = %+v", st)
	}
	if res.State.OpenWith.Status != StatusApplied || !res.State.OpenWith.Active {
		t.Fatalf("state after residual rollback failure = %+v", res.State)
	}
	// The recorded residual can be cleaned in a retry.
	a.beforeMutate = nil
	cleanup := mustCleanupPlan(t, m)
	if len(cleanup.Steps) != 1 || cleanup.Steps[0].Item.ID != plan.Steps[0].Item.ID {
		t.Fatalf("cleanup for residual = %+v", cleanup.Steps)
	}
	mustCleanup(t, m, cleanup)
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("residual item not cleaned: %+v", items)
	}
	if st := parseStateFile(t, stateDir); len(st.Entries) != 0 {
		t.Fatalf("residual ownership entries remain: %+v", st.Entries)
	}
}

func TestApplyRollbackConflictPreservesThirdPartyValue(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, fullDesired())
	boom := errors.New("boom-unexpected-live-value")
	const third = "THIRD-PARTY-DURING-ROLLBACK"
	var first Item
	calls := 0
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		calls++
		if calls == 1 {
			first = mu.Item
			return nil
		}
		if calls == 2 {
			// Another actor changes the first created item before this step
			// fails; rollback must not overwrite the new value.
			a.setItem(Item{Component: first.Component, ID: first.ID, Value: third})
			return boom
		}
		return nil
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || !errors.Is(err, ErrRollbackFailed) {
		t.Fatalf("Apply error = %v, want boom and ErrRollbackFailed", err)
	}
	if res.Complete {
		t.Fatalf("failed apply reported complete: %+v", res)
	}
	if res.Steps[0].Status != StepRollbackFailed || res.Steps[1].Status != StepFailed || res.Steps[2].Status != StepNotRun {
		t.Fatalf("step statuses = %q/%q/%q", res.Steps[0].Status, res.Steps[1].Status, res.Steps[2].Status)
	}
	item, ok := a.liveItem(first.Component, first.ID)
	if !ok || item.Value != third {
		t.Fatalf("third-party value was not preserved: %+v (ok=%v)", item, ok)
	}
	log := a.mutationLog()
	if len(log) != 1 || log[0].Op != MutationCreate {
		t.Fatalf("rollback must not mutate a third-party-changed item; log = %+v", log)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("conflicting third-party item was claimed in ownership state")
	}
	if items := a.snapshot().Items; len(items) != 1 || items[0].Value != third {
		t.Fatalf("remaining items = %+v", items)
	}
}

func TestApplyCancellationRollsBack(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, fullDesired())
	var once sync.Once
	a.afterMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		once.Do(cancel)
		return nil
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Apply error = %v, want context.Canceled", err)
	}
	if res.Complete {
		t.Fatalf("cancelled apply reported complete: %+v", res)
	}
	if res.Steps[0].Status != StepRolledBack {
		t.Fatalf("cancelled step status = %q, want rolledBack", res.Steps[0].Status)
	}
	for i := 1; i < len(res.Steps); i++ {
		if res.Steps[i].Status != StepNotRun {
			t.Fatalf("step %d status = %q, want notRun", i, res.Steps[i].Status)
		}
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("items remain after cancelled apply rollback: %+v", items)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("state file created after cancelled apply rollback")
	}
	log := a.mutationLog()
	if len(log) != 2 || log[0].Op != MutationCreate || log[1].Op != MutationDelete {
		t.Fatalf("mutation log after cancel = %+v, want create then compensating delete", log)
	}
	// Retry after cancellation succeeds.
	a.afterMutate = nil
	mustApply(t, m, mustPlan(t, m, fullDesired()))
}

func TestCleanupFailureContinuesAndRetryCompletes(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, m, mustPlan(t, m, fullDesired()))
	cleanup := mustCleanupPlan(t, m)
	if len(cleanup.Steps) != 8 {
		t.Fatalf("cleanup steps = %d, want 8", len(cleanup.Steps))
	}
	boom := errors.New("boom-delete-clsid")
	failed := false
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationDelete && mu.Item.ID == "menu:clsid" && !failed {
			failed = true
			return boom
		}
		return nil
	}
	res, err := m.Cleanup(ctx, cleanup, confirmFor(cleanup))
	if !errors.Is(err, boom) {
		t.Fatalf("Cleanup error = %v, want boom", err)
	}
	if res.Complete {
		t.Fatalf("cleanup with failed step reported complete: %+v", res)
	}
	if len(res.Steps) != 8 {
		t.Fatalf("result steps = %d", len(res.Steps))
	}
	applied, failedCount := 0, 0
	for _, o := range res.Steps {
		switch o.Status {
		case StepApplied:
			applied++
		case StepFailed:
			failedCount++
			if o.Step.Item.ID != "menu:clsid" {
				t.Fatalf("unexpected failed cleanup step: %+v", o)
			}
		default:
			t.Fatalf("unexpected cleanup step status: %+v", o)
		}
	}
	if applied != 7 || failedCount != 1 {
		t.Fatalf("cleanup statuses applied=%d failed=%d, want 7/1", applied, failedCount)
	}
	items := a.snapshot().Items
	if len(items) != 1 || items[0].ID != "menu:clsid" {
		t.Fatalf("items after partial cleanup = %+v", items)
	}
	st := parseStateFile(t, stateDir)
	if len(st.Entries) != 1 || st.Entries[0].ID != "menu:clsid" {
		t.Fatalf("ownership after partial cleanup = %+v", st.Entries)
	}
	// Retry: hook removed, the remaining owned item is deleted.
	a.beforeMutate = nil
	retry := mustCleanupPlan(t, m)
	if len(retry.Steps) != 1 || retry.Steps[0].Item.ID != "menu:clsid" {
		t.Fatalf("retry cleanup plan = %+v", retry.Steps)
	}
	mustCleanup(t, m, retry)
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("items remain after cleanup retry: %+v", items)
	}
	if st := parseStateFile(t, stateDir); len(st.Entries) != 0 {
		t.Fatalf("ownership remains after cleanup retry: %+v", st.Entries)
	}
}

func TestCleanupCancellationKeepsCompletedDeletes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, m, mustPlan(t, m, fullDesired()))
	cleanup := mustCleanupPlan(t, m)
	var once sync.Once
	a.afterMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		once.Do(cancel)
		return nil
	}
	res, err := m.Cleanup(ctx, cleanup, confirmFor(cleanup))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Cleanup error = %v, want context.Canceled", err)
	}
	if res.Complete {
		t.Fatalf("cancelled cleanup reported complete: %+v", res)
	}
	if res.Steps[0].Status != StepApplied {
		t.Fatalf("first cleanup step status = %q, want applied", res.Steps[0].Status)
	}
	for i := 1; i < len(res.Steps); i++ {
		if res.Steps[i].Status != StepNotRun {
			t.Fatalf("step %d status = %q, want notRun", i, res.Steps[i].Status)
		}
	}
	if items := a.snapshot().Items; len(items) != 7 {
		t.Fatalf("items after cancelled cleanup = %d, want 7", len(items))
	}
	st := parseStateFile(t, stateDir)
	if len(st.Entries) != 7 {
		t.Fatalf("ownership after cancelled cleanup = %d, want 7", len(st.Entries))
	}
	if len(st.Entries) == 0 {
		t.Fatal("cancelled cleanup lost ownership tracking")
	}
	// Retry removes the remaining seven.
	a.afterMutate = nil
	retry := mustCleanupPlan(t, m)
	if len(retry.Steps) != 7 {
		t.Fatalf("retry cleanup steps = %d, want 7", len(retry.Steps))
	}
	mustCleanup(t, m, retry)
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("items remain after cleanup retry: %+v", items)
	}
	if st := parseStateFile(t, stateDir); len(st.Entries) != 0 {
		t.Fatalf("ownership remains after cleanup retry: %+v", st.Entries)
	}
}

func TestPostconditionMismatchIsReportedWithoutClaim(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, fullDesired())
	var once sync.Once
	a.afterMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		once.Do(func() {
			// Simulate an adapter that reports success but leaves the item in
			// its pre-state (undo its own write).
			a.removeItem(mu.Item.Component, mu.Item.ID)
		})
		return nil
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, ErrPrecondition) {
		t.Fatalf("Apply error = %v, want ErrPrecondition for postcondition mismatch", err)
	}
	if errors.Is(err, ErrRollbackFailed) {
		t.Fatalf("no-op step should not be reported as rollback failure: %v", err)
	}
	if res.Complete {
		t.Fatalf("failed apply reported complete: %+v", res)
	}
	if res.Steps[0].Status != StepFailed || res.Steps[1].Status != StepNotRun {
		t.Fatalf("step statuses = %q/%q, want failed/notRun", res.Steps[0].Status, res.Steps[1].Status)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("items remain after no-op verification failure: %+v", items)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("state file created for a no-op failed step")
	}
	log := a.mutationLog()
	if len(log) != 1 || log[0].Op != MutationCreate {
		t.Fatalf("mutation log = %+v, want only the first attempted create", log)
	}
}

func TestInspectFailureAfterMutationKeepsResidualClaim(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, fullDesired())
	verifyBoom := errors.New("verify-inspect-boom")
	var once sync.Once
	a.afterMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		once.Do(func() {
			a.inspectErr = verifyBoom
		})
		return nil
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, verifyBoom) || !errors.Is(err, ErrRollbackFailed) {
		t.Fatalf("Apply error = %v, want verifyBoom and ErrRollbackFailed", err)
	}
	if res.Complete {
		t.Fatalf("apply with failed verification reported complete: %+v", res)
	}
	if res.Steps[0].Status != StepRollbackFailed {
		t.Fatalf("step status = %q, want rollbackFailed", res.Steps[0].Status)
	}
	if items := a.snapshot().Items; len(items) != 1 {
		t.Fatalf("mutation was not attempted or disappeared: %+v", items)
	}
	st := parseStateFile(t, stateDir)
	if len(st.Entries) != 1 || st.Entries[0].Fingerprint != itemFingerprint(res.Steps[0].Step.Item) {
		t.Fatalf("residual claim not recorded while verification was unavailable: %+v", st.Entries)
	}
	if st.AppVersion != "1.0.0" || st.ManifestVersion != "manifest-1" {
		t.Fatalf("residual state metadata = %+v", st)
	}
	// Once inspection works again, the residual claim is visible and cleanup
	// can remove it.
	a.inspectErr = nil
	a.afterMutate = nil
	state, err := m.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect after recovery: %v", err)
	}
	if state.OpenWith.Status != StatusApplied || !state.OpenWith.Active {
		t.Fatalf("state after recovery = %+v", state.OpenWith)
	}
	cleanup := mustCleanupPlan(t, m)
	if len(cleanup.Steps) != 1 {
		t.Fatalf("cleanup plan for residual = %+v", cleanup.Steps)
	}
	mustCleanup(t, m, cleanup)
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("residual item remains after cleanup: %+v", items)
	}
}
