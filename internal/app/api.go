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
	"mygozip/internal/benchmark"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/fileops"
	"mygozip/internal/platform"
	"mygozip/internal/resourcebudget"
	"mygozip/internal/settings"
	"mygozip/internal/taskservice"
)

// App-facing aliases for the task service data shapes, so a UI can import only
// this package for the service surface.
type (
	JobIntent       = taskservice.JobIntent
	SubmitOptions   = taskservice.SubmitOptions
	BatchCredential = taskservice.BatchCredential
	CredentialRole  = taskservice.CredentialRole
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

	// Update types for the modify chain (advanced rebuild, copies, password
	// policy, multiple comments). They are pure plan data: no request or spec
	// ever carries a password, and the frozen plan stores no credential.
	UpdateRequest      = archive.UpdateRequest
	UpdateSpec         = archive.UpdateSpec
	UpdateInput        = archive.UpdateInput
	UpdateRename       = archive.UpdateRename
	UpdateCopy         = archive.UpdateCopy
	UpdateComment      = archive.UpdateComment
	UpdateMode         = archive.UpdateMode
	UpdatePasswordMode = archive.UpdatePasswordMode

	// Benchmark types, aliased so the UI imports only app for the typed
	// benchmark surface. A BenchmarkPlan is the host-validated typed plan from
	// PlanBenchmark; SubmitBenchmark queues it without re-planning.
	BenchmarkRequest  = benchmark.Request
	BenchmarkProperty = benchmark.Property
	BenchmarkPlan     = enginehost.BenchmarkPlan
	BenchmarkIntent   = taskservice.BenchmarkIntent
	BenchmarkResult   = taskservice.BenchmarkResult
	BenchmarkProgress = taskservice.BenchmarkProgress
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

	// Credential roles: a source credential answers only the old archive
	// password; a new credential answers only the newPassword prompt of a
	// password-set rebuild. A mismatched credential refuses and the task falls
	// back to an interactive prompt.
	CredentialRoleSource = taskservice.CredentialRoleSource
	CredentialRoleNew    = taskservice.CredentialRoleNew

	// Update password policy modes (the empty value reads as keep).
	UpdatePasswordKeep = archive.UpdatePasswordKeep
	UpdatePasswordNone = archive.UpdatePasswordNone
	UpdatePasswordSet  = archive.UpdatePasswordSet

	// Update modes for new inputs.
	UpdateAddAndReplace = archive.UpdateAddAndReplace
	UpdateUpdateAndAdd  = archive.UpdateUpdateAndAdd
	UpdateFreshen       = archive.UpdateFreshen
	UpdateSynchronize   = archive.UpdateSynchronize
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
	// ErrCredentialRoleMismatch reports a credential used for the other role's
	// prompt (source vs new archive).
	ErrCredentialRoleMismatch = taskservice.ErrCredentialRoleMismatch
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

// NewSourceBatchCredential copies password into a source-role (old archive)
// batch credential. It answers generic reader prompts and sourcePassword, and
// refuses newPassword.
func NewSourceBatchCredential(password []byte) *BatchCredential {
	return taskservice.NewSourceBatchCredential(password)
}

// NewNewBatchCredential copies password into a new-role (new archive) batch
// credential for a password-set update rebuild. It answers only newPassword
// and never the old archive password. Pass it as SubmitOptions.NewCredential.
func NewNewBatchCredential(password []byte) *BatchCredential {
	return taskservice.NewNewBatchCredential(password)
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
	// Budget is the shared logical admission ledger for staging archive runs.
	// Production composition roots create it from the same configured policy
	// passed to the engine's fixed RunPolicy and share it with both the engine
	// and this service. When nil, New refuses a mismatch with an engine that
	// exposes RunPolicy and otherwise builds a non-nil budget from that fixed
	// policy (or the Auto defaults for engines without the getter). New never
	// hands the task service a nil budget in production; a nil taskservice
	// Budget remains only a direct-unit-test compatibility path.
	Budget *resourcebudget.Budget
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
	// BenchmarkRAMBytes is the caller-supplied physical RAM in bytes used for
	// the benchmark Auto memory cap and the separate 15/16 GUI reference. Zero
	// means unknown: an Auto (MemoryCapBytes zero) plan is refused instead of
	// guessing system memory; an explicit memory cap still works. The service
	// never reads system memory itself.
	BenchmarkRAMBytes uint64
}

// ResourceStatus is a read-only snapshot distinguishing the persisted
// configuration from the fixed policy the running engine and shared ledger
// actually use. Effective and Usage come from the startup composition and do
// not change when SaveSettings writes a new configuration; RestartRequired is
// true exactly when the saved configuration is valid and resolves to a policy
// different from Effective. A resource change therefore needs a process
// restart, never a live engine reopen or ledger setter. All values are logical
// in-process ceilings, not OS memory, RSS or disk quotas.
type ResourceStatus struct {
	Configured        settings.Resources
	ConfiguredPolicy  resourcebudget.Policy
	ConfiguredInvalid bool
	Effective         resourcebudget.Policy
	Usage             resourcebudget.Usage
	RestartRequired   bool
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
