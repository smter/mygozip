package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/benchmark"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/task"
)

// benchmarkFakeEngine is the composition-root fake: it is both an
// archive.Engine and the minimal taskservice.BenchmarkRunner the app injects.
type benchmarkFakeEngine struct {
	fakeEngine
	supports bool
	run      func(ctx context.Context, plan enginehost.BenchmarkPlan, onProgress func(enginehost.Progress)) (benchmark.Result, error)
}

func (b *benchmarkFakeEngine) SupportsBenchmark() bool { return b.supports }

func (b *benchmarkFakeEngine) RunBenchmark(ctx context.Context, plan enginehost.BenchmarkPlan, onProgress func(enginehost.Progress)) (benchmark.Result, error) {
	if b.run != nil {
		return b.run(ctx, plan, onProgress)
	}
	return benchmark.Result{Status: benchmark.StatusFailed}, nil
}

func appBenchmarkRequest() benchmark.Request {
	return benchmark.Request{
		Method: "LZMA2", Level: -1, DictionaryBytes: 1 << 18, Threads: 1,
		Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 30,
	}
}

func appBenchmarkOKResult() benchmark.Result {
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
			Threads: 1, Samples: 1, RequestedIterations: 1, RatingModel: benchmark.RatingModel, Verified: true,
		},
		Samples: []benchmark.Sample{enc, dec},
	}
}

func benchmarkGates() archive.StageGates {
	return archive.StageGates{archive.GateRead: true, archive.GateBenchmark: true}
}

func TestBenchmarkSupportedFollowsGateAndLiveEngine(t *testing.T) {
	plat := &fakePlatform{}
	engine := &benchmarkFakeEngine{fakeEngine: fakeEngine{caps: readableZipCaps(t)}, supports: true}
	svc := newService(t, engine, plat, func(o *Options) { o.Gates = benchmarkGates() })
	if !svc.BenchmarkSupported() {
		t.Fatal("gate + supporting engine must report BenchmarkSupported")
	}
	// Gate closed: unsupported even though the engine advertises the feature.
	closedGate := newService(t, engine, plat, nil)
	if closedGate.BenchmarkSupported() {
		t.Fatal("gate-closed service reported BenchmarkSupported")
	}
	inv, err := closedGate.ResolveCommand(command.IDAppBenchmark, command.Context{})
	if err != nil {
		t.Fatalf("ResolveCommand: %v", err)
	}
	if inv.Availability.Available || inv.Availability.Reason != command.ReasonBenchmarkUnavailable {
		t.Fatalf("gate-closed benchmark availability = %+v, want benchmarkUnavailable", inv.Availability)
	}
	// Gate open, engine does not advertise the feature: engineUnavailable.
	noFeature := &benchmarkFakeEngine{fakeEngine: fakeEngine{caps: readableZipCaps(t)}, supports: false}
	noFeatureSvc := newService(t, noFeature, plat, func(o *Options) { o.Gates = benchmarkGates() })
	if noFeatureSvc.BenchmarkSupported() {
		t.Fatal("engine without the benchmark feature reported BenchmarkSupported")
	}
	inv, err = noFeatureSvc.ResolveCommand(command.IDAppBenchmark, command.Context{})
	if err != nil {
		t.Fatalf("ResolveCommand: %v", err)
	}
	if inv.Availability.Available || inv.Availability.Reason != command.ReasonEngineUnavailable {
		t.Fatalf("no-feature benchmark availability = %+v, want engineUnavailable", inv.Availability)
	}
	// Gate open, engine adapter that does not implement BenchmarkRunner (the
	// pre-benchmark fakeEngine): unsupported, never a lazy probe or fake run.
	plain := newService(t, &fakeEngine{caps: readableZipCaps(t)}, plat, func(o *Options) { o.Gates = benchmarkGates() })
	if plain.BenchmarkSupported() {
		t.Fatal("engine without a benchmark runner reported BenchmarkSupported")
	}
	if _, err := plain.SubmitBenchmark(enginehost.BenchmarkPlan{}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("SubmitBenchmark without runner error = %v, want ErrInvalidIntent", err)
	}
	// Gate open and feature advertised: the command resolves available.
	inv, err = svc.ResolveCommand(command.IDAppBenchmark, command.Context{})
	if err != nil {
		t.Fatalf("ResolveCommand: %v", err)
	}
	if !inv.Availability.Available {
		t.Fatalf("supported benchmark availability = %+v, want available", inv.Availability)
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if svc.BenchmarkSupported() {
		t.Fatal("closed service reported BenchmarkSupported")
	}
}

func TestPlanBenchmarkRAMAdmission(t *testing.T) {
	plat := &fakePlatform{}
	engine := &benchmarkFakeEngine{fakeEngine: fakeEngine{caps: readableZipCaps(t)}, supports: true}
	// Unknown RAM (0): Auto memory cap is refused, an explicit cap works.
	unknown := newService(t, engine, plat, func(o *Options) { o.Gates = benchmarkGates() })
	auto := appBenchmarkRequest()
	auto.MemoryCapBytes = 0
	if _, err := unknown.PlanBenchmark(auto); err == nil {
		t.Fatal("Auto memory cap with unknown RAM unexpectedly planned")
	} else {
		var ee *enginehost.Error
		if !errors.As(err, &ee) || ee.Code != enginehost.CodeOutOfMemory {
			t.Fatalf("Auto without RAM error = %v, want CodeOutOfMemory", err)
		}
	}
	explicit, err := unknown.PlanBenchmark(appBenchmarkRequest())
	if err != nil {
		t.Fatalf("explicit cap with unknown RAM: %v", err)
	}
	if explicit.MemoryCapBytes != 1<<30 || explicit.RAMBytes != 0 {
		t.Fatalf("explicit plan = cap %d ram %d", explicit.MemoryCapBytes, explicit.RAMBytes)
	}

	// Known RAM: Auto derives the 80% admission cap and the 15/16 reference.
	const ram = uint64(16) << 30
	known := newService(t, engine, plat, func(o *Options) {
		o.Gates = benchmarkGates()
		o.BenchmarkRAMBytes = ram
	})
	plan, err := known.PlanBenchmark(auto)
	if err != nil {
		t.Fatalf("Auto with known RAM: %v", err)
	}
	if plan.MemoryCapBytes != benchmark.AutoMemoryCap(ram) || plan.RAMBytes != ram {
		t.Fatalf("Auto plan cap = %d ram = %d, want %d/%d", plan.MemoryCapBytes, plan.RAMBytes, benchmark.AutoMemoryCap(ram), ram)
	}
	if plan.GUIReferenceMemoryLimitBytes != benchmark.GUIReferenceMemoryLimit(ram) {
		t.Fatalf("reference limit = %d", plan.GUIReferenceMemoryLimitBytes)
	}
	if plan.Method != "LZMA2" || plan.Threads != 1 || plan.DictionaryBytes != 1<<18 {
		t.Fatalf("plan = %+v", plan)
	}

	// A cap below the estimate is refused with the typed admission error.
	tiny := appBenchmarkRequest()
	tiny.MemoryCapBytes = 1 << 10
	if _, err := known.PlanBenchmark(tiny); err == nil {
		t.Fatal("tiny cap unexpectedly planned")
	} else {
		var ee *enginehost.Error
		if !errors.As(err, &ee) || ee.Code != enginehost.CodeOutOfMemory {
			t.Fatalf("tiny cap error = %v, want CodeOutOfMemory", err)
		}
	}
	// An unknown method is refused by the shared catalog, never guessed.
	unknownMethod := appBenchmarkRequest()
	unknownMethod.Method = "NO_SUCH_CODEC"
	if _, err := known.PlanBenchmark(unknownMethod); err == nil {
		t.Fatal("unknown method unexpectedly planned")
	}
	// Closed service refuses to plan.
	if err := known.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := known.PlanBenchmark(auto); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed PlanBenchmark error = %v, want ErrClosed", err)
	}
}

func TestSubmitBenchmarkQueuesAndCompletes(t *testing.T) {
	plat := &fakePlatform{}
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	engine := &benchmarkFakeEngine{
		fakeEngine: fakeEngine{caps: readableZipCaps(t)},
		supports:   true,
		run: func(ctx context.Context, plan enginehost.BenchmarkPlan, onProgress func(enginehost.Progress)) (benchmark.Result, error) {
			onProgress(enginehost.Progress{Phase: benchmark.PhaseEncode, Sample: 0, Completed: 2048, Total: 4096})
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
			return appBenchmarkOKResult(), nil
		},
	}
	svc := newService(t, engine, plat, func(o *Options) {
		o.Gates = benchmarkGates()
		o.BenchmarkRAMBytes = 16 << 30
	})
	plan, err := svc.PlanBenchmark(appBenchmarkRequest())
	if err != nil {
		t.Fatalf("PlanBenchmark: %v", err)
	}
	view, err := svc.SubmitBenchmark(plan)
	if err != nil {
		t.Fatalf("SubmitBenchmark: %v", err)
	}
	if view.CommandID != command.IDAppBenchmark {
		t.Fatalf("command = %s, want %s", view.CommandID, command.IDAppBenchmark)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("benchmark task did not start")
	}
	progress := awaitAppTask(t, svc, view.ID, func(v TaskView) bool {
		return v.Progress.Benchmark != nil && v.Progress.Benchmark.Completed == 2048
	})
	if progress.Progress.Total != -1 || progress.Progress.Done != 0 {
		t.Fatalf("benchmark progress invented Done/Total: %+v", progress.Progress)
	}
	close(release)
	terminal := awaitAppTerminal(t, svc, view.ID)
	if terminal.State != task.Completed {
		t.Fatalf("state = %s, want completed", terminal.State)
	}
	if terminal.Benchmark == nil || terminal.Benchmark.Error != nil {
		t.Fatalf("terminal benchmark = %+v", terminal.Benchmark)
	}
	if terminal.Benchmark.Method != "LZMA2" || terminal.Benchmark.Result.Status != benchmark.StatusOK {
		t.Fatalf("benchmark result = %+v", terminal.Benchmark)
	}
	if err := terminal.Benchmark.Result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}

	// A second submit is its own benchmark batch, never sharing the first.
	view2, err := svc.SubmitBenchmark(plan)
	if err != nil {
		t.Fatalf("second SubmitBenchmark: %v", err)
	}
	if view2.BatchID == view.BatchID {
		t.Fatalf("two benchmark submits shared batch %q", view.BatchID)
	}
	awaitAppTerminal(t, svc, view2.ID)

	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := svc.SubmitBenchmark(plan); !errors.Is(err, ErrClosed) {
		t.Fatalf("SubmitBenchmark after Close error = %v, want ErrClosed", err)
	}
}

func awaitAppTask(t *testing.T, svc *Service, id string, pred func(TaskView) bool) TaskView {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if view := findTask(svc, id); view != nil && pred(*view) {
			return *view
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s did not reach the expected state; view=%+v", id, findTask(svc, id))
		}
		time.Sleep(time.Millisecond)
	}
}

func TestBenchmarkMethodsComeFromSharedCatalog(t *testing.T) {
	engine := &benchmarkFakeEngine{fakeEngine: fakeEngine{caps: readableZipCaps(t)}, supports: true}
	svc := newService(t, engine, &fakePlatform{}, nil)
	methods := svc.BenchmarkMethods()
	if len(methods) == 0 {
		t.Fatal("BenchmarkMethods returned no codecs")
	}
	seenCodec := make(map[archive.Codec]bool)
	seenName := make(map[string]bool)
	for _, m := range methods {
		if m.Codec == archive.CodecStore {
			t.Fatal("BenchmarkMethods offered Store/Copy")
		}
		if m.Name == "" {
			t.Fatal("BenchmarkMethods returned an empty method name")
		}
		if seenCodec[m.Codec] || seenName[m.Name] {
			t.Fatalf("BenchmarkMethods returned duplicate method %q/%q", m.Name, m.Codec)
		}
		seenCodec[m.Codec] = true
		seenName[m.Name] = true
		for _, spec := range m.Parameters {
			if spec.Codec != m.Codec {
				t.Fatalf("method %s carries foreign parameter %+v", m.Name, spec)
			}
			if spec.Key == "d" {
				t.Fatalf("method %s exposed dictionary property d", m.Name)
			}
		}
	}
	lzma2, ok := seenName["LZMA2"]
	if !ok || !lzma2 {
		t.Fatal("BenchmarkMethods is missing LZMA2")
	}
	for _, m := range methods {
		if m.Name == "LZMA2" && len(m.Levels) == 0 {
			t.Fatal("LZMA2 has no catalog level options")
		}
	}
}

// TestRealWorkerBenchmarkEndToEnd proves the real chain: the pinned private
// worker advertises the benchmark feature, the app plans through
// enginehost.PlanBenchmark with the caller-supplied RAM, the task runs on the
// resident worker through the Engine forwarder and the task center view
// carries a verified typed result. It never fakes success.
func TestRealWorkerBenchmarkEndToEnd(t *testing.T) {
	engine := openRealEngine(t)
	plat := &fakePlatform{}
	svc := newService(t, engine, plat, func(o *Options) {
		o.Gates = benchmarkGates()
		o.BenchmarkRAMBytes = 16 << 30
	})
	if !svc.BenchmarkSupported() {
		t.Fatal("real worker did not advertise benchmark through the app")
	}
	inv, err := svc.ResolveCommand(command.IDAppBenchmark, command.Context{})
	if err != nil {
		t.Fatalf("ResolveCommand: %v", err)
	}
	if !inv.Availability.Available {
		t.Fatalf("benchmark availability = %+v, want available", inv.Availability)
	}
	plan, err := svc.PlanBenchmark(benchmark.Request{
		Method: "LZMA2", Level: -1, DictionaryBytes: 1 << 18, Threads: 1,
		Iterations: 1, WarmupSamples: 1, Samples: 1,
	})
	if err != nil {
		t.Fatalf("PlanBenchmark(Auto): %v", err)
	}
	if plan.MemoryCapBytes != benchmark.AutoMemoryCap(16<<30) {
		t.Fatalf("Auto cap = %d", plan.MemoryCapBytes)
	}
	view, err := svc.SubmitBenchmark(plan)
	if err != nil {
		t.Fatalf("SubmitBenchmark: %v", err)
	}
	terminal := awaitAppTerminal(t, svc, view.ID)
	if terminal.State != task.Completed {
		t.Fatalf("state = %s, want completed; view=%+v", terminal.State, terminal)
	}
	if terminal.Benchmark == nil || terminal.Benchmark.Error != nil {
		t.Fatalf("terminal benchmark = %+v", terminal.Benchmark)
	}
	if terminal.Benchmark.Method != "LZMA2" {
		t.Fatalf("method = %q, want LZMA2", terminal.Benchmark.Method)
	}
	r := terminal.Benchmark.Result
	if r.Status != benchmark.StatusOK {
		t.Fatalf("result status = %s, want ok", r.Status)
	}
	if err := r.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if !r.Info.Verified || len(r.Samples) != 2 {
		t.Fatalf("result info/samples = %+v / %d", r.Info, len(r.Samples))
	}
}
