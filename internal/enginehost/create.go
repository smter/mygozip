package enginehost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"

	"mygozip/internal/archive"
	"mygozip/internal/resourcebudget"
	"mygozip/internal/safefs"
)

// stagedDigest is the content digest of one staged or snapshot regular file.
type stagedDigest struct {
	Size   int64
	CRC32  uint32
	SHA256 string
}

// runCreate creates the archive in a private staging directory with the real
// Core, verifies the produced archive with a fresh reader client and only then
// publishes it through Root.Commit. Every failure, cancellation or crash
// cleans the stage up.
func (e *Engine) runCreate(ctx context.Context, plan archive.OperationPlan, opts archive.RunOptions) (result archive.RunResult, err error) {
	if plan.Source.Archive != nil || len(plan.Source.Inputs) == 0 || plan.Parameters == nil {
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: plan.Target.Root, Message: "create plan is incomplete", ExitCode: -1}
	}
	if verr := e.validateSingleStreamCreate(plan.Format, plan.Source.Inputs, plan.Target.Root, "run"); verr != nil {
		return archive.RunResult{}, verr
	}
	sel, serr := enginePropertiesFromPlan(e.catalog, plan)
	if serr != nil {
		return archive.RunResult{}, archivePlanError("run", plan.Target.Root, serr)
	}
	emitPlanWarnings(opts, plan.Warnings)
	if ctx.Err() != nil {
		return canceledRunResult(plan), nil
	}
	batchCtx, batchPrompter := withBatchPrompter(ctx)
	if batchPrompter != nil {
		defer batchPrompter.wipe()
	}
	root, oerr := openWriteTarget(plan)
	if oerr != nil {
		return archive.RunResult{}, oerr
	}
	defer func() { _ = root.Close() }()
	finalPath := finalTargetPath(plan.Target.Root, plan.Target.Name)
	overwrite, oerr := preflightCreateTarget(root, plan)
	if oerr != nil {
		return archive.RunResult{}, oerr
	}
	budget := e.runBudget()
	listingLimits := budget.listingLimitsPtr()
	expected, eerr := buildExpectedCreateTree(ctx, plan.Source.Inputs, listingLimits)
	if eerr != nil {
		if ee := asEngineError(eerr, "verify"); ee.Code == CodeCancelled {
			return canceledRunResult(plan), nil
		}
		return archive.RunResult{}, asEngineError(eerr, "verify")
	}
	inputSizes := make([]int64, 0, len(expected))
	for _, entry := range expected {
		if !entry.Directory {
			inputSizes = append(inputSizes, entry.Size)
		}
	}
	inputTotal, serr := resourcebudget.SumInputBytes(inputSizes)
	if serr != nil {
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: plan.Target.Root, Message: "create input sizes are invalid", ExitCode: -1}
	}
	ceilings, derr := budget.Create(inputTotal)
	if derr != nil {
		if errors.Is(derr, resourcebudget.ErrBudget) {
			return archive.RunResult{}, quotaErrorFromBudget("run", plan.Target.Root, derr)
		}
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: plan.Target.Root, Message: "the configured resource run policy is invalid", ExitCode: -1}
	}
	archiveLimits := ceilings.Archive
	verifyLimits := ceilings.Verify
	snapshotCap := ceilings.Snapshot.TotalBytes
	fc, ok := e.writeCaps.Format(plan.Format)
	if !ok || !fc.Write {
		return archive.RunResult{}, &Error{Code: CodeUnsupported, Stage: "run", Path: finalPath, Message: "the output format is not writable in the verified capability snapshot", ExitCode: -1}
	}
	if _, ok := e.catalog.FormatProfile(plan.Format); !ok {
		return archive.RunResult{}, &Error{Code: CodeUnsupported, Stage: "run", Path: finalPath, Message: "the output format has no verified profile", ExitCode: -1}
	}
	encryption := plan.Parameters.Encryption
	encrypted := (encryption.Mode != "" && encryption.Mode != archive.EncryptionNone) || encryption.EncryptHeaders
	rel, perr := safefs.ParseRelativePath(plan.Target.Name)
	if perr != nil {
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: finalPath, Message: "the output name is not a safe path segment", ExitCode: -1}
	}
	if verr := e.validateBrotliOutputName(plan.Format, plan.Target.Name, "run"); verr != nil {
		return archive.RunResult{}, verr
	}
	singleStream := e.singleStream(plan.Format)
	if singleStream {
		if rerr := e.remapSingleStreamExpected(expected, plan.Format, plan.Source.Inputs[0], plan.Target.Name); rerr != nil {
			return archive.RunResult{}, rerr
		}
	}
	stage, sterr := root.Stage()
	if sterr != nil {
		return archive.RunResult{}, &Error{Code: CodeIO, Stage: "run", Path: plan.Target.Root, Message: "can't create a private staging directory", ExitCode: -1}
	}
	defer func() {
		if stage == nil {
			return
		}
		cerr := cleanupStageForRun(root, stage)
		if cerr == nil {
			return
		}
		warning := cleanupWarning()
		if err == nil {
			result.Warnings = append(result.Warnings, warning)
			emitPlanWarnings(opts, []archive.Warning{warning})
			return
		}
		err = markCleanupIncomplete(err, "; staging cleanup failed")
	}()
	writer, werr := e.startStageWriter(batchCtx, stage)
	if werr != nil {
		return writeInterrupted(ctx, plan, werr)
	}
	properties := append([]archive.Property(nil), sel.Properties...)
	// Catalog resolution folds an automatic method choice into sel.Method but
	// only sends the level property; the low-level Core create API defaults a
	// bare level to Store (for example ZIP). Spell out the resolved method so
	// the engine writes the method the catalog and verification expect.
	if plan.Parameters.Codec == "" && sel.Method != archive.CodecStore {
		profile, ok := e.catalog.FormatProfile(plan.Format)
		if !ok {
			return archive.RunResult{}, &Error{Code: CodeUnsupported, Stage: "run", Path: finalPath, Message: "the output format has no verified profile", ExitCode: -1}
		}
		if profile.MethodKey != "" && !hasPropertyKey(properties, profile.MethodKey) {
			prop, perr := e.catalog.MethodProperty(plan.Format, sel.Method)
			if perr != nil {
				return archive.RunResult{}, &Error{Code: CodeUnsupported, Stage: "run", Path: finalPath, Message: "the resolved write method has no engine property in this build", ExitCode: -1}
			}
			properties = append(properties, prop)
		}
	}
	var sres StageResult
	var opErr error
	func() {
		defer writer.Close()
		sres, opErr = writer.CreateToStage(batchCtx, CreateToStageInput{
			StageIdentifier: stage.Identity(), OutputName: plan.Target.Name, Format: plan.Format,
			InputPaths: append([]string(nil), plan.Source.Inputs...), Properties: properties, NeedsPwd: encrypted,
			Limits: &archiveLimits,
		}, progressEmitter(opts))
	}()
	emitItemFailures(opts, sres.ItemFailures, finalPath)
	if opErr != nil {
		if ee := asEngineError(opErr, "run"); ee.Code == CodeCancelled {
			return canceledRunResult(plan), nil
		}
		return archive.RunResult{}, asEngineError(opErr, "run")
	}
	if sres.Outcome != StageOutcomeSuccess || sres.Receipt == nil {
		return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: finalPath, Message: "the staged creation returned no success receipt", ExitCode: -1}
	}
	receipt := sres.Receipt
	if receipt.Operation != "createToStage" || receipt.StageIdentity != stage.Identity() || receipt.StagedArchive != plan.Target.Name ||
		receipt.Counts.Failures != 0 || len(sres.ItemFailures) != 0 || receipt.ApprovedItems != 1 {
		return archive.RunResult{}, verificationError("verify", finalPath, "the staged creation receipt does not match the requested archive")
	}
	if err := ctx.Err(); err != nil {
		return writeInterrupted(ctx, plan, err)
	}
	tree, terr := listStagedTree(ctx, stage, listingLimits)
	if terr != nil {
		return writeInterrupted(ctx, plan, terr)
	}
	if len(tree.Entries) != 1 || tree.Files != 1 || tree.Dirs != 0 || tree.Links != 0 {
		return archive.RunResult{}, verificationError("verify", finalPath, "the staging tree does not contain exactly one produced archive file")
	}
	staged, ok := tree.Entries[plan.Target.Name]
	if !ok || staged.Kind != safefs.OutputFile {
		return archive.RunResult{}, verificationError("verify", finalPath, "the produced archive is missing from the staging tree")
	}
	entry, ierr := inspectStagedEntry(stage, rel)
	if ierr != nil {
		return writeInterrupted(ctx, plan, ierr)
	}
	if entry.Kind != safefs.OutputFile || entry.Size != staged.Size {
		return archive.RunResult{}, verificationError("verify", finalPath, "the produced archive entry does not match the staged tree listing")
	}
	snapshotPath, cleanupSnapshot, digest, snapErr := snapshotStagedArchive(ctx, stage, rel, snapshotCap)
	if snapErr != nil {
		return writeInterrupted(ctx, plan, snapErr)
	}
	defer func() {
		cerr := cleanupSnapshot()
		if cerr == nil {
			return
		}
		if err == nil {
			err = &Error{Code: CodeIO, Stage: "verify", Path: finalPath, Message: "the private verification snapshot could not be removed", ExitCode: -1, CleanupIncomplete: true}
			result = archive.RunResult{}
			return
		}
		err = markCleanupIncomplete(err, "; verification snapshot cleanup failed")
	}()
	// A raw single-stream archive's only entry name (and brotli's handler
	// detection) is derived from the archive file name. The fresh reader must
	// see the same base name as the final output, never a generic snapshot name.
	if filepath.Base(snapshotPath) != plan.Target.Name {
		named := filepath.Join(filepath.Dir(snapshotPath), plan.Target.Name)
		if rerr := os.Rename(snapshotPath, named); rerr != nil {
			return archive.RunResult{}, &Error{Code: CodeIO, Stage: "verify", Path: finalPath, Message: "the private verification snapshot could not be prepared", ExitCode: -1}
		}
		snapshotPath = named
	}
	if digest.Size != entry.Size {
		return archive.RunResult{}, verificationError("verify", finalPath, "the copied archive snapshot size differs from the staged archive")
	}
	snapDigest, hderr := digestPath(ctx, snapshotPath)
	if hderr != nil {
		return writeInterrupted(ctx, plan, hderr)
	}
	if snapDigest != digest {
		return archive.RunResult{}, verificationError("verify", finalPath, "the private verification snapshot differs from the staged archive")
	}
	reader, rerr := e.startReaderClient(batchCtx)
	if rerr != nil {
		return writeInterrupted(ctx, plan, rerr)
	}
	var raw rawListing
	var test TestResult
	var readErr error
	func() {
		defer reader.Close()
		src, ferr := NewFileSource(snapshotPath)
		if ferr != nil {
			readErr = ferr
			return
		}
		raw, readErr = reader.inspectRawLimited(batchCtx, src, listingLimits)
		if readErr != nil {
			return
		}
		test, readErr = reader.Test(batchCtx, src, progressEmitter(opts))
	}()
	if readErr != nil {
		return writeInterrupted(ctx, plan, redactPrivatePath(asEngineError(readErr, "verify"), snapshotPath, finalPath))
	}
	spec := createdArchiveSpec{
		Format: plan.Format, Expected: expected, Receipt: receipt.Counts,
		ExplicitCodec: plan.Parameters.Codec, AllowedCodecs: append([]archive.Codec(nil), fc.WriteCodecs...),
		Encrypted: encrypted, SingleStream: singleStream,
	}
	if _, verr := verifyCreatedArchive(raw, test, spec); verr != nil {
		return archive.RunResult{}, verr
	}
	if cverr := e.verifyCreatedContent(batchCtx, snapshotPath, raw, expected, finalPath, &verifyLimits, listingLimits); cverr != nil {
		return writeInterrupted(ctx, plan, cverr)
	}
	// Bind what was verified back to the staged bytes that will be published.
	afterSnap, hderr := digestPath(ctx, snapshotPath)
	if hderr != nil {
		return writeInterrupted(ctx, plan, hderr)
	}
	if afterSnap != digest {
		return archive.RunResult{}, verificationError("verify", finalPath, "the private verification snapshot changed during verification")
	}
	afterStage, sderr := digestStagedFile(ctx, stage, rel)
	if sderr != nil {
		return writeInterrupted(ctx, plan, sderr)
	}
	if afterStage != digest {
		return archive.RunResult{}, verificationError("verify", finalPath, "the staged archive changed during verification")
	}
	afterEntry, ierr := inspectStagedEntry(stage, rel)
	if ierr != nil {
		return writeInterrupted(ctx, plan, ierr)
	}
	if afterEntry.Kind != safefs.OutputFile || afterEntry.Identity != entry.Identity || afterEntry.Size != entry.Size {
		return archive.RunResult{}, verificationError("verify", finalPath, "the produced archive identity changed during verification")
	}
	if cerr := cleanupSnapshot(); cerr != nil {
		return archive.RunResult{}, &Error{Code: CodeIO, Stage: "verify", Path: finalPath, Message: "the private verification snapshot could not be removed", ExitCode: -1}
	}
	if err := ctx.Err(); err != nil {
		return writeInterrupted(ctx, plan, err)
	}
	mapping := []safefs.OutputMappingFile{{Path: rel, Kind: safefs.OutputFile, Overwrite: overwrite}}
	cr, cerr := root.Commit(stage, mapping)
	if cerr != nil {
		ee := commitFailureError(cerr, commitFailurePath(cerr, plan.Target.Root))
		published := cr.Files > 0
		if !published {
			published = finalFileMatches(ctx, root, plan.Target.Root, plan.Target.Name, digest)
		}
		if !published {
			return archive.RunResult{}, ee
		}
		res := archive.RunResult{
			Status: archive.RunCompletedWithFailures, Files: receipt.Counts.Files, Directories: receipt.Counts.Folders, Bytes: digest.Size,
			Artifacts: []string{finalPath},
			Failures:  []archive.ItemFailure{{Path: finalPath, Code: string(ee.Code), Message: ee.Message}},
			Warnings:  copyWarnings(plan.Warnings),
		}
		if verr := res.Validate(); verr != nil {
			return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: finalPath, Message: "the partial creation result is inconsistent", ExitCode: -1}
		}
		return res, nil
	}
	res := archive.RunResult{
		Status: archive.RunCompleted, Files: receipt.Counts.Files, Directories: receipt.Counts.Folders, Bytes: digest.Size,
		Artifacts: []string{finalPath}, Warnings: copyWarnings(plan.Warnings),
	}
	if verr := res.Validate(); verr != nil {
		return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: finalPath, Message: "the creation result is inconsistent", ExitCode: -1}
	}
	return res, nil
}

// preflightCreateTarget resolves the overwrite intent for the single output
// archive before any work happens. Ask refuses an existing target; Replace
// confirms the existing regular file's current identity; a missing target is
// always published no-replace.
func preflightCreateTarget(root *safefs.Root, plan archive.OperationPlan) (safefs.OverwriteIntent, *Error) {
	rel, err := safefs.ParseRelativePath(plan.Target.Name)
	if err != nil {
		return safefs.NoOverwrite(), &Error{Code: CodeInvalidRequest, Stage: "run", Path: finalTargetPath(plan.Target.Root, plan.Target.Name), Message: "the output name is not a safe path segment", ExitCode: -1}
	}
	finalPath := finalTargetPath(plan.Target.Root, plan.Target.Name)
	switch plan.Overwrite {
	case archive.OverwriteAsk, archive.OverwriteReplace:
	default:
		return safefs.NoOverwrite(), &Error{Code: CodeUnsupported, Stage: "run", Path: finalPath, Message: fmt.Sprintf("overwrite policy %q is not implemented in this build", plan.Overwrite), ExitCode: -1}
	}
	existing, ierr := root.Inspect(rel)
	switch {
	case ierr == nil:
		switch plan.Overwrite {
		case archive.OverwriteAsk:
			return safefs.NoOverwrite(), conflictFailure(finalPath, "the target archive already exists; confirm overwrite or choose a non-conflicting name")
		case archive.OverwriteReplace:
			if existing.Kind != safefs.OutputFile {
				return safefs.NoOverwrite(), conflictFailure(finalPath, "the target exists and is not a regular file; it was not overwritten")
			}
			return safefs.OverwriteConfirmed(existing.Identity), nil
		}
		return safefs.NoOverwrite(), nil
	case errors.Is(ierr, safefs.ErrNotFound):
		return safefs.NoOverwrite(), nil
	default:
		return safefs.NoOverwrite(), conflictFailure(finalPath, "the target path can not be inspected safely")
	}
}

// digestPath computes the size, CRC-32 and SHA-256 of a private regular file
// (a verification snapshot). It is only used on files the engine created.
func digestPath(ctx context.Context, path string) (stagedDigest, error) {
	f, err := os.Open(path)
	if err != nil {
		return stagedDigest{}, &Error{Code: CodeIO, Stage: "verify", Message: "can't open the private verification snapshot", ExitCode: -1}
	}
	defer f.Close()
	return digestReader(ctx, f, "the private verification snapshot")
}

func digestReader(ctx context.Context, r io.Reader, what string) (stagedDigest, error) {
	hCRC := crc32.NewIEEE()
	hSHA := sha256.New()
	buf := make([]byte, 64*1024)
	var size int64
	for {
		if err := ctx.Err(); err != nil {
			return stagedDigest{}, err
		}
		n, rerr := r.Read(buf)
		if n > 0 {
			hCRC.Write(buf[:n])
			hSHA.Write(buf[:n])
			size += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return stagedDigest{}, &Error{Code: CodeIO, Stage: "verify", Message: "can't read " + what, ExitCode: -1}
		}
	}
	return stagedDigest{Size: size, CRC32: hCRC.Sum32(), SHA256: hex.EncodeToString(hSHA.Sum(nil))}, nil
}

// finalFileMatches reports whether the final target path already names the
// staged archive bytes. It is used only after Commit returned an error, to
// report a post-rename close failure truthfully instead of claiming nothing
// was published.
func finalFileMatches(ctx context.Context, root *safefs.Root, rootPath, name string, want stagedDigest) bool {
	rel, err := safefs.ParseRelativePath(name)
	if err != nil {
		return false
	}
	existing, ierr := root.Inspect(rel)
	if ierr != nil || existing.Kind != safefs.OutputFile {
		return false
	}
	got, derr := digestPath(ctx, filepath.Join(rootPath, filepath.FromSlash(name)))
	if derr != nil {
		return false
	}
	return got == want
}

// hasPropertyKey reports whether an engine property with the given key is
// already present in a create property list.
func hasPropertyKey(properties []archive.Property, key string) bool {
	for _, prop := range properties {
		if prop.Key == key {
			return true
		}
	}
	return false
}

// archiveCatalog returns the engine's catalog or the default shared catalog.
func (e *Engine) archiveCatalog() *archive.Catalog {
	if e != nil && e.catalog != nil {
		return e.catalog
	}
	return archive.DefaultCatalog()
}

// singleStream reports the explicit catalog shape fact; it is never inferred
// from a format's method count or GUI grouping.
func (e *Engine) singleStream(format archive.Format) bool {
	return e.archiveCatalog().SingleStream(format)
}

// singleStreamStoresName reports whether a raw single-stream handler records
// the input basename itself (gzip); other raw handlers derive the entry name
// from the output archive name.
func (e *Engine) singleStreamStoresName(format archive.Format) bool {
	return e.archiveCatalog().SingleStreamStoresName(format)
}

// validateSingleStreamCreate enforces the raw single-file input shape before
// any worker or staging work: exactly one regular file, never a directory,
// symlink, special file or multiple inputs.
func (e *Engine) validateSingleStreamCreate(format archive.Format, inputs []string, targetRoot, stage string) *Error {
	if !e.singleStream(format) {
		return nil
	}
	if len(inputs) != 1 {
		return &Error{
			Code: CodeUnsupported, Stage: stage, Path: targetRoot, ExitCode: -1,
			Message: fmt.Sprintf("format %q creates a single-stream archive from exactly one regular file; multiple inputs are not supported", format),
		}
	}
	input := inputs[0]
	info, err := os.Lstat(input)
	if err != nil {
		code := CodeSourceUnavailable
		if stage == "run" {
			code = CodePlanStale
		}
		return &Error{Code: code, Stage: stage, Path: input, Message: "the single create input is unavailable", ExitCode: -1}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return &Error{Code: CodeUnsupported, Stage: stage, Path: input, Message: fmt.Sprintf("format %q creates a single-stream archive from one regular file; symbolic-link inputs are not supported", format), ExitCode: -1}
	}
	if !info.Mode().IsRegular() {
		kind := "non-regular input"
		if info.IsDir() {
			kind = "directory input"
		}
		return &Error{Code: CodeUnsupported, Stage: stage, Path: input, Message: fmt.Sprintf("format %q creates a single-stream archive from one regular file; %s is not supported", format, kind), ExitCode: -1}
	}
	return nil
}

// rawDerivedEntryName mirrors the Core single-stream default name derivation:
// strip the final dot-extension when its dot is not the first character (after
// trailing-space trimming), otherwise append '~'. It is used only for formats
// whose catalog truth says the input name is not stored.
func rawDerivedEntryName(outputName string) string {
	base := filepath.Base(outputName)
	if i := strings.LastIndexByte(base, '.'); i > 0 {
		return strings.TrimRight(base[:i], " ")
	}
	return strings.TrimRight(base, " ") + "~"
}

// rawStoredEntryName is the entry name a stored-name raw handler records: the
// original input basename (gzip FNAME).
func rawStoredEntryName(input string) string {
	return filepath.Base(input)
}

// remapSingleStreamExpected binds the single input tree to the actual entry
// name the produced archive will report: the stored input basename for gzip,
// or the output-derived name for raw handlers that do not store a name. The
// content hash and size remain those of the real input file.
func (e *Engine) remapSingleStreamExpected(expected map[string]expectedCreateEntry, format archive.Format, input, outputName string) *Error {
	if len(expected) != 1 {
		return &Error{Code: CodeUnsupported, Stage: "verify", Path: outputName, Message: "a single-stream create plan must have exactly one regular-file input", ExitCode: -1}
	}
	var oldPath string
	var entry expectedCreateEntry
	for path, value := range expected {
		oldPath, entry = path, value
	}
	if entry.Directory || entry.LinkTarget != "" {
		return &Error{Code: CodeUnsupported, Stage: "verify", Path: outputName, Message: "a single-stream create plan must have exactly one regular-file input", ExitCode: -1}
	}
	var newPath string
	if e.singleStreamStoresName(format) {
		newPath = rawStoredEntryName(input)
	} else {
		newPath = rawDerivedEntryName(outputName)
	}
	if newPath == oldPath {
		return nil
	}
	if _, err := safefs.ParseRelativePath(newPath); err != nil {
		return &Error{Code: CodeUnsupported, Stage: "verify", Path: outputName, Message: "the derived single-stream entry name is not a safe relative path in this build", ExitCode: -1}
	}
	delete(expected, oldPath)
	entry.Path = newPath
	expected[newPath] = entry
	return nil
}

// formatRuntimeExtensions returns the live handler extension tokens for format
// from the verified worker manifest, lowercased without leading dots.
func (e *Engine) formatRuntimeExtensions(format archive.Format) []string {
	var out []string
	if e == nil {
		return out
	}
	for _, rf := range e.manifest.Capabilities.Formats {
		f, ok := archive.FormatForRuntimeName(rf.Name)
		if !ok || f != format {
			continue
		}
		for _, ext := range rf.Extensions {
			ext = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ext), "."))
			if ext != "" {
				out = append(out, ext)
			}
		}
		break
	}
	return out
}

// validateBrotliOutputName enforces a live extension for the only raw format
// whose stream has no magic signature: brotli. A brotli archive without a
// recognised extension cannot be reopened even by the same Core, so Plan
// rejects it instead of silently renaming the output; no guessed extension is
// ever used when the live handler reports none. The other seven raw formats
// carry magic signatures and accept custom names (the actual derived entry
// name is verified by content).
func (e *Engine) validateBrotliOutputName(format archive.Format, name, stage string) *Error {
	if format != archive.FormatBrotli {
		return nil
	}
	exts := e.formatRuntimeExtensions(format)
	if len(exts) == 0 {
		return &Error{
			Code: CodeUnsupported, Stage: stage, Path: name, ExitCode: -1,
			Message: "brotli raw streams have no magic signature and the live handler reports no recognised extension; the output name cannot be verified as reopenable and was not renamed",
		}
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(filepath.Base(name)), "."))
	if ext != "" {
		for _, allowed := range exts {
			if ext == allowed {
				return nil
			}
		}
	}
	return &Error{
		Code: CodeUnsupported, Stage: stage, Path: name, ExitCode: -1,
		Message: fmt.Sprintf("brotli raw streams have no magic signature; the output name must end with a live handler extension (%s) so the archive can be verified and reopened; the name was not renamed", strings.Join(exts, ", ")),
	}
}
