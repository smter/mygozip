package app

import (
	"context"

	"mygozip/internal/fileops"
	"mygozip/internal/taskservice"
)

// PlanFile builds an immutable, read-only preflight for one filesystem
// operation. It never writes, never stages and never calls the trash adapter:
// OpTrash plans only when a trash adapter is wired, and its adapter is not
// invoked until a confirmed plan is submitted and run.
//
// The caller shows the plan's Items and Conflicts, then calls ConfirmFile.
// SubmitFileBatch never re-plans; a changed filesystem or user choice requires
// a fresh PlanFile and a fresh confirmation.
func (s *Service) PlanFile(ctx context.Context, req FileRequest) (*FilePlan, error) {
	if s.closed.Load() {
		return nil, ErrClosed
	}
	if s.files == nil {
		return nil, ErrFileUnsupported
	}
	return s.files.Plan(contextOrBackground(ctx), req)
}

// ConfirmFile returns the explicit confirmation token for a reviewed file plan.
// Under ConflictReplace the caller must pass exactly the planned target
// identities from plan.RequiredReplacements() for the conflicts the user chose
// to replace; under ConflictAsk a plan with conflicts cannot be confirmed and
// must be re-planned with a policy chosen by the user; ConflictSkip accepts no
// replacements. The token is per plan and per user action: it is never stored
// in settings, a task view or an event, and is not an implicit retry.
func (s *Service) ConfirmFile(plan *FilePlan, replacements ...FileReplacement) (FileConfirmation, error) {
	if s.closed.Load() {
		return FileConfirmation{}, ErrClosed
	}
	return plan.Confirm(replacements...)
}

// SubmitFileBatch queues every confirmed filesystem operation of one user
// action atomically. Each intent's plan and explicit confirmation are validated
// in memory (including the command/operation match and exact replacement
// identities) before any task is created; a rejected batch leaves no tasks.
// The tasks then share the existing archive task queue, path locks, nine-state
// lifecycle, cancellation and subscriptions. File operations never run through
// the archive engine and never trigger a share follow-up.
func (s *Service) SubmitFileBatch(intents []FileIntent) ([]TaskView, error) {
	if s.closed.Load() {
		return nil, ErrClosed
	}
	return s.tasks.SubmitFileBatch(intents)
}

// FileErrorCodeOf classifies a PlanFile/ConfirmFile/Run failure with the same
// stable code FileResult.Error carries for a task. It reads only fileops
// sentinel errors; a nil error returns "".
func FileErrorCodeOf(err error) FileErrorCode {
	return taskservice.FileErrorCodeOf(err)
}

// trashForFileOps is the only bridge between the file management module and
// the operating system. It wraps the app platform adapter so tests can inject
// a counting or synthetic-bucket trash without touching the real OS trash, and
// it never falls back to permanent deletion: a refused trash stays a
// fileops.ErrTrashFailed and the source remains.
func (s *Service) trashForFileOps(path string) error {
	return s.platform.Trash(path)
}

// Compile-time check that the production platform adapter satisfies the
// fileops trash contract through the composed bridge.
var _ fileops.Trash = fileops.TrashFunc((*Service)(nil).trashForFileOps)
