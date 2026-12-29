package main

import (
	"mygozip/internal/benchmark"
)

// benchmarkFeature is the additive protocol feature advertised in the helloAck
// manifest only when the active platform backend runs a real nzBench
// implementation. A backend without one never advertises it and the handler
// rejects the request instead of faking a result.
const benchmarkFeature = "benchmark"

// benchmarkProgressMsg reports one native benchmark progress callback point.
// It is a separate frame type so the legacy progress frame keeps its exact
// shape for older strict hosts.
type benchmarkProgressMsg struct {
	Type      string `json:"type"`
	ID        uint64 `json:"id"`
	Phase     string `json:"phase"`
	Sample    uint32 `json:"sample"`
	Completed uint64 `json:"completed"`
	Total     uint64 `json:"total"`
}

// benchmarker is the optional platform seam for a real codec benchmark. Only a
// backend that actually calls nz_bench_run implements it.
type benchmarker interface {
	benchmark(req benchmark.Request, bridge benchmarkBridge) benchmark.Result
}

// benchmarkBridge receives progress and cancellation from the native benchmark
// callbacks on the thread that called into the engine. Progress returns false
// to cancel.
type benchmarkBridge interface {
	Progress(phase benchmark.Phase, sample uint32, done, total uint64) bool
	Cancelled() bool
}

func supportsBenchmark() bool {
	_, ok := platformBackend.(benchmarker)
	return ok
}

// benchmarkProtocolFeatures is appended in manifest.go only when the active
// backend really implements the benchmark operation.
func benchmarkProtocolFeatures() []string {
	if supportsBenchmark() {
		return []string{benchmarkFeature}
	}
	return nil
}

// benchmarkSession adapts the request session to the benchmark bridge. Progress
// writes benchmarkProgress frames synchronously so a slow host applies
// backpressure and cancel is observed at the next native callback.
type benchmarkSession struct{ se *session }

func (b benchmarkSession) Progress(phase benchmark.Phase, sample uint32, done, total uint64) bool {
	if b.se.cancelled() {
		return false
	}
	if !b.se.srv.write(benchmarkProgressMsg{
		Type:      "benchmarkProgress",
		ID:        b.se.id,
		Phase:     string(phase),
		Sample:    sample,
		Completed: done,
		Total:     total,
	}) {
		b.se.cancel()
		return false
	}
	return !b.se.cancelled()
}

func (b benchmarkSession) Cancelled() bool { return b.se.cancelled() }

// benchmarkStatusName maps the typed benchmark status to the generic done frame
// status. The typed result in the benchmark field keeps the exact status.
func benchmarkStatusName(s benchmark.Status) string {
	switch s {
	case benchmark.StatusOK:
		return "ok"
	case benchmark.StatusCancelled:
		return "cancelled"
	case benchmark.StatusUnsupported:
		return "unsupported"
	case benchmark.StatusOutOfMemory:
		return "outOfMemory"
	default:
		return "failed"
	}
}

// handleBenchmark validates the typed request and runs it through the real
// platform backend. The done frame carries the typed benchmark result; a
// cancelled request never reports partial samples.
func (s *server) handleBenchmark(se *session, m *benchmarkMsg) {
	req := m.Request
	if err := req.Validate(); err != nil {
		s.reject(m.ID, "invalidRequest", err.Error())
		return
	}
	if !supportsBenchmark() {
		s.reject(m.ID, "unsupported", "this engine backend does not support benchmark")
		return
	}
	res := benchmark.Result{Status: benchmark.StatusCancelled, Message: "benchmark was cancelled"}
	if !se.cancelled() {
		res = platformBackend.(benchmarker).benchmark(req, benchmarkSession{se})
		if err := res.Validate(); err != nil {
			res = benchmark.Result{Status: benchmark.StatusFailed, Message: "benchmark result failed validation"}
		}
	}
	s.respond(se, doneMsg{
		Type:      "done",
		ID:        m.ID,
		Status:    benchmarkStatusName(res.Status),
		Message:   res.Message,
		Benchmark: &res,
	})
}
