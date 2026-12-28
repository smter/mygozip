//go:build darwin || linux || windows

package safefs

import (
	"errors"
)

// Cleanup removes the staging directory and everything below it using the
// stage handle (or a reopened handle checked against the stage identity), then
// removes the staging name from the root only if it still names that same
// directory. It is idempotent after success and closes the stage handle.
func (r *Root) Cleanup(stage *Stage) (Cleanup, error) {
	var out Cleanup
	if stage == nil {
		return out, failf("cleanup", "", ErrNotOwner, "nil stage")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.dir == nil {
		return out, fail("cleanup", stage.name, ErrClosed, nil)
	}
	stage.mu.Lock()
	defer stage.mu.Unlock()
	if stage.cleaned {
		return out, nil
	}
	if stage.root != r {
		return out, fail("cleanup", stage.name, ErrNotOwner, nil)
	}

	var d dirHandle
	owned := false
	if stage.dir != nil && !stage.closed {
		d = stage.dir
	} else {
		reopened, err := r.dir.openDir(stage.name)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				stage.cleaned = true
				stage.closed = true
				return out, nil
			}
			return out, fail("cleanup", stage.name, nil, err)
		}
		id, ierr := reopened.identity()
		if ierr != nil {
			reopened.close()
			return out, fail("cleanup", stage.name, nil, ierr)
		}
		if id != stage.id {
			reopened.close()
			return out, failf("cleanup", stage.name, ErrPathChanged, "staging path no longer names the opened stage")
		}
		d = reopened
		owned = true
	}

	if err := removeDirContents(d, &out); err != nil {
		if owned {
			d.close()
		}
		return out, fail("cleanup", stage.name, nil, err)
	}
	if err := d.close(); err != nil {
		if stage.dir == d {
			stage.dir = nil
			stage.closed = true
		}
		return out, fail("cleanup", stage.name, nil, err)
	}
	if stage.dir == d {
		stage.dir = nil
	}
	stage.closed = true

	info, ierr := r.dir.inspect(stage.name)
	if ierr != nil {
		if errors.Is(ierr, ErrNotFound) {
			stage.cleaned = true
			return out, nil
		}
		return out, fail("cleanup", stage.name, nil, ierr)
	}
	if info.Kind != OutputDir || info.Identity != stage.id {
		return out, failf("cleanup", stage.name, ErrPathChanged, "staging name now refers to a different entry; leaving it untouched")
	}
	if err := r.dir.rmdir(stage.name); err != nil {
		if errors.Is(err, ErrNotFound) {
			stage.cleaned = true
			return out, nil
		}
		return out, fail("cleanup", stage.name, nil, err)
	}
	out.Dirs++
	stage.cleaned = true
	return out, nil
}

func removeDirContents(d dirHandle, out *Cleanup) error {
	names, err := d.entries()
	if err != nil {
		return err
	}
	for _, name := range names {
		info, ierr := d.inspect(name)
		if ierr != nil {
			if errors.Is(ierr, ErrNotFound) {
				continue
			}
			return ierr
		}
		if info.Kind == OutputDir {
			child, oerr := d.openDir(name)
			if oerr != nil {
				if errors.Is(oerr, ErrNotFound) {
					continue
				}
				return oerr
			}
			rerr := removeDirContents(child, out)
			cerr := child.close()
			if rerr != nil {
				return rerr
			}
			if cerr != nil {
				return cerr
			}
			if rmdirErr := d.rmdir(name); rmdirErr != nil {
				if errors.Is(rmdirErr, ErrNotFound) {
					continue
				}
				return rmdirErr
			}
			out.Dirs++
			continue
		}
		if unlinkErr := d.unlink(name); unlinkErr != nil {
			if errors.Is(unlinkErr, ErrNotFound) {
				continue
			}
			return unlinkErr
		}
		if info.Kind == OutputSymlink {
			out.Links++
		} else {
			out.Files++
		}
	}
	return nil
}
