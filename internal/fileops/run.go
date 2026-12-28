package fileops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"

	"mygozip/internal/safefs"
)

// copyChunkSize is the streaming granularity for copy and progress checks.
const copyChunkSize = 64 * 1024

// Run executes a plan after explicit confirmation. Every mutation requires a
// Confirmation issued by [Plan.Confirm]; a zero value or a confirmation issued
// for a different plan is rejected before any filesystem access.
//
// A zero-valued or malformed plan never authorizes a run: without a usable
// Confirmation it fails with ErrConfirmationRequired or ErrConfirmationMismatch,
// and a token matching such a plan fails validation with ErrInvalidRequest.
//
// Run revalidates target root identity, target conflicts, and source snapshots
// before writing. It never silently overwrites or merges: ConflictAsk refuses
// unresolved conflicts, ConflictSkip leaves them untouched, and ConflictReplace
// requires an identity confirmation for every replaced regular file. On error
// or cancellation, Result reports per-item published/removed counts, leftover
// source paths, and a joined error; published target entries are never rolled
// back or presented as a transaction.
func (s *Service) Run(ctx context.Context, plan *Plan, confirm Confirmation, opts RunOptions) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var res Result
	if plan == nil {
		return res, invalidf("nil plan")
	}
	res.Op = plan.req.Op
	if !confirm.ok {
		return res, fmt.Errorf("%w: %s requires a Confirmation from Plan.Confirm", ErrConfirmationRequired, res.Op)
	}
	if confirm.plan != plan.id {
		return res, fmt.Errorf("%w: confirmation belongs to another plan", ErrConfirmationMismatch)
	}
	if err := plan.validate(); err != nil {
		return res, err
	}
	if err := ctx.Err(); err != nil {
		res.Canceled = true
		return res, err
	}
	if plan.req.Op == OpTrash && !s.trashAvailable() {
		return res, unsupportedf("trash adapter is not configured; trash never falls back to permanent deletion")
	}

	confirmed := make(map[string]safefs.FileIdentity, len(confirm.repl))
	if len(confirm.repl) > 0 && plan.req.Conflict != ConflictReplace {
		return res, fmt.Errorf("%w: only replace plans take replacement confirmations", ErrConfirmationMismatch)
	}
	for _, r := range confirm.repl {
		if r.Target == "" || r.Identity == (safefs.FileIdentity{}) {
			return res, fmt.Errorf("%w: replacement confirmation is incomplete", ErrConfirmationMismatch)
		}
		if _, dup := confirmed[r.Target]; dup {
			return res, fmt.Errorf("%w: duplicate replacement confirmation for %q", ErrConfirmationMismatch, r.Target)
		}
		matched := false
		for _, c := range plan.conflicts {
			if c.Target == r.Target && c.Identity == r.Identity && c.Replaceable {
				matched = true
				break
			}
		}
		if !matched {
			return res, fmt.Errorf("%w: replacement for %q does not match a replaceable planned conflict", ErrConfirmationMismatch, r.Target)
		}
		confirmed[r.Target] = r.Identity
	}

	var root *safefs.Root
	if plan.needsTarget() {
		r, err := safefs.OpenRoot(plan.rootDir, safefs.RootOptions{})
		if err != nil {
			return res, staleCause("open target directory %q", err, plan.rootDir)
		}
		defer r.Close()
		if r.Identity() != plan.rootID {
			return res, fmt.Errorf("%w: target directory %q identity changed since the plan", ErrPlanStale, plan.rootDir)
		}
		root = r
	}

	replace := make(map[string]safefs.FileIdentity)
	skip := make([]bool, len(plan.items))
	if root != nil {
		var pending []Conflict
		usedConfirmed := make(map[string]bool)
		for i := range plan.items {
			if err := ctx.Err(); err != nil {
				res.Canceled = true
				return res, err
			}
			item := &plan.items[i]
			info, ierr := root.Inspect(item.targetPath)
			switch {
			case ierr == nil:
				c := currentConflict(plan, item, info)
				switch plan.req.Conflict {
				case ConflictAsk:
					pending = append(pending, c)
				case ConflictSkip:
					skip[i] = true
				case ConflictReplace:
					want, ok := confirmed[item.targetAbs]
					if !ok {
						pending = append(pending, c)
						continue
					}
					if info.Identity != want {
						return res, fmt.Errorf("%w: target %q changed identity since it was confirmed", ErrPlanStale, item.targetAbs)
					}
					if !c.Replaceable {
						pending = append(pending, c)
						continue
					}
					replace[item.targetAbs] = want
					usedConfirmed[item.targetAbs] = true
				}
			case errors.Is(ierr, safefs.ErrNotFound):
				if plan.req.Conflict == ConflictReplace {
					if _, ok := confirmed[item.targetAbs]; ok {
						return res, fmt.Errorf("%w: confirmed target %q no longer exists", ErrPlanStale, item.targetAbs)
					}
				}
			default:
				return res, staleCause("inspect target %q", ierr, item.targetAbs)
			}
		}
		if len(pending) > 0 {
			return res, &ConflictError{Conflicts: pending}
		}
		for target := range confirmed {
			if !usedConfirmed[target] {
				return res, fmt.Errorf("%w: confirmed target %q is not present as a conflict", ErrPlanStale, target)
			}
		}
	}

	// Preflight every source snapshot before any write so a changed source
	// cannot result in a partially written batch without warning.
	for i := range plan.items {
		item := &plan.items[i]
		if item.snap == nil || skip[i] {
			continue
		}
		if err := ctx.Err(); err != nil {
			res.Canceled = true
			return res, err
		}
		if err := item.snap.validate(ctx); err != nil {
			if isContextError(err) {
				res.Canceled = true
				return res, err
			}
			return res, fmt.Errorf("fileops: preflight source %q: %w", item.sourceAbs, err)
		}
	}

	res.Items = make([]ItemResult, len(plan.items))
	for i := range plan.items {
		item := &plan.items[i]
		res.Items[i] = ItemResult{Source: item.sourceAbs, Target: item.targetAbs}
		if err := ctx.Err(); err != nil {
			res.Items[i].Status = StatusCanceled
			res.Items[i].Err = err
			res.Canceled = true
			continue
		}
		if skip[i] {
			res.Items[i].Status = StatusSkipped
			continue
		}
		if item.snap != nil {
			if err := item.snap.validate(ctx); err != nil {
				res.Items[i].Err = err
				if isContextError(err) {
					res.Items[i].Status = StatusCanceled
					res.Canceled = true
				} else {
					res.Items[i].Status = StatusFailed
				}
				continue
			}
		}
		emit := func(p Progress) {
			if opts.Progress == nil {
				return
			}
			p.Op = plan.req.Op
			p.ItemIndex = i
			p.ItemCount = len(plan.items)
			opts.Progress(p)
		}
		skipped, err := s.executeItem(ctx, root, plan, item, replace, &res.Items[i], emit, opts.afterPublish)
		if skipped {
			res.Items[i].Status = StatusSkipped
			res.Items[i].Err = nil
			continue
		}
		finishItem(&res.Items[i], err)
		if res.Items[i].Status == StatusCanceled || isContextError(err) {
			res.Canceled = true
		}
	}

	var errs []error
	for i := range res.Items {
		if res.Items[i].Err != nil {
			errs = append(errs, res.Items[i].Err)
		}
	}
	if res.Canceled {
		if cerr := ctx.Err(); cerr != nil {
			errs = append(errs, cerr)
		}
	}
	if len(errs) > 0 {
		return res, errors.Join(errs...)
	}
	return res, nil
}

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func finishItem(res *ItemResult, err error) {
	res.Err = err
	if err == nil {
		res.Status = StatusDone
		return
	}
	if isContextError(err) {
		res.Status = StatusCanceled
		return
	}
	if res.Published.Files+res.Published.Dirs+res.Published.Links > 0 ||
		res.Removed.Files+res.Removed.Dirs+res.Removed.Links+res.Removed.Other > 0 {
		res.Status = StatusPartial
		return
	}
	res.Status = StatusFailed
}

func (s *Service) executeItem(ctx context.Context, root *safefs.Root, plan *Plan, item *planItem, replace map[string]safefs.FileIdentity, res *ItemResult, emit func(Progress), afterPublish func()) (bool, error) {
	switch plan.req.Op {
	case OpCreateDir, OpCreateFile:
		return s.runCreate(ctx, root, plan, item, replace, res, emit)
	case OpCopy, OpMove, OpRename:
		return s.runTransfer(ctx, root, plan, item, replace, res, emit, afterPublish)
	case OpTrash:
		return s.runTrash(ctx, plan, item, res, emit)
	case OpDeletePermanent:
		return s.runDelete(ctx, plan, item, res, emit)
	default:
		return false, unsupportedf("operation %d", plan.req.Op)
	}
}

func replaceableFor(op Op, item *planItem) bool {
	switch op {
	case OpCreateFile:
		return true
	case OpCopy, OpMove, OpRename:
		return item.snap != nil && len(item.snap.entries) > 0 && item.snap.entries[0].kind == safefs.OutputFile
	default:
		return false
	}
}

func currentConflict(plan *Plan, item *planItem, info safefs.Existing) Conflict {
	return Conflict{
		Source:      item.sourceAbs,
		Target:      item.targetAbs,
		Kind:        info.Kind,
		Identity:    info.Identity,
		Replaceable: replaceableFor(plan.req.Op, item) && info.Kind == safefs.OutputFile,
	}
}

// preCommitTarget rechecks the top-level target immediately before Commit and
// applies the plan's conflict policy to entries that appeared or changed after
// the global preflight.
func preCommitTarget(root *safefs.Root, plan *Plan, item *planItem, replace map[string]safefs.FileIdentity) (*safefs.FileIdentity, bool, error) {
	info, err := root.Inspect(item.targetPath)
	switch {
	case err == nil:
		c := currentConflict(plan, item, info)
		switch plan.req.Conflict {
		case ConflictAsk:
			return nil, false, &ConflictError{Conflicts: []Conflict{c}}
		case ConflictSkip:
			return nil, true, nil
		case ConflictReplace:
			want, ok := replace[item.targetAbs]
			if !ok {
				return nil, false, &ConflictError{Conflicts: []Conflict{c}}
			}
			if info.Identity != want {
				return nil, false, fmt.Errorf("%w: target %q changed identity during the run", ErrPlanStale, item.targetAbs)
			}
			if !c.Replaceable {
				return nil, false, &ConflictError{Conflicts: []Conflict{c}}
			}
			return &want, false, nil
		default:
			return nil, false, invalidf("unknown conflict policy %d", plan.req.Conflict)
		}
	case errors.Is(err, safefs.ErrNotFound):
		if plan.req.Conflict == ConflictReplace {
			if _, ok := replace[item.targetAbs]; ok {
				return nil, false, fmt.Errorf("%w: confirmed target %q disappeared during the run", ErrPlanStale, item.targetAbs)
			}
		}
		return nil, false, nil
	default:
		return nil, false, staleCause("inspect target %q", err, item.targetAbs)
	}
}

func commitError(err error) error {
	switch {
	case errors.Is(err, safefs.ErrExists):
		return fmt.Errorf("%w: target appeared during publish: %w", ErrConflict, err)
	case errors.Is(err, safefs.ErrPathChanged):
		return fmt.Errorf("%w: target changed during publish: %w", ErrPlanStale, err)
	case errors.Is(err, safefs.ErrUnsupported):
		return fmt.Errorf("%w: %w", ErrUnsupported, err)
	default:
		return fmt.Errorf("fileops: publish staged content: %w", err)
	}
}

func newStageCleanup(root *safefs.Root, stage *safefs.Stage) (cleanup func() error, done *bool) {
	cleaned := false
	cleanup = func() error {
		if cleaned {
			return nil
		}
		_, cerr := root.Cleanup(stage)
		if cerr != nil {
			return fmt.Errorf("fileops: cleanup staging directory: %w", cerr)
		}
		cleaned = true
		return nil
	}
	return cleanup, &cleaned
}

func (s *Service) runCreate(ctx context.Context, root *safefs.Root, plan *Plan, item *planItem, replace map[string]safefs.FileIdentity, res *ItemResult, emit func(Progress)) (bool, error) {
	rel, err := safefs.ParseRelativePath(item.targetRel)
	if err != nil {
		return false, fmt.Errorf("%w: invalid target name %q: %w", ErrInvalidRequest, item.targetRel, err)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	emit(Progress{Target: item.targetAbs, Phase: PhasePrepare, EntriesTotal: 1})
	stage, err := root.Stage()
	if err != nil {
		return false, fmt.Errorf("fileops: create staging directory: %w", err)
	}
	cleanup, cleaned := newStageCleanup(root, stage)
	defer func() {
		if !*cleaned {
			_ = cleanup()
		}
	}()
	if plan.req.Op == OpCreateDir {
		if err := stage.Mkdir(rel); err != nil {
			return false, joinCleanup(fmt.Errorf("fileops: stage directory %q: %w", item.targetRel, err), cleanup)
		}
	} else {
		f, err := stage.OpenWrite(rel)
		if err != nil {
			return false, joinCleanup(fmt.Errorf("fileops: stage file %q: %w", item.targetRel, err), cleanup)
		}
		if err := f.Close(); err != nil {
			return false, joinCleanup(fmt.Errorf("fileops: close staged file %q: %w", item.targetRel, err), cleanup)
		}
	}
	overwrite, skip, err := preCommitTarget(root, plan, item, replace)
	if err != nil {
		return false, joinCleanup(err, cleanup)
	}
	if skip {
		if cerr := cleanup(); cerr != nil {
			return false, cerr
		}
		return true, nil
	}
	mapping := append([]safefs.OutputMappingFile(nil), item.mapping...)
	if overwrite != nil {
		if mapping[0].Kind != safefs.OutputFile {
			return false, joinCleanup(invalidf("internal: replace target for non-file %q", item.targetAbs), cleanup)
		}
		mapping[0].Overwrite = safefs.OverwriteConfirmed(*overwrite)
	}
	if err := ctx.Err(); err != nil {
		return false, joinCleanup(err, cleanup)
	}
	emit(Progress{Target: item.targetAbs, Phase: PhasePublish, EntriesTotal: 1, EntriesDone: 1})
	if err := ctx.Err(); err != nil {
		return false, joinCleanup(err, cleanup)
	}
	commitRes, cerr := root.Commit(stage, mapping)
	res.Published = Published{Files: commitRes.Files, Dirs: commitRes.Dirs, Links: commitRes.Links}
	if cerr != nil {
		return false, joinCleanup(commitError(cerr), cleanup)
	}
	if err := cleanup(); err != nil {
		return false, err
	}
	emit(Progress{Target: item.targetAbs, Phase: PhaseDone, EntriesTotal: 1, EntriesDone: 1})
	return false, nil
}

func copyFileChunks(ctx context.Context, src *sourceFile, dst *safefs.StageFile, buf []byte, bytesDone *int64, progress func(int64)) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, rerr := src.f.Read(buf)
		if n > 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			nw, werr := dst.Write(buf[:n])
			if werr != nil {
				return fmt.Errorf("fileops: stage file write: %w", werr)
			}
			if nw != n {
				return fmt.Errorf("fileops: stage file short write: %w", io.ErrShortWrite)
			}
			*bytesDone += int64(n)
			if progress != nil {
				progress(*bytesDone)
			}
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return src.snap.changed(src.entry.rel, "read: %v", rerr)
		}
	}
}

func (s *Service) runTransfer(ctx context.Context, root *safefs.Root, plan *Plan, item *planItem, replace map[string]safefs.FileIdentity, res *ItemResult, emit func(Progress), afterPublish func()) (bool, error) {
	snap := item.snap
	if snap == nil {
		return false, invalidf("internal: missing source snapshot for %q", item.sourceAbs)
	}
	totalEntries := len(snap.entries)
	totalBytes := snap.bytes
	emit(Progress{Source: snap.abs, Target: item.targetAbs, Phase: PhasePrepare, BytesTotal: totalBytes, EntriesTotal: totalEntries})
	stage, err := root.Stage()
	if err != nil {
		return false, fmt.Errorf("fileops: create staging directory: %w", err)
	}
	cleanup, cleaned := newStageCleanup(root, stage)
	defer func() {
		if !*cleaned {
			_ = cleanup()
		}
	}()
	srcRoot, err := snap.openRoot()
	if err != nil {
		return false, joinCleanup(err, cleanup)
	}
	defer srcRoot.Close()

	var bytesDone int64
	entriesDone := 0
	buf := make([]byte, copyChunkSize)
	for idx := range snap.entries {
		if err := ctx.Err(); err != nil {
			return false, joinCleanup(err, cleanup)
		}
		e := &snap.entries[idx]
		suffix := strings.TrimPrefix(e.rel, snap.base)
		targetRel := item.targetRel + suffix
		rel, perr := safefs.ParseRelativePath(targetRel)
		if perr != nil {
			return false, joinCleanup(fmt.Errorf("%w: target path for %q is invalid: %w", ErrInvalidRequest, snap.absPath(e.rel), perr), cleanup)
		}
		switch e.kind {
		case safefs.OutputDir:
			if err := snap.validateEntry(ctx, srcRoot, e); err != nil {
				return false, joinCleanup(err, cleanup)
			}
			if err := stage.Mkdir(rel); err != nil {
				return false, joinCleanup(fmt.Errorf("fileops: stage directory %q: %w", targetRel, err), cleanup)
			}
			entriesDone++
			emit(Progress{Source: snap.abs, Target: item.targetAbs, Phase: PhaseCopy, BytesDone: bytesDone, BytesTotal: totalBytes, EntriesDone: entriesDone, EntriesTotal: totalEntries})
		case safefs.OutputSymlink:
			if err := snap.validateEntry(ctx, srcRoot, e); err != nil {
				return false, joinCleanup(err, cleanup)
			}
			if err := stage.Symlink(rel, e.linkTarget); err != nil {
				if errors.Is(err, safefs.ErrUnsupported) {
					return false, joinCleanup(fmt.Errorf("%w: staging symbolic link %q is not supported on this platform: %w", ErrUnsupported, targetRel, err), cleanup)
				}
				return false, joinCleanup(fmt.Errorf("fileops: stage symbolic link %q: %w", targetRel, err), cleanup)
			}
			entriesDone++
			emit(Progress{Source: snap.abs, Target: item.targetAbs, Phase: PhaseCopy, BytesDone: bytesDone, BytesTotal: totalBytes, EntriesDone: entriesDone, EntriesTotal: totalEntries})
		case safefs.OutputFile:
			sf, oerr := snap.openRegular(srcRoot, e)
			if oerr != nil {
				return false, joinCleanup(oerr, cleanup)
			}
			sfHandle, serr := stage.OpenWrite(rel)
			if serr != nil {
				sf.close()
				return false, joinCleanup(fmt.Errorf("fileops: stage file %q: %w", targetRel, serr), cleanup)
			}
			copyErr := copyFileChunks(ctx, sf, sfHandle, buf, &bytesDone, func(bytesDone int64) {
				emit(Progress{Source: snap.abs, Target: item.targetAbs, Phase: PhaseCopy, BytesDone: bytesDone, BytesTotal: totalBytes, EntriesDone: entriesDone, EntriesTotal: totalEntries})
			})
			if copyErr == nil {
				copyErr = sf.recheck()
			}
			if copyErr != nil {
				_ = sfHandle.Abort()
				sf.close()
				return false, joinCleanup(copyErr, cleanup)
			}
			if cerr := sfHandle.Close(); cerr != nil {
				sf.close()
				return false, joinCleanup(fmt.Errorf("fileops: close staged file %q: %w", targetRel, cerr), cleanup)
			}
			sf.close()
			entriesDone++
			emit(Progress{Source: snap.abs, Target: item.targetAbs, Phase: PhaseCopy, BytesDone: bytesDone, BytesTotal: totalBytes, EntriesDone: entriesDone, EntriesTotal: totalEntries})
		default:
			return false, joinCleanup(unsupportedf("source entry %q is not a regular file, directory, or symbolic link", snap.absPath(e.rel)), cleanup)
		}
	}
	if err := snap.validate(ctx); err != nil {
		return false, joinCleanup(err, cleanup)
	}
	overwrite, skip, err := preCommitTarget(root, plan, item, replace)
	if err != nil {
		return false, joinCleanup(err, cleanup)
	}
	if skip {
		if cerr := cleanup(); cerr != nil {
			return false, cerr
		}
		return true, nil
	}
	mapping := append([]safefs.OutputMappingFile(nil), item.mapping...)
	if overwrite != nil {
		if mapping[0].Kind != safefs.OutputFile {
			return false, joinCleanup(invalidf("internal: replace target for non-file %q", item.targetAbs), cleanup)
		}
		mapping[0].Overwrite = safefs.OverwriteConfirmed(*overwrite)
	}
	if err := ctx.Err(); err != nil {
		return false, joinCleanup(err, cleanup)
	}
	emit(Progress{Source: snap.abs, Target: item.targetAbs, Phase: PhasePublish, BytesDone: bytesDone, BytesTotal: totalBytes, EntriesDone: totalEntries, EntriesTotal: totalEntries})
	if err := ctx.Err(); err != nil {
		return false, joinCleanup(err, cleanup)
	}
	commitRes, cerr := root.Commit(stage, mapping)
	res.Published = Published{Files: commitRes.Files, Dirs: commitRes.Dirs, Links: commitRes.Links}
	if cerr != nil {
		return false, joinCleanup(commitError(cerr), cleanup)
	}
	if afterPublish != nil {
		afterPublish()
	}
	if err := cleanup(); err != nil {
		return false, err
	}
	if plan.req.Op == OpMove || plan.req.Op == OpRename {
		if err := ctx.Err(); err != nil {
			res.Leftovers = snap.allAbsPaths()
			return false, err
		}
		removed, leftovers, rerr := removeSnapshot(ctx, snap, func(removed Removed, done int) {
			emit(Progress{Source: snap.abs, Target: item.targetAbs, Phase: PhaseRemoveSource, BytesDone: bytesDone, BytesTotal: totalBytes, EntriesDone: done, EntriesTotal: totalEntries})
		})
		res.Removed = removed
		res.Leftovers = leftovers
		if rerr != nil {
			return false, rerr
		}
	}
	emit(Progress{Source: snap.abs, Target: item.targetAbs, Phase: PhaseDone, BytesDone: bytesDone, BytesTotal: totalBytes, EntriesDone: totalEntries, EntriesTotal: totalEntries})
	return false, nil
}

func (s *Service) runTrash(ctx context.Context, plan *Plan, item *planItem, res *ItemResult, emit func(Progress)) (bool, error) {
	snap := item.snap
	totalEntries := len(snap.entries)
	emit(Progress{Source: snap.abs, Phase: PhasePrepare, BytesTotal: snap.bytes, EntriesTotal: totalEntries})
	root, err := snap.openRoot()
	if err != nil {
		return false, err
	}
	err = snap.validateEntry(ctx, root, &snap.entries[0])
	root.Close()
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	emit(Progress{Source: snap.abs, Phase: PhaseTrash, BytesTotal: snap.bytes, EntriesTotal: totalEntries})
	if err := ctx.Err(); err != nil {
		return false, err
	}
	// PhaseTrash is synchronous and runs before the adapter call, so a callback
	// can add or change entries inside a source directory. Prove the complete
	// snapshot again immediately before handing the path to the adapter; a
	// changed source is refused without calling the adapter.
	if err := snap.validate(ctx); err != nil {
		return false, fmt.Errorf("fileops: revalidate source %q before trash: %w", snap.abs, err)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !s.trashAvailable() {
		return false, unsupportedf("trash adapter is not configured; trash never falls back to permanent deletion")
	}
	if err := s.trash.Trash(snap.abs); err != nil {
		return false, fmt.Errorf("%w: %q: %w", ErrTrashFailed, snap.abs, err)
	}
	checkRoot, oerr := snap.openRoot()
	if oerr != nil {
		return false, fmt.Errorf("%w: verify removed source %q: %w", ErrTrashFailed, snap.abs, oerr)
	}
	_, lerr := checkRoot.Lstat(snap.base)
	checkRoot.Close()
	if lerr == nil {
		return false, fmt.Errorf("%w: %q still exists after the trash adapter reported success", ErrTrashFailed, snap.abs)
	}
	if !errors.Is(lerr, fs.ErrNotExist) {
		return false, fmt.Errorf("%w: verify removed source %q: %w", ErrTrashFailed, snap.abs, lerr)
	}
	res.Removed = snap.counts()
	emit(Progress{Source: snap.abs, Phase: PhaseDone, BytesTotal: snap.bytes, EntriesTotal: totalEntries, EntriesDone: totalEntries})
	return false, nil
}

func (s *Service) runDelete(ctx context.Context, plan *Plan, item *planItem, res *ItemResult, emit func(Progress)) (bool, error) {
	snap := item.snap
	emit(Progress{Source: snap.abs, Phase: PhasePrepare, BytesTotal: snap.bytes, EntriesTotal: len(snap.entries)})
	if err := ctx.Err(); err != nil {
		return false, err
	}
	removed, leftovers, err := removeSnapshot(ctx, snap, func(removed Removed, done int) {
		emit(Progress{Source: snap.abs, Phase: PhaseRemove, EntriesTotal: len(snap.entries), EntriesDone: done})
	})
	res.Removed = removed
	res.Leftovers = leftovers
	if err != nil {
		return false, err
	}
	emit(Progress{Source: snap.abs, Phase: PhaseDone, EntriesTotal: len(snap.entries), EntriesDone: len(snap.entries)})
	return false, nil
}
