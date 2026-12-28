//go:build darwin || linux || windows

package safefs

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"sync"
)

// RootOptions configures [OpenRoot].
type RootOptions struct {
	// Create creates the target root directory before opening it. Use it only
	// for a target the user explicitly chose.
	Create bool
}

// Root is an open target directory handle with a pinned identity. All writes
// below it are relative to this handle, never to a re-resolved path.
type Root struct {
	mu     sync.Mutex
	dir    dirHandle
	id     FileIdentity
	closed bool
}

// OpenRoot opens path as a target root directory. The final component must be
// a real directory, not a symbolic link, junction, or other reparse point.
func OpenRoot(path string, opts RootOptions) (*Root, error) {
	if path == "" {
		return nil, failf("open root", "", ErrInvalidPath, "empty root path")
	}
	d, err := openRootDir(path, opts)
	if err != nil {
		return nil, err
	}
	id, err := d.identity()
	if err != nil {
		d.close()
		return nil, fail("open root", path, nil, err)
	}
	return &Root{dir: d, id: id}, nil
}

// RootFromInheritedHandle duplicates fd, validates that it is a real directory
// with expected identity, and returns a root owning the duplicate. The caller
// keeps ownership of fd and may close it after this call; on error fd is not
// taken over.
func RootFromInheritedHandle(fd uintptr, expected FileIdentity) (*Root, error) {
	if expected.isZero() {
		return nil, failf("open inherited root", "", ErrInvalidIdentity, "expected identity is zero")
	}
	d, err := inheritDir(fd)
	if err != nil {
		return nil, err
	}
	id, err := d.identity()
	if err != nil {
		d.close()
		return nil, fail("open inherited root", "", nil, err)
	}
	if id != expected {
		d.close()
		return nil, fail("open inherited root", "", ErrPathChanged, errors.New("inherited directory identity differs from expected"))
	}
	return &Root{dir: d, id: id}, nil
}

// Identity returns the recorded directory identity.
func (r *Root) Identity() FileIdentity { return r.id }

// InheritHandle returns an inheritable duplicate of the root handle for
// passing to a worker. The caller owns the returned file and should close it
// after starting the child.
func (r *Root) InheritHandle() (*os.File, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.dir == nil {
		return nil, fail("inherit root", "", ErrClosed, nil)
	}
	return r.dir.inheritFile()
}

// Stage creates a private staging directory below the root and returns its
// handle. The staging directory is mode 0700 and lives on the same filesystem
// as the target root.
func (r *Root) Stage() (*Stage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.dir == nil {
		return nil, fail("create stage", "", ErrClosed, nil)
	}
	var raw [16]byte
	for attempt := 0; attempt < 16; attempt++ {
		if _, err := rand.Read(raw[:]); err != nil {
			return nil, fail("create stage", "", nil, err)
		}
		name := ".mygozip-staging-" + hex.EncodeToString(raw[:])
		if err := r.dir.mkdir(name, 0o700); err != nil {
			if errors.Is(err, ErrExists) {
				continue
			}
			return nil, fail("create stage", name, nil, err)
		}
		d, err := r.dir.openDir(name)
		if err != nil {
			r.dir.rmdir(name)
			return nil, fail("create stage", name, nil, err)
		}
		id, err := d.identity()
		if err != nil {
			d.close()
			r.dir.rmdir(name)
			return nil, fail("create stage", name, nil, err)
		}
		return &Stage{root: r, dir: d, name: name, id: id}, nil
	}
	return nil, failf("create stage", "", ErrExists, "could not allocate a unique staging name")
}

// Inspect looks up p below the root without following links. Missing parents
// and a missing target return [ErrNotFound]; a link or reparse point in a
// parent component returns [ErrPathChanged]. The target itself may be reported
// as OutputSymlink or OutputOther.
func (r *Root) Inspect(p RelativePath) (Existing, error) {
	if err := p.validate(); err != nil {
		return Existing{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.dir == nil {
		return Existing{}, fail("inspect", p.String(), ErrClosed, nil)
	}
	info, err := inspectPath(r.dir, p)
	if err != nil {
		return Existing{}, fail("inspect", p.String(), nil, err)
	}
	return info, nil
}

// Close releases the root handle. It does not close staging handles; call
// [Root.Cleanup] before closing the root.
func (r *Root) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	d := r.dir
	r.dir = nil
	if d == nil {
		return nil
	}
	if err := d.close(); err != nil {
		return fail("close root", "", nil, err)
	}
	return nil
}
