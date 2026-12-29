package taskservice

import (
	"context"
	"errors"
	"fmt"

	"mygozip/internal/benchmark"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/task"
)

// BenchmarkIntent is one confirmed benchmark run: the command that produced it
// and the host-validated typed plan from enginehost.PlanBenchmark. Submit never
// re-plans the request and never retries implicitly; Run re-validates the plan
// through the engine forwarder.
type BenchmarkIntent struct {
	BatchID   task.BatchID
	CommandID command.ID
	Plan      enginehost.BenchmarkPlan
}

// BenchmarkRunner executes one confirmed benchmark plan on the engine worker.
// The app injects its engine adapter (*enginehost.Engine); a nil runner makes
// benchmark submission unavailable instead of faking a result.
type BenchmarkRunner interface {
	SupportsBenchmark() bool
	RunBenchmark(ctx context.Context, plan enginehost.BenchmarkPlan, onProgress func(enginehost.Progress)) (benchmark.Result, error)
}

// BenchmarkProgress is the latest honest benchmark callback observation. Phase
// and Sample are the native callback phase/sample; Completed and Total are the
// uncompressed bytes the callback reported (Total is 0 when the native callback
// exposes no total for that phase).
type BenchmarkProgress struct {
	Phase     benchmark.Phase
	Sample    uint32
	Completed uint64
	Total     uint64
}

// BenchmarkResult is the terminal outcome of one benchmark task. Result is the
// typed benchmark result the worker produced (including a typed non-ok status);
// Error is the stable host error for a failed run. A confirmed cancellation
// always carries the typed cancelled status and no partial samples, even when
// the engine returned a zero-value result with its cancellation error.
type BenchmarkResult struct {
	// Method is the effective benchmark method name the plan requested (for
	// example LZMA2). It is recorded at finish because benchmark.Result itself
	// carries no method field.
	Method string
	Result benchmark.Result
	Error  *enginehost.Error
}

// SubmitBenchmark queues one confirmed benchmark plan as its own task. A live
// batch id belongs to the benchmark kind only: mixing it with archive or file
// tasks is rejected before any task is created. The plan is re-validated through
// the host plan function (catalog and memory admission) so a fabricated plan
// cannot bypass admission; the worker client re-validates again at Run.
func (s *Service) SubmitBenchmark(intent BenchmarkIntent) (TaskView, error) {
	if _, err := task.NewBatchID(string(intent.BatchID)); err != nil {
		return TaskView{}, fmt.Errorf("%w: batch id: %v", ErrInvalidIntent, err)
	}
	if _, ok := s.registry.Entry(intent.CommandID); !ok {
		return TaskView{}, fmt.Errorf("%w: command %q is not in the command catalog", ErrInvalidIntent, string(intent.CommandID))
	}
	if intent.CommandID != command.IDAppBenchmark {
		return TaskView{}, fmt.Errorf("%w: command %q is not valid for a benchmark task", ErrInvalidIntent, string(intent.CommandID))
	}
	if s.benchmark == nil {
		return TaskView{}, fmt.Errorf("%w: benchmark is not configured", ErrInvalidIntent)
	}
	if !s.benchmark.SupportsBenchmark() {
		return TaskView{}, fmt.Errorf("%w: benchmark is not supported by the engine", ErrInvalidIntent)
	}
	plan, err := enginehost.PlanBenchmark(intent.Plan.Request, intent.Plan.RAMBytes)
	if err != nil {
		return TaskView{}, fmt.Errorf("%w: plan: %v", ErrInvalidIntent, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return TaskView{}, ErrClosed
	}
	if err := batchKindConflict(s.batches[intent.BatchID], taskKindBenchmark, intent.BatchID); err != nil {
		return TaskView{}, err
	}
	batch := s.batches[intent.BatchID]
	if batch == nil {
		batch = &batchState{id: intent.BatchID, kind: taskKindBenchmark}
		s.batches[intent.BatchID] = batch
	}
	id := s.newTaskIDLocked()
	rec := &taskRecord{
		id:        id,
		batch:     intent.BatchID,
		commandID: intent.CommandID,
		kind:      taskKindBenchmark,
		benchPlan: plan,
		state:     task.Queued,
		progress:  Progress{Phase: PhaseQueued, Total: -1},
	}
	s.tasks[id] = rec
	s.order = append(s.order, id)
	batch.active++
	batch.tasks = append(batch.tasks, id)
	s.publishSnapshotLocked(rec, true)
	view := s.snapshotLocked(rec)
	s.startReadyLocked()
	return view, nil
}

// executeBenchmark runs one confirmed benchmark plan through the injected
// runner. The plan is internal task state only and is released when the run
// returns; progress updates are coalesced like archive progress.
func (s *Service) executeBenchmark(rec *taskRecord, ctx context.Context) {
	plan := rec.benchPlan
	result, err := s.benchmark.RunBenchmark(ctx, plan, func(p enginehost.Progress) {
		s.observeBenchmark(rec.id, p)
	})
	s.finishBenchmark(rec.id, result, err)
}

// observeBenchmark records one coalesced benchmark progress observation. It
// never invents a total or a rate; Done/Total of the task progress stay
// unknown and the typed callback counters live in Progress.Benchmark.
func (s *Service) observeBenchmark(taskID string, p enginehost.Progress) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.tasks[taskID]
	if rec == nil || rec.state.IsTerminal() {
		return
	}
	if rec.state != task.Running && rec.state != task.Cancelling {
		return
	}
	rec.progress.Benchmark = &BenchmarkProgress{
		Phase:     p.Phase,
		Sample:    p.Sample,
		Completed: p.Completed,
		Total:     p.Total,
	}
	progress := cloneProgress(rec.progress)
	s.publishLocked(TaskEvent{TaskID: rec.id, State: rec.state, Progress: &progress}, false)
}

// finishBenchmark records the benchmark terminal outcome exactly once. A run
// that returned the typed ok result stays Completed even when a cancellation
// arrived late; a cancellation the host confirmed (cancel or timeout error
// while the task is cancelling) becomes Cancelled with no partial samples; any
// other error is Failed with the stable host error in BenchmarkResult.Error.
func (s *Service) finishBenchmark(taskID string, result benchmark.Result, runErr error) {
	s.mu.Lock()
	rec := s.tasks[taskID]
	if rec == nil || rec.state.IsTerminal() {
		s.mu.Unlock()
		return
	}
	method := rec.benchPlan.Request.EffectiveMethod()
	rec.benchPlan = enginehost.BenchmarkPlan{}
	var job *followUpJob
	switch {
	case runErr != nil:
		var ee *enginehost.Error
		if !errors.As(runErr, &ee) {
			ee = &enginehost.Error{Code: enginehost.CodeEngineUnavailable, Stage: "benchmark", Message: "the benchmark failed without a structured error", ExitCode: -1}
		}
		copyOf := *ee
		if rec.state == task.Cancelling && (copyOf.Code == enginehost.CodeCancelled || copyOf.Code == enginehost.CodeTimeout) {
			// A confirmed cancellation is always the typed cancelled status with
			// no partial samples. The engine reports it as a zero-value result
			// plus CodeCancelled/CodeTimeout (enginehost.Client.RunBenchmark), so
			// normalize instead of storing an empty status.
			cancelled := cloneBenchmarkTypedResult(result)
			if cancelled.Status != benchmark.StatusCancelled {
				cancelled = benchmark.Result{}
			}
			cancelled.Status = benchmark.StatusCancelled
			cancelled.Samples = nil
			rec.benchResult = &BenchmarkResult{Method: method, Result: cancelled}
			if s.terminalLocked(rec, task.EventCancelConfirmed, nil, nil) {
				job = s.finishTerminalLocked(rec)
			}
		} else {
			rec.benchResult = &BenchmarkResult{Method: method, Result: cloneBenchmarkTypedResult(result), Error: &copyOf}
			if s.terminalLocked(rec, task.EventFailed, nil, nil) {
				job = s.finishTerminalLocked(rec)
			}
		}
	case result.Status == benchmark.StatusOK:
		rec.benchResult = &BenchmarkResult{Method: method, Result: cloneBenchmarkTypedResult(result)}
		if s.terminalLocked(rec, task.EventCompleted, nil, nil) {
			job = s.finishTerminalLocked(rec)
		}
	default:
		ee := &enginehost.Error{Code: enginehost.CodeEngineProtocol, Stage: "benchmark", Message: "the benchmark returned a non-ok result without an error", ExitCode: -1}
		rec.benchResult = &BenchmarkResult{Method: method, Result: cloneBenchmarkTypedResult(result), Error: ee}
		if s.terminalLocked(rec, task.EventFailed, nil, nil) {
			job = s.finishTerminalLocked(rec)
		}
	}
	s.finishEpilogueLocked(rec, job)
}

func cloneBenchmarkResult(b *BenchmarkResult) *BenchmarkResult {
	if b == nil {
		return nil
	}
	out := *b
	out.Result = cloneBenchmarkTypedResult(b.Result)
	out.Error = cloneEngineError(b.Error)
	return &out
}

func cloneBenchmarkTypedResult(r benchmark.Result) benchmark.Result {
	out := r
	out.Samples = append([]benchmark.Sample(nil), r.Samples...)
	return out
}

func cloneBenchmarkProgress(p *BenchmarkProgress) *BenchmarkProgress {
	if p == nil {
		return nil
	}
	out := *p
	return &out
}
