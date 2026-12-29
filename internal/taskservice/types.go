// Package taskservice turns confirmed archive plans into queued, observable
// tasks. It serializes tasks that write into the same target root, runs each
// plan once through the archive engine, merges progress for slow subscribers
// without losing state, prompts, observations or terminal outcomes, and runs
// the batch share follow-up only for fully completed tasks.
//
// Passwords are never stored in a task record, plan, event or JSON. A password
// reaches one engine prompt either from an explicit memory-only BatchCredential
// (reused only inside the current batch and destroyed when the batch ends) or
// from AnswerPrompt, which builds a fresh opaque enginehost.Secret for each
// answer.
package taskservice

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/fileops"
	"mygozip/internal/task"
)

var (
	// ErrClosed reports that the service was closed.
	ErrClosed = errors.New("taskservice: service is closed")
	// ErrTaskNotFound reports an unknown task id.
	ErrTaskNotFound = errors.New("taskservice: task not found")
	// ErrInvalidIntent reports a job that is not a confirmed, runnable job.
	ErrInvalidIntent = errors.New("taskservice: invalid job intent")
	// ErrNoPendingPrompt reports an answer that does not match a password
	// prompt the task is currently waiting on.
	ErrNoPendingPrompt = errors.New("taskservice: no matching pending prompt")
	// ErrCredentialDestroyed reports a batch credential that was already wiped.
	ErrCredentialDestroyed = errors.New("taskservice: batch credential was destroyed")
	// ErrBatchCredentialConflict reports two different credentials for one batch.
	ErrBatchCredentialConflict = errors.New("taskservice: the batch already has a different credential")
	// ErrCredentialRoleMismatch reports a credential asked to answer a prompt
	// of the other role (source vs new archive). A source credential never
	// answers a newPassword prompt and a new credential never answers an old
	// archive prompt; the caller falls back to an interactive prompt.
	ErrCredentialRoleMismatch = errors.New("taskservice: the batch credential role does not match the password prompt")
)

// JobIntent is one confirmed job: the command that produced it, its confirmed
// plan and the follow-ups requested by the command. Submit never re-plans.
type JobIntent struct {
	BatchID   task.BatchID
	CommandID command.ID
	Plan      archive.OperationPlan
	FollowUps []command.FollowUp
}

// SubmitOptions carries transient per-submission inputs that never enter a
// task record.
type SubmitOptions struct {
	// Credential explicitly enables password reuse inside this task's batch.
	// Nil keeps prompts interactive: the task waits for AnswerPrompt and
	// never guesses an empty password.
	//
	// Credential is the source (old archive) role: it answers generic reader
	// prompts and sourcePassword prompts only. It never answers a newPassword
	// prompt of a password-set rebuild.
	Credential *BatchCredential
	// NewCredential is the new-archive role for a password-set update rebuild.
	// It answers only newPassword prompts and never the old archive password.
	// Both roles live only until the batch ends and are destroyed separately.
	NewCredential *BatchCredential
}

// Phase names what a task is doing. It is derived from the task state, so it
// never claims work that has not started: a queued task is queued, and a
// cancelled-before-start task is already terminal.
type Phase string

const (
	PhaseQueued             Phase = "queued"
	PhaseRunning            Phase = "running"
	PhaseWaitingForConflict Phase = "waitingForConflict"
	PhaseWaitingForPassword Phase = "waitingForPassword"
	PhaseCancelling         Phase = "cancelling"
	PhaseDone               Phase = "done"
)

// Progress is the latest honest progress of a task. Done and Total are the
// cumulative units the engine itself reports (the current worker reports bytes
// for Test and completed items for extract/create); Total is -1 when unknown
// and is never invented, and Done never decreases. These numbers are advisory
// progress only, not a quota. Staging archive runs (Extract/Create and the
// future Modify path) now pass a logical admission reservation from the shared
// resource budget before they start; that reservation is a process-local
// ceiling and never an OS memory, RSS, disk quota or verification of physical
// resource use.
type Progress struct {
	Phase Phase
	Done  int64
	Total int64
	// File is the latest synchronous fileops progress while a file task runs;
	// nil for archive tasks. Done and Total above are the aggregate entries the
	// file task has observed across its items (Total is -1 until the task
	// starts). File's phase, byte and entry counters are advisory and never
	// promise completion.
	File *fileops.Progress
	// Benchmark is the latest benchmark callback observation while a benchmark
	// task runs; nil for other task kinds. Done/Total above stay unknown for
	// benchmark tasks so a phase change never fakes a combined percentage.
	Benchmark *BenchmarkProgress
}

// Prompt is a pending password request for one task. ID identifies it for
// AnswerPrompt; Kind and Message are safe context from the engine and never
// contain a password.
type Prompt struct {
	ID      uint64
	TaskID  string
	Kind    string
	Message string
}

// FollowUpOutcome reports the result of the batch's automatic system-share
// follow-up. SheetShown is true only when the share call returned nil, which
// means the sheet was shown, not that the user sent or completed anything.
// Error is set when the call failed; the task stays completed and its
// artifacts stay in place either way.
type FollowUpOutcome struct {
	Kind       command.FollowUpKind
	SheetShown bool
	Error      string
}

// FileIntent is one confirmed filesystem operation: the command that produced
// it, its immutable fileops plan and the explicit user confirmation issued for
// that plan. The confirmation is valid for one plan and is never persisted,
// copied into a TaskView/event or stored in settings. SubmitFileBatch never
// re-plans and never retries implicitly.
type FileIntent struct {
	BatchID      task.BatchID
	CommandID    command.ID
	Plan         *fileops.Plan
	Confirmation fileops.Confirmation
}

// FileErrorCode classifies a file task failure without exposing internals.
type FileErrorCode string

const (
	FileErrorInvalidRequest FileErrorCode = "invalidRequest"
	FileErrorUnsupported    FileErrorCode = "unsupported"
	FileErrorConflict       FileErrorCode = "conflict"
	FileErrorConfirmation   FileErrorCode = "confirmation"
	FileErrorPlanStale      FileErrorCode = "planStale"
	FileErrorSourceChanged  FileErrorCode = "sourceChanged"
	FileErrorUnsafePath     FileErrorCode = "unsafePath"
	FileErrorTrashFailed    FileErrorCode = "trashFailed"
	FileErrorCancelled      FileErrorCode = "cancelled"
	FileErrorFailed         FileErrorCode = "failed"
)

// FileError is the stable, secret-free failure of one file task. Message is
// safe context from fileops and never contains a password (file operations
// carry none).
type FileError struct {
	Code    FileErrorCode
	Message string
}

// Error implements error.
func (e *FileError) Error() string {
	if e == nil {
		return "<nil>"
	}
	return string(e.Code) + ": " + e.Message
}

// FileCounts summarizes the per-item outcomes of one file task.
type FileCounts struct {
	Done     int
	Skipped  int
	Partial  int
	Failed   int
	Canceled int
}

// FileResult is the terminal outcome of one file task. Result keeps fileops'
// authoritative per-item Status, Published/Removed counts, Leftovers and
// Canceled flag; Error is set when Run returned a failure; Artifacts lists the
// clean absolute target paths that were actually published (empty for trash and
// permanent delete); Counts summarizes item outcomes for the task center. No
// plan, confirmation token or credential is exposed here.
type FileResult struct {
	fileops.Result
	Error     *FileError
	Artifacts []string
	Counts    FileCounts
}

// TaskView is the current snapshot of one task. Result is the engine's
// terminal result when one was produced; Error is set only when the task
// itself failed; Prompt is set only while the task waits for a password;
// FollowUp is set after the batch share follow-up, if any, has finished.
// FileResult is the terminal outcome of a file task (instead of Result/Error);
// it is nil for archive tasks.
type TaskView struct {
	ID         string
	BatchID    task.BatchID
	CommandID  command.ID
	State      task.TaskState
	Progress   Progress
	Prompt     *Prompt
	Result     *archive.RunResult
	Error      *enginehost.Error
	FollowUp   *FollowUpOutcome
	FileResult *FileResult
	// Benchmark is the terminal outcome of a benchmark task; nil for other
	// task kinds.
	Benchmark *BenchmarkResult
}

// TaskEvent is one observable change of one task. Seq is strictly increasing
// across the service; a subscriber may see gaps only for coalesced progress.
// State is always the state after the change. Progress is the latest honest
// snapshot. Prompt is set when a password prompt appears. Event carries a
// warning or item failure observation, never progress. Result, Error and
// FollowUp mirror TaskView. Cleared reports that the terminal task record was
// removed by ClearFinished.
type TaskEvent struct {
	TaskID     string
	Seq        uint64
	State      task.TaskState
	Progress   *Progress
	Event      *archive.Event
	Prompt     *Prompt
	Result     *archive.RunResult
	Error      *enginehost.Error
	FollowUp   *FollowUpOutcome
	FileResult *FileResult
	Benchmark  *BenchmarkResult
	Cleared    bool
}

// CredentialRole names which archive one batch credential may answer for. The
// source role answers the old archive password (generic reader prompts and
// sourcePassword); the new role answers only the newPassword prompt of a
// password-set rebuild. The empty role on a zero value reads as source for
// callers that predate the split.
type CredentialRole string

const (
	CredentialRoleSource CredentialRole = "source"
	CredentialRoleNew    CredentialRole = "new"
)

// BatchCredential is an explicit, memory-only password source for one batch.
// The UI creates it only when the user opts into reusing a password inside the
// current batch. It has no JSON or String form and is never stored in a task
// record, settings, history or logs. Every answer gets a fresh opaque
// enginehost.Secret copy. The service destroys it when the batch finishes or
// the service closes; it must not be reused across sessions.
//
// The password bytes live only in closure captures inside box, mirroring
// enginehost.Secret: its fields are function values, so fmt reflection over a
// credential, its value copies or any containing value cannot reach the bytes.
// Destroy wipes the shared backing bytes, and every copy shares that wipe.
type BatchCredential struct {
	box  *credentialBox
	role CredentialRole
}

// credentialBox keeps the batch password in closure state. withPassword exposes
// the shared bytes only to the callback that copies them into a fresh Secret
// under the same lock; wipe zeroes and drops the shared bytes; isDestroyed
// reports the state. The closure captures are unreachable through reflection.
type credentialBox struct {
	withPassword func(func([]byte)) bool
	wipe         func()
	isDestroyed  func() bool
}

// NewBatchCredential copies password into a transient source-role batch
// credential. It is the historical constructor: the credential answers the
// old/source archive password and refuses newPassword prompts.
func NewBatchCredential(password []byte) *BatchCredential {
	return NewSourceBatchCredential(password)
}

// NewSourceBatchCredential copies password into a transient source-role batch
// credential for the old archive.
func NewSourceBatchCredential(password []byte) *BatchCredential {
	return newBatchCredential(password, CredentialRoleSource)
}

// NewNewBatchCredential copies password into a transient new-role batch
// credential for the archive produced by a password-set update rebuild.
func NewNewBatchCredential(password []byte) *BatchCredential {
	return newBatchCredential(password, CredentialRoleNew)
}

func newBatchCredential(password []byte, role CredentialRole) *BatchCredential {
	mu := &sync.Mutex{}
	shared := append([]byte(nil), password...)
	destroyed := false
	return &BatchCredential{role: role, box: &credentialBox{
		withPassword: func(yield func([]byte)) bool {
			mu.Lock()
			defer mu.Unlock()
			if destroyed {
				return false
			}
			yield(shared)
			return true
		},
		wipe: func() {
			mu.Lock()
			defer mu.Unlock()
			for i := range shared {
				shared[i] = 0
			}
			shared = nil
			destroyed = true
		},
		isDestroyed: func() bool {
			mu.Lock()
			defer mu.Unlock()
			return destroyed
		},
	}}
}

// Role reports the credential's role. A zero-value or nil credential reports
// the source role (and still answers nothing because it is destroyed).
func (c *BatchCredential) Role() CredentialRole {
	if c == nil || c.role == "" {
		return CredentialRoleSource
	}
	return c.role
}

// credentialAnswersKind reports whether a credential of role may answer one
// engine prompt kind. Generic reader prompts and sourcePassword belong to the
// old archive; newPassword belongs only to the new archive.
func credentialAnswersKind(role CredentialRole, kind string) bool {
	switch role {
	case CredentialRoleSource:
		switch kind {
		case "", "password", "sourcePassword":
			return true
		}
	case CredentialRoleNew:
		return kind == "newPassword"
	}
	return false
}

// Destroy wipes the shared password bytes and makes the credential unusable.
// It is safe to call more than once, on a nil or zero-value credential, and
// from any goroutine.
func (c *BatchCredential) Destroy() {
	if c == nil || c.box == nil {
		return
	}
	c.box.wipe()
}

// IsDestroyed reports whether the credential was destroyed. A nil or zero
// value reports destroyed.
func (c *BatchCredential) IsDestroyed() bool {
	if c == nil || c.box == nil {
		return true
	}
	return c.box.isDestroyed()
}

// Password answers one engine prompt with a fresh opaque Secret copy. It
// implements enginehost.Prompter, so planning and running can use the same
// explicit source without exposing the password bytes. The copy is taken while
// the lock is held, so a concurrent Destroy never tears or observes it.
func (c *BatchCredential) Password(_ context.Context, prompt enginehost.Prompt) (enginehost.Secret, error) {
	if c == nil || c.box == nil {
		return enginehost.Secret{}, ErrCredentialDestroyed
	}
	if !credentialAnswersKind(c.Role(), prompt.Kind) {
		return enginehost.Secret{}, ErrCredentialRoleMismatch
	}
	var secret enginehost.Secret
	if !c.box.withPassword(func(password []byte) {
		secret = enginehost.NewSecret(password)
	}) {
		return enginehost.Secret{}, ErrCredentialDestroyed
	}
	return secret, nil
}

func (s *Service) newTaskIDLocked() string {
	s.nextTask++
	return fmt.Sprintf("task-%d", s.nextTask)
}

// Subscription is one live task-event stream. A slow reader never blocks the
// runner: progress coalesces to the latest value per task while state changes,
// prompts, warnings, item failures, terminal outcomes and follow-up results
// queue without loss. Close (or Service.Close) ends the stream and closes
// Events().
type Subscription struct {
	service *Service
	ch      chan TaskEvent
	notify  chan struct{}
	done    chan struct{}
	once    sync.Once
}

// Events returns the event stream. It is closed after Close or Service.Close.
func (sub *Subscription) Events() <-chan TaskEvent { return sub.ch }

// Close stops the subscription; it is safe to call more than once.
func (sub *Subscription) Close() {
	if sub == nil {
		return
	}
	sub.once.Do(func() {
		close(sub.done)
		if sub.service != nil {
			sub.service.removeSubscriber(sub)
		}
	})
}
