package resourcebudget

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
)

var (
	// ErrBudget is the sentinel for a pure resource-budget refusal. A host can
	// map errors.Is(err, ErrBudget) or errors.As(err, *BudgetError) to its
	// QuotaExceeded code; this package does not import archive/engine errors.
	ErrBudget = errors.New("resource budget limit exceeded")
	// ErrLeaseRetained reports a normal Release on a retained lease. Retained
	// bytes stay charged until CleanupProven is called on that same lease;
	// a warning or another lease can never release them.
	ErrLeaseRetained = errors.New("resource budget: retained lease bytes require CleanupProven")
)

// BudgetLimit names which logical budget a BudgetError refused.
type BudgetLimit string

const (
	// LimitRunBytes is a run ceiling refusal (for example a create input that
	// cannot fit the derived run split).
	LimitRunBytes BudgetLimit = "runBytes"
	// LimitListingEntries is the listing entry-count limit.
	LimitListingEntries BudgetLimit = "listingEntries"
	// LimitListingBytes is the estimated listing byte limit.
	LimitListingBytes BudgetLimit = "listingBytes"
)

// BudgetError is a typed resource-limit refusal. Limit and Value are numeric
// logical byte/entry counts; no task id, path or other untrusted text is ever
// included in its message. A host maps this type (or ErrBudget) to its quota
// error rather than to I/O or invalid-request errors.
type BudgetError struct {
	Kind  BudgetLimit
	Limit int64
	Value int64
}

// Error implements error.
func (e *BudgetError) Error() string {
	if e == nil {
		return "<nil>"
	}
	switch e.Kind {
	case LimitRunBytes:
		return fmt.Sprintf("resource budget: run bytes limit exceeded (limit %d, value %d)", e.Limit, e.Value)
	case LimitListingEntries:
		return fmt.Sprintf("resource budget: listing entries limit exceeded (limit %d, value %d)", e.Limit, e.Value)
	case LimitListingBytes:
		return fmt.Sprintf("resource budget: listing bytes limit exceeded (limit %d, value %d)", e.Limit, e.Value)
	default:
		return fmt.Sprintf("resource budget: %s limit exceeded (limit %d, value %d)", e.Kind, e.Limit, e.Value)
	}
}

// Unwrap makes errors.Is(err, ErrBudget) true for every BudgetError.
func (e *BudgetError) Unwrap() error { return ErrBudget }

// Admission is one request to reserve a run ceiling and concurrency slots.
// TaskID is an opaque key and is never included in errors. A staging run must
// reserve its full Policy.MaxRunBytes; Policy.RunAdmission builds that request.
// A normal run asks for one slot; an exclusive run asks for every slot and can
// only be admitted while no other run is active (it never preempts a running
// lease). Bytes below MaxRunBytes are accepted as the reserved ceiling chosen
// by the caller; requests above policy are invalid, not queued.
type Admission struct {
	TaskID    string
	Bytes     int64
	Slots     int
	Exclusive bool
}

// RunAdmission builds the full-ceiling Admission for one staging run under
// this policy. exclusive requests every concurrency slot so the admitted run
// is alone; normal requests one slot.
func (p Policy) RunAdmission(taskID string, exclusive bool) Admission {
	slots := 1
	if exclusive {
		slots = p.MaxConcurrentRuns
	}
	return Admission{TaskID: taskID, Bytes: p.MaxRunBytes, Slots: slots, Exclusive: exclusive}
}

// AdmissionStatus is the result state of a non-blocking admission attempt.
type AdmissionStatus uint8

const (
	// AdmissionGranted means Lease is non-nil and the run may start.
	AdmissionGranted AdmissionStatus = iota
	// AdmissionWaiting means no lease was granted. The request was not queued;
	// Reason says what blocked it and the caller may retry or use Acquire.
	AdmissionWaiting
)

// String returns a stable diagnostic name.
func (s AdmissionStatus) String() string {
	switch s {
	case AdmissionGranted:
		return "granted"
	case AdmissionWaiting:
		return "waiting"
	default:
		return "unknown"
	}
}

// WaitReason names why an admission cannot be granted yet.
type WaitReason string

const (
	// WaitReasonExclusive means an exclusive request is blocked by an active
	// run; it never preempts one.
	WaitReasonExclusive WaitReason = "exclusive"
	// WaitReasonBytes means the shared logical byte budget is full.
	WaitReasonBytes WaitReason = "bytes"
	// WaitReasonSlots means no concurrency slot is free.
	WaitReasonSlots WaitReason = "slots"
	// WaitReasonFIFO means an earlier queued Acquire waiter must be served
	// first; TryAdmit never overtakes the FIFO queue.
	WaitReasonFIFO WaitReason = "fifo"
)

// AdmissionResult is the result of a non-blocking Budget.TryAdmit. When the
// status is AdmissionWaiting the request holds no lease and is not queued;
// Reason is then non-empty.
type AdmissionResult struct {
	Lease  *Lease
	Status AdmissionStatus
	Reason WaitReason
}

// QueueState is a read-only observation of the fair admission queue. A
// waiting admission holds no lease and consumes no bytes or slots.
type QueueState struct {
	Waiting     int
	HeadBlocked WaitReason
}

// Usage is a consistent snapshot of a Budget. UsedBytes is the sum of active
// and retained reserved bytes; ActiveBytes = UsedBytes - RetainedBytes. After
// a policy is lowered, UsedBytes may legitimately exceed Policy.SharedBytes
// until existing leases settle; new admissions wait until it fits.
type Usage struct {
	Policy         Policy
	UsedBytes      int64
	ActiveBytes    int64
	RetainedBytes  int64
	ActiveSlots    int
	ActiveLeases   int
	RetainedLeases int
	Queue          QueueState
}

// Budget is the shared admission ledger for staged runs. It reserves logical
// run ceilings and concurrency slots, grants them in FIFO order, and tracks
// active versus retained leases. It is safe for concurrent use and performs no
// I/O. A queued waiter receives a Lease only after it is admitted; queued work
// holds no lease.
type Budget struct {
	mu            sync.Mutex
	policy        Policy
	usedBytes     int64
	activeSlots   int
	retainedBytes int64
	leases        map[string]*leaseState
	waiters       []*waiter
}

type waiter struct {
	adm   Admission
	ready chan struct{}
	lease *Lease
	err   error
}

// NewBudget validates p and returns an empty budget.
func NewBudget(p Policy) (*Budget, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &Budget{policy: p, leases: make(map[string]*leaseState)}, nil
}

// Policy returns the current policy snapshot.
func (b *Budget) Policy() Policy {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.policy
}

// SetPolicy validates and installs a new policy. Active leases keep the bytes
// and slots they were admitted with and are never revoked; used bytes may
// exceed the new sharedBytes until those leases settle. Queued requests are
// revalidated against the new policy immediately: a request that is no longer
// structurally valid is removed and its Acquire returns ErrInvalid, while the
// remaining waiters are dispatched in FIFO order. Lowering a limit never
// deadlocks the queue: a structurally valid head waits only for existing
// leases to finish or for CleanupProven to release retained bytes.
func (b *Budget) SetPolicy(p Policy) error {
	if err := p.Validate(); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.policy = p
	kept := make([]*waiter, 0, len(b.waiters))
	for _, w := range b.waiters {
		if err := validateAdmission(p, w.adm); err != nil {
			w.err = err
			close(w.ready)
			continue
		}
		kept = append(kept, w)
	}
	b.waiters = kept
	b.dispatchLocked()
	return nil
}

// TryAdmit attempts an immediate non-blocking admission. It never queues and
// never overtakes an earlier Acquire waiter; when the queue is non-empty it
// returns AdmissionWaiting with WaitReasonFIFO. On success the caller owns the
// Lease and must settle it exactly once with Release, Retain, or CleanupProven.
func (b *Budget) TryAdmit(adm Admission) (AdmissionResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := validateAdmission(b.policy, adm); err != nil {
		return AdmissionResult{}, err
	}
	if b.taskPresentLocked(adm.TaskID) {
		return AdmissionResult{}, duplicateAdmission()
	}
	if len(b.waiters) > 0 {
		return AdmissionResult{Status: AdmissionWaiting, Reason: WaitReasonFIFO}, nil
	}
	if reason := b.blockReasonLocked(adm); reason != "" {
		return AdmissionResult{Status: AdmissionWaiting, Reason: reason}, nil
	}
	return AdmissionResult{Lease: b.admitLocked(adm), Status: AdmissionGranted}, nil
}

// Acquire reserves an admission, waiting in FIFO order until it can be
// granted or ctx is done. While queued it holds no lease and consumes no
// capacity. Cancellation removes the waiter (waking later waiters when the
// head is removed) and returns ctx.Err(); if admission raced with
// cancellation, the just-granted lease is released before returning. A nil
// ctx is treated as context.Background. Invalid or duplicate requests fail
// with ErrInvalid without queueing.
func (b *Budget) Acquire(ctx context.Context, adm Admission) (*Lease, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	b.mu.Lock()
	if err := validateAdmission(b.policy, adm); err != nil {
		b.mu.Unlock()
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		b.mu.Unlock()
		return nil, err
	}
	if b.taskPresentLocked(adm.TaskID) {
		b.mu.Unlock()
		return nil, duplicateAdmission()
	}
	if len(b.waiters) == 0 && b.blockReasonLocked(adm) == "" {
		lease := b.admitLocked(adm)
		b.mu.Unlock()
		return lease, nil
	}
	w := &waiter{adm: adm, ready: make(chan struct{})}
	b.waiters = append(b.waiters, w)
	b.dispatchLocked()
	b.mu.Unlock()
	select {
	case <-w.ready:
		if w.err != nil {
			return nil, w.err
		}
		if err := ctx.Err(); err != nil {
			_ = w.lease.Release()
			return nil, err
		}
		return w.lease, nil
	case <-ctx.Done():
		b.mu.Lock()
		if w.lease != nil {
			lease := w.lease
			b.mu.Unlock()
			_ = lease.Release()
			return nil, ctx.Err()
		}
		if b.removeWaiterLocked(w) {
			b.dispatchLocked()
		}
		b.mu.Unlock()
		return nil, ctx.Err()
	}
}

// Usage returns a consistent snapshot.
func (b *Budget) Usage() Usage {
	b.mu.Lock()
	defer b.mu.Unlock()
	u := Usage{
		Policy:        b.policy,
		UsedBytes:     b.usedBytes,
		ActiveBytes:   b.usedBytes - b.retainedBytes,
		RetainedBytes: b.retainedBytes,
		ActiveSlots:   b.activeSlots,
		Queue:         b.queueStateLocked(),
	}
	for _, s := range b.leases {
		switch s.state {
		case LeaseActive:
			u.ActiveLeases++
		case LeaseRetained:
			u.RetainedLeases++
		}
	}
	return u
}

// QueueState returns a consistent snapshot of the wait queue.
func (b *Budget) QueueState() QueueState {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.queueStateLocked()
}

// Lease is a handle to one admitted reservation. Copying a Lease value is safe:
// every copy points at the same unexported canonical state, so the reservation
// is settled at most once and no copy can spend or retain another lease accounting.
// A queued or waiting request has no Lease. A nil Lease pointer or zero Lease
// is invalid: query methods return zero values (State returns LeaseInvalid) and
// settlement methods return an error matching ErrInvalid instead of panicking.
type Lease struct {
	s *leaseState
}

type leaseState struct {
	budget    *Budget
	taskID    string
	bytes     int64
	slots     int
	exclusive bool
	state     LeaseState
}

// LeaseState is the settlement state of a Lease.
type LeaseState uint8

const (
	// LeaseActive holds its bytes and slots.
	LeaseActive LeaseState = iota
	// LeaseRetained holds its bytes but no longer holds slots; only
	// CleanupProven on this lease can release the retained bytes.
	LeaseRetained
	// LeaseReleased holds nothing and its task id is free for reuse.
	LeaseReleased
	// LeaseInvalid is reported by State for a nil or zero Lease handle. It is
	// never the state of an admitted reservation.
	LeaseInvalid
)

// String returns a stable diagnostic name.
func (s LeaseState) String() string {
	switch s {
	case LeaseActive:
		return "active"
	case LeaseRetained:
		return "retained"
	case LeaseReleased:
		return "released"
	case LeaseInvalid:
		return "invalid"
	default:
		return "unknown"
	}
}

func (l *Lease) handle() *leaseState {
	if l == nil {
		return nil
	}
	return l.s
}

func invalidLeaseError() error {
	return fmt.Errorf("%w: lease is nil, zero, or not admitted", ErrInvalid)
}

// TaskID returns the opaque key this lease was admitted for, or empty for an
// invalid handle.
func (l *Lease) TaskID() string {
	if s := l.handle(); s != nil {
		return s.taskID
	}
	return ""
}

// Bytes returns the reserved ceiling in logical bytes. It stays charged while
// active or retained; an invalid handle reports zero.
func (l *Lease) Bytes() int64 {
	if s := l.handle(); s != nil {
		return s.bytes
	}
	return 0
}

// Slots returns the slot reservation granted at admission. Slots are released
// by Retain or by final settlement; an invalid handle reports zero.
func (l *Lease) Slots() int {
	if s := l.handle(); s != nil {
		return s.slots
	}
	return 0
}

// Exclusive reports whether admission required the run to be alone.
func (l *Lease) Exclusive() bool {
	if s := l.handle(); s != nil {
		return s.exclusive
	}
	return false
}

// State returns the canonical lease state, or LeaseInvalid for a nil or zero
// handle.
func (l *Lease) State() LeaseState {
	s := l.handle()
	if s == nil || s.budget == nil {
		return LeaseInvalid
	}
	b := s.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	return s.state
}

// Release settles an active lease after cleanup was proven: both its bytes and
// slots are freed and queued admissions are dispatched. All value copies see
// and settle the same canonical state. It is idempotent for a released lease.
// Calling Release on a retained lease does not free retained bytes and returns
// ErrLeaseRetained; call CleanupProven on that same lease once cleanup is
// explicitly proven.
func (l *Lease) Release() error {
	s := l.handle()
	if s == nil || s.budget == nil {
		return invalidLeaseError()
	}
	b := s.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	switch s.state {
	case LeaseReleased:
		return nil
	case LeaseRetained:
		return ErrLeaseRetained
	case LeaseActive:
		if err := b.settleLocked(s); err != nil {
			return err
		}
		b.dispatchLocked()
		return nil
	default:
		return invalidLeaseError()
	}
}

// Retain records that cleanup was not proven. It immediately frees the
// concurrency slots of the lease (so another run may start if its bytes still
// fit) but keeps all reserved bytes charged. It is idempotent on a retained
// lease and fails on an already released lease. Retained bytes remain until
// CleanupProven is called on this same lease or the process exits; warnings
// never release them.
func (l *Lease) Retain() error {
	s := l.handle()
	if s == nil || s.budget == nil {
		return invalidLeaseError()
	}
	b := s.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	switch s.state {
	case LeaseRetained:
		if err := b.requireCanonicalLocked(s); err != nil {
			return err
		}
		return nil
	case LeaseReleased:
		return fmt.Errorf("%w: cannot retain a released lease", ErrInvalid)
	case LeaseActive:
		if err := b.requireCanonicalLocked(s); err != nil {
			return err
		}
		if b.usedBytes < s.bytes || b.activeSlots < s.slots || b.retainedBytes > math.MaxInt64-s.bytes {
			return fmt.Errorf("%w: lease accounting underflow or overflow", ErrInvalid)
		}
		b.activeSlots -= s.slots
		b.retainedBytes += s.bytes
		s.state = LeaseRetained
		b.dispatchLocked()
		return nil
	default:
		return invalidLeaseError()
	}
}

// CleanupProven is the explicit proof that cleanup for this lease completed.
// It releases the retained bytes of the lease (and, if still active, its slots)
// and dispatches queued admissions. It only ever settles this canonical lease,
// is idempotent on a released lease, and is the only operation that can free
// bytes retained by Retain. Calling it through another lease cannot release
// these bytes.
func (l *Lease) CleanupProven() error {
	s := l.handle()
	if s == nil || s.budget == nil {
		return invalidLeaseError()
	}
	b := s.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	switch s.state {
	case LeaseReleased:
		return nil
	case LeaseActive, LeaseRetained:
		if err := b.settleLocked(s); err != nil {
			return err
		}
		b.dispatchLocked()
		return nil
	default:
		return invalidLeaseError()
	}
}

// requireCanonicalLocked checks that s is still the exact state registered for
// its task. The caller holds b.mu. It keeps settlement on the canonical
// reservation even when callers hold value copies of the Lease handle.
func (b *Budget) requireCanonicalLocked(s *leaseState) error {
	if s == nil || s.budget != b || s.taskID == "" {
		return invalidLeaseError()
	}
	if cur, ok := b.leases[s.taskID]; !ok || cur != s {
		return invalidLeaseError()
	}
	return nil
}

func (b *Budget) admitLocked(adm Admission) *Lease {
	s := &leaseState{
		budget:    b,
		taskID:    adm.TaskID,
		bytes:     adm.Bytes,
		slots:     adm.Slots,
		exclusive: adm.Exclusive,
		state:     LeaseActive,
	}
	b.usedBytes += adm.Bytes
	b.activeSlots += adm.Slots
	b.leases[adm.TaskID] = s
	return &Lease{s: s}
}

func (b *Budget) settleLocked(s *leaseState) error {
	if s == nil || s.budget != b {
		return invalidLeaseError()
	}
	if s.state == LeaseReleased {
		return nil
	}
	if err := b.requireCanonicalLocked(s); err != nil {
		return err
	}
	if b.usedBytes < s.bytes {
		return fmt.Errorf("%w: lease byte accounting underflow", ErrInvalid)
	}
	switch s.state {
	case LeaseActive:
		if b.activeSlots < s.slots {
			return fmt.Errorf("%w: lease slot accounting underflow", ErrInvalid)
		}
		b.activeSlots -= s.slots
	case LeaseRetained:
		if b.retainedBytes < s.bytes {
			return fmt.Errorf("%w: retained byte accounting underflow", ErrInvalid)
		}
		b.retainedBytes -= s.bytes
	default:
		return fmt.Errorf("%w: unknown lease state", ErrInvalid)
	}
	b.usedBytes -= s.bytes
	s.state = LeaseReleased
	delete(b.leases, s.taskID)
	return nil
}

// blockReasonLocked reports why adm cannot be granted right now, or "" when it
// can. The fixed check order is exclusive (active run), bytes, then slots.
func (b *Budget) blockReasonLocked(adm Admission) WaitReason {
	if adm.Exclusive && b.activeSlots != 0 {
		return WaitReasonExclusive
	}
	if b.usedBytes > b.policy.SharedBytes || adm.Bytes > b.policy.SharedBytes-b.usedBytes {
		return WaitReasonBytes
	}
	if !adm.Exclusive && (b.activeSlots > b.policy.MaxConcurrentRuns || adm.Slots > b.policy.MaxConcurrentRuns-b.activeSlots) {
		return WaitReasonSlots
	}
	return ""
}

func validateAdmission(p Policy, adm Admission) error {
	if adm.TaskID == "" {
		return fmt.Errorf("%w: admission task id is required", ErrInvalid)
	}
	if adm.Bytes <= 0 || adm.Bytes > p.MaxRunBytes {
		return fmt.Errorf("%w: admission bytes must be positive and within maxRunBytes", ErrInvalid)
	}
	if adm.Exclusive {
		if adm.Slots != p.MaxConcurrentRuns {
			return fmt.Errorf("%w: an exclusive admission must request every concurrency slot", ErrInvalid)
		}
		return nil
	}
	if adm.Slots < 1 || adm.Slots > p.MaxConcurrentRuns {
		return fmt.Errorf("%w: admission slots must be between 1 and maxConcurrentRuns", ErrInvalid)
	}
	return nil
}

func duplicateAdmission() error {
	return fmt.Errorf("%w: task already holds or waits for a resource lease", ErrInvalid)
}

func (b *Budget) taskPresentLocked(taskID string) bool {
	if _, ok := b.leases[taskID]; ok {
		return true
	}
	for _, w := range b.waiters {
		if w.adm.TaskID == taskID {
			return true
		}
	}
	return false
}

func (b *Budget) removeWaiterLocked(w *waiter) bool {
	for i, cur := range b.waiters {
		if cur != w {
			continue
		}
		copy(b.waiters[i:], b.waiters[i+1:])
		b.waiters[len(b.waiters)-1] = nil
		b.waiters = b.waiters[:len(b.waiters)-1]
		return true
	}
	return false
}

// dispatchLocked grants waiters strictly in FIFO order. A waiter that is no
// longer structurally valid under the current policy is failed and skipped so
// it can never block the queue forever; the first valid waiter that cannot fit
// stops the loop and remains head.
func (b *Budget) dispatchLocked() {
	for len(b.waiters) > 0 {
		w := b.waiters[0]
		if err := validateAdmission(b.policy, w.adm); err != nil {
			b.waiters[0] = nil
			b.waiters = b.waiters[1:]
			w.err = err
			close(w.ready)
			continue
		}
		if b.blockReasonLocked(w.adm) != "" {
			return
		}
		b.waiters[0] = nil
		b.waiters = b.waiters[1:]
		w.lease = b.admitLocked(w.adm)
		close(w.ready)
	}
}

func (b *Budget) queueStateLocked() QueueState {
	q := QueueState{Waiting: len(b.waiters)}
	if len(b.waiters) > 0 {
		q.HeadBlocked = b.blockReasonLocked(b.waiters[0].adm)
	}
	return q
}
