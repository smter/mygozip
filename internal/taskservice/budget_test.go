package taskservice

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/resourcebudget"
	"mygozip/internal/task"
)

func budgetPolicy(t *testing.T, runBytes, sharedBytes int64, slots, entries int, listing int64) resourcebudget.Policy {
	t.Helper()
	p := resourcebudget.Policy{
		MaxRunBytes: runBytes, SharedBytes: sharedBytes, MaxConcurrentRuns: slots,
		MaxEntries: entries, MaxListingBytes: listing,
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("bad test policy: %v", err)
	}
	return p
}

func newBudget(t *testing.T, p resourcebudget.Policy) *resourcebudget.Budget {
	t.Helper()
	b, err := resourcebudget.NewBudget(p)
	if err != nil {
		t.Fatalf("NewBudget: %v", err)
	}
	return b
}

func newBudgetService(t *testing.T, engine archive.Engine, budget *resourcebudget.Budget) *Service {
	t.Helper()
	svc, err := New(Options{Engine: engine, Budget: budget})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

func mustLevel(t *testing.T, level archive.CompressionLevel) archive.LevelSelection {
	t.Helper()
	sel, err := archive.ExplicitLevel(level)
	if err != nil {
		t.Fatalf("ExplicitLevel(%d): %v", level, err)
	}
	return sel
}

func mustAutoOmit(t *testing.T, key string) archive.ParameterValue {
	t.Helper()
	p, err := archive.NewAutoOmitParameter(key)
	if err != nil {
		t.Fatalf("NewAutoOmitParameter(%s): %v", key, err)
	}
	return p
}

func mustCustomParam(t *testing.T, key, value string) archive.ParameterValue {
	t.Helper()
	p, err := archive.NewCustomParameter(key, value)
	if err != nil {
		t.Fatalf("NewCustomParameter(%s): %v", key, err)
	}
	return p
}

func mustAutoSendDefault(t *testing.T, key, value string) archive.ParameterValue {
	t.Helper()
	p, err := archive.NewAutoSendDefaultParameter(key, value)
	if err != nil {
		t.Fatalf("NewAutoSendDefaultParameter(%s): %v", key, err)
	}
	return p
}

func resolvedParams(codec archive.Codec, level archive.LevelSelection, params ...archive.ParameterValue) *archive.ResolvedParameters {
	return &archive.ResolvedParameters{Codec: codec, Level: level, Encryption: archive.Encryption{Mode: archive.EncryptionNone}, Parameters: params}
}

func budgetCreatePlan(t *testing.T, label, root string, params *archive.ResolvedParameters) archive.OperationPlan {
	t.Helper()
	if params == nil {
		params = resolvedParams("", archive.AutoLevel())
	}
	plan := archive.OperationPlan{
		PlanID:     "plan-" + label,
		SnapshotID: "snap-test",
		Build:      archive.BuildInfo{UpstreamTag: "7.0.1935.0", UpstreamCommit: "test", Protocol: 1},
		Operation:  archive.OperationCreate,
		Format:     archive.Format7z,
		Source:     archive.Source{Inputs: []string{filepath.Join(root, "input-"+label+".txt")}, Fingerprint: "fp-" + label},
		Target:     archive.Target{Root: root, Name: "out-" + label + ".7z"},
		Parameters: params,
		Overwrite:  archive.OverwriteAsk,
	}
	if err := plan.Validate(); err != nil {
		t.Fatalf("bad budget create plan %s: %v", label, err)
	}
	return plan
}

func createBudgetJob(t *testing.T, label, root string, params *archive.ResolvedParameters) JobIntent {
	t.Helper()
	return JobIntent{BatchID: task.BatchID("batch-" + label), CommandID: command.IDArchiveCreate7z, Plan: budgetCreatePlan(t, label, root, params)}
}

func budgetTestJob(t *testing.T, label string) JobIntent {
	t.Helper()
	dir := t.TempDir()
	plan := archive.OperationPlan{
		PlanID:     "test-plan-" + label,
		SnapshotID: "snap-test",
		Build:      archive.BuildInfo{UpstreamTag: "7.0.1935.0", UpstreamCommit: "test", Protocol: 1},
		Operation:  archive.OperationTest,
		Format:     archive.Format7z,
		Source:     archive.Source{Archive: &archive.ArchiveRef{Path: filepath.Join(dir, "sample.7z")}, Fingerprint: "test-fp-" + label},
		Overwrite:  archive.OverwriteAsk,
	}
	if err := plan.Validate(); err != nil {
		t.Fatalf("bad budget test plan: %v", err)
	}
	return JobIntent{BatchID: task.BatchID("btest-" + label), CommandID: command.IDArchiveTest, Plan: plan}
}

func submitBudgetJob(t *testing.T, svc *Service, intent JobIntent) TaskView {
	t.Helper()
	view, err := svc.Submit(intent, SubmitOptions{})
	if err != nil {
		t.Fatalf("Submit(%s): %v", intent.BatchID, err)
	}
	return view
}

func awaitBudgetState(t *testing.T, svc *Service, id string, want task.TaskState) TaskView {
	t.Helper()
	return awaitView(t, svc, id, func(v TaskView) bool { return v.State == want })
}

func awaitBudgetStarted(t *testing.T, ch <-chan string, n int) []string {
	t.Helper()
	got := make([]string, 0, n)
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for len(got) < n {
		select {
		case id := <-ch:
			got = append(got, id)
		case <-timeout.C:
			t.Fatalf("timed out waiting for %d started runs; got %v", n, got)
		}
	}
	return got
}

func startedSet(got []string) map[string]bool {
	out := make(map[string]bool, len(got))
	for _, id := range got {
		out[id] = true
	}
	return out
}

func requireUsage(t *testing.T, budget *resourcebudget.Budget, used, active, retained int64, slots, activeLeases, retainedLeases int) {
	t.Helper()
	u := budget.Usage()
	if u.UsedBytes != used || u.ActiveBytes != active || u.RetainedBytes != retained ||
		u.ActiveSlots != slots || u.ActiveLeases != activeLeases || u.RetainedLeases != retainedLeases {
		t.Fatalf("usage = used %d active %d retained %d slots %d activeLeases %d retainedLeases %d; want used %d active %d retained %d slots %d activeLeases %d retainedLeases %d",
			u.UsedBytes, u.ActiveBytes, u.RetainedBytes, u.ActiveSlots, u.ActiveLeases, u.RetainedLeases,
			used, active, retained, slots, activeLeases, retainedLeases)
	}
}

// budgetRunGate blocks each engine run until its own plan channel is opened or
// the run context is cancelled. Every channel is opened during cleanup so a
// failed assertion can never leave a run or Close wait blocked.
type budgetRunGate struct {
	started chan string
	mu      sync.Mutex
	release map[string]chan struct{}
	opened  map[string]bool
	finish  func(ctx context.Context, planID string) (archive.RunResult, error)
}

func newBudgetRunGate(t *testing.T, planIDs ...string) *budgetRunGate {
	t.Helper()
	g := &budgetRunGate{
		started: make(chan string, len(planIDs)+4),
		release: make(map[string]chan struct{}),
		opened:  make(map[string]bool),
	}
	for _, id := range planIDs {
		g.release[id] = make(chan struct{})
	}
	t.Cleanup(g.openAll)
	return g
}

func (g *budgetRunGate) open(planID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.opened[planID] {
		return
	}
	ch, ok := g.release[planID]
	if !ok {
		return
	}
	close(ch)
	g.opened[planID] = true
}

func (g *budgetRunGate) openAll() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for id, ch := range g.release {
		if !g.opened[id] {
			close(ch)
			g.opened[id] = true
		}
	}
}

func (g *budgetRunGate) run(ctx context.Context, plan archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
	finish := g.finish
	if finish == nil {
		finish = func(context.Context, string) (archive.RunResult, error) {
			return archive.RunResult{Status: archive.RunCompleted}, nil
		}
	}
	select {
	case g.started <- plan.PlanID:
	case <-ctx.Done():
		return finish(ctx, plan.PlanID)
	}
	g.mu.Lock()
	ch := g.release[plan.PlanID]
	g.mu.Unlock()
	if ch == nil {
		<-ctx.Done()
		return finish(ctx, plan.PlanID)
	}
	select {
	case <-ch:
		return finish(ctx, plan.PlanID)
	case <-ctx.Done():
		return finish(ctx, plan.PlanID)
	}
}

func TestTaskServiceResourceAdmissionSharedLimitAndRelease(t *testing.T) {
	policy := budgetPolicy(t, 1<<20, 2<<20, 2, 100, 1<<20)
	budget := newBudget(t, policy)
	gate := newBudgetRunGate(t, "plan-a", "plan-b", "plan-c")
	svc := newBudgetService(t, &fakeEngine{run: gate.run}, budget)
	a := submitBudgetJob(t, svc, createBudgetJob(t, "a", t.TempDir(), nil))
	b := submitBudgetJob(t, svc, createBudgetJob(t, "b", t.TempDir(), nil))
	c := submitBudgetJob(t, svc, createBudgetJob(t, "c", t.TempDir(), nil))
	if view := findView(svc, a.ID); view == nil || view.State != task.Running {
		t.Fatalf("first staging task = %+v, want Running", view)
	}
	if view := findView(svc, b.ID); view == nil || view.State != task.Running {
		t.Fatalf("second staging task = %+v, want Running", view)
	}
	if view := findView(svc, c.ID); view == nil || view.State != task.Queued {
		t.Fatalf("third staging task = %+v, want Queued with no lease", view)
	}
	started := startedSet(awaitBudgetStarted(t, gate.started, 2))
	if len(started) != 2 || !started["plan-a"] || !started["plan-b"] || len(gate.started) != 0 {
		t.Fatalf("started runs = %v, want exactly plan-a and plan-b", started)
	}
	requireUsage(t, budget, 2<<20, 2<<20, 0, 2, 2, 0)
	gate.open("plan-a")
	gate.open("plan-b")
	gate.open("plan-c")
	awaitTerminal(t, svc, a.ID)
	awaitTerminal(t, svc, b.ID)
	awaitTerminal(t, svc, c.ID)
	requireUsage(t, budget, 0, 0, 0, 0, 0, 0)
}

func TestTaskServiceResourceLegacyNilBudgetKeepsOldBehavior(t *testing.T) {
	gate := newBudgetRunGate(t, "plan-a", "plan-b", "plan-c")
	svc := newTestService(t, &fakeEngine{run: gate.run}, nil)
	a := submitBudgetJob(t, svc, createBudgetJob(t, "a", t.TempDir(), nil))
	b := submitBudgetJob(t, svc, createBudgetJob(t, "b", t.TempDir(), nil))
	c := submitBudgetJob(t, svc, createBudgetJob(t, "c", t.TempDir(), nil))
	for _, id := range []string{a.ID, b.ID, c.ID} {
		if view := findView(svc, id); view == nil || view.State != task.Running {
			t.Fatalf("legacy nil-budget task %s = %+v, want Running", id, view)
		}
	}
	started := startedSet(awaitBudgetStarted(t, gate.started, 3))
	if len(started) != 3 {
		t.Fatalf("legacy nil-budget started runs = %v, want all three", started)
	}
	gate.openAll()
	awaitTerminal(t, svc, a.ID)
	awaitTerminal(t, svc, b.ID)
	awaitTerminal(t, svc, c.ID)
}

func TestTaskServiceResourceLockConflictDoesNotCreateBudgetBarrier(t *testing.T) {
	policy := budgetPolicy(t, 1<<20, 2<<20, 2, 100, 1<<20)
	budget := newBudget(t, policy)
	gate := newBudgetRunGate(t, "plan-a", "plan-b", "plan-c")
	svc := newBudgetService(t, &fakeEngine{run: gate.run}, budget)
	sharedRoot := t.TempDir()
	a := submitBudgetJob(t, svc, createBudgetJob(t, "a", sharedRoot, nil))
	b := submitBudgetJob(t, svc, createBudgetJob(t, "b", sharedRoot, nil))
	c := submitBudgetJob(t, svc, createBudgetJob(t, "c", t.TempDir(), nil))
	if view := findView(svc, a.ID); view == nil || view.State != task.Running {
		t.Fatalf("first task = %+v, want Running", view)
	}
	if view := findView(svc, b.ID); view == nil || view.State != task.Queued {
		t.Fatalf("lock-conflicting task = %+v, want Queued", view)
	}
	if view := findView(svc, c.ID); view == nil || view.State != task.Running {
		t.Fatalf("later disjoint task = %+v, want Running despite earlier lock-busy task", view)
	}
	started := startedSet(awaitBudgetStarted(t, gate.started, 2))
	if !started["plan-a"] || !started["plan-c"] {
		t.Fatalf("started runs = %v, want plan-a and plan-c", started)
	}
	requireUsage(t, budget, 2<<20, 2<<20, 0, 2, 2, 0)
	gate.openAll()
	awaitTerminal(t, svc, a.ID)
	awaitTerminal(t, svc, b.ID)
	awaitTerminal(t, svc, c.ID)
	requireUsage(t, budget, 0, 0, 0, 0, 0, 0)
}

func TestTaskServiceResourceFIFOBarrierAndNonStaging(t *testing.T) {
	policy := budgetPolicy(t, 1<<20, 4<<20, 2, 100, 1<<20)
	budget := newBudget(t, policy)
	gate := newBudgetRunGate(t, "plan-a", "plan-b", "plan-c", "test-plan-d")
	svc := newBudgetService(t, &fakeEngine{run: gate.run}, budget)
	heavy := resolvedParams(archive.CodecLZMA2, mustLevel(t, archive.LevelMaximum), mustAutoOmit(t, "d"))
	a := submitBudgetJob(t, svc, createBudgetJob(t, "a", t.TempDir(), nil))
	b := submitBudgetJob(t, svc, createBudgetJob(t, "b", t.TempDir(), heavy))
	c := submitBudgetJob(t, svc, createBudgetJob(t, "c", t.TempDir(), nil))
	d := submitBudgetJob(t, svc, budgetTestJob(t, "d"))
	if view := findView(svc, a.ID); view == nil || view.State != task.Running {
		t.Fatalf("active normal task = %+v, want Running", view)
	}
	if view := findView(svc, b.ID); view == nil || view.State != task.Queued {
		t.Fatalf("heavy exclusive task = %+v, want Queued behind active normal", view)
	}
	if view := findView(svc, c.ID); view == nil || view.State != task.Queued {
		t.Fatalf("later normal staging task = %+v, want Queued behind the FIFO budget barrier", view)
	}
	if view := findView(svc, d.ID); view == nil || view.State != task.Running {
		t.Fatalf("non-staging Test task = %+v, want Running (not blocked by staging budget barrier)", view)
	}
	requireUsage(t, budget, 1<<20, 1<<20, 0, 1, 1, 0)
	gate.open("plan-a")
	awaitBudgetState(t, svc, b.ID, task.Running)
	if view := findView(svc, c.ID); view == nil || view.State != task.Queued {
		t.Fatalf("later normal staging task after heavy starts = %+v, want Queued (exclusive slots held)", view)
	}
	requireUsage(t, budget, 1<<20, 1<<20, 0, 2, 1, 0)
	gate.open("plan-b")
	awaitBudgetState(t, svc, c.ID, task.Running)
	gate.open("plan-c")
	gate.open("test-plan-d")
	for _, id := range []string{a.ID, b.ID, c.ID, d.ID} {
		awaitTerminal(t, svc, id)
	}
	requireUsage(t, budget, 0, 0, 0, 0, 0, 0)
}

func TestTaskServiceResourceQueuedCancelNoLease(t *testing.T) {
	policy := budgetPolicy(t, 1<<20, 1<<20, 1, 100, 1<<20)
	budget := newBudget(t, policy)
	gate := newBudgetRunGate(t, "plan-a", "plan-b", "plan-c")
	svc := newBudgetService(t, &fakeEngine{run: gate.run}, budget)
	a := submitBudgetJob(t, svc, createBudgetJob(t, "a", t.TempDir(), nil))
	b := submitBudgetJob(t, svc, createBudgetJob(t, "b", t.TempDir(), nil))
	if view := findView(svc, b.ID); view == nil || view.State != task.Queued {
		t.Fatalf("queued task = %+v, want Queued", view)
	}
	if err := svc.Cancel(b.ID); err != nil {
		t.Fatalf("Cancel(queued): %v", err)
	}
	awaitBudgetState(t, svc, b.ID, task.Cancelled)
	requireUsage(t, budget, 1<<20, 1<<20, 0, 1, 1, 0)
	c := submitBudgetJob(t, svc, createBudgetJob(t, "c", t.TempDir(), nil))
	if view := findView(svc, c.ID); view == nil || view.State != task.Queued {
		t.Fatalf("task after queued cancel = %+v, want Queued while first run still active", view)
	}
	requireUsage(t, budget, 1<<20, 1<<20, 0, 1, 1, 0)
	gate.open("plan-a")
	gate.open("plan-c")
	awaitTerminal(t, svc, a.ID)
	awaitTerminal(t, svc, c.ID)
	view := awaitBudgetState(t, svc, b.ID, task.Cancelled)
	if view.Result != nil || view.Error != nil {
		t.Fatalf("cancelled queued task carries lease-like outcome: %+v", view)
	}
	requireUsage(t, budget, 0, 0, 0, 0, 0, 0)
}

func TestTaskServiceResourceRunningCancelRetainsUntilRunReturns(t *testing.T) {
	policy := budgetPolicy(t, 1<<20, 1<<20, 1, 100, 1<<20)
	budget := newBudget(t, policy)
	gate := newBudgetRunGate(t, "plan-a")
	cancelHold := make(chan struct{})
	gate.finish = func(ctx context.Context, _ string) (archive.RunResult, error) {
		if ctx.Err() != nil {
			<-cancelHold
			return archive.RunResult{Status: archive.RunCancelled}, nil
		}
		return archive.RunResult{Status: archive.RunCompleted}, nil
	}
	svc := newBudgetService(t, &fakeEngine{run: gate.run}, budget)
	a := submitBudgetJob(t, svc, createBudgetJob(t, "a", t.TempDir(), nil))
	awaitBudgetStarted(t, gate.started, 1)
	if err := svc.Cancel(a.ID); err != nil {
		t.Fatalf("Cancel(running): %v", err)
	}
	awaitBudgetState(t, svc, a.ID, task.Cancelling)
	// The run has not returned yet: the lease stays active.
	requireUsage(t, budget, 1<<20, 1<<20, 0, 1, 1, 0)
	close(cancelHold)
	view := awaitBudgetState(t, svc, a.ID, task.Cancelled)
	if view.Result == nil || view.Result.Status != archive.RunCancelled {
		t.Fatalf("cancelled run result = %+v, want RunCancelled", view.Result)
	}
	requireUsage(t, budget, 0, 0, 0, 0, 0, 0)
}

func TestTaskServiceResourceRunningCancelWithCleanupWarningRetains(t *testing.T) {
	policy := budgetPolicy(t, 1<<20, 1<<20, 1, 100, 1<<20)
	budget := newBudget(t, policy)
	gate := newBudgetRunGate(t, "plan-a")
	cancelHold := make(chan struct{})
	gate.finish = func(ctx context.Context, _ string) (archive.RunResult, error) {
		if ctx.Err() != nil {
			<-cancelHold
			return archive.RunResult{
				Status:   archive.RunCancelled,
				Warnings: []archive.Warning{{Code: "cleanupFailed", Message: "staging cleanup failed"}},
			}, nil
		}
		return archive.RunResult{Status: archive.RunCompleted}, nil
	}
	svc := newBudgetService(t, &fakeEngine{run: gate.run}, budget)
	a := submitBudgetJob(t, svc, createBudgetJob(t, "a", t.TempDir(), nil))
	awaitBudgetStarted(t, gate.started, 1)
	if err := svc.Cancel(a.ID); err != nil {
		t.Fatalf("Cancel(running): %v", err)
	}
	awaitBudgetState(t, svc, a.ID, task.Cancelling)
	requireUsage(t, budget, 1<<20, 1<<20, 0, 1, 1, 0)
	close(cancelHold)
	view := awaitBudgetState(t, svc, a.ID, task.Cancelled)
	if view.Result == nil || view.Result.Status != archive.RunCancelled || len(view.Result.Warnings) != 1 || view.Result.Warnings[0].Code != "cleanupFailed" {
		t.Fatalf("cancelled cleanup result was not preserved: %+v", view.Result)
	}
	requireUsage(t, budget, 1<<20, 0, 1<<20, 0, 0, 1)
}

func TestTaskServiceResourceRetainReleasesSlotButKeepsBytes(t *testing.T) {
	t.Run("bytes full blocks later admission", func(t *testing.T) {
		policy := budgetPolicy(t, 1<<20, 1<<20, 2, 100, 1<<20)
		budget := newBudget(t, policy)
		engine := &fakeEngine{run: func(context.Context, archive.OperationPlan, archive.RunOptions) (archive.RunResult, error) {
			return archive.RunResult{
				Status:   archive.RunCompleted,
				Warnings: []archive.Warning{{Code: "cleanupFailed", Message: "staging cleanup failed"}},
			}, nil
		}}
		svc := newBudgetService(t, engine, budget)
		a := submitBudgetJob(t, svc, createBudgetJob(t, "a", t.TempDir(), nil))
		view := awaitBudgetState(t, svc, a.ID, task.Completed)
		if view.Result == nil || len(view.Result.Warnings) != 1 || view.Result.Warnings[0].Code != "cleanupFailed" {
			t.Fatalf("completed cleanup warning result = %+v", view.Result)
		}
		requireUsage(t, budget, 1<<20, 0, 1<<20, 0, 0, 1)
		// A repeated finish on the terminal task must not settle twice.
		svc.finish(a.ID, archive.RunResult{Status: archive.RunCompleted}, nil)
		requireUsage(t, budget, 1<<20, 0, 1<<20, 0, 0, 1)
		if removed := svc.ClearFinished(); removed != 1 {
			t.Fatalf("ClearFinished removed %d, want 1", removed)
		}
		requireUsage(t, budget, 1<<20, 0, 1<<20, 0, 0, 1)
		b := submitBudgetJob(t, svc, createBudgetJob(t, "b", t.TempDir(), nil))
		if later := findView(svc, b.ID); later == nil || later.State != task.Queued {
			t.Fatalf("later staging task = %+v, want Queued because retained bytes fill the shared ceiling", later)
		}
		requireUsage(t, budget, 1<<20, 0, 1<<20, 0, 0, 1)
		if err := svc.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		// Closing never invents a cleanup proof or frees retained bytes.
		requireUsage(t, budget, 1<<20, 0, 1<<20, 0, 0, 1)
	})
	t.Run("released slot allows another run when bytes fit", func(t *testing.T) {
		policy := budgetPolicy(t, 1<<20, 2<<20, 2, 100, 1<<20)
		budget := newBudget(t, policy)
		engine := &fakeEngine{run: func(_ context.Context, plan archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
			if plan.PlanID == "plan-a" {
				return archive.RunResult{
					Status:   archive.RunCompleted,
					Warnings: []archive.Warning{{Code: "cleanupFailed", Message: "staging cleanup failed"}},
				}, nil
			}
			return archive.RunResult{Status: archive.RunCompleted}, nil
		}}
		svc := newBudgetService(t, engine, budget)
		a := submitBudgetJob(t, svc, createBudgetJob(t, "a", t.TempDir(), nil))
		awaitBudgetState(t, svc, a.ID, task.Completed)
		requireUsage(t, budget, 1<<20, 0, 1<<20, 0, 0, 1)
		b := submitBudgetJob(t, svc, createBudgetJob(t, "b", t.TempDir(), nil))
		awaitBudgetState(t, svc, b.ID, task.Completed)
		requireUsage(t, budget, 1<<20, 0, 1<<20, 0, 0, 1)
	})
}

func TestTaskServiceResourceCleanupClassifiedFromStructuredSignalNotText(t *testing.T) {
	cases := []struct {
		name      string
		run       func(context.Context, archive.OperationPlan, archive.RunOptions) (archive.RunResult, error)
		wantState task.TaskState
		wantBytes int64
		checkErr  func(t *testing.T, view TaskView)
	}{
		{
			name: "error flag true retains",
			run: func(context.Context, archive.OperationPlan, archive.RunOptions) (archive.RunResult, error) {
				return archive.RunResult{}, &enginehost.Error{Code: enginehost.CodeIO, Stage: "extract", Message: "write failed", CleanupIncomplete: true}
			},
			wantState: task.Failed,
			wantBytes: 1 << 20,
			checkErr: func(t *testing.T, view TaskView) {
				if view.Error == nil || view.Error.Code != enginehost.CodeIO || !view.Error.CleanupIncomplete {
					t.Fatalf("failed error = %+v, want IO with CleanupIncomplete", view.Error)
				}
			},
		},
		{
			name: "error text without flag releases",
			run: func(context.Context, archive.OperationPlan, archive.RunOptions) (archive.RunResult, error) {
				return archive.RunResult{}, &enginehost.Error{Code: enginehost.CodeIO, Stage: "extract", Message: "staging cleanup failed: staging output removed"}
			},
			wantState: task.Failed,
			wantBytes: 0,
			checkErr: func(t *testing.T, view TaskView) {
				if view.Error == nil || view.Error.Code != enginehost.CodeIO || view.Error.CleanupIncomplete {
					t.Fatalf("failed error = %+v, want IO without CleanupIncomplete", view.Error)
				}
			},
		},
		{
			name: "result message text without cleanup code releases",
			run: func(context.Context, archive.OperationPlan, archive.RunOptions) (archive.RunResult, error) {
				return archive.RunResult{
					Status:   archive.RunCompleted,
					Warnings: []archive.Warning{{Code: "someOtherWarning", Message: "staging cleanup failed"}},
				}, nil
			},
			wantState: task.Completed,
			wantBytes: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policy := budgetPolicy(t, 1<<20, 2<<20, 1, 100, 1<<20)
			budget := newBudget(t, policy)
			svc := newBudgetService(t, &fakeEngine{run: tc.run}, budget)
			a := submitBudgetJob(t, svc, createBudgetJob(t, "a", t.TempDir(), nil))
			view := awaitBudgetState(t, svc, a.ID, tc.wantState)
			if tc.checkErr != nil {
				tc.checkErr(t, view)
			}
			if tc.wantBytes == 0 {
				requireUsage(t, budget, 0, 0, 0, 0, 0, 0)
			} else {
				requireUsage(t, budget, tc.wantBytes, 0, tc.wantBytes, 0, 0, 1)
			}
		})
	}
}

func TestTaskServiceResourceCloseCleanAndRetained(t *testing.T) {
	t.Run("clean close releases", func(t *testing.T) {
		policy := budgetPolicy(t, 1<<20, 1<<20, 1, 100, 1<<20)
		budget := newBudget(t, policy)
		engine := &fakeEngine{run: func(ctx context.Context, _ archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
			<-ctx.Done()
			return archive.RunResult{Status: archive.RunCancelled}, nil
		}}
		svc := newBudgetService(t, engine, budget)
		a := submitBudgetJob(t, svc, createBudgetJob(t, "a", t.TempDir(), nil))
		requireUsage(t, budget, 1<<20, 1<<20, 0, 1, 1, 0)
		if err := svc.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		view := awaitBudgetState(t, svc, a.ID, task.Cancelled)
		if view.Result == nil || view.Result.Status != archive.RunCancelled {
			t.Fatalf("cancelled result = %+v", view.Result)
		}
		requireUsage(t, budget, 0, 0, 0, 0, 0, 0)
	})
	t.Run("close with cleanup warning retains", func(t *testing.T) {
		policy := budgetPolicy(t, 1<<20, 1<<20, 1, 100, 1<<20)
		budget := newBudget(t, policy)
		engine := &fakeEngine{run: func(ctx context.Context, _ archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
			<-ctx.Done()
			return archive.RunResult{
				Status:   archive.RunCancelled,
				Warnings: []archive.Warning{{Code: "cleanupFailed", Message: "private snapshot cleanup failed"}},
			}, nil
		}}
		svc := newBudgetService(t, engine, budget)
		a := submitBudgetJob(t, svc, createBudgetJob(t, "a", t.TempDir(), nil))
		if err := svc.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		view := awaitBudgetState(t, svc, a.ID, task.Cancelled)
		if view.Result == nil || len(view.Result.Warnings) != 1 || view.Result.Warnings[0].Code != "cleanupFailed" {
			t.Fatalf("cancelled cleanup warning result = %+v", view.Result)
		}
		requireUsage(t, budget, 1<<20, 0, 1<<20, 0, 0, 1)
	})
}

func TestTaskServiceResourceClassification(t *testing.T) {
	levelAuto := archive.AutoLevel()
	level5 := mustLevel(t, archive.LevelNormal)
	level7 := mustLevel(t, archive.LevelMaximum)
	level9 := mustLevel(t, archive.LevelUltra)
	d32 := mustCustomParam(t, "d", "33554432b")
	d64 := mustCustomParam(t, "d", "67108864b")
	mem32 := mustCustomParam(t, "mem", "33554432b")
	heavy7 := resolvedParams(archive.CodecLZMA2, level7, mustAutoOmit(t, "d"))
	cases := []struct {
		name   string
		op     archive.Operation
		format archive.Format
		params *archive.ResolvedParameters
		want   bool
	}{
		{"extract is never heavy", archive.OperationExtract, archive.Format7z, heavy7, false},
		{"test is never heavy", archive.OperationTest, archive.Format7z, heavy7, false},
		{"hash is never heavy", archive.OperationHash, archive.Format7z, heavy7, false},
		{"7z LZMA2 level 7 AutoOmit d is heavy", archive.OperationCreate, archive.Format7z, heavy7, true},
		{"7z LZMA2 level 9 AutoOmit d is heavy", archive.OperationCreate, archive.Format7z, resolvedParams(archive.CodecLZMA2, level9, mustAutoOmit(t, "d")), true},
		{"7z LZMA2 level 5 AutoOmit d is not heavy", archive.OperationCreate, archive.Format7z, resolvedParams(archive.CodecLZMA2, level5, mustAutoOmit(t, "d")), false},
		{"7z LZMA2 Auto level is not heavy", archive.OperationCreate, archive.Format7z, resolvedParams(archive.CodecLZMA2, levelAuto, mustAutoOmit(t, "d")), false},
		{"7z LZMA2 level 7 explicit 32 MiB is not heavy", archive.OperationCreate, archive.Format7z, resolvedParams(archive.CodecLZMA2, level7, d32), false},
		{"7z LZMA2 level 7 explicit 64 MiB is heavy", archive.OperationCreate, archive.Format7z, resolvedParams(archive.CodecLZMA2, level7, d64), true},
		{"7z LZMA2 Auto level explicit 64 MiB is heavy", archive.OperationCreate, archive.Format7z, resolvedParams(archive.CodecLZMA2, levelAuto, d64), true},
		{"7z LZMA2 AutoSendDefault 64 MiB is heavy", archive.OperationCreate, archive.Format7z, resolvedParams(archive.CodecLZMA2, levelAuto, mustAutoSendDefault(t, "d", "67108864b")), true},
		{"7z PPMd level 7 AutoOmit mem is heavy", archive.OperationCreate, archive.Format7z, resolvedParams(archive.CodecPPMd, level7, mustAutoOmit(t, "mem")), true},
		{"7z PPMd Auto level AutoOmit mem is not heavy", archive.OperationCreate, archive.Format7z, resolvedParams(archive.CodecPPMd, levelAuto, mustAutoOmit(t, "mem")), false},
		{"7z PPMd level 7 explicit 32 MiB is not heavy", archive.OperationCreate, archive.Format7z, resolvedParams(archive.CodecPPMd, level7, mem32), false},
		{"7z BZip2 level 7 block is not heavy", archive.OperationCreate, archive.Format7z, resolvedParams(archive.CodecBZip2, level7, mustCustomParam(t, "d", "900000b")), false},
		{"gzip Deflate level 7 is not heavy", archive.OperationCreate, archive.FormatGZip, resolvedParams(archive.CodecDeflate, level7, mustAutoOmit(t, "d")), false},
		{"zip LZMA level 7 without explicit d is unknown and not heavy", archive.OperationCreate, archive.FormatZip, resolvedParams(archive.CodecLZMA, level7, mustAutoOmit(t, "d")), false},
		{"zip LZMA level 7 explicit 64 MiB is heavy", archive.OperationCreate, archive.FormatZip, resolvedParams(archive.CodecLZMA, level7, d64), true},
		{"7z Zstd explicit window 64 MiB is heavy", archive.OperationCreate, archive.Format7z, resolvedParams(archive.CodecZstd, levelAuto, d64), true},
		{"zst Zstd explicit window 32 MiB is not heavy", archive.OperationCreate, archive.FormatZstd, resolvedParams(archive.CodecZstd, levelAuto, d32), false},
		{"zst Zstd explicit job size is not a dictionary", archive.OperationCreate, archive.FormatZstd, resolvedParams(archive.CodecZstd, levelAuto, mustCustomParam(t, "b", "1073741824b")), false},
		{"7z LZMA2 only memuse/mt/s is not heavy", archive.OperationCreate, archive.Format7z, resolvedParams(archive.CodecLZMA2, levelAuto,
			mustAutoSendDefault(t, "memuse", "80%"), mustCustomParam(t, "mt", "8"), mustCustomParam(t, "s", "34359738368b")), false},
		{"7z LZMA2 level 7 with only memuse/mt/s and no d entry is unknown", archive.OperationCreate, archive.Format7z, resolvedParams(archive.CodecLZMA2, level7,
			mustAutoSendDefault(t, "memuse", "80%"), mustCustomParam(t, "mt", "8"), mustCustomParam(t, "s", "34359738368b")), false},
		{"7z LZMA2 malformed explicit d is unknown", archive.OperationCreate, archive.Format7z, resolvedParams(archive.CodecLZMA2, level7, mustCustomParam(t, "d", "64MiB")), false},
		{"7z LZMA2 nil parameters is not heavy", archive.OperationCreate, archive.Format7z, nil, false},
		{"7z Store is not heavy", archive.OperationCreate, archive.Format7z, resolvedParams(archive.CodecStore, levelAuto), false},
		{"unknown format with Auto method is not heavy", archive.OperationCreate, archive.Format("not-a-format"), resolvedParams("", level7, mustAutoOmit(t, "d")), false},
		{"unknown codec is not heavy", archive.OperationCreate, archive.Format7z, resolvedParams(archive.Codec("NotACodec"), level7, mustAutoOmit(t, "d")), false},
		{"modify with heavy params is heavy", archive.OperationModify, archive.Format7z, heavy7, true},
		{"modify Auto method with level 7 default is heavy", archive.OperationModify, archive.Format7z, resolvedParams("", level7, mustAutoOmit(t, "d")), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := archive.OperationPlan{Operation: tc.op, Format: tc.format, Parameters: tc.params}
			if got := exclusiveWritePlan(plan); got != tc.want {
				t.Fatalf("exclusiveWritePlan = %v, want %v", got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		op   archive.Operation
		want bool
	}{
		{archive.OperationExtract, true}, {archive.OperationCreate, true}, {archive.OperationModify, true},
		{archive.OperationTest, false}, {archive.OperationHash, false}, {archive.Operation("future"), false},
	} {
		if got := stagingOperation(tc.op); got != tc.want {
			t.Fatalf("stagingOperation(%q) = %v, want %v", tc.op, got, tc.want)
		}
	}
	// parseNormalizedBytes only accepts the canonical catalog byte form.
	for _, tc := range []struct {
		raw  string
		want int64
		ok   bool
	}{
		{"67108864b", 67108864, true}, {"0b", 0, false}, {"-1b", 0, false},
		{"64MiB", 0, false}, {"64m", 0, false}, {"80%", 0, false}, {"b", 0, false}, {"", 0, false},
		{"999999999999999999999b", 0, false},
	} {
		got, ok := parseNormalizedBytes(tc.raw)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("parseNormalizedBytes(%q) = %d, %v; want %d, %v", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

func TestTaskServiceResourceRealStageLimitsQuotaReleasesLease(t *testing.T) {
	bin, moduleDir := realWorkerBinary(t)
	policy := budgetPolicy(t, 1<<20, 1<<20, 1, 100_000, 1<<20)
	budget := newBudget(t, policy)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	engine, err := enginehost.OpenEngine(ctx, enginehost.EngineOptions{
		WorkerPath: bin,
		ModuleDir:  moduleDir,
		Gates: archive.StageGates{
			archive.GateRead:        true,
			archive.GateExtractSafe: true,
			archive.GateCreate:      true,
		},
		RunPolicy: &policy,
	})
	if err != nil {
		t.Fatalf("OpenEngine(real worker): %v", err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	svc := newBudgetService(t, engine, budget)

	planCreate := func(label, name string, data []byte) archive.OperationPlan {
		t.Helper()
		source := t.TempDir()
		input := filepath.Join(source, "input-"+label+".bin")
		if err := os.WriteFile(input, data, 0o600); err != nil {
			t.Fatalf("write input: %v", err)
		}
		target := t.TempDir()
		plan, err := engine.Plan(ctx, archive.Request{
			Operation:  archive.OperationCreate,
			Inputs:     []string{input},
			TargetDir:  target,
			OutputName: name,
			Format:     archive.Format7z,
		})
		if err != nil {
			t.Fatalf("Plan(create %s): %v", label, err)
		}
		return plan
	}
	// A small compressible input succeeds through the real stageLimits worker
	// under the low policy, and the lease is released after cleanup is proven.
	small := planCreate("small", "small.7z", []byte("hello mygozip resource admission"))
	smallView, err := svc.Submit(JobIntent{BatchID: "real-res-small", CommandID: command.IDArchiveCreate7z, Plan: small}, SubmitOptions{})
	if err != nil {
		t.Fatalf("Submit(small): %v", err)
	}
	smallDone := awaitBudgetState(t, svc, smallView.ID, task.Completed)
	if smallDone.Result == nil || smallDone.Result.Status != archive.RunCompleted || len(smallDone.Result.Artifacts) != 1 {
		t.Fatalf("small real create result = %+v", smallDone.Result)
	}
	if info, err := os.Stat(smallDone.Result.Artifacts[0]); err != nil || info.Size() == 0 {
		t.Fatalf("small real create artifact: %v", err)
	}
	requireUsage(t, budget, 0, 0, 0, 0, 0, 0)

	// Random data larger than the derived archive share trips the real worker
	// stage byte limit: the task fails with QuotaExceeded, the output is not
	// published and the admitted lease is released once cleanup is proven.
	random := make([]byte, 600<<10)
	if _, err := rand.Read(random); err != nil {
		t.Fatalf("random input: %v", err)
	}
	over := planCreate("over", "over.7z", random)
	overView, err := svc.Submit(JobIntent{BatchID: "real-res-over", CommandID: command.IDArchiveCreate7z, Plan: over}, SubmitOptions{})
	if err != nil {
		t.Fatalf("Submit(over): %v", err)
	}
	overDone := awaitBudgetState(t, svc, overView.ID, task.Failed)
	if overDone.Error == nil || overDone.Error.Code != enginehost.CodeQuotaExceeded {
		t.Fatalf("over real create error = %+v, want QuotaExceeded", overDone.Error)
	}
	if overDone.Error.CleanupIncomplete {
		t.Fatalf("over real create cleanup was not proven: %+v", overDone.Error)
	}
	if _, err := os.Stat(filepath.Join(over.Target.Root, over.Target.Name)); !os.IsNotExist(err) {
		t.Fatalf("over real create published or left an output at target root: %v", err)
	}
	requireUsage(t, budget, 0, 0, 0, 0, 0, 0)
}

func TestTaskServiceResourceRunningCancelErrorCleanupFlagRetains(t *testing.T) {
	policy := budgetPolicy(t, 1<<20, 1<<20, 1, 100, 1<<20)
	budget := newBudget(t, policy)
	gate := newBudgetRunGate(t, "plan-a")
	cancelHold := make(chan struct{})
	gate.finish = func(ctx context.Context, _ string) (archive.RunResult, error) {
		if ctx.Err() != nil {
			<-cancelHold
			return archive.RunResult{}, &enginehost.Error{
				Code: enginehost.CodeCancelled, Stage: "run", Message: "canceled during verification", CleanupIncomplete: true,
			}
		}
		return archive.RunResult{Status: archive.RunCompleted}, nil
	}
	svc := newBudgetService(t, &fakeEngine{run: gate.run}, budget)
	a := submitBudgetJob(t, svc, createBudgetJob(t, "a", t.TempDir(), nil))
	awaitBudgetStarted(t, gate.started, 1)
	if err := svc.Cancel(a.ID); err != nil {
		t.Fatalf("Cancel(running): %v", err)
	}
	awaitBudgetState(t, svc, a.ID, task.Cancelling)
	requireUsage(t, budget, 1<<20, 1<<20, 0, 1, 1, 0)
	close(cancelHold)
	view := awaitBudgetState(t, svc, a.ID, task.Cancelled)
	if view.Result != nil || view.Error != nil {
		t.Fatalf("cancel-confirmed task recorded terminal outcome: result=%+v error=%+v", view.Result, view.Error)
	}
	// Cleanup was not proven even though the terminal task stored no error:
	// the structured flag from the original cancellation error still retains.
	requireUsage(t, budget, 1<<20, 0, 1<<20, 0, 0, 1)
}
