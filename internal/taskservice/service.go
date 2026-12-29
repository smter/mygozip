package taskservice

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"mygozip/internal/archive"
	"mygozip/internal/benchmark"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/fileops"
	"mygozip/internal/resourcebudget"
	"mygozip/internal/task"
)

// ShareFunc shows the system share sheet for the complete artifact list of a
// finished batch in one call. It returns nil only when the sheet was shown;
// it must never delete or move the artifacts. A non-nil error is recorded as
// a follow-up failure without changing any task's completed outcome.
type ShareFunc func(files []string, title string) error

// Options configure a task service.
type Options struct {
	// Engine executes confirmed plans. The service never re-plans.
	Engine archive.Engine
	// Registry is the only command catalog used to validate job commands.
	// Nil means command.DefaultRegistry().
	Registry *command.Registry
	// Share runs the batch share follow-up. Nil records a follow-up failure
	// instead of silently dropping a requested share.
	Share ShareFunc
	// FileOps executes confirmed file plans. Nil uses a fileops service with no
	// trash adapter, so trash plans fail as unsupported until one is wired. The
	// app composes it with the platform trash adapter.
	FileOps *fileops.Service
	// Budget is the shared logical admission ledger for staging archive runs
	// (Extract/Create and the future Modify/Update path). Production callers
	// always pass a non-nil Budget from the app composition root, shared with
	// the engine's fixed RunPolicy. Nil is only the legacy compatibility path
	// for direct unit tests and embedded callers: no admission or reservation
	// is performed, and no production fallback relies on it.
	Budget *resourcebudget.Budget
	// Benchmark executes confirmed benchmark plans on the engine worker. Nil
	// means benchmark tasks are unavailable: SubmitBenchmark rejects instead of
	// faking a result.
	Benchmark BenchmarkRunner
}

// taskKind distinguishes the two confirmed plan kinds that share this queue.
// A live batch contains exactly one kind so a file task can never extend, or be
// stranded by, an archive batch's share follow-up or credential lifetime.
type taskKind uint8

const (
	taskKindArchive taskKind = iota + 1
	taskKindFile
	taskKindBenchmark
)

func (k taskKind) String() string {
	switch k {
	case taskKindArchive:
		return "archive"
	case taskKindFile:
		return "file"
	case taskKindBenchmark:
		return "benchmark"
	default:
		return "unknown"
	}
}

type batchState struct {
	id      task.BatchID
	kind    taskKind
	active  int
	cred    *BatchCredential
	newCred *BatchCredential
	tasks   []string
}

type pendingPrompt struct {
	prompt *Prompt
	answer chan enginehost.Secret
}

type taskRecord struct {
	id              string
	batch           task.BatchID
	commandID       command.ID
	kind            taskKind
	plan            archive.OperationPlan
	followUps       []command.FollowUp
	filePlan        *fileops.Plan
	fileConfirm     fileops.Confirmation
	benchPlan       enginehost.BenchmarkPlan
	locks           []task.TargetKey
	fileEntries     []int
	fileDone        []int
	fileTotal       int
	state           task.TaskState
	progress        Progress
	prompt          *Prompt
	pending         *pendingPrompt
	result          *archive.RunResult
	fileResult      *FileResult
	benchResult     *BenchmarkResult
	err             *enginehost.Error
	followUp        *FollowUpOutcome
	cancel          context.CancelFunc
	lease           *resourcebudget.Lease
	batchDone       bool
	followUpPending bool
}

type subscriberState struct {
	urgent []TaskEvent
	latest map[string]TaskEvent
}

// Service owns the task queue, target locks, subscriptions and transient
// batch credentials. It is safe for concurrent use.
type Service struct {
	mu         sync.Mutex
	engine     archive.Engine
	registry   *command.Registry
	share      ShareFunc
	files      *fileops.Service
	budget     *resourcebudget.Budget
	benchmark  BenchmarkRunner
	snapshotID string
	build      archive.BuildInfo
	closed     bool
	seq        uint64
	nextTask   int
	nextPrompt uint64
	tasks      map[string]*taskRecord
	order      []string
	batches    map[task.BatchID]*batchState
	subs       map[*Subscription]*subscriberState
	wg         sync.WaitGroup
	pumpWG     sync.WaitGroup
}

// New creates a task service. The engine is required; the registry and share
// runner default to the shared command catalog and to recording a follow-up
// failure. The live capability snapshot is read once so Submit only accepts
// plans made against this engine's snapshot and build.
func New(opts Options) (*Service, error) {
	if opts.Engine == nil {
		return nil, errors.New("taskservice: an archive engine is required")
	}
	caps, err := opts.Engine.Capabilities(context.Background())
	if err != nil {
		return nil, fmt.Errorf("taskservice: live capabilities are unavailable: %w", err)
	}
	if err := caps.Validate(); err != nil {
		return nil, fmt.Errorf("taskservice: engine capabilities are invalid: %w", err)
	}
	registry := opts.Registry
	if registry == nil {
		registry = command.DefaultRegistry()
	}
	files := opts.FileOps
	if files == nil {
		files = fileops.New(fileops.Config{})
	}
	return &Service{
		engine:     opts.Engine,
		registry:   registry,
		share:      opts.Share,
		files:      files,
		budget:     opts.Budget,
		benchmark:  opts.Benchmark,
		snapshotID: caps.SnapshotID,
		build:      caps.Build,
		tasks:      make(map[string]*taskRecord),
		batches:    make(map[task.BatchID]*batchState),
		subs:       make(map[*Subscription]*subscriberState),
	}, nil
}

// Submit accepts one confirmed job and queues it. The plan is validated but
// never re-planned; the engine re-validates its snapshot, build and
// fingerprints at Run time. The credential, when given, explicitly enables
// password reuse inside this batch and is never stored in a task record.
//
// For one user action that produces several jobs (a batch), use SubmitBatch
// instead: a single Submit can finish before the next sibling is submitted,
// which would end the batch early and produce a second share panel.
func (s *Service) Submit(intent JobIntent, opts SubmitOptions) (TaskView, error) {
	views, err := s.SubmitBatch([]JobIntent{intent}, opts)
	if err != nil {
		return TaskView{}, err
	}
	return views[0], nil
}

// SubmitBatch accepts every confirmed job of one user action atomically: all
// jobs are validated and queued before any of them can start, so the batch
// boundary is exact. A batch share follow-up then runs once with all artifacts
// of its completed tasks, and its explicit credential is destroyed only when
// the last active task of the batch becomes terminal.
func (s *Service) SubmitBatch(intents []JobIntent, opts SubmitOptions) ([]TaskView, error) {
	if len(intents) == 0 {
		return nil, fmt.Errorf("%w: at least one job is required", ErrInvalidIntent)
	}
	locks := make([][]task.TargetKey, len(intents))
	for i := range intents {
		if err := s.validateIntent(&intents[i]); err != nil {
			return nil, fmt.Errorf("job %d: %w", i, err)
		}
		ls, err := archiveLocks(intents[i].Plan)
		if err != nil {
			return nil, fmt.Errorf("job %d: %w", i, err)
		}
		locks[i] = ls
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	if opts.Credential != nil && opts.Credential.IsDestroyed() {
		return nil, ErrCredentialDestroyed
	}
	if opts.NewCredential != nil && opts.NewCredential.IsDestroyed() {
		return nil, ErrCredentialDestroyed
	}
	// Reject mixing live archive and file intents in one batch before any
	// credential check or state change: the batch can never end early.
	for i := range intents {
		if err := batchKindConflict(s.batches[intents[i].BatchID], taskKindArchive, intents[i].BatchID); err != nil {
			return nil, fmt.Errorf("job %d: %w", i, err)
		}
	}
	// Check every credential conflict before mutating any state, so a
	// rejected batch never leaves partial tasks or an empty batch behind.
	if opts.Credential != nil || opts.NewCredential != nil {
		checked := make(map[task.BatchID]bool, len(intents))
		for _, intent := range intents {
			if checked[intent.BatchID] {
				continue
			}
			checked[intent.BatchID] = true
			if batch := s.batches[intent.BatchID]; batch != nil {
				if opts.Credential != nil && batch.cred != nil && batch.cred != opts.Credential {
					return nil, ErrBatchCredentialConflict
				}
				if opts.NewCredential != nil && batch.newCred != nil && batch.newCred != opts.NewCredential {
					return nil, ErrBatchCredentialConflict
				}
			}
		}
	}
	views := make([]TaskView, len(intents))
	for i := range intents {
		intent := intents[i]
		batch := s.batches[intent.BatchID]
		if batch == nil {
			batch = &batchState{id: intent.BatchID, kind: taskKindArchive}
			s.batches[intent.BatchID] = batch
		}
		if opts.Credential != nil && batch.cred == nil {
			batch.cred = opts.Credential
		}
		if opts.NewCredential != nil && batch.newCred == nil {
			batch.newCred = opts.NewCredential
		}
		id := s.newTaskIDLocked()
		rec := &taskRecord{
			id:        id,
			batch:     intent.BatchID,
			commandID: intent.CommandID,
			kind:      taskKindArchive,
			plan:      cloneOperationPlan(intent.Plan),
			followUps: cloneFollowUps(intent.FollowUps),
			locks:     locks[i],
			state:     task.Queued,
			progress:  Progress{Phase: PhaseQueued, Total: -1},
		}
		s.tasks[id] = rec
		s.order = append(s.order, id)
		batch.active++
		batch.tasks = append(batch.tasks, id)
		s.publishSnapshotLocked(rec, true)
		views[i] = s.snapshotLocked(rec)
	}
	s.startReadyLocked()
	return views, nil
}

func (s *Service) validateIntent(intent *JobIntent) error {
	if _, err := task.NewBatchID(string(intent.BatchID)); err != nil {
		return fmt.Errorf("%w: batch id: %v", ErrInvalidIntent, err)
	}
	if _, ok := s.registry.Entry(intent.CommandID); !ok {
		return fmt.Errorf("%w: command %q is not in the command catalog", ErrInvalidIntent, string(intent.CommandID))
	}
	if err := intent.Plan.Validate(); err != nil {
		return fmt.Errorf("%w: plan: %v", ErrInvalidIntent, err)
	}
	if intent.Plan.SnapshotID != s.snapshotID || intent.Plan.Build != s.build {
		return fmt.Errorf("%w: the plan was not made against this engine snapshot and build; re-plan before submitting", ErrInvalidIntent)
	}
	for i, followUp := range intent.FollowUps {
		switch followUp.Kind {
		case command.FollowUpSharePresent, command.FollowUpReveal, command.FollowUpOpenFolder:
		default:
			return fmt.Errorf("%w: follow-up %d has an unknown kind", ErrInvalidIntent, i)
		}
		if followUp.Kind == command.FollowUpSharePresent && !followUp.AllArtifactsOnFullSuccess {
			for _, file := range followUp.Files {
				if file == "" || strings.ContainsRune(file, 0) || !filepath.IsAbs(file) || filepath.Clean(file) != file {
					return fmt.Errorf("%w: follow-up %d lists a path that is not a clean absolute path", ErrInvalidIntent, i)
				}
			}
		}
	}
	return nil
}

// startReadyLocked starts queued tasks in submission order whenever none of
// their lock paths overlaps an active or already-started task. A task's lock
// set conflicts when any path is equal or an ancestor/descendant of another,
// so same-target and nested-path work is serialized while disjoint paths run
// concurrently. Staging archive runs also need a non-blocking shared budget
// admission: a path-lock conflict is decided first and does not create a
// budget barrier, while an earlier no-lock staging run refused by the budget
// creates a FIFO barrier for later staging runs only (non-staging Test/Hash
// and file tasks are not blocked by it). Queued tasks hold no lease; a granted
// lease is attached only after the start transition succeeds and is released
// if that transition fails. The engine itself may still serialize worker
// calls.
func (s *Service) startReadyLocked() {
	if s.closed {
		return
	}
	var held [][]task.TargetKey
	for _, id := range s.order {
		rec := s.tasks[id]
		if rec != nil && rec.state.IsActive() && rec.state != task.Queued {
			held = append(held, rec.locks)
		}
	}
	budgetBarrier := false
	for _, id := range s.order {
		rec := s.tasks[id]
		if rec == nil || rec.state != task.Queued {
			continue
		}
		if locksConflict(rec.locks, held) {
			continue
		}
		var lease *resourcebudget.Lease
		if rec.kind == taskKindArchive && s.budget != nil && stagingOperation(rec.plan.Operation) {
			if budgetBarrier {
				continue
			}
			admitted, ok := s.tryAdmitStagingLocked(rec)
			if !ok {
				budgetBarrier = true
				continue
			}
			lease = admitted
		}
		if rec.kind == taskKindFile {
			rec.progress.Total = int64(rec.fileTotal)
			rec.progress.Done = 0
			rec.progress.File = nil
		}
		if rec.kind == taskKindBenchmark {
			rec.progress.Total = -1
			rec.progress.Done = 0
			rec.progress.Benchmark = nil
		}
		ctx, cancel := context.WithCancel(context.Background())
		rec.cancel = cancel
		if !s.transitionLocked(rec, task.EventStart) {
			cancel()
			rec.cancel = nil
			if lease != nil {
				_ = lease.Release()
			}
			continue
		}
		rec.lease = lease
		held = append(held, rec.locks)
		s.wg.Add(1)
		go s.execute(rec, ctx)
	}
}

func (s *Service) execute(rec *taskRecord, ctx context.Context) {
	defer s.wg.Done()
	if rec.kind == taskKindFile {
		s.executeFile(rec, ctx)
		return
	}
	if rec.kind == taskKindBenchmark {
		s.executeBenchmark(rec, ctx)
		return
	}
	runCtx := enginehost.WithPrompter(ctx, &taskPrompter{service: s, taskID: rec.id})
	opts := archive.RunOptions{OnEvent: func(ev archive.Event) { s.observe(rec.id, ev) }}
	result, err := s.engine.Run(runCtx, rec.plan, opts)
	s.finish(rec.id, result, err)
}

func (s *Service) observe(taskID string, ev archive.Event) {
	if err := ev.Validate(); err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.tasks[taskID]
	if rec == nil || rec.state.IsTerminal() {
		return
	}
	if ev.Kind == archive.EventProgress {
		if rec.state != task.Running && rec.state != task.Cancelling {
			return
		}
		done, total := ev.Done, ev.Total
		if rec.progress.Total >= 0 && rec.progress.Done > done {
			done = rec.progress.Done
		}
		if total >= 0 && done > total {
			done = total
		}
		rec.progress.Done = done
		rec.progress.Total = total
		progress := rec.progress
		s.publishLocked(TaskEvent{TaskID: rec.id, State: rec.state, Progress: &progress}, false)
		return
	}
	observation := ev
	snap := s.snapshotEventLocked(rec)
	snap.Event = &observation
	s.publishLocked(snap, true)
}

func firstPlanPath(plan archive.OperationPlan) string {
	if plan.Target.Root != "" {
		return plan.Target.Root
	}
	if plan.Source.Archive != nil {
		return plan.Source.Archive.Path
	}
	if len(plan.Source.Inputs) > 0 {
		return plan.Source.Inputs[0]
	}
	return ""
}

// finish records the engine's terminal outcome exactly once. A cancellation
// that the engine already completed as a full success stays Completed; a
// cancellation the engine confirmed becomes Cancelled.
func (s *Service) finish(taskID string, result archive.RunResult, runErr error) {
	// Decide cleanup from the engine's original structured result/error before
	// any error conversion or state transition. The helper inspects only the
	// structured cleanupFailed warning / Error.CleanupIncomplete fields and
	// never message text.
	cleanupIncomplete := enginehost.CleanupIncomplete(result, runErr)
	s.mu.Lock()
	rec := s.tasks[taskID]
	if rec == nil || rec.state.IsTerminal() {
		s.mu.Unlock()
		return
	}
	if runErr == nil {
		if verr := result.Validate(); verr != nil {
			runErr = &enginehost.Error{Code: enginehost.CodeEngineProtocol, Stage: "run", Message: "the engine returned an inconsistent run result", ExitCode: -1}
		}
	}
	var job *followUpJob
	switch {
	case runErr != nil:
		var ee *enginehost.Error
		if !errors.As(runErr, &ee) {
			ee = &enginehost.Error{Code: enginehost.CodeEngineUnavailable, Stage: "run", Path: firstPlanPath(rec.plan), Message: "the engine failed without a structured error", ExitCode: -1}
		}
		copyOf := *ee
		if rec.state == task.Cancelling && (copyOf.Code == enginehost.CodeCancelled || copyOf.Code == enginehost.CodeTimeout) {
			if s.terminalLocked(rec, task.EventCancelConfirmed, nil, nil) {
				job = s.finishTerminalLocked(rec)
			}
		} else if s.terminalLocked(rec, task.EventFailed, nil, &copyOf) {
			job = s.finishTerminalLocked(rec)
		}
	case result.Status == archive.RunCancelled:
		if rec.state == task.Running {
			s.transitionLocked(rec, task.EventCancelRequested)
		}
		if rec.state == task.Cancelling {
			res := result
			if s.terminalLocked(rec, task.EventCancelConfirmed, &res, nil) {
				job = s.finishTerminalLocked(rec)
			}
		}
	case result.Status == archive.RunCompleted:
		res := result
		if s.terminalLocked(rec, task.EventCompleted, &res, nil) {
			job = s.finishTerminalLocked(rec)
		}
	case result.Status == archive.RunCompletedWithFailures:
		res := result
		if s.terminalLocked(rec, task.EventCompletedWithFailures, &res, nil) {
			job = s.finishTerminalLocked(rec)
		}
	}
	if rec.state.IsTerminal() {
		s.settleLeaseLocked(rec, cleanupIncomplete)
	}
	s.finishEpilogueLocked(rec, job)
}

// finishEpilogueLocked runs after a terminal outcome is stored: it releases the
// run context, starts queued tasks that are now unblocked and launches any
// batch follow-up. Callers must hold s.mu; the mutex is unlocked before return.
func (s *Service) finishEpilogueLocked(rec *taskRecord, job *followUpJob) {
	if rec.cancel != nil {
		rec.cancel()
		rec.cancel = nil
	}
	s.startReadyLocked()
	if job != nil && !s.closed {
		s.wg.Add(1)
		s.mu.Unlock()
		go s.launchFollowUp(job)
		return
	}
	s.mu.Unlock()
}

// terminalLocked applies a terminal event, stores the outcome, clears prompt
// state and publishes exactly one state event carrying the outcome.
func (s *Service) terminalLocked(rec *taskRecord, event task.Event, result *archive.RunResult, runErr *enginehost.Error) bool {
	next, err := task.Transition(rec.state, event)
	if err != nil {
		return false
	}
	rec.state = next
	rec.progress.Phase = phaseFor(next)
	rec.prompt = nil
	rec.pending = nil
	if rec.cancel != nil {
		rec.cancel()
		rec.cancel = nil
	}
	rec.result = cloneRunResult(result)
	rec.err = cloneEngineError(runErr)
	s.publishSnapshotLocked(rec, true)
	return true
}

// transitionLocked applies a non-terminal lifecycle event, sets the honest
// phase and publishes the new state. Illegal events leave the task unchanged.
func (s *Service) transitionLocked(rec *taskRecord, event task.Event) bool {
	next, err := task.Transition(rec.state, event)
	if err != nil {
		return false
	}
	rec.state = next
	rec.progress.Phase = phaseFor(next)
	if next == task.Cancelling || next == task.Running {
		rec.prompt = nil
		rec.pending = nil
	}
	s.publishSnapshotLocked(rec, true)
	return true
}

func phaseFor(state task.TaskState) Phase {
	switch state {
	case task.Queued:
		return PhaseQueued
	case task.Running:
		return PhaseRunning
	case task.WaitingForConflict:
		return PhaseWaitingForConflict
	case task.WaitingForPassword:
		return PhaseWaitingForPassword
	case task.Cancelling:
		return PhaseCancelling
	default:
		return PhaseDone
	}
}

// Cancel requests cancellation. A queued task never started and becomes
// Cancelled at once; a running or waiting task moves to Cancelling and its
// engine run confirms the outcome. Cancelling an already terminal task is an
// idempotent no-op.
func (s *Service) Cancel(taskID string) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrClosed
	}
	rec := s.tasks[taskID]
	if rec == nil {
		s.mu.Unlock()
		return ErrTaskNotFound
	}
	job, err := s.cancelLocked(rec)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	s.startReadyLocked()
	launch := false
	if job != nil && !s.closed {
		s.wg.Add(1)
		launch = true
	}
	s.mu.Unlock()
	if launch {
		go s.launchFollowUp(job)
	}
	return nil
}

func (s *Service) cancelLocked(rec *taskRecord) (*followUpJob, error) {
	switch {
	case rec.state.IsTerminal():
		return nil, nil
	case rec.state == task.Queued:
		if rec.kind == taskKindFile {
			// A file task cancelled before it started still has a typed
			// terminal result: no item ran, Counts are zero and Artifacts empty.
			fr := &FileResult{Canceled: true}
			if rec.filePlan != nil {
				fr.Op = rec.filePlan.Op()
			}
			rec.fileResult = fr
			rec.filePlan = nil
			rec.fileConfirm = fileops.Confirmation{}
		}
		if rec.kind == taskKindBenchmark {
			// A benchmark cancelled before it started never ran: the typed
			// terminal result is cancelled with no samples and no error.
			rec.benchResult = &BenchmarkResult{Method: rec.benchPlan.Request.EffectiveMethod(), Result: benchmark.Result{Status: benchmark.StatusCancelled}}
			rec.benchPlan = enginehost.BenchmarkPlan{}
		}
		if !s.terminalLocked(rec, task.EventCancelRequested, nil, nil) {
			return nil, fmt.Errorf("%w: task can't be cancelled", ErrInvalidIntent)
		}
		return s.finishTerminalLocked(rec), nil
	case rec.state == task.Cancelling:
		return nil, nil
	default:
		if !s.transitionLocked(rec, task.EventCancelRequested) {
			return nil, fmt.Errorf("%w: task can't be cancelled", ErrInvalidIntent)
		}
		if rec.cancel != nil {
			rec.cancel()
		}
		return nil, nil
	}
}

// CancelAll requests cancellation of every active task. Queued tasks become
// Cancelled at once; running and waiting tasks confirm through their run.
func (s *Service) CancelAll() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrClosed
	}
	var jobs []*followUpJob
	for _, id := range s.order {
		rec := s.tasks[id]
		if rec == nil || rec.state.IsTerminal() {
			continue
		}
		if job, err := s.cancelLocked(rec); err == nil && job != nil {
			jobs = append(jobs, job)
		}
	}
	s.startReadyLocked()
	var launch []*followUpJob
	if !s.closed {
		for _, job := range jobs {
			s.wg.Add(1)
			launch = append(launch, job)
		}
	}
	s.mu.Unlock()
	for _, job := range launch {
		go s.launchFollowUp(job)
	}
	return nil
}

// AnswerPrompt answers the pending password prompt of one task with a fresh
// opaque enginehost.Secret copy. The task moves from waitingForPassword back
// to running. The password slice is copied, never stored or echoed.
func (s *Service) AnswerPrompt(taskID string, promptID uint64, password []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.tasks[taskID]
	if rec == nil {
		return ErrTaskNotFound
	}
	if rec.state != task.WaitingForPassword || rec.pending == nil || rec.pending.prompt.ID != promptID {
		return ErrNoPendingPrompt
	}
	next, err := task.Transition(rec.state, task.EventInputProvided)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNoPendingPrompt, err)
	}
	pending := rec.pending
	rec.state = next
	rec.progress.Phase = phaseFor(next)
	rec.pending = nil
	rec.prompt = nil
	// One fresh Secret copy per answer; the engine wipes it after the answer frame.
	secret := enginehost.NewSecret(password)
	s.publishSnapshotLocked(rec, true)
	pending.answer <- secret
	return nil
}

// Tasks returns a deep-copied snapshot of every task in submission order.
func (s *Service) Tasks() []TaskView {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]TaskView, 0, len(s.order))
	for _, id := range s.order {
		if rec := s.tasks[id]; rec != nil {
			out = append(out, s.snapshotLocked(rec))
		}
	}
	return out
}

// ClearFinished removes terminal task records whose batch has finished and
// whose follow-up has completed. It never touches artifacts. Subscribers get
// a Cleared event for each removed record.
func (s *Service) ClearFinished() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := 0
	kept := make([]string, 0, len(s.order))
	for _, id := range s.order {
		rec := s.tasks[id]
		if rec == nil {
			continue
		}
		if rec.state.IsTerminal() && !rec.followUpPending && s.batches[rec.batch] == nil {
			delete(s.tasks, id)
			removed++
			progress := rec.progress
			s.publishLocked(TaskEvent{TaskID: id, State: rec.state, Progress: &progress, Cleared: true}, true)
			continue
		}
		kept = append(kept, id)
	}
	s.order = kept
	return removed
}

// Subscribe returns a live event stream. It starts with the current snapshot
// of every task, then delivers future changes; Close releases the stream.
func (s *Service) Subscribe() *Subscription {
	sub := &Subscription{service: s, ch: make(chan TaskEvent, 16), notify: make(chan struct{}, 1), done: make(chan struct{})}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		close(sub.ch)
		return sub
	}
	st := &subscriberState{latest: make(map[string]TaskEvent)}
	s.subs[sub] = st
	for _, id := range s.order {
		rec := s.tasks[id]
		if rec == nil {
			continue
		}
		ev := s.snapshotEventLocked(rec)
		s.seq++
		ev.Seq = s.seq
		st.urgent = append(st.urgent, ev)
	}
	select {
	case sub.notify <- struct{}{}:
	default:
	}
	s.pumpWG.Add(1)
	s.mu.Unlock()
	go sub.pump()
	return sub
}

func (s *Service) removeSubscriber(sub *Subscription) {
	s.mu.Lock()
	delete(s.subs, sub)
	s.mu.Unlock()
}

func (sub *Subscription) pump() {
	defer sub.service.pumpWG.Done()
	defer close(sub.ch)
	for {
		select {
		case <-sub.done:
			return
		case <-sub.notify:
			for {
				events, ok := sub.service.drainSubscriber(sub)
				if !ok {
					return
				}
				if len(events) == 0 {
					break
				}
				for _, ev := range events {
					select {
					case sub.ch <- ev:
					case <-sub.done:
						return
					}
				}
			}
		}
	}
}

// drainSubscriber hands over queued important events in order and then the
// latest coalesced progress snapshot per task.
func (s *Service) drainSubscriber(sub *Subscription) ([]TaskEvent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.subs[sub]
	if !ok {
		return nil, false
	}
	if len(st.urgent) == 0 && len(st.latest) == 0 {
		return nil, true
	}
	out := make([]TaskEvent, 0, len(st.urgent)+len(st.latest))
	out = append(out, st.urgent...)
	st.urgent = nil
	for _, id := range s.order {
		if ev, ok := st.latest[id]; ok {
			out = append(out, ev)
			delete(st.latest, id)
		}
	}
	for id, ev := range st.latest {
		out = append(out, ev)
		delete(st.latest, id)
	}
	return out, true
}

// Close cancels every active task, waits for engine runs and follow-ups to
// settle, wipes all batch credentials and closes every subscription. Calling
// it more than once is safe. The engine itself is owned by the caller.
func (s *Service) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	for _, id := range s.order {
		rec := s.tasks[id]
		if rec == nil || rec.state.IsTerminal() {
			continue
		}
		_, _ = s.cancelLocked(rec)
	}
	s.mu.Unlock()
	s.wg.Wait()
	s.mu.Lock()
	for _, batch := range s.batches {
		if batch.cred != nil {
			batch.cred.Destroy()
			batch.cred = nil
		}
		if batch.newCred != nil {
			batch.newCred.Destroy()
			batch.newCred = nil
		}
	}
	s.batches = make(map[task.BatchID]*batchState)
	subs := make([]*Subscription, 0, len(s.subs))
	for sub := range s.subs {
		subs = append(subs, sub)
	}
	s.subs = make(map[*Subscription]*subscriberState)
	s.mu.Unlock()
	for _, sub := range subs {
		sub.Close()
	}
	s.pumpWG.Wait()
	return nil
}

type followUpJob struct {
	taskIDs []string
	files   []string
}

// finishTerminalLocked updates batch state. When the last active task of a
// batch becomes terminal, the batch's share follow-up is collected (completed
// tasks only) and its password source is destroyed.
func (s *Service) finishTerminalLocked(rec *taskRecord) *followUpJob {
	if rec.batchDone {
		return nil
	}
	rec.batchDone = true
	batch := s.batches[rec.batch]
	if batch == nil {
		return nil
	}
	batch.active--
	if batch.active > 0 {
		return nil
	}
	delete(s.batches, rec.batch)
	var job *followUpJob
	if !s.closed {
		job = s.buildShareJobLocked(batch)
		if job != nil {
			for _, id := range job.taskIDs {
				if r := s.tasks[id]; r != nil {
					r.followUpPending = true
				}
			}
		}
	}
	if batch.cred != nil {
		batch.cred.Destroy()
		batch.cred = nil
	}
	if batch.newCred != nil {
		batch.newCred.Destroy()
		batch.newCred = nil
	}
	return job
}

// buildShareJobLocked collects one batch-wide share call. Only fully completed
// runs contribute artifacts; failed, partially completed and cancelled runs
// never enter the list, and each task's artifacts come from RunResult.Artifacts
// when AllArtifactsOnFullSuccess is set.
func (s *Service) buildShareJobLocked(batch *batchState) *followUpJob {
	job := &followUpJob{}
	seen := make(map[string]struct{})
	for _, id := range batch.tasks {
		rec := s.tasks[id]
		if rec == nil || rec.state != task.Completed || rec.result == nil || rec.result.Status != archive.RunCompleted {
			continue
		}
		shares := false
		for _, followUp := range rec.followUps {
			if followUp.Kind != command.FollowUpSharePresent || followUp.Optional {
				continue
			}
			shares = true
			files := followUp.Files
			if followUp.AllArtifactsOnFullSuccess || len(files) == 0 {
				files = rec.result.Artifacts
			}
			for _, file := range files {
				if _, dup := seen[file]; dup {
					continue
				}
				seen[file] = struct{}{}
				job.files = append(job.files, file)
			}
		}
		if shares {
			job.taskIDs = append(job.taskIDs, id)
		}
	}
	if len(job.taskIDs) == 0 {
		return nil
	}
	return job
}

// launchFollowUp runs the one batch-wide share call and records its outcome on
// each completed task that requested it. A failure never changes State or
// Result and never removes an artifact.
func (s *Service) launchFollowUp(job *followUpJob) {
	defer s.wg.Done()
	outcome := FollowUpOutcome{Kind: command.FollowUpSharePresent}
	var err error
	switch {
	case len(job.files) == 0:
		err = errors.New("the completed task produced no shareable output")
	case s.share == nil:
		err = errors.New("system share is not available in this service")
	default:
		err = s.share(append([]string(nil), job.files...), "")
	}
	if err != nil {
		outcome.Error = err.Error()
	} else {
		outcome.SheetShown = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range job.taskIDs {
		rec := s.tasks[id]
		if rec == nil {
			continue
		}
		rec.followUpPending = false
		out := outcome
		rec.followUp = &out
		s.publishSnapshotLocked(rec, true)
	}
}

type taskPrompter struct {
	service *Service
	taskID  string
}

// Password answers one engine prompt for one running task. An explicit batch
// credential answers with a fresh Secret copy; otherwise the task moves to
// waitingForPassword and waits for AnswerPrompt or cancellation.
func (p *taskPrompter) Password(ctx context.Context, prompt enginehost.Prompt) (enginehost.Secret, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	s := p.service
	s.mu.Lock()
	rec := s.tasks[p.taskID]
	if rec == nil || rec.state != task.Running || s.closed {
		s.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return enginehost.Secret{}, err
		}
		return enginehost.Secret{}, errors.New("taskservice: the task is not accepting a password prompt")
	}
	cred := (*BatchCredential)(nil)
	if batch := s.batches[rec.batch]; batch != nil {
		// The newPassword prompt belongs to the new archive role; every other
		// prompt (generic reader password, sourcePassword) belongs to the old
		// archive role. A credential of the other role refuses and the task
		// falls back to an interactive prompt.
		if prompt.Kind == "newPassword" {
			cred = batch.newCred
		} else {
			cred = batch.cred
		}
	}
	if cred != nil && !cred.IsDestroyed() {
		s.mu.Unlock()
		secret, err := cred.Password(ctx, prompt)
		if err == nil {
			return secret, nil
		}
		s.mu.Lock()
		rec = s.tasks[p.taskID]
		if rec == nil || rec.state != task.Running || s.closed {
			s.mu.Unlock()
			if cerr := ctx.Err(); cerr != nil {
				return enginehost.Secret{}, cerr
			}
			return enginehost.Secret{}, errors.New("taskservice: the task is not accepting a password prompt")
		}
	}
	if rec.pending != nil {
		s.mu.Unlock()
		return enginehost.Secret{}, errors.New("taskservice: a password prompt is already pending")
	}
	next, terr := task.Transition(rec.state, task.EventWaitForPassword)
	if terr != nil {
		s.mu.Unlock()
		return enginehost.Secret{}, terr
	}
	rec.state = next
	rec.progress.Phase = PhaseWaitingForPassword
	s.nextPrompt++
	pr := &Prompt{ID: s.nextPrompt, TaskID: rec.id, Kind: prompt.Kind, Message: prompt.Message}
	rec.prompt = pr
	pending := &pendingPrompt{prompt: pr, answer: make(chan enginehost.Secret, 1)}
	rec.pending = pending
	s.publishSnapshotLocked(rec, true)
	s.mu.Unlock()
	select {
	case secret := <-pending.answer:
		return secret, nil
	case <-ctx.Done():
		s.mu.Lock()
		if cur := s.tasks[p.taskID]; cur != nil && cur.pending == pending {
			cur.pending = nil
			cur.prompt = nil
		}
		s.mu.Unlock()
		return enginehost.Secret{}, ctx.Err()
	}
}

func (s *Service) snapshotLocked(rec *taskRecord) TaskView {
	progress := cloneProgress(rec.progress)
	return TaskView{
		ID:         rec.id,
		BatchID:    rec.batch,
		CommandID:  rec.commandID,
		State:      rec.state,
		Progress:   progress,
		Prompt:     clonePrompt(rec.prompt),
		Result:     cloneRunResult(rec.result),
		Error:      cloneEngineError(rec.err),
		FollowUp:   cloneFollowUpOutcome(rec.followUp),
		FileResult: cloneFileResult(rec.fileResult),
		Benchmark:  cloneBenchmarkResult(rec.benchResult),
	}
}

func (s *Service) snapshotEventLocked(rec *taskRecord) TaskEvent {
	view := s.snapshotLocked(rec)
	progress := view.Progress
	return TaskEvent{
		TaskID:     view.ID,
		State:      view.State,
		Progress:   &progress,
		Prompt:     view.Prompt,
		Result:     view.Result,
		Error:      view.Error,
		FollowUp:   view.FollowUp,
		FileResult: view.FileResult,
		Benchmark:  view.Benchmark,
	}
}

// publish locks nothing itself; callers hold s.mu. The sequence number is
// assigned once per publish so every subscriber sees the same delta. Each
// subscriber receives its own deep-copied event payload, so one subscriber
// mutating a snapshot never changes another subscriber's event or the record.
func (s *Service) publishLocked(ev TaskEvent, important bool) {
	s.seq++
	ev.Seq = s.seq
	for sub, st := range s.subs {
		payload := cloneTaskEvent(ev)
		if important {
			st.urgent = append(st.urgent, payload)
			delete(st.latest, ev.TaskID)
		} else {
			st.latest[ev.TaskID] = payload
		}
		select {
		case sub.notify <- struct{}{}:
		default:
		}
	}
}

func (s *Service) publishSnapshotLocked(rec *taskRecord, important bool) {
	s.publishLocked(s.snapshotEventLocked(rec), important)
}

func cloneTaskEvent(ev TaskEvent) TaskEvent {
	out := ev
	if ev.Progress != nil {
		progress := cloneProgress(*ev.Progress)
		out.Progress = &progress
	}
	if ev.Event != nil {
		event := *ev.Event
		out.Event = &event
	}
	out.Prompt = clonePrompt(ev.Prompt)
	out.Result = cloneRunResult(ev.Result)
	out.Error = cloneEngineError(ev.Error)
	out.FollowUp = cloneFollowUpOutcome(ev.FollowUp)
	out.FileResult = cloneFileResult(ev.FileResult)
	out.Benchmark = cloneBenchmarkResult(ev.Benchmark)
	return out
}

func clonePrompt(p *Prompt) *Prompt {
	if p == nil {
		return nil
	}
	out := *p
	return &out
}

func cloneFollowUpOutcome(f *FollowUpOutcome) *FollowUpOutcome {
	if f == nil {
		return nil
	}
	out := *f
	return &out
}

func cloneRunResult(r *archive.RunResult) *archive.RunResult {
	if r == nil {
		return nil
	}
	out := *r
	out.Failures = append([]archive.ItemFailure(nil), r.Failures...)
	out.Artifacts = append([]string(nil), r.Artifacts...)
	out.Warnings = append([]archive.Warning(nil), r.Warnings...)
	if r.Hashes != nil {
		out.Hashes = make([]archive.FileHash, len(r.Hashes))
		for i := range r.Hashes {
			out.Hashes[i] = r.Hashes[i]
			out.Hashes[i].Digests = append([]archive.HashDigest(nil), r.Hashes[i].Digests...)
		}
	}
	if r.Checksum != nil {
		checksum := *r.Checksum
		checksum.Entries = append([]archive.ChecksumEntry(nil), r.Checksum.Entries...)
		out.Checksum = &checksum
	}
	return &out
}

// cloneOperationPlan returns a plan that owns every mutable slice and pointer,
// so a caller keeping a plan for later edits cannot change a queued task. The
// plan carries no credential or secret material: passwords stay in the explicit
// memory-only batch credential and interactive prompt path.
func cloneOperationPlan(plan archive.OperationPlan) archive.OperationPlan {
	out := plan
	if plan.Source.Archive != nil {
		ref := *plan.Source.Archive
		ref.Volumes = append([]string(nil), plan.Source.Archive.Volumes...)
		out.Source.Archive = &ref
	}
	out.Source.Inputs = append([]string(nil), plan.Source.Inputs...)
	if plan.Parameters != nil {
		params := *plan.Parameters
		params.Parameters = append([]archive.ParameterValue(nil), plan.Parameters.Parameters...)
		out.Parameters = &params
	}
	if plan.Hash != nil {
		hash := plan.Hash.Clone()
		out.Hash = &hash
	}
	if plan.Update != nil {
		update := plan.Update.Clone()
		out.Update = &update
	}
	out.Warnings = append([]archive.Warning(nil), plan.Warnings...)
	return out
}

func cloneEngineError(e *enginehost.Error) *enginehost.Error {
	if e == nil {
		return nil
	}
	out := *e
	return &out
}

func cloneFollowUps(in []command.FollowUp) []command.FollowUp {
	if len(in) == 0 {
		return nil
	}
	out := make([]command.FollowUp, len(in))
	for i, followUp := range in {
		out[i] = followUp
		out[i].Files = append([]string(nil), followUp.Files...)
	}
	return out
}
