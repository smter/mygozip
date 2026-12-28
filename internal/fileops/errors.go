package fileops

import (
	"errors"
	"fmt"
)

// Sentinel errors classify failures callers branch on. Wrapped errors keep the
// underlying cause available through errors.Is and errors.As.
var (
	// ErrInvalidRequest marks a malformed request or an unsafe name/path.
	ErrInvalidRequest = errors.New("fileops: invalid request")
	// ErrUnsupported marks an operation, entry type, or platform this package
	// does not implement. A missing trash adapter is reported this way.
	ErrUnsupported = errors.New("fileops: unsupported")
	// ErrConflict marks existing target entries that the chosen conflict policy
	// will not replace. Run never silently overwrites or merges.
	ErrConflict = errors.New("fileops: target exists")
	// ErrConfirmationRequired marks a missing explicit confirmation, or a
	// replace policy without one identity confirmation per conflict.
	ErrConfirmationRequired = errors.New("fileops: explicit confirmation required")
	// ErrConfirmationMismatch marks a confirmation issued for another plan or
	// for targets/identities that do not match the plan.
	ErrConfirmationMismatch = errors.New("fileops: confirmation does not match plan")
	// ErrPlanStale marks a target root, parent directory, or target entry whose
	// identity changed after the plan or confirmation was recorded.
	ErrPlanStale = errors.New("fileops: plan is stale")
	// ErrSourceChanged marks a source tree or entry that changed after the plan
	// was made or while it was being read. Source data is left untouched.
	ErrSourceChanged = errors.New("fileops: source changed")
	// ErrSelfDescend marks a copy or move whose target directory lies inside one
	// of the source directories.
	ErrSelfDescend = errors.New("fileops: target is inside a source directory")
	// ErrSamePath marks a source and target that name the same entry.
	ErrSamePath = errors.New("fileops: source and target are the same entry")
	// ErrOverlap marks source selections where one item contains another.
	ErrOverlap = errors.New("fileops: source selections overlap")
	// ErrPathCollision marks target paths that collide exactly, by case folding,
	// or by Unicode normalization, or a file used as a parent path.
	ErrPathCollision = errors.New("fileops: target path collision")
	// ErrUnsafeLink marks a symbolic link that is absolute or escapes the target
	// root. Links are never followed; unsafe links are refused before any write.
	ErrUnsafeLink = errors.New("fileops: unsafe symbolic link")
	// ErrTrashFailed marks a trash adapter failure or a trash adapter that
	// reported success while the source entry still exists.
	ErrTrashFailed = errors.New("fileops: trash failed")
)

// ConflictError reports target entries that block a run under the current
// conflict policy. Unwrap returns ErrConflict.
type ConflictError struct {
	// Conflicts lists every blocking target entry observed at the preflight
	// point, with the identity a caller needs for a Replace confirmation.
	Conflicts []Conflict
}

// Error implements error.
func (e *ConflictError) Error() string {
	if e == nil {
		return ErrConflict.Error()
	}
	if len(e.Conflicts) == 1 {
		c := e.Conflicts[0]
		return fmt.Sprintf("%s: %s (existing %s)", ErrConflict, c.Target, c.Kind)
	}
	return fmt.Sprintf("%s: %d existing target entries", ErrConflict, len(e.Conflicts))
}

// Unwrap exposes ErrConflict to errors.Is.
func (e *ConflictError) Unwrap() error { return ErrConflict }

func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidRequest, fmt.Sprintf(format, args...))
}

func unsupportedf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrUnsupported, fmt.Sprintf(format, args...))
}

func staleCause(format string, cause error, args ...any) error {
	return fmt.Errorf("%w: %s: %w", ErrPlanStale, fmt.Sprintf(format, args...), cause)
}

func joinCleanup(err error, cleanup func() error) error {
	cerr := cleanup()
	if cerr == nil {
		return err
	}
	if err == nil {
		return cerr
	}
	return errors.Join(err, cerr)
}
