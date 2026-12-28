package fileops

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"mygozip/internal/safefs"
)

// maxSourceDepth is the fixed depth bound for source snapshots. It matches the
// staging walk bound in safefs and is a safety limit, not a product quota.
const maxSourceDepth = 1024

// srcEntry is one source entry recorded by Plan. rel is slash-separated,
// relative to the item's parent directory, and starts with the source basename.
type srcEntry struct {
	rel        string
	kind       safefs.OutputKind
	info       os.FileInfo
	linkTarget string
	size       int64
}

// sourceSnapshot is the immutable description of one source item and its tree.
// The parent directory identity and every entry identity are recorded so Run
// can prove the source still refers to the planned objects before reading or
// removing them.
type sourceSnapshot struct {
	abs      string
	parent   string
	base     string
	rootInfo os.FileInfo
	entries  []srcEntry
	byRel    map[string]int
	children map[string][]string
	bytes    int64
}

func classifyInfo(info os.FileInfo) safefs.OutputKind {
	switch mode := info.Mode(); {
	case mode.IsRegular():
		return safefs.OutputFile
	case mode.IsDir():
		return safefs.OutputDir
	case mode&os.ModeSymlink != 0:
		return safefs.OutputSymlink
	default:
		return safefs.OutputOther
	}
}

func snapshotSource(ctx context.Context, abs string) (*sourceSnapshot, error) {
	abs = filepath.Clean(abs)
	parent := filepath.Dir(abs)
	base := filepath.Base(abs)
	if base == "." || base == string(filepath.Separator) || parent == abs {
		return nil, invalidf("source %q cannot be a filesystem root", abs)
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return nil, fmt.Errorf("%w: source parent %q is not accessible: %w", ErrInvalidRequest, parent, err)
	}
	defer root.Close()
	rootInfo, err := root.Stat(".")
	if err != nil {
		return nil, fmt.Errorf("%w: inspect source parent %q: %w", ErrInvalidRequest, parent, err)
	}
	snap := &sourceSnapshot{
		abs:      abs,
		parent:   parent,
		base:     base,
		rootInfo: rootInfo,
		byRel:    make(map[string]int),
		children: make(map[string][]string),
	}
	if err := snap.walk(ctx, root, base, base, 0); err != nil {
		return nil, err
	}
	if len(snap.entries) == 0 {
		return nil, invalidf("source %q produced no entries", abs)
	}
	for i := range snap.entries {
		snap.byRel[snap.entries[i].rel] = i
	}
	return snap, nil
}

func (s *sourceSnapshot) walk(ctx context.Context, parent *os.Root, rel, name string, depth int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > maxSourceDepth {
		return unsupportedf("source tree at %q exceeds %d levels", s.absPath(rel), maxSourceDepth)
	}
	info, err := parent.Lstat(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: source %q does not exist: %w", ErrInvalidRequest, s.absPath(rel), err)
		}
		return fmt.Errorf("%w: inspect source %q: %w", ErrInvalidRequest, s.absPath(rel), err)
	}
	kind := classifyInfo(info)
	entry := srcEntry{rel: rel, kind: kind, info: info}
	if kind == safefs.OutputFile {
		entry.size = info.Size()
		s.bytes += entry.size
	}
	if kind == safefs.OutputSymlink {
		target, rerr := parent.Readlink(name)
		if rerr != nil {
			return fmt.Errorf("%w: read source link %q: %w", ErrInvalidRequest, s.absPath(rel), rerr)
		}
		entry.linkTarget = target
	}
	s.entries = append(s.entries, entry)
	if kind != safefs.OutputDir {
		return nil
	}
	sub, err := parent.OpenRoot(name)
	if err != nil {
		return fmt.Errorf("%w: open source directory %q: %w", ErrInvalidRequest, s.absPath(rel), err)
	}
	defer sub.Close()
	st, err := sub.Stat(".")
	if err != nil || !os.SameFile(st, info) {
		return s.changed(rel, "directory identity changed while scanning")
	}
	f, err := sub.Open(".")
	if err != nil {
		return fmt.Errorf("%w: list source directory %q: %w", ErrInvalidRequest, s.absPath(rel), err)
	}
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return fmt.Errorf("%w: list source directory %q: %w", ErrInvalidRequest, s.absPath(rel), err)
	}
	sort.Strings(names)
	s.children[rel] = append([]string(nil), names...)
	for _, child := range names {
		if err := s.walk(ctx, sub, rel+"/"+child, child, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func (s *sourceSnapshot) absPath(rel string) string {
	return filepath.Join(s.parent, filepath.FromSlash(rel))
}

func (s *sourceSnapshot) allAbsPaths() []string {
	out := make([]string, len(s.entries))
	for i := range s.entries {
		out[i] = s.absPath(s.entries[i].rel)
	}
	return out
}

func (s *sourceSnapshot) counts() Removed {
	var out Removed
	for i := range s.entries {
		switch s.entries[i].kind {
		case safefs.OutputFile:
			out.Files++
		case safefs.OutputDir:
			out.Dirs++
		case safefs.OutputSymlink:
			out.Links++
		default:
			out.Other++
		}
	}
	return out
}

func (s *sourceSnapshot) changed(rel, format string, args ...any) error {
	return fmt.Errorf("%w: %s: %s", ErrSourceChanged, s.absPath(rel), fmt.Sprintf(format, args...))
}

// openRoot opens the source parent directory through a handle-relative
// os.Root and confirms it still has the planned identity (os.SameFile).
func (s *sourceSnapshot) openRoot() (*os.Root, error) {
	root, err := os.OpenRoot(s.parent)
	if err != nil {
		return nil, staleCause("source parent %q is no longer accessible", err, s.parent)
	}
	st, err := root.Stat(".")
	if err != nil {
		root.Close()
		return nil, staleCause("inspect source parent %q", err, s.parent)
	}
	if !os.SameFile(st, s.rootInfo) {
		root.Close()
		return nil, fmt.Errorf("%w: source parent directory %q changed since the plan", ErrPlanStale, s.parent)
	}
	return root, nil
}

// matchEntry verifies one observed entry against the planned kind, identity,
// and (for regular files) size and modification time.
func (s *sourceSnapshot) matchEntry(e *srcEntry, info os.FileInfo) error {
	if info == nil {
		return s.changed(e.rel, "entry vanished")
	}
	if classifyInfo(info) != e.kind {
		return s.changed(e.rel, "entry type changed")
	}
	if !os.SameFile(info, e.info) {
		return s.changed(e.rel, "entry identity changed")
	}
	if e.kind == safefs.OutputFile {
		if info.Size() != e.info.Size() || !info.ModTime().Equal(e.info.ModTime()) {
			return s.changed(e.rel, "file size or modification time changed")
		}
	}
	return nil
}

// openEntryParent walks from base to the directory holding e, verifying each
// directory component's kind and identity against the snapshot. The returned
// root is either base (owned=false) or a newly opened sub-root (owned=true).
func (s *sourceSnapshot) openEntryParent(base *os.Root, e *srcEntry) (dir *os.Root, name string, owned bool, err error) {
	comps := strings.Split(e.rel, "/")
	if len(comps) == 0 || comps[len(comps)-1] == "" {
		return nil, "", false, s.changed(e.rel, "invalid snapshot path")
	}
	cur := base
	ownedNow := false
	closeAll := func() {
		if ownedNow {
			cur.Close()
		}
	}
	for i := 0; i < len(comps)-1; i++ {
		comp := comps[i]
		prefix := strings.Join(comps[:i+1], "/")
		idx, ok := s.byRel[prefix]
		if !ok {
			closeAll()
			return nil, "", false, s.changed(e.rel, "snapshot is missing parent %q", prefix)
		}
		parentEntry := &s.entries[idx]
		if parentEntry.kind != safefs.OutputDir {
			closeAll()
			return nil, "", false, s.changed(prefix, "parent is not a snapshot directory")
		}
		info, lerr := cur.Lstat(comp)
		if lerr != nil {
			closeAll()
			if errors.Is(lerr, fs.ErrNotExist) {
				return nil, "", false, s.changed(prefix, "directory vanished")
			}
			return nil, "", false, s.changed(prefix, "inspect directory: %v", lerr)
		}
		if err := s.matchEntry(parentEntry, info); err != nil {
			closeAll()
			return nil, "", false, err
		}
		next, oerr := cur.OpenRoot(comp)
		if oerr != nil {
			closeAll()
			return nil, "", false, s.changed(prefix, "open directory: %v", oerr)
		}
		nst, serr := next.Stat(".")
		if serr != nil || !os.SameFile(nst, parentEntry.info) {
			next.Close()
			closeAll()
			if serr != nil {
				return nil, "", false, s.changed(prefix, "inspect opened directory: %v", serr)
			}
			return nil, "", false, s.changed(prefix, "directory identity changed while opening")
		}
		if ownedNow {
			cur.Close()
		}
		cur = next
		ownedNow = true
	}
	return cur, comps[len(comps)-1], ownedNow, nil
}

// validate proves the entire source snapshot still matches the filesystem.
func (s *sourceSnapshot) validate(ctx context.Context) error {
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	for i := range s.entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.validateEntry(ctx, root, &s.entries[i]); err != nil {
			return err
		}
	}
	return nil
}

// validateEntry proves one snapshot entry (its parent chain, identity, kind,
// link target, or directory listing) still matches.
func (s *sourceSnapshot) validateEntry(ctx context.Context, base *os.Root, e *srcEntry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	parent, name, owned, err := s.openEntryParent(base, e)
	if err != nil {
		return err
	}
	if owned {
		defer parent.Close()
	}
	info, lerr := parent.Lstat(name)
	if lerr != nil {
		if errors.Is(lerr, fs.ErrNotExist) {
			return s.changed(e.rel, "entry vanished")
		}
		return s.changed(e.rel, "inspect entry: %v", lerr)
	}
	if err := s.matchEntry(e, info); err != nil {
		return err
	}
	switch e.kind {
	case safefs.OutputSymlink:
		target, rerr := parent.Readlink(name)
		if rerr != nil {
			return s.changed(e.rel, "read link: %v", rerr)
		}
		if target != e.linkTarget {
			return s.changed(e.rel, "link target changed")
		}
	case safefs.OutputDir:
		dir, oerr := parent.OpenRoot(name)
		if oerr != nil {
			return s.changed(e.rel, "open directory: %v", oerr)
		}
		defer dir.Close()
		st, serr := dir.Stat(".")
		if serr != nil || !os.SameFile(st, e.info) {
			return s.changed(e.rel, "directory identity changed")
		}
		f, ferr := dir.Open(".")
		if ferr != nil {
			return s.changed(e.rel, "list directory: %v", ferr)
		}
		names, rerr := f.Readdirnames(-1)
		f.Close()
		if rerr != nil {
			return s.changed(e.rel, "list directory: %v", rerr)
		}
		sort.Strings(names)
		if !sameStrings(names, s.children[e.rel]) {
			return s.changed(e.rel, "directory entries changed")
		}
	}
	return nil
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// sourceFile is a verified open regular source file whose handle and path are
// pinned to the planned identity.
type sourceFile struct {
	snap   *sourceSnapshot
	parent *os.Root
	owned  bool
	f      *os.File
	name   string
	entry  *srcEntry
}

func (s *sourceSnapshot) openRegular(base *os.Root, e *srcEntry) (*sourceFile, error) {
	parent, name, owned, err := s.openEntryParent(base, e)
	if err != nil {
		return nil, err
	}
	cleanup := func() {
		if owned {
			parent.Close()
		}
	}
	info, lerr := parent.Lstat(name)
	if lerr != nil {
		cleanup()
		if errors.Is(lerr, fs.ErrNotExist) {
			return nil, s.changed(e.rel, "file vanished")
		}
		return nil, s.changed(e.rel, "inspect file: %v", lerr)
	}
	if err := s.matchEntry(e, info); err != nil {
		cleanup()
		return nil, err
	}
	f, oerr := parent.OpenFile(name, os.O_RDONLY, 0)
	if oerr != nil {
		cleanup()
		return nil, s.changed(e.rel, "open file: %v", oerr)
	}
	st, serr := f.Stat()
	if serr != nil {
		f.Close()
		cleanup()
		return nil, s.changed(e.rel, "inspect open file: %v", serr)
	}
	if err := s.matchEntry(e, st); err != nil {
		f.Close()
		cleanup()
		return nil, err
	}
	return &sourceFile{snap: s, parent: parent, owned: owned, f: f, name: name, entry: e}, nil
}

func (o *sourceFile) close() {
	if o.f != nil {
		o.f.Close()
	}
	if o.owned && o.parent != nil {
		o.parent.Close()
	}
}

// recheck confirms the open handle and its path still match the snapshot after
// reading, so a concurrent modification is reported instead of copied.
func (o *sourceFile) recheck() error {
	st, err := o.f.Stat()
	if err != nil {
		return o.snap.changed(o.entry.rel, "inspect open file after read: %v", err)
	}
	if err := o.snap.matchEntry(o.entry, st); err != nil {
		return err
	}
	info, err := o.parent.Lstat(o.name)
	if err != nil {
		return o.snap.changed(o.entry.rel, "file vanished after read: %v", err)
	}
	return o.snap.matchEntry(o.entry, info)
}

func canonicalSourcePath(abs string) (string, error) {
	dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.Base(abs)), nil
}

// dirContainsPath reports whether realPath is dirInfo or lies below it. It
// walks real filesystem ancestors and compares identities so case aliases and
// symlinked spellings cannot evade the check.
func dirContainsPath(realPath string, dirInfo os.FileInfo) bool {
	cur := filepath.Clean(realPath)
	for {
		info, err := os.Stat(cur)
		if err == nil && os.SameFile(info, dirInfo) {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

func snapshotInsideDir(snap *sourceSnapshot, dirInfo os.FileInfo) (bool, error) {
	canon, err := canonicalSourcePath(snap.abs)
	if err != nil {
		return false, err
	}
	return dirContainsPath(filepath.Dir(canon), dirInfo), nil
}

// sourcesOverlap reports whether two selected sources are the same object or
// one contains the other, using identities rather than lexical spelling.
func sourcesOverlap(a, b *sourceSnapshot) (bool, error) {
	if os.SameFile(a.entries[0].info, b.entries[0].info) {
		return true, nil
	}
	if a.entries[0].kind == safefs.OutputDir {
		inside, err := snapshotInsideDir(b, a.entries[0].info)
		if err != nil {
			return false, err
		}
		if inside {
			return true, nil
		}
	}
	if b.entries[0].kind == safefs.OutputDir {
		inside, err := snapshotInsideDir(a, b.entries[0].info)
		if err != nil {
			return false, err
		}
		if inside {
			return true, nil
		}
	}
	return false, nil
}
