package safefs

import (
	"errors"
	"fmt"
	"strconv"
)

var (
	// ErrUnsupported marks an operation this build or platform does not implement.
	ErrUnsupported = errors.New("safefs: unsupported")
	// ErrClosed marks use of a closed root, stage, or file handle.
	ErrClosed = errors.New("safefs: handle closed")
	// ErrInvalidPath marks a path that failed [ParseRelativePath] or link-target
	// validation.
	ErrInvalidPath = errors.New("safefs: invalid relative path")
	// ErrInvalidMapping marks a malformed output mapping.
	ErrInvalidMapping = errors.New("safefs: invalid output mapping")
	// ErrPathCollision marks two approved paths that collide under case folding
	// or Unicode normalization, or a file used as a parent path.
	ErrPathCollision = errors.New("safefs: path collision")
	// ErrInvalidIdentity marks an unparsable or missing file identity.
	ErrInvalidIdentity = errors.New("safefs: invalid file identity")
	// ErrExists marks an existing target that the selected overwrite policy
	// does not allow replacing, or an existing staging entry.
	ErrExists = errors.New("safefs: target exists")
	// ErrNotFound marks a path that is not present below the pinned handle.
	ErrNotFound = errors.New("safefs: path not found")
	// ErrPathChanged marks an identity mismatch, a replaced directory component,
	// or a symlink/junction/reparse point where a real entry was required.
	ErrPathChanged = errors.New("safefs: path identity or type changed")
	// ErrNotStaged marks a mapped entry missing from the staging tree.
	ErrNotStaged = errors.New("safefs: approved output missing from staging")
	// ErrStageMismatch marks staging content that differs from the approved
	// mapping in kind, link target, or an unapproved entry.
	ErrStageMismatch = errors.New("safefs: staging does not match approved mapping")
	// ErrNotOwner marks use of an inherited stage for commit or cleanup, or a
	// stage created by a different root.
	ErrNotOwner = errors.New("safefs: stage is not owned by this root")
)

// Error adds the operation, relative path, and a stable kind to an underlying
// error. Use errors.Is with the package sentinels.
type Error struct {
	Op   string
	Path string
	Kind error
	Err  error
}

func (e *Error) Error() string {
	msg := "safefs: " + e.Op
	if e.Path != "" {
		msg += " " + strconv.Quote(e.Path)
	}
	if e.Kind != nil {
		msg += ": " + e.Kind.Error()
	}
	if e.Err != nil && (e.Kind == nil || e.Err.Error() != e.Kind.Error()) {
		msg += ": " + e.Err.Error()
	}
	return msg
}

// Unwrap exposes both the stable kind and the underlying cause.
func (e *Error) Unwrap() []error {
	out := make([]error, 0, 2)
	if e.Kind != nil {
		out = append(out, e.Kind)
	}
	if e.Err != nil && e.Err != e.Kind {
		out = append(out, e.Err)
	}
	return out
}

func fail(op, path string, kind, err error) error {
	if err == nil {
		return &Error{Op: op, Path: path, Kind: kind}
	}
	return &Error{Op: op, Path: path, Kind: kind, Err: err}
}

func failf(op, path string, kind error, format string, args ...any) error {
	return &Error{Op: op, Path: path, Kind: kind, Err: fmt.Errorf(format, args...)}
}
