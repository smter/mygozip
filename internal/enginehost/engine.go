package enginehost

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"

	"mygozip/internal/archive"
)

// EngineOptions configures OpenEngine.
type EngineOptions struct {
	// WorkerPath and ModuleDir identify the fixed worker executable and its
	// build directory, as required by Start.
	WorkerPath string
	ModuleDir  string
	// Gates are the independently verified stage gates. A nil map means the
	// verified read checkpoint only (GateRead). In this unit the published
	// capabilities always keep GateExtractSafe, GateCreate and
	// GateNativeExtension false because Run has no safe write bridge; passing
	// them true here cannot advertise or enable a write.
	Gates archive.StageGates
	// Catalog defaults to archive.DefaultCatalog().
	Catalog *archive.Catalog
}

// planState is Engine-owned runtime state for one planned operation. It is
// never serialized into OperationPlan and never carries a password or handle.
type planState struct {
	listing *IndexedListing
	guard   guardResult
	fp      *fingerprintData
}

// Engine implements archive.Engine over one started worker Client and the
// shared catalog. Capabilities and Inspect are read-only; Plan never writes;
// Run re-validates the plan and its fingerprints before doing anything.
type Engine struct {
	client    *Client
	catalog   *archive.Catalog
	manifest  EngineManifest
	build     archive.BuildInfo
	snapshot  string
	gates     archive.StageGates
	caps      archive.Capabilities
	writeCaps archive.Capabilities

	mu    sync.Mutex
	plans map[string]*planState

	closed atomic.Bool
}

var _ archive.Engine = (*Engine)(nil)

// OpenEngine starts the fixed worker, performs the verified Hello handshake,
// derives the deterministic build/snapshot identity and projects the live
// capabilities through the catalog and stage gates.
func OpenEngine(ctx context.Context, opts EngineOptions) (*Engine, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	client, err := Start(opts.WorkerPath, opts.ModuleDir)
	if err != nil {
		return nil, err
	}
	manifest, herr := client.Hello(ctx)
	if herr != nil {
		_ = client.Close()
		return nil, herr
	}
	build, berr := manifestBuildInfo(manifest)
	if berr != nil {
		_ = client.Close()
		return nil, berr
	}
	snapshot, serr := capabilitySnapshotID(build, manifest.Capabilities)
	if serr != nil {
		_ = client.Close()
		return nil, serr
	}
	gates := engineGates(opts.Gates)
	caps, cerr := projectCapabilities(manifest, build, snapshot, gates)
	if cerr != nil {
		_ = client.Close()
		return nil, cerr
	}
	planningGates := make(archive.StageGates, len(gates)+2)
	for gate, verified := range gates {
		planningGates[gate] = verified
	}
	// Create planning validates runtime codec/format availability without
	// publishing write capability: the write stage gates stay false until a
	// verified host write bridge exists.
	planningGates[archive.GateCreate] = true
	planningGates[archive.GateNativeExtension] = true
	writeCaps, werr := projectCapabilities(manifest, build, snapshot, planningGates)
	if werr != nil {
		_ = client.Close()
		return nil, werr
	}
	catalog := opts.Catalog
	if catalog == nil {
		catalog = archive.DefaultCatalog()
	}
	return &Engine{
		client: client, catalog: catalog, manifest: manifest, build: build, snapshot: snapshot,
		gates: gates, caps: caps, writeCaps: writeCaps, plans: make(map[string]*planState),
	}, nil
}

// engineGates returns the effective published gates. A nil map means the
// verified read checkpoint. Write gates are always forced off in this unit,
// regardless of caller input, because Run cannot execute a write.
func engineGates(passed archive.StageGates) archive.StageGates {
	out := make(archive.StageGates, len(passed)+1)
	if passed == nil {
		out[archive.GateRead] = true
	} else {
		for gate, verified := range passed {
			out[gate] = verified
		}
	}
	out[archive.GateExtractSafe] = false
	out[archive.GateCreate] = false
	out[archive.GateNativeExtension] = false
	return out
}

// Close closes the worker client. It is safe to call more than once.
func (e *Engine) Close() error {
	if e == nil {
		return nil
	}
	e.closed.Store(true)
	if e.client != nil {
		return e.client.Close()
	}
	return nil
}

func (e *Engine) closedError(stage string) *Error {
	if e != nil && e.closed.Load() {
		return &Error{Code: CodeClosed, Stage: stage, Message: "engine is closed", ExitCode: -1}
	}
	return nil
}

func contextError(stage, path string, err error) *Error {
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Code: CodeTimeout, Stage: stage, Path: path, Message: "operation timed out", ExitCode: -1}
	}
	return &Error{Code: CodeCancelled, Stage: stage, Path: path, Message: "operation cancelled", ExitCode: -1}
}

func (e *Engine) remember(id string, st *planState) {
	e.mu.Lock()
	if e.plans == nil {
		e.plans = make(map[string]*planState)
	}
	e.plans[id] = st
	e.mu.Unlock()
}

func (e *Engine) planState(id string) *planState {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.plans[id]
}

func (e *Engine) anyReadable() bool {
	for _, fc := range e.caps.Formats {
		if fc.Read {
			return true
		}
	}
	return false
}

func copyCapabilities(c archive.Capabilities) archive.Capabilities {
	out := c
	out.Formats = make([]archive.FormatCapability, len(c.Formats))
	for i, fc := range c.Formats {
		if fc.WriteCodecs != nil {
			fc.WriteCodecs = append([]archive.Codec{}, fc.WriteCodecs...)
		}
		if fc.WriteEncryption != nil {
			fc.WriteEncryption = append([]archive.EncryptionSupport{}, fc.WriteEncryption...)
		}
		out.Formats[i] = fc
	}
	return out
}

// Capabilities returns the cached capability projection from the verified
// handshake. It is constant for a given build/platform/stage; Plan and Run use
// the same snapshot identity.
func (e *Engine) Capabilities(ctx context.Context) (archive.Capabilities, error) {
	if err := e.closedError("capabilities"); err != nil {
		return archive.Capabilities{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return archive.Capabilities{}, contextError("capabilities", "", err)
	}
	return copyCapabilities(e.caps), nil
}

func listingToArchive(listing IndexedListing) (archive.ArchiveListing, *Error) {
	out := archive.ArchiveListing{Format: listing.Format}
	for _, item := range listing.Items {
		entry := item.Entry
		codec, _ := codecForEngineMethod(string(entry.Method))
		out.Entries = append(out.Entries, archive.Entry{
			Path: entry.Path, Directory: entry.Directory, Size: entry.Size, PackedSize: entry.PackedSize,
			Method: codec, Encrypted: entry.Encrypted, LinkTarget: entry.LinkTarget,
		})
	}
	return out, nil
}

// Inspect maps a real worker listing to the domain ArchiveListing. A non-empty
// legacy format hint is rejected as Unsupported instead of being ignored or
// guessed; unsafe paths remain visible in the listing and are rejected by Plan.
func (e *Engine) Inspect(ctx context.Context, source archive.ArchiveRef, opts archive.InspectOptions) (archive.ArchiveListing, error) {
	if err := e.closedError("inspect"); err != nil {
		return archive.ArchiveListing{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return archive.ArchiveListing{}, contextError("inspect", source.Path, err)
	}
	if err := source.Validate(); err != nil {
		return archive.ArchiveListing{}, archivePlanError("inspect", source.Path, err)
	}
	if opts.FormatHint != "" {
		return archive.ArchiveListing{}, formatHintUnsupported("inspect", source.Path)
	}
	if !e.anyReadable() {
		return archive.ArchiveListing{}, &Error{Code: CodeUnsupported, Stage: "inspect", Path: source.Path, Message: "no archive format is readable in the verified capability snapshot", ExitCode: -1}
	}
	src, rerr := resolveReadSource(source)
	if rerr != nil {
		return archive.ArchiveListing{}, rerr
	}
	listing, err := e.client.InspectIndexed(ctx, src, "")
	if err != nil {
		return archive.ArchiveListing{}, err
	}
	out, lerr := listingToArchive(listing)
	if lerr != nil {
		return archive.ArchiveListing{}, lerr
	}
	return out, nil
}

// Run executes a plan only after re-validating its content, build/snapshot and
// source/target fingerprints. Test runs on the real worker. Extract and Create
// have no safe host write bridge yet, so they always end as Unsupported with
// zero writes; no artifact or SafePaths list is fabricated.
func (e *Engine) Run(ctx context.Context, plan archive.OperationPlan, opts archive.RunOptions) (archive.RunResult, error) {
	if err := e.closedError("run"); err != nil {
		return archive.RunResult{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return archive.RunResult{Status: archive.RunCancelled, Warnings: copyWarnings(plan.Warnings)}, nil
	}
	path := firstSourcePath(plan)
	if err := plan.Validate(); err != nil {
		return archive.RunResult{}, archivePlanError("run", path, err)
	}
	if plan.PlanID != planDigest(plan) {
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: path, Message: "plan id does not match the plan content", ExitCode: -1}
	}
	if plan.SnapshotID != e.snapshot || plan.Build != e.build {
		return archive.RunResult{}, &Error{Code: CodePlanStale, Stage: "run", Path: path, Message: "plan is stale: engine build or capability snapshot changed; re-plan", ExitCode: -1}
	}
	switch plan.Operation {
	case archive.OperationTest, archive.OperationExtract:
		if err := plan.ValidateAgainst(e.caps); err != nil {
			return archive.RunResult{}, archivePlanError("run", path, err)
		}
	case archive.OperationCreate:
		if err := plan.ValidateAgainst(e.writeCaps); err != nil {
			return archive.RunResult{}, archivePlanError("run", plan.Target.Root, err)
		}
	default:
		return archive.RunResult{}, &Error{Code: CodeUnsupported, Stage: "run", Path: path, Message: fmt.Sprintf("operation %q is not available in this build", plan.Operation), ExitCode: -1}
	}
	if ferr := verifyPlanFingerprint(e, plan); ferr != nil {
		return archive.RunResult{}, ferr
	}
	switch plan.Operation {
	case archive.OperationTest:
		return e.runTest(ctx, plan, opts)
	case archive.OperationExtract:
		return archive.RunResult{}, unsupportedRun("extraction", plan)
	case archive.OperationCreate:
		return archive.RunResult{}, unsupportedRun("archive creation", plan)
	}
	return archive.RunResult{}, &Error{Code: CodeUnsupported, Stage: "run", Path: path, Message: "operation is not available in this build", ExitCode: -1}
}

func unsupportedRun(kind string, plan archive.OperationPlan) *Error {
	path := plan.Target.Root
	if path == "" {
		path = firstSourcePath(plan)
	}
	return &Error{
		Code: CodeUnsupported, Stage: "run", Path: path, ExitCode: -1,
		Message: kind + " is unavailable in this build: the host safe staging output bridge is not wired (stageDeferred); no files were written or published",
	}
}

func progressCounts(p Progress) (int64, int64, bool) {
	if p.Total > math.MaxInt64 || p.Completed > math.MaxInt64 {
		return 0, 0, false
	}
	done, total := int64(p.Completed), int64(p.Total)
	if total >= 0 && done > total {
		done = total
	}
	return done, total, true
}

// runTest runs the real worker Test, maps counts/failures/warnings and turns a
// cooperative cancellation into the normal RunCancelled result. Errors keep
// their structured code and never contain a password.
func (e *Engine) runTest(ctx context.Context, plan archive.OperationPlan, opts archive.RunOptions) (archive.RunResult, error) {
	ref := plan.Source.Archive
	if ref == nil {
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: plan.Target.Root, Message: "test plan has no archive source", ExitCode: -1}
	}
	src, err := NewFileSource(ref.Path)
	if err != nil {
		return archive.RunResult{}, &Error{Code: CodePlanStale, Stage: "run", Path: ref.Path, Message: "plan is stale: source archive is no longer readable (SourceChanged); re-plan", ExitCode: -1}
	}
	if opts.OnEvent != nil {
		for _, warning := range plan.Warnings {
			opts.OnEvent(archive.WarningEvent(warning.Code, warning.Message))
		}
	}
	var progress func(Progress)
	if opts.OnEvent != nil {
		progress = func(p Progress) {
			done, total, ok := progressCounts(p)
			if !ok {
				return
			}
			opts.OnEvent(archive.ProgressEvent(done, total))
		}
	}
	res, terr := e.client.Test(ctx, src, progress)
	if terr != nil {
		var ee *Error
		if errors.As(terr, &ee) && ee.Code == CodeCancelled {
			return archive.RunResult{Status: archive.RunCancelled, Warnings: copyWarnings(plan.Warnings)}, nil
		}
		if opts.OnEvent != nil {
			for _, f := range res.ItemFailures {
				fpath := f.Path
				if fpath == "" {
					fpath = ref.Path
				}
				opts.OnEvent(archive.ItemFailedEvent(fpath, "itemFailed", f.Message))
			}
		}
		return archive.RunResult{}, terr
	}
	var failures []archive.ItemFailure
	for _, f := range res.ItemFailures {
		fpath := f.Path
		if fpath == "" {
			fpath = ref.Path
		}
		failures = append(failures, archive.ItemFailure{Path: fpath, Code: "itemFailed", Message: f.Message})
	}
	if res.Failures > 0 && len(failures) == 0 {
		failures = append(failures, archive.ItemFailure{Path: ref.Path, Code: "testFailed", Message: fmt.Sprintf("the worker reported %d item failures", res.Failures)})
	}
	status := archive.RunCompleted
	if len(failures) > 0 {
		status = archive.RunCompletedWithFailures
	}
	result := archive.RunResult{
		Status: status, Files: res.Files, Directories: res.Folders, Failures: failures,
		Warnings: copyWarnings(plan.Warnings),
	}
	if verr := result.Validate(); verr != nil {
		return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: ref.Path, Message: "worker test result is inconsistent", ExitCode: -1}
	}
	if opts.OnEvent != nil {
		for _, f := range result.Failures {
			opts.OnEvent(archive.ItemFailedEvent(f.Path, f.Code, f.Message))
		}
	}
	return result, nil
}
