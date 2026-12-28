package resourcebudget

import "fmt"

// Policy is the shared logical resource policy. Every field except
// PerFileBytes is required and must be within its documented range; zero or a
// negative value is invalid rather than a request for a default or for an
// unlimited amount. PerFileBytes is the one documented exception: zero means
// "no extra per-file cap" (an omitted cap, never an unlimited run).
//
// All byte values are logical policy ceilings measured in bytes. They are not
// physical disk blocks, RSS, an OS quota, or an OS sandbox. A policy can be
// lowered or raised within the hard bounds; lowering never revokes an already
// admitted lease (see Budget.SetPolicy).
type Policy struct {
	MaxRunBytes       int64 `json:"maxRunBytes"`
	SharedBytes       int64 `json:"sharedBytes"`
	MaxConcurrentRuns int   `json:"maxConcurrentRuns"`
	MaxEntries        int   `json:"maxEntries"`
	MaxListingBytes   int64 `json:"maxListingBytes"`
	PerFileBytes      int64 `json:"perFileBytes,omitempty"`
}

// Auto (default) policy values. These are engineering defaults, not a
// measurement of physical memory or disk capacity.
const (
	DefaultMaxRunBytes       int64 = 64 << 30  // 64 GiB logical per run
	DefaultSharedBytes       int64 = 128 << 30 // 128 GiB logical across runs
	DefaultMaxConcurrentRuns       = 2
	DefaultMaxEntries              = 500_000
	DefaultMaxListingBytes   int64 = 256 << 20 // 256 MiB estimated listing memory
	DefaultPerFileBytes      int64 = 0         // no extra per-file cap
)

// Hard bounds for a Custom policy. Raising a limit is allowed only inside
// these bounds; values that could overflow int64 accounting are never valid.
const (
	mib = int64(1 << 20)
	gib = int64(1 << 30)
	tib = int64(1 << 40)

	minRunBytes       = mib
	maxRunBytes       = tib
	minSharedBytes    = mib
	maxSharedBytes    = 4 * tib
	minConcurrentRuns = 1
	maxConcurrentRuns = 8
	minEntries        = 1
	maxEntries        = 10_000_000
	minListingBytes   = mib
	maxListingBytes   = 2 * gib
)

// DefaultPolicy returns the Auto policy. It is the only place the Auto
// defaults are defined; settings and hosts can compare a decoded Custom
// policy against it.
func DefaultPolicy() Policy {
	return Policy{
		MaxRunBytes:       DefaultMaxRunBytes,
		SharedBytes:       DefaultSharedBytes,
		MaxConcurrentRuns: DefaultMaxConcurrentRuns,
		MaxEntries:        DefaultMaxEntries,
		MaxListingBytes:   DefaultMaxListingBytes,
		PerFileBytes:      DefaultPerFileBytes,
	}
}

// Validate checks a policy at a trust boundary. Required fields must be
// positive and inside the hard bounds; sharedBytes must cover maxRunBytes;
// perFileBytes must be zero or at most maxRunBytes. The returned error wraps
// ErrInvalid and does not echo caller-supplied strings.
func (p Policy) Validate() error {
	switch {
	case p.MaxRunBytes < minRunBytes || p.MaxRunBytes > maxRunBytes:
		return fmt.Errorf("%w: maxRunBytes must be between 1 MiB and 1 TiB", ErrInvalid)
	case p.SharedBytes < minSharedBytes || p.SharedBytes > maxSharedBytes:
		return fmt.Errorf("%w: sharedBytes must be between 1 MiB and 4 TiB", ErrInvalid)
	case p.SharedBytes < p.MaxRunBytes:
		return fmt.Errorf("%w: sharedBytes must be at least maxRunBytes", ErrInvalid)
	case p.MaxConcurrentRuns < minConcurrentRuns || p.MaxConcurrentRuns > maxConcurrentRuns:
		return fmt.Errorf("%w: maxConcurrentRuns must be between 1 and 8", ErrInvalid)
	case p.MaxEntries < minEntries || p.MaxEntries > maxEntries:
		return fmt.Errorf("%w: maxEntries must be between 1 and 10000000", ErrInvalid)
	case p.MaxListingBytes < minListingBytes || p.MaxListingBytes > maxListingBytes:
		return fmt.Errorf("%w: maxListingBytes must be between 1 MiB and 2 GiB", ErrInvalid)
	case p.PerFileBytes < 0 || p.PerFileBytes > p.MaxRunBytes:
		return fmt.Errorf("%w: perFileBytes must be zero or at most maxRunBytes", ErrInvalid)
	}
	return nil
}

// ListingLimits returns the listing-meter limits derived from this policy.
func (p Policy) ListingLimits() ListingLimits {
	return ListingLimits{MaxEntries: p.MaxEntries, MaxBytes: p.MaxListingBytes}
}
