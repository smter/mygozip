package enginehost

import (
	"context"
	"errors"
	"fmt"
	"math"

	"mygozip/internal/archive"
	"mygozip/internal/safefs"
)

// Run executes a plan only after re-validating its content, build/snapshot and
// source/target fingerprints. Test runs on the real worker. Extract and Create
// are real staged writes only when the caller passed the verified write gate
// and this platform implements the safe staging bridge; the gate never skips
// the stage, verification or cleanup steps. Without the gate they stay
// Unsupported with zero writes.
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
	if rerr := e.sfxRejectOperation("run", plan.Operation); rerr != nil {
		return archive.RunResult{}, rerr
	}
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
	case archive.OperationTest, archive.OperationExtract, archive.OperationHash:
		if err := plan.ValidateAgainst(e.caps); err != nil {
			return archive.RunResult{}, archivePlanError("run", path, err)
		}
	case archive.OperationCreate:
		if err := plan.ValidateAgainst(e.writeCaps); err != nil {
			return archive.RunResult{}, archivePlanError("run", plan.Target.Root, err)
		}
	case archive.OperationModify:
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
		if !e.gates.Verified(archive.GateExtractSafe) {
			return archive.RunResult{}, unsupportedRun("extraction", plan)
		}
		if !e.stageLimits {
			return archive.RunResult{}, stageLimitsUnsupported("run", runFeaturePath(plan))
		}
		return e.runExtract(ctx, plan, opts)
	case archive.OperationCreate:
		profile, ok := e.catalog.FormatProfile(plan.Format)
		if !ok || !profile.Writable || !e.gates.Verified(profile.WriteGate) {
			return archive.RunResult{}, unsupportedRun("archive creation", plan)
		}
		if !e.stageLimits {
			return archive.RunResult{}, stageLimitsUnsupported("run", runFeaturePath(plan))
		}
		return e.runCreate(ctx, plan, opts)
	case archive.OperationHash:
		if !e.gates.Verified(archive.GateHash) {
			return archive.RunResult{}, unsupportedRun("hashing", plan)
		}
		return e.runHash(ctx, plan, opts)
	case archive.OperationModify:
		if !e.gates.Verified(archive.GateModify) {
			return archive.RunResult{}, unsupportedRun("archive modification", plan)
		}
		if !e.stageLimits {
			return archive.RunResult{}, stageLimitsUnsupported("run", runFeaturePath(plan))
		}
		return e.runUpdate(ctx, plan, opts)
	}
	return archive.RunResult{}, &Error{Code: CodeUnsupported, Stage: "run", Path: path, Message: "operation is not available in this build", ExitCode: -1}
}

func runFeaturePath(plan archive.OperationPlan) string {
	if plan.Target.Root != "" {
		return plan.Target.Root
	}
	return firstSourcePath(plan)
}

func unsupportedRun(kind string, plan archive.OperationPlan) *Error {
	path := plan.Target.Root
	if path == "" {
		path = firstSourcePath(plan)
	}
	return &Error{
		Code: CodeUnsupported, Stage: "run", Path: path, ExitCode: -1,
		Message: kind + " is unavailable in this build: the safe staging write bridge is not enabled (stageDeferred: the write gate is not verified or not implemented on this platform); no files were written or published",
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

func emitPlanWarnings(opts archive.RunOptions, warnings []archive.Warning) {
	if opts.OnEvent == nil {
		return
	}
	for _, warning := range warnings {
		opts.OnEvent(archive.WarningEvent(warning.Code, warning.Message))
	}
}

func progressEmitter(opts archive.RunOptions) func(Progress) {
	if opts.OnEvent == nil {
		return nil
	}
	return func(p Progress) {
		done, total, ok := progressCounts(p)
		if !ok {
			return
		}
		opts.OnEvent(archive.ProgressEvent(done, total))
	}
}

func emitItemFailures(opts archive.RunOptions, failures []ItemFailure, fallback string) {
	if opts.OnEvent == nil {
		return
	}
	for _, f := range failures {
		path := f.Path
		if path == "" {
			path = fallback
		}
		opts.OnEvent(archive.ItemFailedEvent(path, "itemFailed", f.Message))
	}
}

// canceledRunResult is the normal terminal outcome for a cooperative
// cancellation: no artifact was published.
func canceledRunResult(plan archive.OperationPlan) archive.RunResult {
	return archive.RunResult{Status: archive.RunCancelled, Warnings: copyWarnings(plan.Warnings)}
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
	emitPlanWarnings(opts, plan.Warnings)
	res, terr := e.client.Test(ctx, src, progressEmitter(opts))
	if terr != nil {
		var ee *Error
		if errors.As(terr, &ee) && ee.Code == CodeCancelled {
			return archive.RunResult{Status: archive.RunCancelled, Warnings: copyWarnings(plan.Warnings)}, nil
		}
		emitItemFailures(opts, res.ItemFailures, ref.Path)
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

func asEngineError(err error, stage string) *Error {
	if err == nil {
		return nil
	}
	var ee *Error
	if errors.As(err, &ee) && ee != nil {
		return ee
	}
	return &Error{Code: CodeEngineUnavailable, Stage: stage, Message: "the worker could not be used", ExitCode: -1}
}

// verifyWorkerBuild requires every worker spawned for staging, verification or
// publication to report the exact build and capability snapshot the Engine was
// opened with; a changed worker binary is never trusted for a write.
func (e *Engine) verifyWorkerBuild(m *EngineManifest, stage string) *Error {
	if m == nil {
		return &Error{Code: CodeEngineProtocol, Stage: stage, Message: "the worker has no verified manifest", ExitCode: -1}
	}
	build, err := manifestBuildInfo(*m)
	if err != nil {
		return &Error{Code: CodeEngineProtocol, Stage: stage, Message: "the worker build manifest is invalid", ExitCode: -1}
	}
	snapshot, serr := capabilitySnapshotID(build, m.Capabilities)
	if serr != nil {
		return &Error{Code: CodeEngineProtocol, Stage: stage, Message: "the worker capability snapshot is invalid", ExitCode: -1}
	}
	if build != e.build || snapshot != e.snapshot || e.manifest.Upstream != m.Upstream {
		return &Error{Code: CodeEngineProtocol, Stage: stage, Message: "the worker build does not match the engine's verified build; refusing to write", ExitCode: -1}
	}
	return nil
}

// startStageWriter spawns a fresh worker with the stage handle inherited before
// spawn and verifies its Hello manifest against the Engine build.
func (e *Engine) startStageWriter(ctx context.Context, stage *safefs.Stage) (*Client, *Error) {
	if e.workerPath == "" || e.moduleDir == "" {
		return nil, &Error{Code: CodeEngineUnavailable, Stage: "start", Message: "the engine has no worker path", ExitCode: -1}
	}
	c, err := startWithStageMode(e.workerPath, e.moduleDir, stage, e.mode)
	if err != nil {
		return nil, asEngineError(err, "start")
	}
	manifest, herr := c.Hello(ctx)
	if herr != nil {
		_ = c.Close()
		return nil, asEngineError(herr, "hello")
	}
	if merr := e.verifyWorkerBuild(&manifest, "hello"); merr != nil {
		_ = c.Close()
		return nil, merr
	}
	if !c.stageLimits {
		_ = c.Close()
		return nil, stageLimitsUnsupported("start", "")
	}
	return c, nil
}

// startReaderClient spawns a separate read-only worker used to verify a newly
// produced archive. It never receives a stage handle or a write request.
func (e *Engine) startReaderClient(ctx context.Context) (*Client, *Error) {
	if e.workerPath == "" || e.moduleDir == "" {
		return nil, &Error{Code: CodeEngineUnavailable, Stage: "start", Message: "the engine has no worker path", ExitCode: -1}
	}
	c, err := Start(e.workerPath, e.moduleDir)
	if err != nil {
		return nil, asEngineError(err, "start")
	}
	manifest, herr := c.Hello(ctx)
	if herr != nil {
		_ = c.Close()
		return nil, asEngineError(herr, "hello")
	}
	if merr := e.verifyWorkerBuild(&manifest, "hello"); merr != nil {
		_ = c.Close()
		return nil, merr
	}
	return c, nil
}
