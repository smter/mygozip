package enginehost

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"mygozip/internal/archive"
	"mygozip/internal/safefs"
)

// runExtract executes an approved extraction plan in a private staging
// directory. Nothing is published until the worker receipt is closed and clean
// and the host has independently verified every staged entry against the fresh
// source index; every failure, cancellation or crash cleans the stage up.
func (e *Engine) runExtract(ctx context.Context, plan archive.OperationPlan, opts archive.RunOptions) (result archive.RunResult, err error) {
	ref := plan.Source.Archive
	if ref == nil {
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: plan.Target.Root, Message: "extract plan has no archive source", ExitCode: -1}
	}
	state := e.planState(plan.PlanID)
	if state == nil || state.listing == nil {
		return archive.RunResult{}, &Error{Code: CodePlanStale, Stage: "run", Path: ref.Path, Message: "plan is stale: the extract plan state is not available on this engine instance; re-plan", ExitCode: -1}
	}
	emitPlanWarnings(opts, plan.Warnings)
	if ctx.Err() != nil {
		return canceledRunResult(plan), nil
	}
	batchCtx, batchPrompter := withBatchPrompter(ctx)
	if batchPrompter != nil {
		defer batchPrompter.wipe()
	}
	raw, rerr := e.readSourceIndex(batchCtx, ref, state.listing)
	if rerr != nil {
		return writeInterrupted(ctx, plan, rerr)
	}
	if gerr := verifyGuardAgainstRaw(ref.Path, state.guard, plan.Target.Name, raw); gerr != nil {
		return archive.RunResult{}, gerr
	}
	container := plan.Target.Name
	approved, aerr := stagedApprovedEntries(state.guard, container)
	if aerr != nil {
		return archive.RunResult{}, aerr
	}
	if len(approved) == 0 && container == "" {
		res := archive.RunResult{Status: archive.RunCompleted, Warnings: copyWarnings(plan.Warnings)}
		if verr := res.Validate(); verr != nil {
			return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: ref.Path, Message: "empty extraction result is inconsistent", ExitCode: -1}
		}
		return res, nil
	}
	root, oerr := openWriteTarget(plan)
	if oerr != nil {
		return archive.RunResult{}, oerr
	}
	defer func() { _ = root.Close() }()
	mapping, leaves, merr := extractMapping(approved, container)
	if merr != nil {
		return archive.RunResult{}, merr
	}
	topNames := state.guard.topLevels
	if container != "" {
		topNames = []string{container}
	}
	if oerr := applyExtractOverwrite(root, plan.Target.Root, plan.Overwrite, mapping, topNames); oerr != nil {
		return archive.RunResult{}, oerr
	}
	stage, serr := root.Stage()
	if serr != nil {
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

	approvedEntries := make([]ApprovedEntry, 0, len(approved))
	for _, entry := range approved {
		approvedEntries = append(approvedEntries, ApprovedEntry{Index: entry.Index, Path: entry.Path, Kind: entry.Kind, LinkTarget: entry.LinkTarget})
	}
	expFiles, expFolders, expLinks := expectedExtractCounts(approved)
	rawByIndex := make(map[uint32]rawItem, len(raw.Items))
	for _, it := range raw.Items {
		rawByIndex[it.Index] = it
	}
	tree := &stagedTree{Entries: make(map[string]stagedEntry)}
	if len(approved) > 0 {
		sourcePath := ref.Path
		if len(ref.Volumes) > 0 {
			sourcePath = ref.Volumes[0]
		}
		src, ferr := NewFileSource(sourcePath)
		if ferr != nil {
			return archive.RunResult{}, &Error{Code: CodePlanStale, Stage: "run", Path: sourcePath, Message: "plan is stale: the archive source is no longer readable (SourceChanged); re-plan", ExitCode: -1}
		}
		writer, werr := e.startStageWriter(batchCtx, stage)
		if werr != nil {
			return writeInterrupted(ctx, plan, werr)
		}
		var sres StageResult
		var opErr error
		func() {
			defer writer.Close()
			sres, opErr = writer.ExtractApproved(batchCtx, ExtractApprovedInput{
				Source: src, StageIdentifier: stage.Identity(), Map: approvedEntries,
			}, progressEmitter(opts))
		}()
		emitItemFailures(opts, sres.ItemFailures, ref.Path)
		if opErr != nil {
			if ee := asEngineError(opErr, "run"); ee.Code == CodeCancelled {
				return canceledRunResult(plan), nil
			}
			return archive.RunResult{}, asEngineError(opErr, "run")
		}
		if sres.Outcome != StageOutcomeSuccess || sres.Receipt == nil {
			return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: ref.Path, Message: "the staged extraction returned no success receipt", ExitCode: -1}
		}
		receipt := sres.Receipt
		if receipt.Operation != "extractApproved" || receipt.StageIdentity != stage.Identity() ||
			receipt.Counts.Failures != 0 || len(sres.ItemFailures) != 0 ||
			receipt.Counts.Files != expFiles+expLinks || receipt.Counts.Folders != expFolders ||
			receipt.ApprovedItems != len(approved) || receipt.ApprovedFiles != expFiles ||
			receipt.ApprovedFolders != expFolders || receipt.ApprovedSymlinks != expLinks {
			return archive.RunResult{}, verificationError("verify", ref.Path, "the staged extraction receipt does not match the approved map")
		}
		if err := ctx.Err(); err != nil {
			return writeInterrupted(ctx, plan, err)
		}
		tree, err = listStagedTree(ctx, stage)
		if err != nil {
			return writeInterrupted(ctx, plan, err)
		}
		for _, entry := range approved {
			if entry.Kind != safefs.OutputFile {
				continue
			}
			listed, ok := tree.Entries[entry.Path.String()]
			if !ok {
				continue
			}
			digest, derr := digestStagedFile(ctx, stage, entry.Path)
			if derr != nil {
				return writeInterrupted(ctx, plan, derr)
			}
			if listed.Size != digest.Size {
				return archive.RunResult{}, verificationError("verify", entry.Path.String(), "the staged file size changed between listing and reading")
			}
			se := listed
			se.Size = digest.Size
			se.CRC32 = digest.CRC32
			tree.Entries[entry.Path.String()] = se
		}
		bytes, needArchiveTest, verr := verifyExtractTree(approved, rawByIndex, tree)
		if verr != nil {
			return archive.RunResult{}, verr
		}
		if needArchiveTest {
			if terr := e.verifySourceArchive(batchCtx, ref); terr != nil {
				return writeInterrupted(ctx, plan, terr)
			}
		}
		if err := ctx.Err(); err != nil {
			return writeInterrupted(ctx, plan, err)
		}
		cr, cerr := root.Commit(stage, mapping)
		if cerr != nil {
			res, path, ok := extractPartialResult(root, plan, leaves, tree, cr, cerr, opts)
			if !ok {
				return archive.RunResult{}, commitFailureError(cerr, path)
			}
			if verr := res.Validate(); verr != nil {
				return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: path, Message: "the partial extraction result is inconsistent", ExitCode: -1}
			}
			return res, nil
		}
		artifactPaths := extractArtifacts(plan.Target.Root, leaves)
		dirs := expFolders
		if container != "" {
			dirs++
		}
		res := archive.RunResult{
			Status: archive.RunCompleted, Files: expFiles + expLinks, Directories: dirs, Bytes: bytes,
			Artifacts: artifactPaths, Warnings: copyWarnings(plan.Warnings),
		}
		if verr := res.Validate(); verr != nil {
			return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: ref.Path, Message: "the extraction result is inconsistent", ExitCode: -1}
		}
		return res, nil
	}
	// A root-only archive stripped for Extract-To leaves an empty container
	// directory: there is no content to extract, only the container to publish.
	tree = &stagedTree{Entries: make(map[string]stagedEntry)}
	containerRel, perr := safefs.ParseRelativePath(container)
	if perr != nil {
		return archive.RunResult{}, invalidPlan("target container name is not a safe path segment")
	}
	if mkerr := stage.Mkdir(containerRel); mkerr != nil {
		return archive.RunResult{}, &Error{Code: CodeIO, Stage: "run", Path: plan.Target.Root, Message: "can't create the container directory in staging", ExitCode: -1}
	}
	if err := ctx.Err(); err != nil {
		return writeInterrupted(ctx, plan, err)
	}
	cr, cerr := root.Commit(stage, mapping)
	if cerr != nil {
		res, path, ok := extractPartialResult(root, plan, leaves, tree, cr, cerr, opts)
		if !ok {
			return archive.RunResult{}, commitFailureError(cerr, path)
		}
		if verr := res.Validate(); verr != nil {
			return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: path, Message: "the partial extraction result is inconsistent", ExitCode: -1}
		}
		return res, nil
	}
	res := archive.RunResult{Status: archive.RunCompleted, Directories: 1, Artifacts: extractArtifacts(plan.Target.Root, leaves), Warnings: copyWarnings(plan.Warnings)}
	if verr := res.Validate(); verr != nil {
		return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: ref.Path, Message: "the container extraction result is inconsistent", ExitCode: -1}
	}
	return res, nil
}

// expectedExtractCounts mirrors the writer's approved-map accounting: symlinks
// count as files, directories as directories.
func expectedExtractCounts(approved []guardedEntry) (files, folders, symlinks int) {
	for _, e := range approved {
		switch e.Kind {
		case safefs.OutputDir:
			folders++
		case safefs.OutputSymlink:
			symlinks++
		default:
			files++
		}
	}
	return files, folders, symlinks
}

// readSourceIndex reads the real source index with integrity metadata and
// requires it to match the index the plan was built from.
func (e *Engine) readSourceIndex(ctx context.Context, ref *archive.ArchiveRef, expected *IndexedListing) (rawListing, *Error) {
	paths := []string{ref.Path}
	if len(ref.Volumes) > 0 {
		paths = ref.Volumes
	}
	for _, path := range paths {
		if _, err := NewFileSource(path); err != nil {
			return rawListing{}, &Error{Code: CodePlanStale, Stage: "run", Path: path, Message: "plan is stale: an archive source is no longer readable (SourceChanged); re-plan", ExitCode: -1}
		}
	}
	src, err := NewFileSource(paths[0])
	if err != nil {
		return rawListing{}, &Error{Code: CodePlanStale, Stage: "run", Path: paths[0], Message: "plan is stale: the archive source is no longer readable (SourceChanged); re-plan", ExitCode: -1}
	}
	raw, ierr := e.client.inspectRaw(ctx, src)
	if ierr != nil {
		return rawListing{}, asEngineError(ierr, "inspect")
	}
	if expected != nil && !sameIndexedListing(expected, &raw.Listing) {
		return rawListing{}, &Error{Code: CodePlanStale, Stage: "run", Path: ref.Path, Message: "plan is stale: the archive index changed since planning (SourceChanged); re-plan", ExitCode: -1}
	}
	return raw, nil
}

// verifyGuardAgainstRaw rebuilds the path guard from the fresh real source
// index and requires it to equal the Plan-time guard after the same Extract-To
// top-level strip. Any difference means the source changed in a way the header
// fingerprint did not catch, so the plan is stale.
func verifyGuardAgainstRaw(refPath string, planned guardResult, container string, raw rawListing) *Error {
	items := make([]IndexedItem, 0, len(raw.Items))
	for _, it := range raw.Items {
		items = append(items, IndexedItem{Index: it.Index, Entry: archive.Entry{
			Path: it.Path, Directory: it.IsDirectory, Size: int64(it.Size), PackedSize: int64(it.PackedSize),
			Method: archive.Codec(it.Method), Encrypted: it.IsEncrypted, LinkTarget: it.LinkTarget,
		}})
	}
	fresh, gerr := guardEntries(items)
	if gerr != nil {
		return archivePlanError("run", refPath, gerr)
	}
	if container != "" && fresh.singleDir && !fresh.empty {
		fresh = stripTopLevel(fresh, fresh.singleName)
	}
	if !reflect.DeepEqual(planned, fresh) {
		return &Error{Code: CodePlanStale, Stage: "run", Path: refPath, Message: "plan is stale: the archive entry map changed since planning (SourceChanged); re-plan", ExitCode: -1}
	}
	return nil
}

// openWriteTarget opens (or, when the plan recorded an absent target root,
// creates) the real target directory handle and re-verifies its identity
// against the plan fingerprint before any staging happens.
func openWriteTarget(plan archive.OperationPlan) (*safefs.Root, *Error) {
	id, handle, terr := targetRootState(plan.Target.Root, false)
	if terr != nil {
		return nil, terr
	}
	if handle != nil {
		actual, ferr := buildFingerprint(plan.Operation, plan.Source.Archive, plan.Source.Inputs, plan.Target.Root, id, true)
		if ferr != nil {
			_ = handle.Close()
			return nil, ferr
		}
		if actual.digest() != plan.Source.Fingerprint {
			_ = handle.Close()
			return nil, &Error{Code: CodePlanStale, Stage: "run", Path: plan.Target.Root, Message: "plan is stale: the target root identity changed (SourceChanged); re-plan", ExitCode: -1}
		}
		return handle, nil
	}
	parent := filepath.Dir(plan.Target.Root)
	if info, perr := os.Stat(parent); perr != nil || !info.IsDir() {
		return nil, &Error{Code: CodeUnsafeTarget, Stage: "target", Path: plan.Target.Root, Message: "the target directory no longer has an existing real parent directory", ExitCode: -1}
	}
	root, oerr := safefs.OpenRoot(plan.Target.Root, safefs.RootOptions{Create: true})
	if oerr != nil {
		return nil, &Error{Code: CodeUnsafeTarget, Stage: "target", Path: plan.Target.Root, Message: "the target root can't be created as a real directory", ExitCode: -1}
	}
	return root, nil
}

// verifySourceArchive runs the real Core test over the source archive. It is
// the trusted fallback for entries whose format carries no per-entry CRC (TAR):
// sizes are compared per entry and the whole archive must test clean.
func (e *Engine) verifySourceArchive(ctx context.Context, ref *archive.ArchiveRef) error {
	path := ref.Path
	if len(ref.Volumes) > 0 {
		path = ref.Volumes[0]
	}
	src, err := NewFileSource(path)
	if err != nil {
		return &Error{Code: CodePlanStale, Stage: "run", Path: path, Message: "plan is stale: the archive source is no longer readable (SourceChanged); re-plan", ExitCode: -1}
	}
	res, terr := e.client.Test(ctx, src, nil)
	if terr != nil {
		if ee := asEngineError(terr, "verify"); ee.Code == CodeCancelled {
			return ee
		}
		return asEngineError(terr, "verify")
	}
	if res.Failures != 0 || len(res.ItemFailures) != 0 {
		return &Error{Code: CodeCorrupt, Stage: "verify", Path: path, Message: "the source archive failed the Core integrity verification before publication", ExitCode: -1}
	}
	return nil
}

func extractArtifacts(root string, leaves []mappingLeaf) []string {
	var out []string
	for _, leaf := range leaves {
		if leaf.Kind == safefs.OutputFile || leaf.Kind == safefs.OutputSymlink {
			out = append(out, finalTargetPath(root, leaf.Final))
		}
	}
	return out
}

// extractPartialResult reports a publication that stopped part way. It never
// pretends the batch was a transaction: only entries the commit actually
// published are listed as artifacts/counts and the failing entry is reported.
func extractPartialResult(root *safefs.Root, plan archive.OperationPlan, leaves []mappingLeaf, tree *stagedTree, cr safefs.CommitResult, cerr error, opts archive.RunOptions) (archive.RunResult, string, bool) {
	ee := commitFailureError(cerr, commitFailurePath(cerr, plan.Target.Root))
	published := make([]bool, len(leaves))
	fileOrd := 0
	linkTotal := 0
	for _, leaf := range leaves {
		if leaf.Kind == safefs.OutputSymlink {
			linkTotal++
		}
	}
	for i, leaf := range leaves {
		switch leaf.Kind {
		case safefs.OutputFile:
			if fileOrd < cr.Files {
				published[i] = true
			}
			fileOrd++
		case safefs.OutputSymlink:
			if cr.Links >= linkTotal {
				published[i] = true
			} else {
				if rel, perr := safefs.ParseRelativePath(leaf.Final); perr == nil {
					if existing, ierr := root.Inspect(rel); ierr == nil && existing.Kind == safefs.OutputSymlink {
						published[i] = true
					}
				}
			}
		}
	}
	any := cr.Files > 0 || cr.Links > 0 || cr.Dirs > 0
	artifacts := make([]string, 0, len(leaves))
	publishedLinks := 0
	var bytes int64
	for i, leaf := range leaves {
		if !published[i] {
			continue
		}
		artifacts = append(artifacts, finalTargetPath(plan.Target.Root, leaf.Final))
		if leaf.Kind == safefs.OutputSymlink {
			publishedLinks++
			continue
		}
		if se, ok := tree.Entries[leaf.Stage]; ok {
			bytes += se.Size
		}
	}
	if len(artifacts) > 0 {
		any = true
	}
	if !any {
		return archive.RunResult{}, ee.Path, false
	}
	failure := archive.ItemFailure{Path: ee.Path, Code: string(ee.Code), Message: ee.Message}
	res := archive.RunResult{
		Status: archive.RunCompletedWithFailures, Files: cr.Files + publishedLinks, Directories: cr.Dirs, Bytes: bytes,
		Artifacts: artifacts, Failures: []archive.ItemFailure{failure}, Warnings: copyWarnings(plan.Warnings),
	}
	return res, ee.Path, true
}

// writeInterrupted maps a phase error into the Run contract: a cooperative
// cancellation is a normal RunCancelled terminal result, a deadline is a
// structured Timeout error and any other error keeps its stable code.
func writeInterrupted(ctx context.Context, plan archive.OperationPlan, err error) (archive.RunResult, error) {
	if err == nil {
		return archive.RunResult{}, nil
	}
	var ee *Error
	if errors.As(err, &ee) && ee != nil {
		switch ee.Code {
		case CodeCancelled:
			return canceledRunResult(plan), nil
		case CodeTimeout:
			return archive.RunResult{}, ee
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return archive.RunResult{}, &Error{Code: CodeTimeout, Stage: "run", Path: firstSourcePath(plan), Message: "the operation timed out", ExitCode: -1}
	}
	if errors.Is(err, context.Canceled) || ctx.Err() != nil {
		return canceledRunResult(plan), nil
	}
	if ee != nil {
		return archive.RunResult{}, ee
	}
	return archive.RunResult{}, &Error{Code: CodeIO, Stage: "run", Path: firstSourcePath(plan), Message: "the operation failed while reading the staged output", ExitCode: -1}
}

func commitFailurePath(err error, rootPath string) string {
	var se *safefs.Error
	if errors.As(err, &se) && se != nil && se.Path != "" {
		if _, perr := safefs.ParseRelativePath(se.Path); perr == nil && !strings.HasPrefix(se.Path, ".mygozip-staging-") {
			return finalTargetPath(rootPath, se.Path)
		}
	}
	return rootPath
}

// commitFailureError maps a SafeFS publication failure to a stable host error
// without echoing staging internals.
func commitFailureError(err error, finalPath string) *Error {
	if err == nil {
		return nil
	}
	code := CodeIO
	msg := "the staged output could not be published"
	switch {
	case errors.Is(err, safefs.ErrExists):
		code, msg = CodeConflict, "the target already exists; it was not overwritten"
	case errors.Is(err, safefs.ErrPathChanged):
		code, msg = CodeConflict, "the target changed before it could be published; it was not overwritten"
	case errors.Is(err, safefs.ErrNotStaged), errors.Is(err, safefs.ErrStageMismatch), errors.Is(err, safefs.ErrInvalidMapping), errors.Is(err, safefs.ErrInvalidPath), errors.Is(err, safefs.ErrPathCollision):
		code, msg = CodeVerification, "the staged output did not match the approved mapping"
	case errors.Is(err, safefs.ErrUnsupported):
		code, msg = CodeUnsupported, "this entry kind is not supported for publication on this platform"
	case errors.Is(err, safefs.ErrClosed), errors.Is(err, safefs.ErrNotOwner):
		code, msg = CodeClosed, "the staging or target handle was closed before publication"
	}
	return &Error{Code: code, Stage: "commit", Path: finalPath, Message: msg, ExitCode: -1}
}
