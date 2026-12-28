package fileops

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"

	"mygozip/internal/safefs"
)

type removalOutcome uint8

const (
	removalNone removalOutcome = iota
	removalDone
	removalGone
	removalLeft
)

type removalProgress func(removed Removed, done int)

func removedCount(r Removed) int {
	return r.Files + r.Dirs + r.Links + r.Other
}

// removeSnapshot removes entries that still match snap. It walks in reverse
// snapshot order (children before parents), verifies every parent directory
// chain and entry identity through handle-relative os.Root operations, never
// follows a symbolic link, and removes a directory only when it is empty.
//
// Entries that vanished are skipped; entries that changed, new children inside
// a directory, or removal failures make the entry a leftover and produce an
// error. Cancellation stops between entries and reports all remaining snapshot
// paths as leftovers. It never removes anything not present in snap.
func removeSnapshot(ctx context.Context, snap *sourceSnapshot, progress removalProgress) (Removed, []string, error) {
	var removed Removed
	var leftovers []string
	var errs []error
	root, err := snap.openRoot()
	if err != nil {
		leftovers = snap.allAbsPaths()
		sort.Strings(leftovers)
		return removed, leftovers, err
	}
	defer root.Close()
	for idx := len(snap.entries) - 1; idx >= 0; idx-- {
		if cerr := ctx.Err(); cerr != nil {
			for j := idx; j >= 0; j-- {
				leftovers = append(leftovers, snap.absPath(snap.entries[j].rel))
			}
			errs = append(errs, cerr)
			break
		}
		e := &snap.entries[idx]
		outcome, rerr := snap.removeEntry(root, e)
		switch outcome {
		case removalGone:
			continue
		case removalDone:
			switch e.kind {
			case safefs.OutputFile:
				removed.Files++
			case safefs.OutputDir:
				removed.Dirs++
			case safefs.OutputSymlink:
				removed.Links++
			default:
				removed.Other++
			}
			if progress != nil {
				progress(removed, removedCount(removed))
			}
		default:
			leftovers = append(leftovers, snap.absPath(e.rel))
			if rerr == nil {
				rerr = snap.changed(e.rel, "entry was not removed")
			}
			errs = append(errs, rerr)
		}
	}
	sort.Strings(leftovers)
	if len(errs) > 0 {
		return removed, leftovers, errors.Join(errs...)
	}
	return removed, leftovers, nil
}

// removeEntry removes one planned entry after verifying its parent chain,
// own identity, link target, and (for directories) empty contents.
func (s *sourceSnapshot) removeEntry(base *os.Root, e *srcEntry) (removalOutcome, error) {
	parent, name, owned, err := s.openEntryParent(base, e)
	if err != nil {
		return removalLeft, err
	}
	if owned {
		defer parent.Close()
	}
	info, lerr := parent.Lstat(name)
	if lerr != nil {
		if errors.Is(lerr, fs.ErrNotExist) {
			return removalGone, nil
		}
		return removalLeft, fmt.Errorf("fileops: inspect source %q: %w", s.absPath(e.rel), lerr)
	}
	if err := s.matchEntry(e, info); err != nil {
		return removalLeft, err
	}
	switch e.kind {
	case safefs.OutputDir:
		dir, oerr := parent.OpenRoot(name)
		if oerr != nil {
			return removalLeft, s.changed(e.rel, "open directory: %v", oerr)
		}
		st, serr := dir.Stat(".")
		if serr != nil || !os.SameFile(st, e.info) {
			dir.Close()
			return removalLeft, s.changed(e.rel, "directory identity changed")
		}
		f, ferr := dir.Open(".")
		if ferr != nil {
			dir.Close()
			return removalLeft, s.changed(e.rel, "list directory: %v", ferr)
		}
		names, rerr := f.Readdirnames(-1)
		f.Close()
		dir.Close()
		if rerr != nil {
			return removalLeft, fmt.Errorf("fileops: list source directory %q: %w", s.absPath(e.rel), rerr)
		}
		if len(names) > 0 {
			sort.Strings(names)
			return removalLeft, s.changed(e.rel, "directory is not empty (remaining: %s)", strings.Join(names, ", "))
		}
	case safefs.OutputSymlink:
		target, rerr := parent.Readlink(name)
		if rerr != nil {
			return removalLeft, s.changed(e.rel, "read link: %v", rerr)
		}
		if target != e.linkTarget {
			return removalLeft, s.changed(e.rel, "link target changed")
		}
	}
	if rerr := parent.Remove(name); rerr != nil {
		if errors.Is(rerr, fs.ErrNotExist) {
			return removalGone, nil
		}
		return removalLeft, fmt.Errorf("fileops: remove %q: %w", s.absPath(e.rel), rerr)
	}
	return removalDone, nil
}
