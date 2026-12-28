// Package app is the composition root and the single entry point the native UI
// uses. It owns the live capability snapshot, the verified stage gates, the
// command registry, the task service, non-password settings with bookmarks, and
// the small platform adapter. The UI never talks to the engine, the worker or
// SafeFS directly, and it never copies the command catalog: availability comes
// from command.Registry resolved against live capabilities, gates and the
// current selection.
package app

import (
	"context"
	"errors"

	"github.com/egoist/mygo"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/fileops"
	"mygozip/internal/platform"
	"mygozip/internal/settings"
	"mygozip/internal/taskservice"
)

// App-facing aliases for the task service data shapes, so a UI can import only
// this package for the service surface.
type (
	JobIntent       = taskservice.JobIntent
	SubmitOptions   = taskservice.SubmitOptions
	BatchCredential = taskservice.BatchCredential
	TaskView        = taskservice.TaskView
	TaskEvent       = taskservice.TaskEvent
	Subscription    = taskservice.Subscription
	Prompt          = taskservice.Prompt
	Progress        = taskservice.Progress
	FollowUpOutcome = taskservice.FollowUpOutcome
	Phase           = taskservice.Phase

	// File-operation types and results, aliased so the UI imports only app.
	// A FilePlan is an immutable read-only preflight; ConfirmFile is the only
	// way to obtain the explicit FileConfirmation a FileIntent must carry.
	FileRequest        = fileops.Request
	FilePlan           = fileops.Plan
	FileConfirmation   = fileops.Confirmation
	FileReplacement    = fileops.Replacement
	FileOp             = fileops.Op
	FileConflictPolicy = fileops.ConflictPolicy
	FileConflict       = fileops.Conflict
	FileConflictError  = fileops.ConflictError
	FileItemResult     = fileops.ItemResult
	FilePublished      = fileops.Published
	FileRemoved        = fileops.Removed
	FileStatus         = fileops.Status
	FileProgress       = fileops.Progress
	FilePhase          = fileops.Phase
	FileIntent         = taskservice.FileIntent
	FileResult         = taskservice.FileResult
	FileError          = taskservice.FileError
	FileErrorCode      = taskservice.FileErrorCode
	FileCounts         = taskservice.FileCounts
)

// File operation and conflict policy constants, aliased so a UI can build
// FileRequest values without importing the fileops package.
const (
	OpCreateDir       = fileops.OpCreateDir
	OpCreateFile      = fileops.OpCreateFile
	OpCopy            = fileops.OpCopy
	OpMove            = fileops.OpMove
	OpRename          = fileops.OpRename
	OpTrash           = fileops.OpTrash
	OpDeletePermanent = fileops.OpDeletePermanent

	ConflictAsk     = fileops.ConflictAsk
	ConflictReplace = fileops.ConflictReplace
	ConflictSkip    = fileops.ConflictSkip

	FileStatusDone     = fileops.StatusDone
	FileStatusSkipped  = fileops.StatusSkipped
	FileStatusPartial  = fileops.StatusPartial
	FileStatusFailed   = fileops.StatusFailed
	FileStatusCanceled = fileops.StatusCanceled

	FilePhasePrepare      = fileops.PhasePrepare
	FilePhaseCopy         = fileops.PhaseCopy
	FilePhasePublish      = fileops.PhasePublish
	FilePhaseRemoveSource = fileops.PhaseRemoveSource
	FilePhaseTrash        = fileops.PhaseTrash
	FilePhaseRemove       = fileops.PhaseRemove
	FilePhaseDone         = fileops.PhaseDone

	FileErrorInvalidRequest = taskservice.FileErrorInvalidRequest
	FileErrorUnsupported    = taskservice.FileErrorUnsupported
	FileErrorConflict       = taskservice.FileErrorConflict
	FileErrorConfirmation   = taskservice.FileErrorConfirmation
	FileErrorPlanStale      = taskservice.FileErrorPlanStale
	FileErrorSourceChanged  = taskservice.FileErrorSourceChanged
	FileErrorUnsafePath     = taskservice.FileErrorUnsafePath
	FileErrorTrashFailed    = taskservice.FileErrorTrashFailed
	FileErrorCancelled      = taskservice.FileErrorCancelled
	FileErrorFailed         = taskservice.FileErrorFailed
)

var (
	// ErrClosed reports a service that was closed.
	ErrClosed = taskservice.ErrClosed
	// ErrTaskNotFound reports an unknown task id.
	ErrTaskNotFound = taskservice.ErrTaskNotFound
	// ErrInvalidIntent reports a job or answer that is not valid for the service.
	ErrInvalidIntent = taskservice.ErrInvalidIntent
	// ErrNoPendingPrompt reports an answer with no matching pending prompt.
	ErrNoPendingPrompt = taskservice.ErrNoPendingPrompt
	// ErrCredentialDestroyed reports a wiped batch credential.
	ErrCredentialDestroyed = taskservice.ErrCredentialDestroyed
	// ErrWindowUnavailable reports that no live window can show the share sheet.
	ErrWindowUnavailable = platform.ErrWindowUnavailable
	// ErrShareFailed reports that the window or OS refused to show the share sheet.
	ErrShareFailed = platform.ErrShareFailed
	// ErrInvalidPath reports an empty, relative or unclean path.
	ErrInvalidPath = platform.ErrInvalidPath
	// ErrMissing reports an item that no longer exists.
	ErrMissing = platform.ErrMissing

	// File-operation sentinels from fileops, exposed for callers that branch on
	// PlanFile/ConfirmFile failures. Task failures carry FileResult.Error.Code.
	ErrFileInvalidRequest       = fileops.ErrInvalidRequest
	ErrFileUnsupported          = fileops.ErrUnsupported
	ErrFileConflict             = fileops.ErrConflict
	ErrFileConfirmationRequired = fileops.ErrConfirmationRequired
	ErrFileConfirmationMismatch = fileops.ErrConfirmationMismatch
	ErrFilePlanStale            = fileops.ErrPlanStale
	ErrFileSourceChanged        = fileops.ErrSourceChanged
	ErrFileSelfDescend          = fileops.ErrSelfDescend
	ErrFileSamePath             = fileops.ErrSamePath
	ErrFileOverlap              = fileops.ErrOverlap
	ErrFilePathCollision        = fileops.ErrPathCollision
	ErrFileUnsafeLink           = fileops.ErrUnsafeLink
	ErrFileTrashFailed          = fileops.ErrTrashFailed
)

// NewBatchCredential copies password into an explicit, memory-only batch
// credential. Pass it to Plan and/or Submit only when the user chose to reuse
// the password inside the current batch; the service destroys it when the
// batch finishes or the service closes.
func NewBatchCredential(password []byte) *BatchCredential {
	return taskservice.NewBatchCredential(password)
}

// ReasonOf returns the stable command reason code of a platform failure (for
// example shareUnavailable, platform or selection), or "" when err has none.
func ReasonOf(err error) command.Reason { return platform.ReasonOf(err) }

// Platform is the small operating-system adapter the app service depends on.
// The production value is *platform.System; unit tests substitute a fake to
// count calls and to force share, trash or open failures.
type Platform interface {
	Share(files []platform.ShareFile, title string) error
	Reveal(path string) error
	Trash(path string) error
	OpenExternal(path string) error
}

// Options configure the composition root.
type Options struct {
	// Engine is the live archive engine (for example *enginehost.Engine).
	Engine archive.Engine
	// Platform is the OS adapter. Nil uses platform.NewSystem(), whose share
	// window stays unavailable until the UI injects one with Service.SetWindow.
	Platform Platform
	// Settings is the non-password settings store. Nil keeps settings in memory
	// for this service only.
	Settings *settings.Store
	// Registry is the one command catalog. Nil uses command.DefaultRegistry().
	Registry *command.Registry
	// Gates are the independently verified app/platform gates (for example
	// GateAppUI, GatePlatform, GateShare) supplied by the composition root.
	// Zero or missing gates are unavailable, and write gates are never enabled
	// without both the live write capability and a verified gate: GateCreate
	// and GateNativeExtension stay false while the engine publishes no writable
	// format, and GateExtractSafe requires the live safe-extraction capability
	// plus a verified gate without requiring GateCreate.
	Gates archive.StageGates
	// PlatformName is the host platform for command availability. Empty derives
	// it from the build target (darwin => macOS, windows => Windows).
	PlatformName archive.Platform
}

// Compile-time check that the production adapter satisfies Platform.
var _ Platform = (*platform.System)(nil)

// windowSetter is implemented by the production platform adapter; Service
// exposes SetWindow so the UI can inject its window without constructing the
// adapter itself.
type windowSetter interface {
	SetWindow(*mygo.Window)
}

func contextOrBackground(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

var errTwoCredentials = errors.New("app: at most one credential can be given")
