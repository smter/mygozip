package taskservice

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/benchmark"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/fileops"
	"mygozip/internal/task"
)

// fakeBenchmarkRunner is a scripted BenchmarkRunner: these tests drive the
// task queue, events, cancel and error mapping deterministically. Real worker
// benchmark execution is covered in internal/app and internal/ui real-worker
// tests against the pinned private worker binary, never by a fake success.
type fakeBenchmarkRunner struct {
	supports bool
	mu       sync.Mutex
	calls    int
	lastPlan enginehost.BenchmarkPlan
	run      func(ctx context.Context, plan enginehost.BenchmarkPlan, onProgress func(enginehost.Progress)) (benchmark.Result, error)
}

func (f *fakeBenchmarkRunner) SupportsBenchmark() bool { return f.supports }

func (f *fakeBenchmarkRunner) RunBenchmark(ctx context.Context, plan enginehost.BenchmarkPlan, onProgress func(enginehost.Progress)) (benchmark.Result, error) {
	f.mu.Lock()
	f.calls++
	f.lastPlan = plan
	run := f.run
	f.mu.Unlock()
	if run == nil {
		return benchmark.Result{Status: benchmark.StatusFailed}, nil
	}
	return run(ctx, plan, onProgress)
}

func (f *fakeBenchmarkRunner) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func benchmarkTestPlan(t *testing.T) enginehost.BenchmarkPlan {
	t.Helper()
	plan, err := enginehost.PlanBenchmark(benchmark.Request{
		Method: "LZMA2", Level: -1, DictionaryBytes: 1 << 18, Threads: 1,
		Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 30,
	}, 0)
	if err != nil {
		t.Fatalf("PlanBenchmark: %v", err)
	}
	return plan
}

// benchmarkOKResult is a small but fully valid typed ok result: one measured
// encode and one measured decode sample with honest clock inputs.
func benchmarkOKResult() benchmark.Result {
	enc := benchmark.Sample{
		Phase: benchmark.PhaseEncode, Sample: 0, Iterations: 1, UnpackBytes: 1 << 20, PackedBytes: 1 << 19,
		WallTicks: 1000, WallFreq: 1000, SpeedBytesPerSec: 1 << 20, Rating: 1000000, MIPS: benchmark.MIPS(1000000), Valid: true,
	}
	dec := benchmark.Sample{
		Phase: benchmark.PhaseDecode, Sample: 0, Iterations: 1, UnpackBytes: 1 << 20, PackedBytes: 1 << 19,
		WallTicks: 1000, WallFreq: 1000, SpeedBytesPerSec: 1 << 20, Rating: 1000000, MIPS: benchmark.MIPS(1000000), Valid: true,
	}
	return benchmark.Result{
		Status: benchmark.StatusOK,
		Info: benchmark.Info{
			DictionaryBytes: 1 << 18, InputBytes: 1 << 20, PackedBytes: 1 << 19,
			Threads: 1, Samples: 1, RequestedIterations: 1, RatingModel: benchmark.RatingModel,
		},
		Samples: []benchmark.Sample{enc, dec},
	}
}

func newBenchmarkTestService(t *testing.T, runner BenchmarkRunner) *Service {
	t.Helper()
	engine := &fakeEngine{run: func(context.Context, archive.OperationPlan, archive.RunOptions) (archive.RunResult, error) {
		return archive.RunResult{Status: archive.RunCompleted}, nil
	}}
	svc, err := New(Options{Engine: engine, Benchmark: runner, FileOps: fileops.New(fileops.Config{})})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

func submitBenchmark(t *testing.T, svc *Service, batch string, plan enginehost.BenchmarkPlan) TaskView {
	t.Helper()
	view, err := svc.SubmitBenchmark(BenchmarkIntent{BatchID: task.BatchID(batch), CommandID: command.IDAppBenchmark, Plan: plan})
	if err != nil {
		t.Fatalf("SubmitBenchmark(%s): %v", batch, err)
	}
	return view
}

func TestBenchmarkSubmitValidation(t *testing.T) {
	plan := benchmarkTestPlan(t)
	svc := newBenchmarkTestService(t, &fakeBenchmarkRunner{supports: true, run: func(context.Context, enginehost.BenchmarkPlan, func(enginehost.Progress)) (benchmark.Result, error) {
		return benchmarkOKResult(), nil
	}})
	if n := len(svc.Tasks()); n != 0 {
		t.Fatalf("new benchmark service has %d tasks, want 0", n)
	}

	badBatch := BenchmarkIntent{BatchID: "  ", CommandID: command.IDAppBenchmark, Plan: plan}
	unknownCmd := BenchmarkIntent{BatchID: "b", CommandID: "not.a.command", Plan: plan}
	wrongCmd := BenchmarkIntent{BatchID: "b", CommandID: command.IDFileDelete, Plan: plan}
	autoNoRAM := plan
	autoNoRAM.Request.MemoryCapBytes = 0
	autoNoRAM.RAMBytes = 0
	for name, intent := range map[string]BenchmarkIntent{
		"empty batch": badBatch, "unknown command": unknownCmd, "wrong command": wrongCmd,
	} {
		if _, err := svc.SubmitBenchmark(intent); !errors.Is(err, ErrInvalidIntent) {
			t.Fatalf("%s: error = %v, want ErrInvalidIntent", name, err)
		}
	}
	if _, err := svc.SubmitBenchmark(BenchmarkIntent{BatchID: "b", CommandID: command.IDAppBenchmark, Plan: autoNoRAM}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("auto plan without RAM error = %v, want ErrInvalidIntent", err)
	}
	if n := len(svc.Tasks()); n != 0 {
		t.Fatalf("rejected benchmark submits created %d tasks, want 0", n)
	}

	// A nil runner and a runner whose engine does not advertise the feature
	// fail closed: no task is created and no result is fabricated.
	nilSvc := newBenchmarkTestService(t, nil)
	if _, err := nilSvc.SubmitBenchmark(BenchmarkIntent{BatchID: "b", CommandID: command.IDAppBenchmark, Plan: plan}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("nil runner error = %v, want ErrInvalidIntent", err)
	}
	noSupport := &fakeBenchmarkRunner{supports: false}
	noSupportSvc := newBenchmarkTestService(t, noSupport)
	if _, err := noSupportSvc.SubmitBenchmark(BenchmarkIntent{BatchID: "b", CommandID: command.IDAppBenchmark, Plan: plan}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("unsupported runner error = %v, want ErrInvalidIntent", err)
	}
	if noSupport.callCount() != 0 {
		t.Fatal("unsupported runner was called")
	}

	view := submitBenchmark(t, svc, "bench-1", plan)
	if view.BatchID != "bench-1" || view.CommandID != command.IDAppBenchmark {
		t.Fatalf("submitted view = %+v", view)
	}
	terminal := awaitTerminal(t, svc, view.ID)
	if terminal.State != task.Completed {
		t.Fatalf("state = %s, want completed", terminal.State)
	}
}

func TestBenchmarkTaskSuccessProgressEventsAndClear(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	runner := &fakeBenchmarkRunner{supports: true, run: func(ctx context.Context, plan enginehost.BenchmarkPlan, onProgress func(enginehost.Progress)) (benchmark.Result, error) {
		onProgress(enginehost.Progress{Phase: benchmark.PhaseEncode, Sample: 0, Completed: 1024, Total: 4096})
		onProgress(enginehost.Progress{Phase: benchmark.PhaseDecode, Sample: 0, Completed: 2048})
		close(started)
		<-release
		return benchmarkOKResult(), nil
	}}
	svc := newBenchmarkTestService(t, runner)
	sub := svc.Subscribe()
	defer sub.Close()
	view := submitBenchmark(t, svc, "bench-progress", benchmarkTestPlan(t))
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("benchmark task did not start")
	}
	progressView := awaitView(t, svc, view.ID, func(v TaskView) bool {
		return v.Progress.Benchmark != nil && v.Progress.Benchmark.Phase == benchmark.PhaseDecode && v.Progress.Benchmark.Completed == 2048
	})
	if progressView.Progress.Total != -1 || progressView.Progress.Done != 0 {
		t.Fatalf("benchmark progress invented Done/Total: %+v", progressView.Progress)
	}
	close(release)
	terminal := awaitTerminal(t, svc, view.ID)
	if terminal.State != task.Completed {
		t.Fatalf("state = %s, want completed", terminal.State)
	}
	if terminal.Benchmark == nil {
		t.Fatal("terminal benchmark view has no Benchmark result")
	}
	if terminal.Benchmark.Method != "LZMA2" {
		t.Fatalf("benchmark method = %q, want LZMA2", terminal.Benchmark.Method)
	}
	if terminal.Benchmark.Error != nil {
		t.Fatalf("completed benchmark carries error: %+v", terminal.Benchmark.Error)
	}
	if terminal.Benchmark.Result.Status != benchmark.StatusOK {
		t.Fatalf("result status = %s, want ok", terminal.Benchmark.Result.Status)
	}
	if err := terminal.Benchmark.Result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if len(terminal.Benchmark.Result.Samples) != 2 {
		t.Fatalf("samples = %d, want 2", len(terminal.Benchmark.Result.Samples))
	}

	// The subscription must carry benchmark progress and the terminal result.
	var sawProgress, sawTerminal bool
	deadline := time.After(5 * time.Second)
	for !sawTerminal {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				t.Fatal("subscription closed before terminal event")
			}
			if ev.TaskID != view.ID {
				continue
			}
			if ev.Progress != nil && ev.Progress.Benchmark != nil {
				sawProgress = true
			}
			if ev.State.IsTerminal() {
				sawTerminal = true
				if ev.Benchmark == nil || ev.Benchmark.Result.Status != benchmark.StatusOK {
					t.Fatalf("terminal event benchmark = %+v", ev.Benchmark)
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for benchmark events")
		}
	}
	if !sawProgress {
		t.Fatal("subscription never delivered a benchmark progress event")
	}

	if runner.callCount() != 1 {
		t.Fatalf("runner calls = %d, want 1", runner.callCount())
	}
	if n := svc.ClearFinished(); n != 1 {
		t.Fatalf("ClearFinished removed %d, want 1", n)
	}
	if n := len(svc.Tasks()); n != 0 {
		t.Fatalf("tasks after ClearFinished = %d, want 0", n)
	}
}

func TestBenchmarkTaskFailureMapping(t *testing.T) {
	cases := []struct {
		name     string
		run      func() (benchmark.Result, error)
		wantCode enginehost.ErrorCode
	}{
		{
			name: "structured host error",
			run: func() (benchmark.Result, error) {
				return benchmark.Result{}, &enginehost.Error{Code: enginehost.CodeOutOfMemory, Stage: "benchmark", Message: "estimate exceeds cap", ExitCode: -1}
			},
			wantCode: enginehost.CodeOutOfMemory,
		},
		{
			name: "non-ok without error",
			run: func() (benchmark.Result, error) {
				return benchmark.Result{Status: benchmark.StatusFailed, Message: "native failure"}, nil
			},
			wantCode: enginehost.CodeEngineProtocol,
		},
		{
			name: "plain error without structure",
			run: func() (benchmark.Result, error) {
				return benchmark.Result{}, errors.New("transport broke")
			},
			wantCode: enginehost.CodeEngineUnavailable,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeBenchmarkRunner{supports: true, run: func(context.Context, enginehost.BenchmarkPlan, func(enginehost.Progress)) (benchmark.Result, error) {
				return tc.run()
			}}
			svc := newBenchmarkTestService(t, runner)
			view := submitBenchmark(t, svc, "bench-fail", benchmarkTestPlan(t))
			terminal := awaitTerminal(t, svc, view.ID)
			if terminal.State != task.Failed {
				t.Fatalf("state = %s, want failed", terminal.State)
			}
			if terminal.Benchmark == nil || terminal.Benchmark.Error == nil {
				t.Fatalf("failed benchmark result = %+v, want structured error", terminal.Benchmark)
			}
			if terminal.Benchmark.Error.Code != tc.wantCode {
				t.Fatalf("error code = %s, want %s", terminal.Benchmark.Error.Code, tc.wantCode)
			}
			if terminal.Benchmark.Method != "LZMA2" {
				t.Fatalf("method = %q, want LZMA2", terminal.Benchmark.Method)
			}
			if terminal.Benchmark.Result.Status == benchmark.StatusOK {
				t.Fatalf("failed benchmark reported ok: %+v", terminal.Benchmark.Result)
			}
		})
	}
}

func TestBenchmarkTaskCancelRunning(t *testing.T) {
	cases := []struct {
		name   string
		code   enginehost.ErrorCode
		result benchmark.Result
	}{
		// The real enginehost.Client returns a zero-value result together with
		// CodeCancelled when the worker confirms a cancel; the task result must
		// still carry the typed cancelled status (ticket 210 ISSUES-2).
		{"cancelled with zero-value result", enginehost.CodeCancelled, benchmark.Result{}},
		{"timeout with zero-value result", enginehost.CodeTimeout, benchmark.Result{}},
		// A typed cancelled result carrying partial samples is normalized to
		// cancelled with no samples.
		{"cancelled with partial samples", enginehost.CodeCancelled, benchmark.Result{
			Status:  benchmark.StatusCancelled,
			Info:    benchmark.Info{Samples: 1},
			Samples: []benchmark.Sample{{Phase: benchmark.PhaseEncode, Sample: 0, Valid: false}},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{})
			runner := &fakeBenchmarkRunner{supports: true, run: func(ctx context.Context, plan enginehost.BenchmarkPlan, onProgress func(enginehost.Progress)) (benchmark.Result, error) {
				onProgress(enginehost.Progress{Phase: benchmark.PhaseEncode, Sample: 0, Completed: 512, Total: 4096})
				close(started)
				<-ctx.Done()
				return tc.result, &enginehost.Error{Code: tc.code, Stage: "benchmark", Message: "cancelled by user", ExitCode: -1}
			}}
			svc := newBenchmarkTestService(t, runner)
			view := submitBenchmark(t, svc, "bench-cancel", benchmarkTestPlan(t))
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("benchmark task did not start")
			}
			if err := svc.Cancel(view.ID); err != nil {
				t.Fatalf("Cancel: %v", err)
			}
			terminal := awaitTerminal(t, svc, view.ID)
			if terminal.State != task.Cancelled {
				t.Fatalf("state = %s, want cancelled", terminal.State)
			}
			if terminal.Benchmark == nil {
				t.Fatal("cancelled benchmark has no typed result")
			}
			if terminal.Benchmark.Error != nil {
				t.Fatalf("confirmed cancel carries error: %+v", terminal.Benchmark.Error)
			}
			if terminal.Benchmark.Method != "LZMA2" {
				t.Fatalf("method = %q, want LZMA2", terminal.Benchmark.Method)
			}
			if terminal.Benchmark.Result.Status != benchmark.StatusCancelled {
				t.Fatalf("result status = %q, want cancelled", terminal.Benchmark.Result.Status)
			}
			if len(terminal.Benchmark.Result.Samples) != 0 {
				t.Fatalf("cancelled benchmark kept %d samples", len(terminal.Benchmark.Result.Samples))
			}
		})
	}
}

func TestBenchmarkTaskCancelLateKeepsCompletedResult(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	runner := &fakeBenchmarkRunner{supports: true, run: func(ctx context.Context, plan enginehost.BenchmarkPlan, onProgress func(enginehost.Progress)) (benchmark.Result, error) {
		close(started)
		<-release
		return benchmarkOKResult(), nil
	}}
	svc := newBenchmarkTestService(t, runner)
	view := submitBenchmark(t, svc, "bench-late", benchmarkTestPlan(t))
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("benchmark task did not start")
	}
	if err := svc.Cancel(view.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	awaitView(t, svc, view.ID, func(v TaskView) bool { return v.State == task.Cancelling })
	close(release)
	terminal := awaitTerminal(t, svc, view.ID)
	if terminal.State != task.Completed {
		t.Fatalf("late cancel state = %s, want completed (the run already produced a valid ok result)", terminal.State)
	}
	if terminal.Benchmark == nil || terminal.Benchmark.Result.Status != benchmark.StatusOK {
		t.Fatalf("late cancel benchmark = %+v, want ok result", terminal.Benchmark)
	}
}

func TestBenchmarkBatchKindIsolation(t *testing.T) {
	// started is buffered for both benchmark runners, so a runner that starts
	// before the test reads the barrier never drops its start signal (the
	// ticket 210 ISSUES-1 -race flake). release is closed idempotently, and the
	// cleanup registered after newBenchmarkTestService runs first (LIFO), so a
	// failed assertion always releases the blocked runners before Service.Close.
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	runner := &fakeBenchmarkRunner{supports: true, run: func(ctx context.Context, plan enginehost.BenchmarkPlan, onProgress func(enginehost.Progress)) (benchmark.Result, error) {
		started <- struct{}{}
		select {
		case <-release:
			return benchmarkOKResult(), nil
		case <-ctx.Done():
			return benchmark.Result{}, &enginehost.Error{Code: enginehost.CodeCancelled, Stage: "benchmark", Message: "cancelled", ExitCode: -1}
		}
	}}
	svc := newBenchmarkTestService(t, runner)
	t.Cleanup(releaseAll)
	view := submitBenchmark(t, svc, "shared-batch", benchmarkTestPlan(t))
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("benchmark task did not start")
	}
	// An archive submit or a file submit into the live benchmark batch is
	// rejected before creating a task; a second benchmark task in the same
	// benchmark batch is allowed.
	root := t.TempDir()
	if _, err := svc.Submit(testIntent(t, "a", "shared-batch", root, "a.7z", command.IDArchiveCreate7z, nil), SubmitOptions{}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("archive submit into live benchmark batch error = %v, want ErrInvalidIntent", err)
	}
	fp, perr := svc.files.Plan(context.Background(), fileops.Request{Op: fileops.OpCreateDir, TargetDir: root, Name: "nope"})
	if perr != nil {
		t.Fatalf("fileops Plan: %v", perr)
	}
	conf, cerr := fp.Confirm()
	if cerr != nil {
		t.Fatalf("fileops Confirm: %v", cerr)
	}
	if _, err := svc.SubmitFileBatch([]FileIntent{{BatchID: "shared-batch", CommandID: command.IDFileCreateFolder, Plan: fp, Confirmation: conf}}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("file submit into live benchmark batch error = %v, want ErrInvalidIntent", err)
	}
	if n := len(svc.Tasks()); n != 1 {
		t.Fatalf("tasks after rejected mixed submits = %d, want 1", n)
	}
	second := submitBenchmark(t, svc, "shared-batch", benchmarkTestPlan(t))
	releaseAll()
	if terminal := awaitTerminal(t, svc, view.ID); terminal.State != task.Completed {
		t.Fatalf("first benchmark state = %s, want completed", terminal.State)
	}
	if terminal := awaitTerminal(t, svc, second.ID); terminal.State != task.Completed {
		t.Fatalf("second benchmark state = %s, want completed", terminal.State)
	}

	// Reverse: a live archive batch rejects a benchmark submit with the same
	// batch id.
	archStarted := make(chan struct{})
	archRelease := make(chan struct{})
	var archReleaseOnce sync.Once
	archReleaseAll := func() { archReleaseOnce.Do(func() { close(archRelease) }) }
	engine := &fakeEngine{run: func(ctx context.Context, plan archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
		close(archStarted)
		select {
		case <-archRelease:
			return archive.RunResult{Status: archive.RunCompleted}, nil
		case <-ctx.Done():
			return archive.RunResult{Status: archive.RunCancelled}, nil
		}
	}}
	svc2, err := New(Options{Engine: engine, Benchmark: &fakeBenchmarkRunner{supports: true, run: func(context.Context, enginehost.BenchmarkPlan, func(enginehost.Progress)) (benchmark.Result, error) {
		return benchmarkOKResult(), nil
	}}, FileOps: fileops.New(fileops.Config{})})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = svc2.Close() })
	t.Cleanup(archReleaseAll)
	archRoot := t.TempDir()
	if _, err := svc2.Submit(testIntent(t, "a", "arch-batch", archRoot, "a.7z", command.IDArchiveCreate7z, nil), SubmitOptions{}); err != nil {
		t.Fatalf("archive Submit: %v", err)
	}
	select {
	case <-archStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("archive task did not start")
	}
	if _, err := svc2.SubmitBenchmark(BenchmarkIntent{BatchID: "arch-batch", CommandID: command.IDAppBenchmark, Plan: benchmarkTestPlan(t)}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("benchmark submit into live archive batch error = %v, want ErrInvalidIntent", err)
	}
	if n := len(svc2.Tasks()); n != 1 {
		t.Fatalf("tasks after rejected benchmark submit = %d, want 1", n)
	}
	views := svc2.Tasks()
	if len(views) != 1 {
		t.Fatalf("archive tasks = %+v", views)
	}
	archReleaseAll()
	if terminal := awaitTerminal(t, svc2, views[0].ID); terminal.State != task.Completed {
		t.Fatalf("archive state = %s, want completed", terminal.State)
	}
}

func TestBenchmarkSubmitAfterClose(t *testing.T) {
	runner := &fakeBenchmarkRunner{supports: true}
	svc := newBenchmarkTestService(t, runner)
	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := svc.SubmitBenchmark(BenchmarkIntent{BatchID: "b", CommandID: command.IDAppBenchmark, Plan: benchmarkTestPlan(t)}); !errors.Is(err, ErrClosed) {
		t.Fatalf("SubmitBenchmark after Close error = %v, want ErrClosed", err)
	}
}
