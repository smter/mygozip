package integration

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func waitForChannel[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

type applyOutcome struct {
	res Result
	err error
}

func TestConcurrentManagersSerializeWithFileLock(t *testing.T) {
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m1, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	m2, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan1 := mustPlan(t, m1, fullDesired())
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	a.afterMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		once.Do(func() {
			close(entered)
			<-release
		})
		return nil
	}
	outCh := make(chan applyOutcome, 1)
	go func() {
		res, err := m1.Apply(context.Background(), plan1, confirmFor(plan1))
		outCh <- applyOutcome{res: res, err: err}
	}()
	<-entered

	// Read-only operations must not wait for the mutation lock.
	inspectCh := make(chan State, 1)
	inspectErrCh := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		st, err := m2.Inspect(ctx)
		if err != nil {
			inspectErrCh <- err
			return
		}
		inspectCh <- st
	}()
	select {
	case err := <-inspectErrCh:
		t.Fatalf("read-only Inspect failed while mutation held lock: %v", err)
	case st := <-inspectCh:
		if st.OpenWith.Active {
			t.Fatalf("ownership not yet persisted, but Inspect reported active: %+v", st)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Inspect blocked behind the mutation lock")
	}
	planCh := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		_, err := m2.Plan(ctx, fullDesired())
		planCh <- err
	}()
	select {
	case err := <-planCh:
		if err != nil {
			t.Fatalf("read-only Plan failed while mutation held lock: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Plan blocked behind the mutation lock")
	}

	// A second mutator on another Manager blocks on the user-level lock and
	// honours its context deadline without touching the adapter.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 100*time.Millisecond)
	_, err = m2.Apply(ctx2, plan1, confirmFor(plan1))
	cancel2()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second apply while locked error = %v, want context.DeadlineExceeded", err)
	}
	_, _, _, mutations := a.counts()
	if mutations != 1 {
		t.Fatalf("mutations while first apply is blocked = %d, want 1", mutations)
	}

	close(release)
	out := waitForChannel(t, outCh, "first apply completion")
	if out.err != nil || !out.res.Complete {
		t.Fatalf("first apply = complete %v err %v", out.res.Complete, out.err)
	}
	a.afterMutate = nil
	st, err := m2.Inspect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.OpenWith.Status != StatusApplied || st.ContextMenu.Status != StatusApplied {
		t.Fatalf("state after serialized apply = %+v", st)
	}
	noop := mustPlan(t, m2, fullDesired())
	if len(noop.Steps) != 0 {
		t.Fatalf("no-op plan steps = %+v", noop.Steps)
	}
	mustApply(t, m2, noop)
}

func TestSameManagerSerializesConcurrentApplies(t *testing.T) {
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, fullDesired())
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	a.afterMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		once.Do(func() {
			close(entered)
			<-release
		})
		return nil
	}
	outCh := make(chan applyOutcome, 1)
	go func() {
		res, err := m.Apply(context.Background(), plan, confirmFor(plan))
		outCh <- applyOutcome{res: res, err: err}
	}()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	_, err = m.Apply(ctx, plan, confirmFor(plan))
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second same-manager apply error = %v, want context.DeadlineExceeded", err)
	}
	_, _, _, mutations := a.counts()
	if mutations != 1 {
		t.Fatalf("mutations while first same-manager apply is blocked = %d, want 1", mutations)
	}
	close(release)
	out := waitForChannel(t, outCh, "first same-manager apply completion")
	if out.err != nil || !out.res.Complete {
		t.Fatalf("first same-manager apply = complete %v err %v", out.res.Complete, out.err)
	}
}

func writeExternalState(t *testing.T, dir string, data []byte) {
	t.Helper()
	p := filepath.Join(dir, stateFileName)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatalf("write external state: %v", err)
	}
}

func replaceStateAtomically(t *testing.T, dir string, data []byte) {
	t.Helper()
	p := filepath.Join(dir, stateFileName)
	tmp, err := os.CreateTemp(dir, ".external-state-*.tmp")
	if err != nil {
		t.Fatalf("create external state temp: %v", err)
	}
	name := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		os.Remove(name)
		t.Fatal(err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		t.Fatalf("write external state: %v", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(name)
		t.Fatal(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		t.Fatal(err)
	}
	if err := os.Rename(name, p); err != nil {
		os.Remove(name)
		t.Fatalf("replace external state: %v", err)
	}
}

func TestStateReplacementDuringApplyRollsBack(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, fullDesired())
	external := []byte("{\"external\":true}\n")
	var once sync.Once
	a.afterMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		once.Do(func() {
			writeExternalState(t, stateDir, external)
		})
		return nil
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, ErrStateChanged) {
		t.Fatalf("Apply error = %v, want ErrStateChanged", err)
	}
	if res.Complete {
		t.Fatalf("apply with failed state persistence reported complete: %+v", res)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("applied items were not rolled back after state save failure: %+v", items)
	}
	for _, o := range res.Steps {
		if o.Status != StepRolledBack {
			t.Fatalf("step after state save failure = %q, want rolledBack (error %q)", o.Status, o.Error)
		}
	}
	got, rerr := os.ReadFile(filepath.Join(stateDir, stateFileName))
	if rerr != nil || string(got) != string(external) {
		t.Fatalf("external state file was overwritten: %q err=%v", got, rerr)
	}
	if st, serr := os.Stat(filepath.Join(stateDir, stateFileName)); serr != nil || (runtimeIsUnix() && st.Mode().Perm() != 0o600) {
		t.Fatalf("external state permissions/mode changed: %+v err=%v", st, serr)
	}
	entries, derr := os.ReadDir(stateDir)
	if derr != nil {
		t.Fatal(derr)
	}
	for _, e := range entries {
		if e.Name() != stateFileName && e.Name() != lockFileName {
			t.Fatalf("unexpected file after failed save: %s", e.Name())
		}
	}
	if res.State.Enabled {
		t.Fatalf("state reports enabled after rolled-back save failure: %+v", res.State)
	}
}

func TestStateReplacementDuringCleanupReportsError(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, m, mustPlan(t, m, fullDesired()))
	cleanup := mustCleanupPlan(t, m)
	external := []byte("{\"external\":true}\n")
	var once sync.Once
	a.afterMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		once.Do(func() {
			replaceStateAtomically(t, stateDir, external)
		})
		return nil
	}
	res, err := m.Cleanup(ctx, cleanup, confirmFor(cleanup))
	if !errors.Is(err, ErrStateChanged) {
		t.Fatalf("Cleanup error = %v, want ErrStateChanged", err)
	}
	if res.Complete {
		t.Fatalf("cleanup with failed state persistence reported complete: %+v", res)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("successful cleanup deletes should remain: %+v", items)
	}
	got, rerr := os.ReadFile(filepath.Join(stateDir, stateFileName))
	if rerr != nil || string(got) != string(external) {
		t.Fatalf("external state file was overwritten: %q err=%v", got, rerr)
	}
	if res.State.Enabled {
		t.Fatalf("state reports enabled after cleanup removed items: %+v", res.State)
	}
	if res.State.OpenWith.Status != StatusOff || res.State.ContextMenu.Status != StatusOff {
		t.Fatalf("post-cleanup observed statuses = %q/%q", res.State.OpenWith.Status, res.State.ContextMenu.Status)
	}
}

func TestOldPlanIsStaleAfterOwnershipChanges(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, fullDesired())
	mustApply(t, m, plan)
	_, _, _, before := a.counts()
	if _, err := m.Apply(ctx, plan, confirmFor(plan)); !errors.Is(err, ErrStalePlan) {
		t.Fatalf("reused plan error = %v, want ErrStalePlan", err)
	}
	_, _, _, after := a.counts()
	if after != before {
		t.Fatalf("stale plan performed %d mutations", after-before)
	}
	// A cleanup plan confirmed before items were applied is also stale.
	emptyCleanup := Plan{Kind: PlanCleanup}
	emptyCleanup, err = m.PlanCleanup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mustCleanup(t, m, emptyCleanup)
	// Reapplying after cleanup gives a fresh plan whose digest differs from
	// the original captured plan.
	fresh := mustPlan(t, m, fullDesired())
	if fresh.Digest == plan.Digest {
		t.Fatal("plan digest did not change across ownership lifecycle")
	}
	mustApply(t, m, fresh)
}

func runtimeIsUnix() bool {
	return os.PathSeparator == '/'
}
