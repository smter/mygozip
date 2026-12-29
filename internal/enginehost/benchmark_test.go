package enginehost

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/benchmark"
)

func benchmarkPlanRequest() benchmark.Request {
	return benchmark.Request{
		Method: "LZMA2", Level: -1, DictionaryBytes: 1 << 18, Threads: 1,
		Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 30,
	}
}

func wantErrorCode(t *testing.T, err error, want ErrorCode) *Error {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %s, got nil", want)
	}
	ee := errObject(t, err)
	if ee.Code != want {
		t.Fatalf("error code = %s, want %s (%v)", ee.Code, want, err)
	}
	return ee
}

func TestPlanBenchmarkCatalogMethodMapping(t *testing.T) {
	cases := []struct {
		method string
		codec  archive.Codec
	}{
		{"", archive.CodecLZMA},
		{"LZMA", archive.CodecLZMA},
		{"lzma2", archive.CodecLZMA2},
		{"LZMA2", archive.CodecLZMA2},
		{"PPMd", archive.CodecPPMd},
		{"PPMD", archive.CodecPPMd},
		{"BZip2", archive.CodecBZip2},
		{"Deflate", archive.CodecDeflate},
		{"Deflate64", archive.CodecDeflate64},
		{"ZSTD", archive.CodecZstd},
		{"BROTLI", archive.CodecBrotli},
		{"LZ4", archive.CodecLZ4},
		{"LZ5", archive.CodecLZ5},
		{"LIZARD", archive.CodecLizard},
		{"KANZI", archive.CodecKanzi},
	}
	for _, tc := range cases {
		req := benchmarkPlanRequest()
		req.Method = tc.method
		plan, err := PlanBenchmark(req, 8<<30)
		if err != nil {
			t.Fatalf("method %q: %v", tc.method, err)
		}
		if plan.Codec != tc.codec {
			t.Fatalf("method %q codec = %q, want %q", tc.method, plan.Codec, tc.codec)
		}
		if plan.Method != req.EffectiveMethod() {
			t.Fatalf("method %q plan.Method = %q", tc.method, plan.Method)
		}
		if plan.RatingModel != benchmark.RatingModel {
			t.Fatalf("rating model = %q", plan.RatingModel)
		}
	}
	for _, method := range []string{"NO_SUCH_CODEC", "Copy", "Store"} {
		req := benchmarkPlanRequest()
		req.Method = method
		_, err := PlanBenchmark(req, 8<<30)
		wantErrorCode(t, err, CodeUnsupported)
	}
}

func TestPlanBenchmarkCatalogParameterMapping(t *testing.T) {
	cases := []struct {
		name     string
		method   string
		prop     string
		value    string
		wantName string
		wantVal  string
		wantCode ErrorCode
	}{
		{"lzma fb", "LZMA", "fb", "64", "fb", "64", ""},
		{"lzma FB canonical", "LZMA", "FB", "64", "fb", "64", ""},
		{"lzma lc", "LZMA", "lc", "3", "lc", "3", ""},
		{"lzma mf", "LZMA", "mf", "bt4", "mf", "bt4", ""},
		{"lzma a", "LZMA", "a", "1", "a", "1", ""},
		{"lzma eos", "LZMA", "eos", "on", "eos", "on", ""},
		{"lzma pass unsupported", "LZMA", "pass", "2", "", "", CodeUnsupported},
		{"lzma fb below min", "LZMA", "fb", "2", "", "", CodeInvalidRequest},
		{"lzma fb non numeric", "LZMA", "fb", "abc", "", "", CodeInvalidRequest},
		{"lzma unknown key", "LZMA", "zz", "1", "", "", CodeUnsupported},
		{"format-level memuse", "LZMA", "memuse", "80%", "", "", CodeUnsupported},
		{"ppmd mem", "PPMd", "mem", "64m", "mem", "67108864b", ""},
		{"ppmd o", "PPMd", "o", "6", "o", "6", ""},
		{"bzip2 pass", "BZip2", "pass", "2", "pass", "2", ""},
		{"bzip2 d reserved", "BZip2", "d", "900000", "", "", CodeInvalidRequest},
		{"deflate fb", "Deflate", "fb", "128", "fb", "128", ""},
		{"deflate pass", "Deflate", "pass", "2", "pass", "2", ""},
		{"zstd b", "ZSTD", "b", "1m", "b", "1048576b", ""},
		{"lz4 no method params", "LZ4", "fb", "5", "", "", CodeUnsupported},
		{"kanzi no method params", "KANZI", "fb", "5", "", "", CodeUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := benchmark.Request{
				Method: tc.method, Level: -1, Threads: 1, Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 40,
				Properties: []benchmark.Property{{Name: tc.prop, Value: tc.value}},
			}
			plan, err := PlanBenchmark(req, 0)
			if tc.wantCode != "" {
				wantErrorCode(t, err, tc.wantCode)
				return
			}
			if err != nil {
				t.Fatalf("PlanBenchmark: %v", err)
			}
			if len(plan.Request.Properties) != 1 {
				t.Fatalf("properties = %+v", plan.Request.Properties)
			}
			if plan.Request.Properties[0].Name != tc.wantName || plan.Request.Properties[0].Value != tc.wantVal {
				t.Fatalf("property = %+v, want %s=%s", plan.Request.Properties[0], tc.wantName, tc.wantVal)
			}
		})
	}
}

func TestPlanBenchmarkDerivedSizing(t *testing.T) {
	req := benchmark.Request{Method: "LZMA", Level: -1, Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 40}
	plan, err := PlanBenchmark(req, 0)
	if err != nil {
		t.Fatalf("PlanBenchmark: %v", err)
	}
	wantDict := benchmark.LZMADictionaryDefault(-1)
	if plan.DictionaryBytes != wantDict || plan.InputBytes != wantDict+benchmark.InputAdditionalBytes {
		t.Fatalf("dictionary/input = %d/%d, want %d/%d", plan.DictionaryBytes, plan.InputBytes, wantDict, wantDict+benchmark.InputAdditionalBytes)
	}
	if plan.Threads != req.EffectiveThreads() {
		t.Fatalf("threads = %d, want %d", plan.Threads, req.EffectiveThreads())
	}
	// PPMd has no dictionary concept: the sizing basis is still the LZMA
	// default, but the reported dictionary is 0.
	ppmd := benchmark.Request{Method: "PPMd", Level: -1, Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 40}
	plan, err = PlanBenchmark(ppmd, 0)
	if err != nil {
		t.Fatalf("PlanBenchmark PPMd: %v", err)
	}
	if plan.DictionaryBytes != 0 || plan.InputBytes != wantDict+benchmark.InputAdditionalBytes {
		t.Fatalf("ppmd dictionary/input = %d/%d", plan.DictionaryBytes, plan.InputBytes)
	}
}

func TestPlanBenchmarkMemoryAdmission(t *testing.T) {
	req := benchmark.Request{Method: "LZMA2", Level: -1, DictionaryBytes: 1 << 18, Threads: 1, Iterations: 1, Samples: 1}
	estimate := req.MemoryEstimate()
	// The estimate plus the 1 MiB margin must fit the explicit cap exactly.
	req.MemoryCapBytes = estimate + benchmark.MemoryMarginBytes
	plan, err := PlanBenchmark(req, 0)
	if err != nil {
		t.Fatalf("exact fit rejected: %v", err)
	}
	if plan.MemoryEstimateBytes != estimate || plan.MemoryCapBytes != req.MemoryCapBytes {
		t.Fatalf("plan memory = %d/%d, want %d/%d", plan.MemoryEstimateBytes, plan.MemoryCapBytes, estimate, req.MemoryCapBytes)
	}
	// One byte short is refused.
	req.MemoryCapBytes = estimate + benchmark.MemoryMarginBytes - 1
	_, err = PlanBenchmark(req, 0)
	wantErrorCode(t, err, CodeOutOfMemory)
	// Auto needs the caller-supplied physical RAM.
	req.MemoryCapBytes = 0
	_, err = PlanBenchmark(req, 0)
	wantErrorCode(t, err, CodeOutOfMemory)
	// Auto is 80% of RAM; the 15/16 GUI reference is reported separately and
	// never used for admission.
	ram := uint64(16) << 30
	plan, err = PlanBenchmark(req, ram)
	if err != nil {
		t.Fatalf("auto plan: %v", err)
	}
	if plan.MemoryCapBytes != benchmark.AutoMemoryCap(ram) {
		t.Fatalf("auto cap = %d, want %d", plan.MemoryCapBytes, benchmark.AutoMemoryCap(ram))
	}
	if plan.GUIReferenceMemoryLimitBytes != benchmark.GUIReferenceMemoryLimit(ram) {
		t.Fatalf("GUI reference = %d, want %d", plan.GUIReferenceMemoryLimitBytes, benchmark.GUIReferenceMemoryLimit(ram))
	}
	if plan.MemoryCapBytes == plan.GUIReferenceMemoryLimitBytes {
		t.Fatalf("Auto cap and 15/16 reference must be separate values")
	}
	if plan.RAMBytes != ram {
		t.Fatalf("RAMBytes = %d, want %d", plan.RAMBytes, ram)
	}
}

func TestPlanBenchmarkDeepCopiesRequest(t *testing.T) {
	req := benchmark.Request{
		Method: "LZMA", Level: -1, Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 40,
		Properties: []benchmark.Property{{Name: "fb", Value: "64"}},
	}
	plan, err := PlanBenchmark(req, 0)
	if err != nil {
		t.Fatalf("PlanBenchmark: %v", err)
	}
	req.Properties[0].Value = "9"
	req.Properties = append(req.Properties, benchmark.Property{Name: "lc", Value: "1"})
	if len(plan.Request.Properties) != 1 || plan.Request.Properties[0].Name != "fb" || plan.Request.Properties[0].Value != "64" {
		t.Fatalf("plan properties changed with the caller slice: %+v", plan.Request.Properties)
	}
}

func validHostBenchmarkResult(samples uint32) benchmark.Result {
	res := benchmark.Result{
		Status: benchmark.StatusOK,
		Info: benchmark.Info{
			DictionaryBytes: 1 << 18,
			InputBytes:      (1 << 18) + (1 << 16),
			PackedBytes:     1024,
			Samples:         samples,
			Verified:        true,
			RatingModel:     benchmark.RatingModel,
		},
	}
	for i := uint32(0); i < samples; i++ {
		for _, phase := range []benchmark.Phase{benchmark.PhaseEncode, benchmark.PhaseDecode} {
			res.Samples = append(res.Samples, benchmark.Sample{
				Phase: phase, Sample: i, Iterations: 1, UnpackBytes: 1024, PackedBytes: 512,
				WallTicks: 1000, WallFreq: 1000000, CPUTicks: 500, CPUFreq: 1000000,
				Usage16: 32768, SpeedBytesPerSec: 1024, Rating: 1000000, RatingPerUsage: 2000000,
				MIPS: 1, Valid: true, CPUValid: true,
			})
		}
	}
	return res
}

func TestBenchmarkFrameStrictness(t *testing.T) {
	validProgress := map[string]any{"type": "benchmarkProgress", "id": 3, "phase": "encode", "sample": 0, "completed": 10, "total": 20}
	raw, err := json.Marshal(validProgress)
	if err != nil {
		t.Fatal(err)
	}
	fr, derr := decodeFrame(raw)
	if derr != nil || fr.kind != frameBenchmarkProgress || fr.benchProg == nil {
		t.Fatalf("valid benchmark progress: fr=%+v err=%v", fr, derr)
	}
	if *fr.benchProg.Phase != "encode" || *fr.benchProg.Sample != 0 || *fr.benchProg.Completed != 10 || *fr.benchProg.Total != 20 {
		t.Fatalf("benchmark progress = %+v", fr.benchProg)
	}

	validDone := map[string]any{"type": "done", "id": 4, "status": "ok", "benchmark": validHostBenchmarkResult(1)}
	raw, err = json.Marshal(validDone)
	if err != nil {
		t.Fatal(err)
	}
	fr, derr = decodeFrame(raw)
	if derr != nil || fr.kind != frameDone || fr.done.Benchmark == nil || fr.done.Benchmark.Status != benchmark.StatusOK {
		t.Fatalf("valid benchmark done: fr=%+v err=%v", fr, derr)
	}

	invalid := []struct {
		name string
		body map[string]any
	}{
		{"progress unknown field", map[string]any{"type": "benchmarkProgress", "id": 3, "phase": "encode", "sample": 0, "completed": 10, "total": 20, "path": "/tmp/x"}},
		{"progress missing phase", map[string]any{"type": "benchmarkProgress", "id": 3, "sample": 0, "completed": 10, "total": 20}},
		{"progress invalid phase", map[string]any{"type": "benchmarkProgress", "id": 3, "phase": "bogus", "sample": 0, "completed": 10, "total": 20}},
		{"progress missing completed", map[string]any{"type": "benchmarkProgress", "id": 3, "phase": "encode", "sample": 0, "total": 20}},
		{"progress string sample", map[string]any{"type": "benchmarkProgress", "id": 3, "phase": "encode", "sample": "0", "completed": 10, "total": 20}},
		{"done unknown nested benchmark field", map[string]any{"type": "done", "id": 4, "status": "ok", "benchmark": map[string]any{"status": "ok", "extra": 1}}},
		{"done wrong benchmark type", map[string]any{"type": "done", "id": 4, "status": "ok", "benchmark": 7}},
		{"done benchmark bad status type", map[string]any{"type": "done", "id": 4, "status": "ok", "benchmark": map[string]any{"status": 7}}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatal(err)
			}
			if _, derr := decodeFrame(body); derr == nil || derr.Code != CodeEngineProtocol {
				t.Fatalf("decodeFrame(%s) = %v, want protocol error", body, derr)
			}
		})
	}
}

func TestBenchmarkStatusAndErrorMapping(t *testing.T) {
	cases := []struct {
		status benchmark.Status
		raw    RawStatus
		code   ErrorCode
	}{
		{benchmark.StatusOK, RawOK, ""},
		{benchmark.StatusCancelled, RawCancelled, CodeCancelled},
		{benchmark.StatusUnsupported, RawUnsupported, CodeUnsupported},
		{benchmark.StatusOutOfMemory, RawOutOfMemory, CodeOutOfMemory},
		{benchmark.StatusInvalidArgument, RawFailed, CodeInvalidRequest},
		{benchmark.StatusFailed, RawFailed, CodeBenchmarkFailed},
	}
	for _, tc := range cases {
		if got := benchmarkDoneStatus(tc.status); got != tc.raw {
			t.Fatalf("done status for %s = %s, want %s", tc.status, got, tc.raw)
		}
		err := benchmarkResultError(tc.status, "worker detail", "benchmark")
		if tc.code == "" {
			if err != nil {
				t.Fatalf("status %s error = %v, want nil", tc.status, err)
			}
			continue
		}
		if err == nil || err.Code != tc.code {
			t.Fatalf("status %s error = %+v, want %s", tc.status, err, tc.code)
		}
		if err.Stage != "benchmark" || err.Message == "" {
			t.Fatalf("status %s error = %+v", tc.status, err)
		}
	}
	if got := benchmarkDoneStatus(benchmark.Status("weird")); got != "" {
		t.Fatalf("unknown status done mapping = %q", got)
	}
	if err := benchmarkResultError(benchmark.Status("weird"), "", "benchmark"); err == nil || err.Code != CodeEngineProtocol {
		t.Fatalf("unknown status error = %+v", err)
	}
}

func TestRunBenchmarkFeatureGate(t *testing.T) {
	f := newFakeSetup(t, "serve")
	c := f.start(t)
	ctx := shortCtx(t)
	if c.SupportsBenchmark() {
		t.Fatalf("benchmark reported before the handshake")
	}
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	if c.SupportsBenchmark() {
		t.Fatalf("worker without the feature advertised benchmark")
	}
	plan, err := PlanBenchmark(benchmarkPlanRequest(), 0)
	if err != nil {
		t.Fatalf("PlanBenchmark: %v", err)
	}
	_, err = c.RunBenchmark(ctx, plan, nil)
	wantErrorCode(t, err, CodeUnsupported)
}

func TestRunBenchmarkSendsOnlyWhenAdvertised(t *testing.T) {
	f := newFakeSetup(t, "serve")
	m := cloneMap(t, f.ackManifest)
	m["protocolFeatures"] = []any{benchmarkFeature}
	f.ackManifest = m
	c := f.start(t)
	ctx := shortCtx(t)
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	if !c.SupportsBenchmark() {
		t.Fatalf("worker did not advertise benchmark")
	}
	plan, err := PlanBenchmark(benchmarkPlanRequest(), 0)
	if err != nil {
		t.Fatalf("PlanBenchmark: %v", err)
	}
	// The fake serve worker only answers capabilities/inspect/test, so a
	// benchmark request reaches it and is rejected as an unknown request.
	_, err = c.RunBenchmark(ctx, plan, nil)
	wantErrorCode(t, err, CodeInvalidRequest)
}

func TestRunBenchmarkMalformedResponses(t *testing.T) {
	cases := []struct {
		name    string
		variant string
	}{
		{"missing result", ""},
		{"wrong request id", "wrong-id"},
		{"unknown done field", "unknown-field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeSetup(t, "malformed")
			f.scenario.Variant = tc.variant
			m := cloneMap(t, f.ackManifest)
			m["protocolFeatures"] = []any{benchmarkFeature}
			f.ackManifest = m
			c := f.start(t)
			ctx := shortCtx(t)
			if _, err := c.Hello(ctx); err != nil {
				t.Fatalf("handshake: %v", err)
			}
			plan, err := PlanBenchmark(benchmarkPlanRequest(), 0)
			if err != nil {
				t.Fatalf("PlanBenchmark: %v", err)
			}
			_, err = c.RunBenchmark(ctx, plan, nil)
			wantErrorCode(t, err, CodeEngineProtocol)
		})
	}
}

func TestRunBenchmarkCancelKillsAfterGrace(t *testing.T) {
	f := newFakeSetup(t, "hang")
	m := cloneMap(t, f.ackManifest)
	m["protocolFeatures"] = []any{benchmarkFeature}
	f.ackManifest = m
	c := f.start(t)
	c.cancelGrace = 100 * time.Millisecond
	ctx := shortCtx(t)
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	plan, err := PlanBenchmark(benchmarkPlanRequest(), 0)
	if err != nil {
		t.Fatalf("PlanBenchmark: %v", err)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err = c.RunBenchmark(cancelCtx, plan, nil)
	ee := wantErrorCode(t, err, CodeCancelled)
	if !ee.Killed {
		t.Fatalf("cancel error = %+v, want Killed", ee)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("cancel grace kill took %v", elapsed)
	}
}

func TestRunBenchmarkCrashIsolation(t *testing.T) {
	f := newFakeSetup(t, "exit-on-request")
	f.scenario.ExitCode = 3
	f.scenario.Stderr = "boom"
	m := cloneMap(t, f.ackManifest)
	m["protocolFeatures"] = []any{benchmarkFeature}
	f.ackManifest = m
	c := f.start(t)
	ctx := shortCtx(t)
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	plan, err := PlanBenchmark(benchmarkPlanRequest(), 0)
	if err != nil {
		t.Fatalf("PlanBenchmark: %v", err)
	}
	_, err = c.RunBenchmark(ctx, plan, nil)
	wantErrorCode(t, err, CodeEngineCrashed)
	// The crashed worker stays dead; the client is not silently reusable.
	_, err = c.RunBenchmark(ctx, plan, nil)
	wantErrorCode(t, err, CodeEngineCrashed)
}

// TestRunBenchmarkRealWorker drives the real cgo worker over protocol 1:
// feature advertisement, a typed validated result, progress, memory refusal,
// cancellation with no partial samples, worker reuse after cancel and crash
// isolation.
func TestRunBenchmarkRealWorker(t *testing.T) {
	bin, moduleDir := realWorkerPaths(t)
	c, err := Start(bin, moduleDir)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ctx := shortCtx(t)
	if _, err := c.Hello(ctx); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	if !c.SupportsBenchmark() {
		t.Fatalf("real worker did not advertise benchmark")
	}
	plan, err := PlanBenchmark(benchmarkPlanRequest(), 0)
	if err != nil {
		t.Fatalf("PlanBenchmark: %v", err)
	}
	progressSeen := 0
	res, err := c.RunBenchmark(ctx, plan, func(p Progress) {
		if p.Phase != "" && p.Total > 0 {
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
	if res.Info.RatingModel != benchmark.RatingModel || res.Info.LargePagesAvailable {
		t.Fatalf("info = %+v", res.Info)
	}
	if res.Info.MemoryEstimateBytes != plan.MemoryEstimateBytes {
		t.Fatalf("worker estimate %d != host plan %d", res.Info.MemoryEstimateBytes, plan.MemoryEstimateBytes)
	}
	if progressSeen == 0 {
		t.Fatalf("no benchmark progress was delivered")
	}

	// A catalog-normalized method property reaches the real codec and the run
	// still returns a verified typed result.
	propPlan, err := PlanBenchmark(benchmark.Request{
		Method: "LZMA", Level: -1, DictionaryBytes: 1 << 18, Threads: 1, Iterations: 1, Samples: 1,
		MemoryCapBytes: 1 << 30, Properties: []benchmark.Property{{Name: "fb", Value: "64"}},
	}, 0)
	if err != nil {
		t.Fatalf("PlanBenchmark property: %v", err)
	}
	if propPlan.Request.Properties[0].Name != "fb" || propPlan.Request.Properties[0].Value != "64" {
		t.Fatalf("normalized properties = %+v", propPlan.Request.Properties)
	}
	res, err = c.RunBenchmark(ctx, propPlan, nil)
	if err != nil || res.Status != benchmark.StatusOK || len(res.Samples) != 2 || !res.Info.Verified {
		t.Fatalf("property run: res=%+v err=%v", res, err)
	}
	if err := res.Validate(); err != nil {
		t.Fatalf("property result invalid: %v", err)
	}
	if res.Info.Samples != 1 || res.Info.RequestedIterations != 1 {
		t.Fatalf("property run info = %+v", res.Info)
	}
	if res.Samples[0].Phase != benchmark.PhaseEncode || res.Samples[1].Phase != benchmark.PhaseDecode {
		t.Fatalf("property run samples = %+v", res.Samples)
	}
	if res.Info.RatingModel != benchmark.RatingModel {
		t.Fatalf("rating model = %q", res.Info.RatingModel)
	}
	if res.Samples[0].MIPS != benchmark.MIPS(res.Samples[0].Rating) || res.Samples[1].MIPS != benchmark.MIPS(res.Samples[1].Rating) {
		t.Fatalf("MIPS does not match the upstream rounding")
	}
	if res.Samples[0].Valid && res.Samples[0].Iterations == 0 {
		t.Fatalf("valid sample reports zero iterations")
	}
	if res.Samples[0].CPUValid && res.Samples[0].Usage16 == 0 {
		t.Fatalf("cpuValid sample reports zero usage")
	}
	if res.Info.DictionaryBytes != 1<<18 || !res.Info.DictionaryExplicit {
		t.Fatalf("dictionary info = %+v", res.Info)
	}

	// Memory admission is enforced by the host plan before any request is sent:
	// a cap below estimate + 1 MiB is refused with no worker result.
	refused := plan
	refused.Request.MemoryCapBytes = 1
	res, err = c.RunBenchmark(ctx, refused, nil)
	wantErrorCode(t, err, CodeOutOfMemory)
	if res.Status != "" || len(res.Samples) != 0 {
		t.Fatalf("memory refusal returned a partial result: %+v", res)
	}

	// Cancel a larger run after its first progress observation: the worker
	// aborts with no partial samples and stays usable.
	bigReq := benchmark.Request{Method: "LZMA2", Level: -1, DictionaryBytes: 1 << 20, Threads: 1, Iterations: 8, Samples: 4, MemoryCapBytes: 1 << 29}
	bigPlan, err := PlanBenchmark(bigReq, 0)
	if err != nil {
		t.Fatalf("PlanBenchmark big: %v", err)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cancelled := false
	res, err = c.RunBenchmark(cancelCtx, bigPlan, func(p Progress) {
		if !cancelled && p.Phase != "" {
			cancelled = true
			cancel()
		}
	})
	wantErrorCode(t, err, CodeCancelled)
	// A context cancellation is reported through the roundTrip cancel path:
	// the typed result is withheld and no partial samples escape.
	if res.Status != "" || len(res.Samples) != 0 {
		t.Fatalf("cancelled run returned a result: %+v", res)
	}
	if !cancelled {
		t.Fatalf("the larger benchmark finished before progress allowed cancel")
	}
	res, err = c.RunBenchmark(ctx, plan, nil)
	if err != nil || res.Status != benchmark.StatusOK {
		t.Fatalf("post-cancel run: res=%+v err=%v", res, err)
	}

	// Crash isolation: kill the worker while it is benchmarking.
	killed := false
	_, err = c.RunBenchmark(ctx, bigPlan, func(p Progress) {
		if !killed && p.Phase != "" {
			killed = true
			c.kill()
		}
	})
	wantErrorCode(t, err, CodeEngineCrashed)
	if !killed {
		t.Fatalf("the crash run finished before the worker could be killed")
	}
}
