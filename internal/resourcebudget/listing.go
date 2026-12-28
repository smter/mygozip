package resourcebudget

import (
	"fmt"
	"math"
	"sync"
)

// ListingEntryOverheadBytes is the fixed per-entry estimate used when a host
// assembles a listing. The measured host peak for 20,000 synthetic entries was
// about 369/473/602 bytes per entry at path lengths 24/128/255; the conservative
// formula is:
//
//	ListingEntryOverheadBytes + len(path) + len(linkTarget) + len(method)
//
// This is a policy estimate for bounded listing assembly, not a physical hard
// memory limit: Go runtime/GC overhead, maps, guards and UI caches are not
// measured by it.
const ListingEntryOverheadBytes int64 = 640

// ListingLimits bounds one listing assembly. MaxEntries and MaxBytes must be
// positive. They come from Policy.ListingLimits for a normal policy.
type ListingLimits struct {
	MaxEntries int
	MaxBytes   int64
}

// Validate checks the listing limits at a trust boundary.
func (l ListingLimits) Validate() error {
	if l.MaxEntries < 1 {
		return fmt.Errorf("%w: listing max entries must be positive", ErrInvalid)
	}
	if l.MaxBytes < 1 {
		return fmt.Errorf("%w: listing max bytes must be positive", ErrInvalid)
	}
	return nil
}

// ListingMeter incrementally accounts for entries as pages arrive. It never
// truncates a listing: the first Add that would exceed either limit fails with
// a *BudgetError (errors.Is ErrBudget), leaves the accepted counters unchanged,
// and makes the failure sticky so later Add calls cannot append a partial tail.
// Rebuild a new meter for a retry. Methods are safe for concurrent use.
type ListingMeter struct {
	mu      sync.Mutex
	limits  ListingLimits
	entries int
	bytes   int64
	failed  error
}

// NewListingMeter validates limits and returns an empty meter.
func NewListingMeter(limits ListingLimits) (*ListingMeter, error) {
	if err := limits.Validate(); err != nil {
		return nil, err
	}
	return &ListingMeter{limits: limits}, nil
}

// Limits returns the limits this meter enforces.
func (m *ListingMeter) Limits() ListingLimits { return m.limits }

// Entries returns the number of accepted entries.
func (m *ListingMeter) Entries() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.entries
}

// Bytes returns the estimated bytes of accepted entries.
func (m *ListingMeter) Bytes() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.bytes
}

// Err returns the first sticky refusal, if any.
func (m *ListingMeter) Err() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.failed
}

func estimateListingEntry(path, linkTarget, method string) (int64, error) {
	total := ListingEntryOverheadBytes
	for _, n := range [...]int{len(path), len(linkTarget), len(method)} {
		if int64(n) > math.MaxInt64-total {
			return 0, fmt.Errorf("%w: listing estimate overflows int64", ErrInvalid)
		}
		total += int64(n)
	}
	return total, nil
}

// Add accounts for one listing entry. The entry is fully accepted or rejected
// as a whole: a refused entry is never counted partially. Entry count is
// checked before estimated bytes; on refusal the first error is sticky.
func (m *ListingMeter) Add(path, linkTarget, method string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failed != nil {
		return m.failed
	}
	estimate, err := estimateListingEntry(path, linkTarget, method)
	if err != nil {
		m.failed = err
		return err
	}
	if m.entries >= m.limits.MaxEntries {
		value := int64(m.entries)
		if value < math.MaxInt64 {
			value++
		}
		err := &BudgetError{Kind: LimitListingEntries, Limit: int64(m.limits.MaxEntries), Value: value}
		m.failed = err
		return err
	}
	if m.bytes > m.limits.MaxBytes-estimate {
		value := int64(math.MaxInt64)
		if m.bytes <= math.MaxInt64-estimate {
			value = m.bytes + estimate
		}
		err := &BudgetError{Kind: LimitListingBytes, Limit: m.limits.MaxBytes, Value: value}
		m.failed = err
		return err
	}
	m.entries++
	m.bytes += estimate
	return nil
}
