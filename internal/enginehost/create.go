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
	expected, eerr := buildExpectedCreateTree(ctx, plan.Source.Inputs)
	if eerr != nil {
		if ee := asEngineError(eerr, "verify"); ee.Code == CodeCancelled {
			return canceledRunResult(plan), nil
		}
		return archive.RunResult{}, asEngineError(eerr, "verify")
	}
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
	stage, sterr := root.Stage()
	if sterr != nil {
		return archive.RunResult{}, &Error{Code: CodeIO, Stage: "run", Path: plan.Target.Root, Message: "can't create a private staging directory", ExitCode: -1}
	}
	defer func() {
		if stage == nil {
			return
		}
		cerr := cleanupStage(root, stage)
		if cerr == nil {
			return
		}
		warning := cleanupWarning()
		if err == nil {
			result.Warnings = append(result.Warnings, warning)
			emitPlanWarnings(opts, []archive.Warning{warning})
			return
		}
		var ee *Error
		if errors.As(err, &ee) && !strings.Contains(ee.Message, "staging cleanup failed") {
			cp := *ee
			cp.Message += "; staging cleanup failed"
			err = &cp
		}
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
	tree, terr := listStagedTree(ctx, stage)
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
	snapshotPath, cleanupSnapshot, digest, snapErr := snapshotStagedArchive(ctx, stage, rel)
	if snapErr != nil {
		return writeInterrupted(ctx, plan, snapErr)
	}
	defer func() {
		cerr := cleanupSnapshot()
		if cerr == nil {
			return
		}
		if err == nil {
			err = &Error{Code: CodeIO, Stage: "verify", Path: finalPath, Message: "the private verification snapshot could not be removed", ExitCode: -1}
			result = archive.RunResult{}
			return
		}
		var ee *Error
		if errors.As(err, &ee) && ee != nil && !strings.Contains(ee.Message, "verification snapshot") {
			cp := *ee
			cp.Message += "; verification snapshot cleanup failed"
			err = &cp
		}
	}()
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
		raw, readErr = reader.inspectRaw(batchCtx, src)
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
		Encrypted: encrypted,
	}
	if _, verr := verifyCreatedArchive(raw, test, spec); verr != nil {
		return archive.RunResult{}, verr
	}
	if cverr := e.verifyCreatedContent(batchCtx, snapshotPath, raw, expected, finalPath); cverr != nil {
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
