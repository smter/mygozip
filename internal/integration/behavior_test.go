package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"mygozip/internal/shellbridge"
)

func fullDesired() Desired {
	return Desired{
		OpenWith:     true,
		ContextMenu:  true,
		CommandIDs:   []string{"archive.open", "archive.extract.smart", "archive.create.zip"},
		LegacyExtras: false,
		Language:     LanguageEnglish,
	}
}

func mustPlan(t *testing.T, m *Manager, desired Desired) Plan {
	t.Helper()
	plan, err := m.Plan(context.Background(), desired)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	return plan
}

func mustApply(t *testing.T, m *Manager, plan Plan) Result {
	t.Helper()
	res, err := m.Apply(context.Background(), plan, confirmFor(plan))
	if err != nil {
		t.Fatalf("Apply: %v\nresult: %+v", err, res)
	}
	if !res.Complete {
		t.Fatalf("Apply not complete: %+v", res)
	}
	return res
}

func mustCleanup(t *testing.T, m *Manager, plan Plan) Result {
	t.Helper()
	res, err := m.Cleanup(context.Background(), plan, confirmFor(plan))
	if err != nil {
		t.Fatalf("Cleanup: %v\nresult: %+v", err, res)
	}
	if !res.Complete {
		t.Fatalf("Cleanup not complete: %+v", res)
	}
	return res
}

func itemFor(steps []Step, id ItemID) (Step, bool) {
	for _, step := range steps {
		if step.Item.ID == id {
			return step, true
		}
	}
	return Step{}, false
}

func hasFinding(findings []Finding, code string, id ItemID) bool {
	for _, f := range findings {
		if f.Code == code && (id == "" || f.ItemID == id) {
			return true
		}
	}
	return false
}

func hasComponentFinding(findings []Finding, code string, comp Component) bool {
	for _, f := range findings {
		if f.Code == code && f.Component == comp {
			return true
		}
	}
	return false
}

func hasReason(reasons []Reason, code string) bool {
	for _, r := range reasons {
		if r.Code == code {
			return true
		}
	}
	return false
}

func stateBytes(t *testing.T, dir string) ([]byte, bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, stateFileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}
	return data, true
}

func parseStateFile(t *testing.T, dir string) ownedState {
	t.Helper()
	data, ok := stateBytes(t, dir)
	if !ok {
		t.Fatalf("state file does not exist in %s", dir)
	}
	st, err := parseOwnedState(data)
	if err != nil {
		t.Fatalf("parse state file: %v", err)
	}
	return st
}

func TestInspectAndPlanAreReadOnly(t *testing.T) {
	ctx := context.Background()
	parent := t.TempDir()
	stateDir := filepath.Join(parent, "private-state")
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	state, err := m.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if state.Platform != "testos" || !state.Supported || state.Enabled {
		t.Fatalf("unexpected initial state: %+v", state)
	}
	if state.OpenWith.Status != StatusOff || state.ContextMenu.Status != StatusOff {
		t.Fatalf("initial component statuses = %q/%q, want off/off", state.OpenWith.Status, state.ContextMenu.Status)
	}
	plan := mustPlan(t, m, fullDesired())
	if len(plan.Steps) != 8 {
		t.Fatalf("plan steps = %d, want 8", len(plan.Steps))
	}
	for _, step := range plan.Steps {
		if step.Op != StepCreate || step.Expected != nil {
			t.Fatalf("initial plan step = %+v, want create with no expected item", step)
		}
	}
	if len(plan.Warnings) != 0 || len(plan.Blockers) != 0 {
		t.Fatalf("unexpected plan warnings/blockers: %+v / %+v", plan.Warnings, plan.Blockers)
	}
	if !strings.HasPrefix(plan.Digest, "sha256:") || len(plan.Digest) != len("sha256:")+64 {
		t.Fatalf("plan digest = %q", plan.Digest)
	}
	cleanup := mustCleanupPlan(t, m)
	if len(cleanup.Steps) != 0 || len(cleanup.Blockers) != 0 {
		t.Fatalf("initial cleanup plan = %+v", cleanup)
	}
	if _, err := os.Stat(stateDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state dir was created or stat failed: %v", err)
	}
	_, _, _, mutations := a.counts()
	if mutations != 0 {
		t.Fatalf("read-only operations performed %d mutations", mutations)
	}
	plan2 := mustPlan(t, m, fullDesired())
	if !reflect.DeepEqual(plan, plan2) {
		t.Fatalf("repeated Plan differs:\n%+v\n%+v", plan, plan2)
	}
	if plan.Digest != plan2.Digest {
		t.Fatalf("plan digest not deterministic: %s vs %s", plan.Digest, plan2.Digest)
	}
}

func mustCleanupPlan(t *testing.T, m *Manager) Plan {
	t.Helper()
	plan, err := m.PlanCleanup(context.Background())
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	return plan
}

func TestConfirmationBindingAndStalePlan(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, fullDesired())
	badConfs := []Confirmation{
		{},
		{Explicit: true},
		{Explicit: true, PlanDigest: "sha256:" + strings.Repeat("0", 64)},
		{Explicit: false, PlanDigest: plan.Digest},
	}
	for i, conf := range badConfs {
		_, err := m.Apply(ctx, plan, conf)
		if i < 2 || i == 2 {
			if !errors.Is(err, ErrConfirmationMismatch) && !errors.Is(err, ErrConfirmationRequired) {
				t.Fatalf("confirmation %d error = %v, want confirmation sentinel", i, err)
			}
		}
	}
	if _, err := m.Apply(ctx, plan, Confirmation{Explicit: false, PlanDigest: plan.Digest}); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("missing explicit error = %v", err)
	}
	if _, err := m.Apply(ctx, plan, Confirmation{Explicit: true, PlanDigest: "sha256:" + strings.Repeat("0", 64)}); !errors.Is(err, ErrConfirmationMismatch) {
		t.Fatalf("wrong digest error = %v", err)
	}
	wrongKind := plan
	wrongKind.Kind = PlanCleanup
	if _, err := m.Apply(ctx, wrongKind, confirmFor(plan)); !errors.Is(err, ErrInvalidPlan) {
		t.Fatalf("wrong plan kind error = %v", err)
	}
	if _, err := m.Cleanup(ctx, plan, confirmFor(plan)); !errors.Is(err, ErrInvalidPlan) {
		t.Fatalf("cleanup with apply plan error = %v", err)
	}
	_, _, _, mutations := a.counts()
	if mutations != 0 {
		t.Fatalf("invalid confirmations performed %d mutations", mutations)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("state file created after invalid confirmation")
	}

	// A changed manifest changes the target and therefore the plan digest.
	a.setPolicyVersion("policy-2")
	if _, err := m.Apply(ctx, plan, confirmFor(plan)); !errors.Is(err, ErrStalePlan) {
		t.Fatalf("stale plan error = %v, want ErrStalePlan", err)
	}
	_, _, _, mutations = a.counts()
	if mutations != 0 {
		t.Fatalf("stale plan performed %d mutations", mutations)
	}
	fresh := mustPlan(t, m, fullDesired())
	if fresh.Digest == plan.Digest {
		t.Fatal("plan digest did not change after manifest change")
	}
	mustApply(t, m, fresh)
}

func TestApplyLifecycleIdempotentUpdateDelete(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.2.3"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, fullDesired())
	res := mustApply(t, m, plan)
	if len(res.Steps) != len(plan.Steps) {
		t.Fatalf("result steps = %d, plan steps = %d", len(res.Steps), len(plan.Steps))
	}
	for i, outcome := range res.Steps {
		if outcome.Status != StepApplied {
			t.Fatalf("step %d status = %q, error = %q", i, outcome.Status, outcome.Error)
		}
	}
	log := a.mutationLog()
	if len(log) != len(plan.Steps) {
		t.Fatalf("adapter mutations = %d, want %d", len(log), len(plan.Steps))
	}
	for i, mut := range log {
		if mut.Op != MutationCreate || mut.Item != plan.Steps[i].Item {
			t.Fatalf("mutation %d = %+v, want create %+v", i, mut, plan.Steps[i].Item)
		}
	}
	st := parseStateFile(t, stateDir)
	if len(st.Entries) != len(plan.Steps) {
		t.Fatalf("ownership entries = %d, want %d", len(st.Entries), len(plan.Steps))
	}
	if st.AppVersion != "1.2.3" || st.ManifestVersion != "manifest-1" || st.Platform != "testos" {
		t.Fatalf("state metadata = %+v", st)
	}
	for _, entry := range st.Entries {
		found := false
		for _, step := range plan.Steps {
			if step.Item.Component == entry.Component && step.Item.ID == entry.ID {
				found = true
				if entry.Fingerprint != itemFingerprint(step.Item) {
					t.Fatalf("entry fingerprint mismatch for %s/%s", entry.Component, entry.ID)
				}
			}
		}
		if !found {
			t.Fatalf("unexpected entry %+v", entry)
		}
	}
	if runtime.GOOS != "windows" {
		di, err := os.Stat(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		if di.Mode().Perm() != 0o700 {
			t.Fatalf("state dir mode = %o, want 700", di.Mode().Perm())
		}
		si, err := os.Stat(filepath.Join(stateDir, stateFileName))
		if err != nil {
			t.Fatal(err)
		}
		if si.Mode().Perm() != 0o600 {
			t.Fatalf("state file mode = %o, want 600", si.Mode().Perm())
		}
		li, err := os.Stat(filepath.Join(stateDir, lockFileName))
		if err != nil {
			t.Fatal(err)
		}
		if li.Mode().Perm() != 0o600 {
			t.Fatalf("lock file mode = %o, want 600", li.Mode().Perm())
		}
	}
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") || strings.HasPrefix(e.Name(), ".integration-state-") {
			t.Fatalf("temporary state file left behind: %s", e.Name())
		}
	}

	state, err := m.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.OpenWith.Status != StatusApplied || state.ContextMenu.Status != StatusApplied || !state.Enabled || state.NeedsReapply {
		t.Fatalf("state after apply = %+v", state)
	}
	before, _ := stateBytes(t, stateDir)

	// A repeated plan is a no-op and a repeated apply does not rewrite state.
	noop := mustPlan(t, m, fullDesired())
	if len(noop.Steps) != 0 || len(noop.Blockers) != 0 || len(noop.Warnings) != 0 {
		t.Fatalf("no-op plan = %+v", noop)
	}
	_, _, _, mutationsBefore := a.counts()
	noopRes := mustApply(t, m, noop)
	if len(noopRes.Steps) != 0 || !noopRes.Complete {
		t.Fatalf("no-op result = %+v", noopRes)
	}
	_, _, _, mutationsAfter := a.counts()
	if mutationsAfter != mutationsBefore {
		t.Fatal("no-op apply performed mutations")
	}
	after, _ := stateBytes(t, stateDir)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("no-op apply rewrote the ownership state")
	}

	// Update the policy item.
	desired2 := fullDesired()
	desired2.CommandIDs = []string{"archive.open"}
	desired2.LegacyExtras = true
	desired2.Language = LanguageChineseSimplified
	plan2 := mustPlan(t, m, desired2)
	if len(plan2.Steps) != 1 || plan2.Steps[0].Op != StepUpdate || plan2.Steps[0].Item.ID != "menu:policy" {
		t.Fatalf("update plan = %+v", plan2.Steps)
	}
	if plan2.Steps[0].Expected == nil || plan2.Steps[0].Expected.ID != "menu:policy" {
		t.Fatalf("update expected = %+v", plan2.Steps[0].Expected)
	}
	mustApply(t, m, plan2)
	if item, ok := a.liveItem(ComponentContextMenu, "menu:policy"); !ok || !strings.Contains(item.Value, "commands=archive.open;legacy=true;lang=zh-Hans") {
		t.Fatalf("policy item after update = %+v (ok=%v)", item, ok)
	}
	st = parseStateFile(t, stateDir)
	for _, entry := range st.Entries {
		if entry.Component == ComponentContextMenu && entry.ID == "menu:policy" {
			if entry.Fingerprint != itemFingerprint(Item{ComponentContextMenu, "menu:policy", plan2.Steps[0].Item.Value}) {
				t.Fatal("policy ownership fingerprint not updated")
			}
		}
	}

	// Disable Open With: only owned Open With items are deleted.
	desired3 := desired2
	desired3.OpenWith = false
	plan3 := mustPlan(t, m, desired3)
	if len(plan3.Steps) != 4 {
		t.Fatalf("disable Open With plan has %d steps, want 4 deletes: %+v", len(plan3.Steps), plan3.Steps)
	}
	for _, step := range plan3.Steps {
		if step.Op != StepDelete || step.Item.Component != ComponentOpenWith {
			t.Fatalf("unexpected step disabling Open With: %+v", step)
		}
	}
	mustApply(t, m, plan3)
	state, err = m.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.OpenWith.Status != StatusOff || state.OpenWith.Active {
		t.Fatalf("Open With state after disable = %+v", state.OpenWith)
	}
	if state.ContextMenu.Status != StatusApplied || !state.ContextMenu.Active || !state.Enabled {
		t.Fatalf("Context menu state after Open With disable = %+v", state.ContextMenu)
	}
	for _, item := range a.snapshot().Items {
		if item.Component == ComponentOpenWith {
			t.Fatalf("Open With item remains: %+v", item)
		}
	}

	// Disable everything; the state keeps an empty ownership log.
	desired4 := Desired{}
	plan4 := mustPlan(t, m, desired4)
	if len(plan4.Steps) != 4 {
		t.Fatalf("disable all plan has %d steps, want 4", len(plan4.Steps))
	}
	mustApply(t, m, plan4)
	state, err = m.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.Enabled || state.OpenWith.Status != StatusOff || state.ContextMenu.Status != StatusOff {
		t.Fatalf("state after disabling all = %+v", state)
	}
	if len(a.snapshot().Items) != 0 {
		t.Fatalf("items remain after disable all: %+v", a.snapshot().Items)
	}
	st = parseStateFile(t, stateDir)
	if len(st.Entries) != 0 || st.Desired.OpenWith || st.Desired.ContextMenu || st.LastPlanDigest == "" {
		t.Fatalf("state after disable all = %+v", st)
	}
	noopCleanup := mustCleanupPlan(t, m)
	if len(noopCleanup.Steps) != 0 {
		t.Fatalf("no-op cleanup plan = %+v", noopCleanup)
	}
	_, _, _, mutationsBefore = a.counts()
	mustCleanup(t, m, noopCleanup)
	_, _, _, mutationsAfter = a.counts()
	if mutationsAfter != mutationsBefore {
		t.Fatal("no-op cleanup mutated the adapter")
	}
}

func TestDriftPreservedReleasedAndCleanupDoesNotTouchIt(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, m, mustPlan(t, m, fullDesired()))
	const driftValue = "THIRD-PARTY-EDIT"
	a.setItem(Item{Component: ComponentContextMenu, ID: "menu:handler:files", Value: driftValue})

	state, err := m.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.ContextMenu.Status != StatusPartial || !state.ContextMenu.Active || !hasReason(state.ContextMenu.Reasons, CodeOwnershipChanged) {
		t.Fatalf("drifted context state = %+v", state.ContextMenu)
	}
	if state.OpenWith.Status != StatusApplied {
		t.Fatalf("open with state = %+v", state.OpenWith)
	}
	plan := mustPlan(t, m, fullDesired())
	if !hasFinding(plan.Blockers, CodeOwnershipChanged, "menu:handler:files") {
		t.Fatalf("plan blockers = %+v, want ownershipChanged", plan.Blockers)
	}
	if _, hasStep := itemFor(plan.Steps, "menu:handler:files"); hasStep {
		t.Fatal("drifted item must not have a plan step")
	}
	_, _, _, mutationsBefore := a.counts()
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("apply drift error = %v, want ErrIncomplete", err)
	}
	if res.Complete || len(res.Steps) != 0 {
		t.Fatalf("drift result = %+v", res)
	}
	_, _, _, mutationsAfter := a.counts()
	if mutationsAfter != mutationsBefore {
		t.Fatal("drift plan performed mutations")
	}
	if item, ok := a.liveItem(ComponentContextMenu, "menu:handler:files"); !ok || item.Value != driftValue {
		t.Fatalf("drift item was changed: %+v (ok=%v)", item, ok)
	}
	st := parseStateFile(t, stateDir)
	for _, e := range st.Entries {
		if e.Component == ComponentContextMenu && e.ID == "menu:handler:files" {
			t.Fatal("ownership claim for drifted item was not released")
		}
	}
	// The released drifted item is now an unowned live item at a desired key.
	plan = mustPlan(t, m, fullDesired())
	if !hasFinding(plan.Blockers, CodeUnownedItem, "menu:handler:files") || len(plan.Steps) != 0 {
		t.Fatalf("plan after release = steps %+v, blockers %+v", plan.Steps, plan.Blockers)
	}
	_, err = m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("second drift apply error = %v, want ErrIncomplete", err)
	}
	if item, ok := a.liveItem(ComponentContextMenu, "menu:handler:files"); !ok || item.Value != driftValue {
		t.Fatalf("unowned drifted item was changed: %+v", item)
	}
	cleanup := mustCleanupPlan(t, m)
	for _, step := range cleanup.Steps {
		if step.Item.ID == "menu:handler:files" && step.Item.Component == ComponentContextMenu {
			t.Fatalf("cleanup would delete the unowned drifted item: %+v", step)
		}
	}
	mustCleanup(t, m, cleanup)
	if item, ok := a.liveItem(ComponentContextMenu, "menu:handler:files"); !ok || item.Value != driftValue {
		t.Fatalf("cleanup touched the drifted item: %+v (ok=%v)", item, ok)
	}
	if items := a.snapshot().Items; len(items) != 1 || items[0].ID != "menu:handler:files" {
		t.Fatalf("items after cleanup = %+v, want only the drifted item", items)
	}
	st = parseStateFile(t, stateDir)
	if len(st.Entries) != 0 {
		t.Fatalf("ownership entries after cleanup = %+v", st.Entries)
	}
}

func TestCleanupWithDriftAndMissingIsIncompleteThenRetryCompletes(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, m, mustPlan(t, m, fullDesired()))
	const driftValue = "THIRD-PARTY-POLICY"
	a.setItem(Item{Component: ComponentContextMenu, ID: "menu:policy", Value: driftValue})
	a.removeItem(ComponentOpenWith, "openwith:value:zip")

	cleanup := mustCleanupPlan(t, m)
	if !hasFinding(cleanup.Blockers, CodeOwnershipChanged, "menu:policy") {
		t.Fatalf("cleanup blockers = %+v", cleanup.Blockers)
	}
	if len(cleanup.Steps) != 6 {
		t.Fatalf("cleanup steps = %d, want 6: %+v", len(cleanup.Steps), cleanup.Steps)
	}
	for _, step := range cleanup.Steps {
		if step.Op != StepDelete || step.Item.ID == "menu:policy" {
			t.Fatalf("unexpected cleanup step: %+v", step)
		}
	}
	res, err := m.Cleanup(ctx, cleanup, confirmFor(cleanup))
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("cleanup drift error = %v, want ErrIncomplete", err)
	}
	if res.Complete {
		t.Fatalf("cleanup with drift reported complete: %+v", res)
	}
	for _, o := range res.Steps {
		if o.Status != StepApplied {
			t.Fatalf("cleanup step = %+v, want applied", o)
		}
	}
	if item, ok := a.liveItem(ComponentContextMenu, "menu:policy"); !ok || item.Value != driftValue {
		t.Fatalf("drifted policy changed: %+v (ok=%v)", item, ok)
	}
	if items := a.snapshot().Items; len(items) != 1 || items[0].ID != "menu:policy" {
		t.Fatalf("remaining items = %+v, want only the drifted policy", items)
	}
	st := parseStateFile(t, stateDir)
	if len(st.Entries) != 0 {
		t.Fatalf("entries after incomplete cleanup = %+v", st.Entries)
	}
	// Retry: the drifted item is no longer ours, so cleanup is now complete
	// and still preserves it.
	retry := mustCleanupPlan(t, m)
	if len(retry.Steps) != 0 || len(retry.Blockers) != 0 {
		t.Fatalf("retry cleanup plan = %+v", retry)
	}
	_, _, _, before := a.counts()
	mustCleanup(t, m, retry)
	_, _, _, after := a.counts()
	if after != before {
		t.Fatal("retry cleanup performed mutations")
	}
	if item, ok := a.liveItem(ComponentContextMenu, "menu:policy"); !ok || item.Value != driftValue {
		t.Fatalf("retry cleanup touched drifted policy: %+v", item)
	}
}

func TestUnownedItemPreserved(t *testing.T) {
	ctx := context.Background()
	for _, sameValue := range []bool{false, true} {
		name := "different"
		if sameValue {
			name = "same-desired-value"
		}
		t.Run(name, func(t *testing.T) {
			stateDir := t.TempDir()
			a := newFakeAdapter()
			// Precompute the desired policy value via Compile.
			targets, err := a.Compile(ctx, fullDesired())
			if err != nil {
				t.Fatal(err)
			}
			var policy Item
			for _, it := range targets {
				if it.Component == ComponentContextMenu && it.ID == "menu:policy" {
					policy = it
				}
			}
			if !sameValue {
				policy.Value = "OTHER-APP-POLICY"
			}
			a.setItem(policy)
			m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
			if err != nil {
				t.Fatal(err)
			}
			plan := mustPlan(t, m, fullDesired())
			if !hasFinding(plan.Blockers, CodeUnownedItem, "menu:policy") {
				t.Fatalf("blockers = %+v, want unownedItem for menu:policy", plan.Blockers)
			}
			if _, ok := itemFor(plan.Steps, "menu:policy"); ok {
				t.Fatal("plan contains a step for the unowned item")
			}
			if len(plan.Steps) != 7 {
				t.Fatalf("plan steps = %d, want 7", len(plan.Steps))
			}
			res, err := m.Apply(ctx, plan, confirmFor(plan))
			if !errors.Is(err, ErrIncomplete) {
				t.Fatalf("apply error = %v, want ErrIncomplete", err)
			}
			if res.Complete {
				t.Fatalf("apply reported complete: %+v", res)
			}
			if item, ok := a.liveItem(ComponentContextMenu, "menu:policy"); !ok || item.Value != policy.Value {
				t.Fatalf("unowned item changed: %+v (ok=%v), want value %q", item, ok, policy.Value)
			}
			st := parseStateFile(t, stateDir)
			if len(st.Entries) != 7 {
				t.Fatalf("entries = %d, want 7", len(st.Entries))
			}
			for _, e := range st.Entries {
				if e.ID == "menu:policy" {
					t.Fatal("unowned item was claimed")
				}
			}
			cleanup := mustCleanupPlan(t, m)
			if len(cleanup.Steps) != 7 {
				t.Fatalf("cleanup steps = %d, want 7", len(cleanup.Steps))
			}
			mustCleanup(t, m, cleanup)
			if item, ok := a.liveItem(ComponentContextMenu, "menu:policy"); !ok || item.Value != policy.Value {
				t.Fatalf("cleanup changed unowned item: %+v", item)
			}
			if items := a.snapshot().Items; len(items) != 1 {
				t.Fatalf("items after cleanup = %+v, want only the unowned item", items)
			}
		})
	}
}

func TestReadOnlyMacOpenWithCannotBeDisabled(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	a.setInfo(func(p *PlatformInfo) {
		p.Platform = "darwin-test"
		p.OpenWith = ComponentInfo{
			Supported: true,
			ReadOnly:  true,
			Present:   true,
			Mode:      "static-bundle",
			Notes:     []Reason{{Code: "staticAlternate", Message: "declared as LSHandlerRank=Alternate in the signed bundle"}},
		}
		p.ContextMenu = ComponentInfo{Supported: true, Mode: "finder-sync"}
	})
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	state, err := m.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.OpenWith.Status != StatusReadOnly || !state.OpenWith.ReadOnly || !state.OpenWith.Active || state.OpenWith.Mode != "static-bundle" {
		t.Fatalf("read-only Open With state = %+v", state.OpenWith)
	}
	if !hasReason(state.OpenWith.Reasons, CodeReadOnlyStatic) || !hasReason(state.OpenWith.Reasons, "staticAlternate") {
		t.Fatalf("read-only reasons = %+v", state.OpenWith.Reasons)
	}
	if !state.Enabled {
		t.Fatal("static read-only Open With should make Enabled true")
	}
	desired := Desired{OpenWith: true, ContextMenu: true, CommandIDs: []string{"archive.open"}}
	plan := mustPlan(t, m, desired)
	for _, step := range plan.Steps {
		if step.Item.Component == ComponentOpenWith {
			t.Fatalf("read-only Open With appeared in apply plan: %+v", step)
		}
	}
	if len(plan.Steps) != 4 || len(plan.Warnings) != 0 || len(plan.Blockers) != 0 {
		t.Fatalf("read-only apply plan steps/warnings/blockers = %d/%+v/%+v", len(plan.Steps), plan.Warnings, plan.Blockers)
	}
	mustApply(t, m, plan)
	state, err = m.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.OpenWith.Status != StatusReadOnly || !state.OpenWith.Active || state.ContextMenu.Status != StatusApplied {
		t.Fatalf("state after apply = %+v", state)
	}
	// Requesting Open With off cannot remove the static declaration; it only
	// produces a non-blocking warning.
	desiredOff := desired
	desiredOff.OpenWith = false
	offPlan := mustPlan(t, m, desiredOff)
	if !hasComponentFinding(offPlan.Warnings, CodeCannotDisableReadOnly, ComponentOpenWith) {
		t.Fatalf("warnings = %+v, want cannotDisableReadOnly", offPlan.Warnings)
	}
	if len(offPlan.Steps) != 0 || len(offPlan.Blockers) != 0 {
		t.Fatalf("disable read-only plan = steps %+v blockers %+v", offPlan.Steps, offPlan.Blockers)
	}
	mustApply(t, m, offPlan)
	state, err = m.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.OpenWith.Status != StatusReadOnly || !state.OpenWith.Active || !state.Enabled {
		t.Fatalf("read-only Open With turned off: %+v", state)
	}
	cleanup := mustCleanupPlan(t, m)
	if !hasComponentFinding(cleanup.Warnings, CodeNotRemovedReadOnly, ComponentOpenWith) {
		t.Fatalf("cleanup warnings = %+v, want notRemovedReadOnly", cleanup.Warnings)
	}
	if len(cleanup.Blockers) != 0 {
		t.Fatalf("cleanup blockers = %+v", cleanup.Blockers)
	}
	for _, step := range cleanup.Steps {
		if step.Item.Component == ComponentOpenWith {
			t.Fatalf("cleanup tried to remove read-only Open With: %+v", step)
		}
	}
	mustCleanup(t, m, cleanup)
	state, err = m.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.OpenWith.Status != StatusReadOnly || !state.OpenWith.Active || state.ContextMenu.Status != StatusOff || !state.Enabled {
		t.Fatalf("state after cleanup = %+v", state)
	}
	if len(a.snapshot().Items) != 0 {
		t.Fatalf("items after cleanup = %+v", a.snapshot().Items)
	}
}

func TestBlockedAndUnsupportedComponents(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	blockReason := &Reason{Code: "signingRequired", Message: "a trusted signed package is required"}
	a.setInfo(func(p *PlatformInfo) {
		p.Platform = "win-test"
		p.ContextMenu = ComponentInfo{Supported: true, Mode: "win11.sparse", Blocked: blockReason}
	})
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	desired := Desired{ContextMenu: true}
	state, err := m.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.ContextMenu.Status != StatusBlocked || state.ContextMenu.Active || !hasReason(state.ContextMenu.Reasons, "signingRequired") {
		t.Fatalf("blocked state = %+v", state.ContextMenu)
	}
	plan := mustPlan(t, m, desired)
	if !hasComponentFinding(plan.Blockers, CodeComponentBlocked, ComponentContextMenu) || len(plan.Steps) != 0 {
		t.Fatalf("blocked plan = steps %+v blockers %+v", plan.Steps, plan.Blockers)
	}
	res, err := m.Apply(ctx, plan, confirmFor(plan))
	if !errors.Is(err, ErrIncomplete) || res.Complete {
		t.Fatalf("blocked apply = complete %v err %v", res.Complete, err)
	}
	_, _, _, mutations := a.counts()
	if mutations != 0 {
		t.Fatalf("blocked apply performed %d mutations", mutations)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("state file created by blocked apply with no items")
	}

	// Unblock, apply, then block again: cleanup must still remove owned items.
	a.setInfo(func(p *PlatformInfo) { p.ContextMenu.Blocked = nil })
	applyPlan := mustPlan(t, m, desired)
	mustApply(t, m, applyPlan)
	a.setInfo(func(p *PlatformInfo) { p.ContextMenu.Blocked = blockReason })
	state, err = m.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.ContextMenu.Status != StatusBlocked || !state.ContextMenu.Active {
		t.Fatalf("blocked applied state = %+v", state.ContextMenu)
	}
	cleanup := mustCleanupPlan(t, m)
	if len(cleanup.Blockers) != 0 || len(cleanup.Steps) != 4 {
		t.Fatalf("cleanup while blocked = steps %+v blockers %+v", cleanup.Steps, cleanup.Blockers)
	}
	mustCleanup(t, m, cleanup)
	if items := a.snapshot().Items; len(items) != 0 {
		t.Fatalf("items remain after blocked cleanup: %+v", items)
	}

	// Unsupported component: desired true is blocked, cleanup with no
	// ownership is a successful no-op.
	b := newFakeAdapter()
	b.setInfo(func(p *PlatformInfo) {
		p.Platform = "linux-test"
		p.OpenWith = ComponentInfo{Supported: false}
	})
	bm, err := New(b, Options{StateDir: t.TempDir(), AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	bstate, err := bm.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if bstate.OpenWith.Status != StatusUnsupported || bstate.OpenWith.Active || !bstate.Supported {
		t.Fatalf("unsupported state = %+v", bstate)
	}
	bplan := mustPlan(t, bm, Desired{OpenWith: true})
	if !hasComponentFinding(bplan.Blockers, CodeComponentUnsupported, ComponentOpenWith) || len(bplan.Steps) != 0 {
		t.Fatalf("unsupported plan = steps %+v blockers %+v", bplan.Steps, bplan.Blockers)
	}
	bres, err := bm.Apply(ctx, bplan, confirmFor(bplan))
	if !errors.Is(err, ErrIncomplete) || bres.Complete {
		t.Fatalf("unsupported apply = complete %v err %v", bres.Complete, err)
	}
	bc := mustCleanupPlan(t, bm)
	if len(bc.Steps) != 0 || len(bc.Blockers) != 0 {
		t.Fatalf("unsupported cleanup plan = %+v", bc)
	}
	mustCleanup(t, bm, bc)
}

func TestNeedsReapplyOnManifestAndAppVersionChange(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.2.3"})
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, m, mustPlan(t, m, fullDesired()))
	a.setInfo(func(p *PlatformInfo) { p.ManifestVersion = "manifest-2" })
	state, err := m.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !state.NeedsReapply || state.OpenWith.Status != StatusNeedsReapply || state.ContextMenu.Status != StatusNeedsReapply {
		t.Fatalf("manifest change state = %+v", state)
	}
	if !hasReason(state.ContextMenu.Reasons, CodeManifestChanged) || !hasReason(state.OpenWith.Reasons, CodeManifestChanged) {
		t.Fatalf("manifest change reasons = %+v / %+v", state.OpenWith.Reasons, state.ContextMenu.Reasons)
	}
	plan := mustPlan(t, m, fullDesired())
	if len(plan.Steps) != 0 || len(plan.Blockers) != 0 {
		t.Fatalf("manifest-only change plan = %+v", plan)
	}
	mustApply(t, m, plan)
	state, err = m.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.NeedsReapply || state.OpenWith.Status != StatusApplied {
		t.Fatalf("state after reapply = %+v", state)
	}
	st := parseStateFile(t, stateDir)
	if st.ManifestVersion != "manifest-2" || st.AppVersion != "1.2.3" {
		t.Fatalf("state metadata after reapply = %+v", st)
	}

	// A newer app version on the same state sees NeedsReapply and can clear it.
	m2, err := New(a, Options{StateDir: stateDir, AppVersion: "2.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	state, err = m2.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !state.NeedsReapply || !hasReason(state.OpenWith.Reasons, CodeAppVersionChanged) {
		t.Fatalf("app version change state = %+v", state)
	}
	mustApply(t, m2, mustPlan(t, m2, fullDesired()))
	state, err = m2.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.NeedsReapply || state.OpenWith.Status != StatusApplied {
		t.Fatalf("state after app version reapply = %+v", state)
	}
	if st := parseStateFile(t, stateDir); st.AppVersion != "2.0.0" {
		t.Fatalf("stored app version = %q", st.AppVersion)
	}
}

func TestDesiredAndOptionsValidation(t *testing.T) {
	a := newFakeAdapter()
	if _, err := New(nil, Options{StateDir: t.TempDir()}); !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("nil adapter error = %v", err)
	}
	badOpts := []Options{
		{StateDir: ""},
		{StateDir: "relative/path"},
		{StateDir: "/"},
		{StateDir: "/tmp/with\x00nul"},
		{StateDir: t.TempDir(), AppVersion: "bad\x00"},
		{StateDir: t.TempDir(), AppVersion: strings.Repeat("v", 129)},
	}
	for i, opts := range badOpts {
		if _, err := New(a, opts); !errors.Is(err, ErrInvalidOptions) {
			t.Fatalf("bad option %d error = %v, want ErrInvalidOptions", i, err)
		}
	}
	m, err := New(a, Options{StateDir: t.TempDir(), AppVersion: "1.0"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	badDesired := []Desired{
		{Language: "fr"},
		{CommandIDs: []string{"archive.nope"}},
		{CommandIDs: []string{"archive.open", "archive.open"}},
		{CommandIDs: append(shellbridge.CommandIDs(), "archive.open")},
		{CommandIDs: []string{"password=TOPSECRET"}},
	}
	for i, d := range badDesired {
		_, err := m.Plan(ctx, d)
		if !errors.Is(err, ErrInvalidDesired) {
			t.Fatalf("bad desired %d error = %v, want ErrInvalidDesired", i, err)
		}
		if err != nil && strings.Contains(err.Error(), "TOPSECRET") {
			t.Fatalf("error leaks value: %v", err)
		}
	}
	allIDs := shellbridge.CommandIDs()
	if len(allIDs) != 20 {
		t.Fatalf("shellbridge command count = %d", len(allIDs))
	}
	good := Desired{OpenWith: true, ContextMenu: true, CommandIDs: allIDs, LegacyExtras: true, Language: LanguageChineseSimplified}
	if _, err := m.Plan(ctx, good); err != nil {
		t.Fatalf("valid desired rejected: %v", err)
	}
	emptyLang := Desired{ContextMenu: true, CommandIDs: DefaultPolicyCommandIDs()}
	if _, err := m.Plan(ctx, emptyLang); err != nil {
		t.Fatalf("empty language desired rejected: %v", err)
	}
}

func TestAdapterErrorsAndMalformedData(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	plan := mustPlan(t, m, fullDesired())
	boom := errors.New("adapter boom")
	a.compileErr = boom
	if _, err := m.Plan(ctx, fullDesired()); !errors.Is(err, boom) {
		t.Fatalf("Plan compile error = %v", err)
	}
	if _, err := m.Apply(ctx, plan, confirmFor(plan)); !errors.Is(err, boom) {
		t.Fatalf("Apply compile error = %v", err)
	}
	a.compileErr = nil
	a.inspectErr = boom
	if _, err := m.Inspect(ctx); !errors.Is(err, boom) {
		t.Fatalf("Inspect error = %v", err)
	}
	if _, err := m.Plan(ctx, fullDesired()); !errors.Is(err, boom) {
		t.Fatalf("Plan inspect error = %v", err)
	}
	if res, err := m.Apply(ctx, plan, confirmFor(plan)); !errors.Is(err, boom) || res.Complete {
		t.Fatalf("Apply inspect error = complete %v err %v", res.Complete, err)
	}
	a.inspectErr = nil
	a.infoErr = boom
	if _, err := m.Inspect(ctx); !errors.Is(err, boom) {
		t.Fatalf("Inspect info error = %v", err)
	}
	a.infoErr = nil
	_, _, _, mutations := a.counts()
	if mutations != 0 {
		t.Fatalf("adapter error runs performed %d mutations", mutations)
	}
	if _, ok := stateBytes(t, stateDir); ok {
		t.Fatal("state file created after adapter errors")
	}

	// Invalid Info reports.
	invalidInfos := []PlatformInfo{
		{Platform: "", ManifestVersion: "m"},
		{Platform: "p", ManifestVersion: ""},
		{Platform: "p", ManifestVersion: "m", OpenWith: ComponentInfo{ReadOnly: true}},
		{Platform: "p", ManifestVersion: "m", ContextMenu: ComponentInfo{Blocked: &Reason{Code: "x"}}},
		{Platform: "p", ManifestVersion: "m", OpenWith: ComponentInfo{Supported: true, Mode: strings.Repeat("m", maxModeBytes+1)}},
	}
	for i, info := range invalidInfos {
		bad := newFakeAdapter()
		bad.info = info
		bm, err := New(bad, Options{StateDir: t.TempDir(), AppVersion: "1.0.0"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bm.Inspect(ctx); !errors.Is(err, ErrInvalidAdapter) {
			t.Fatalf("invalid info %d error = %v, want ErrInvalidAdapter", i, err)
		}
	}
	// Invalid snapshot: duplicate component/item.
	dup := newFakeAdapter()
	dup.setLiveOverride(
		Item{Component: ComponentOpenWith, ID: "same", Value: "a"},
		Item{Component: ComponentOpenWith, ID: "same", Value: "b"},
	)
	dm, err := New(dup, Options{StateDir: t.TempDir(), AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dm.Inspect(ctx); !errors.Is(err, ErrInvalidAdapter) {
		t.Fatalf("duplicate snapshot error = %v", err)
	}
	// Invalid component in snapshot.
	badComp := newFakeAdapter()
	badComp.setLiveOverride(Item{Component: Component("bogus"), ID: "x", Value: "v"})
	cm, err := New(badComp, Options{StateDir: t.TempDir(), AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cm.Inspect(ctx); !errors.Is(err, ErrInvalidAdapter) {
		t.Fatalf("bad component snapshot error = %v", err)
	}

	// Compile returns an item for a disabled component.
	badTarget := newFakeAdapter()
	badTarget.setCompileOverride(Item{Component: ComponentOpenWith, ID: "x", Value: "v"})
	tm, err := New(badTarget, Options{StateDir: t.TempDir(), AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tm.Plan(ctx, Desired{ContextMenu: true}); !errors.Is(err, ErrInvalidAdapter) {
		t.Fatalf("target for disabled component error = %v", err)
	}
	// Duplicate target items.
	dupTarget := newFakeAdapter()
	dupTarget.setCompileOverride(
		Item{Component: ComponentContextMenu, ID: "x", Value: "a"},
		Item{Component: ComponentContextMenu, ID: "x", Value: "b"},
	)
	dtm, err := New(dupTarget, Options{StateDir: t.TempDir(), AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dtm.Plan(ctx, Desired{ContextMenu: true}); !errors.Is(err, ErrInvalidAdapter) {
		t.Fatalf("duplicate target error = %v", err)
	}
	// Target for a read-only component.
	ro := newFakeAdapter()
	ro.setInfo(func(p *PlatformInfo) { p.OpenWith = ComponentInfo{Supported: true, ReadOnly: true, Present: true} })
	ro.setCompileOverride(Item{Component: ComponentOpenWith, ID: "x", Value: "v"})
	rom, err := New(ro, Options{StateDir: t.TempDir(), AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rom.Plan(ctx, Desired{OpenWith: true}); !errors.Is(err, ErrInvalidAdapter) {
		t.Fatalf("target for read-only error = %v", err)
	}
}

func TestPlatformMismatchAndCleanupConfirmation(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	a := newFakeAdapter()
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	emptyCleanup := mustCleanupPlan(t, m)
	if len(emptyCleanup.Steps) != 0 {
		t.Fatalf("empty cleanup steps = %d", len(emptyCleanup.Steps))
	}
	mustApply(t, m, mustPlan(t, m, fullDesired()))
	// The old empty cleanup plan is stale once items are owned.
	if _, err := m.Cleanup(ctx, emptyCleanup, confirmFor(emptyCleanup)); !errors.Is(err, ErrStalePlan) {
		t.Fatalf("stale cleanup error = %v, want ErrStalePlan", err)
	}
	_, _, _, mutations := a.counts()
	if mutations != 8 {
		t.Fatalf("stale cleanup changed mutations: %d", mutations)
	}
	if _, err := m.Cleanup(ctx, mustCleanupPlan(t, m), Confirmation{PlanDigest: mustCleanupPlan(t, m).Digest}); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("cleanup without explicit error = %v", err)
	}
	// Stored state for another platform fails closed.
	a.setInfo(func(p *PlatformInfo) { p.Platform = "otheros" })
	if _, err := m.Inspect(ctx); !errors.Is(err, ErrStatePlatform) {
		t.Fatalf("platform mismatch Inspect error = %v", err)
	}
	if _, err := m.Plan(ctx, fullDesired()); !errors.Is(err, ErrStatePlatform) {
		t.Fatalf("platform mismatch Plan error = %v", err)
	}
	if _, err := m.PlanCleanup(ctx); !errors.Is(err, ErrStatePlatform) {
		t.Fatalf("platform mismatch PlanCleanup error = %v", err)
	}
}

func TestOwnershipLogContainsNoItemValuesOrSecrets(t *testing.T) {
	stateDir := t.TempDir()
	a := newFakeAdapter()
	const (
		pathMarker   = "APPPATH-SECRET-MARKER"
		policyMarker = "POLICY-SECRET-MARKER"
	)
	a.appPath = "C:\\Users\\alice\\" + pathMarker
	a.policyVersion = policyMarker
	m, err := New(a, Options{StateDir: stateDir, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, m, mustPlan(t, m, fullDesired()))
	data, ok := stateBytes(t, stateDir)
	if !ok {
		t.Fatal("state file missing")
	}
	text := string(data)
	if strings.Contains(text, pathMarker) || strings.Contains(text, policyMarker) {
		t.Fatalf("state file contains an item value: %s", text)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"schema", "platform", "appVersion", "manifestVersion", "desired", "entries", "lastPlanDigest"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("state file missing key %q", key)
		}
	}
	if len(raw) != 7 {
		t.Fatalf("state file has unexpected keys: %v", raw)
	}
	st := parseStateFile(t, stateDir)
	for _, e := range st.Entries {
		if !validFingerprint(e.Fingerprint) {
			t.Fatalf("invalid fingerprint %q", e.Fingerprint)
		}
	}
}
