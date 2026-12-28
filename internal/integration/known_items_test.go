package integration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
)

// hintedFakeAdapter hides selected live items from plain Inspect and returns
// them only when their ID is present in the per-call known-owned hints. It
// models adapters whose obsolete discovery metadata was lost while the core
// still owns the items. The wrapper never shares hints across calls.
type hintedFakeAdapter struct {
	*fakeAdapter
	mu        sync.Mutex
	hiddenIDs map[ItemID]bool
	hintCalls []hintRecord
}

type hintRecord struct {
	ids      []ItemID
	canceled bool
}

func newHintedFake(fa *fakeAdapter) *hintedFakeAdapter {
	return &hintedFakeAdapter{fakeAdapter: fa, hiddenIDs: map[ItemID]bool{}}
}

func (a *hintedFakeAdapter) hide(items ...Item) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, item := range items {
		a.hiddenIDs[item.ID] = true
	}
}

func (a *hintedFakeAdapter) record(ctx context.Context, known []ItemID) {
	record := hintRecord{ids: append([]ItemID(nil), known...), canceled: ctx.Err() != nil}
	a.mu.Lock()
	a.hintCalls = append(a.hintCalls, record)
	a.mu.Unlock()
}

func (a *hintedFakeAdapter) hintLog() []hintRecord {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]hintRecord, len(a.hintCalls))
	copy(out, a.hintCalls)
	return out
}

func (a *hintedFakeAdapter) visible(ctx context.Context, allowed map[ItemID]bool) (Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	snap := a.fakeAdapter.snapshot()
	a.mu.Lock()
	hidden := make(map[ItemID]bool, len(a.hiddenIDs))
	for id := range a.hiddenIDs {
		hidden[id] = true
	}
	a.mu.Unlock()
	items := make([]Item, 0, len(snap.Items))
	for _, item := range snap.Items {
		if hidden[item.ID] && !allowed[item.ID] {
			continue
		}
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Component != items[j].Component {
			return componentRank(items[i].Component) < componentRank(items[j].Component)
		}
		return items[i].ID < items[j].ID
	})
	return Snapshot{Items: items}, nil
}

func (a *hintedFakeAdapter) Inspect(ctx context.Context) (Snapshot, error) {
	return a.visible(ctx, nil)
}

func (a *hintedFakeAdapter) InspectWithKnownOwned(ctx context.Context, known []ItemID) (Snapshot, error) {
	a.record(ctx, known)
	allowed := make(map[ItemID]bool, len(known))
	for _, id := range known {
		allowed[id] = true
	}
	return a.visible(ctx, allowed)
}

func stateEntryIDs(t *testing.T, stateDir string) []ItemID {
	t.Helper()
	owned, exists, err := loadOwnedState(stateDir)
	if err != nil {
		t.Fatalf("loadOwnedState: %v", err)
	}
	if !exists {
		return nil
	}
	ids := make([]ItemID, 0, len(owned.Entries))
	for _, entry := range owned.Entries {
		ids = append(ids, entry.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func equalIDs(a, b []ItemID) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// setupOwnedFoo applies OpenWith for ext foo in stateDir and returns the two
// owned foo items plus their IDs.
func setupOwnedFoo(t *testing.T, fa *fakeAdapter, stateDir string) []Item {
	t.Helper()
	ctx := context.Background()
	fa.setOpenWithExts("foo")
	mgr, err := New(fa, Options{StateDir: stateDir, AppVersion: "1.2.3"})
	if err != nil {
		t.Fatalf("New setup manager: %v", err)
	}
	plan, err := mgr.Plan(ctx, Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan setup: %v", err)
	}
	res, err := mgr.Apply(ctx, plan, confirmFor(plan))
	if err != nil || !res.Complete {
		t.Fatalf("Apply setup: complete=%v err=%v", res.Complete, err)
	}
	var foo []Item
	for _, item := range fa.snapshot().Items {
		if item.Component == ComponentOpenWith && (item.ID == "openwith:progid:foo" || item.ID == "openwith:value:foo") {
			foo = append(foo, item)
		}
	}
	if len(foo) != 2 {
		t.Fatalf("setup foo items = %d, want 2", len(foo))
	}
	return foo
}

// TestKnownOwnedHintsRevealObsoleteItemsForCleanup proves the missing-metadata
// and disjoint-manifest case: state still owns Foo, plain Inspect hides Foo,
// and only the per-call hints from strictly loaded state let the manager
// observe and really delete Foo. Plan stays read-only while hinting.
func TestKnownOwnedHintsRevealObsoleteItemsForCleanup(t *testing.T) {
	ctx := context.Background()
	fa := newFakeAdapter()
	stateDir := t.TempDir()
	foo := setupOwnedFoo(t, fa, stateDir)
	fa.setOpenWithExts("zip") // new manifest is disjoint from obsolete foo
	h := newHintedFake(fa)
	h.hide(foo...)
	mgr, err := New(h, Options{StateDir: stateDir, AppVersion: "1.2.3"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Plain Inspect (no hints) really hides Foo; only hinted Inspect can see it.
	if snap, err := h.Inspect(ctx); err != nil || len(snap.Items) != 0 {
		t.Fatalf("plain Inspect = %d items, err=%v; want Foo hidden", len(snap.Items), err)
	}
	mutationsBefore := len(fa.mutationLog())
	stateBefore, err := os.ReadFile(filepath.Join(stateDir, "integration-state.json"))
	if err != nil {
		t.Fatalf("read state before Plan: %v", err)
	}
	wantHints := stateEntryIDs(t, stateDir)
	if !equalIDs(wantHints, []ItemID{"openwith:progid:foo", "openwith:value:foo"}) {
		t.Fatalf("state hints = %v", wantHints)
	}
	cleanPlan, err := mgr.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	if len(cleanPlan.Steps) != 2 {
		t.Fatalf("cleanup steps = %d, want 2 obsolete foo deletes", len(cleanPlan.Steps))
	}
	for _, step := range cleanPlan.Steps {
		if step.Op != StepDelete || (step.Item.ID != "openwith:progid:foo" && step.Item.ID != "openwith:value:foo") {
			t.Fatalf("unexpected cleanup step: %+v", step)
		}
	}
	log := h.hintLog()
	if len(log) == 0 {
		t.Fatal("PlanCleanup never called InspectWithKnownOwned")
	}
	for _, rec := range log {
		if !equalIDs(rec.ids, wantHints) {
			t.Fatalf("hint copy = %v, want strict sorted state IDs %v", rec.ids, wantHints)
		}
	}
	// Plan is read-only: no mutations and the state file is byte-identical.
	if got := len(fa.mutationLog()); got != mutationsBefore {
		t.Fatalf("Plan mutated %d items", got-mutationsBefore)
	}
	stateAfter, err := os.ReadFile(filepath.Join(stateDir, "integration-state.json"))
	if err != nil {
		t.Fatalf("read state after Plan: %v", err)
	}
	if string(stateAfter) != string(stateBefore) {
		t.Fatal("Plan modified the ownership state")
	}

	res, err := mgr.Cleanup(ctx, cleanPlan, confirmFor(cleanPlan))
	if err != nil || !res.Complete {
		t.Fatalf("Cleanup: complete=%v err=%v", res.Complete, err)
	}
	for _, item := range foo {
		if _, ok := fa.liveItem(item.Component, item.ID); ok {
			t.Fatalf("obsolete foo item %s still live after hinted cleanup", item.ID)
		}
	}
	if ids := stateEntryIDs(t, stateDir); len(ids) != 0 {
		t.Fatalf("claims remain after hinted cleanup: %v", ids)
	}
}

// TestKnownOwnedHintsDoNotClaimUnownedOrForeignItems proves hints are
// discovery-only: an unowned live item stays an unowned blocker, is not in the
// hints (never part of state), and is not deleted by cleanup.
func TestKnownOwnedHintsDoNotClaimUnownedOrForeignItems(t *testing.T) {
	ctx := context.Background()
	fa := newFakeAdapter()
	stateDir := t.TempDir()
	foo := setupOwnedFoo(t, fa, stateDir)
	unowned := Item{Component: ComponentOpenWith, ID: "openwith:progid:bar", Value: "foreign"}
	fa.setItem(unowned)
	fa.setOpenWithExts("zip")
	h := newHintedFake(fa)
	h.hide(foo...)
	mgr, err := New(h, Options{StateDir: stateDir, AppVersion: "1.2.3"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cleanPlan, err := mgr.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	for _, step := range cleanPlan.Steps {
		if step.Item.ID == unowned.ID {
			t.Fatalf("cleanup would delete unowned item: %+v", step)
		}
	}
	for _, rec := range h.hintLog() {
		for _, id := range rec.ids {
			if id == unowned.ID {
				t.Fatalf("unowned item leaked into hints: %v", rec.ids)
			}
		}
	}
	res, err := mgr.Cleanup(ctx, cleanPlan, confirmFor(cleanPlan))
	if err != nil || !res.Complete {
		t.Fatalf("Cleanup: complete=%v err=%v", res.Complete, err)
	}
	if got, ok := fa.liveItem(unowned.Component, unowned.ID); !ok || got != unowned {
		t.Fatalf("cleanup changed/deleted unowned item: %+v ok=%v", got, ok)
	}
	if ids := stateEntryIDs(t, stateDir); len(ids) != 0 {
		t.Fatalf("claims remain: %v", ids)
	}
}

// TestKnownOwnedHintsRespectExternalSnapshotChange proves hints do not grant
// ownership or bypass the fingerprint/CAS checks: an externally changed hidden
// item is revealed by the hint but preserved, with its claim kept.
func TestKnownOwnedHintsRespectExternalSnapshotChange(t *testing.T) {
	ctx := context.Background()
	fa := newFakeAdapter()
	stateDir := t.TempDir()
	foo := setupOwnedFoo(t, fa, stateDir)
	fa.setOpenWithExts("zip")
	h := newHintedFake(fa)
	h.hide(foo...)
	mgr, err := New(h, Options{StateDir: stateDir, AppVersion: "1.2.3"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// External modification of one hidden owned item.
	modified := foo[0]
	modified.Value = "externally-changed"
	fa.setItem(modified)

	cleanPlan, err := mgr.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	for _, step := range cleanPlan.Steps {
		if step.Item.ID == modified.ID {
			t.Fatalf("cleanup would delete externally changed item: %+v", step)
		}
	}
	mutationsBefore := len(fa.mutationLog())
	_, err = mgr.Cleanup(ctx, cleanPlan, confirmFor(cleanPlan))
	if err != nil && !errors.Is(err, ErrIncomplete) {
		t.Fatalf("Cleanup external change error = %v", err)
	}
	for _, m := range fa.mutationLog()[mutationsBefore:] {
		if m.Item.ID == modified.ID {
			t.Fatalf("externally changed item was mutated: %+v", m)
		}
	}
	if got, ok := fa.liveItem(modified.Component, modified.ID); !ok || got.Value != modified.Value {
		t.Fatalf("externally changed item was not preserved: %+v ok=%v", got, ok)
	}
	// The hint revealed the externally changed item (rather than silently
	// treating it as absent), so core reports the ownership change and preserves
	// the live value. The core's documented drift policy releases that claim.
	owned := false
	for _, b := range cleanPlan.Blockers {
		if b.Code == CodeOwnershipChanged && b.ItemID == modified.ID {
			owned = true
		}
	}
	if !owned {
		t.Fatalf("cleanup plan did not report ownership change for hinted item: %+v", cleanPlan.Blockers)
	}
	// The other matching foo item is deleted by cleanup; the changed one is
	// preserved.
	if _, ok := fa.liveItem(foo[1].Component, foo[1].ID); ok {
		t.Fatalf("matching obsolete item %s was not deleted", foo[1].ID)
	}
}

// TestKnownOwnedHintsApplyRecheckAndContext proves hints are also supplied to
// Apply's re-verification Inspect calls (including rollback after context
// cancellation) and that a canceled Inspect entry point is rejected before
// observation.
func TestKnownOwnedHintsApplyRecheckAndContext(t *testing.T) {
	ctx := context.Background()
	fa := newFakeAdapter()
	stateDir := t.TempDir()
	foo := setupOwnedFoo(t, fa, stateDir)
	fa.setOpenWithExts("foo", "zip") // zip items are new creates
	h := newHintedFake(fa)
	h.hide(foo...)
	mgr, err := New(h, Options{StateDir: stateDir, AppVersion: "1.2.3"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	plan, err := mgr.Plan(ctx, Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plan.Steps) == 0 {
		t.Fatal("expected create steps for zip")
	}
	cancelled, cancel := context.WithCancel(ctx)
	fa.afterMutate = func(_ context.Context, _ *fakeAdapter, m Mutation) error {
		if m.Item.ID == "openwith:progid:zip" && m.Op == MutationCreate {
			cancel()
		}
		return nil
	}
	hintBefore := len(h.hintLog())
	_, err = mgr.Apply(cancelled, plan, confirmFor(plan))
	if err == nil {
		t.Fatal("Apply with mid-step cancellation must fail")
	}
	records := h.hintLog()[hintBefore:]
	if len(records) < 2 {
		t.Fatalf("Apply hint-aware Inspect calls = %d, want pre-check and rollback re-check", len(records))
	}
	want := stateEntryIDs(t, stateDir)
	sawRollback := false
	for _, rec := range records {
		if !equalIDs(rec.ids, want) && !equalIDs(rec.ids, []ItemID{"openwith:progid:foo", "openwith:value:foo"}) {
			// Claims for the rolled-back zip may appear in a later hint from
			// working state; discovery for the loaded foo claims must remain.
			hasFoo := false
			for _, id := range rec.ids {
				if id == "openwith:progid:foo" {
					hasFoo = true
				}
			}
			if !hasFoo {
				t.Fatalf("Apply re-check lost foo discovery hint: %v", rec.ids)
			}
		}
		if !rec.canceled {
			sawRollback = true
		}
	}
	if !sawRollback {
		t.Fatal("rollback re-check did not run with a non-canceled context")
	}
	// A canceled read entry point fails before observing.
	preCanceled, cancelNow := context.WithCancel(ctx)
	cancelNow()
	before := len(h.hintLog())
	if _, err := mgr.Inspect(preCanceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Inspect error = %v, want context.Canceled", err)
	}
	if got := len(h.hintLog()); got != before {
		t.Fatalf("canceled Inspect observed the adapter: %d new hint calls", got-before)
	}
}

// TestKnownOwnedHintsConcurrentManagersKeepDiscovery proves per-call hints:
// two Managers sharing one adapter (one with foo claims, one with an empty
// state directory) neither overwrite nor lose each other's discovery.
func TestKnownOwnedHintsConcurrentManagersKeepDiscovery(t *testing.T) {
	ctx := context.Background()
	fa := newFakeAdapter()
	stateDirOwned := t.TempDir()
	foo := setupOwnedFoo(t, fa, stateDirOwned)
	fa.setOpenWithExts("zip")
	h := newHintedFake(fa)
	h.hide(foo...)
	mgrOwned, err := New(h, Options{StateDir: stateDirOwned, AppVersion: "1.2.3"})
	if err != nil {
		t.Fatalf("New owned: %v", err)
	}
	mgrEmpty, err := New(h, Options{StateDir: t.TempDir(), AppVersion: "1.2.3"})
	if err != nil {
		t.Fatalf("New empty: %v", err)
	}
	const rounds = 30
	errCh := make(chan error, 4)
	var wg sync.WaitGroup
	ownedWorker := func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			plan, err := mgrOwned.PlanCleanup(ctx)
			if err != nil {
				errCh <- fmt.Errorf("owned PlanCleanup: %w", err)
				return
			}
			if len(plan.Steps) != 2 {
				errCh <- fmt.Errorf("owned cleanup steps = %d, want 2 foo deletes", len(plan.Steps))
				return
			}
		}
	}
	emptyWorker := func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			if _, err := mgrEmpty.Inspect(ctx); err != nil {
				errCh <- fmt.Errorf("empty Inspect: %w", err)
				return
			}
			plan, err := mgrEmpty.PlanCleanup(ctx)
			if err != nil {
				errCh <- fmt.Errorf("empty PlanCleanup: %w", err)
				return
			}
			if len(plan.Steps) != 0 {
				errCh <- fmt.Errorf("empty manager cleanup steps = %d, want 0", len(plan.Steps))
				return
			}
		}
	}
	wg.Add(4)
	go ownedWorker()
	go ownedWorker()
	go emptyWorker()
	go emptyWorker()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	// Hint calls recorded by the owner always carry its strict sorted state IDs.
	want := stateEntryIDs(t, stateDirOwned)
	seenOwner := 0
	for _, rec := range h.hintLog() {
		if equalIDs(rec.ids, want) {
			seenOwner++
		}
	}
	if seenOwner < rounds {
		t.Fatalf("owner hint calls = %d, want at least %d", seenOwner, rounds)
	}
}
