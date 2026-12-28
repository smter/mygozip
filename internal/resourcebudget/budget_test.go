package resourcebudget

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const testRunBytes = int64(1) << 20

func budgetTestPolicy() Policy {
	p := DefaultPolicy()
	p.MaxRunBytes = testRunBytes
	p.SharedBytes = 2 * testRunBytes
	p.MaxConcurrentRuns = 2
	p.MaxEntries = 10
	p.MaxListingBytes = int64(1) << 20
	p.PerFileBytes = 0
	return p
}

func mustBudget(t *testing.T, p Policy) *Budget {
	t.Helper()
	b, err := NewBudget(p)
	if err != nil {
		t.Fatalf("NewBudget(%+v): %v", p, err)
	}
	return b
}

func mustTryAdmit(t *testing.T, b *Budget, adm Admission) *Lease {
	t.Helper()
	r, err := b.TryAdmit(adm)
	if err != nil {
		t.Fatalf("TryAdmit(%+v): %v", adm, err)
	}
	if r.Status != AdmissionGranted || r.Lease == nil {
		t.Fatalf("TryAdmit(%+v) = %+v, want granted lease", adm, r)
	}
	return r.Lease
}

func mustAcquire(t *testing.T, b *Budget, adm Admission) *Lease {
	t.Helper()
	l, err := b.Acquire(context.Background(), adm)
	if err != nil {
		t.Fatalf("Acquire(%+v): %v", adm, err)
	}
	if l == nil {
		t.Fatalf("Acquire(%+v) returned nil lease", adm)
	}
	return l
}

type acquireResult struct {
	lease *Lease
	err   error
}

func acquireAsync(b *Budget, ctx context.Context, adm Admission) <-chan acquireResult {
	ch := make(chan acquireResult, 1)
	go func() {
		l, err := b.Acquire(ctx, adm)
		ch <- acquireResult{lease: l, err: err}
	}()
	return ch
}

func waitAcquire(t *testing.T, ch <-chan acquireResult) acquireResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Acquire")
		return acquireResult{}
	}
}

func waitQueue(t *testing.T, b *Budget, want int) QueueState {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		q := b.QueueState()
		if q.Waiting == want {
			return q
		}
		if time.Now().After(deadline) {
			t.Fatalf("queue waiting = %d, want %d", q.Waiting, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func wantUsage(t *testing.T, b *Budget, used, active, retained int64, slots, activeLeases, retainedLeases, waiting int, head WaitReason) {
	t.Helper()
	u := b.Usage()
	if u.UsedBytes != used || u.ActiveBytes != active || u.RetainedBytes != retained ||
		u.ActiveSlots != slots || u.ActiveLeases != activeLeases || u.RetainedLeases != retainedLeases ||
		u.Queue.Waiting != waiting || u.Queue.HeadBlocked != head {
		t.Fatalf("usage = %+v, want used=%d active=%d retained=%d slots=%d activeLeases=%d retainedLeases=%d waiting=%d head=%q",
			u, used, active, retained, slots, activeLeases, retainedLeases, waiting, head)
	}
}

func requireZeroUsage(t *testing.T, b *Budget) {
	t.Helper()
	wantUsage(t, b, 0, 0, 0, 0, 0, 0, 0, "")
}

func TestBudgetAdmissionReleaseAndUsage(t *testing.T) {
	p := budgetTestPolicy()
	b := mustBudget(t, p)
	if u := b.Usage(); u.Policy != p || u.UsedBytes != 0 || u.ActiveLeases != 0 {
		t.Fatalf("empty usage = %+v", u)
	}
	if b.Policy() != p {
		t.Fatalf("Policy() = %+v, want %+v", b.Policy(), p)
	}
	r1, err := b.TryAdmit(p.RunAdmission("task-1", false))
	if err != nil {
		t.Fatal(err)
	}
	if r1.Status != AdmissionGranted || r1.Lease == nil || r1.Reason != "" {
		t.Fatalf("first admit = %+v", r1)
	}
	l1 := r1.Lease
	if l1.TaskID() != "task-1" || l1.Bytes() != testRunBytes || l1.Slots() != 1 || l1.Exclusive() || l1.State() != LeaseActive {
		t.Fatalf("lease = %+v", l1)
	}
	wantUsage(t, b, testRunBytes, testRunBytes, 0, 1, 1, 0, 0, "")
	if _, err := b.TryAdmit(p.RunAdmission("task-1", false)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("duplicate active admit = %v, want ErrInvalid", err)
	} else if strings.Contains(err.Error(), "task-1") {
		t.Fatalf("duplicate error leaked the task id: %q", err.Error())
	}
	l2 := mustTryAdmit(t, b, p.RunAdmission("task-2", false))
	wantUsage(t, b, 2*testRunBytes, 2*testRunBytes, 0, 2, 2, 0, 0, "")
	r3, err := b.TryAdmit(p.RunAdmission("task-3", false))
	if err != nil {
		t.Fatal(err)
	}
	if r3.Status != AdmissionWaiting || r3.Lease != nil || r3.Reason != WaitReasonBytes {
		t.Fatalf("third admit = %+v, want waiting on bytes", r3)
	}
	if q := b.QueueState(); q.Waiting != 0 || q.HeadBlocked != "" {
		t.Fatalf("TryAdmit queued the request: %+v", q)
	}
	wantUsage(t, b, 2*testRunBytes, 2*testRunBytes, 0, 2, 2, 0, 0, "")
	if _, err := b.TryAdmit(p.RunAdmission("task-2", false)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("duplicate second admit = %v, want ErrInvalid", err)
	}
	if err := l1.Release(); err != nil {
		t.Fatalf("first release: %v", err)
	}
	if err := l1.Release(); err != nil {
		t.Fatalf("second release: %v", err)
	}
	if l1.State() != LeaseReleased {
		t.Fatalf("state after release = %v", l1.State())
	}
	wantUsage(t, b, testRunBytes, testRunBytes, 0, 1, 1, 0, 0, "")
	l3 := mustTryAdmit(t, b, p.RunAdmission("task-3", false))
	wantUsage(t, b, 2*testRunBytes, 2*testRunBytes, 0, 2, 2, 0, 0, "")
	if err := l2.Release(); err != nil {
		t.Fatal(err)
	}
	if err := l3.Release(); err != nil {
		t.Fatal(err)
	}
	requireZeroUsage(t, b)
	again := mustTryAdmit(t, b, p.RunAdmission("task-1", false))
	if again.TaskID() != "task-1" {
		t.Fatalf("reused lease = %+v", again)
	}
	if err := again.Release(); err != nil {
		t.Fatal(err)
	}
	requireZeroUsage(t, b)
}

func TestBudgetAdmissionValidationAndWaitReasons(t *testing.T) {
	p := budgetTestPolicy()
	b := mustBudget(t, p)
	invalid := []struct {
		name string
		adm  Admission
	}{
		{"empty task id", Admission{TaskID: "", Bytes: testRunBytes, Slots: 1}},
		{"zero bytes", Admission{TaskID: "x", Bytes: 0, Slots: 1}},
		{"negative bytes", Admission{TaskID: "x", Bytes: -1, Slots: 1}},
		{"bytes above max run", Admission{TaskID: "x", Bytes: testRunBytes + 1, Slots: 1}},
		{"zero slots", Admission{TaskID: "x", Bytes: testRunBytes, Slots: 0}},
		{"negative slots", Admission{TaskID: "x", Bytes: testRunBytes, Slots: -1}},
		{"slots above concurrency", Admission{TaskID: "x", Bytes: testRunBytes, Slots: 3}},
		{"exclusive without all slots", Admission{TaskID: "x", Bytes: testRunBytes, Slots: 1, Exclusive: true}},
		{"exclusive zero slots", Admission{TaskID: "x", Bytes: testRunBytes, Slots: 0, Exclusive: true}},
		{"exclusive too many slots", Admission{TaskID: "x", Bytes: testRunBytes, Slots: 3, Exclusive: true}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := b.TryAdmit(tc.adm); !errors.Is(err, ErrInvalid) {
				t.Fatalf("TryAdmit(%+v) = %v, want ErrInvalid", tc.adm, err)
			}
			if l, err := b.Acquire(context.Background(), tc.adm); !errors.Is(err, ErrInvalid) || l != nil {
				t.Fatalf("Acquire(%+v) = %v, %v, want ErrInvalid and nil lease", tc.adm, l, err)
			}
			if q := b.QueueState(); q.Waiting != 0 {
				t.Fatalf("invalid admission queued: %+v", q)
			}
		})
	}
	requireZeroUsage(t, b)
	// A nil context behaves as context.Background.
	nilLease, err := b.Acquire(nil, p.RunAdmission("nil-context", false))
	if err != nil || nilLease == nil {
		t.Fatalf("Acquire(nil) = %v, %v", nilLease, err)
	}
	if err := nilLease.Release(); err != nil {
		t.Fatal(err)
	}
	requireZeroUsage(t, b)

	// Slot exhaustion with bytes still available.
	pSlot := budgetTestPolicy()
	pSlot.MaxConcurrentRuns = 1
	pSlot.SharedBytes = 2 * testRunBytes
	bSlot := mustBudget(t, pSlot)
	held := mustTryAdmit(t, bSlot, pSlot.RunAdmission("held", false))
	r, err := bSlot.TryAdmit(pSlot.RunAdmission("next", false))
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != AdmissionWaiting || r.Reason != WaitReasonSlots || r.Lease != nil {
		t.Fatalf("slot-blocked admit = %+v", r)
	}
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	requireZeroUsage(t, bSlot)

	// An exclusive request waits for an active run and never preempts it.
	bEx := mustBudget(t, p)
	held = mustTryAdmit(t, bEx, p.RunAdmission("held", false))
	r, err = bEx.TryAdmit(p.RunAdmission("exclusive", true))
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != AdmissionWaiting || r.Reason != WaitReasonExclusive || r.Lease != nil {
		t.Fatalf("exclusive while active = %+v", r)
	}
	wantUsage(t, bEx, testRunBytes, testRunBytes, 0, 1, 1, 0, 0, "")
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	lEx := mustTryAdmit(t, bEx, p.RunAdmission("exclusive", true))
	if !lEx.Exclusive() || lEx.Slots() != 2 || lEx.Bytes() != testRunBytes {
		t.Fatalf("exclusive lease = %+v", lEx)
	}
	r, err = bEx.TryAdmit(p.RunAdmission("normal-after-exclusive", false))
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != AdmissionWaiting || r.Reason != WaitReasonSlots || r.Lease != nil {
		t.Fatalf("normal while exclusive active = %+v", r)
	}
	if err := lEx.Release(); err != nil {
		t.Fatal(err)
	}
	requireZeroUsage(t, bEx)
}

func TestBudgetFIFOFairnessAndQueuedNoLease(t *testing.T) {
	p := budgetTestPolicy()
	p.SharedBytes = testRunBytes
	p.MaxConcurrentRuns = 1
	b := mustBudget(t, p)
	l1 := mustAcquire(t, b, p.RunAdmission("t1", false))
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	ch2 := acquireAsync(b, ctx2, p.RunAdmission("t2", false))
	if q := waitQueue(t, b, 1); q.HeadBlocked != WaitReasonBytes {
		t.Fatalf("head blocked reason = %q, want bytes", q.HeadBlocked)
	}
	ctx3, cancel3 := context.WithCancel(context.Background())
	defer cancel3()
	ch3 := acquireAsync(b, ctx3, p.RunAdmission("t3", false))
	waitQueue(t, b, 2)
	// Queued requests hold no lease: only t1 is charged.
	wantUsage(t, b, testRunBytes, testRunBytes, 0, 1, 1, 0, 2, WaitReasonBytes)
	if _, err := b.TryAdmit(p.RunAdmission("t3", false)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("duplicate queued admit = %v, want ErrInvalid", err)
	}
	if r, err := b.TryAdmit(p.RunAdmission("t4", false)); err != nil {
		t.Fatal(err)
	} else if r.Status != AdmissionWaiting || r.Reason != WaitReasonFIFO || r.Lease != nil {
		t.Fatalf("TryAdmit overtook the queue: %+v", r)
	}
	if q := b.QueueState(); q.Waiting != 2 || q.HeadBlocked != WaitReasonBytes {
		t.Fatalf("queue state after TryAdmit = %+v", q)
	}
	if err := l1.Release(); err != nil {
		t.Fatal(err)
	}
	res2 := waitAcquire(t, ch2)
	if res2.err != nil || res2.lease == nil {
		t.Fatalf("t2 result = %+v, want lease", res2)
	}
	if res2.lease.TaskID() != "t2" {
		t.Fatalf("t2 granted to %q", res2.lease.TaskID())
	}
	waitQueue(t, b, 1)
	// FIFO: t3 must not have overtaken t2 or started while t2 holds bytes.
	wantUsage(t, b, testRunBytes, testRunBytes, 0, 1, 1, 0, 1, WaitReasonBytes)
	if err := res2.lease.Release(); err != nil {
		t.Fatal(err)
	}
	res3 := waitAcquire(t, ch3)
	if res3.err != nil || res3.lease == nil || res3.lease.TaskID() != "t3" {
		t.Fatalf("t3 result = %+v, want lease for t3", res3)
	}
	wantUsage(t, b, testRunBytes, testRunBytes, 0, 1, 1, 0, 0, "")
	if err := res3.lease.Release(); err != nil {
		t.Fatal(err)
	}
	requireZeroUsage(t, b)
}

func TestBudgetExclusiveFIFOFairness(t *testing.T) {
	p := budgetTestPolicy()
	b := mustBudget(t, p)
	l1 := mustAcquire(t, b, p.RunAdmission("t1", false))
	ctxEx, cancelEx := context.WithCancel(context.Background())
	defer cancelEx()
	chEx := acquireAsync(b, ctxEx, p.RunAdmission("ex", true))
	if q := waitQueue(t, b, 1); q.HeadBlocked != WaitReasonExclusive {
		t.Fatalf("exclusive head reason = %q", q.HeadBlocked)
	}
	ch3 := acquireAsync(b, context.Background(), p.RunAdmission("t3", false))
	waitQueue(t, b, 2)
	// t3 would fit now but must wait behind the earlier exclusive request.
	wantUsage(t, b, testRunBytes, testRunBytes, 0, 1, 1, 0, 2, WaitReasonExclusive)
	if err := l1.Release(); err != nil {
		t.Fatal(err)
	}
	resEx := waitAcquire(t, chEx)
	if resEx.err != nil || resEx.lease == nil || !resEx.lease.Exclusive() || resEx.lease.Slots() != 2 {
		t.Fatalf("exclusive result = %+v", resEx)
	}
	waitQueue(t, b, 1)
	wantUsage(t, b, testRunBytes, testRunBytes, 0, 2, 1, 0, 1, WaitReasonSlots)
	if err := resEx.lease.Release(); err != nil {
		t.Fatal(err)
	}
	res3 := waitAcquire(t, ch3)
	if res3.err != nil || res3.lease == nil || res3.lease.TaskID() != "t3" {
		t.Fatalf("t3 result = %+v", res3)
	}
	wantUsage(t, b, testRunBytes, testRunBytes, 0, 1, 1, 0, 0, "")
	if err := res3.lease.Release(); err != nil {
		t.Fatal(err)
	}
	requireZeroUsage(t, b)
}

func TestBudgetCancelHeadWakesNext(t *testing.T) {
	p := budgetTestPolicy()
	b := mustBudget(t, p)
	l1 := mustAcquire(t, b, p.RunAdmission("t1", false))
	ctxEx, cancelEx := context.WithCancel(context.Background())
	defer cancelEx()
	chEx := acquireAsync(b, ctxEx, p.RunAdmission("ex", true))
	waitQueue(t, b, 1)
	ch3 := acquireAsync(b, context.Background(), p.RunAdmission("t3", false))
	waitQueue(t, b, 2)
	wantUsage(t, b, testRunBytes, testRunBytes, 0, 1, 1, 0, 2, WaitReasonExclusive)
	cancelEx()
	resEx := waitAcquire(t, chEx)
	if resEx.lease != nil || !errors.Is(resEx.err, context.Canceled) {
		t.Fatalf("cancelled head = %+v, want context.Canceled and no lease", resEx)
	}
	res3 := waitAcquire(t, ch3)
	if res3.err != nil || res3.lease == nil || res3.lease.TaskID() != "t3" {
		t.Fatalf("canceled head did not wake t3: %+v", res3)
	}
	// t1 is still active and t3 was admitted next: no partial recall.
	wantUsage(t, b, 2*testRunBytes, 2*testRunBytes, 0, 2, 2, 0, 0, "")
	if err := l1.Release(); err != nil {
		t.Fatal(err)
	}
	if err := res3.lease.Release(); err != nil {
		t.Fatal(err)
	}
	requireZeroUsage(t, b)
}

func TestBudgetCancelBeforeQueueAndRace(t *testing.T) {
	p := budgetTestPolicy()
	b := mustBudget(t, p)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if l, err := b.Acquire(ctx, p.RunAdmission("pre-canceled", false)); l != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled Acquire = %v, %v", l, err)
	}
	requireZeroUsage(t, b)

	pQ := budgetTestPolicy()
	pQ.SharedBytes = testRunBytes
	pQ.MaxConcurrentRuns = 1
	bQ := mustBudget(t, pQ)
	holdQ := mustAcquire(t, bQ, pQ.RunAdmission("hold", false))
	ctxQ, cancelQ := context.WithCancel(context.Background())
	chQ := acquireAsync(bQ, ctxQ, pQ.RunAdmission("waiting", false))
	waitQueue(t, bQ, 1)
	cancelQ()
	resQ := waitAcquire(t, chQ)
	if resQ.lease != nil || !errors.Is(resQ.err, context.Canceled) {
		t.Fatalf("queued cancel = %+v, want context.Canceled and no lease", resQ)
	}
	wantUsage(t, bQ, testRunBytes, testRunBytes, 0, 1, 1, 0, 0, "")
	if err := holdQ.Release(); err != nil {
		t.Fatal(err)
	}
	requireZeroUsage(t, bQ)

	// Cancellation racing with admission must never leak the lease.
	const rounds = 30
	for i := 0; i < rounds; i++ {
		pR := budgetTestPolicy()
		pR.SharedBytes = testRunBytes
		pR.MaxConcurrentRuns = 1
		bR := mustBudget(t, pR)
		holdR := mustAcquire(t, bR, pR.RunAdmission(fmt.Sprintf("hold-%d", i), false))
		ctxR, cancelR := context.WithCancel(context.Background())
		chR := acquireAsync(bR, ctxR, pR.RunAdmission(fmt.Sprintf("race-%d", i), false))
		waitQueue(t, bR, 1)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = holdR.Release()
		}()
		go func() {
			defer wg.Done()
			cancelR()
		}()
		resR := waitAcquire(t, chR)
		wg.Wait()
		cancelR()
		if resR.lease != nil && resR.err != nil {
			t.Fatalf("round %d returned both lease and error: %+v", i, resR)
		}
		if resR.lease == nil && resR.err == nil {
			t.Fatalf("round %d returned neither lease nor error", i)
		}
		if resR.err != nil && !errors.Is(resR.err, context.Canceled) {
			t.Fatalf("round %d error = %v, want context.Canceled", i, resR.err)
		}
		if resR.lease != nil {
			if err := resR.lease.Release(); err != nil {
				t.Fatalf("round %d release: %v", i, err)
			}
		}
		requireZeroUsage(t, bR)
	}
}

func TestBudgetRetainAndCleanupProven(t *testing.T) {
	p := budgetTestPolicy()
	b := mustBudget(t, p)
	l1 := mustAcquire(t, b, p.RunAdmission("t1", false))
	l2 := mustAcquire(t, b, p.RunAdmission("t2", false))
	if err := l1.Retain(); err != nil {
		t.Fatalf("Retain: %v", err)
	}
	if l1.State() != LeaseRetained {
		t.Fatalf("state after Retain = %v", l1.State())
	}
	if l1.Bytes() != testRunBytes || l1.Slots() != 1 {
		t.Fatalf("retained lease getters changed: %+v", l1)
	}
	wantUsage(t, b, 2*testRunBytes, testRunBytes, testRunBytes, 1, 1, 1, 0, "")
	if err := l1.Retain(); err != nil {
		t.Fatalf("second Retain: %v", err)
	}
	wantUsage(t, b, 2*testRunBytes, testRunBytes, testRunBytes, 1, 1, 1, 0, "")
	if err := l1.Release(); !errors.Is(err, ErrLeaseRetained) {
		t.Fatalf("Release on retained = %v, want ErrLeaseRetained", err)
	}
	if l1.State() != LeaseRetained {
		t.Fatalf("Release on retained changed state to %v", l1.State())
	}
	wantUsage(t, b, 2*testRunBytes, testRunBytes, testRunBytes, 1, 1, 1, 0, "")
	// Settling another lease never releases the retained bytes of l1.
	if err := l2.CleanupProven(); err != nil {
		t.Fatalf("CleanupProven l2: %v", err)
	}
	if l2.State() != LeaseReleased {
		t.Fatalf("l2 state = %v", l2.State())
	}
	wantUsage(t, b, testRunBytes, 0, testRunBytes, 0, 0, 1, 0, "")
	if err := l2.CleanupProven(); err != nil {
		t.Fatalf("second CleanupProven l2: %v", err)
	}
	if err := l2.Release(); err != nil {
		t.Fatalf("Release on released l2: %v", err)
	}
	wantUsage(t, b, testRunBytes, 0, testRunBytes, 0, 0, 1, 0, "")
	// The retained task id is still present until its own proof.
	if _, err := b.TryAdmit(p.RunAdmission("t1", false)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("admit retained task id = %v, want ErrInvalid", err)
	}
	if err := l1.CleanupProven(); err != nil {
		t.Fatalf("CleanupProven l1: %v", err)
	}
	if l1.State() != LeaseReleased {
		t.Fatalf("l1 state = %v", l1.State())
	}
	requireZeroUsage(t, b)
	if err := l1.CleanupProven(); err != nil {
		t.Fatalf("second CleanupProven l1: %v", err)
	}
	if err := l1.Release(); err != nil {
		t.Fatalf("Release on released l1: %v", err)
	}
	requireZeroUsage(t, b)
	if err := l1.Retain(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Retain on released l1 = %v, want ErrInvalid", err)
	}
	requireZeroUsage(t, b)
}

func TestBudgetRetainReleasesSlotButKeepsBytes(t *testing.T) {
	p := budgetTestPolicy()
	p.SharedBytes = 2 * testRunBytes
	p.MaxConcurrentRuns = 1
	b := mustBudget(t, p)
	l1 := mustAcquire(t, b, p.RunAdmission("t1", false))
	if err := l1.Retain(); err != nil {
		t.Fatal(err)
	}
	// The slot is free again even though l1 still holds its bytes.
	l2 := mustAcquire(t, b, p.RunAdmission("t2", false))
	wantUsage(t, b, 2*testRunBytes, testRunBytes, testRunBytes, 1, 1, 1, 0, "")
	if err := l2.Release(); err != nil {
		t.Fatal(err)
	}
	wantUsage(t, b, testRunBytes, 0, testRunBytes, 0, 0, 1, 0, "")
	if err := l1.CleanupProven(); err != nil {
		t.Fatal(err)
	}
	requireZeroUsage(t, b)

	// With no spare shared bytes, retained bytes block a new admission, and a
	// plain Release cannot free them. Only the same lease CleanupProven can.
	pTight := budgetTestPolicy()
	pTight.SharedBytes = testRunBytes
	pTight.MaxConcurrentRuns = 2
	bTight := mustBudget(t, pTight)
	l := mustAcquire(t, bTight, pTight.RunAdmission("t1", false))
	if err := l.Retain(); err != nil {
		t.Fatal(err)
	}
	ch := acquireAsync(bTight, context.Background(), pTight.RunAdmission("t2", false))
	if q := waitQueue(t, bTight, 1); q.HeadBlocked != WaitReasonBytes {
		t.Fatalf("tight retained head = %q, want bytes", q.HeadBlocked)
	}
	if err := l.Release(); !errors.Is(err, ErrLeaseRetained) {
		t.Fatalf("Release on tight retained = %v, want ErrLeaseRetained", err)
	}
	wantUsage(t, bTight, testRunBytes, 0, testRunBytes, 0, 0, 1, 1, WaitReasonBytes)
	if err := l.CleanupProven(); err != nil {
		t.Fatal(err)
	}
	res := waitAcquire(t, ch)
	if res.err != nil || res.lease == nil {
		t.Fatalf("t2 after cleanup = %+v", res)
	}
	wantUsage(t, bTight, testRunBytes, testRunBytes, 0, 1, 1, 0, 0, "")
	if err := res.lease.Release(); err != nil {
		t.Fatal(err)
	}
	requireZeroUsage(t, bTight)
}

func TestBudgetSetPolicyActiveFrozenAndLowered(t *testing.T) {
	pOld := budgetTestPolicy()
	pOld.MaxRunBytes = 2 * testRunBytes
	pOld.SharedBytes = 2 * testRunBytes
	pOld.MaxConcurrentRuns = 2
	b := mustBudget(t, pOld)
	l1 := mustAcquire(t, b, pOld.RunAdmission("t1", false))
	pNew := budgetTestPolicy()
	pNew.SharedBytes = testRunBytes
	if err := b.SetPolicy(pNew); err != nil {
		t.Fatalf("SetPolicy: %v", err)
	}
	if b.Policy() != pNew {
		t.Fatalf("Policy() = %+v, want %+v", b.Policy(), pNew)
	}
	// The active lease keeps the old admission even though it exceeds the new
	// shared limit; it is not revoked.
	if l1.State() != LeaseActive || l1.Bytes() != pOld.MaxRunBytes || l1.Slots() != 1 {
		t.Fatalf("active lease changed by SetPolicy: %+v", l1)
	}
	wantUsage(t, b, 2*testRunBytes, 2*testRunBytes, 0, 1, 1, 0, 0, "")
	if r, err := b.TryAdmit(pNew.RunAdmission("t2", false)); err != nil {
		t.Fatal(err)
	} else if r.Status != AdmissionWaiting || r.Reason != WaitReasonBytes || r.Lease != nil {
		t.Fatalf("new admission under lowered policy = %+v, want bytes wait", r)
	}
	ch := acquireAsync(b, context.Background(), pNew.RunAdmission("t2", false))
	q := waitQueue(t, b, 1)
	if q.HeadBlocked != WaitReasonBytes {
		t.Fatalf("lowered queue head = %q, want bytes", q.HeadBlocked)
	}
	// The queued request holds no lease.
	wantUsage(t, b, 2*testRunBytes, 2*testRunBytes, 0, 1, 1, 0, 1, WaitReasonBytes)
	if err := l1.Release(); err != nil {
		t.Fatal(err)
	}
	res := waitAcquire(t, ch)
	if res.err != nil || res.lease == nil {
		t.Fatalf("t2 after release = %+v", res)
	}
	wantUsage(t, b, testRunBytes, testRunBytes, 0, 1, 1, 0, 0, "")
	if err := res.lease.Release(); err != nil {
		t.Fatal(err)
	}
	requireZeroUsage(t, b)
}

func TestBudgetSetPolicyRevalidatesQueue(t *testing.T) {
	pOld := budgetTestPolicy()
	pOld.MaxRunBytes = 2 * testRunBytes
	pOld.SharedBytes = 2 * testRunBytes
	pOld.MaxConcurrentRuns = 2
	b := mustBudget(t, pOld)
	hold := mustAcquire(t, b, pOld.RunAdmission("hold", false))
	chBig := acquireAsync(b, context.Background(), Admission{TaskID: "big", Bytes: 2 * testRunBytes, Slots: 1})
	waitQueue(t, b, 1)
	chSmall := acquireAsync(b, context.Background(), Admission{TaskID: "small", Bytes: testRunBytes, Slots: 1})
	waitQueue(t, b, 2)
	pNew := budgetTestPolicy()
	pNew.SharedBytes = testRunBytes
	if err := b.SetPolicy(pNew); err != nil {
		t.Fatalf("SetPolicy: %v", err)
	}
	resBig := waitAcquire(t, chBig)
	if resBig.lease != nil || !errors.Is(resBig.err, ErrInvalid) {
		t.Fatalf("queued request invalidated by policy = %+v, want ErrInvalid", resBig)
	}
	// The smaller request remains valid under the new policy, still blocked by
	// the active old-policy lease until that lease settles.
	q := waitQueue(t, b, 1)
	if q.HeadBlocked != WaitReasonBytes {
		t.Fatalf("small head = %q, want bytes", q.HeadBlocked)
	}
	wantUsage(t, b, 2*testRunBytes, 2*testRunBytes, 0, 1, 1, 0, 1, WaitReasonBytes)
	if err := hold.Release(); err != nil {
		t.Fatal(err)
	}
	resSmall := waitAcquire(t, chSmall)
	if resSmall.err != nil || resSmall.lease == nil {
		t.Fatalf("small after hold release = %+v", resSmall)
	}
	wantUsage(t, b, testRunBytes, testRunBytes, 0, 1, 1, 0, 0, "")
	if err := resSmall.lease.Release(); err != nil {
		t.Fatal(err)
	}
	requireZeroUsage(t, b)

	// Lowering concurrency invalidates a queued exclusive request that asked
	// for the old slot count; the active lease is still untouched.
	pEx := budgetTestPolicy()
	bEx := mustBudget(t, pEx)
	hold2 := mustAcquire(t, bEx, pEx.RunAdmission("hold", false))
	ctxEx, cancelEx := context.WithCancel(context.Background())
	defer cancelEx()
	chEx := acquireAsync(bEx, ctxEx, pEx.RunAdmission("ex", true))
	waitQueue(t, bEx, 1)
	pExNew := pEx
	pExNew.MaxConcurrentRuns = 1
	if err := bEx.SetPolicy(pExNew); err != nil {
		t.Fatalf("SetPolicy concurrency: %v", err)
	}
	resEx := waitAcquire(t, chEx)
	if resEx.lease != nil || !errors.Is(resEx.err, ErrInvalid) {
		t.Fatalf("queued exclusive after concurrency change = %+v, want ErrInvalid", resEx)
	}
	if q := bEx.QueueState(); q.Waiting != 0 {
		t.Fatalf("queue after invalidated exclusive = %+v", q)
	}
	wantUsage(t, bEx, testRunBytes, testRunBytes, 0, 1, 1, 0, 0, "")
	if err := hold2.Release(); err != nil {
		t.Fatal(err)
	}
	requireZeroUsage(t, bEx)
}

func TestBudgetSetPolicyInvalidLeavesState(t *testing.T) {
	p := budgetTestPolicy()
	b := mustBudget(t, p)
	l := mustAcquire(t, b, p.RunAdmission("t1", false))
	bad := p
	bad.SharedBytes = 0
	if err := b.SetPolicy(bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("SetPolicy invalid = %v, want ErrInvalid", err)
	}
	if b.Policy() != p {
		t.Fatalf("invalid SetPolicy changed policy to %+v", b.Policy())
	}
	wantUsage(t, b, testRunBytes, testRunBytes, 0, 1, 1, 0, 0, "")
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	requireZeroUsage(t, b)
}

func TestBudgetSetPolicyLowerBelowRetained(t *testing.T) {
	pOld := budgetTestPolicy()
	pOld.MaxRunBytes = 2 * testRunBytes
	pOld.SharedBytes = 2 * testRunBytes
	b := mustBudget(t, pOld)
	l := mustAcquire(t, b, pOld.RunAdmission("t1", false))
	if err := l.Retain(); err != nil {
		t.Fatal(err)
	}
	pNew := budgetTestPolicy()
	pNew.SharedBytes = testRunBytes
	if err := b.SetPolicy(pNew); err != nil {
		t.Fatalf("SetPolicy: %v", err)
	}
	if err := l.Release(); !errors.Is(err, ErrLeaseRetained) {
		t.Fatalf("Release on retained after lowering = %v, want ErrLeaseRetained", err)
	}
	wantUsage(t, b, 2*testRunBytes, 0, 2*testRunBytes, 0, 0, 1, 0, "")
	ch := acquireAsync(b, context.Background(), pNew.RunAdmission("t2", false))
	q := waitQueue(t, b, 1)
	if q.HeadBlocked != WaitReasonBytes {
		t.Fatalf("retained lowering head = %q, want bytes", q.HeadBlocked)
	}
	wantUsage(t, b, 2*testRunBytes, 0, 2*testRunBytes, 0, 0, 1, 1, WaitReasonBytes)
	if err := l.CleanupProven(); err != nil {
		t.Fatal(err)
	}
	res := waitAcquire(t, ch)
	if res.err != nil || res.lease == nil {
		t.Fatalf("t2 after CleanupProven = %+v", res)
	}
	wantUsage(t, b, testRunBytes, testRunBytes, 0, 1, 1, 0, 0, "")
	if err := res.lease.Release(); err != nil {
		t.Fatal(err)
	}
	requireZeroUsage(t, b)
}

func TestBudgetOverflowAndUnderflowGuards(t *testing.T) {
	p := budgetTestPolicy()
	b := mustBudget(t, p)
	// White-box: an impossible used total near int64 max must block rather
	// than overflow an addition.
	b.mu.Lock()
	b.usedBytes = math.MaxInt64 - 10
	b.mu.Unlock()
	r, err := b.TryAdmit(p.RunAdmission("overflow", false))
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != AdmissionWaiting || r.Reason != WaitReasonBytes || r.Lease != nil {
		t.Fatalf("overflow admission = %+v, want bytes wait", r)
	}
	if u := b.Usage(); u.UsedBytes != math.MaxInt64-10 {
		t.Fatalf("used changed on blocked overflow: %+v", u)
	}
	// White-box: totals that do not cover an active lease are rejected as an
	// accounting error and never subtract into a negative value.
	b.mu.Lock()
	b.usedBytes = 0
	b.mu.Unlock()
	l := mustTryAdmit(t, b, p.RunAdmission("underflow", false))
	b.mu.Lock()
	b.usedBytes = 0
	b.mu.Unlock()
	if err := l.Release(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Release with underflowed accounting = %v, want ErrInvalid", err)
	}
	if l.State() != LeaseActive {
		t.Fatalf("failed settlement changed state to %v", l.State())
	}
	if b.Usage().UsedBytes != 0 {
		t.Fatalf("underflowed used = %d", b.Usage().UsedBytes)
	}
}

func TestBudgetConcurrentAcquireRelease(t *testing.T) {
	p := budgetTestPolicy()
	b := mustBudget(t, p)
	const workers = 24
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			l, err := b.Acquire(context.Background(), p.RunAdmission(fmt.Sprintf("worker-%d", i), false))
			if err != nil {
				errs <- err
				return
			}
			runtime.Gosched()
			if err := l.Release(); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	requireZeroUsage(t, b)
}
