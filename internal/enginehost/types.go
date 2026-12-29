// Package enginehost is the host-side client for the isolated archive worker.
// It starts the worker as a child process with private stdin/stdout pipes,
// validates the worker build manifest before use, and speaks the framed JSON
// protocol 1. Protocol 1 is additive: a worker may advertise bounded
// inspectPage streaming for inspectPaged; older workers keep the single-frame
// inspect response and are never sent messages they cannot decode.
package enginehost

import (
	"context"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/benchmark"
)

const (
	// ProtocolVersion is the only worker protocol version this client speaks.
	ProtocolVersion = 1
	// SupportedABIVersion is the C ABI the pinned engine build reports.
	SupportedABIVersion = 2
	// MaxFrameBytes is the hard frame limit in both directions. Bounded
	// inspectPage frames keep each inspect frame far below it; a legacy worker
	// without paged inspection still fails honestly when its single done frame
	// exceeds this limit.
	MaxFrameBytes = 8 << 20
	// DefaultCancelGrace is how long a cancelled operation waits for the
	// worker to report cancellation before the worker is killed.
	DefaultCancelGrace = 2 * time.Second
)

// ErrorCode is a stable host error category.
type ErrorCode string

const (
	CodeInvalidRequest       ErrorCode = "InvalidRequest"
	CodeUnsupported          ErrorCode = "Unsupported"
	CodeNotAnArchive         ErrorCode = "NotAnArchive"
	CodeCorrupt              ErrorCode = "Corrupt"
	CodeWrongPassword        ErrorCode = "WrongPassword"
	CodeWrongPasswordUnknown ErrorCode = "WrongPasswordUnknown"
	CodeCancelled            ErrorCode = "Cancelled"
	CodeTimeout              ErrorCode = "Timeout"
	CodeOutOfMemory          ErrorCode = "OutOfMemory"
	CodeIO                   ErrorCode = "IO"
	CodeEngineUnavailable    ErrorCode = "EngineUnavailable"
	CodeEngineCrashed        ErrorCode = "EngineCrashed"
	CodeEngineProtocol       ErrorCode = "EngineProtocol"
	CodePasswordRequired     ErrorCode = "PasswordRequired"
	CodePromptFailed         ErrorCode = "PromptFailed"
	CodeSourceUnavailable    ErrorCode = "SourceUnavailable"
	CodeSourceChanged        ErrorCode = "SourceChanged"
	CodeNotReady             ErrorCode = "NotReady"
	CodeClosed               ErrorCode = "Closed"
	// CodeStageUnavailable reports that an inherited staging handle was not
	// usable by the worker (missing, not inherited, wrong kind, or identity
	// mismatch). No output was staged.
	CodeStageUnavailable ErrorCode = "StageUnavailable"
	// CodeInvalidApprovedMap reports that the worker rejected an approved map
	// before writing anything (duplicate index/path, unsafe path, kind/link
	// target mismatch, or an invalid mapping).
	CodeInvalidApprovedMap ErrorCode = "InvalidApprovedMap"
	// CodeQuotaExceeded reports that a staged write would exceed the explicit
	// or policy-derived logical budget: a worker stage/verify byte ledger, the
	// host snapshot copy cap, or an incremental listing entry/estimate meter.
	// No receipt is returned, no partial listing or artifact is published, and
	// the stage is cleaned up by its owner. I/O and invalid-request failures
	// keep their own codes even when a cleanup also failed.
	CodeQuotaExceeded ErrorCode = "QuotaExceeded"
	// CodeBenchmarkFailed reports that a real benchmark ran and failed without a
	// more specific typed status. Cancellation, unsupported method, out-of-memory
	// admission and invalid arguments keep their own codes.
	CodeBenchmarkFailed ErrorCode = "BenchmarkFailed"
)

// RawStatus is a status value reported by a worker done frame.
type RawStatus string

const (
	RawOK            RawStatus = "ok"
	RawCancelled     RawStatus = "cancelled"
	RawWrongPassword RawStatus = "wrongPassword"
	RawNotAnArchive  RawStatus = "notAnArchive"
	RawUnsupported   RawStatus = "unsupported"
	RawOutOfMemory   RawStatus = "outOfMemory"
	RawIO            RawStatus = "io"
	RawFailed        RawStatus = "failed"
)

// Error is a stable host-side error. Message never contains a password or a
// raw rejected frame value. Once a credential has been sent to the worker,
// worker-supplied error text and stderr are omitted rather than echoed.
// ExitCode is -1 unless the worker's exit status was observed.
type Error struct {
	Code       ErrorCode
	Message    string
	Stage      string
	Path       string
	RawStatus  RawStatus
	WorkerCode string
	ExitCode   int
	Killed     bool
	// CleanupIncomplete records that host-owned temporary data (staging,
	// snapshot or private verify root) was not proven removed. It is set on
	// the original error without changing its Code; callers must use
	// CleanupIncomplete(result, err) rather than parsing Message.
	CleanupIncomplete bool
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	s := string(e.Code)
	if e.Stage != "" {
		s += " at " + e.Stage
	}
	if e.Path != "" {
		s += " for " + e.Path
	}
	if e.RawStatus != "" {
		s += " (worker status " + string(e.RawStatus) + ")"
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	return s
}

// RawCapabilities is the unmodified live capability snapshot reported by the
// worker. It is a DTO for the catalog owner to project; this package does not
// duplicate the product capability tables and does not turn it into an
// archive.Engine implementation.
type RawCapabilities struct {
	Formats []RawFormat `json:"formats"`
	Codecs  []RawCodec  `json:"codecs"`
	Hashers []RawHasher `json:"hashers"`
}

// RawFormat mirrors one worker NZFormatInfo record. No handler index is
// carried: handlers are identified by name, never by a hard-coded index.
type RawFormat struct {
	Name          string   `json:"name"`
	Extensions    []string `json:"extensions"`
	CanExtract    bool     `json:"canExtract"`
	CanUpdate     bool     `json:"canUpdate"`
	IsHashHandler bool     `json:"isHashHandler"`
	External      bool     `json:"external"`
}

// RawCodec mirrors one worker NZCodecInfo record.
type RawCodec struct {
	Name       string `json:"name"`
	NumStreams uint32 `json:"numStreams"`
	CanEncode  bool   `json:"canEncode"`
	CanDecode  bool   `json:"canDecode"`
	IsFilter   bool   `json:"isFilter"`
}

// RawHasher mirrors one worker NZHasherInfo record.
type RawHasher struct {
	Name       string `json:"name"`
	DigestSize uint32 `json:"digestSize"`
}

// UpstreamInfo identifies the pinned upstream source of the worker build.
type UpstreamInfo struct {
	Repository string
	Tag        string
	TagObject  string
	Commit     string
	Version    string
}

// PatchInfo is one source patch recorded by the build manifest.
type PatchInfo struct {
	File   string
	SHA256 string
}

// SourceInfo is the prepared source provenance recorded by the build manifest.
type SourceInfo struct {
	PreparedTreeCommit string
	PatchOverallSHA256 string
	MileMobilityCommit string
	FileCount          int
}

// PlatformInfo is the build target recorded by the manifest.
type PlatformInfo struct {
	OS   string
	Arch string
}

// ArtifactInfo is one hashed build artifact.
type ArtifactInfo struct {
	SHA256 string
	Bytes  int64
}

// Limits is the worker-advertised frame limit.
type Limits struct {
	MaxFrameBytes int `json:"maxFrameBytes"`
}

// EngineManifest is the verified build identity of a started worker: the
// merged source+build manifest and the live capability snapshot are one
// snapshot, not a reconstruction from a static table.
type EngineManifest struct {
	Protocol     int
	ABIVersion   uint32
	Upstream     UpstreamInfo
	Patches      []PatchInfo
	Source       SourceInfo
	Platform     PlatformInfo
	BuildSchema  int
	BuiltAt      string
	Artifacts    map[string]ArtifactInfo
	Capabilities RawCapabilities
	Limits       Limits
}

// Progress is a coalescible progress observation from the worker.
type Progress struct {
	Completed uint64
	Total     uint64
	Path      string
	// Phase and Sample are set only by benchmark progress frames; the
	// legacy progress frame leaves them zero.
	Phase  benchmark.Phase
	Sample uint32
}

// Prompt is one worker prompt delivered to a Prompter. Password prompts carry
// Kind "password".
type Prompt struct {
	Kind    string
	Message string
}

// Prompter is supplied through the context, never through JSON or a plan. It
// is called from the caller's operation goroutine, so a prompt may wait for
// UI input without blocking the worker pipe reader. Returning an error
// cancels the worker request.
type Prompter interface {
	Password(ctx context.Context, prompt Prompt) (Secret, error)
}

func prompterFromContext(ctx context.Context) Prompter {
	if ctx == nil {
		return nil
	}
	p, _ := ctx.Value(prompterContextKey{}).(Prompter)
	return p
}

// ItemFailure is one worker itemFailure event.
type ItemFailure struct {
	Path    string
	Message string
}

// TestResult is the raw outcome of testing an archive.
type TestResult struct {
	Files        int
	Folders      int
	Failures     int
	ItemFailures []ItemFailure
}

// ArchiveMeta is the archive-level metadata reported by inspect. RawFormat
// keeps the worker handler name (for example "Rar") while Format is the
// lowercase identifier used by the domain model.
type ArchiveMeta struct {
	RawFormat    string
	Method       string
	PhysicalSize uint64
	HeadersSize  uint64
	BlockCount   uint64
	ItemCount    uint32
	IsSolid      bool
}

// IndexedItem pairs the worker's archive entry index with the domain Entry.
// archive.Entry has no index field, so the approved-map owner keeps the index
// here instead of changing the frozen model.
type IndexedItem struct {
	Index uint32
	Entry archive.Entry
}

// IndexedListing is the read-only inspect result. A worker advertising the
// additive inspectPaged feature streams bounded pages that this client
// validates and assembles into the complete listing; the legacy single-frame
// path stays for older workers.
type IndexedListing struct {
	Format archive.Format
	Meta   ArchiveMeta
	Items  []IndexedItem
}

// ErrorCodeOf reports the stable code of an error returned by this package.
func ErrorCodeOf(err error) (ErrorCode, bool) {
	if e, ok := err.(*Error); ok && e != nil {
		return e.Code, true
	}
	return "", false
}

func fmtError(code ErrorCode, stage, path, msg string) *Error {
	return &Error{Code: code, Stage: stage, Path: path, Message: msg, ExitCode: -1}
}
