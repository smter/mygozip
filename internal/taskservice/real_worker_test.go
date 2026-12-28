package taskservice

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/task"
)

func realRepoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func realWorkerBinary(t *testing.T) (string, string) {
	t.Helper()
	bin := os.Getenv("MYGOZIP_WORKER_BIN")
	if bin == "" {
		bin = filepath.Join(realRepoRoot(t), "tmp", "native-engine-worker", "build", "darwin-arm64", "bin", "engine-worker")
	}
	abs, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Skipf("real engine-worker not built at %s; run native/scripts/build-macos.sh or set MYGOZIP_WORKER_BIN", abs)
	}
	return abs, filepath.Dir(abs)
}

func openRealEngine(t *testing.T) *enginehost.Engine {
	t.Helper()
	bin, moduleDir := realWorkerBinary(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	engine, err := enginehost.OpenEngine(ctx, enginehost.EngineOptions{WorkerPath: bin, ModuleDir: moduleDir})
	if err != nil {
		t.Fatalf("OpenEngine: %v", err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	return engine
}

func realOracle7zz(t *testing.T) string {
	t.Helper()
	path := os.Getenv("MYGOZIP_ORACLE_7ZZ")
	if path == "" {
		path = "/opt/homebrew/bin/7zz"
	}
	if _, err := os.Stat(path); err != nil {
		t.Skipf("oracle 7zz not found at %s; set MYGOZIP_ORACLE_7ZZ", path)
	}
	return path
}

func realPlanTest(t *testing.T, engine *enginehost.Engine, archivePath string) archive.OperationPlan {
	t.Helper()
	ref, err := archive.NewArchiveRef(archivePath)
	if err != nil {
		t.Fatalf("NewArchiveRef: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	plan, err := engine.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &ref})
	if err != nil {
		t.Fatalf("Plan(test %s): %v", archivePath, err)
	}
	return plan
}

func writeTestZip(t *testing.T, path string, entries int) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for i := 0; i < entries; i++ {
		w, werr := zw.Create(fmt.Sprintf("dir%03d/file%05d.txt", i%50, i))
		if werr != nil {
			t.Fatalf("zip entry %d: %v", i, werr)
		}
		if _, werr := io.WriteString(w, fmt.Sprintf("entry-%05d-payload-payload-payload", i)); werr != nil {
			t.Fatalf("zip write %d: %v", i, werr)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// writeEncryptedZip builds a Zip AES-256 archive with the independent 7zz
// oracle. Zip names stay readable, so Test needs no plan-time password and
// prompts exactly once at Run time.
func writeEncryptedZip(t *testing.T, dir, password string) string {
	t.Helper()
	oracle := realOracle7zz(t)
	src := filepath.Join(dir, "secret-source")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "hello.txt"), []byte("encrypted hello mygozip"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "encrypted.zip")
	cmd := exec.Command(oracle, "a", "-tzip", "-mem=AES256", "-mx=5", "-p"+password, out, "hello.txt")
	cmd.Dir = src
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("oracle create encrypted zip: %v: %s", err, combined)
	}
	return out
}

func awaitEvent(t *testing.T, sub *Subscription, timeout time.Duration, what string, pred func(TaskEvent) bool) []TaskEvent {
	t.Helper()
	deadline := time.After(timeout)
	var seen []TaskEvent
	for {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				t.Fatalf("subscription closed while waiting for %s; seen=%v", what, seen)
			}
			seen = append(seen, ev)
			if pred(ev) {
				return seen
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s; seen=%v", what, seen)
		}
	}
}

func TestRealWorkerQueueAndTargetLock(t *testing.T) {
	engine := openRealEngine(t)
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "queue.zip")
	writeTestZip(t, archivePath, 400)
	plan := realPlanTest(t, engine, archivePath)
	svc := newTestService(t, engine, nil)
	sub := svc.Subscribe()
	defer sub.Close()
	first, err := svc.Submit(JobIntent{BatchID: "real-queue", CommandID: command.IDArchiveTest, Plan: plan}, SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Submit(JobIntent{BatchID: "real-queue", CommandID: command.IDArchiveTest, Plan: plan}, SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var events []TaskEvent
	done := map[string]bool{}
	deadline := time.After(60 * time.Second)
collect:
	for {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				t.Fatalf("subscription closed")
			}
			events = append(events, ev)
			if ev.State.IsTerminal() && ev.Result != nil {
				done[ev.TaskID] = true
			}
			if done[first.ID] && done[second.ID] {
				break collect
			}
		case <-deadline:
			t.Fatalf("tasks did not both finish; events=%v", events)
		}
	}
	firstTerminal, secondRunning := uint64(0), uint64(0)
	firstState, secondState := task.TaskState(""), task.TaskState("")
	for _, ev := range events {
		switch ev.TaskID {
		case first.ID:
			if ev.State.IsTerminal() && ev.Result != nil && firstTerminal == 0 {
				firstTerminal = ev.Seq
				firstState = ev.State
			}
		case second.ID:
			if ev.State == task.Running && secondRunning == 0 {
				secondRunning = ev.Seq
			}
			if ev.State.IsTerminal() && ev.Result != nil {
				secondState = ev.State
			}
		}
	}
	if firstTerminal == 0 || secondRunning == 0 {
		t.Fatalf("missing terminal/running events: first=%d second=%d", firstTerminal, secondRunning)
	}
	if secondRunning < firstTerminal {
		t.Fatalf("same-target second task started (seq %d) before the first became terminal (seq %d)", secondRunning, firstTerminal)
	}
	if firstState != task.Completed || secondState != task.Completed {
		t.Fatalf("states = %s/%s, want completed/completed", firstState, secondState)
	}
	views := svc.Tasks()
	if len(views) != 2 || views[0].Result == nil || views[0].Result.Files != 400 || views[1].Result == nil || views[1].Result.Files != 400 {
		t.Fatalf("real test results = %+v / %+v", views[0].Result, views[1].Result)
	}
}

func TestRealWorkerSlowSubscriberCoalescesProgress(t *testing.T) {
	engine := openRealEngine(t)
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "slow.zip")
	writeTestZip(t, archivePath, 3000)
	plan := realPlanTest(t, engine, archivePath)
	svc := newTestService(t, engine, nil)
	sub := svc.Subscribe()
	defer sub.Close()
	view, err := svc.Submit(JobIntent{BatchID: "real-slow", CommandID: command.IDArchiveTest, Plan: plan}, SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	terminal := awaitTerminal(t, svc, view.ID)
	if terminal.State != task.Completed || terminal.Result == nil || terminal.Result.Files != 3000 {
		t.Fatalf("terminal = %s %+v", terminal.State, terminal.Result)
	}
	// The real worker reports cumulative byte progress for Test; progress is
	// advisory and never a quota. Total stays unknown (-1) until the engine
	// reports a total.
	if terminal.Progress.Phase != PhaseQueued && terminal.Progress.Total >= 0 && terminal.Progress.Done > terminal.Progress.Total {
		t.Fatalf("terminal progress = %+v, want done <= total", terminal.Progress)
	}
	if terminal.Progress.Phase != PhaseDone {
		t.Fatalf("terminal phase = %s, want done", terminal.Progress.Phase)
	}
	progressCount := 0
	var terminalEvent *TaskEvent
	deadline := time.After(30 * time.Second)
drain:
	for {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				break drain
			}
			if ev.TaskID != view.ID {
				continue
			}
			if ev.Event == nil && !ev.Cleared && ev.Progress != nil && ev.State == task.Running && ev.Result == nil {
				progressCount++
			}
			if ev.State.IsTerminal() && ev.Result != nil {
				copyEv := ev
				terminalEvent = &copyEv
				break drain
			}
		case <-deadline:
			t.Fatalf("timed out draining events; progress=%d", progressCount)
		}
	}
	if terminalEvent == nil {
		t.Fatalf("slow subscriber lost the terminal event")
	}
	if terminalEvent.State != task.Completed || terminalEvent.Result.Files != 3000 {
		t.Fatalf("terminal event = %+v", terminalEvent)
	}
	if progressCount > 48 {
		t.Fatalf("slow subscriber saw %d progress events, want coalesced (<=48)", progressCount)
	}
	t.Logf("real slow subscriber: %d coalesced progress events for 3000 items; terminal progress %+v", progressCount, terminal.Progress)
}

func TestRealWorkerWaitPromptAnswerAndCancel(t *testing.T) {
	engine := openRealEngine(t)
	dir := t.TempDir()
	const password = "PromptSecret-73"
	encrypted := writeEncryptedZip(t, dir, password)
	plan := realPlanTest(t, engine, encrypted)
	planJSON, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(planJSON), password) || strings.Contains(string(planJSON), "password") {
		t.Fatalf("real test plan JSON contains password material: %s", planJSON)
	}
	svc := newTestService(t, engine, nil)
	sub := svc.Subscribe()
	defer sub.Close()
	view, err := svc.Submit(JobIntent{BatchID: "real-prompt", CommandID: command.IDArchiveTest, Plan: plan}, SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	events := awaitEvent(t, sub, 30*time.Second, "password prompt", func(ev TaskEvent) bool {
		return ev.TaskID == view.ID && ev.Prompt != nil && ev.State == task.WaitingForPassword
	})
	var prompt *Prompt
	promptEvents := 0
	for i := range events {
		if events[i].TaskID == view.ID && events[i].Prompt != nil {
			promptEvents++
			prompt = events[i].Prompt
		}
	}
	if prompt == nil || prompt.Kind != "password" || prompt.Message == "" || prompt.ID == 0 {
		t.Fatalf("prompt event = %+v", prompt)
	}
	if promptEvents != 1 {
		t.Fatalf("prompt events = %d, want 1", promptEvents)
	}
	waiting := findView(svc, view.ID)
	if waiting == nil || waiting.State != task.WaitingForPassword || waiting.Progress.Phase != PhaseWaitingForPassword || waiting.Prompt == nil || waiting.Prompt.ID != prompt.ID {
		t.Fatalf("waiting view = %+v", waiting)
	}
	if err := svc.AnswerPrompt(view.ID, prompt.ID+999, []byte(password)); !errors.Is(err, ErrNoPendingPrompt) {
		t.Fatalf("AnswerPrompt(wrong id) error = %v, want ErrNoPendingPrompt", err)
	}
	if err := svc.AnswerPrompt("missing", prompt.ID, []byte(password)); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("AnswerPrompt(unknown task) error = %v, want ErrTaskNotFound", err)
	}
	if err := svc.AnswerPrompt(view.ID, prompt.ID, []byte(password)); err != nil {
		t.Fatalf("AnswerPrompt: %v", err)
	}
	if err := svc.AnswerPrompt(view.ID, prompt.ID, []byte(password)); !errors.Is(err, ErrNoPendingPrompt) {
		t.Fatalf("second AnswerPrompt error = %v, want ErrNoPendingPrompt", err)
	}
	result := awaitTerminal(t, svc, view.ID)
	if result.State != task.Completed || result.Result == nil || result.Result.Status != archive.RunCompleted || result.Result.Files != 1 {
		t.Fatalf("answered prompt terminal = %s %+v", result.State, result.Result)
	}
	if result.Prompt != nil || result.Progress.Phase != PhaseDone {
		t.Fatalf("terminal prompt/phase = %+v/%s", result.Prompt, result.Progress.Phase)
	}
	// No password material in task JSON or event JSON.
	if encoded, err := json.Marshal(svc.Tasks()); err != nil || strings.Contains(string(encoded), password) {
		t.Fatalf("task JSON contains password (%v): %s", err, encoded)
	}
	if encoded, err := json.Marshal(events); err != nil || strings.Contains(string(encoded), password) {
		t.Fatalf("event JSON contains password (%v): %s", err, encoded)
	}

	// Cancelling while waiting for a password confirms cancellation and leaves
	// the worker usable; no answer is accepted after cancellation.
	second, err := svc.Submit(JobIntent{BatchID: "real-prompt-cancel", CommandID: command.IDArchiveTest, Plan: plan}, SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var cancelPrompt *Prompt
	awaitEvent(t, sub, 30*time.Second, "second password prompt", func(ev TaskEvent) bool {
		if ev.TaskID == second.ID && ev.Prompt != nil && ev.State == task.WaitingForPassword {
			copyPrompt := *ev.Prompt
			cancelPrompt = &copyPrompt
			return true
		}
		return false
	})
	if err := svc.Cancel(second.ID); err != nil {
		t.Fatalf("Cancel(waiting prompt): %v", err)
	}
	cancelled := awaitTerminal(t, svc, second.ID)
	if cancelled.State != task.Cancelled {
		t.Fatalf("cancelled prompt state = %s, want cancelled", cancelled.State)
	}
	if cancelled.Error != nil {
		t.Fatalf("cancelled prompt error = %v, want nil", cancelled.Error)
	}
	if err := svc.AnswerPrompt(second.ID, cancelPrompt.ID, []byte(password)); !errors.Is(err, ErrNoPendingPrompt) {
		t.Fatalf("AnswerPrompt after cancel error = %v, want ErrNoPendingPrompt", err)
	}
	// The same worker still runs a later task.
	plain := filepath.Join(dir, "plain.zip")
	writeTestZip(t, plain, 5)
	third, err := svc.Submit(JobIntent{BatchID: "real-after-cancel", CommandID: command.IDArchiveTest, Plan: realPlanTest(t, engine, plain)}, SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if after := awaitTerminal(t, svc, third.ID); after.State != task.Completed || after.Result == nil || after.Result.Files != 5 {
		t.Fatalf("task after prompt cancel = %s %+v", after.State, after.Result)
	}
}

func TestRealWorkerBatchCredentialReuseAndDestroy(t *testing.T) {
	engine := openRealEngine(t)
	dir := t.TempDir()
	const password = "ReuseSecret-55"
	encrypted := writeEncryptedZip(t, dir, password)
	plan := realPlanTest(t, engine, encrypted)
	// The credential copies the caller's bytes: mutating the caller's slice
	// afterwards must not change the password that answers the engine.
	pw := []byte(password)
	cred := NewBatchCredential(pw)
	pw[0] = 'X'
	svc := newTestService(t, engine, nil)
	sub := svc.Subscribe()
	defer sub.Close()
	view, err := svc.Submit(JobIntent{BatchID: "real-reuse", CommandID: command.IDArchiveTest, Plan: plan}, SubmitOptions{Credential: cred})
	if err != nil {
		t.Fatal(err)
	}
	terminal := awaitTerminal(t, svc, view.ID)
	if terminal.State != task.Completed || terminal.Result == nil || terminal.Result.Files != 1 {
		t.Fatalf("credential task terminal = %s %+v", terminal.State, terminal.Result)
	}
	for _, ev := range awaitDrain(t, sub) {
		if ev.TaskID == view.ID && ev.Prompt != nil {
			t.Fatalf("batch credential task still prompted interactively: %+v", ev.Prompt)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for !cred.IsDestroyed() {
		if time.Now().After(deadline) {
			t.Fatalf("batch credential not destroyed after the batch finished")
		}
		time.Sleep(time.Millisecond)
	}
	if encoded, err := json.Marshal(svc.Tasks()); err != nil || strings.Contains(string(encoded), password) {
		t.Fatalf("task JSON contains password (%v): %s", err, encoded)
	}
}

func awaitDrain(t *testing.T, sub *Subscription) []TaskEvent {
	t.Helper()
	var events []TaskEvent
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				return events
			}
			events = append(events, ev)
			if ev.State.IsTerminal() {
				return events
			}
		case <-deadline:
			return events
		}
	}
}

func TestRealWorkerCancelRaceAndLateCompletion(t *testing.T) {
	engine := openRealEngine(t)
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "race.zip")
	writeTestZip(t, archivePath, 3000)
	plan := realPlanTest(t, engine, archivePath)
	svc := newTestService(t, engine, nil)
	sub := svc.Subscribe()
	defer sub.Close()
	view, err := svc.Submit(JobIntent{BatchID: "real-race", CommandID: command.IDArchiveTest, Plan: plan}, SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Cancel as soon as the task is observed running: the real worker may
	// confirm the cancel or finish first; both terminal outcomes are legal and
	// no third outcome or second terminal event is allowed.
	awaitEvent(t, sub, 30*time.Second, "running", func(ev TaskEvent) bool {
		return ev.TaskID == view.ID && ev.State == task.Running
	})
	if err := svc.Cancel(view.ID); err != nil {
		t.Fatalf("Cancel(running): %v", err)
	}
	terminal := awaitTerminal(t, svc, view.ID)
	switch terminal.State {
	case task.Cancelled:
		if terminal.Result != nil && terminal.Result.Status != archive.RunCancelled {
			t.Fatalf("cancelled result = %+v, want cancelled status when present", terminal.Result)
		}
		if terminal.Error != nil {
			t.Fatalf("cancelled error = %v, want nil", terminal.Error)
		}
	case task.Completed:
		if terminal.Result == nil || terminal.Result.Status != archive.RunCompleted || terminal.Result.Files != 3000 {
			t.Fatalf("late completion result = %+v", terminal.Result)
		}
	default:
		t.Fatalf("cancel race ended in %s, want cancelled or completed; view=%+v", terminal.State, terminal)
	}
	// A cancel after the terminal state is an idempotent no-op.
	if err := svc.Cancel(view.ID); err != nil {
		t.Fatalf("Cancel(terminal): %v", err)
	}
	if again := findView(svc, view.ID); again == nil || again.State != terminal.State {
		t.Fatalf("terminal state changed after late Cancel: %+v, want %s", again, terminal.State)
	}
	// The worker stays usable: a later task completes.
	plain := filepath.Join(dir, "after-race.zip")
	writeTestZip(t, plain, 3)
	next, err := svc.Submit(JobIntent{BatchID: "real-race-next", CommandID: command.IDArchiveTest, Plan: realPlanTest(t, engine, plain)}, SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if done := awaitTerminal(t, svc, next.ID); done.State != task.Completed || done.Result == nil || done.Result.Files != 3 {
		t.Fatalf("task after cancel race = %s %+v", done.State, done.Result)
	}
}

func TestRealWorkerWritesWithoutBridgeAreUnsupported(t *testing.T) {
	engine := openRealEngine(t)
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "write.zip")
	writeTestZip(t, archivePath, 3)
	ref, err := archive.NewArchiveRef(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	extractPlan, err := engine.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: filepath.Join(dir, "out"), Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatalf("Plan(extract): %v", err)
	}
	input := filepath.Join(dir, "input.txt")
	if err := os.WriteFile(input, []byte("input data"), 0o644); err != nil {
		t.Fatal(err)
	}
	createPlan, err := engine.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: dir, OutputName: "created.7z", Format: archive.Format7z})
	if err != nil {
		t.Fatalf("Plan(create): %v", err)
	}
	shareCalls := 0
	share := func(files []string, title string) error {
		shareCalls++
		return nil
	}
	svc := newTestService(t, engine, share)
	entry, ok := command.DefaultRegistry().Entry(command.IDArchiveCreate7zAndShare)
	if !ok {
		t.Fatal("create.andShare missing from catalog")
	}
	createView, err := svc.Submit(JobIntent{BatchID: "real-write", CommandID: command.IDArchiveCreate7zAndShare, Plan: createPlan, FollowUps: entry.FollowUps}, SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	extractView, err := svc.Submit(JobIntent{BatchID: "real-write", CommandID: command.IDArchiveExtractSmart, Plan: extractPlan}, SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{createView.ID, extractView.ID} {
		view := awaitTerminal(t, svc, id)
		if view.State != task.Failed {
			t.Fatalf("write task state = %s, want failed (write bridge not wired); view=%+v", view.State, view)
		}
		if view.Result != nil {
			t.Fatalf("unsupported write returned a result: %+v", view.Result)
		}
		if view.Error == nil || view.Error.Code != enginehost.CodeUnsupported {
			t.Fatalf("unsupported write error = %+v, want CodeUnsupported", view.Error)
		}
	}
	if shareCalls != 0 {
		t.Fatalf("failed write tasks called share %d times, want 0", shareCalls)
	}
	if entries, err := os.ReadDir(filepath.Join(dir, "out")); err == nil && len(entries) != 0 {
		t.Fatalf("unsupported extract wrote files: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(dir, "created.7z")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unsupported create left an output file: %v", err)
	}
}
