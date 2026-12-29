package sfxruntime

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/enginehost"
	"mygozip/internal/safefs"
)

// runner holds the per-run state. It is created by Run and never shared.
type runner struct {
	o               Options
	lang            string
	ui              UI
	ts              *tempSession
	engine          Engine
	prompter        *passwordPrompter
	cleanupWarnings []string
	notes           []string
}

type outcome int

const (
	outcomeDone outcome = iota
	outcomeChooseAnother
	outcomeCancelled
)

func withDefaults(opts Options) (Options, error) {
	if opts.SelfPath == "" {
		exe, err := os.Executable()
		if err != nil {
			return opts, newError(CodeSelfInvalid, "can't locate the executable", err)
		}
		opts.SelfPath = exe
	}
	if opts.UI == nil {
		return opts, newError(CodeInvalidRequest, "a UI is required", nil)
	}
	if opts.OpenEngine == nil {
		return opts, newError(CodeInvalidRequest, "an engine opener is required", nil)
	}
	if opts.Language == "" {
		opts.Language = "en"
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.ProcessID == 0 {
		opts.ProcessID = os.Getpid()
	}
	if opts.ProcessAlive == nil {
		opts.ProcessAlive = platformProcessAlive
	}
	return opts, nil
}

// Run executes one SFX extraction: verify self, verify embedded resources,
// create the private temp directory, materialize the runtime, open the
// SFX-only engine, materialize and verify the payload, inspect the archive
// (7z and the four allowed methods only), ask for the target, plan with Ask,
// ask on conflict, run the SafeFS staged extraction, show the result and clean
// up. It never executes extracted content, never opens it automatically and
// never writes persistent app data or the registry.
func Run(ctx context.Context, opts Options) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	o, err := withDefaults(opts)
	if err != nil {
		return Result{Status: StatusFailed}, err
	}
	r := &runner{o: o, lang: o.Language, ui: o.UI}
	return r.run(ctx)
}

func (r *runner) run(ctx context.Context) (res Result, err error) {
	res = Result{Status: StatusFailed}
	defer func() {
		r.closeEngine()
		if r.ts != nil {
			r.cleanupWarnings = append(r.cleanupWarnings, r.ts.cleanup()...)
			r.ts = nil
		}
		if r.prompter != nil {
			r.prompter.wipe()
		}
		res.CleanupWarnings = append(res.CleanupWarnings, r.cleanupWarnings...)
		res.Notes = append(res.Notes, r.notes...)
		if err != nil && IsCancelled(err) {
			// A cancellation is a normal terminal outcome, never an error dialog
			// and never a clean success.
			res.Status = StatusCancelled
			err = nil
		}
		if err != nil {
			r.ui.ShowError(ctx, errorInfo(r.lang, err))
			return
		}
		r.ui.ShowResult(ctx, resultInfo(res, r.lang))
	}()
	res, err = r.execute(ctx)
	return res, err
}

func (r *runner) closeEngine() {
	if r.engine != nil {
		_ = r.engine.Close()
		r.engine = nil
	}
}

func (r *runner) execute(ctx context.Context) (Result, error) {
	res := Result{Status: StatusFailed}
	self, err := openSelf(r.o.SelfPath)
	if err != nil {
		return res, err
	}
	defer self.Close()
	res.SourcePath = self.path
	r.notes = append(r.notes, text(r.lang, "ui.certPresent"))
	if !self.container.HasEmbeddedCertificate() {
		r.notes[len(r.notes)-1] = text(r.lang, "ui.certAbsent")
	}
	r.ui.Progress(ProgressInfo{Phase: "verify", Message: text(r.lang, "phase.verify"), Total: -1})
	rt, err := verifyEmbedded(r.o.Embedded, self.manifest)
	if err != nil {
		return res, err
	}
	if !r.o.DisableSingleton {
		release, serr := platformAcquireSingleton(singletonKey(self))
		if serr != nil {
			return res, newError(CodeAlreadyRunning, "this SFX is already running", serr)
		}
		defer release()
	}
	tempRoot := r.o.TempRoot
	if tempRoot == "" {
		tempRoot, err = platformTempRoot()
		if err != nil {
			return res, newError(CodeTempUnavailable, "can't resolve the OS temp directory", err)
		}
	}
	tempRoot, err = filepath.Abs(tempRoot)
	if err != nil {
		return res, newError(CodeTempUnavailable, "can't resolve the temp root", err)
	}
	if fi, serr := os.Stat(tempRoot); serr != nil || !fi.IsDir() {
		return res, newError(CodeTempUnavailable, "the temp root is unavailable", serr)
	}
	procStart, err := platformProcessStart(r.o.ProcessID)
	if err != nil {
		return res, newError(CodeTempUnavailable, "can't read the process start time", err)
	}
	ownerSID, err := platformCurrentUserSID()
	if err != nil {
		return res, newError(CodeTempUnavailable, "can't read the current user identity", err)
	}
	now := r.o.Now()
	if !r.o.DisableStaleSweep {
		r.notes = append(r.notes, sweepStale(tempRoot, ownerSID, "", r.o.ProcessAlive, r.lang)...)
	}
	var ts *tempSession
	for attempt := 0; attempt < 4; attempt++ {
		runID, iderr := newRunID()
		if iderr != nil {
			return res, newError(CodeTempUnavailable, "can't generate a run id", iderr)
		}
		ts, err = createTempSession(tempRoot, self, rt, runID, now, r.o.ProcessID, procStart, ownerSID, r.lang)
		if err == nil {
			break
		}
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return res, err
	}
	if ts == nil {
		return res, newError(CodeTempUnavailable, "can't allocate a private temp directory", nil)
	}
	r.ts = ts

	r.ui.Progress(ProgressInfo{Phase: "prepare", Message: text(r.lang, "phase.prepare"), Total: -1})
	for _, f := range rt.files {
		ff, oerr := r.o.Embedded.Open(f.Name)
		if oerr != nil {
			return res, newError(CodeResourceMismatch, "an embedded resource disappeared: "+f.Name, oerr)
		}
		_, werr := ts.writeStream(RuntimeDirName+"/"+f.Name, ff, int64(f.Size), f.SHA256)
		_ = ff.Close()
		if werr != nil {
			return res, werr
		}
	}
	if _, werr := ts.writeStream(RuntimeDirName+"/"+EngineBuildFileName, bytes.NewReader(rt.engineBuildJSON), int64(len(rt.engineBuildJSON)), sha256Hex(rt.engineBuildJSON)); werr != nil {
		return res, werr
	}

	moduleDir := filepath.Join(ts.path, RuntimeDirName)
	workerPath := filepath.Join(moduleDir, rt.workerName)
	if !filepath.IsAbs(workerPath) || !filepath.IsAbs(moduleDir) {
		return res, newError(CodeEngineUnavailable, "the runtime paths are not absolute", nil)
	}
	if _, ok := absInside(ts.path, workerPath); !ok {
		return res, newError(CodeEngineUnavailable, "the worker path escapes the private runtime", nil)
	}
	if _, ok := absInside(ts.path, moduleDir); !ok {
		return res, newError(CodeEngineUnavailable, "the module directory escapes the private runtime", nil)
	}
	r.ui.Progress(ProgressInfo{Phase: "engine", Message: text(r.lang, "phase.engine"), Total: -1})
	engine, oerr := r.o.OpenEngine(ctx, workerPath, moduleDir)
	if oerr != nil {
		return res, newError(CodeEngineUnavailable, "can't start the extraction engine", oerr)
	}
	r.engine = engine
	caps, cerr := engine.Capabilities(ctx)
	if cerr != nil {
		return res, newError(CodeEngineUnavailable, "can't read the engine capabilities", cerr)
	}
	if !caps.SupportsSafeExtract || !format7zReadable(caps) {
		return res, newError(CodeExtractionUnavailable, "safe 7z extraction is not available in this engine", nil)
	}

	stem, err := safeStem(self.path)
	if err != nil {
		return res, err
	}
	payloadName := stem + ".7z"
	payloadPath := filepath.Join(ts.path, payloadName)
	if _, ok := absInside(ts.path, payloadPath); !ok {
		return res, newError(CodeTempInsecure, "the payload path escapes the private runtime", nil)
	}
	r.ui.Progress(ProgressInfo{Phase: "prepare", Message: text(r.lang, "phase.prepare"), Total: -1})
	if _, werr := ts.writeStream(payloadName, self.container.PayloadReader(), int64(self.manifest.Payload.Size), self.manifest.Payload.SHA256); werr != nil {
		return res, newError(CodePayloadMismatch, "the archive payload could not be materialized and verified", werr)
	}

	r.prompter = newPasswordPrompter(r.ui)
	pctx := enginehost.WithPrompter(ctx, r.prompter)
	info := ArchiveInfo{
		Name:                filepath.Base(self.path),
		TargetArch:          string(self.manifest.TargetArch),
		Format:              self.manifest.Format,
		PayloadSize:         self.manifest.Payload.Size,
		EntryCount:          -1,
		EmbeddedCertificate: self.container.HasEmbeddedCertificate(),
	}
	listing, ierr := r.inspect(pctx, payloadPath)
	if ierr != nil {
		return res, ierr
	}
	if listing.Format != archive.Format7z {
		return res, newError(CodeUnsupportedPayload, "the payload is not a 7z archive", nil)
	}
	for _, e := range listing.Entries {
		if err := validateWindowsRelativePath(e.Path); err != nil {
			return res, newError(CodeUnsafeName, "an archive entry name is not a safe Windows name: "+e.Path, err)
		}
	}
	if merr := checkSfxMethods(listing); merr != nil {
		return res, merr
	}
	info.EntryCount = len(listing.Entries)
	info.Encrypted = anyEncrypted(listing)

	defaultDir := filepath.Dir(self.path)
	for {
		if ctx.Err() != nil {
			return cancelled(res), nil
		}
		r.ui.Progress(ProgressInfo{Phase: "target", Message: text(r.lang, "phase.target"), Total: -1})
		targetDir, terr := r.ui.ChooseTarget(ctx, TargetRequest{Info: info, DefaultDir: defaultDir})
		if terr != nil {
			if IsCancelled(terr) || ctx.Err() != nil {
				return cancelled(res), nil
			}
			return res, newError(CodeInvalidRequest, "the target prompt failed", terr)
		}
		targetDir, verr := validateTargetDir(targetDir)
		if verr != nil {
			return res, verr
		}
		res.TargetDir = targetDir
		out, oerr := r.extractAt(pctx, payloadPath, targetDir, &res)
		if oerr != nil {
			if IsCancelled(oerr) || ctx.Err() != nil {
				return cancelled(res), nil
			}
			return res, oerr
		}
		switch out {
		case outcomeChooseAnother:
			continue
		case outcomeCancelled:
			return cancelled(res), nil
		default:
			return res, nil
		}
	}
}

func cancelled(res Result) Result {
	res.Status = StatusCancelled
	return res
}

// inspect runs the read-only Inspect, retrying on a rejected password until the
// user cancels or a different error occurs.
func (r *runner) inspect(pctx context.Context, payloadPath string) (archive.ArchiveListing, error) {
	for {
		listing, err := r.engine.Inspect(pctx, archive.ArchiveRef{Path: payloadPath}, archive.InspectOptions{})
		if err == nil {
			return listing, nil
		}
		if r.handleWrongPassword(err) {
			continue
		}
		if r.prompter != nil && r.prompter.userCancelled() {
			return archive.ArchiveListing{}, ErrCancelled
		}
		if IsCancelled(err) || pctx.Err() != nil {
			return archive.ArchiveListing{}, ErrCancelled
		}
		return archive.ArchiveListing{}, mapEngineError(err)
	}
}

// handleWrongPassword clears the cached password when the worker rejected it,
// so the next prompt asks again.
func (r *runner) handleWrongPassword(err error) bool {
	var ee *enginehost.Error
	if !errors.As(err, &ee) || ee == nil {
		return false
	}
	if ee.Code != enginehost.CodeWrongPassword && ee.Code != enginehost.CodeWrongPasswordUnknown {
		return false
	}
	if r.prompter != nil {
		r.prompter.clearCache()
	}
	return true
}

func (r *runner) planExtract(pctx context.Context, payloadPath, targetDir string, overwrite archive.OverwritePolicy) (archive.OperationPlan, error) {
	ref := archive.ArchiveRef{Path: payloadPath}
	req := archive.Request{
		Operation: archive.OperationExtract,
		Archive:   &ref,
		TargetDir: targetDir,
		Layout:    archive.ExtractSmart,
		Overwrite: overwrite,
	}
	for {
		plan, err := r.engine.Plan(pctx, req)
		if err == nil {
			if plan.Operation != archive.OperationExtract || plan.Format != archive.Format7z {
				return archive.OperationPlan{}, newError(CodeUnsupportedPayload, "the engine planned a non-7z or non-extract operation", nil)
			}
			return plan, nil
		}
		if r.handleWrongPassword(err) {
			continue
		}
		if r.prompter != nil && r.prompter.userCancelled() {
			return archive.OperationPlan{}, ErrCancelled
		}
		if IsCancelled(err) || pctx.Err() != nil {
			return archive.OperationPlan{}, ErrCancelled
		}
		return archive.OperationPlan{}, mapEngineError(err)
	}
}

func (r *runner) runExtract(pctx context.Context, plan archive.OperationPlan) (archive.RunResult, error) {
	r.ui.Progress(ProgressInfo{Phase: "extract", Message: text(r.lang, "phase.extract"), Total: -1})
	opts := archive.RunOptions{OnEvent: func(ev archive.Event) {
		switch ev.Kind {
		case archive.EventProgress:
			r.ui.Progress(ProgressInfo{Phase: "extract", Message: text(r.lang, "phase.extract"), Done: ev.Done, Total: ev.Total})
		case archive.EventWarning:
			r.ui.Progress(ProgressInfo{Phase: "extract", Message: ev.Message, Total: -1})
		}
	}}
	return r.engine.Run(pctx, plan, opts)
}

// extractAt plans with Ask, asks on top-level conflicts, re-plans with Replace
// only when the user explicitly chooses it, runs the staged extraction and
// handles rejected passwords and run-time identity conflicts.
func (r *runner) extractAt(pctx context.Context, payloadPath, targetDir string, res *Result) (outcome, error) {
	plan, err := r.planExtract(pctx, payloadPath, targetDir, archive.OverwriteAsk)
	if err != nil {
		return outcomeDone, err
	}
	if names := conflictNames(plan.Warnings); len(names) > 0 {
		choice, cerr := r.askConflict(pctx, targetDir, names, false)
		if cerr != nil {
			return outcomeDone, cerr
		}
		switch choice {
		case ConflictCancel:
			return outcomeCancelled, nil
		case ConflictChooseAnotherFolder:
			return outcomeChooseAnother, nil
		case ConflictReplace:
			plan, err = r.planExtract(pctx, payloadPath, targetDir, archive.OverwriteReplace)
			if err != nil {
				return outcomeDone, err
			}
		}
	}
	for {
		if pctx.Err() != nil {
			return outcomeCancelled, nil
		}
		runRes, rerr := r.runExtract(pctx, plan)
		if rerr == nil {
			applyRunResult(res, runRes, targetDir)
			return outcomeDone, nil
		}
		if r.handleWrongPassword(rerr) {
			plan, err = r.planExtract(pctx, payloadPath, targetDir, plan.Overwrite)
			if err != nil {
				return outcomeDone, err
			}
			continue
		}
		if r.prompter != nil && r.prompter.userCancelled() {
			return outcomeCancelled, nil
		}
		if isEngineCode(rerr, enginehost.CodeConflict) {
			choice, cerr := r.askConflict(pctx, targetDir, nil, true)
			if cerr != nil {
				return outcomeDone, cerr
			}
			switch choice {
			case ConflictCancel:
				return outcomeCancelled, nil
			case ConflictChooseAnotherFolder:
				return outcomeChooseAnother, nil
			case ConflictReplace:
				plan, err = r.planExtract(pctx, payloadPath, targetDir, archive.OverwriteReplace)
				if err != nil {
					return outcomeDone, err
				}
				continue
			}
		}
		if IsCancelled(rerr) || pctx.Err() != nil {
			return outcomeCancelled, nil
		}
		return outcomeDone, mapEngineError(rerr)
	}
}

func (r *runner) askConflict(ctx context.Context, targetDir string, names []string, nested bool) (ConflictChoice, error) {
	msg := text(r.lang, "ui.conflictMessage", strings.Join(names, ", "))
	if nested || len(names) == 0 {
		msg = text(r.lang, "ui.conflictChanged")
	}
	choice, err := r.ui.AskConflict(ctx, ConflictInfo{TargetDir: targetDir, Names: names, Message: msg, Nested: nested})
	if err != nil {
		if IsCancelled(err) || ctx.Err() != nil {
			return ConflictCancel, nil
		}
		return ConflictChooseAnotherFolder, err
	}
	return choice, nil
}

func applyRunResult(res *Result, runRes archive.RunResult, targetDir string) {
	res.Status = string(runRes.Status)
	res.TargetDir = targetDir
	res.Files = runRes.Files
	res.Directories = runRes.Directories
	res.Bytes = runRes.Bytes
	res.Artifacts = append([]string(nil), runRes.Artifacts...)
	res.Failures = append([]archive.ItemFailure(nil), runRes.Failures...)
	for _, w := range runRes.Warnings {
		if w.Message != "" {
			res.Warnings = append(res.Warnings, w.Code+": "+w.Message)
		} else {
			res.Warnings = append(res.Warnings, w.Code)
		}
	}
}

func conflictNames(warnings []archive.Warning) []string {
	var names []string
	for _, w := range warnings {
		if w.Code != "targetExists" {
			continue
		}
		if i := strings.IndexByte(w.Message, '"'); i >= 0 {
			if j := strings.IndexByte(w.Message[i+1:], '"'); j >= 0 {
				names = append(names, w.Message[i+1:i+1+j])
				continue
			}
		}
		names = append(names, w.Message)
	}
	return names
}

func anyEncrypted(l archive.ArchiveListing) bool {
	for _, e := range l.Entries {
		if e.Encrypted {
			return true
		}
	}
	return false
}

// checkSfxMethods enforces the SFX method set from the specification: the
// payload must be a real 7z archive whose entries use only Copy, LZMA, LZMA2
// or PPMd (empty method for directories/empty entries is allowed).
func checkSfxMethods(l archive.ArchiveListing) error {
	if l.Format != archive.Format7z {
		return newError(CodeUnsupportedPayload, "the payload is not a 7z archive", nil)
	}
	for _, e := range l.Entries {
		if e.Method == "" {
			continue
		}
		switch e.Method {
		case archive.CodecStore, archive.CodecLZMA, archive.CodecLZMA2, archive.CodecPPMd:
		default:
			return newError(CodeUnsupportedPayload, "the 7z payload uses a method outside the SFX set", nil)
		}
	}
	return nil
}

func validateTargetDir(dir string) (string, error) {
	if dir == "" {
		return "", newError(CodeUnsafeTarget, "the target folder is empty", nil)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", newError(CodeUnsafeTarget, "can't resolve the target folder", err)
	}
	abs = filepath.Clean(abs)
	root, oerr := safefs.OpenRoot(abs, safefs.RootOptions{})
	if oerr != nil {
		return "", newError(CodeUnsafeTarget, "the target folder is not an existing real directory", oerr)
	}
	_ = root.Close()
	return abs, nil
}

func isEngineCode(err error, code enginehost.ErrorCode) bool {
	var ee *enginehost.Error
	return errors.As(err, &ee) && ee != nil && ee.Code == code
}

func mapEngineError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ErrCancelled
	}
	var ee *enginehost.Error
	if errors.As(err, &ee) && ee != nil {
		switch ee.Code {
		case enginehost.CodeCancelled, enginehost.CodePromptFailed:
			return ErrCancelled
		case enginehost.CodeConflict:
			return newError(CodeConflict, "the target changed or conflicts; nothing was overwritten", err)
		case enginehost.CodeUnsupported:
			return newError(CodeExtractionUnavailable, "the engine does not support this operation", err)
		case enginehost.CodeUnsafeTarget, enginehost.CodePlanStale:
			return newError(CodeUnsafeTarget, "the target or source changed; nothing was overwritten", err)
		case enginehost.CodeQuotaExceeded:
			return newError(CodeIO, "the extraction exceeded the resource budget", err)
		case enginehost.CodeTimeout:
			return newError(CodeIO, "the extraction timed out", err)
		default:
			return newError(CodeIO, "the extraction engine failed", err)
		}
	}
	return newError(CodeIO, "the extraction engine failed", err)
}

func codeOf(err error) string {
	var e *Error
	if errors.As(err, &e) && e != nil && e.Code != "" {
		return e.Code
	}
	if IsCancelled(err) {
		return CodeCancelled
	}
	return CodeIO
}

func localized(lang, code string) string {
	if _, ok := messages["error."+code]; ok {
		return text(lang, "error."+code)
	}
	return text(lang, "error.Unknown")
}

func errorInfo(lang string, err error) ErrorInfo {
	code := codeOf(err)
	info := ErrorInfo{Code: code, Message: localized(lang, code)}
	var e *Error
	if errors.As(err, &e) && e != nil && e.Err != nil {
		detail := e.Err.Error()
		if len(detail) > 400 {
			detail = detail[:400]
		}
		info.Details = append(info.Details, detail)
	}
	return info
}

func resultInfo(res Result, lang string) ResultInfo {
	info := ResultInfo{
		Status:          res.Status,
		TargetDir:       res.TargetDir,
		Files:           res.Files,
		Directories:     res.Directories,
		Bytes:           res.Bytes,
		Artifacts:       append([]string(nil), res.Artifacts...),
		Failures:        append([]archive.ItemFailure(nil), res.Failures...),
		Warnings:        append([]string(nil), res.Warnings...),
		CleanupWarnings: append([]string(nil), res.CleanupWarnings...),
		Notes:           append([]string(nil), res.Notes...),
		SourcePath:      res.SourcePath,
	}
	return info
}
