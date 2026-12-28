package resourcebudget

import (
	"fmt"
	"math"
	"sync"
)

// Ledger accounts for the logical extents reserved in one staging output.
// Every file keeps its current offset, logical size and high-water reserved
// span. The stage total is the sum of the reserved spans of files that have
// not been unlinked. A rewrite, seek backwards or truncate down never lowers
// the high-water mark; only a successful unlink releases a reservation.
//
// The first failure is sticky: once an operation is rejected, later
// operations return that same failure until the request is torn down. This
// makes a budget or accounting failure fail closed even if the caller ignores
// the error. Abort/release after an unlink remains possible so cleanup does
// not depend on the failure being cleared.
type Ledger struct {
	mu     sync.Mutex
	limits Limits
	total  int64
	files  map[string]*File
	failed error
}

// NewLedger validates limits and returns an empty ledger.
func NewLedger(limits Limits) (*Ledger, error) {
	if err := limits.Validate(); err != nil {
		return nil, err
	}
	return &Ledger{limits: limits, files: make(map[string]*File)}, nil
}

// Limits returns the budget this ledger enforces.
func (l *Ledger) Limits() Limits { return l.limits }

// TotalBytes returns the currently reserved stage total.
func (l *Ledger) TotalBytes() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.total
}

// Err returns the first recorded failure, if any.
func (l *Ledger) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.failed
}

// Fail records an I/O or other non-budget failure without releasing any
// reservation. The first failure wins.
func (l *Ledger) Fail(err error) {
	if err == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failed == nil {
		l.failed = err
	}
}

// Open registers one file for the lifetime of the stage output. The key is
// opaque to the ledger and is never included in errors. The returned File
// must be closed on success or released after its staged file was unlinked.
func (l *Ledger) Open(key string) (*File, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failed != nil {
		return nil, l.failed
	}
	if key == "" {
		return nil, l.failLocked(fmt.Errorf("%w: empty file key", ErrInvalid))
	}
	if _, exists := l.files[key]; exists {
		return nil, l.failLocked(fmt.Errorf("%w: file already opened", ErrInvalid))
	}
	f := &File{ledger: l, key: key}
	l.files[key] = f
	return f, nil
}

func (l *Ledger) failLocked(err error) error {
	if l.failed == nil {
		l.failed = err
	}
	return l.failed
}

// reserveLocked applies a projected offset/size/high-water state after the
// operation has been checked for arithmetic overflow and budget limits. It
// raises the reservation before the caller performs any I/O.
func (l *Ledger) reserveLocked(f *File, nextOffset, nextSize, nextHigh int64) error {
	if l.failed != nil {
		return l.failed
	}
	if nextHigh < f.high {
		return l.failLocked(fmt.Errorf("%w: reservation would go backwards", ErrInvalid))
	}
	delta := nextHigh - f.high
	if delta > 0 && l.total > math.MaxInt64-delta {
		return l.failLocked(fmt.Errorf("%w: stage byte accounting overflow", ErrInvalid))
	}
	total := l.total + delta
	if l.limits.PerFileBytes > 0 && nextHigh > l.limits.PerFileBytes {
		return l.failLocked(fmt.Errorf("%w: per-file byte budget", ErrLimit))
	}
	if total > l.limits.TotalBytes {
		return l.failLocked(fmt.Errorf("%w: total stage byte budget", ErrLimit))
	}
	f.offset, f.size, f.high = nextOffset, nextSize, nextHigh
	l.total = total
	return nil
}

// File is one open or retained file in a Ledger. Its methods are safe for
// concurrent use, though the stage output calls them serially.
type File struct {
	ledger   *Ledger
	key      string
	offset   int64
	size     int64
	high     int64
	closed   bool
	released bool
}

// Offset returns the logical write position. It is exposed for tests and
// callers that reconcile a seek result against the underlying handle.
func (f *File) Offset() int64 {
	f.ledger.mu.Lock()
	defer f.ledger.mu.Unlock()
	return f.offset
}

// Size returns the current logical file size.
func (f *File) Size() int64 {
	f.ledger.mu.Lock()
	defer f.ledger.mu.Unlock()
	return f.size
}

// HighWater returns the reserved span for this file.
func (f *File) HighWater() int64 {
	f.ledger.mu.Lock()
	defer f.ledger.mu.Unlock()
	return f.high
}

// Write reserves the extent a write of n bytes at the current offset would
// create. It must be called before the bytes are written. The reservation is
// kept if the subsequent I/O fails; the caller records that failure with
// Ledger.Fail, so a failed write never refunds budget while the file exists.
func (f *File) Write(n int64) error {
	l := f.ledger
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failed != nil {
		return l.failed
	}
	if f.closed || f.released {
		return l.failLocked(fmt.Errorf("%w: write on a closed staged file", ErrInvalid))
	}
	if n < 0 {
		return l.failLocked(fmt.Errorf("%w: negative write length", ErrInvalid))
	}
	if f.offset > math.MaxInt64-n {
		return l.failLocked(fmt.Errorf("%w: write offset overflow", ErrInvalid))
	}
	end := f.offset + n
	size := f.size
	if end > size {
		size = end
	}
	high := f.high
	if size > high {
		high = size
	}
	return l.reserveLocked(f, end, size, high)
}

// Seek validates the resulting position and reserves it as a high-water span.
// A seek beyond the current end is treated as a reservation even before a
// write materializes the hole; this keeps a large sparse seek from bypassing
// the budget. Seeking backwards does not release anything.
func (f *File) Seek(offset int64, whence int) (int64, error) {
	l := f.ledger
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failed != nil {
		return 0, l.failed
	}
	if f.closed || f.released {
		return 0, l.failLocked(fmt.Errorf("%w: seek on a closed staged file", ErrInvalid))
	}
	var base int64
	switch whence {
	case 0:
		base = 0
	case 1:
		base = f.offset
	case 2:
		base = f.size
	default:
		return 0, l.failLocked(fmt.Errorf("%w: invalid seek origin", ErrInvalid))
	}
	if offset > 0 {
		if base > math.MaxInt64-offset {
			return 0, l.failLocked(fmt.Errorf("%w: seek offset overflow", ErrInvalid))
		}
	} else if offset < 0 {
		if offset == math.MinInt64 || -offset > base {
			return 0, l.failLocked(fmt.Errorf("%w: seek before start", ErrInvalid))
		}
	}
	target := base + offset
	high := f.high
	if target > high {
		high = target
	}
	if err := l.reserveLocked(f, target, f.size, high); err != nil {
		return 0, err
	}
	return target, nil
}

// Truncate reserves the projected size before the underlying file is resized.
// Growing truncates count the sparse hole toward the high-water mark; shrinking
// truncates change only the logical size and never refund budget.
func (f *File) Truncate(size int64) error {
	l := f.ledger
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failed != nil {
		return l.failed
	}
	if f.closed || f.released {
		return l.failLocked(fmt.Errorf("%w: truncate on a closed staged file", ErrInvalid))
	}
	if size < 0 {
		return l.failLocked(fmt.Errorf("%w: negative truncate size", ErrInvalid))
	}
	high := f.high
	if size > high {
		high = size
	}
	return l.reserveLocked(f, f.offset, size, high)
}

// Close marks a retained staged file complete. Its high-water reservation is
// kept: the file remains in the stage until the host cleans or commits it.
func (f *File) Close() error {
	l := f.ledger
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failed != nil {
		return l.failed
	}
	if f.released {
		return l.failLocked(fmt.Errorf("%w: close after release", ErrInvalid))
	}
	f.closed = true
	return nil
}

// Release drops this file's reservation after the caller has unlinked the
// staged file successfully. It is never valid before a successful unlink: a
// closed retained file still occupies the stage and cannot be released here.
// A failed unlink must leave the reservation in place; callers must only call
// Release on the success path of their unlink operation.
func (f *File) Release() error {
	l := f.ledger
	l.mu.Lock()
	defer l.mu.Unlock()
	if f.released {
		return nil
	}
	if f.closed {
		return l.failLocked(fmt.Errorf("%w: cannot release a closed staged file", ErrInvalid))
	}
	if l.total < f.high {
		return l.failLocked(fmt.Errorf("%w: stage byte accounting underflow", ErrInvalid))
	}
	l.total -= f.high
	f.released = true
	return nil
}
