package resourcebudget_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"mygozip/internal/resourcebudget"
)

const leaseCopyRunBytes = int64(1) << 20

func leaseCopyPolicy() resourcebudget.Policy {
	p := resourcebudget.DefaultPolicy()
	p.MaxRunBytes = leaseCopyRunBytes
	p.SharedBytes = 2 * leaseCopyRunBytes
	p.MaxConcurrentRuns = 2
	p.MaxEntries = 10
	p.MaxListingBytes = int64(1) << 20
	p.PerFileBytes = 0
	return p
}

func newLeaseCopyBudget(t *testing.T, p resourcebudget.Policy) *resourcebudget.Budget {
	t.Helper()
	b, err := resourcebudget.NewBudget(p)
	if err != nil {
		t.Fatalf("NewBudget: %v", err)
	}
	return b
}

func acquireLeaseCopy(t *testing.T, b *resourcebudget.Budget, p resourcebudget.Policy, taskID string, exclusive bool) *resourcebudget.Lease {
	t.Helper()
	l, err := b.Acquire(context.Background(), p.RunAdmission(taskID, exclusive))
	if err != nil {
		t.Fatalf("Acquire(%s): %v", taskID, err)
	}
	if l == nil {
		t.Fatalf("Acquire(%s) returned nil lease", taskID)
	}
	return l
}

func checkLeaseCopyUsage(t *testing.T, b *resourcebudget.Budget, used, active, retained int64, slots, activeLeases, retainedLeases, waiting int) {
	t.Helper()
	u := b.Usage()
	if u.UsedBytes != used || u.ActiveBytes != active || u.RetainedBytes != retained ||
		u.ActiveSlots != slots || u.ActiveLeases != activeLeases || u.RetainedLeases != retainedLeases ||
		u.Queue.Waiting != waiting {
		t.Fatalf("usage = %+v, want used=%d active=%d retained=%d slots=%d activeLeases=%d retainedLeases=%d waiting=%d",
			u, used, active, retained, slots, activeLeases, retainedLeases, waiting)
	}
}

func TestLeaseValueCopySharesCanonicalLifecycle(t *testing.T) {
	p := leaseCopyPolicy()
	b := newLeaseCopyBudget(t, p)
	l1 := acquireLeaseCopy(t, b, p, "task-1", false)
	l2 := acquireLeaseCopy(t, b, p, "task-2", false)
	checkLeaseCopyUsage(t, b, 2*leaseCopyRunBytes, 2*leaseCopyRunBytes, 0, 2, 2, 0, 0)

	dup := *l1
	dup2 := *l1
	if dup.TaskID() != "task-1" || dup.Bytes() != leaseCopyRunBytes || dup.Slots() != 1 || dup.Exclusive() {
		t.Fatalf("copy getters changed: %+v", dup)
	}
	if err := dup.Release(); err != nil {
		t.Fatalf("copy Release: %v", err)
	}
	if l1.State() != resourcebudget.LeaseReleased || dup.State() != resourcebudget.LeaseReleased || dup2.State() != resourcebudget.LeaseReleased {
		t.Fatalf("states after copy Release: l1=%v dup=%v dup2=%v, want released", l1.State(), dup.State(), dup2.State())
	}
	checkLeaseCopyUsage(t, b, leaseCopyRunBytes, leaseCopyRunBytes, 0, 1, 1, 0, 0)

	// Releasing the original and another copy must be idempotent and must not
	// touch task-2, which is still active and owns the remaining reservation.
	if err := l1.Release(); err != nil {
		t.Fatalf("original Release after copy Release: %v", err)
	}
	if err := dup2.Release(); err != nil {
		t.Fatalf("second copy Release: %v", err)
	}
	checkLeaseCopyUsage(t, b, leaseCopyRunBytes, leaseCopyRunBytes, 0, 1, 1, 0, 0)
	if l2.State() != resourcebudget.LeaseActive {
		t.Fatalf("l2 state = %v, want active", l2.State())
	}
	if err := l2.Release(); err != nil {
		t.Fatalf("l2 Release after copy settlement: %v", err)
	}
	checkLeaseCopyUsage(t, b, 0, 0, 0, 0, 0, 0, 0)

	// Capacity must be honored again after the copy settlement.
	l3 := acquireLeaseCopy(t, b, p, "task-3", false)
	l4 := acquireLeaseCopy(t, b, p, "task-4", false)
	r, err := b.TryAdmit(p.RunAdmission("task-5", false))
	if err != nil {
		t.Fatalf("TryAdmit(task-5): %v", err)
	}
	if r.Status != resourcebudget.AdmissionWaiting || r.Reason != resourcebudget.WaitReasonBytes || r.Lease != nil {
		t.Fatalf("admission past capacity = %+v, want waiting for bytes", r)
	}
	if err := l3.Release(); err != nil {
		t.Fatal(err)
	}
	if err := l4.Release(); err != nil {
		t.Fatal(err)
	}
	checkLeaseCopyUsage(t, b, 0, 0, 0, 0, 0, 0, 0)
}

func TestLeaseCopyMixedRetainReleaseCleanupProven(t *testing.T) {
	p := leaseCopyPolicy()
	b := newLeaseCopyBudget(t, p)
	l1 := acquireLeaseCopy(t, b, p, "task-1", false)
	l2 := acquireLeaseCopy(t, b, p, "task-2", false)
	ret := *l1
	rel := *l1
	cln := *l1

	if err := (&ret).Retain(); err != nil {
		t.Fatalf("copy Retain: %v", err)
	}
	for name, l := range map[string]*resourcebudget.Lease{"retain copy": &ret, "original": l1, "release copy": &rel, "cleanup copy": &cln} {
		if l.State() != resourcebudget.LeaseRetained {
			t.Errorf("%s state = %v, want retained", name, l.State())
		}
	}
	checkLeaseCopyUsage(t, b, 2*leaseCopyRunBytes, leaseCopyRunBytes, leaseCopyRunBytes, 1, 1, 1, 0)
	if err := (&ret).Retain(); err != nil {
		t.Fatalf("idempotent copy Retain: %v", err)
	}
	for name, l := range map[string]*resourcebudget.Lease{"release copy": &rel, "original": l1, "cleanup copy": &cln} {
		if err := l.Release(); !errors.Is(err, resourcebudget.ErrLeaseRetained) {
			t.Errorf("%s Release on retained = %v, want ErrLeaseRetained", name, err)
		}
	}
	checkLeaseCopyUsage(t, b, 2*leaseCopyRunBytes, leaseCopyRunBytes, leaseCopyRunBytes, 1, 1, 1, 0)

	if err := (&cln).CleanupProven(); err != nil {
		t.Fatalf("copy CleanupProven: %v", err)
	}
	for name, l := range map[string]*resourcebudget.Lease{"retain copy": &ret, "release copy": &rel, "cleanup copy": &cln, "original": l1} {
		if l.State() != resourcebudget.LeaseReleased {
			t.Errorf("%s state = %v, want released", name, l.State())
		}
	}
	checkLeaseCopyUsage(t, b, leaseCopyRunBytes, leaseCopyRunBytes, 0, 1, 1, 0, 0)
	if err := (&rel).CleanupProven(); err != nil {
		t.Fatalf("CleanupProven on released copy: %v", err)
	}
	if err := (&ret).Release(); err != nil {
		t.Fatalf("Release on released copy: %v", err)
	}
	if err := l1.Release(); err != nil {
		t.Fatalf("Release on original after copy settlement: %v", err)
	}
	checkLeaseCopyUsage(t, b, leaseCopyRunBytes, leaseCopyRunBytes, 0, 1, 1, 0, 0)

	after := *l1
	if after.State() != resourcebudget.LeaseReleased {
		t.Fatalf("copy of released lease state = %v, want released", after.State())
	}
	if err := (&after).Retain(); !errors.Is(err, resourcebudget.ErrInvalid) {
		t.Fatalf("Retain on released copy = %v, want ErrInvalid", err)
	}
	if err := (&after).CleanupProven(); err != nil {
		t.Fatalf("CleanupProven on released copy: %v", err)
	}
	if err := l2.Release(); err != nil {
		t.Fatalf("l2 Release: %v", err)
	}
	checkLeaseCopyUsage(t, b, 0, 0, 0, 0, 0, 0, 0)
}

func TestLeaseCopyConcurrentSettleRaceAndPolicyChange(t *testing.T) {
	const rounds = 30
	for round := 0; round < rounds; round++ {
		p := leaseCopyPolicy()
		b := newLeaseCopyBudget(t, p)
		l1 := acquireLeaseCopy(t, b, p, "task-1", false)
		l2 := acquireLeaseCopy(t, b, p, "task-2", false)
		relA := *l1
		relB := *l1
		ret := *l1
		clnA := *l1
		clnB := *l1
		pLower := leaseCopyPolicy()
		pLower.SharedBytes = leaseCopyRunBytes
		pLower.MaxConcurrentRuns = 1

		stop := make(chan struct{})
		var readers sync.WaitGroup
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_ = l1.State()
				_ = l1.TaskID()
				_ = l1.Bytes()
				_ = l1.Slots()
				_ = l1.Exclusive()
				_ = (&relA).State()
				_ = (&ret).State()
				_ = (&clnA).State()
				_ = l2.State()
				_ = b.Usage()
			}
		}()

		type opResult struct {
			name string
			err  error
		}
		results := make(chan opResult, 6)
		var wg sync.WaitGroup
		start := func(name string, fn func() error) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				results <- opResult{name: name, err: fn()}
			}()
		}
		start("release-a", func() error { return (&relA).Release() })
		start("release-b", func() error { return (&relB).Release() })
		start("retain", func() error { return (&ret).Retain() })
		start("cleanup-a", func() error { return (&clnA).CleanupProven() })
		start("cleanup-b", func() error { return (&clnB).CleanupProven() })
		start("set-policy", func() error { return b.SetPolicy(pLower) })
		wg.Wait()
		close(results)
		close(stop)
		readers.Wait()

		for res := range results {
			switch res.name {
			case "release-a", "release-b":
				if res.err != nil && !errors.Is(res.err, resourcebudget.ErrLeaseRetained) {
					t.Fatalf("round %d %s: %v", round, res.name, res.err)
				}
			case "retain":
				if res.err != nil && !errors.Is(res.err, resourcebudget.ErrInvalid) {
					t.Fatalf("round %d retain: %v", round, res.err)
				}
			case "cleanup-a", "cleanup-b", "set-policy":
				if res.err != nil {
					t.Fatalf("round %d %s: %v", round, res.name, res.err)
				}
			default:
				t.Fatalf("round %d unexpected op %q", round, res.name)
			}
		}
		for name, l := range map[string]*resourcebudget.Lease{"original": l1, "release-a": &relA, "release-b": &relB, "retain": &ret, "cleanup-a": &clnA, "cleanup-b": &clnB} {
			if l.State() != resourcebudget.LeaseReleased {
				t.Fatalf("round %d %s state = %v, want released", round, name, l.State())
			}
		}
		if got := b.Policy(); got != pLower {
			t.Fatalf("round %d policy = %+v, want %+v", round, got, pLower)
		}
		if l2.State() != resourcebudget.LeaseActive {
			t.Fatalf("round %d l2 state = %v, want active", round, l2.State())
		}
		checkLeaseCopyUsage(t, b, leaseCopyRunBytes, leaseCopyRunBytes, 0, 1, 1, 0, 0)
		if err := l2.Release(); err != nil {
			t.Fatalf("round %d l2 Release: %v", round, err)
		}
		checkLeaseCopyUsage(t, b, 0, 0, 0, 0, 0, 0, 0)
	}
}

func TestZeroAndNilLeaseMethodsAreSafe(t *testing.T) {
	var zero resourcebudget.Lease
	zeroCopy := zero
	var nilLease *resourcebudget.Lease
	nilCopy := nilLease
	handles := []struct {
		name  string
		lease *resourcebudget.Lease
	}{
		{"zero value", &zero},
		{"zero value copy", &zeroCopy},
		{"nil pointer", nilLease},
		{"nil pointer copy", nilCopy},
	}
	p := leaseCopyPolicy()
	b := newLeaseCopyBudget(t, p)
	live := acquireLeaseCopy(t, b, p, "live", false)
	for _, tc := range handles {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("invalid lease method panicked: %v", r)
				}
			}()
			if got := tc.lease.TaskID(); got != "" {
				t.Errorf("TaskID() = %q, want empty", got)
			}
			if got := tc.lease.Bytes(); got != 0 {
				t.Errorf("Bytes() = %d, want 0", got)
			}
			if got := tc.lease.Slots(); got != 0 {
				t.Errorf("Slots() = %d, want 0", got)
			}
			if tc.lease.Exclusive() {
				t.Error("Exclusive() = true, want false")
			}
			st := tc.lease.State()
			if st == resourcebudget.LeaseActive || st == resourcebudget.LeaseRetained || st == resourcebudget.LeaseReleased {
				t.Errorf("State() = %v, want an invalid state", st)
			}
			if st.String() != "invalid" {
				t.Errorf("State().String() = %q, want invalid", st.String())
			}
			if err := tc.lease.Release(); !errors.Is(err, resourcebudget.ErrInvalid) {
				t.Errorf("Release() = %v, want ErrInvalid", err)
			}
			if err := tc.lease.Retain(); !errors.Is(err, resourcebudget.ErrInvalid) {
				t.Errorf("Retain() = %v, want ErrInvalid", err)
			}
			if err := tc.lease.CleanupProven(); !errors.Is(err, resourcebudget.ErrInvalid) {
				t.Errorf("CleanupProven() = %v, want ErrInvalid", err)
			}
		})
	}
	checkLeaseCopyUsage(t, b, leaseCopyRunBytes, leaseCopyRunBytes, 0, 1, 1, 0, 0)
	if live.State() != resourcebudget.LeaseActive {
		t.Fatalf("real lease state = %v, want active", live.State())
	}
	if err := live.Release(); err != nil {
		t.Fatalf("real lease Release: %v", err)
	}
	checkLeaseCopyUsage(t, b, 0, 0, 0, 0, 0, 0, 0)
}

func TestLeaseCopyStaleHandleAfterTaskIDReuse(t *testing.T) {
	p := leaseCopyPolicy()
	b := newLeaseCopyBudget(t, p)
	old := acquireLeaseCopy(t, b, p, "task-1", false)
	oldCopy := *old
	if err := oldCopy.Release(); err != nil {
		t.Fatalf("old copy Release: %v", err)
	}
	checkLeaseCopyUsage(t, b, 0, 0, 0, 0, 0, 0, 0)

	// Reusing the task id creates a fresh canonical state; handles of the
	// old released reservation must not settle or otherwise touch it.
	current := acquireLeaseCopy(t, b, p, "task-1", false)
	checkLeaseCopyUsage(t, b, leaseCopyRunBytes, leaseCopyRunBytes, 0, 1, 1, 0, 0)
	if err := old.Release(); err != nil {
		t.Fatalf("stale old Release: %v", err)
	}
	if err := (&oldCopy).CleanupProven(); err != nil {
		t.Fatalf("stale old CleanupProven: %v", err)
	}
	if err := (&oldCopy).Retain(); !errors.Is(err, resourcebudget.ErrInvalid) {
		t.Fatalf("stale old Retain = %v, want ErrInvalid", err)
	}
	if old.State() != resourcebudget.LeaseReleased || oldCopy.State() != resourcebudget.LeaseReleased {
		t.Fatalf("stale states = %v/%v, want released", old.State(), oldCopy.State())
	}
	if current.State() != resourcebudget.LeaseActive {
		t.Fatalf("current state = %v, want active", current.State())
	}
	checkLeaseCopyUsage(t, b, leaseCopyRunBytes, leaseCopyRunBytes, 0, 1, 1, 0, 0)
	if err := current.Release(); err != nil {
		t.Fatalf("current Release: %v", err)
	}
	checkLeaseCopyUsage(t, b, 0, 0, 0, 0, 0, 0, 0)
}
