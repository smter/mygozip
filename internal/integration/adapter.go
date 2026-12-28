package integration

import "context"

// Adapter is the typed platform boundary implemented by the Windows and
// macOS integration backends (or by a fake adapter in tests). The core owns
// planning, ownership, confirmation, locking, ordering, verification,
// per-item rollback, and reporting; the adapter owns only platform reads and
// compare-and-set item mutations.
//
// All methods are called while the core holds its in-process and user-level
// lock for Apply and Cleanup. Info, Inspect, and Compile are pure read-only
// observations and must never create, change, or remove system items. They
// may be called without the lock by Inspect and Plan.
//
// Item IDs and Values are non-secret canonical strings chosen by the adapter.
// Values are included in plans and digests but only fingerprints are written
// to the ownership log, so adapters must still avoid placing secrets in
// values. Errors should be actionable and must not contain secrets. Templates
// may be shown in plans; keep messages free of secret material.
//
// Mutate must check mutation.Expect against the current live item immediately
// before changing it and return an error wrapping ErrPrecondition without
// changing anything when it does not match. A create expects absence; an
// update or delete expects the exact current value. Mutate must be
// all-or-nothing for that one item: either perform the requested change
// completely or leave the item unchanged and return an error. The core
// verifies every mutation with Inspect and compensates verified steps.
type Adapter interface {
	// Info reports platform capabilities, component modes, read-only/static
	// declarations, and blockers. It must be deterministic for a given build
	// and environment.
	Info(ctx context.Context) (PlatformInfo, error)
	// Inspect returns the live integration-relevant items without following
	// links or modifying anything.
	Inspect(ctx context.Context) (Snapshot, error)
	// Compile translates desired into the complete set of items that should
	// exist for the desired enabled components. It returns no items for
	// disabled components and must not return items for read-only,
	// unsupported, or blocked components. Item order is ignored.
	Compile(ctx context.Context, desired Desired) ([]Item, error)
	// Mutate performs one compare-and-set mutation. See the interface
	// contract above.
	Mutate(ctx context.Context, mutation Mutation) error
}
