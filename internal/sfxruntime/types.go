package sfxruntime

import (
	"context"
	"io/fs"
	"time"

	"mygozip/internal/archive"
)

// Engine is the read+extract subset of the SFX-only enginehost engine that the
// SFX host uses. *enginehost.Engine satisfies it; tests may inject a fake.
type Engine interface {
	Capabilities(ctx context.Context) (archive.Capabilities, error)
	Inspect(ctx context.Context, source archive.ArchiveRef, opts archive.InspectOptions) (archive.ArchiveListing, error)
	Plan(ctx context.Context, req archive.Request) (archive.OperationPlan, error)
	Run(ctx context.Context, plan archive.OperationPlan, opts archive.RunOptions) (archive.RunResult, error)
	Close() error
}

// EngineOpener opens the SFX-only read+extract engine over the materialized
// private runtime directory. workerPath and moduleDir are absolute paths
// inside the per-run private temp directory; the product wires
// enginehost.OpenSfxEngine here (task-208).
type EngineOpener func(ctx context.Context, workerPath, moduleDir string) (Engine, error)

// UI is the user interface seam. Methods may be called from the run goroutine,
// not only the UI thread; a real Win32 implementation must marshal to its
// window thread. Progress is advisory and must not block the run.
type UI interface {
	// ChooseTarget shows the archive facts and asks for the extraction target
	// folder (default: the SFX folder). It returns an absolute path, or
	// ErrCancelled when the user cancels.
	ChooseTarget(ctx context.Context, req TargetRequest) (string, error)
	// Password asks for the source archive password. It returns ErrCancelled
	// when the user cancels; a zero Secret also cancels.
	Password(ctx context.Context, prompt PasswordPrompt) (Secret, error)
	// AskConflict asks how to handle existing target items. The default choice
	// must never overwrite.
	AskConflict(ctx context.Context, info ConflictInfo) (ConflictChoice, error)
	Progress(p ProgressInfo)
	ShowResult(ctx context.Context, r ResultInfo)
	ShowError(ctx context.Context, e ErrorInfo)
}

// Options configures one SFX run. All OS and engine dependencies are
// injectable so the state machine can be tested without OS input automation.
type Options struct {
	// SelfPath is the SFX executable to read. Empty means os.Executable().
	SelfPath string
	// Embedded is the fixed embedded runtime tree rooted at the module dir
	// (worker, Core, optional support DLLs, licenses/, engine-build.json).
	Embedded fs.FS
	// OpenEngine opens the SFX-only read+extract engine. Required.
	OpenEngine EngineOpener
	// UI presents prompts and results. Required.
	UI UI
	// TempRoot overrides the OS temp root. Tests pass a private directory.
	TempRoot string
	// Language selects "zh" or "en" runtime messages; empty means "en".
	Language string
	// ProcessID overrides the marker PID (0 means os.Getpid()).
	ProcessID int
	// Now overrides the clock for marker timestamps (tests).
	Now func() time.Time
	// ProcessAlive overrides stale-marker liveness detection (tests). It must
	// report whether pid with the recorded process start token is still alive.
	ProcessAlive func(pid int, start string) (bool, error)
	// DisableStaleSweep skips the startup sweep of own stale temp folders.
	DisableStaleSweep bool
	// DisableSingleton skips the per-SFX single-instance guard (tests).
	DisableSingleton bool
}

// ArchiveInfo is the safe archive summary shown before extraction.
type ArchiveInfo struct {
	Name                string
	TargetArch          string
	Format              string
	PayloadSize         uint64
	EntryCount          int // -1 when not inspected
	Encrypted           bool
	EmbeddedCertificate bool // structural presence only; NOT authenticity
}

// TargetRequest is the target-folder prompt input.
type TargetRequest struct {
	Info       ArchiveInfo
	DefaultDir string
}

// PasswordPrompt is one password prompt input. Message is safe worker text.
type PasswordPrompt struct {
	Message string
	Retry   bool
}

// ConflictInfo describes existing target items that would block extraction.
type ConflictInfo struct {
	TargetDir string
	Names     []string
	Message   string
	Nested    bool
}

// ConflictChoice is the user's answer to a target conflict.
type ConflictChoice int

const (
	// ConflictChooseAnotherFolder keeps everything untouched and re-prompts.
	ConflictChooseAnotherFolder ConflictChoice = iota
	// ConflictReplace replaces only regular files whose identity is confirmed
	// at publish time; links, type changes and new races stay conflicts.
	ConflictReplace
	// ConflictCancel cancels the extraction.
	ConflictCancel
)

// ProgressInfo is one advisory progress update.
type ProgressInfo struct {
	Phase   string // verify, prepare, extract, verifyOutput, cleanup
	Message string
	Done    int64
	Total   int64 // -1 when unknown
	Path    string
}

// ResultInfo is the terminal result shown to the user.
type ResultInfo struct {
	Status          string // completed, completedWithFailures, cancelled
	TargetDir       string
	Files           int
	Directories     int
	Bytes           int64
	Artifacts       []string
	Failures        []archive.ItemFailure
	Warnings        []string
	CleanupWarnings []string
	Notes           []string
	SourcePath      string
}

// ErrorInfo is the terminal fatal error shown to the user.
type ErrorInfo struct {
	Code    string
	Message string
	Details []string
}

// Result is the structured outcome of Run. Status uses the archive.RunStatus
// text values plus "failed". It never contains a password or file content.
type Result struct {
	Status          string
	TargetDir       string
	Files           int
	Directories     int
	Bytes           int64
	Artifacts       []string
	Failures        []archive.ItemFailure
	Warnings        []string
	CleanupWarnings []string
	Notes           []string
	SourcePath      string
}

const (
	// StatusCompleted is a clean successful extraction.
	StatusCompleted = string(archive.RunCompleted)
	// StatusCompletedWithFailures reports published items plus failures.
	StatusCompletedWithFailures = string(archive.RunCompletedWithFailures)
	// StatusCancelled is a cooperative cancellation; nothing incomplete was published.
	StatusCancelled = string(archive.RunCancelled)
	// StatusFailed is a fatal failure before a terminal run result.
	StatusFailed = "failed"
)

// Marker schema and generator identity for the private temp marker.
const (
	MarkerSchema    = 1
	MarkerGenerator = "mygozip-sfx-host"
	TempPrefix      = "MyGoZipSFX-"
)

// Marker is the self-describing ownership record stored in each private
// per-run temp directory. It never contains a password, target path or
// archive content.
type Marker struct {
	Schema        int    `json:"schema"`
	RunID         string `json:"runId"`
	DirName       string `json:"dirName"`
	DirIdentity   string `json:"dirIdentity"`
	PID           int    `json:"pid"`
	ProcessStart  string `json:"processStart"`
	OwnerSID      string `json:"ownerSid"`
	AppVersion    string `json:"appVersion"`
	EngineBuildID string `json:"engineBuildId"`
	HostArch      string `json:"hostArch"`
	CreatedAt     string `json:"createdAt"`
	Generator     string `json:"generator"`
}
