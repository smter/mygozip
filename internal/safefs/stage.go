//go:build darwin || linux || windows

package safefs

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
)

// Stage is an opaque handle to a private staging directory. A stage created
// by [Root.Stage] can be committed and cleaned by that root. A stage created
// by [StageFromInheritedHandle] can be read and written through its handle,
// but only the owning root can commit or clean it.
type Stage struct {
	mu      sync.RWMutex
	root    *Root
	dir     dirHandle
	name    string
	id      FileIdentity
	closed  bool
	cleaned bool
}

// StageFromInheritedHandle duplicates fd, validates that it is a real
// directory with expected identity, and returns a stage owning the duplicate;
// commit and cleanup still require the owning root. The caller keeps ownership
// of fd and may close it after this call; on error fd is not taken over. On
// Windows, entries created through the returned stage receive the private
// staging DACL even though the inherited handle only carries the staging
// directory identity.
func StageFromInheritedHandle(fd uintptr, expected FileIdentity) (*Stage, error) {
	if expected.isZero() {
		return nil, failf("open inherited stage", "", ErrInvalidIdentity, "expected identity is zero")
	}
	d, err := inheritDir(fd, true)
	if err != nil {
		return nil, err
	}
	id, err := d.identity()
	if err != nil {
		d.close()
		return nil, fail("open inherited stage", "", nil, err)
	}
	if id != expected {
		d.close()
		return nil, fail("open inherited stage", "", ErrPathChanged, errors.New("inherited directory identity differs from expected"))
	}
	return &Stage{dir: d, id: id}, nil
}

// Identity returns the staging directory identity.
func (s *Stage) Identity() FileIdentity { return s.id }

// InheritHandle returns an inheritable duplicate of the staging directory
// handle for passing to a worker.
func (s *Stage) InheritHandle() (*os.File, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.cleaned || s.dir == nil {
		return nil, fail("inherit stage", s.name, ErrClosed, nil)
	}
	return s.dir.inheritFile()
}

// StageFile is a staged file opened by [Stage.OpenWrite]. It writes directly
// to the staging file handle without buffering the whole file. Use Abort on a
// failed write and Close after a successful one.
type StageFile struct {
	mu      sync.Mutex
	stage   *Stage
	file    fileHandle
	parent  dirHandle
	name    string
	rel     RelativePath
	closed  bool
	aborted bool
}

// OpenWrite creates p exclusively inside staging and returns a streaming file
// handle. Missing parent directories are created with no-follow traversal. The
// caller must Close on success or Abort on failure.
func (s *Stage) OpenWrite(p RelativePath) (*StageFile, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	if s.closed || s.cleaned || s.dir == nil {
		s.mu.RUnlock()
		return nil, fail("open write", p.String(), ErrClosed, nil)
	}
	parent, name, _, err := openParentWrite(s.dir, p)
	if err != nil {
		s.mu.RUnlock()
		return nil, fail("open write", p.String(), nil, err)
	}
	fh, err := parent.createFile(name, 0o644)
	if err != nil {
		parent.close()
		s.mu.RUnlock()
		return nil, fail("open write", p.String(), nil, err)
	}
	s.mu.RUnlock()
	return &StageFile{stage: s, file: fh, parent: parent, name: name, rel: p}, nil
}

// Write streams r into p. It removes the partial staged file when the context
// is cancelled or the reader or writer fails.
func (s *Stage) Write(ctx context.Context, p RelativePath, r io.Reader) (int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if r == nil {
		return 0, failf("write", p.String(), ErrInvalidMapping, "nil reader")
	}
	if err := ctx.Err(); err != nil {
		return 0, fail("write", p.String(), nil, err)
	}
	f, err := s.OpenWrite(p)
	if err != nil {
		return 0, err
	}
	buf := make([]byte, 64*1024)
	var n int64
	for {
		if err := ctx.Err(); err != nil {
			f.Abort()
			return n, fail("write", p.String(), nil, err)
		}
		nr, rerr := r.Read(buf)
		if nr > 0 {
			if err := ctx.Err(); err != nil {
				f.Abort()
				return n, fail("write", p.String(), nil, err)
			}
			nw, werr := f.Write(buf[:nr])
			n += int64(nw)
			if werr != nil {
				f.Abort()
				return n, fail("write", p.String(), nil, werr)
			}
			if nw != nr {
				f.Abort()
				return n, fail("write", p.String(), nil, io.ErrShortWrite)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Abort()
			return n, fail("write", p.String(), nil, rerr)
		}
	}
	if err := ctx.Err(); err != nil {
		f.Abort()
		return n, fail("write", p.String(), nil, err)
	}
	if err := f.Close(); err != nil {
		return n, err
	}
	return n, nil
}

// Mkdir creates p inside staging. It is idempotent when p already exists as a
// real directory; an existing link or file fails with [ErrPathChanged].
func (s *Stage) Mkdir(p RelativePath) error {
	if err := p.validate(); err != nil {
		return err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.cleaned || s.dir == nil {
		return fail("mkdir", p.String(), ErrClosed, nil)
	}
	parent, name, _, err := openParentWrite(s.dir, p)
	if err != nil {
		return fail("mkdir", p.String(), nil, err)
	}
	d, _, err := openOrCreateDir(parent, name, 0o755)
	cerr := parent.close()
	if err != nil {
		return fail("mkdir", p.String(), nil, err)
	}
	if cerr != nil {
		d.close()
		return fail("mkdir", p.String(), nil, cerr)
	}
	if err := d.close(); err != nil {
		return fail("mkdir", p.String(), nil, err)
	}
	return nil
}

// Symlink creates a symbolic link at p pointing at target. The target must be
// relative and stay inside the root. Windows does not implement symlink
// creation and returns [ErrUnsupported].
func (s *Stage) Symlink(p RelativePath, target string) error {
	if err := p.validate(); err != nil {
		return err
	}
	if err := validateLinkTarget(p, target); err != nil {
		return err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.cleaned || s.dir == nil {
		return fail("symlink", p.String(), ErrClosed, nil)
	}
	if symlinkUnsupported() {
		return fail("symlink", p.String(), ErrUnsupported, nil)
	}
	parent, name, _, err := openParentWrite(s.dir, p)
	if err != nil {
		return fail("symlink", p.String(), nil, err)
	}
	serr := symlinkAt(parent, name, target)
	cerr := parent.close()
	if serr != nil {
		return fail("symlink", p.String(), nil, serr)
	}
	if cerr != nil {
		return fail("symlink", p.String(), nil, cerr)
	}
	return nil
}

// Close releases the stage handle without removing the staging directory.
// Use [Root.Cleanup] on the owning root to remove staging content.
func (s *Stage) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	d := s.dir
	s.dir = nil
	if d == nil {
		return nil
	}
	if err := d.close(); err != nil {
		return fail("close stage", s.name, nil, err)
	}
	return nil
}

func (f *StageFile) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || f.aborted {
		return 0, fail("write stage file", f.rel.String(), ErrClosed, nil)
	}
	n, err := f.file.Write(p)
	if err != nil {
		return n, fail("write stage file", f.rel.String(), nil, err)
	}
	return n, nil
}

func (f *StageFile) Seek(offset int64, whence int) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || f.aborted {
		return 0, fail("seek stage file", f.rel.String(), ErrClosed, nil)
	}
	pos, err := f.file.Seek(offset, whence)
	if err != nil {
		return 0, fail("seek stage file", f.rel.String(), nil, err)
	}
	return pos, nil
}

func (f *StageFile) Truncate(size int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || f.aborted {
		return fail("truncate stage file", f.rel.String(), ErrClosed, nil)
	}
	if err := f.file.Truncate(size); err != nil {
		return fail("truncate stage file", f.rel.String(), nil, err)
	}
	return nil
}

// Close flushes and closes the staged file, leaving it in staging for commit
// validation. It is idempotent.
func (f *StageFile) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil
	}
	if f.aborted {
		return fail("close stage file", f.rel.String(), ErrClosed, nil)
	}
	f.closed = true
	ferr := f.file.close()
	if ferr != nil {
		f.parent.unlink(f.name)
	}
	cerr := f.parent.close()
	if ferr != nil {
		return fail("close stage file", f.rel.String(), nil, ferr)
	}
	if cerr != nil {
		return fail("close stage file", f.rel.String(), nil, cerr)
	}
	return nil
}

// Abort closes and removes the staged file. Call it instead of Close when
// writing failed. It is idempotent while the file is open; calling Abort after
// Close returns [ErrClosed].
func (f *StageFile) Abort() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.aborted {
		return nil
	}
	if f.closed {
		return fail("abort stage file", f.rel.String(), ErrClosed, nil)
	}
	f.aborted = true
	f.closed = true
	ferr := f.file.close()
	uerr := f.parent.unlink(f.name)
	if errors.Is(uerr, ErrNotFound) {
		uerr = nil
	}
	cerr := f.parent.close()
	if uerr != nil {
		return fail("abort stage file", f.rel.String(), nil, uerr)
	}
	if ferr != nil {
		return fail("abort stage file", f.rel.String(), nil, ferr)
	}
	if cerr != nil {
		return fail("abort stage file", f.rel.String(), nil, cerr)
	}
	return nil
}

var (
	_ io.Writer = (*StageFile)(nil)
	_ io.Seeker = (*StageFile)(nil)
)
