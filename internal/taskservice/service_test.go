// The tests in this file use a scripted engine to drive deterministic queue,
// target-lock, cancellation, event-merge and batch-follow-up scenarios (batch
// artifacts cannot be produced until the write bridge lands). They never stand
// in for the product success chain: real success — real Core Test, password
// prompts, batch reuse, queue ordering, progress coalescing, cancel race and
// unsupported-write honesty — is covered in real_worker_test.go against the
// pinned worker binary.
package taskservice

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/task"
)

type fakeEngine struct {
	mu   sync.Mutex
	caps archive.Capabilities
	run  func(ctx context.Context, plan archive.OperationPlan, opts archive.RunOptions) (archive.RunResult, error)
}

func (f *fakeEngine) Capabilities(context.Context) (archive.Capabilities, error) {
	if f.caps.SnapshotID != "" {
		return f.caps, nil
	}
	return testEngineCaps(), nil
}

func testEngineCaps() archive.Capabilities {
	return archive.Capabilities{
		SnapshotID: "snap-test",
		Build:      archive.BuildInfo{UpstreamTag: "7.0.1935.0", UpstreamCommit: "test", Protocol: 1},
		Formats:    []archive.FormatCapability{{Format: archive.FormatZip, Read: true}},
	}
}

func (f *fakeEngine) Inspect(context.Context, archive.ArchiveRef, archive.InspectOptions) (archive.ArchiveListing, error) {
	return archive.ArchiveListing{}, errors.New("fake: inspect is not used")
}

func (f *fakeEngine) Plan(context.Context, archive.Request) (archive.OperationPlan, error) {
	return archive.OperationPlan{}, errors.New("fake: plan is not used")
}

func (f *fakeEngine) Run(ctx context.Context, plan archive.OperationPlan, opts archive.RunOptions) (archive.RunResult, error) {
	return f.run(ctx, plan, opts)
}

func testCreatePlan(t *testing.T, label, root, name string) archive.OperationPlan {
	t.Helper()
	input := filepath.Join(root, "input-"+label+".txt")
	params := &archive.ResolvedParameters{Level: archive.AutoLevel(), Encryption: archive.Encryption{Mode: archive.EncryptionNone}}
	plan := archive.OperationPlan{
		PlanID:     "plan-" + label,
		SnapshotID: "snap-test",
		Build:      archive.BuildInfo{UpstreamTag: "7.0.1935.0", UpstreamCommit: "test", Protocol: 1},
		Operation:  archive.OperationCreate,
		Format:     archive.Format7z,
		Source:     archive.Source{Inputs: []string{input}, Fingerprint: "fp-" + label},
		Target:     archive.Target{Root: root, Name: name},
		Parameters: params,
		Overwrite:  archive.OverwriteAsk,
	}
	if err := plan.Validate(); err != nil {
		t.Fatalf("bad test plan %s: %v", label, err)
	}
	return plan
}

func shareFollowUps(t *testing.T) []command.FollowUp {
	t.Helper()
	entry, ok := command.DefaultRegistry().Entry(command.IDArchiveCreate7zAndShare)
	if !ok || len(entry.FollowUps) == 0 {
		fatalMissingShareFollowUp(t)
	}
	return entry.FollowUps
}

func fatalMissingShareFollowUp(t *testing.T) {
	t.Helper()
	t.Fatalf("command catalog has no share follow-up")
}

func testIntent(t *testing.T, label, batch, root, name string, commandID command.ID, followUps []command.FollowUp) JobIntent {
	t.Helper()
	return JobIntent{BatchID: task.BatchID(batch), CommandID: commandID, Plan: testCreatePlan(t, label, root, name), FollowUps: followUps}
}

func awaitTerminal(t *testing.T, svc *Service, taskID string) TaskView {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		for _, view := range svc.Tasks() {
			if view.ID == taskID && view.State.IsTerminal() {
				return view
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s did not reach a terminal state; view=%+v", taskID, findView(svc, taskID))
		}
		time.Sleep(time.Millisecond)
	}
}

func findView(svc *Service, taskID string) *TaskView {
	for _, view := range svc.Tasks() {
		if view.ID == taskID {
			copyView := view
			return &copyView
		}
	}
	return nil
}

func awaitView(t *testing.T, svc *Service, taskID string, pred func(TaskView) bool) TaskView {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if view := findView(svc, taskID); view != nil && pred(*view) {
			return *view
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s did not reach the expected state; view=%+v", taskID, findView(svc, taskID))
		}
		time.Sleep(time.Millisecond)
	}
}

func newTestService(t *testing.T, engine archive.Engine, share ShareFunc) *Service {
	t.Helper()
	svc, err := New(Options{Engine: engine, Share: share})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

func TestSubmitRejectsInvalidIntent(t *testing.T) {
	root := t.TempDir()
	svc := newTestService(t, &fakeEngine{run: func(context.Context, archive.OperationPlan, archive.RunOptions) (archive.RunResult, error) {
		return archive.RunResult{Status: archive.RunCompleted}, nil
	}}, nil)
	valid := testIntent(t, "v", "b", root, "a.7z", command.IDArchiveCreate7z, nil)
	badBatch := valid
	badBatch.BatchID = "  "
	badCommand := valid
	badCommand.CommandID = "not.a.command"
	badPlan := valid
	badPlan.Plan.PlanID = ""
	badFollowUp := valid
	badFollowUp.FollowUps = []command.FollowUp{{Kind: command.FollowUpKind("email.send")}}
	badFile := valid
	badFile.FollowUps = []command.FollowUp{{Kind: command.FollowUpSharePresent, Files: []string{"relative.7z"}}}
	foreignSnapshot := valid
	foreignSnapshot.Plan.SnapshotID = "another-snapshot"
	foreignBuild := valid
	foreignBuild.Plan.Build.UpstreamCommit = "another-build"
	for name, intent := range map[string]JobIntent{
		"empty batch": badBatch, "unknown command": badCommand, "empty plan id": badPlan,
		"unknown follow-up": badFollowUp, "relative follow-up file": badFile,
		"foreign snapshot": foreignSnapshot, "foreign build": foreignBuild,
	} {
		if _, err := svc.Submit(intent, SubmitOptions{}); !errors.Is(err, ErrInvalidIntent) {
			t.Fatalf("%s: error = %v, want ErrInvalidIntent", name, err)
		}
	}
	if n := len(svc.Tasks()); n != 0 {
		t.Fatalf("invalid intents created %d tasks", n)
	}
}

func TestQueueAndTargetLockSerializeSameTarget(t *testing.T) {
	rootA, rootB := t.TempDir(), t.TempDir()
	started := make(chan string, 8)
	release := map[string]chan struct{}{}
	var mu sync.Mutex
	engine := &fakeEngine{run: func(ctx context.Context, plan archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
		label := strings.TrimPrefix(plan.PlanID, "plan-")
		mu.Lock()
		gate := make(chan struct{})
		release[label] = gate
		mu.Unlock()
		started <- label
		select {
		case <-gate:
			return archive.RunResult{Status: archive.RunCompleted}, nil
		case <-ctx.Done():
			return archive.RunResult{Status: archive.RunCancelled}, nil
		}
	}}
	svc := newTestService(t, engine, nil)
	t1, err := svc.Submit(testIntent(t, "a1", "batch-a", rootA, "one.7z", command.IDArchiveCreate7z, nil), SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t2, err := svc.Submit(testIntent(t, "a2", "batch-a", rootA, "two.7z", command.IDArchiveCreate7z, nil), SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t3, err := svc.Submit(testIntent(t, "b1", "batch-b", rootB, "three.7z", command.IDArchiveCreate7z, nil), SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	deadline := time.Now().Add(5 * time.Second)
	for !seen["a1"] || !seen["b1"] {
		if time.Now().After(deadline) {
			t.Fatalf("a1 and b1 did not both start; started=%v", seen)
		}
		select {
		case got := <-started:
			seen[got] = true
		case <-time.After(time.Millisecond):
		}
	}
	if seen["a2"] {
		t.Fatalf("same-target a2 started while a1 was still running")
	}
	select {
	case got := <-started:
		t.Fatalf("task %q started too early", got)
	default:
	}
	if view := findView(svc, t2.ID); view == nil || view.State != task.Queued {
		t.Fatalf("same-target second task state = %+v, want queued while a1 runs", view)
	}
	if view := findView(svc, t1.ID); view == nil || view.State != task.Running {
		t.Fatalf("a1 state = %+v, want running", view)
	}
	if view := findView(svc, t3.ID); view == nil || view.State != task.Running {
		t.Fatalf("different-target b1 state = %+v, want running", view)
	}
	mu.Lock()
	close(release["a1"])
	mu.Unlock()
	select {
	case got := <-started:
		if got != "a2" {
			t.Fatalf("started = %q, want a2 after a1 finished", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("same-target a2 did not start after a1 finished")
	}
	mu.Lock()
	close(release["a2"])
	close(release["b1"])
	mu.Unlock()
	for _, id := range []string{t1.ID, t2.ID, t3.ID} {
		if view := awaitTerminal(t, svc, id); view.State != task.Completed {
			t.Fatalf("task %s state = %s, want completed", id, view.State)
		}
	}
}

func TestCancelQueuedRunningAndLateCompletion(t *testing.T) {
	root := t.TempDir()
	started := make(chan string, 8)
	release := map[string]chan struct{}{}
	var mu sync.Mutex
	engine := &fakeEngine{run: func(ctx context.Context, plan archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
		label := strings.TrimPrefix(plan.PlanID, "plan-")
		mu.Lock()
		gate := make(chan struct{})
		release[label] = gate
		mu.Unlock()
		started <- label
		if label == "late" {
			<-gate
			return archive.RunResult{Status: archive.RunCompleted, Files: 1, Artifacts: []string{filepath.Join(root, "late.7z")}}, nil
		}
		select {
		case <-gate:
			return archive.RunResult{Status: archive.RunCompleted}, nil
		case <-ctx.Done():
			return archive.RunResult{Status: archive.RunCancelled}, nil
		}
	}}
	svc := newTestService(t, engine, nil)
	run, err := svc.Submit(testIntent(t, "run", "b1", root, "run.7z", command.IDArchiveCreate7z, nil), SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	queued, err := svc.Submit(testIntent(t, "queued", "b1", root, "queued.7z", command.IDArchiveCreate7z, nil), SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := <-started; got != "run" {
		t.Fatalf("started = %q, want run", got)
	}
	// Cancelling a queued task never starts it: it becomes Cancelled directly.
	if err := svc.Cancel(queued.ID); err != nil {
		t.Fatalf("Cancel(queued): %v", err)
	}
	qv := findView(svc, queued.ID)
	if qv == nil || qv.State != task.Cancelled || qv.Result != nil || qv.Error != nil {
		t.Fatalf("cancelled queued view = %+v", qv)
	}
	// Cancelling the running task moves it to Cancelling, then the engine confirms.
	if err := svc.Cancel(run.ID); err != nil {
		t.Fatalf("Cancel(running): %v", err)
	}
	if err := svc.Cancel(run.ID); err != nil {
		t.Fatalf("second Cancel(running): %v", err)
	}
	rv := awaitTerminal(t, svc, run.ID)
	if rv.State != task.Cancelled {
		t.Fatalf("cancelled running state = %s, want cancelled", rv.State)
	}
	if rv.Result == nil || rv.Result.Status != archive.RunCancelled {
		t.Fatalf("cancelled running result = %+v, want engine RunCancelled", rv.Result)
	}
	if rv.Error != nil {
		t.Fatalf("cancelled task error = %v, want nil", rv.Error)
	}
	// Late completion wins over a cancel request that arrived after the work finished.
	late, err := svc.Submit(testIntent(t, "late", "b2", t.TempDir(), "late.7z", command.IDArchiveCreate7z, []command.FollowUp{{Kind: command.FollowUpReveal, Optional: true}}), SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := <-started; got != "late" {
		t.Fatalf("started = %q, want late", got)
	}
	if err := svc.Cancel(late.ID); err != nil {
		t.Fatalf("Cancel(late): %v", err)
	}
	if v := findView(svc, late.ID); v == nil || v.State != task.Cancelling {
		t.Fatalf("late task state after cancel = %+v, want cancelling", v)
	}
	mu.Lock()
	close(release["late"])
	mu.Unlock()
	lv := awaitTerminal(t, svc, late.ID)
	if lv.State != task.Completed || lv.Result == nil || lv.Result.Status != archive.RunCompleted {
		t.Fatalf("late completion view = state %s result %+v, want completed", lv.State, lv.Result)
	}
	// Cancelling a terminal task is an idempotent no-op; unknown ids are errors.
	if err := svc.Cancel(late.ID); err != nil {
		t.Fatalf("Cancel(terminal): %v", err)
	}
	if err := svc.Cancel("missing"); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("Cancel(missing) error = %v, want ErrTaskNotFound", err)
	}
}

func TestCancelAll(t *testing.T) {
	root := t.TempDir()
	started := make(chan string, 8)
	release := make(chan struct{})
	engine := &fakeEngine{run: func(ctx context.Context, plan archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
		started <- strings.TrimPrefix(plan.PlanID, "plan-")
		select {
		case <-release:
			return archive.RunResult{Status: archive.RunCompleted}, nil
		case <-ctx.Done():
			return archive.RunResult{Status: archive.RunCancelled}, nil
		}
	}}
	svc := newTestService(t, engine, nil)
	first, err := svc.Submit(testIntent(t, "first", "b", root, "first.7z", command.IDArchiveCreate7z, nil), SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Submit(testIntent(t, "second", "b", root, "second.7z", command.IDArchiveCreate7z, nil), SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := <-started; got != "first" {
		t.Fatalf("started = %q, want first", got)
	}
	if err := svc.CancelAll(); err != nil {
		t.Fatalf("CancelAll: %v", err)
	}
	if v := findView(svc, second.ID); v == nil || v.State != task.Cancelled {
		t.Fatalf("queued task after CancelAll = %+v, want cancelled", v)
	}
	if v := awaitTerminal(t, svc, first.ID); v.State != task.Cancelled {
		t.Fatalf("running task after CancelAll = %s, want cancelled", v.State)
	}
}

func TestFollowUpSharesOnlyCompletedArtifactsOncePerBatch(t *testing.T) {
	var mu sync.Mutex
	var calls [][]string
	share := func(files []string, title string) error {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, append([]string(nil), files...))
		return nil
	}
	engine := &fakeEngine{run: func(_ context.Context, plan archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
		root := plan.Target.Root
		switch plan.PlanID {
		case "plan-ok":
			return archive.RunResult{Status: archive.RunCompleted, Files: 2, Artifacts: []string{filepath.Join(root, "a.7z"), filepath.Join(root, "a.7z.001")}}, nil
		case "plan-partial":
			return archive.RunResult{Status: archive.RunCompletedWithFailures, Files: 1, Artifacts: []string{filepath.Join(root, "partial.7z")}, Failures: []archive.ItemFailure{{Path: "broken.txt", Code: "io"}}}, nil
		case "plan-fail":
			return archive.RunResult{}, &enginehost.Error{Code: enginehost.CodeWrongPassword, Stage: "run", Message: "wrong password"}
		case "plan-cancel":
			return archive.RunResult{Status: archive.RunCancelled}, nil
		case "plan-b1", "plan-b2":
			return archive.RunResult{Status: archive.RunCompleted, Files: 1, Artifacts: []string{filepath.Join(root, plan.Target.Name)}}, nil
		}
		return archive.RunResult{Status: archive.RunCompleted}, nil
	}}
	svc := newTestService(t, engine, share)
	followUps := shareFollowUps(t)
	// Batch 1: ok, partial, failed and cancelled tasks all request share, but only
	// the fully completed task's complete artifact list enters the one call.
	b1root := t.TempDir()
	ids := map[string]string{}
	labels1 := []string{"ok", "partial", "fail", "cancel"}
	var batch1 []JobIntent
	for _, label := range labels1 {
		batch1 = append(batch1, testIntent(t, label, "batch-1", b1root, label+".7z", command.IDArchiveCreate7zAndShare, followUps))
	}
	views1, err := svc.SubmitBatch(batch1, SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for i, label := range labels1 {
		ids[label] = views1[i].ID
	}
	for label, want := range map[string]task.TaskState{"ok": task.Completed, "partial": task.CompletedWithFailures, "fail": task.Failed, "cancel": task.Cancelled} {
		if got := awaitTerminal(t, svc, ids[label]); got.State != want {
			t.Fatalf("%s state = %s, want %s", label, got.State, want)
		}
	}
	// Batch 2: two completed tasks each requesting share => one batch-wide call.
	b2root := t.TempDir()
	var batch2 []JobIntent
	for _, label := range []string{"b1", "b2"} {
		batch2 = append(batch2, testIntent(t, label, "batch-2", b2root, label+".7z", command.IDArchiveCreate7zAndShare, followUps))
	}
	views2, err := svc.SubmitBatch(batch2, SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b2 := []string{views2[0].ID, views2[1].ID}
	for _, id := range b2 {
		if got := awaitTerminal(t, svc, id); got.State != task.Completed {
			t.Fatalf("batch 2 task state = %s", got.State)
		}
	}
	// Wait until the follow-up outcome is recorded on both completed tasks.
	for _, id := range append([]string{ids["ok"]}, b2...) {
		view := awaitView(t, svc, id, func(v TaskView) bool { return v.FollowUp != nil })
		if view.FollowUp == nil || !view.FollowUp.SheetShown || view.FollowUp.Error != "" || view.FollowUp.Kind != command.FollowUpSharePresent {
			t.Fatalf("follow-up outcome = %+v, want sheet shown", view.FollowUp)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("share calls = %d, want exactly 2 (one per finished batch): %v", len(calls), calls)
	}
	wantFirst := []string{filepath.Join(b1root, "a.7z"), filepath.Join(b1root, "a.7z.001")}
	wantSecond := []string{filepath.Join(b2root, "b1.7z"), filepath.Join(b2root, "b2.7z")}
	if !sameStrings(calls[0], wantFirst) {
		t.Fatalf("batch 1 share files = %v, want %v", calls[0], wantFirst)
	}
	if !sameStrings(calls[1], wantSecond) {
		t.Fatalf("batch 2 share files = %v, want %v", calls[1], wantSecond)
	}
}

func sameStrings(a, b []string) bool {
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

func TestShareFailureKeepsCompletedTaskAndArtifacts(t *testing.T) {
	root := t.TempDir()
	artifact := filepath.Join(root, "kept.7z")
	if err := writeFile(artifact); err != nil {
		t.Fatal(err)
	}
	share := func(files []string, title string) error {
		if !sameStrings(files, []string{artifact}) {
			t.Errorf("share files = %v, want [%s]", files, artifact)
		}
		return errors.New("the system share sheet is unavailable: no window is ready")
	}
	engine := &fakeEngine{run: func(context.Context, archive.OperationPlan, archive.RunOptions) (archive.RunResult, error) {
		return archive.RunResult{Status: archive.RunCompleted, Files: 1, Artifacts: []string{artifact}}, nil
	}}
	svc := newTestService(t, engine, share)
	view, err := svc.Submit(testIntent(t, "x", "batch-x", root, "kept.7z", command.IDArchiveCreate7zAndShare, shareFollowUps(t)), SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	view = awaitView(t, svc, view.ID, func(v TaskView) bool { return v.FollowUp != nil })
	if view.State != task.Completed || view.Result == nil || view.Result.Status != archive.RunCompleted {
		t.Fatalf("task changed by share failure: state=%s result=%+v", view.State, view.Result)
	}
	if !sameStrings(view.Result.Artifacts, []string{artifact}) {
		t.Fatalf("artifacts after share failure = %v", view.Result.Artifacts)
	}
	if view.FollowUp == nil || view.FollowUp.SheetShown || view.FollowUp.Error == "" {
		t.Fatalf("follow-up outcome = %+v, want error and not shown", view.FollowUp)
	}
	if _, err := statFile(artifact); err != nil {
		t.Fatalf("share failure removed the artifact: %v", err)
	}
}

func TestSlowSubscriberGetsTerminalWithoutStallingRunner(t *testing.T) {
	root := t.TempDir()
	const total = 20000
	engine := &fakeEngine{run: func(_ context.Context, plan archive.OperationPlan, opts archive.RunOptions) (archive.RunResult, error) {
		for i := int64(1); i <= total; i++ {
			opts.OnEvent(archive.ProgressEvent(i, total))
		}
		opts.OnEvent(archive.WarningEvent("nonUtf8Name", "one entry name is not UTF-8"))
		opts.OnEvent(archive.ItemFailedEvent("broken.txt", "io", "item could not be read"))
		return archive.RunResult{Status: archive.RunCompleted, Files: 1, Artifacts: []string{filepath.Join(root, "done.7z")}}, nil
	}}
	svc := newTestService(t, engine, nil)
	sub := svc.Subscribe()
	defer sub.Close()
	view, err := svc.Submit(testIntent(t, "slow", "batch-slow", root, "done.7z", command.IDArchiveCreate7z, nil), SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Do not read the subscription until the runner is already terminal.
	terminal := awaitTerminal(t, svc, view.ID)
	if terminal.State != task.Completed {
		t.Fatalf("terminal state = %s, want completed", terminal.State)
	}
	if terminal.Progress.Phase != PhaseDone || terminal.Progress.Done != total || terminal.Progress.Total != total {
		t.Fatalf("terminal progress = %+v, want done %d/%d", terminal.Progress, total, total)
	}
	var states []task.TaskState
	var progressCount int
	var warnings, failures int
	var terminalEvents int
	deadline := time.After(10 * time.Second)
loop:
	for {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				break loop
			}
			states = append(states, ev.State)
			if ev.Prompt != nil {
				t.Fatalf("unexpected prompt: %+v", ev.Prompt)
			}
			if ev.Progress != nil && ev.Event == nil && !ev.Cleared {
				progressCount++
			}
			if ev.Event != nil {
				switch ev.Event.Kind {
				case archive.EventWarning:
					warnings++
				case archive.EventItemFailed:
					failures++
				}
			}
			if ev.State.IsTerminal() && ev.Result != nil {
				terminalEvents++
				if ev.State != task.Completed || len(ev.Result.Artifacts) != 1 {
					t.Fatalf("terminal event = %s %+v", ev.State, ev.Result)
				}
				break loop
			}
		case <-deadline:
			t.Fatalf("timed out waiting for events; states=%v progress=%d", states, progressCount)
		}
	}
	if terminalEvents != 1 {
		t.Fatalf("terminal events = %d, want 1", terminalEvents)
	}
	if warnings != 1 || failures != 1 {
		t.Fatalf("warnings=%d failures=%d, want 1/1 (important observations never dropped)", warnings, failures)
	}
	if progressCount > 32 {
		t.Fatalf("slow subscriber received %d progress events, want coalesced (<=32)", progressCount)
	}
	sawQueued, sawRunning, sawTerminal := false, false, false
	for _, state := range states {
		switch state {
		case task.Queued:
			sawQueued = true
		case task.Running:
			sawRunning = true
		case task.Completed:
			sawTerminal = true
		}
	}
	if !sawQueued || !sawRunning || !sawTerminal {
		t.Fatalf("states = %v, want queued, running and completed", states)
	}
}

func TestLateSubscriberGetsCurrentSnapshot(t *testing.T) {
	root := t.TempDir()
	artifact := filepath.Join(root, "late.7z")
	engine := &fakeEngine{run: func(context.Context, archive.OperationPlan, archive.RunOptions) (archive.RunResult, error) {
		return archive.RunResult{Status: archive.RunCompleted, Files: 1, Artifacts: []string{artifact}}, nil
	}}
	svc := newTestService(t, engine, nil)
	view, err := svc.Submit(testIntent(t, "late-sub", "batch-late", root, "late.7z", command.IDArchiveCreate7z, nil), SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	awaitTerminal(t, svc, view.ID)
	sub := svc.Subscribe()
	defer sub.Close()
	select {
	case ev, ok := <-sub.Events():
		if !ok {
			t.Fatalf("subscription closed before snapshot")
		}
		if ev.TaskID != view.ID || ev.State != task.Completed || ev.Result == nil || len(ev.Result.Artifacts) != 1 || ev.Seq == 0 {
			t.Fatalf("late snapshot = %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no snapshot for late subscriber")
	}
}

func TestBatchCredentialIsExplicitAndDestroyed(t *testing.T) {
	root := t.TempDir()
	const password = "BatchSecret-91"
	cred := NewBatchCredential([]byte(password))
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	engine := &fakeEngine{run: func(ctx context.Context, plan archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
		if plan.PlanID == "plan-d" {
			once.Do(func() { close(started) })
			select {
			case <-release:
			case <-ctx.Done():
				return archive.RunResult{Status: archive.RunCancelled}, nil
			}
		}
		return archive.RunResult{Status: archive.RunCompleted, Files: 1, Artifacts: []string{filepath.Join(root, "out.7z")}}, nil
	}}
	svc := newTestService(t, engine, nil)
	if _, err := svc.Submit(testIntent(t, "d", "batch-d", root, "out.7z", command.IDArchiveCreate7z, nil), SubmitOptions{Credential: cred}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatalf("batch-d task did not start")
	}
	// A second, different credential for the same live batch conflicts.
	other := NewBatchCredential([]byte("OtherSecret"))
	defer other.Destroy()
	if _, err := svc.Submit(testIntent(t, "e", "batch-d", root, "second.7z", command.IDArchiveCreate7z, nil), SubmitOptions{Credential: other}); !errors.Is(err, ErrBatchCredentialConflict) {
		t.Fatalf("conflicting credential error = %v, want ErrBatchCredentialConflict", err)
	}
	close(release)
	// The batch credential is destroyed as soon as its batch finishes.
	deadline := time.Now().Add(5 * time.Second)
	for !cred.IsDestroyed() {
		if time.Now().After(deadline) {
			t.Fatalf("batch credential was not destroyed when the batch finished")
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := cred.Password(context.Background(), enginehost.Prompt{}); !errors.Is(err, ErrCredentialDestroyed) {
		t.Fatalf("destroyed credential Password error = %v, want ErrCredentialDestroyed", err)
	}
	if _, err := svc.Submit(testIntent(t, "g", "batch-d", t.TempDir(), "g.7z", command.IDArchiveCreate7z, nil), SubmitOptions{Credential: cred}); !errors.Is(err, ErrCredentialDestroyed) {
		t.Fatalf("Submit with destroyed credential error = %v, want ErrCredentialDestroyed", err)
	}
	// No task, event or intent JSON contains the password.
	encoded, err := json.Marshal(svc.Tasks())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), password) || strings.Contains(string(encoded), "password") {
		t.Fatalf("task JSON contains password material: %s", encoded)
	}
}

// clearFinishedActiveBatchHarness runs two tasks of one batch through a fake
// engine: "slow" blocks inside Run until released or cancelled, and "fast"
// completes immediately. It makes no assumption about which ready task enters
// the engine first: the test waits on an explicit slow-start barrier instead
// of on scheduler order.
type clearFinishedActiveBatchHarness struct {
	svc         *Service
	root        string
	slowID      string
	fastID      string
	slowOnce    sync.Once
	slowStarted chan struct{}
	release     chan struct{}
	releaseOnce sync.Once
}

// releaseSlow unblocks the fake slow run. It is idempotent so the test, a
// failing assertion path and the cleanup registered below can all call it.
func (h *clearFinishedActiveBatchHarness) releaseSlow() {
	h.releaseOnce.Do(func() { close(h.release) })
}

// waitSlowStarted is the startup barrier: it returns once the slow fake run
// has entered the engine, regardless of whether fast entered first.
func (h *clearFinishedActiveBatchHarness) waitSlowStarted(t *testing.T) {
	t.Helper()
	select {
	case <-h.slowStarted:
	case <-time.After(5 * time.Second):
		t.Fatalf("slow task did not start; tasks=%+v", h.svc.Tasks())
	}
}

func newClearFinishedActiveBatchHarness(t *testing.T) *clearFinishedActiveBatchHarness {
	t.Helper()
	h := &clearFinishedActiveBatchHarness{
		root:        t.TempDir(),
		slowStarted: make(chan struct{}),
		release:     make(chan struct{}),
	}
	engine := &fakeEngine{run: func(ctx context.Context, plan archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
		label := strings.TrimPrefix(plan.PlanID, "plan-")
		if label == "slow" {
			h.slowOnce.Do(func() { close(h.slowStarted) })
			select {
			case <-h.release:
			case <-ctx.Done():
				return archive.RunResult{Status: archive.RunCancelled}, nil
			}
		}
		return archive.RunResult{Status: archive.RunCompleted, Files: 1, Artifacts: []string{filepath.Join(h.root, label+".7z")}}, nil
	}}
	svc := newTestService(t, engine, nil)
	// newTestService registered Service.Close first. Cleanups run LIFO, so the
	// release below always runs before Close waits for the task goroutines,
	// including when an assertion fails before the test releases the slow run.
	t.Cleanup(h.releaseSlow)
	slow, err := svc.Submit(testIntent(t, "slow", "batch-c", t.TempDir(), "slow.7z", command.IDArchiveCreate7z, nil), SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fast, err := svc.Submit(testIntent(t, "fast", "batch-c", t.TempDir(), "fast.7z", command.IDArchiveCreate7z, nil), SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	h.svc, h.slowID, h.fastID = svc, slow.ID, fast.ID
	return h
}

func TestClearFinishedKeepsActiveBatchAndArtifacts(t *testing.T) {
	h := newClearFinishedActiveBatchHarness(t)
	h.waitSlowStarted(t)
	awaitTerminal(t, h.svc, h.fastID)
	if removed := h.svc.ClearFinished(); removed != 0 {
		t.Fatalf("ClearFinished while batch is active removed %d, want 0", removed)
	}
	h.releaseSlow()
	awaitTerminal(t, h.svc, h.slowID)
	if removed := h.svc.ClearFinished(); removed != 2 {
		t.Fatalf("ClearFinished after batch finished removed %d, want 2", removed)
	}
	if views := h.svc.Tasks(); len(views) != 0 {
		t.Fatalf("Tasks after ClearFinished = %+v", views)
	}
	if _, err := statFile(filepath.Join(h.root, "fast.7z")); err == nil {
		t.Fatalf("ClearFinished must not create or delete artifacts")
	}
}

// TestClearFinishedHarnessCleanupOnFailure proves the failure path that used to
// hang: the slow fake run is still blocked when the test ends or when Close is
// called, and cancellation through ctx.Done plus the idempotent release keep
// cleanup bounded. It never fails an assertion to exercise that path.
func TestClearFinishedHarnessCleanupOnFailure(t *testing.T) {
	h := newClearFinishedActiveBatchHarness(t)
	h.waitSlowStarted(t)
	done := make(chan error, 1)
	go func() { done <- h.svc.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("Close waited for a blocked fake run instead of cancelling it")
	}
	if view := findView(h.svc, h.slowID); view == nil || view.State != task.Cancelled {
		t.Fatalf("slow task after Close = %+v, want cancelled", view)
	}
	// Explicit release and the cleanup release must compose without panicking.
	h.releaseSlow()
}

func TestCloseCancelsTasksDestroysCredentialsAndClosesStreams(t *testing.T) {
	root := t.TempDir()
	started := make(chan struct{})
	engine := &fakeEngine{run: func(ctx context.Context, _ archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
		close(started)
		<-ctx.Done()
		return archive.RunResult{Status: archive.RunCancelled}, nil
	}}
	cred := NewBatchCredential([]byte("CloseSecret"))
	svc, err := New(Options{Engine: engine})
	if err != nil {
		t.Fatal(err)
	}
	sub := svc.Subscribe()
	view, err := svc.Submit(testIntent(t, "closing", "batch-close", root, "closing.7z", command.IDArchiveCreate7z, nil), SubmitOptions{Credential: cred})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatalf("task did not start")
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if view := findView(svc, view.ID); view == nil || view.State != task.Cancelled {
		t.Fatalf("task after Close = %+v, want cancelled", view)
	}
	if !cred.IsDestroyed() {
		t.Fatalf("Close did not destroy the batch credential")
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case _, ok := <-sub.Events():
			if !ok {
				goto closed
			}
		case <-deadline:
			t.Fatalf("subscription stream was not closed")
		}
	}
closed:
	if err := svc.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := svc.Submit(testIntent(t, "after", "batch-after", root, "after.7z", command.IDArchiveCreate7z, nil), SubmitOptions{}); !errors.Is(err, ErrClosed) {
		t.Fatalf("Submit after Close error = %v, want ErrClosed", err)
	}
}

func TestSubmitBatchSharesOnceAndKeepsCredentialUntilBatchEnds(t *testing.T) {
	fastRoot, slowRoot := t.TempDir(), t.TempDir()
	started := make(chan struct{})
	release := make(chan struct{})
	engine := &fakeEngine{run: func(ctx context.Context, plan archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
		switch plan.PlanID {
		case "plan-fast":
			return archive.RunResult{Status: archive.RunCompleted, Files: 1, Artifacts: []string{filepath.Join(fastRoot, "fast.7z")}}, nil
		case "plan-slow":
			close(started)
			select {
			case <-release:
				return archive.RunResult{Status: archive.RunCompleted, Files: 1, Artifacts: []string{filepath.Join(slowRoot, "slow.7z")}}, nil
			case <-ctx.Done():
				return archive.RunResult{Status: archive.RunCancelled}, nil
			}
		}
		return archive.RunResult{Status: archive.RunCompleted}, nil
	}}
	var mu sync.Mutex
	var calls [][]string
	share := func(files []string, title string) error {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, append([]string(nil), files...))
		return nil
	}
	svc := newTestService(t, engine, share)
	cred := NewBatchCredential([]byte("MultiSecret-7"))
	views, err := svc.SubmitBatch([]JobIntent{
		testIntent(t, "fast", "batch-multi", fastRoot, "fast.7z", command.IDArchiveCreate7zAndShare, shareFollowUps(t)),
		testIntent(t, "slow", "batch-multi", slowRoot, "slow.7z", command.IDArchiveCreate7zAndShare, shareFollowUps(t)),
	}, SubmitOptions{Credential: cred})
	if err != nil {
		t.Fatalf("SubmitBatch: %v", err)
	}
	if len(views) != 2 {
		t.Fatalf("SubmitBatch views = %d, want 2", len(views))
	}
	// The fast task completes while the slow one is still active: the batch is
	// not over, so the credential stays alive and no share call has happened.
	awaitTerminal(t, svc, views[0].ID)
	if cred.IsDestroyed() {
		t.Fatalf("batch credential destroyed before the whole batch finished")
	}
	mu.Lock()
	if len(calls) != 0 {
		t.Fatalf("share ran before the batch finished: %v", calls)
	}
	mu.Unlock()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatalf("slow task did not start")
	}
	close(release)
	for _, view := range views {
		if terminal := awaitTerminal(t, svc, view.ID); terminal.State != task.Completed {
			t.Fatalf("batch task state = %s, want completed", terminal.State)
		}
	}
	for _, view := range views {
		awaitView(t, svc, view.ID, func(v TaskView) bool { return v.FollowUp != nil })
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 {
		t.Fatalf("share calls = %d, want exactly one batch-wide call: %v", len(calls), calls)
	}
	want := []string{filepath.Join(fastRoot, "fast.7z"), filepath.Join(slowRoot, "slow.7z")}
	if !sameStrings(calls[0], want) {
		t.Fatalf("share files = %v, want %v", calls[0], want)
	}
	if !cred.IsDestroyed() {
		t.Fatalf("batch credential not destroyed after the batch finished")
	}
}

func TestSubmitBatchValidationIsAtomic(t *testing.T) {
	root := t.TempDir()
	engine := &fakeEngine{run: func(context.Context, archive.OperationPlan, archive.RunOptions) (archive.RunResult, error) {
		return archive.RunResult{Status: archive.RunCompleted}, nil
	}}
	svc := newTestService(t, engine, nil)
	good := testIntent(t, "good", "batch-atomic", root, "good.7z", command.IDArchiveCreate7z, nil)
	bad := good
	bad.Plan.PlanID = ""
	if _, err := svc.SubmitBatch([]JobIntent{good, bad}, SubmitOptions{}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("SubmitBatch with one bad job error = %v, want ErrInvalidIntent", err)
	}
	if views := svc.Tasks(); len(views) != 0 {
		t.Fatalf("rejected SubmitBatch created tasks: %+v", views)
	}
	if _, err := svc.SubmitBatch(nil, SubmitOptions{}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("SubmitBatch(empty) error = %v, want ErrInvalidIntent", err)
	}
}

func writeFile(path string) error {
	return writeText(path, "artifact")
}
