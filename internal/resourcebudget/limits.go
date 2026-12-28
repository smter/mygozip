// Package resourcebudget is the pure logical-byte ledger used by a staged
// write. It tracks reserved logical extents before bytes reach the staging
// filesystem and has no I/O or third-party dependencies.
package resourcebudget

import (
	"errors"
	"fmt"
)

var (
	// ErrLimit reports that an operation would exceed the configured stage or
	// per-file byte budget. It is distinct from I/O and invalid-operation errors.
	ErrLimit = errors.New("stage byte budget exceeded")
	// ErrInvalid reports an invalid ledger operation: arithmetic overflow, a
	// negative size or position, an operation on a closed file, or a duplicate open.
	ErrInvalid = errors.New("invalid stage byte operation")
)

// Limits is the byte budget for one staged write request. TotalBytes is
// required and must be positive. PerFileBytes is optional: zero means no
// per-file cap, and a positive value must not exceed TotalBytes.
//
// The budget counts logical file extents (regular files), not allocated disk
// blocks. It is a per-request limit, not a whole-disk quota.
//
// A file's high-water is the greatest logical extent it has reserved: writes
// extend it, a forward seek or growing truncate reserves the sparse extent,
// rewrites add nothing, and truncating down never releases it. A seek past the
// remaining budget is rejected before the underlying seek. Only a successful
// unlink releases a file's reservation.
type Limits struct {
	TotalBytes   int64 `json:"totalBytes"`
	PerFileBytes int64 `json:"perFileBytes,omitempty"`
}

// Validate checks the limits at a trust boundary. The returned error wraps
// ErrInvalid and never contains a caller-supplied value.
func (l Limits) Validate() error {
	if l.TotalBytes <= 0 {
		return fmt.Errorf("%w: totalBytes must be positive", ErrInvalid)
	}
	if l.PerFileBytes < 0 {
		return fmt.Errorf("%w: perFileBytes must not be negative", ErrInvalid)
	}
	if l.PerFileBytes > l.TotalBytes {
		return fmt.Errorf("%w: perFileBytes must not exceed totalBytes", ErrInvalid)
	}
	return nil
}
