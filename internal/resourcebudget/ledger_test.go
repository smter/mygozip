package resourcebudget

import (
	"errors"
	"math"
	"sync"
	"testing"
)

func mustLedger(t *testing.T, total, perFile int64) *Ledger {
	t.Helper()
	l, err := NewLedger(Limits{TotalBytes: total, PerFileBytes: perFile})
	if err != nil {
		t.Fatalf("NewLedger(%d,%d): %v", total, perFile, err)
	}
	return l
}

func mustOpen(t *testing.T, l *Ledger, key string) *File {
	t.Helper()
	f, err := l.Open(key)
	if err != nil {
		t.Fatalf("Open(%q): %v", key, err)
	}
	return f
}

func wantInvalid(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("%s: err = %v, want ErrInvalid", what, err)
	}
}

func wantLimit(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("%s: err = %v, want ErrLimit", what, err)
	}
}

func TestLimitsValidate(t *testing.T) {
	valid := []Limits{{TotalBytes: 1}, {TotalBytes: 10, PerFileBytes: 10}, {TotalBytes: math.MaxInt64}}
	for _, l := range valid {
		if err := l.Validate(); err != nil {
			t.Fatalf("Validate(%+v): %v", l, err)
		}
	}
	invalid := []Limits{{}, {TotalBytes: -1}, {TotalBytes: 10, PerFileBytes: -1}, {TotalBytes: 10, PerFileBytes: 11}}
	for _, l := range invalid {
		if err := l.Validate(); !errors.Is(err, ErrInvalid) {
			t.Fatalf("Validate(%+v) = %v, want ErrInvalid", l, err)
		}
	}
	if _, err := NewLedger(Limits{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("NewLedger zero = %v, want ErrInvalid", err)
	}
}

func TestLedgerHighWaterSemantics(t *testing.T) {
	l := mustLedger(t, 100, 0)
	f := mustOpen(t, l, "a")
	if err := f.Write(60); err != nil {
		t.Fatal(err)
	}
	if l.TotalBytes() != 60 || f.Size() != 60 || f.Offset() != 60 || f.HighWater() != 60 {
		t.Fatalf("after 60: total=%d size=%d off=%d high=%d", l.TotalBytes(), f.Size(), f.Offset(), f.HighWater())
	}
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.Write(60); err != nil {
		t.Fatal(err)
	}
	if l.TotalBytes() != 60 || f.Size() != 60 || f.Offset() != 60 {
		t.Fatalf("rewrite double-counted: total=%d size=%d off=%d", l.TotalBytes(), f.Size(), f.Offset())
	}
	if _, err := f.Seek(50, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.Write(5); err != nil {
		t.Fatal(err)
	}
	if l.TotalBytes() != 60 || f.Size() != 60 {
		t.Fatalf("rewrite past end: total=%d size=%d", l.TotalBytes(), f.Size())
	}
	// A seek beyond EOF reserves the position; the following truncated write
	// at that position must not move the ledger backwards.
	if _, err := f.Seek(90, 0); err != nil {
		t.Fatalf("seek 90: %v", err)
	}
	if l.TotalBytes() != 90 || f.HighWater() != 90 || f.Size() != 60 {
		t.Fatalf("seek reservation: total=%d high=%d size=%d", l.TotalBytes(), f.HighWater(), f.Size())
	}
	if err := f.Write(5); err != nil {
		t.Fatal(err)
	}
	if l.TotalBytes() != 95 || f.Size() != 95 || f.Offset() != 95 {
		t.Fatalf("hole write: total=%d size=%d off=%d", l.TotalBytes(), f.Size(), f.Offset())
	}
	// Truncating down frees nothing; the next file cannot reuse retained data.
	if err := f.Truncate(10); err != nil {
		t.Fatal(err)
	}
	if l.TotalBytes() != 95 || f.Size() != 10 || f.Offset() != 95 || f.HighWater() != 95 {
		t.Fatalf("truncate down: total=%d size=%d off=%d high=%d", l.TotalBytes(), f.Size(), f.Offset(), f.HighWater())
	}
	if err := f.Truncate(99); err != nil {
		t.Fatal(err)
	}
	if l.TotalBytes() != 99 || f.Size() != 99 || f.HighWater() != 99 {
		t.Fatalf("truncate up: total=%d size=%d high=%d", l.TotalBytes(), f.Size(), f.HighWater())
	}
	if err := f.Truncate(100); err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(101); err == nil {
		t.Fatal("truncate past total budget succeeded")
	} else {
		wantLimit(t, "truncate past budget", err)
	}
	if l.TotalBytes() != 100 || f.Size() != 100 {
		t.Fatalf("failed truncate changed state: total=%d size=%d", l.TotalBytes(), f.Size())
	}
	if err := f.Write(1); err == nil {
		t.Fatal("write after sticky limit succeeded")
	} else {
		wantLimit(t, "write after limit", err)
	}
}

func TestLedgerPerFileAndStreaming(t *testing.T) {
	l := mustLedger(t, 1000, 80)
	f := mustOpen(t, l, "a")
	for i := 0; i < 80; i++ {
		if err := f.Write(1); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	if l.TotalBytes() != 80 {
		t.Fatalf("total = %d, want 80", l.TotalBytes())
	}
	if err := f.Write(1); err == nil {
		t.Fatal("per-file cap did not stop the stream")
	} else {
		wantLimit(t, "per-file cap", err)
	}
	// Unknown-size streams stop at the first chunk that would cross the cap.
	g := mustLedger(t, 100, 0)
	h := mustOpen(t, g, "stream")
	for i := 0; i < 10; i++ {
		if err := h.Write(10); err != nil {
			t.Fatalf("stream chunk %d: %v", i, err)
		}
	}
	if err := h.Write(1); err == nil {
		t.Fatal("total cap did not stop the stream")
	} else {
		wantLimit(t, "stream beyond total", err)
	}
	if g.TotalBytes() != 100 || h.Size() != 100 {
		t.Fatalf("stopped stream: total=%d size=%d", g.TotalBytes(), h.Size())
	}
}

func TestLedgerInvalidArithmeticNegativesAndClosedFiles(t *testing.T) {
	l := mustLedger(t, math.MaxInt64, 0)
	f := mustOpen(t, l, "a")
	wantInvalid(t, "negative write", f.Write(-1))

	l = mustLedger(t, math.MaxInt64, 0)
	f = mustOpen(t, l, "a")
	if _, err := f.Seek(-1, 0); err == nil {
		t.Fatal("negative seek accepted")
	} else {
		wantInvalid(t, "negative seek", err)
	}

	l = mustLedger(t, math.MaxInt64, 0)
	f = mustOpen(t, l, "a")
	if _, err := f.Seek(0, 9); err == nil {
		t.Fatal("invalid whence accepted")
	} else {
		wantInvalid(t, "invalid whence", err)
	}

	l = mustLedger(t, math.MaxInt64, 0)
	f = mustOpen(t, l, "a")
	if _, err := f.Seek(math.MinInt64, 0); err == nil {
		t.Fatal("MinInt64 seek accepted")
	} else {
		wantInvalid(t, "MinInt64 seek", err)
	}

	l = mustLedger(t, math.MaxInt64, 0)
	f = mustOpen(t, l, "a")
	if err := f.Truncate(-1); err == nil {
		t.Fatal("negative truncate accepted")
	} else {
		wantInvalid(t, "negative truncate", err)
	}

	l = mustLedger(t, math.MaxInt64, 0)
	f = mustOpen(t, l, "a")
	if err := f.Write(math.MaxInt64); err != nil {
		t.Fatalf("write MaxInt64: %v", err)
	}
	if err := f.Write(1); err == nil {
		t.Fatal("write offset overflow accepted")
	} else {
		wantInvalid(t, "write overflow", err)
	}

	l = mustLedger(t, 100, 0)
	f = mustOpen(t, l, "a")
	if err := f.Write(40); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if l.TotalBytes() != 40 {
		t.Fatalf("Close released budget: total=%d", l.TotalBytes())
	}
	if err := f.Write(1); err == nil {
		t.Fatal("write after Close accepted")
	} else {
		wantInvalid(t, "write after close", err)
	}
	if err := f.Release(); err == nil {
		t.Fatal("Release after Close accepted")
	} else {
		wantInvalid(t, "release closed", err)
	}
	if l.TotalBytes() != 40 {
		t.Fatalf("closed release changed total: %d", l.TotalBytes())
	}
}

func TestLedgerReleaseAndStickyFailure(t *testing.T) {
	l := mustLedger(t, 100, 0)
	a := mustOpen(t, l, "a")
	if _, err := l.Open("a"); err == nil {
		t.Fatal("duplicate open accepted")
	} else {
		wantInvalid(t, "duplicate open", err)
	}
	// The duplicate-open failure is sticky for new reservations but an open
	// file can still be released after its staged file is unlinked.
	if err := a.Write(10); err == nil {
		t.Fatal("write after ledger failure accepted")
	} else {
		wantInvalid(t, "write after duplicate-open failure", err)
	}
	if err := a.Release(); err != nil {
		t.Fatalf("release after sticky failure: %v", err)
	}
	if l.TotalBytes() != 0 {
		t.Fatalf("release did not drop reservation: %d", l.TotalBytes())
	}
	if err := a.Release(); err != nil {
		t.Fatalf("second release: %v", err)
	}
	if _, err := l.Open("b"); err == nil {
		t.Fatal("open after sticky failure accepted")
	} else {
		wantInvalid(t, "open after sticky failure", err)
	}

	// A real budget failure is sticky too, but a successful unlink of an
	// earlier file still releases its reservation for accountable cleanup.
	g := mustLedger(t, 100, 0)
	one := mustOpen(t, g, "one")
	if err := one.Write(40); err != nil {
		t.Fatal(err)
	}
	two := mustOpen(t, g, "two")
	if err := two.Write(70); err == nil {
		t.Fatal("total budget overrun accepted")
	} else {
		wantLimit(t, "overrun", err)
	}
	if g.TotalBytes() != 40 {
		t.Fatalf("failed reservation changed total: %d", g.TotalBytes())
	}
	if err := one.Release(); err != nil {
		t.Fatalf("release earlier file: %v", err)
	}
	if g.TotalBytes() != 0 {
		t.Fatalf("total after release = %d, want 0", g.TotalBytes())
	}
	if err := one.Write(1); err == nil {
		t.Fatal("write after release accepted")
	} else {
		wantLimit(t, "write after sticky limit", err)
	}
}

func TestLedgerConcurrentWriters(t *testing.T) {
	l := mustLedger(t, 10000, 0)
	const files = 10
	const chunks = 100
	var wg sync.WaitGroup
	errs := make(chan error, files*chunks)
	for i := 0; i < files; i++ {
		f := mustOpen(t, l, string(rune('a'+i)))
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < chunks; j++ {
				if err := f.Write(1); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent ledger error: %v", err)
	}
	if l.TotalBytes() != files*chunks {
		t.Fatalf("total = %d, want %d", l.TotalBytes(), files*chunks)
	}
	if err := l.Err(); err != nil {
		t.Fatalf("ledger error = %v", err)
	}
}
