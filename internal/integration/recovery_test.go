package integration

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

// inspectHookAdapter lets a test run a hook at a precise point in the Inspect
// sequence without touching the shared fake adapter.
type inspectHookAdapter struct {
	*fakeAdapter
	mu           sync.Mutex
	inspectCalls int
	onInspect    func(int)
}

func (a *inspectHookAdapter) Inspect(ctx context.Context) (Snapshot, error) {
	a.mu.Lock()
	a.inspectCalls++
	n := a.inspectCalls
	hook := a.onInspect
	a.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	return a.fakeAdapter.Inspect(ctx)
}

func recoveryDesired() Desired {
	return Desired{OpenWith: true, Language: LanguageEnglish}
}

func recoveryItem(value string) Item {
	return Item{Component: ComponentOpenWith, ID: "openwith", Value: value}
}

func recoveryDirEntries(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

func recoveryOwnershipEntries(t *testing.T, dir string) []ownedEntry {
	t.Helper()
	if _, ok := stateBytes(t, dir); !ok {
		return nil
	}
	return parseStateFile(t, dir).Entries
}

func recoverySwapStateDir(t *testing.T, stateDir, moved string) {
	t.Helper()
	if err := os.Rename(stateDir, moved); err != nil {
		t.Fatalf("rename state dir: %v", err)
	}
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatalf("replace state dir: %v", err)
	}
}

func TestApplyStateDirSwapRollsBackAndDoesNotPersist(t *testing.T) {
	ctx := context.Background()
	parent := t.TempDir()
	stateDir := filepath.Join(parent, "state")
	moved := filepath.Join(parent, "state-moved")
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, recoveryDesired())
	var once sync.Once
	a.afterMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		once.Do(func() { recoverySwapStateDir(t, stateDir, moved) })
		return nil
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, ErrStateChanged) {
		t.Fatalf("Apply error = %v, want ErrStateChanged", err)
	}
	if res.Complete {
		t.Fatalf("Apply with swapped state directory reported complete: %+v", res)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("Apply did not roll back its item: %+v", items)
	}
	if names := recoveryDirEntries(t, stateDir); len(names) != 0 {
		t.Fatalf("canonical replacement state directory was written: %v", names)
	}
	if _, statErr := os.Stat(filepath.Join(moved, stateFileName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("ownership state was persisted into the moved directory: %v", statErr)
	}
	if res.Steps[0].Status != StepRolledBack {
		t.Fatalf("swapped step status = %q, want rolledBack", res.Steps[0].Status)
	}
}

func TestApplyStateDirSwapDuringUpdateRestoresPriorItem(t *testing.T) {
	ctx := context.Background()
	parent := t.TempDir()
	stateDir := filepath.Join(parent, "state")
	moved := filepath.Join(parent, "state-moved")
	a := newFakeAdapter()
	base := recoveryItem("ow|en|")
	next := recoveryItem("ow|zh-Hans|")
	a.setCompileOverride(base)
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, m, mustPlan(t, m, recoveryDesired()))
	a.setCompileOverride(next)
	plan := mustPlan(t, m, Desired{OpenWith: true, Language: LanguageChineseSimplified})
	var once sync.Once
	a.afterMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		once.Do(func() { recoverySwapStateDir(t, stateDir, moved) })
		return nil
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, ErrStateChanged) || res.Complete {
		t.Fatalf("update Apply error=%v complete=%v, want ErrStateChanged and incomplete", err, res.Complete)
	}
	got, ok := a.liveItem(ComponentOpenWith, "openwith")
	if !ok || got != base {
		t.Fatalf("update after swap = %+v (present=%v), want prior item %+v", got, ok, base)
	}
	if names := recoveryDirEntries(t, stateDir); len(names) != 0 {
		t.Fatalf("canonical replacement state directory was written: %v", names)
	}
}

func TestCleanupStateDirSwapKeepsDeletesAndReportsError(t *testing.T) {
	ctx := context.Background()
	parent := t.TempDir()
	stateDir := filepath.Join(parent, "state")
	moved := filepath.Join(parent, "state-moved")
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, m, mustPlan(t, m, recoveryDesired()))
	cleanup := mustCleanupPlan(t, m)
	var once sync.Once
	a.afterMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		once.Do(func() { recoverySwapStateDir(t, stateDir, moved) })
		return nil
	}
	res, err := m.Cleanup(ctx, cleanup, confirmFor(cleanup))
	if !errors.Is(err, ErrStateChanged) || res.Complete {
		t.Fatalf("Cleanup error=%v complete=%v, want ErrStateChanged and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("cleanup deleted item was restored: %+v", items)
	}
	if names := recoveryDirEntries(t, stateDir); len(names) != 0 {
		t.Fatalf("canonical replacement state directory was written: %v", names)
	}
	if _, statErr := os.Stat(filepath.Join(moved, stateFileName)); statErr != nil {
		t.Fatalf("moved directory lost the old state file: %v", statErr)
	}
	if res.Steps[0].Status != StepApplied {
		t.Fatalf("cleanup step status = %q, want applied (deleted item reported)", res.Steps[0].Status)
	}
	if res.State.Enabled || res.State.OpenWith.Active {
		t.Fatalf("cleanup result still reports active state: %+v", res.State)
	}
}

func TestStateDirSwapBeforePersistenceRollsBack(t *testing.T) {
	ctx := context.Background()
	parent := t.TempDir()
	stateDir := filepath.Join(parent, "state")
	moved := filepath.Join(parent, "state-moved")
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &inspectHookAdapter{fakeAdapter: a}
	m, err := New(w, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, recoveryDesired())
	var once sync.Once
	w.mu.Lock()
	w.inspectCalls = 0
	// Inspect sequence for one Apply step: (1) initial observation,
	// (2) pre-step check, (3) post-step verification, (4) final observation.
	w.onInspect = func(n int) {
		if n == 4 {
			once.Do(func() { recoverySwapStateDir(t, stateDir, moved) })
		}
	}
	w.mu.Unlock()
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, ErrStateChanged) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want ErrStateChanged and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("items remain after swap before persistence: %+v", items)
	}
	if names := recoveryDirEntries(t, stateDir); len(names) != 0 {
		t.Fatalf("canonical replacement state directory was written: %v", names)
	}
	if _, statErr := os.Stat(filepath.Join(moved, stateFileName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("ownership state was persisted into the moved directory: %v", statErr)
	}
}

func TestFailedCreatePartialMutationIsCompensated(t *testing.T) {
	ctx := context.Background()
	stateDir := filepath.Join(t.TempDir(), "state")
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, recoveryDesired())
	boom := errors.New("boom-partial-create")
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationCreate {
			a.setItem(Item{Component: mu.Item.Component, ID: mu.Item.ID, Value: "partial-create"})
			return &PartialMutationError{Err: boom}
		}
		return nil
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom and incomplete", err, res.Complete)
	}
	if errors.Is(err, ErrRollbackFailed) {
		t.Fatalf("successful partial compensation reported rollback failure: %v", err)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("partial create residual was not compensated: %+v", items)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("state file written after fully compensated partial create")
	}
	if res.Steps[0].Status != StepFailed {
		t.Fatalf("failed step status = %q, want failed", res.Steps[0].Status)
	}
	log := a.mutationLog()
	if len(log) != 1 || log[0].Op != MutationDelete || log[0].Expect.Value != "partial-create" {
		t.Fatalf("compensation mutation = %+v, want conditional delete of observed partial value", log)
	}
}

func TestFailedCreatePartialMutationKeepsRetryableClaim(t *testing.T) {
	ctx := context.Background()
	stateDir := filepath.Join(t.TempDir(), "state")
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, recoveryDesired())
	boom := errors.New("boom-partial-create")
	partial := Item{Component: ComponentOpenWith, ID: "openwith", Value: "partial-create"}
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		switch mu.Op {
		case MutationCreate:
			a.setItem(partial)
			return &PartialMutationError{Err: boom}
		case MutationDelete:
			return boom
		}
		return nil
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || !errors.Is(err, ErrRollbackFailed) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, ErrRollbackFailed and incomplete", err, res.Complete)
	}
	if res.Steps[0].Status != StepRollbackFailed {
		t.Fatalf("step status = %q, want rollbackFailed", res.Steps[0].Status)
	}
	if items := a.snapshot().Items; len(items) != 1 || items[0] != partial {
		t.Fatalf("residual items = %+v, want observed partial item", items)
	}
	st := parseStateFile(t, stateDir)
	if len(st.Entries) != 1 || st.Entries[0].ID != partial.ID || st.Entries[0].Fingerprint != itemFingerprint(partial) {
		t.Fatalf("retryable ownership entries = %+v, want fingerprint of partial value", st.Entries)
	}
	cp := mustCleanupPlan(t, m)
	if len(cp.Steps) != 1 || cp.Steps[0].Op != StepDelete || cp.Steps[0].Item != partial {
		t.Fatalf("cleanup plan after failed partial create = %+v", cp.Steps)
	}
	a.beforeMutate = nil
	mustCleanup(t, m, cp)
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("residual item not cleaned: %+v", items)
	}
	if st := parseStateFile(t, stateDir); len(st.Entries) != 0 {
		t.Fatalf("ownership entries remain after cleanup: %+v", st.Entries)
	}
}

func TestFailedUpdatePartialMutationIsCompensated(t *testing.T) {
	ctx := context.Background()
	stateDir := filepath.Join(t.TempDir(), "state")
	a := newFakeAdapter()
	base := recoveryItem("ow|en|")
	a.setCompileOverride(base)
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, m, mustPlan(t, m, recoveryDesired()))
	a.setCompileOverride(recoveryItem("ow|zh-Hans|"))
	plan := mustPlan(t, m, Desired{OpenWith: true, Language: LanguageChineseSimplified})
	boom := errors.New("boom-partial-update")
	var once sync.Once
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op != MutationUpdate {
			return nil
		}
		first := false
		once.Do(func() {
			first = true
			a.setItem(Item{Component: mu.Item.Component, ID: mu.Item.ID, Value: "partial-update"})
		})
		if first {
			return &PartialMutationError{Err: boom}
		}
		return nil
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom and incomplete", err, res.Complete)
	}
	if errors.Is(err, ErrRollbackFailed) {
		t.Fatalf("successful partial update compensation reported rollback failure: %v", err)
	}
	got, ok := a.liveItem(ComponentOpenWith, "openwith")
	if !ok || got != base {
		t.Fatalf("live item after partial update compensation = %+v (present=%v), want %+v", got, ok, base)
	}
	st := parseStateFile(t, stateDir)
	if len(st.Entries) != 1 || st.Entries[0].Fingerprint != itemFingerprint(base) {
		t.Fatalf("ownership after compensated update = %+v, want old claim", st.Entries)
	}
	if res.Steps[0].Status != StepFailed {
		t.Fatalf("failed step status = %q, want failed", res.Steps[0].Status)
	}
}

func TestFailedUpdatePartialMutationKeepsRetryableClaim(t *testing.T) {
	ctx := context.Background()
	stateDir := filepath.Join(t.TempDir(), "state")
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, m, mustPlan(t, m, recoveryDesired()))
	a.setCompileOverride(recoveryItem("ow|zh-Hans|"))
	plan := mustPlan(t, m, Desired{OpenWith: true, Language: LanguageChineseSimplified})
	boom := errors.New("boom-partial-update")
	partial := Item{Component: ComponentOpenWith, ID: "openwith", Value: "partial-update"}
	var once sync.Once
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op != MutationUpdate {
			return nil
		}
		once.Do(func() { a.setItem(partial) })
		return &PartialMutationError{Err: boom}
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || !errors.Is(err, ErrRollbackFailed) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, ErrRollbackFailed and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 1 || items[0] != partial {
		t.Fatalf("residual items = %+v, want observed partial item", items)
	}
	st := parseStateFile(t, stateDir)
	if len(st.Entries) != 1 || st.Entries[0].ID != partial.ID || st.Entries[0].Fingerprint != itemFingerprint(partial) {
		t.Fatalf("ownership entries = %+v, want retryable claim on observed value", st.Entries)
	}
	cp := mustCleanupPlan(t, m)
	if len(cp.Steps) != 1 || cp.Steps[0].Op != StepDelete || cp.Steps[0].Item != partial {
		t.Fatalf("cleanup plan after failed partial update = %+v", cp.Steps)
	}
	a.beforeMutate = nil
	mustCleanup(t, m, cp)
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("residual item not cleaned: %+v", items)
	}
	if st := parseStateFile(t, stateDir); len(st.Entries) != 0 {
		t.Fatalf("ownership entries remain after cleanup: %+v", st.Entries)
	}
}

func TestFailedCreatePreconditionPreservesThirdPartyItem(t *testing.T) {
	ctx := context.Background()
	stateDir := filepath.Join(t.TempDir(), "state")
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, recoveryDesired())
	third := Item{Component: ComponentOpenWith, ID: "openwith", Value: "third-party-value"}
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationCreate {
			a.setItem(third)
		}
		return nil
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, ErrPrecondition) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want ErrPrecondition and incomplete", err, res.Complete)
	}
	if errors.Is(err, ErrRollbackFailed) {
		t.Fatalf("precondition conflict was reported as rollback failure: %v", err)
	}
	got, ok := a.liveItem(ComponentOpenWith, "openwith")
	if !ok || got != third {
		t.Fatalf("third-party item = %+v (present=%v), want preserved %+v", got, ok, third)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("third-party precondition item was claimed in ownership state")
	}
	if res.Steps[0].Status != StepFailed {
		t.Fatalf("step status = %q, want failed", res.Steps[0].Status)
	}
}

func TestRollbackConflictAfterFailedPartialCreatePreservesThirdParty(t *testing.T) {
	ctx := context.Background()
	stateDir := filepath.Join(t.TempDir(), "state")
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, recoveryDesired())
	boom := errors.New("boom-partial-create")
	partial := Item{Component: ComponentOpenWith, ID: "openwith", Value: "partial-create"}
	third := Item{Component: ComponentOpenWith, ID: "openwith", Value: "third-party-during-rollback"}
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		switch mu.Op {
		case MutationCreate:
			a.setItem(partial)
			return &PartialMutationError{Err: boom}
		case MutationDelete:
			// Another actor replaces the residual just before rollback CAS.
			a.setItem(third)
			return nil
		}
		return nil
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, boom) || !errors.Is(err, ErrRollbackFailed) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want boom, ErrRollbackFailed and incomplete", err, res.Complete)
	}
	got, ok := a.liveItem(ComponentOpenWith, "openwith")
	if !ok || got != third {
		t.Fatalf("third-party item = %+v (present=%v), want preserved %+v", got, ok, third)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("third-party value observed during failed rollback was claimed")
	}
	if res.Steps[0].Status != StepRollbackFailed {
		t.Fatalf("step status = %q, want rollbackFailed", res.Steps[0].Status)
	}
}

func TestCleanupFailedDeleteThatRemovedItemReleasesClaim(t *testing.T) {
	ctx := context.Background()
	stateDir := filepath.Join(t.TempDir(), "state")
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, m, mustPlan(t, m, recoveryDesired()))
	cleanup := mustCleanupPlan(t, m)
	boom := errors.New("boom-delete-after-removal")
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationDelete {
			a.removeItem(mu.Item.Component, mu.Item.ID)
			return boom
		}
		return nil
	}
	res, err := m.Cleanup(ctx, cleanup, confirmFor(cleanup))
	if !errors.Is(err, boom) || res.Complete {
		t.Fatalf("Cleanup error=%v complete=%v, want boom and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("items after cleanup partial delete = %+v", items)
	}
	if st := parseStateFile(t, stateDir); len(st.Entries) != 0 {
		t.Fatalf("ownership claim for removed item was retained: %+v", st.Entries)
	}
	if res.Steps[0].Status != StepFailed {
		t.Fatalf("step status = %q, want failed", res.Steps[0].Status)
	}
}

func TestStateDirReplacedBySymlinkDuringApplyIsRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink replacement is exercised on Unix; Windows store is compile-only here")
	}
	ctx := context.Background()
	parent := t.TempDir()
	stateDir := filepath.Join(parent, "state")
	moved := filepath.Join(parent, "state-moved")
	other := filepath.Join(parent, "other")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, recoveryDesired())
	var once sync.Once
	a.afterMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		once.Do(func() {
			if err := os.Rename(stateDir, moved); err != nil {
				t.Fatalf("rename state dir: %v", err)
			}
			if err := os.Symlink(other, stateDir); err != nil {
				t.Fatalf("symlink replacement state dir: %v", err)
			}
		})
		return nil
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, ErrStateChanged) || !errors.Is(err, ErrStateUnsafe) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want ErrStateChanged, ErrStateUnsafe and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("apply was not rolled back after symlink swap: %+v", items)
	}
	if names := recoveryDirEntries(t, other); len(names) != 0 {
		t.Fatalf("symlink target directory was written: %v", names)
	}
}

func TestFailedCreateWithUnattributedReplacementIsPreserved(t *testing.T) {
	ctx := context.Background()
	stateDir := filepath.Join(t.TempDir(), "state")
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &inspectHookAdapter{fakeAdapter: a}
	m, err := New(w, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, recoveryDesired())
	ioErr := errors.New("disk-io-error-with-no-mutation")
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationCreate {
			return ioErr
		}
		return nil
	}
	third := Item{Component: ComponentOpenWith, ID: "openwith", Value: "third-party-replacement"}
	w.mu.Lock()
	w.inspectCalls = 0
	// The adapter changed nothing. An external actor replaces the item after
	// the pre-mutation Inspect and before the post-mutation Inspect.
	w.onInspect = func(n int) {
		if n == 3 {
			a.setItem(third)
		}
	}
	w.mu.Unlock()
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, ioErr) || !errors.Is(err, ErrPrecondition) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want ioErr, ErrPrecondition and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 1 || items[0] != third {
		t.Fatalf("third-party item = %+v, want preserved %+v", items, third)
	}
	if log := a.mutationLog(); len(log) != 0 {
		t.Fatalf("core wrote to an unattributed third-party item: %+v", log)
	}
	if entries := recoveryOwnershipEntries(t, stateDir); len(entries) != 0 {
		t.Fatalf("third-party item was claimed: %+v", entries)
	}
	if !hasFinding(res.Blockers, CodeUnownedItem, "openwith") {
		t.Fatalf("missing unowned-item conflict report: blockers=%+v warnings=%+v steps=%+v", res.Blockers, res.Warnings, res.Steps)
	}
}

func TestFailedUpdateWithUnattributedReplacementIsPreserved(t *testing.T) {
	ctx := context.Background()
	stateDir := filepath.Join(t.TempDir(), "state")
	a := newFakeAdapter()
	a.setCompileOverride(recoveryItem("ow|en|"))
	w := &inspectHookAdapter{fakeAdapter: a}
	m, err := New(w, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, m, mustPlan(t, m, recoveryDesired()))
	a.resetLog()
	a.setCompileOverride(recoveryItem("ow|zh-Hans|"))
	plan := mustPlan(t, m, Desired{OpenWith: true, Language: LanguageChineseSimplified})
	ioErr := errors.New("io-error-with-no-mutation")
	var once sync.Once
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationUpdate {
			first := false
			once.Do(func() { first = true })
			if first {
				return ioErr
			}
		}
		return nil
	}
	third := Item{Component: ComponentOpenWith, ID: "openwith", Value: "third-party-replacement"}
	w.mu.Lock()
	w.inspectCalls = 0
	w.onInspect = func(n int) {
		if n == 3 {
			a.setItem(third)
		}
	}
	w.mu.Unlock()
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, ioErr) || !errors.Is(err, ErrPrecondition) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want ioErr, ErrPrecondition and incomplete", err, res.Complete)
	}
	if items := a.snapshot().Items; len(items) != 1 || items[0] != third {
		t.Fatalf("third-party item = %+v, want preserved %+v", items, third)
	}
	if log := a.mutationLog(); len(log) != 0 {
		t.Fatalf("core wrote to an unattributed third-party item: %+v", log)
	}
	if entries := recoveryOwnershipEntries(t, stateDir); len(entries) != 0 {
		t.Fatalf("unattributed item was claimed (or old claim not released): %+v", entries)
	}
	if !hasFinding(res.Blockers, CodeOwnershipChanged, "openwith") {
		t.Fatalf("missing ownership-changed conflict report: blockers=%+v warnings=%+v steps=%+v", res.Blockers, res.Warnings, res.Steps)
	}
}

func TestFailedCreateAtStrictIntendedValueIsCompensated(t *testing.T) {
	ctx := context.Background()
	stateDir := filepath.Join(t.TempDir(), "state")
	a := newFakeAdapter()
	target := recoveryItem("ow|en|")
	a.setCompileOverride(target)
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, recoveryDesired())
	ioErr := errors.New("io-error-after-writing-intended-value")
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationCreate {
			// The observed item exactly matches this step's strict intended
			// target; no attestation is needed for this strict match.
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
		t.Fatalf("strict-target residual was not compensated: %+v", items)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("state file written after strict-target compensation")
	}
	if len(res.Blockers) != 0 {
		t.Fatalf("strict-target recovery unexpectedly reported conflict: %+v", res.Blockers)
	}
}

func TestFailedUpdateAtStrictIntendedValueIsCompensated(t *testing.T) {
	ctx := context.Background()
	stateDir := filepath.Join(t.TempDir(), "state")
	a := newFakeAdapter()
	base := recoveryItem("ow|en|")
	next := recoveryItem("ow|zh-Hans|")
	a.setCompileOverride(base)
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, m, mustPlan(t, m, recoveryDesired()))
	a.setCompileOverride(next)
	plan := mustPlan(t, m, Desired{OpenWith: true, Language: LanguageChineseSimplified})
	ioErr := errors.New("io-error-after-writing-intended-value")
	var once sync.Once
	a.beforeMutate = func(ctx context.Context, a *fakeAdapter, mu Mutation) error {
		if mu.Op == MutationUpdate {
			first := false
			once.Do(func() {
				first = true
				a.setItem(mu.Item)
			})
			if first {
				return ioErr
			}
		}
		return nil
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, ioErr) || errors.Is(err, ErrPrecondition) || res.Complete {
		t.Fatalf("Apply error=%v complete=%v, want ioErr only and incomplete", err, res.Complete)
	}
	got, ok := a.liveItem(ComponentOpenWith, "openwith")
	if !ok || got != base {
		t.Fatalf("live item after strict-target update compensation = %+v (present=%v), want %+v", got, ok, base)
	}
	st := parseStateFile(t, stateDir)
	if len(st.Entries) != 1 || st.Entries[0].Fingerprint != itemFingerprint(base) {
		t.Fatalf("ownership after strict-target update compensation = %+v, want old claim", st.Entries)
	}
	if len(res.Blockers) != 0 {
		t.Fatalf("strict-target recovery unexpectedly reported conflict: %+v", res.Blockers)
	}
}
