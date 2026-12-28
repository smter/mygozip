package taskservice

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/text/unicode/norm"

	"mygozip/internal/archive"
	"mygozip/internal/fileops"
	"mygozip/internal/task"
)

// batchKindConflict rejects reusing a live batch id for a task of the other
// kind. Mixing archive and file tasks in one live batch could finish or share
// an archive batch before a later file submission arrives, or destroy its
// credential early; the caller must use a fresh batch id instead.
func batchKindConflict(batch *batchState, kind taskKind, id task.BatchID) error {
	if batch != nil && batch.kind != kind {
		return fmt.Errorf("%w: batch %q is already in use by %s tasks; use a new batch id", ErrInvalidIntent, id, batch.kind)
	}
	return nil
}

// archiveLocks returns the coordination paths for an archive or hash plan.
// Hash plans are routed to their typed sources below; every other archive
// plan keeps the original target-root / archive-directory rule.
func archiveLocks(plan archive.OperationPlan) ([]task.TargetKey, error) {
	if plan.Operation == archive.OperationHash && plan.Hash != nil {
		return hashLocks(plan)
	}
	var raw string
	switch {
	case plan.Target.Root != "":
		raw = plan.Target.Root
	case plan.Source.Archive != nil:
		raw = filepath.Dir(plan.Source.Archive.Path)
	default:
		return nil, fmt.Errorf("%w: plan has no target root or archive source to coordinate on", ErrInvalidIntent)
	}
	key, err := task.NewTargetKey(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidIntent, err)
	}
	return []task.TargetKey{key}, nil
}

// hashLocks returns the coordination paths for a hash plan. Hash plans carry
// no archive target for digest or verify, so the paths come from the typed
// plan only: each source input root as written, never stat'ed or rewritten.
//
//   - digest: every input root itself. An archive-bytes digest locks the
//     archive file path itself. Sibling input directories stay independent,
//     so hashing /base/a and /base/b can run in parallel.
//   - checksumFile: the target root plus every source input; minimalLocks
//     keeps the ancestor, so a source in the target directory is covered by
//     the same directory lock.
//   - verifyChecksum: the checksum file's parent directory. Every strict
//     relative entry the plan accepted lives under that parent, so the
//     parent lock covers the whole referenced subtree.
//
// FileOps plans lock their sources and source/target parent directories, so
// any rename, delete, trash or source mutation still overlaps these locks
// through the shared ancestor and case/NFC folding rules.
func hashLocks(plan archive.OperationPlan) ([]task.TargetKey, error) {
	if plan.Hash == nil {
		return nil, fmt.Errorf("%w: hash plan has no typed hash options to coordinate on", ErrInvalidIntent)
	}
	var raw []string
	add := func(p string) {
		if p != "" {
			raw = append(raw, p)
		}
	}
	switch plan.Hash.Mode {
	case archive.HashModeDigest:
		if plan.Source.Archive != nil {
			add(plan.Source.Archive.Path)
		}
		for _, input := range plan.Source.Inputs {
			add(input)
		}
	case archive.HashModeChecksumFile:
		add(plan.Target.Root)
		for _, input := range plan.Source.Inputs {
			add(input)
		}
	case archive.HashModeVerifyChecksum:
		for _, input := range plan.Source.Inputs {
			if input != "" {
				add(filepath.Dir(input))
			}
		}
	default:
		return nil, fmt.Errorf("%w: unknown hash mode %q", ErrInvalidIntent, plan.Hash.Mode)
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("%w: hash plan has no input to coordinate on", ErrInvalidIntent)
	}
	keys := make([]task.TargetKey, 0, len(raw))
	for _, p := range raw {
		key, err := task.NewTargetKey(p)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidIntent, err)
		}
		keys = append(keys, key)
	}
	return minimalLocks(keys), nil
}

// fileLocks returns the coordination paths for a file plan. It covers every
// path the operation may read or mutate:
//
//   - create: target directory and the new entry;
//   - copy/move: target directory, target entries and source entries;
//   - rename: parent directory, source and new target;
//   - trash/permanent delete: each source and its parent directory.
//
// The set is reduced to its ancestor-minimal form: a path whose ancestor is
// already in the set adds no constraint. That still serializes same-path and
// ancestor/descendant work while keeping unrelated directories independent.
func fileLocks(plan *fileops.Plan) ([]task.TargetKey, error) {
	if plan == nil {
		return nil, fmt.Errorf("%w: nil file plan", ErrInvalidIntent)
	}
	var raw []string
	add := func(p string) {
		if p != "" {
			raw = append(raw, p)
		}
	}
	op := plan.Op()
	switch op {
	case fileops.OpCreateDir, fileops.OpCreateFile:
		add(plan.TargetDir())
		for _, it := range plan.Items() {
			add(it.Target)
		}
	case fileops.OpCopy, fileops.OpMove:
		add(plan.TargetDir())
		for _, src := range plan.Sources() {
			add(src)
		}
		for _, it := range plan.Items() {
			add(it.Target)
		}
	case fileops.OpRename:
		for _, src := range plan.Sources() {
			add(src)
			add(filepath.Dir(src))
		}
		for _, it := range plan.Items() {
			add(it.Target)
		}
	case fileops.OpTrash, fileops.OpDeletePermanent:
		for _, src := range plan.Sources() {
			add(src)
			add(filepath.Dir(src))
		}
	default:
		return nil, fmt.Errorf("%w: unknown file operation %d", ErrInvalidIntent, op)
	}
	keys := make([]task.TargetKey, 0, len(raw))
	for _, p := range raw {
		key, err := task.NewTargetKey(p)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidIntent, err)
		}
		keys = append(keys, key)
	}
	return minimalLocks(keys), nil
}

// lockFold produces the comparison form of a lock path: clean, NFC-normalized
// and lowercased. Filesystems on the product platforms may be case-insensitive
// or normalization-insensitive, so comparing folded paths conservatively
// serializes spellings that could name the same entry; it can only over-
// serialize, never under-serialize.
func lockFold(p string) string {
	return norm.NFC.String(strings.ToLower(filepath.Clean(p)))
}

// lockPathsOverlap reports whether two clean absolute paths are the same entry
// or one contains the other. The component boundary check ensures "/a" never
// matches "/ab".
func lockPathsOverlap(a, b task.TargetKey) bool {
	x, y := lockFold(string(a)), lockFold(string(b))
	if x == y {
		return true
	}
	return pathContainsFold(x, y) || pathContainsFold(y, x)
}

func pathContainsFold(parent, child string) bool {
	if parent == "" || child == "" || parent == child {
		return parent == child
	}
	sep := string(filepath.Separator)
	if strings.HasSuffix(parent, sep) {
		return strings.HasPrefix(child, parent)
	}
	return strings.HasPrefix(child, parent+sep)
}

// locksConflict reports whether candidate overlaps any held lock set.
func locksConflict(candidate []task.TargetKey, held [][]task.TargetKey) bool {
	for _, set := range held {
		if locksSetsOverlap(candidate, set) {
			return true
		}
	}
	return false
}

func locksSetsOverlap(a, b []task.TargetKey) bool {
	for _, x := range a {
		for _, y := range b {
			if lockPathsOverlap(x, y) {
				return true
			}
		}
	}
	return false
}

// minimalLocks removes duplicates and any lock already covered by another lock
// in the set, keeping a deterministic order for debugging and tests.
func minimalLocks(in []task.TargetKey) []task.TargetKey {
	seen := make(map[string]struct{}, len(in))
	unique := make([]task.TargetKey, 0, len(in))
	for _, k := range in {
		f := lockFold(string(k))
		if _, dup := seen[f]; dup {
			continue
		}
		seen[f] = struct{}{}
		unique = append(unique, k)
	}
	sort.Slice(unique, func(i, j int) bool {
		return lockFold(string(unique[i])) < lockFold(string(unique[j]))
	})
	out := make([]task.TargetKey, 0, len(unique))
	for _, k := range unique {
		covered := false
		for _, kept := range out {
			if lockPathsOverlap(kept, k) {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, k)
		}
	}
	return out
}
