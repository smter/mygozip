package enginehost

import (
	"testing"

	"mygozip/internal/benchmark"
)

func benchmarkEnginePlan(t *testing.T) BenchmarkPlan {
	t.Helper()
	plan, err := PlanBenchmark(benchmark.Request{
		Method: "LZMA2", Level: -1, DictionaryBytes: 1 << 18, Threads: 1,
		Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 30,
	}, 0)
	if err != nil {
		t.Fatalf("PlanBenchmark: %v", err)
	}
	return plan
}

// A worker that did not advertise the benchmark feature is never sent a
// benchmark request: the Engine forwarder reports no support and RunBenchmark
// fails closed with Unsupported.
func TestEngineBenchmarkFailsClosedWithoutFeature(t *testing.T) {
	f := newFakeSetup(t, "serve")
	e := canonicalOpenFakeEngine(t, f)
	if e.SupportsBenchmark() {
		t.Fatalf("worker without the benchmark feature advertised support")
	}
	_, err := e.RunBenchmark(shortCtx(t), benchmarkEnginePlan(t), nil)
	wantErrorCode(t, err, CodeUnsupported)
}

// With the feature advertised, the Engine forwarder sends the benchmark
// request through the resident client. The fake serve worker does not answer
// benchmark requests, so the forwarded request comes back as invalidRequest.
func TestEngineBenchmarkForwardsToWorker(t *testing.T) {
	f := newFakeSetup(t, "serve")
	m := cloneMap(t, f.ackManifest)
	m["protocolFeatures"] = []any{benchmarkFeature}
	f.ackManifest = m
	e := canonicalOpenFakeEngine(t, f)
	if !e.SupportsBenchmark() {
		t.Fatalf("worker with the benchmark feature did not advertise support")
	}
	_, err := e.RunBenchmark(shortCtx(t), benchmarkEnginePlan(t), nil)
	wantErrorCode(t, err, CodeInvalidRequest)
}

func TestEngineBenchmarkClosedAndSFXFailsClosed(t *testing.T) {
	f := newFakeSetup(t, "serve")
	m := cloneMap(t, f.ackManifest)
	m["protocolFeatures"] = []any{benchmarkFeature}
	f.ackManifest = m
	e := canonicalOpenFakeEngine(t, f)
	if err := e.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if e.SupportsBenchmark() {
		t.Fatalf("closed engine reported benchmark support")
	}
	_, err := e.RunBenchmark(shortCtx(t), benchmarkEnginePlan(t), nil)
	wantErrorCode(t, err, CodeClosed)

	sfx := &Engine{mode: engineModeSFX}
	if sfx.SupportsBenchmark() {
		t.Fatalf("SFX reader engine reported benchmark support")
	}
	_, err = sfx.RunBenchmark(shortCtx(t), benchmarkEnginePlan(t), nil)
	wantErrorCode(t, err, CodeUnsupported)

	var nilEngine *Engine
	if nilEngine.SupportsBenchmark() {
		t.Fatalf("nil engine reported benchmark support")
	}
	_, err = nilEngine.RunBenchmark(shortCtx(t), benchmarkEnginePlan(t), nil)
	wantErrorCode(t, err, CodeEngineUnavailable)
}

// The real worker forwarder: SupportsBenchmark comes from the verified
// handshake and RunBenchmark returns the same typed result as the Client API.
func TestEngineBenchmarkRealWorker(t *testing.T) {
	bin, moduleDir := realWorkerPaths(t)
	e, err := OpenEngine(shortCtx(t), EngineOptions{WorkerPath: bin, ModuleDir: moduleDir})
	if err != nil {
		t.Fatalf("OpenEngine: %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })
	if !e.SupportsBenchmark() {
		t.Fatalf("real worker did not advertise benchmark")
	}
	progressSeen := 0
	res, err := e.RunBenchmark(shortCtx(t), benchmarkEnginePlan(t), func(p Progress) {
		if p.Phase != "" {
			progressSeen++
		}
	})
	if err != nil {
		t.Fatalf("RunBenchmark: %v", err)
	}
	if res.Status != benchmark.StatusOK || !res.Info.Verified || len(res.Samples) != 2 {
		t.Fatalf("result = %+v", res)
	}
	if err := res.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if progressSeen == 0 {
		t.Fatalf("no benchmark progress was delivered")
	}
}
