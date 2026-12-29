package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"mygozip/internal/benchmark"
)

// benchmarkWireFrame is the test view of every frame a benchmark request may
// produce.
type benchmarkWireFrame struct {
	Type      string            `json:"type"`
	ID        uint64            `json:"id"`
	Status    string            `json:"status"`
	Message   string            `json:"message"`
	Code      string            `json:"code"`
	Phase     string            `json:"phase"`
	Sample    uint32            `json:"sample"`
	Completed uint64            `json:"completed"`
	Total     uint64            `json:"total"`
	Benchmark *benchmark.Result `json:"benchmark"`
}

func decodeBenchmarkFrames(t *testing.T, buf *bytes.Buffer) []benchmarkWireFrame {
	t.Helper()
	var frames []benchmarkWireFrame
	for {
		payload, err := ReadFrame(buf, maxFrameBytes)
		if err != nil {
			break
		}
		var f benchmarkWireFrame
		if err := json.Unmarshal(payload, &f); err != nil {
			t.Fatalf("worker frame is not JSON: %v: %q", err, payload)
		}
		frames = append(frames, f)
	}
	return frames
}

func validBenchmarkResult(samples uint32) benchmark.Result {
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
				Phase:            phase,
				Sample:           i,
				Iterations:       1,
				UnpackBytes:      1024,
				PackedBytes:      512,
				WallTicks:        1000,
				WallFreq:         1000000,
				CPUTicks:         500,
				CPUFreq:          1000000,
				Usage16:          32768,
				SpeedBytesPerSec: 1024,
				Rating:           1000000,
				RatingPerUsage:   2000000,
				MIPS:             1,
				Valid:            true,
				CPUValid:         true,
			})
		}
	}
	return res
}

type benchmarkProgressStep struct {
	phase       benchmark.Phase
	sample      uint32
	done, total uint64
}

type benchmarkFakeBackend struct {
	nativeBackend
	request  *benchmark.Request
	result   benchmark.Result
	progress []benchmarkProgressStep
}

// benchmarkNoBackend implements the base backend seam but no benchmarker; it
// stands for a platform without a real benchmark implementation.
type benchmarkNoBackend struct{ nativeBackend }

func (f *benchmarkFakeBackend) benchmark(req benchmark.Request, bridge benchmarkBridge) benchmark.Result {
	f.request = &req
	for _, step := range f.progress {
		if !bridge.Progress(step.phase, step.sample, step.done, step.total) {
			return benchmark.Result{Status: benchmark.StatusCancelled, Message: "benchmark was cancelled"}
		}
	}
	return f.result
}

func runBenchmarkHandler(t *testing.T, backend nativeBackend, msg *benchmarkMsg) []benchmarkWireFrame {
	t.Helper()
	base := platformBackend
	platformBackend = backend
	defer func() { platformBackend = base }()
	var buf bytes.Buffer
	srv := newServer(&frameWriter{w: &buf}, bufio.NewReader(bytes.NewReader(nil)), Capabilities{})
	srv.handle(request{msg: msg})
	return decodeBenchmarkFrames(t, &buf)
}

func TestDecodeInboundBenchmarkStrictness(t *testing.T) {
	valid := []string{
		`{"type":"benchmark","id":7,"method":"LZMA2","level":-1,"dictionaryBytes":262144,"threads":1,"iterations":1,"warmupSamples":0,"samples":1,"memoryCapBytes":1048576,"properties":[{"name":"fb","value":"64"}]}`,
		`{"type":"benchmark","id":8,"iterations":1,"samples":1}`,
	}
	for _, body := range valid {
		msg, perr := decodeInbound([]byte(body))
		if perr != nil {
			t.Fatalf("decode %s: %v", body, perr)
		}
		if _, ok := msg.(*benchmarkMsg); !ok {
			t.Fatalf("decode %s: got %T, want *benchmarkMsg", body, msg)
		}
	}
	invalid := []struct {
		name string
		body string
		code string
	}{
		{"path field", `{"type":"benchmark","id":1,"iterations":1,"samples":1,"path":"/tmp/x"}`, "unknownField"},
		{"password field", `{"type":"benchmark","id":1,"iterations":1,"samples":1,"password":"s3cr3t-marker-42"}`, "unknownField"},
		{"file field", `{"type":"benchmark","id":1,"iterations":1,"samples":1,"file":"/etc/passwd"}`, "unknownField"},
		{"nested property field", `{"type":"benchmark","id":1,"iterations":1,"samples":1,"properties":[{"name":"fb","value":"64","extra":1}]}`, "badField"},
		{"missing id", `{"type":"benchmark","iterations":1,"samples":1}`, "badField"},
		{"string id", `{"type":"benchmark","id":"1","iterations":1,"samples":1}`, "badField"},
		{"string level", `{"type":"benchmark","id":1,"level":"-1","iterations":1,"samples":1}`, "badField"},
		{"trailing data", `{"type":"benchmark","id":1,"iterations":1,"samples":1}{}`, "badFrame"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, perr := decodeInbound([]byte(tc.body))
			if perr == nil {
				t.Fatalf("decode accepted %s", tc.body)
			}
			if perr.Code != tc.code {
				t.Fatalf("code = %q, want %q (%s)", perr.Code, tc.code, perr.Message)
			}
			if strings.Contains(perr.Message, "s3cr3t-marker-42") {
				t.Fatalf("error echoed the rejected credential: %q", perr.Message)
			}
		})
	}
}

func TestBenchmarkHandlerSuccessMapping(t *testing.T) {
	backend := &benchmarkFakeBackend{
		result: validBenchmarkResult(1),
		progress: []benchmarkProgressStep{
			{phase: benchmark.PhaseWarmupEncode, sample: 0, done: 10, total: 0},
			{phase: benchmark.PhaseEncode, sample: 0, done: 1024, total: 2048},
		},
	}
	msg := &benchmarkMsg{Type: "benchmark", ID: 9, Request: benchmark.Request{
		Method: "LZMA2", Level: -1, DictionaryBytes: 1 << 18, Threads: 1,
		Iterations: 1, WarmupSamples: 0, Samples: 1, MemoryCapBytes: 1 << 30,
		Properties: []benchmark.Property{{Name: "fb", Value: "64"}},
	}}
	frames := runBenchmarkHandler(t, backend, msg)
	if backend.request == nil || backend.request.Method != "LZMA2" || backend.request.DictionaryBytes != 1<<18 {
		t.Fatalf("backend request = %+v", backend.request)
	}
	if backend.request.Properties[0].Name != "fb" || backend.request.Properties[0].Value != "64" {
		t.Fatalf("backend properties = %+v", backend.request.Properties)
	}
	if len(frames) != 3 {
		t.Fatalf("frames = %d, want 2 progress + 1 done: %+v", len(frames), frames)
	}
	if frames[0].Type != "benchmarkProgress" || frames[0].ID != 9 || frames[0].Phase != "warmupEncode" || frames[0].Completed != 10 {
		t.Fatalf("progress[0] = %+v", frames[0])
	}
	if frames[1].Type != "benchmarkProgress" || frames[1].Phase != "encode" || frames[1].Sample != 0 || frames[1].Total != 2048 {
		t.Fatalf("progress[1] = %+v", frames[1])
	}
	done := frames[2]
	if done.Type != "done" || done.ID != 9 || done.Status != "ok" || done.Benchmark == nil {
		t.Fatalf("done = %+v", done)
	}
	if done.Benchmark.Status != benchmark.StatusOK || len(done.Benchmark.Samples) != 2 || !done.Benchmark.Info.Verified {
		t.Fatalf("benchmark result = %+v", done.Benchmark)
	}
}

func TestBenchmarkHandlerRejectsUnsupportedBackend(t *testing.T) {
	msg := &benchmarkMsg{Type: "benchmark", ID: 3, Request: benchmark.Request{Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 30}}
	frames := runBenchmarkHandler(t, benchmarkNoBackend{}, msg)
	if len(frames) != 1 || frames[0].Type != "error" || frames[0].Code != "unsupported" {
		t.Fatalf("frames = %+v", frames)
	}
}

func TestBenchmarkHandlerRejectsInvalidRequests(t *testing.T) {
	backend := &benchmarkFakeBackend{result: validBenchmarkResult(1)}
	cases := []struct {
		name string
		req  benchmark.Request
		want string
	}{
		{"zero iterations", benchmark.Request{Samples: 1, MemoryCapBytes: 1 << 30}, "invalidRequest"},
		{"samples too large", benchmark.Request{Iterations: 1, Samples: benchmark.MaxSamples + 1, MemoryCapBytes: 1 << 30}, "invalidRequest"},
		{"threads too large", benchmark.Request{Iterations: 1, Samples: 1, Threads: benchmark.MaxThreads + 1, MemoryCapBytes: 1 << 30}, "invalidRequest"},
		{"level out of range", benchmark.Request{Iterations: 1, Samples: 1, Level: benchmark.MaxLevel + 1, MemoryCapBytes: 1 << 30}, "invalidRequest"},
		{"bad method name", benchmark.Request{Method: "bad method!", Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 30}, "invalidRequest"},
		{"too many properties", benchmark.Request{Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 30, Properties: make([]benchmark.Property, benchmark.MaxProperties+1)}, "invalidRequest"},
		{"reserved property", benchmark.Request{Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 30, Properties: []benchmark.Property{{Name: "mt", Value: "2"}}}, "invalidRequest"},
		{"credential property", benchmark.Request{Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 30, Properties: []benchmark.Property{{Name: "password", Value: "s3cr3t-marker-42"}}}, "invalidRequest"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			backend.request = nil
			msg := &benchmarkMsg{Type: "benchmark", ID: 4, Request: tc.req}
			frames := runBenchmarkHandler(t, backend, msg)
			if len(frames) != 1 || frames[0].Type != "error" || frames[0].Code != tc.want {
				t.Fatalf("frames = %+v", frames)
			}
			if strings.Contains(frames[0].Message, "s3cr3t-marker-42") {
				t.Fatalf("error echoed the credential: %q", frames[0].Message)
			}
			if backend.request != nil {
				t.Fatalf("invalid request reached the backend")
			}
		})
	}
}

func TestBenchmarkHandlerCancelBeforeStart(t *testing.T) {
	backend := &benchmarkFakeBackend{result: validBenchmarkResult(1)}
	base := platformBackend
	platformBackend = backend
	defer func() { platformBackend = base }()
	var buf bytes.Buffer
	srv := newServer(&frameWriter{w: &buf}, bufio.NewReader(bytes.NewReader(nil)), Capabilities{})
	se := newSession(srv, 7)
	se.cancel()
	srv.handleBenchmark(se, &benchmarkMsg{Type: "benchmark", ID: 7, Request: benchmark.Request{Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 30}})
	frames := decodeBenchmarkFrames(t, &buf)
	if len(frames) != 1 || frames[0].Type != "done" || frames[0].Status != "cancelled" || frames[0].Benchmark == nil {
		t.Fatalf("frames = %+v", frames)
	}
	if frames[0].Benchmark.Status != benchmark.StatusCancelled || len(frames[0].Benchmark.Samples) != 0 {
		t.Fatalf("cancelled result = %+v", frames[0].Benchmark)
	}
	if backend.request != nil {
		t.Fatalf("cancelled request reached the backend")
	}
}

func TestBenchmarkHandlerMapsCancelledAndInvalidResults(t *testing.T) {
	base := platformBackend
	defer func() { platformBackend = base }()
	var buf bytes.Buffer
	// A backend that reports cancellation produces a consistent cancelled
	// terminal with no samples.
	srv := newServer(&frameWriter{w: &buf}, bufio.NewReader(bytes.NewReader(nil)), Capabilities{})
	platformBackend = benchmarkCancelBackend{}
	srv.handle(request{msg: &benchmarkMsg{Type: "benchmark", ID: 5, Request: benchmark.Request{Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 30}}})
	frames := decodeBenchmarkFrames(t, &buf)
	if len(frames) != 2 || frames[0].Type != "benchmarkProgress" || frames[1].Status != "cancelled" || frames[1].Benchmark == nil || frames[1].Benchmark.Status != benchmark.StatusCancelled || len(frames[1].Benchmark.Samples) != 0 {
		t.Fatalf("cancelled frames = %+v", frames)
	}
	// A backend that claims success without samples is rejected by the shared
	// result contract instead of being forwarded as a fake success.
	buf.Reset()
	platformBackend = &benchmarkFakeBackend{result: benchmark.Result{Status: benchmark.StatusOK}}
	srv2 := newServer(&frameWriter{w: &buf}, bufio.NewReader(bytes.NewReader(nil)), Capabilities{})
	srv2.handle(request{msg: &benchmarkMsg{Type: "benchmark", ID: 6, Request: benchmark.Request{Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 30}}})
	frames = decodeBenchmarkFrames(t, &buf)
	if len(frames) != 1 || frames[0].Status != "failed" || frames[0].Benchmark == nil || frames[0].Benchmark.Status != benchmark.StatusFailed || len(frames[0].Benchmark.Samples) != 0 {
		t.Fatalf("invalid result frames = %+v", frames)
	}
}

type benchmarkCancelBackend struct{ nativeBackend }

func (benchmarkCancelBackend) benchmark(req benchmark.Request, bridge benchmarkBridge) benchmark.Result {
	bridge.Progress(benchmark.PhaseEncode, 0, 1, 2)
	return benchmark.Result{Status: benchmark.StatusCancelled, Message: "benchmark was cancelled"}
}

// TestBenchmarkBackendFeatureMatchesPlatform guards the fail-closed rule: only
// the Darwin cgo backend has a real nzBench implementation, so Windows and
// unsupported builds must never advertise or accept the benchmark feature.
func TestBenchmarkBackendFeatureMatchesPlatform(t *testing.T) {
	_, implements := platformBackend.(benchmarker)
	if implements != supportsBenchmark() {
		t.Fatalf("supportsBenchmark = %v, backend implements = %v", supportsBenchmark(), implements)
	}
	if runtime.GOOS == "windows" && supportsBenchmark() {
		t.Fatalf("windows backend must not implement the benchmark feature")
	}
	if runtime.GOOS != "darwin" && supportsBenchmark() {
		t.Fatalf("only the Darwin cgo backend has a real benchmark; %s advertised it", runtime.GOOS)
	}
}

func TestBenchmarkFeatureGate(t *testing.T) {
	base := platformBackend
	defer func() { platformBackend = base }()
	platformBackend = benchmarkNoBackend{}
	if supportsBenchmark() || len(benchmarkProtocolFeatures()) != 0 {
		t.Fatalf("fail-closed backend advertised benchmark: %v", benchmarkProtocolFeatures())
	}
	platformBackend = &benchmarkFakeBackend{}
	features := benchmarkProtocolFeatures()
	if !supportsBenchmark() || len(features) != 1 || features[0] != benchmarkFeature {
		t.Fatalf("benchmark backend features = %v", features)
	}
}

// TestBenchmarkWithRealWorker drives the real cgo worker over the protocol:
// the handshake advertises benchmark only with the real backend, a small run
// returns a validated typed result, a memory refusal is typed, an invalid
// request is rejected, and cancel aborts without partial samples while the
// worker stays usable.
func TestBenchmarkWithRealWorker(t *testing.T) {
	_ = workerBinary(t)
	w := startWorker(t)
	feats := metadataHandshakeFeatures(t, w)
	hasBenchmark := false
	for _, f := range feats {
		if f == benchmarkFeature {
			hasBenchmark = true
		}
	}
	if !hasBenchmark {
		t.Fatalf("manifest protocolFeatures = %v, want %s", feats, benchmarkFeature)
	}

	sendBenchmark := func(id uint64, req benchmark.Request) {
		w.send(t, benchmarkMsg{Type: "benchmark", ID: id, Request: req})
	}
	readBenchmark := func() (benchmarkWireFrame, []benchmarkWireFrame) {
		var progress []benchmarkWireFrame
		for {
			rm := w.next(t)
			var f benchmarkWireFrame
			if err := json.Unmarshal(rm.raw, &f); err != nil {
				t.Fatalf("frame is not JSON: %v: %q", err, rm.raw)
			}
			switch f.Type {
			case "benchmarkProgress":
				progress = append(progress, f)
			case "done", "error":
				return f, progress
			default:
				t.Fatalf("unexpected benchmark frame %q: %s", f.Type, rm.raw)
			}
		}
	}

	sendBenchmark(1, benchmark.Request{Method: "LZMA2", Level: -1, DictionaryBytes: 1 << 18, Threads: 1, Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 30})
	done, progress := readBenchmark()
	if done.Type != "done" || done.Status != "ok" || done.Benchmark == nil {
		t.Fatalf("small benchmark done = %+v", done)
	}
	if done.Benchmark.Status != benchmark.StatusOK || !done.Benchmark.Info.Verified || len(done.Benchmark.Samples) != 2 {
		t.Fatalf("small benchmark result = %+v", done.Benchmark)
	}
	if err := done.Benchmark.Validate(); err != nil {
		t.Fatalf("small benchmark result invalid: %v", err)
	}
	if done.Benchmark.Info.RatingModel != benchmark.RatingModel || done.Benchmark.Info.LargePagesAvailable {
		t.Fatalf("small benchmark info = %+v", done.Benchmark.Info)
	}
	if len(progress) == 0 {
		t.Fatalf("no benchmark progress was reported")
	}
	for _, p := range progress {
		if p.ID != 1 || !benchmark.Phase(p.Phase).Valid() {
			t.Fatalf("progress = %+v", p)
		}
	}

	sendBenchmark(2, benchmark.Request{Method: "LZMA2", Level: -1, DictionaryBytes: 1 << 18, Threads: 1, Iterations: 1, Samples: 1, MemoryCapBytes: 1})
	done, _ = readBenchmark()
	if done.Type != "done" || done.Status != "outOfMemory" || done.Benchmark == nil || done.Benchmark.Status != benchmark.StatusOutOfMemory || len(done.Benchmark.Samples) != 0 {
		t.Fatalf("memory refusal done = %+v", done)
	}

	sendBenchmark(3, benchmark.Request{Method: "LZMA2", Iterations: 0, Samples: 1, MemoryCapBytes: 1 << 30})
	done, _ = readBenchmark()
	if done.Type != "error" || done.Code != "invalidRequest" {
		t.Fatalf("invalid request frame = %+v", done)
	}

	sendBenchmark(4, benchmark.Request{Method: "LZMA2", Level: -1, DictionaryBytes: 1 << 20, Threads: 1, Iterations: 8, Samples: 4, MemoryCapBytes: 1 << 29})
	sentCancel := false
	var cancelFrame benchmarkWireFrame
	for {
		rm := w.next(t)
		var f benchmarkWireFrame
		if err := json.Unmarshal(rm.raw, &f); err != nil {
			t.Fatalf("frame is not JSON: %v: %q", err, rm.raw)
		}
		if f.Type == "benchmarkProgress" {
			if !sentCancel {
				w.send(t, cancelMsg{Type: "cancel", ID: 4})
				sentCancel = true
			}
			continue
		}
		cancelFrame = f
		break
	}
	if cancelFrame.Type != "done" || cancelFrame.ID != 4 || cancelFrame.Status != "cancelled" ||
		cancelFrame.Benchmark == nil || cancelFrame.Benchmark.Status != benchmark.StatusCancelled ||
		len(cancelFrame.Benchmark.Samples) != 0 {
		t.Fatalf("cancel terminal = %+v", cancelFrame)
	}
	if !sentCancel {
		t.Fatalf("the larger benchmark completed before a progress frame allowed cancel")
	}
	// The cancelled worker remains usable for the next request.
	sendBenchmark(5, benchmark.Request{Method: "LZMA2", Level: -1, DictionaryBytes: 1 << 18, Threads: 1, Iterations: 1, Samples: 1, MemoryCapBytes: 1 << 30})
	done, _ = readBenchmark()
	if done.Type != "done" || done.Status != "ok" || done.Benchmark == nil || done.Benchmark.Status != benchmark.StatusOK {
		t.Fatalf("post-cancel benchmark done = %+v", done)
	}
}
