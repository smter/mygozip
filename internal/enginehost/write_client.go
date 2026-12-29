package enginehost

import (
	"context"
	"errors"
	"os"
	"runtime"

	"mygozip/internal/archive"
	"mygozip/internal/safefs"
)

// StageOutcome discriminates the terminal outcome of one staged write
// request. Only StageOutcomeSuccess with a non-nil Receipt allows the parent
// Run to publish the stage with Root.Commit; every other outcome means the
// parent must clean the stage up without committing.
type StageOutcome string

const (
	// StageOutcomeSuccess means the worker reported ok and every approved
	// item closed; Receipt is non-nil and the parent may Commit.
	StageOutcomeSuccess StageOutcome = "success"
	// StageOutcomePartialFailure covers engine/request failures, rejected
	// maps, and inconsistent success claims. Receipt is nil and no artifact
	// may be published.
	StageOutcomePartialFailure StageOutcome = "partialFailure"
	// StageOutcomeCancelled means the operation was canceled, timed out, or
	// the worker reported cancellation. Receipt is nil; clean up only.
	StageOutcomeCancelled StageOutcome = "cancelled"
	// StageOutcomeCrashed means the worker exited, was killed, or violated
	// the protocol. Receipt is nil; clean up only.
	StageOutcomeCrashed StageOutcome = "crashed"
)

// ApprovedEntry is one typed entry of the approved extraction map handed to
// the worker: an archive item index mapped to a root-relative output path,
// kind, and optional symlink target. The worker validates the whole map before
// any write and re-checks every reported item against it.
type ApprovedEntry struct {
	Index      uint32
	Path       safefs.RelativePath
	Kind       safefs.OutputKind
	LinkTarget string
}

// ExtractApprovedInput is the typed input for ExtractApproved. Source is the
// archive read by the worker; StageIdentifier must equal the identity of the
// stage inherited by StartWithStage; Map is the complete approved map.
type ExtractApprovedInput struct {
	Source          FileSource
	StageIdentifier safefs.FileIdentity
	Map             []ApprovedEntry
	// Limits is an optional logical byte budget for this stage output. Nil
	// keeps the legacy unlimited behavior and an unchanged request frame.
	Limits *StageLimits
}

// CreateToStageInput is the typed input for CreateToStage. OutputName is a
// path relative to the inherited stage; Format is the model format resolved to
// its worker handler name through the catalog; Properties are the already
// resolved engine-ready properties from the catalog (never assembled here);
// NeedsPwd asks the worker to prompt for a password through the normal prompt
// and private answer path. No password field is ever part of this input or the
// request frame.
type CreateToStageInput struct {
	StageIdentifier safefs.FileIdentity
	OutputName      string
	Format          archive.Format
	InputPaths      []string
	Properties      []archive.Property
	NeedsPwd        bool
	// Limits is an optional logical byte budget for this stage output. Nil
	// keeps the legacy unlimited behavior and an unchanged request frame.
	Limits *StageLimits
}

// StageItemCounts is the closed set of worker-reported item counts. All three
// fields must be present for a success to be accepted.
type StageItemCounts struct {
	Files    int
	Folders  int
	Failures int
}

// StageStats is the explicit non-success accounting of a staged write.
type StageStats struct {
	// MissingItems is the number of approved entries the worker did not
	// report as closed. For createToStage it is always zero.
	MissingItems int
	// MapMismatch reports a rejected map or a success result whose closed
	// counts do not match the approved map.
	MapMismatch bool
	// Code is the stable error category; empty on success.
	Code ErrorCode
	// Failure is true for partial-failure and crashed outcomes.
	Failure bool
	// NoArtifact is true whenever nothing may be committed.
	NoArtifact bool
}

// StageReceipt is the explicit success receipt of one staged write. It is
// returned only together with StageOutcomeSuccess. For extractApproved, Counts
// are the closed output counts (Files includes regular files and symlinks,
// Folders is directories, Failures is zero) and Approved* describe the map; a
// success receipt requires Files == ApprovedFiles+ApprovedSymlinks and
// Folders == ApprovedFolders. For createToStage, Counts are the worker's
// scanned input counts and StagedArchive names the single staged archive file
// inside the stage.
type StageReceipt struct {
	Operation        string
	StageIdentity    safefs.FileIdentity
	Counts           StageItemCounts
	ApprovedItems    int
	ApprovedFiles    int
	ApprovedFolders  int
	ApprovedSymlinks int
	StagedArchive    string
}

// StageResult is the discriminated outcome of ExtractApproved/CreateToStage.
// A non-nil Receipt is the only proof that Root.Commit may publish the stage.
type StageResult struct {
	Outcome      StageOutcome
	Receipt      *StageReceipt
	Stats        StageStats
	ItemFailures []ItemFailure
}

// stageInherit holds an owned duplicate of a stage directory handle plus its
// identity. The caller's stage and handles are never taken over.
type stageInherit struct {
	file     *os.File
	identity safefs.FileIdentity
}

func newStageInherit(stage *safefs.Stage) (*stageInherit, error) {
	if stage == nil {
		return nil, fmtError(CodeInvalidRequest, "start", "stage", "a staging directory is required")
	}
	identity := stage.Identity()
	if identity == (safefs.FileIdentity{}) {
		return nil, fmtError(CodeStageUnavailable, "start", "stage", "the staging identity is empty")
	}
	file, err := stage.InheritHandle()
	if err != nil || file == nil {
		if file != nil {
			_ = file.Close()
		}
		return nil, fmtError(CodeStageUnavailable, "start", "stage", "can't duplicate the staging handle")
	}
	return &stageInherit{file: file, identity: identity}, nil
}

// newStageInheritFromFile duplicates file so the caller keeps ownership. Tests
// use it to exercise handles that are not the stage, or a wrong identity.
func newStageInheritFromFile(file *os.File, identity safefs.FileIdentity) (*stageInherit, error) {
	if file == nil {
		return nil, fmtError(CodeInvalidRequest, "start", "stage", "a staging handle is required")
	}
	dup, err := dupInheritedFile(file)
	if err != nil {
		return nil, fmtError(CodeStageUnavailable, "start", "stage", "can't duplicate the staging handle")
	}
	return &stageInherit{file: dup, identity: identity}, nil
}

func (s *stageInherit) close() error {
	if s == nil || s.file == nil {
		return nil
	}
	f := s.file
	s.file = nil
	return f.Close()
}

// StartWithStage launches the worker like Start and also inherits a duplicated
// stage directory handle before spawn (ExtraFiles fd 3 on Unix, an additional
// inherited HANDLE on Windows). The stage and all caller-owned handles stay
// open; only the owned duplicate is closed after the spawn. Hello, manifest
// and artifact pinning are unchanged from Start.
func StartWithStage(workerPath, moduleDir string, stage *safefs.Stage) (*Client, error) {
	return startWithStageMode(workerPath, moduleDir, stage, engineModeNormal)
}

// startWithStageMode is the internal per-mode variant of StartWithStage. The
// SFX engine uses it so its stage writer admits only the approved extraction
// request; the default StartWithStage stays on the normal product mode.
func startWithStageMode(workerPath, moduleDir string, stage *safefs.Stage, mode engineMode) (*Client, error) {
	inherit, err := newStageInherit(stage)
	if err != nil {
		return nil, err
	}
	return startWorkerMode(workerPath, moduleDir, inherit, mode)
}

type approvedEntryWire struct {
	Index      uint32 `json:"index"`
	Path       string `json:"path"`
	Kind       string `json:"kind"`
	LinkTarget string `json:"linkTarget,omitempty"`
}

type extractApprovedWire struct {
	Type          string              `json:"type"`
	ID            uint64              `json:"id"`
	Path          string              `json:"path"`
	StageFD       int                 `json:"stageFd"`
	StageIdentity string              `json:"stageIdentity"`
	Entries       []approvedEntryWire `json:"entries"`
	Limits        *StageLimits        `json:"limits,omitempty"`
}

type propertyWire struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type createToStageWire struct {
	Type          string         `json:"type"`
	ID            uint64         `json:"id"`
	StageFD       int            `json:"stageFd"`
	StageIdentity string         `json:"stageIdentity"`
	Archive       string         `json:"archive"`
	Format        string         `json:"format"`
	Inputs        []string       `json:"inputs"`
	Properties    []propertyWire `json:"properties"`
	NeedsPassword bool           `json:"needsPassword,omitempty"`
	Limits        *StageLimits   `json:"limits,omitempty"`
}

func (c *Client) writePreflight(stageID safefs.FileIdentity, stage, path string) *Error {
	return c.writePreflightOp(stageID, stage, path, "")
}

// stageWriteAllowed is the per-instance staged-write admission. The normal
// client keeps the platform's stagedWriteSupported result; the SFX-only mode
// admits only extractApproved on Windows and never create/update requests.
func (c *Client) stageWriteAllowed(op string) bool {
	if c.mode == engineModeSFX {
		return runtime.GOOS == "windows" && op == "extractApproved"
	}
	return stagedWriteSupported()
}

func (c *Client) writePreflightOp(stageID safefs.FileIdentity, stage, path, op string) *Error {
	if err := c.ready(stage); err != nil {
		return err
	}
	if c.manifest == nil {
		return fmtError(CodeNotReady, stage, path, "Hello must complete before staged writes")
	}
	if !c.stageWriteAllowed(op) {
		return &Error{Code: CodeUnsupported, Stage: stage, Path: path, Message: "staged write output is not implemented on this platform", ExitCode: -1}
	}
	if !c.stageInherited {
		return fmtError(CodeInvalidRequest, stage, path, "the client was not started with StartWithStage")
	}
	if stageID != c.stageIdentity {
		return fmtError(CodeInvalidRequest, stage, path, "the stage identifier does not match the inherited stage")
	}
	return nil
}

func asStageError(err error) *Error {
	var ee *Error
	if errors.As(err, &ee) && ee != nil {
		return ee
	}
	return &Error{Code: CodeEngineCrashed, Stage: "write", Message: "the staged write failed", ExitCode: -1}
}

func writeFailureResult(err *Error, op string, approvedTotal int) StageResult {
	outcome := StageOutcomePartialFailure
	switch err.Code {
	case CodeCancelled, CodeTimeout:
		outcome = StageOutcomeCancelled
	case CodeEngineCrashed, CodeEngineProtocol:
		outcome = StageOutcomeCrashed
	}
	stats := StageStats{Code: err.Code, Failure: outcome != StageOutcomeCancelled, NoArtifact: true}
	if op == "extractApproved" {
		stats.MissingItems = approvedTotal
	}
	if err.Code == CodeInvalidApprovedMap {
		stats.MapMismatch = true
	}
	return StageResult{Outcome: outcome, Stats: stats}
}

type expectedStageItems struct {
	files    int
	folders  int
	symlinks int
	total    int
	valid    bool
}

func expectedStageCounts(entries []ApprovedEntry) expectedStageItems {
	out := expectedStageItems{valid: true}
	for _, e := range entries {
		out.total++
		if e.Path.IsZero() {
			out.valid = false
		}
		switch e.Kind {
		case safefs.OutputFile:
			if e.LinkTarget != "" {
				out.valid = false
			}
			out.files++
		case safefs.OutputDir:
			if e.LinkTarget != "" {
				out.valid = false
			}
			out.folders++
		case safefs.OutputSymlink:
			if e.LinkTarget == "" {
				out.valid = false
			}
			out.symlinks++
		default:
			out.valid = false
		}
	}
	return out
}

func doneCounts(d *doneWire) (StageItemCounts, bool) {
	if d == nil || d.FileCount == nil || d.FolderCount == nil || d.FailureCount == nil {
		return StageItemCounts{}, false
	}
	if *d.FileCount > uint64(maxInt) || *d.FolderCount > uint64(maxInt) || *d.FailureCount > uint64(maxInt) {
		return StageItemCounts{}, false
	}
	return StageItemCounts{
		Files:    int(*d.FileCount),
		Folders:  int(*d.FolderCount),
		Failures: int(*d.FailureCount),
	}, true
}

func anyDoneCount(d *doneWire) bool {
	return d != nil && (d.FileCount != nil || d.FolderCount != nil || d.FailureCount != nil)
}

func missingStageItems(expectedTotal int, counts StageItemCounts) int {
	completed := counts.Files + counts.Folders
	if completed >= expectedTotal {
		return 0
	}
	return expectedTotal - completed
}

// ExtractApproved streams the approved archive items into the inherited
// stage. It never commits or publishes; on success the returned Receipt is the
// explicit gate for the parent Run to call Root.Commit. A canceled or killed
// worker, a rejected map, a failure status, or an inconsistent success claim
// never yields a receipt, and the parent must clean the stage up instead.
func (c *Client) ExtractApproved(ctx context.Context, in ExtractApprovedInput, onProgress func(Progress)) (StageResult, error) {
	const op = "extractApproved"
	c.opMu.Lock()
	defer c.opMu.Unlock()

	path := in.Source.path
	exp := expectedStageCounts(in.Map)
	fail := func(err *Error) (StageResult, *Error) {
		return writeFailureResult(err, op, exp.total), err
	}
	if verr := validateStageLimits(in.Limits); verr != nil {
		return fail(fmtError(CodeInvalidRequest, op, path, verr.Error()))
	}
	if err := c.writePreflightOp(in.StageIdentifier, op, path, op); err != nil {
		return fail(err)
	}
	if err := in.Source.verify(); err != nil {
		return fail(asStageError(err))
	}
	entries := make([]approvedEntryWire, 0, len(in.Map))
	for _, e := range in.Map {
		entries = append(entries, approvedEntryWire{
			Index: e.Index, Path: e.Path.String(), Kind: e.Kind.String(), LinkTarget: e.LinkTarget,
		})
	}
	id := c.newID()
	res, rerr := c.roundTrip(ctx, op, id, true, path, onProgress, func() error {
		return c.writeJSON(extractApprovedWire{
			Type: op, ID: id, Path: path, StageFD: c.stageFD, StageIdentity: c.stageIdentity.String(), Entries: entries,
			Limits: stageLimitsWire(in.Limits),
		})
	})
	if rerr != nil {
		out, ee := fail(asStageError(rerr))
		if ee.Code == CodeInvalidApprovedMap {
			out.Stats.MapMismatch = true
		}
		return out, ee
	}
	t := res.term
	if t.kind != termDone {
		ee := c.terminalError(t, op, path, res.answered)
		if ee == nil {
			ee = fmtError(CodeEngineProtocol, op, path, "unexpected staged extraction response")
		}
		out, ee := fail(ee)
		out.ItemFailures = res.failures
		return out, ee
	}
	status := RawStatus(*t.done.Status)
	if status != RawOK {
		ee := c.statusError(status, t.done.Message, op, path, res.answered)
		out := writeFailureResult(ee, op, exp.total)
		out.ItemFailures = res.failures
		counts, counted := doneCounts(t.done)
		switch {
		case counted:
			out.Stats.MissingItems = missingStageItems(exp.total, counts)
			if counts.Files > exp.files+exp.symlinks || counts.Folders > exp.folders {
				out.Stats.MapMismatch = true
			}
		case anyDoneCount(t.done):
			out.Stats.MapMismatch = true
			out.Stats.Code = CodeEngineProtocol
			out.Stats.Failure = true
			out.Outcome = StageOutcomePartialFailure
			ee = &Error{Code: CodeEngineProtocol, Stage: op, Path: path, Message: "staged extraction returned malformed item counts", ExitCode: -1}
		}
		return out, ee
	}
	counts, closed := doneCounts(t.done)
	if !closed {
		ee := &Error{Code: CodeEngineProtocol, Stage: op, Path: path, Message: "staged extraction success is missing closed item counts", ExitCode: -1}
		out, _ := fail(ee)
		out.Outcome = StageOutcomePartialFailure
		out.Stats.Failure = true
		out.Stats.MapMismatch = true
		out.Stats.MissingItems = exp.total
		out.ItemFailures = res.failures
		return out, ee
	}
	expectedFiles := exp.files + exp.symlinks
	if !exp.valid || counts.Failures != 0 || counts.Files != expectedFiles || counts.Folders != exp.folders || len(res.failures) != 0 {
		ee := &Error{Code: CodeEngineProtocol, Stage: op, Path: path, Message: "staged extraction reported success but the closed counts do not match the approved map", ExitCode: -1, RawStatus: RawOK}
		return StageResult{
			Outcome: StageOutcomePartialFailure,
			Stats: StageStats{
				MissingItems: missingStageItems(exp.total, counts),
				MapMismatch:  true,
				Code:         CodeEngineProtocol,
				Failure:      true,
				NoArtifact:   true,
			},
			ItemFailures: res.failures,
		}, ee
	}
	if err := in.Source.verify(); err != nil {
		return fail(asStageError(err))
	}
	receipt := &StageReceipt{
		Operation:        op,
		StageIdentity:    c.stageIdentity,
		Counts:           counts,
		ApprovedItems:    exp.total,
		ApprovedFiles:    exp.files,
		ApprovedFolders:  exp.folders,
		ApprovedSymlinks: exp.symlinks,
	}
	return StageResult{Outcome: StageOutcomeSuccess, Receipt: receipt, ItemFailures: res.failures}, nil
}

// CreateToStage streams a new archive into the inherited stage. It never
// commits or publishes; on success the returned Receipt is the explicit gate
// for the parent Run to call Root.Commit with the single staged archive path.
// Every failure, cancellation, crash, or inconsistent success claim yields no
// receipt and requires cleanup only.
func (c *Client) CreateToStage(ctx context.Context, in CreateToStageInput, onProgress func(Progress)) (StageResult, error) {
	const op = "createToStage"
	c.opMu.Lock()
	defer c.opMu.Unlock()

	path := in.OutputName
	fail := func(err *Error) (StageResult, *Error) {
		return writeFailureResult(err, op, 0), err
	}
	if verr := validateStageLimits(in.Limits); verr != nil {
		return fail(fmtError(CodeInvalidRequest, op, path, verr.Error()))
	}
	if err := c.writePreflightOp(in.StageIdentifier, op, path, op); err != nil {
		return fail(err)
	}
	formatName, ok := archive.DefaultCatalog().FormatEngineName(in.Format)
	if !ok || formatName == "" {
		return fail(fmtError(CodeUnsupported, op, path, "the output format is not supported by the engine"))
	}
	props := make([]propertyWire, 0, len(in.Properties))
	for _, p := range in.Properties {
		props = append(props, propertyWire{Name: p.Key, Value: p.Value})
	}
	inputs := append([]string(nil), in.InputPaths...)
	id := c.newID()
	res, rerr := c.roundTrip(ctx, op, id, true, path, onProgress, func() error {
		return c.writeJSON(createToStageWire{
			Type: op, ID: id, StageFD: c.stageFD, StageIdentity: c.stageIdentity.String(),
			Archive: path, Format: formatName, Inputs: inputs, Properties: props, NeedsPassword: in.NeedsPwd,
			Limits: stageLimitsWire(in.Limits),
		})
	})
	if rerr != nil {
		return fail(asStageError(rerr))
	}
	t := res.term
	if t.kind != termDone {
		ee := c.terminalError(t, op, path, res.answered)
		if ee == nil {
			ee = fmtError(CodeEngineProtocol, op, path, "unexpected staged creation response")
		}
		out, ee := fail(ee)
		out.ItemFailures = res.failures
		return out, ee
	}
	status := RawStatus(*t.done.Status)
	if status != RawOK {
		ee := c.statusError(status, t.done.Message, op, path, res.answered)
		out := writeFailureResult(ee, op, 0)
		out.ItemFailures = res.failures
		if anyDoneCount(t.done) {
			if _, counted := doneCounts(t.done); !counted {
				out.Stats.MapMismatch = false
				out.Stats.Code = CodeEngineProtocol
				out.Stats.Failure = true
				out.Outcome = StageOutcomePartialFailure
				ee = &Error{Code: CodeEngineProtocol, Stage: op, Path: path, Message: "staged creation returned malformed item counts", ExitCode: -1}
			}
		}
		return out, ee
	}
	counts, closed := doneCounts(t.done)
	if !closed || counts.Failures != 0 || len(res.failures) != 0 {
		ee := &Error{Code: CodeEngineProtocol, Stage: op, Path: path, Message: "staged creation reported success without closed clean counts", ExitCode: -1, RawStatus: RawOK}
		return StageResult{
			Outcome: StageOutcomePartialFailure,
			Stats: StageStats{
				MapMismatch: !closed,
				Code:        CodeEngineProtocol,
				Failure:     true,
				NoArtifact:  true,
			},
			ItemFailures: res.failures,
		}, ee
	}
	receipt := &StageReceipt{
		Operation:        op,
		StageIdentity:    c.stageIdentity,
		Counts:           counts,
		ApprovedItems:    1,
		ApprovedFiles:    1,
		ApprovedFolders:  0,
		ApprovedSymlinks: 0,
		StagedArchive:    path,
	}
	return StageResult{Outcome: StageOutcomeSuccess, Receipt: receipt, ItemFailures: res.failures}, nil
}
