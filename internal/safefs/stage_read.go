//go:build darwin || linux || windows

package safefs

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
)

// maxStageWalkDepth bounds how deep [Stage.Entries] descends. It is a fixed
// safety bound for the walk, not a quota; a deeper staging tree fails with
// [ErrStageMismatch].
const maxStageWalkDepth = 1024

// StageEntry describes one entry below a staging directory as observed through
// the stage handle without following links.
type StageEntry struct {
	// Path is the canonical path relative to the stage root.
	Path RelativePath
	// Kind is the entry type. A link or reparse point is reported as
	// [OutputSymlink] or [OutputOther] and is never followed.
	Kind OutputKind
	// Size is the byte size of a regular file from the opened handle; it is
	// zero for directories, links, and other entries.
	Size int64
	// Identity is the stable identity of the entry itself, never its link
	// target.
	Identity FileIdentity
	// LinkTarget is the stored target of a symbolic link; it is empty for
	// every other kind.
	LinkTarget string
}

func stageName(s *Stage) string {
	if s == nil {
		return ""
	}
	return s.name
}

// readDir validates that the stage is open for reading and that its directory
// identity still matches the recorded one. The caller holds s.mu.
func (s *Stage) readDir(op string) (dirHandle, error) {
	if s == nil || s.closed || s.cleaned || s.dir == nil {
		return nil, fail(op, stageName(s), ErrClosed, nil)
	}
	id, err := s.dir.identity()
	if err != nil {
		return nil, fail(op, s.name, nil, err)
	}
	if id != s.id {
		return nil, fail(op, s.name, ErrPathChanged, errors.New("stage directory identity changed"))
	}
	return s.dir, nil
}

// Inspect reports one entry below the stage without following links. Missing
// parents and a missing target return [ErrNotFound]; a link, reparse point, or
// non-directory in a parent component returns [ErrPathChanged]. The target
// entry itself may be reported with any [OutputKind].
func (s *Stage) Inspect(p RelativePath) (StageEntry, error) {
	if err := p.validate(); err != nil {
		return StageEntry{}, err
	}
	const op = "inspect"
	if s == nil {
		return StageEntry{}, fail(op, p.String(), ErrClosed, nil)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	base, err := s.readDir(op)
	if err != nil {
		return StageEntry{}, err
	}
	entry, ierr := inspectStageEntry(base, p)
	if ierr != nil {
		return StageEntry{}, fail(op, p.String(), nil, ierr)
	}
	return entry, nil
}

// inspectStageEntry reads one entry relative to base without following links.
func inspectStageEntry(base dirHandle, p RelativePath) (StageEntry, error) {
	parent, name, err := openParentRead(base, p)
	if err != nil {
		return StageEntry{}, err
	}
	st, serr := parent.stat(name)
	if serr != nil {
		parent.close()
		return StageEntry{}, serr
	}
	entry := StageEntry{Path: p, Kind: st.Kind, Size: st.Size, Identity: st.Identity}
	var lerr error
	if st.Kind == OutputSymlink {
		entry.LinkTarget, lerr = parent.readLink(name)
	}
	cerr := parent.close()
	if lerr != nil {
		return StageEntry{}, lerr
	}
	if cerr != nil {
		return StageEntry{}, cerr
	}
	return entry, nil
}

// Entries returns every entry below the stage root in deterministic depth-first
// order: names within a directory are sorted, and a directory precedes its
// children. The stage root itself is not included. Links, reparse points, and
// other special entries are reported but never descended into. The walk checks
// ctx (nil means context.Background) before each entry; cancellation returns
// the context error. Names that are not canonical [RelativePath] values and
// trees nested deeper than the walk bound fail with [ErrStageMismatch]. The
// result includes every entry so the caller can reject unapproved ones; no
// entry-count or byte quota is applied or claimed.
func (s *Stage) Entries(ctx context.Context) ([]StageEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	const op = "list stage"
	if s == nil {
		return nil, fail(op, "", ErrClosed, nil)
	}
	if err := ctx.Err(); err != nil {
		return nil, fail(op, "", nil, err)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	base, err := s.readDir(op)
	if err != nil {
		return nil, err
	}
	var out []StageEntry
	if werr := walkStage(ctx, base, nil, &out); werr != nil {
		return nil, fail(op, "", nil, werr)
	}
	return out, nil
}

func walkStage(ctx context.Context, d dirHandle, prefix []string, out *[]StageEntry) error {
	if len(prefix) > maxStageWalkDepth {
		return failf("list stage", strings.Join(prefix, "/"), ErrStageMismatch, "staging tree nesting exceeds the %d-level walk bound", maxStageWalkDepth)
	}
	names, err := d.entries()
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		parts := append(append([]string(nil), prefix...), name)
		rel := strings.Join(parts, "/")
		p, perr := ParseRelativePath(rel)
		if perr != nil {
			return failf("list stage", rel, ErrStageMismatch, "staged name is not a valid relative path")
		}
		if p.String() != rel {
			return failf("list stage", rel, ErrStageMismatch, "staged name is not in canonical form %q", p.String())
		}
		st, serr := d.stat(name)
		if serr != nil {
			return serr
		}
		entry := StageEntry{Path: p, Kind: st.Kind, Size: st.Size, Identity: st.Identity}
		if st.Kind == OutputSymlink {
			target, lerr := d.readLink(name)
			if lerr != nil {
				return lerr
			}
			entry.LinkTarget = target
		}
		*out = append(*out, entry)
		if st.Kind != OutputDir {
			continue
		}
		child, oerr := d.openDir(name)
		if oerr != nil {
			return oerr
		}
		cid, ierr := child.identity()
		if ierr != nil {
			child.close()
			return ierr
		}
		if cid != st.Identity {
			child.close()
			return failf("list stage", rel, ErrPathChanged, "staged directory changed during the walk")
		}
		werr := walkStage(ctx, child, parts, out)
		cerr := child.close()
		if werr != nil {
			return werr
		}
		if cerr != nil {
			return cerr
		}
	}
	return nil
}

// StageReadFile is one open regular file below a staging directory. Read, Seek,
// and Close operate on the opened file handle; replacing or removing the staged
// path after [Stage.OpenRead] does not redirect reads to another file. Close
// closes only this handle and never the [Stage].
type StageReadFile struct {
	mu     sync.Mutex
	file   readHandle
	rel    RelativePath
	closed bool
}

// OpenRead opens p below the stage for streaming reads without following links.
// Only a regular file is accepted: a missing entry or parent returns
// [ErrNotFound], and a symbolic link, reparse point, directory, FIFO, or other
// special entry returns [ErrPathChanged] without following it. A closed or
// cleaned stage returns [ErrClosed]. The returned handle is independent of the
// stage handle after opening.
func (s *Stage) OpenRead(p RelativePath) (*StageReadFile, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	const op = "open read"
	if s == nil {
		return nil, fail(op, p.String(), ErrClosed, nil)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	base, err := s.readDir(op)
	if err != nil {
		return nil, err
	}
	parent, name, perr := openParentRead(base, p)
	if perr != nil {
		return nil, fail(op, p.String(), nil, perr)
	}
	rh, rerr := parent.openRead(name)
	cerr := parent.close()
	if rerr != nil {
		return nil, fail(op, p.String(), nil, rerr)
	}
	if cerr != nil {
		rh.close()
		return nil, fail(op, p.String(), nil, cerr)
	}
	return &StageReadFile{file: rh, rel: p}, nil
}

// Read reads from the opened file. It returns io.EOF at the end of the file and
// [ErrClosed] after Close.
func (f *StageReadFile) Read(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return 0, fail("read stage file", f.rel.String(), ErrClosed, nil)
	}
	n, err := f.file.Read(p)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return n, io.EOF
		}
		return n, fail("read stage file", f.rel.String(), nil, err)
	}
	return n, nil
}

// Seek sets the offset for the next Read. It returns [ErrClosed] after Close.
func (f *StageReadFile) Seek(offset int64, whence int) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return 0, fail("seek stage file", f.rel.String(), ErrClosed, nil)
	}
	if whence != io.SeekStart && whence != io.SeekCurrent && whence != io.SeekEnd {
		return 0, failf("seek stage file", f.rel.String(), nil, "invalid whence %d", whence)
	}
	pos, err := f.file.Seek(offset, whence)
	if err != nil {
		return 0, fail("seek stage file", f.rel.String(), nil, err)
	}
	return pos, nil
}

// Close closes only the opened file handle. It is idempotent and never closes
// the stage or the caller's stage handle.
func (f *StageReadFile) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil
	}
	f.closed = true
	if err := f.file.close(); err != nil {
		return fail("close stage file", f.rel.String(), nil, err)
	}
	return nil
}

// Size returns the byte size observed on the opened handle at [Stage.OpenRead].
// It remains valid after Close.
func (f *StageReadFile) Size() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.file.Size()
}

// Identity returns the identity observed on the opened handle at
// [Stage.OpenRead]. It remains valid after Close.
func (f *StageReadFile) Identity() FileIdentity {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.file.Identity()
}

var (
	_ io.ReadSeekCloser = (*StageReadFile)(nil)
)
