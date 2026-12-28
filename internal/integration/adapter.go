package integration

import (
	"context"
	"errors"
)

// PartialMutationError wraps an adapter error and is the adapter's explicit
// attestation that its Mutate call changed the item before returning the
// error. It is optional: an adapter that cannot prove attribution should
// return a plain error, and the core will preserve any observed value that
// does not match the strict intended result as third-party state.
//
// Attestation is only a metadata claim from trusted Go adapter code. It must
// never be derived from a shell token, request payload, path, or other user
// input, and ordinary I/O or cancellation errors must not be wrapped unless
// the adapter actually observed its own item change. Future OS adapters that
// cannot determine whether their call changed the item must report unknown
// (plain error); the core treats an unknown observed value as third-party
// state. Attestation is not an authorization or a sandbox.
type PartialMutationError struct {
	Err error
	// Residual optionally binds this attestation to the exact item left by
	// the adapter's failed mutation. When non-nil, the core attributes a
	// post-failure observation only if it exactly matches this snapshot.
	// Without it, a bool attestation binds only the first successful
	// observation after the failed mutation and never a later changed value;
	// adapters that cannot rule out a replacement before that first successful
	// observation must bind Residual (or report unknown as a plain error).
	Residual *Item
}

func (e *PartialMutationError) Error() string {
	if e == nil || e.Err == nil {
		return "integration adapter partial mutation"
	}
	return e.Err.Error()
}

func (e *PartialMutationError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// MutationResidual reports that the adapter's own mutation changed the item.
func (e *PartialMutationError) MutationResidual() bool { return true }

// MutationResidualSnapshot returns the exact item snapshot bound to the
// attestation, when the adapter recorded one. The core compares a later
// observation with this snapshot by exact item identity and value before
// attributing or conditionally compensating it.
func (e *PartialMutationError) MutationResidualSnapshot() (Item, bool) {
	if e == nil || e.Residual == nil {
		return Item{}, false
	}
	return *e.Residual, true
}

// MutationResidualReporter is implemented by adapter errors that attest the
// adapter's Mutate call changed the item before failing. Returning true is a
// trusted metadata claim from Go adapter code about the adapter's own write,
// never about a concurrent third-party change and never derived from user
// input; the core still inspects the live item and compensates only the value
// it actually observes. Uncertain OS outcomes must return a plain error.
type MutationResidualReporter interface {
	error
	MutationResidual() bool
}

// MutationResidualSnapshotReporter is optionally implemented by a
// MutationResidualReporter that can bind its attestation to the exact item
// left by the failed mutation. The snapshot is the adapter's metadata claim
// about its own result, never a value from user input. If a later live
// observation differs from the bound snapshot, the core preserves it as
// third-party state instead of attributing it to the earlier mutation.
type MutationResidualSnapshotReporter interface {
	MutationResidualReporter
	MutationResidualSnapshot() (Item, bool)
}

// mutationResidualEvidence captures the attribution proof carried by an
// adapter error. ErrPrecondition always wins: it promises no change.
type mutationResidualEvidence struct {
	attested    bool
	snapshot    Item
	hasSnapshot bool
}

func mutationResidualEvidenceFromError(err error) mutationResidualEvidence {
	if err == nil || errors.Is(err, ErrPrecondition) {
		return mutationResidualEvidence{}
	}
	var reporter MutationResidualReporter
	if !errors.As(err, &reporter) || !reporter.MutationResidual() {
		return mutationResidualEvidence{}
	}
	ev := mutationResidualEvidence{attested: true}
	var snapshotReporter MutationResidualSnapshotReporter
	if errors.As(err, &snapshotReporter) {
		if item, ok := snapshotReporter.MutationResidualSnapshot(); ok {
			ev.snapshot = item
			ev.hasSnapshot = true
		}
	}
	return ev
}

// mutationResidualAttested reports whether err carries the adapter's explicit
// attestation that its mutation changed the item. ErrPrecondition always wins:
// it promises the item was untouched.
func mutationResidualAttested(err error) bool {
	return mutationResidualEvidenceFromError(err).attested
}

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
// update or delete expects the exact current value. ErrPrecondition is the
// adapter's promise that the item was not changed: the core preserves such an
// item as third-party state and neither compensates nor claims it.
//
// Platform APIs are not all globally transactional, so an adapter may return
// a non-nil error after its Mutate call changed the item. Such a change is
// attributed to the mutation only when the error carries the adapter's
// explicit attestation (see MutationResidualReporter and
// PartialMutationError) or when the observed item exactly matches the strict
// intended result of the step (the create/update target item, or absence
// after a delete). The core still inspects the live item and only
// conditionally compensates that exact observed value with its compare-and-set
// precondition; if compensation fails it records a retryable claim for that
// exact value.
//
// An attestation may bind the exact residual item snapshot (see
// MutationResidualSnapshotReporter). When a snapshot is bound, a later live
// observation is attributed only if it exactly equals that snapshot. Without
// a snapshot, a bool attestation can bind only the first successful
// observation after the failed mutation; it never authorizes attributing a
// later different value to the mutation. A bool-only attestation also cannot
// distinguish its own residual from a replacement made before that first
// successful observation; adapters that cannot rule out such a race must
// bind Residual (or report unknown as a plain error). A strict intended match
// is always compared exactly against the step's intended item (or intended
// absence for a delete).
//
// If the observation right after a failed mutation fails transiently, the
// core performs a small bounded retry and keeps the failed step's attribution
// conditions so that a later successful observation (including the final
// operation observation) can attribute and conditionally compensate or record
// a retryable claim under the same rules. Persistent observation failure is
// reported as unknown/incomplete and never writes or claims an unobserved
// value.
//
// An unattested change that matches neither the pre-state nor the intended
// result is treated as an external/third-party change: the core never writes,
// deletes, restores, or claims it, releases any stale ownership claim, and
// reports the conflict for manual inspection. ErrPrecondition always means
// the adapter made no change and is handled the same way (preserve, no
// claim). The core verifies every successful mutation with Inspect and
// compensates verified steps.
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
