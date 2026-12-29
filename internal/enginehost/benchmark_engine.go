package enginehost

import (
	"context"

	"mygozip/internal/benchmark"
)

// SupportsBenchmark reports whether this engine's live worker advertised the
// benchmark protocol feature in its verified handshake. A closed engine, an SFX
// reader engine (non-normal mode) or an engine without a worker returns false.
// It never starts a worker or changes engine state.
func (e *Engine) SupportsBenchmark() bool {
	if e == nil || e.closed.Load() || e.mode != engineModeNormal || e.client == nil {
		return false
	}
	return e.client.SupportsBenchmark()
}

// RunBenchmark forwards one planned benchmark to this engine's resident worker
// through the Client benchmark API. It adds no queue, no state and no second
// worker: Client.RunBenchmark re-validates the plan and memory admission,
// coalesces progress in the resident reader, sends cancel before the grace
// kill, and returns the typed terminal result. A closed engine, an SFX reader
// engine or a worker that did not advertise the feature fails closed with an
// explicit error; no result is fabricated.
func (e *Engine) RunBenchmark(ctx context.Context, plan BenchmarkPlan, onProgress func(Progress)) (benchmark.Result, error) {
	if e == nil {
		return benchmark.Result{}, &Error{Code: CodeEngineUnavailable, Stage: "benchmark", Message: "engine is unavailable", ExitCode: -1}
	}
	if err := e.closedError("benchmark"); err != nil {
		return benchmark.Result{}, err
	}
	if e.mode != engineModeNormal {
		return benchmark.Result{}, &Error{Code: CodeUnsupported, Stage: "benchmark", Message: "the SFX extract engine does not support benchmark", ExitCode: -1}
	}
	if e.client == nil {
		return benchmark.Result{}, &Error{Code: CodeEngineUnavailable, Stage: "benchmark", Message: "engine worker is unavailable", ExitCode: -1}
	}
	return e.client.RunBenchmark(ctx, plan, onProgress)
}
