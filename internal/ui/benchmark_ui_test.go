package appui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/archive"
	"mygozip/internal/benchmark"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/task"
)

// benchmarkGates is the production profile plus the independently verified
// benchmark gate, mirroring main.go verifiedGates (which keeps it closed).
func benchmarkGates() archive.StageGates {
	g := productionGates()
	g[archive.GateBenchmark] = true
	return g
}

// uiBenchmarkFakeEngine is a scripted archive.Engine + BenchmarkRunner for the
// UI state-machine tests (dialog, submit, cancel, error, clear). Real worker
// success is covered by TestRealBenchmarkDialogRunsAndShowsResult; a fake is
// never used to claim a real benchmark result.
type uiBenchmarkFakeEngine struct {
	caps     archive.Capabilities
	supports bool
	run      func(ctx context.Context, plan enginehost.BenchmarkPlan, onProgress func(enginehost.Progress)) (benchmark.Result, error)
}

func (e *uiBenchmarkFakeEngine) Capabilities(context.Context) (archive.Capabilities, error) {
	return e.caps, nil
}

func (e *uiBenchmarkFakeEngine) Inspect(context.Context, archive.ArchiveRef, archive.InspectOptions) (archive.ArchiveListing, error) {
	return archive.ArchiveListing{}, errors.New("fake: inspect is not used")
}

func (e *uiBenchmarkFakeEngine) Plan(context.Context, archive.Request) (archive.OperationPlan, error) {
	return archive.OperationPlan{}, errors.New("fake: plan is not used")
}

func (e *uiBenchmarkFakeEngine) Run(context.Context, archive.OperationPlan, archive.RunOptions) (archive.RunResult, error) {
	return archive.RunResult{Status: archive.RunCompleted}, nil
}

func (e *uiBenchmarkFakeEngine) SupportsBenchmark() bool { return e.supports }

func (e *uiBenchmarkFakeEngine) RunBenchmark(ctx context.Context, plan enginehost.BenchmarkPlan, onProgress func(enginehost.Progress)) (benchmark.Result, error) {
	if e.run == nil {
		return benchmark.Result{Status: benchmark.StatusFailed}, nil
	}
	return e.run(ctx, plan, onProgress)
}

func uiBenchmarkCaps(t *testing.T) archive.Capabilities {
	t.Helper()
	caps := archive.Capabilities{
		SnapshotID: "snap-ui-benchmark",
		Build:      archive.BuildInfo{UpstreamTag: "7.0.1935.0", UpstreamCommit: "test", Protocol: 1},
		Formats:    []archive.FormatCapability{{Format: archive.FormatZip, Read: true}},
	}
	if err := caps.Validate(); err != nil {
		t.Fatalf("test capabilities: %v", err)
	}
	return caps
}

// newBenchmarkEngineHarness builds the same UI test window as newHarness but
// over an injected engine, so gate/engine availability and scripted benchmark
// runs can be exercised without a worker.
func newBenchmarkEngineHarness(t *testing.T, engine archive.Engine, initial []string, gates archive.StageGates, withView bool) *testHarness {
	t.Helper()
	ctx := context.Background()
	plat := &fakePlatform{}
	svc, err := app.New(ctx, app.Options{Engine: engine, Platform: plat, Gates: gates, PlatformName: archive.PlatformMacOS, BenchmarkRAMBytes: 16 << 30})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	h := &testHarness{t: t, svc: svc, plat: plat}
	opts := Options{
		Service:      svc,
		Version:      "0.1.0-test",
		BuildType:    "development",
		Platform:     "macOS",
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		InitialPaths: initial,
		PickOpen: func(mygo.OpenDialogOptions) ([]string, error) {
			return nil, errors.New("test: native open dialog must not be called")
		},
		PickSave: func(mygo.SaveDialogOptions) (string, error) {
			return "", errors.New("test: native save dialog must not be called")
		},
		Quit: func() {},
	}
	ctrl, err := New(opts)
	if err != nil {
		_ = svc.Close()
		t.Fatalf("New: %v", err)
	}
	h.ctrl = ctrl
	if len(initial) > 0 {
		if info, err := os.Stat(initial[0]); err == nil && info.IsDir() {
			ctrl.panes[1].resetLocation(fsLocation(initial[0]), "")
		}
	}
	t.Cleanup(func() {
		ctrl.Close()
		_ = svc.Close()
	})
	if withView {
		h.tt = ui.NewTester(ctrl.View(), 1180, 760)
	}
	return h
}

func TestBenchmarkGateClosedStaysUnavailable(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, []string{dir}, productionGates(), true, nil)
	inv, err := h.ctrl.resolveActive(command.IDAppBenchmark, command.Params{}, h.ctrl.baseOptions())
	if err != nil {
		t.Fatalf("resolveActive: %v", err)
	}
	if inv.Availability.Available || inv.Availability.Reason != command.ReasonBenchmarkUnavailable {
		t.Fatalf("gate-closed benchmark availability = %+v, want benchmarkUnavailable", inv.Availability)
	}
	h.ctrl.perform(command.IDAppBenchmark, command.Params{})
	h.waitText("Benchmark is not available yet")
	if h.tt.HasText("Run benchmark") {
		t.Fatal("benchmark dialog opened while the gate is closed")
	}
	if h.ctrl.benchmarkUI != nil && h.ctrl.benchmarkUI.open != nil && h.ctrl.benchmarkUI.open.Peek() {
		t.Fatal("benchmark dialog state opened while the gate is closed")
	}
	h.assertUIOK()
}

func TestBenchmarkGateOpenWithoutEngineSupportIsUnavailable(t *testing.T) {
	dir := t.TempDir()
	engine := &uiBenchmarkFakeEngine{caps: uiBenchmarkCaps(t), supports: false}
	h := newBenchmarkEngineHarness(t, engine, []string{dir}, benchmarkGates(), true)
	if h.svc.BenchmarkSupported() {
		t.Fatal("service reported BenchmarkSupported without engine support")
	}
	inv, err := h.ctrl.resolveActive(command.IDAppBenchmark, command.Params{}, h.ctrl.baseOptions())
	if err != nil {
		t.Fatalf("resolveActive: %v", err)
	}
	if inv.Availability.Available || inv.Availability.Reason != command.ReasonEngineUnavailable {
		t.Fatalf("no-feature benchmark availability = %+v, want engineUnavailable", inv.Availability)
	}
	h.ctrl.perform(command.IDAppBenchmark, command.Params{})
	h.waitText("The archive engine is unavailable")
	if h.tt.HasText("Run benchmark") {
		t.Fatal("benchmark dialog opened without engine support")
	}
	h.assertUIOK()
}

func TestBenchmarkDialogSubmitCancelErrorAndClear(t *testing.T) {
	dir := t.TempDir()
	started := make(chan struct{}, 1)
	failNext := false
	engine := &uiBenchmarkFakeEngine{
		caps:     uiBenchmarkCaps(t),
		supports: true,
		run: func(ctx context.Context, plan enginehost.BenchmarkPlan, onProgress func(enginehost.Progress)) (benchmark.Result, error) {
			if failNext {
				return benchmark.Result{}, &enginehost.Error{Code: enginehost.CodeOutOfMemory, Stage: "benchmark", Message: "estimate exceeds cap", ExitCode: -1}
			}
			onProgress(enginehost.Progress{Phase: benchmark.PhaseEncode, Sample: 0, Completed: 2048, Total: 4096})
			select {
			case started <- struct{}{}:
			default:
			}
			<-ctx.Done()
			// The real enginehost returns a zero-value result together with
			// CodeCancelled when the worker confirms a cancel; mirror that so
			// the task-center cancellation text is covered for the real shape.
			return benchmark.Result{}, &enginehost.Error{Code: enginehost.CodeCancelled, Stage: "benchmark", Message: "cancelled by user", ExitCode: -1}
		},
	}
	h := newBenchmarkEngineHarness(t, engine, []string{dir}, benchmarkGates(), true)
	h.waitFor("window ready", func() bool { return h.tt.HasText(filepath.Base(dir)) })
	h.ctrl.perform(command.IDAppBenchmark, command.Params{})
	h.waitText("Run benchmark")
	// The dialog preview is produced by the real app.PlanBenchmark; the
	// catalog supplies the method list and the default is the upstream LZMA.
	h.waitFor("benchmark preview", func() bool { return h.tt.HasText("LZMA · level Auto") })
	if !h.tt.HasText("Method parameters") || !h.tt.HasText("Memory cap (bytes, 0=auto)") {
		t.Fatalf("benchmark dialog fields missing; texts=%q", h.tt.Texts())
	}
	h.click("Run benchmark")
	h.waitFor("benchmark running", func() bool {
		for _, v := range h.tasks() {
			if v.CommandID == command.IDAppBenchmark && v.State == task.Running {
				return true
			}
		}
		return false
	})
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("benchmark runner was not called")
	}
	// Typed progress is shown in the task row without inventing a total.
	h.waitFor("benchmark progress text", func() bool { return h.tt.HasText("Encode · sample 1 · 2.0 KB / 4.0 KB") })
	h.click("Cancel")
	h.waitFor("benchmark cancelled", func() bool {
		for _, v := range h.tasks() {
			if v.CommandID == command.IDAppBenchmark && v.State == task.Cancelled {
				return true
			}
		}
		return false
	})
	var cancelled app.TaskView
	for _, v := range h.tasks() {
		if v.CommandID == command.IDAppBenchmark && v.State == task.Cancelled {
			cancelled = v
		}
	}
	if cancelled.Benchmark == nil || cancelled.Benchmark.Error != nil {
		t.Fatalf("cancelled benchmark result = %+v, want typed result without error", cancelled.Benchmark)
	}
	if cancelled.Benchmark.Result.Status != benchmark.StatusCancelled {
		t.Fatalf("cancelled benchmark typed status = %q, want cancelled", cancelled.Benchmark.Result.Status)
	}
	if len(cancelled.Benchmark.Result.Samples) != 0 {
		t.Fatalf("cancelled benchmark kept %d samples", len(cancelled.Benchmark.Result.Samples))
	}
	// The task center shows the typed cancelled text, not the empty-status
	// "No valid samples" fallback (ticket 210 ISSUES-2).
	h.waitText("Benchmark cancelled")
	if h.tt.HasText("No valid samples") {
		t.Fatalf("cancelled benchmark showed the no-samples fallback; texts=%q", h.tt.Texts())
	}
	h.click("Clear finished")
	h.waitFor("finished benchmark cleared", func() bool { return len(h.tasks()) == 0 })

	// Second run: a structured failure is shown as a stable error and a
	// copyable detail, never as a fake success.
	failNext = true
	h.ctrl.perform(command.IDAppBenchmark, command.Params{})
	h.waitText("Run benchmark")
	h.click("Run benchmark")
	h.waitFor("benchmark failed", func() bool {
		for _, v := range h.tasks() {
			if v.CommandID == command.IDAppBenchmark && v.State == task.Failed {
				return true
			}
		}
		return false
	})
	h.waitText("The memory estimate exceeds the admission cap")
	h.waitText("estimate exceeds cap")
	if !h.tt.HasText("Copy error details") {
		t.Fatalf("failed benchmark lacks copy details action; texts=%q", h.tt.Texts())
	}
	h.click("Clear finished")
	h.waitFor("failed benchmark cleared", func() bool { return len(h.tasks()) == 0 })
	h.assertUIOK()
}

// TestRealBenchmarkDialogRunsAndShowsResult proves the real chain through the
// window: the gate and the real worker's benchmark feature make the command
// available, the dialog previews a typed plan through app.PlanBenchmark, Run
// submits through app.SubmitBenchmark, the resident worker runs the benchmark
// and the task center shows the verified typed result.
func TestRealBenchmarkDialogRunsAndShowsResult(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, []string{dir}, benchmarkGates(), true, nil)
	h.waitFor("window ready", func() bool { return h.tt.HasText(filepath.Base(dir)) })
	inv, err := h.ctrl.resolveActive(command.IDAppBenchmark, command.Params{}, h.ctrl.baseOptions())
	if err != nil {
		t.Fatalf("resolveActive: %v", err)
	}
	if !inv.Availability.Available {
		t.Fatalf("benchmark availability = %+v, want available", inv.Availability)
	}
	h.ctrl.perform(command.IDAppBenchmark, command.Params{})
	h.waitText("Run benchmark")
	h.waitFor("benchmark preview", func() bool { return h.tt.HasText("LZMA · level Auto") })
	// Choose the smallest catalog dictionary (256 KB) from the real dictionary
	// select so the real run stays small and deterministic. The default
	// dictionary is the upstream 32 MiB LZMA default, which would make a test
	// run take tens of seconds.
	h.click("Dictionary (bytes)")
	h.waitFor("dictionary options", func() bool { return h.tt.HasText("256 KB") })
	h.click("256 KB")
	h.waitFor("dictionary selected", func() bool { return h.tt.HasText("dictionary 256 KB") })
	// One thread, one iteration, one warmup sample, one measured sample and a
	// 1 GiB explicit admission cap.
	h.fillField("Threads", "1")
	h.fillField("Warmup samples", "1")
	h.fillField("Samples", "1")
	h.fillField("Memory cap (bytes, 0=auto)", "1073741824")
	h.waitFor("benchmark preview updated", func() bool {
		return h.tt.HasText("threads 1") && h.tt.HasText("warmup 1") && h.tt.HasText("admission cap 1.0 GB")
	})
	h.click("Run benchmark")
	h.waitFor("benchmark terminal", func() bool {
		for _, v := range h.tasks() {
			if v.CommandID == command.IDAppBenchmark && v.State.IsTerminal() {
				return true
			}
		}
		return false
	})
	var view app.TaskView
	for _, v := range h.tasks() {
		if v.CommandID == command.IDAppBenchmark {
			view = v
		}
	}
	if view.State != task.Completed {
		t.Fatalf("real benchmark state = %s, want completed; view=%+v", view.State, view)
	}
	if view.Benchmark == nil || view.Benchmark.Error != nil {
		t.Fatalf("real benchmark result = %+v", view.Benchmark)
	}
	r := view.Benchmark.Result
	if r.Status != benchmark.StatusOK {
		t.Fatalf("real benchmark status = %s", r.Status)
	}
	if err := r.Validate(); err != nil {
		t.Fatalf("real benchmark result invalid: %v", err)
	}
	// The native benchmark may raise the sample count to reach its complexity
	// target; the typed result still carries exactly two samples per reported
	// measured sample, all verified.
	if !r.Info.Verified || r.Info.Samples == 0 || len(r.Samples) != int(r.Info.Samples)*2 {
		t.Fatalf("real benchmark info/samples = %+v / %d", r.Info, len(r.Samples))
	}
	h.waitText("Completed")
	h.waitText("LZMA · dictionary 256 KB")
	h.waitText("encode")
	h.waitText("decode")
	h.waitText("verified")
	h.click("Clear finished")
	h.waitFor("real benchmark cleared", func() bool { return len(h.tasks()) == 0 })
	h.assertUIOK()
}
