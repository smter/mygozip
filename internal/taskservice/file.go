package taskservice

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"mygozip/internal/command"
	"mygozip/internal/fileops"
	"mygozip/internal/task"
)

// SubmitFileBatch accepts every confirmed filesystem operation of one user
// action atomically. Every plan must already be valid and its explicit
// Confirmation must have been issued for that plan by Plan.Confirm (with the
// exact target identities for every ConflictReplace conflict). The service
// never re-plans, never retries implicitly and never routes a file operation
// through the archive engine. File tasks share the existing queue, path locks,
// task lifecycle, cancellation and subscriptions with archive tasks.
//
// A live batch id belongs to one kind: mixing archive and file intents in the
// same live batch is rejected before any task is created, so a batch can never
// finish early, share early or wipe a credential while a sibling of the other
// kind is still being submitted.
func (s *Service) SubmitFileBatch(intents []FileIntent) ([]TaskView, error) {
	if len(intents) == 0 {
		return nil, fmt.Errorf("%w: at least one job is required", ErrInvalidIntent)
	}
	locks := make([][]task.TargetKey, len(intents))
	entries := make([][]int, len(intents))
	totals := make([]int, len(intents))
	for i := range intents {
		if err := s.validateFileIntent(&intents[i]); err != nil {
			return nil, fmt.Errorf("job %d: %w", i, err)
		}
		ls, err := fileLocks(intents[i].Plan)
		if err != nil {
			return nil, fmt.Errorf("job %d: %w", i, err)
		}
		locks[i] = ls
		items := intents[i].Plan.Items()
		es := make([]int, len(items))
		total := 0
		for j := range items {
			es[j] = items[j].Entries
			total += items[j].Entries
		}
		entries[i] = es
		totals[i] = total
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	for i := range intents {
		if err := batchKindConflict(s.batches[intents[i].BatchID], taskKindFile, intents[i].BatchID); err != nil {
			return nil, fmt.Errorf("job %d: %w", i, err)
		}
	}
	views := make([]TaskView, len(intents))
	for i := range intents {
		intent := intents[i]
		batch := s.batches[intent.BatchID]
		if batch == nil {
			batch = &batchState{id: intent.BatchID, kind: taskKindFile}
			s.batches[intent.BatchID] = batch
		}
		id := s.newTaskIDLocked()
		rec := &taskRecord{
			id:          id,
			batch:       intent.BatchID,
			commandID:   intent.CommandID,
			kind:        taskKindFile,
			filePlan:    intent.Plan,
			fileConfirm: intent.Confirmation,
			locks:       locks[i],
			fileEntries: entries[i],
			fileDone:    make([]int, len(entries[i])),
			fileTotal:   totals[i],
			state:       task.Queued,
			progress:    Progress{Phase: PhaseQueued, Total: -1},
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

// validateFileIntent rejects a file intent before any state is mutated. The
// command must be the catalog command for the plan's operation, and the
// confirmation must be the exact token ValidateConfirmation accepts for this
// plan (a zero, foreign or incomplete token is rejected here, not at Run).
func (s *Service) validateFileIntent(intent *FileIntent) error {
	if _, err := task.NewBatchID(string(intent.BatchID)); err != nil {
		return fmt.Errorf("%w: batch id: %v", ErrInvalidIntent, err)
	}
	if _, ok := s.registry.Entry(intent.CommandID); !ok {
		return fmt.Errorf("%w: command %q is not in the command catalog", ErrInvalidIntent, string(intent.CommandID))
	}
	if s.files == nil {
		return fmt.Errorf("%w: file operations are not configured", ErrInvalidIntent)
	}
	if intent.Plan == nil {
		return fmt.Errorf("%w: file plan is required", ErrInvalidIntent)
	}
	op := intent.Plan.Op()
	want, ok := commandForFileOp(op)
	if !ok {
		return fmt.Errorf("%w: unknown file operation %d", ErrInvalidIntent, op)
	}
	if intent.CommandID != want {
		return fmt.Errorf("%w: command %q is not valid for file operation %q", ErrInvalidIntent, string(intent.CommandID), op)
	}
	if err := fileops.ValidateConfirmation(intent.Plan, intent.Confirmation); err != nil {
		return fmt.Errorf("%w: confirmation: %v", ErrInvalidIntent, err)
	}
	return nil
}

// commandForFileOp maps the file operation a plan performs to its one catalog
// command. A command that does not match the plan's operation is rejected so a
// task label can never misdescribe what ran.
func commandForFileOp(op fileops.Op) (command.ID, bool) {
	switch op {
	case fileops.OpCreateDir:
		return command.IDFileCreateFolder, true
	case fileops.OpCreateFile:
		return command.IDFileCreateFile, true
	case fileops.OpCopy:
		return command.IDFileCopyTo, true
	case fileops.OpMove:
		return command.IDFileMoveTo, true
	case fileops.OpRename:
		return command.IDFileRename, true
	case fileops.OpTrash:
		return command.IDFileDelete, true
	case fileops.OpDeletePermanent:
		return command.IDFileDeletePermanent, true
	default:
		return "", false
	}
}

// executeFile runs one confirmed file plan through the injected fileops
// service. The plan and confirmation are internal task state only; they are
// released as soon as Run returns and never appear in a snapshot or event.
func (s *Service) executeFile(rec *taskRecord, ctx context.Context) {
	plan := rec.filePlan
	confirm := rec.fileConfirm
	opts := fileops.RunOptions{Progress: func(p fileops.Progress) { s.observeFile(rec.id, p) }}
	result, err := s.files.Run(ctx, plan, confirm, opts)
	s.finishFile(rec.id, result, err)
}

// observeFile records one synchronous fileops progress event for a running
// file task. Done/Total are the aggregate entries observed so far per item,
// so the aggregate never claims entries an item has not reported. Progress is
// coalesced for slow subscribers like archive progress.
func (s *Service) observeFile(taskID string, p fileops.Progress) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.tasks[taskID]
	if rec == nil || rec.state.IsTerminal() {
		return
	}
	if rec.state != task.Running && rec.state != task.Cancelling {
		return
	}
	if p.ItemIndex >= 0 && p.ItemIndex < len(rec.fileEntries) {
		done := p.EntriesDone
		if done < 0 {
			done = 0
		}
		if done > rec.fileEntries[p.ItemIndex] {
			done = rec.fileEntries[p.ItemIndex]
		}
		if done > rec.fileDone[p.ItemIndex] {
			rec.fileDone[p.ItemIndex] = done
		}
	}
	done := 0
	for _, d := range rec.fileDone {
		done += d
	}
	total := rec.fileTotal
	if total < 0 {
		total = 0
	}
	if done > total {
		done = total
	}
	rec.progress.Done = int64(done)
	rec.progress.Total = int64(total)
	fp := p
	rec.progress.File = &fp
	progress := cloneProgress(rec.progress)
	s.publishLocked(TaskEvent{TaskID: rec.id, State: rec.state, Progress: &progress}, false)
}

// finishFile records the fileops terminal outcome exactly once. Completed means
// every item finished done or skipped; CompletedWithFailures means at least one
// item failed or stopped partially while some outcome or skipped item remains;
// Failed means the task itself failed with no successful outcome; a run the
// task's cancellation interrupted becomes Cancelled with its honest partial
// result, counts and leftovers. A late full success stays Completed.
func (s *Service) finishFile(taskID string, result fileops.Result, runErr error) {
	s.mu.Lock()
	rec := s.tasks[taskID]
	if rec == nil || rec.state.IsTerminal() {
		s.mu.Unlock()
		return
	}
	rec.filePlan = nil
	rec.fileConfirm = fileops.Confirmation{}
	fr := fileResultFrom(result)
	var job *followUpJob
	cancelled := result.Canceled || isContextError(runErr)
	switch {
	case runErr == nil && !result.Canceled:
		rec.fileResult = fr
		if s.terminalLocked(rec, task.EventCompleted, nil, nil) {
			job = s.finishTerminalLocked(rec)
		}
	case cancelled:
		if rec.state == task.Running {
			s.transitionLocked(rec, task.EventCancelRequested)
		}
		if rec.state == task.Cancelling {
			fr.Error = nil
			rec.fileResult = fr
			if s.terminalLocked(rec, task.EventCancelConfirmed, nil, nil) {
				job = s.finishTerminalLocked(rec)
			}
		} else if !rec.state.IsTerminal() {
			fr.Error = fileErrorFrom(runErr)
			rec.fileResult = fr
			if s.terminalLocked(rec, task.EventFailed, nil, nil) {
				job = s.finishTerminalLocked(rec)
			}
		}
	default:
		fr.Error = fileErrorFrom(runErr)
		rec.fileResult = fr
		if fileHasOutcome(result) {
			if s.terminalLocked(rec, task.EventCompletedWithFailures, nil, nil) {
				job = s.finishTerminalLocked(rec)
			}
		} else if s.terminalLocked(rec, task.EventFailed, nil, nil) {
			job = s.finishTerminalLocked(rec)
		}
	}
	s.finishEpilogueLocked(rec, job)
}

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func fileHasOutcome(result fileops.Result) bool {
	for _, it := range result.Items {
		if it.Status == fileops.StatusDone || it.Status == fileops.StatusSkipped || it.Status == fileops.StatusPartial {
			return true
		}
		if it.Published.Files+it.Published.Dirs+it.Published.Links > 0 ||
			it.Removed.Files+it.Removed.Dirs+it.Removed.Links+it.Removed.Other > 0 {
			return true
		}
	}
	return false
}

// FileErrorCodeOf classifies a fileops failure without exposing its internals.
// It reads only sentinel errors with errors.Is. A nil error returns "".
func FileErrorCodeOf(err error) FileErrorCode {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, fileops.ErrInvalidRequest):
		return FileErrorInvalidRequest
	case errors.Is(err, fileops.ErrUnsupported):
		return FileErrorUnsupported
	case errors.Is(err, fileops.ErrConflict):
		return FileErrorConflict
	case errors.Is(err, fileops.ErrConfirmationRequired), errors.Is(err, fileops.ErrConfirmationMismatch):
		return FileErrorConfirmation
	case errors.Is(err, fileops.ErrPlanStale):
		return FileErrorPlanStale
	case errors.Is(err, fileops.ErrSourceChanged):
		return FileErrorSourceChanged
	case errors.Is(err, fileops.ErrSelfDescend), errors.Is(err, fileops.ErrSamePath),
		errors.Is(err, fileops.ErrOverlap), errors.Is(err, fileops.ErrPathCollision),
		errors.Is(err, fileops.ErrUnsafeLink):
		return FileErrorUnsafePath
	case errors.Is(err, fileops.ErrTrashFailed):
		return FileErrorTrashFailed
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return FileErrorCancelled
	default:
		return FileErrorFailed
	}
}

func fileErrorFrom(err error) *FileError {
	if err == nil {
		return nil
	}
	return &FileError{Code: FileErrorCodeOf(err), Message: err.Error()}
}

// fileResultFrom derives the artifact list and item counts from the
// authoritative fileops result. Artifacts only include clean absolute target
// paths whose item actually published at least one entry; trash and permanent
// delete have no target and therefore no artifacts.
func fileResultFrom(result fileops.Result) *FileResult {
	fr := &FileResult{Result: cloneFileopsResult(result)}
	seen := make(map[string]struct{})
	for _, it := range result.Items {
		switch it.Status {
		case fileops.StatusDone:
			fr.Counts.Done++
		case fileops.StatusSkipped:
			fr.Counts.Skipped++
		case fileops.StatusPartial:
			fr.Counts.Partial++
		case fileops.StatusFailed:
			fr.Counts.Failed++
		case fileops.StatusCanceled:
			fr.Counts.Canceled++
		}
		if it.Target == "" || it.Published.Files+it.Published.Dirs+it.Published.Links == 0 {
			continue
		}
		if !filepath.IsAbs(it.Target) || filepath.Clean(it.Target) != it.Target {
			continue
		}
		if _, dup := seen[it.Target]; dup {
			continue
		}
		seen[it.Target] = struct{}{}
		fr.Artifacts = append(fr.Artifacts, it.Target)
	}
	return fr
}

func cloneProgress(p Progress) Progress {
	out := p
	if p.File != nil {
		f := *p.File
		out.File = &f
	}
	if p.Benchmark != nil {
		out.Benchmark = cloneBenchmarkProgress(p.Benchmark)
	}
	return out
}

func cloneFileResult(f *FileResult) *FileResult {
	if f == nil {
		return nil
	}
	out := *f
	out.Result = cloneFileopsResult(f.Result)
	out.Error = cloneFileError(f.Error)
	out.Artifacts = append([]string(nil), f.Artifacts...)
	return &out
}

func cloneFileError(e *FileError) *FileError {
	if e == nil {
		return nil
	}
	out := *e
	return &out
}

func cloneFileopsResult(r fileops.Result) fileops.Result {
	out := r
	out.Items = make([]fileops.ItemResult, len(r.Items))
	for i, it := range r.Items {
		out.Items[i] = it
		out.Items[i].Leftovers = append([]string(nil), it.Leftovers...)
	}
	return out
}
