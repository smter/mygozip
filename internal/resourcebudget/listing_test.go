package resourcebudget

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

func TestListingEntryEstimateFormula(t *testing.T) {
	if ListingEntryOverheadBytes != 640 {
		t.Fatalf("ListingEntryOverheadBytes = %d, want 640", ListingEntryOverheadBytes)
	}
	cases := []struct {
		path, link, method string
		want               int64
	}{
		{"", "", "", 640},
		{"a", "bb", "ccc", 646},
		{strings.Repeat("p", 255), "", "", 895},
		{strings.Repeat("p", 255), strings.Repeat("l", 255), strings.Repeat("m", 255), 640 + 3*255},
	}
	for _, tc := range cases {
		got, err := estimateListingEntry(tc.path, tc.link, tc.method)
		if err != nil || got != tc.want {
			t.Fatalf("estimateListingEntry(len %d/%d/%d) = %d, %v, want %d", len(tc.path), len(tc.link), len(tc.method), got, err, tc.want)
		}
	}
}

func TestListingMeterBoundariesAndStickyRefusal(t *testing.T) {
	// 646 + 640 = 1286 exactly fits both limits.
	m, err := NewListingMeter(ListingLimits{MaxEntries: 10, MaxBytes: 1286})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Add("a", "bb", "ccc"); err != nil {
		t.Fatalf("first add: %v", err)
	}
	if err := m.Add("", "", ""); err != nil {
		t.Fatalf("second add at exact byte limit: %v", err)
	}
	if m.Entries() != 2 || m.Bytes() != 1286 || m.Err() != nil {
		t.Fatalf("after fit: entries=%d bytes=%d err=%v", m.Entries(), m.Bytes(), m.Err())
	}
	thirdPath := "untrusted-secret-path"
	err = m.Add(thirdPath, "", "")
	if !errors.Is(err, ErrBudget) {
		t.Fatalf("third add = %v, want ErrBudget", err)
	}
	if errors.Is(err, ErrInvalid) {
		t.Fatalf("listing refusal must not be ErrInvalid: %v", err)
	}
	var be *BudgetError
	if !errors.As(err, &be) || be.Kind != LimitListingBytes || be.Limit != 1286 || be.Value != 1286+640+int64(len(thirdPath)) {
		t.Fatalf("BudgetError = %+v", be)
	}
	if strings.Contains(err.Error(), thirdPath) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("listing refusal leaked an untrusted path: %q", err.Error())
	}
	if m.Entries() != 2 || m.Bytes() != 1286 || m.Err() == nil {
		t.Fatalf("refusal changed counters or was not sticky: entries=%d bytes=%d err=%v", m.Entries(), m.Bytes(), m.Err())
	}
	if again := m.Add("", "", ""); again != err {
		t.Fatalf("sticky add returned %v, want the same %v", again, err)
	}
	if m.Entries() != 2 || m.Bytes() != 1286 {
		t.Fatalf("sticky add changed counters: entries=%d bytes=%d", m.Entries(), m.Bytes())
	}
	if !errors.Is(m.Err(), ErrBudget) {
		t.Fatalf("Err() = %v, want ErrBudget", m.Err())
	}
}

func TestListingMeterEntryLimitCheckedFirst(t *testing.T) {
	m, err := NewListingMeter(ListingLimits{MaxEntries: 1, MaxBytes: 640})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Add("", "", ""); err != nil {
		t.Fatal(err)
	}
	err = m.Add("", "", "")
	var be *BudgetError
	if !errors.As(err, &be) {
		t.Fatalf("error %v is not *BudgetError", err)
	}
	if be.Kind != LimitListingEntries || be.Limit != 1 || be.Value != 2 {
		t.Fatalf("BudgetError = %+v, want entry limit", be)
	}
	if m.Entries() != 1 || m.Bytes() != 640 {
		t.Fatalf("entry refusal changed counters: entries=%d bytes=%d", m.Entries(), m.Bytes())
	}
}

func TestListingMeterLimitsValidationAndConcurrency(t *testing.T) {
	for _, l := range []ListingLimits{{}, {MaxEntries: 1}, {MaxBytes: 1}, {MaxEntries: -1, MaxBytes: 1}, {MaxEntries: 1, MaxBytes: -1}} {
		if _, err := NewListingMeter(l); !errors.Is(err, ErrInvalid) {
			t.Fatalf("NewListingMeter(%+v) = %v, want ErrInvalid", l, err)
		}
	}
	m, err := NewListingMeter(ListingLimits{MaxEntries: 40, MaxBytes: 40 * 640})
	if err != nil {
		t.Fatal(err)
	}
	if m.Limits().MaxEntries != 40 || m.Limits().MaxBytes != 40*640 {
		t.Fatalf("Limits() = %+v", m.Limits())
	}
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := m.Add("", "", ""); err != nil {
				t.Errorf("concurrent add: %v", err)
			}
		}()
	}
	wg.Wait()
	if m.Entries() != 40 || m.Bytes() != 40*640 || m.Err() != nil {
		t.Fatalf("concurrent fit: entries=%d bytes=%d err=%v", m.Entries(), m.Bytes(), m.Err())
	}

	over, err := NewListingMeter(ListingLimits{MaxEntries: 7, MaxBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	var failWG sync.WaitGroup
	errCount := make(chan error, 30)
	for i := 0; i < 30; i++ {
		failWG.Add(1)
		go func() {
			defer failWG.Done()
			errCount <- over.Add("", "", "")
		}()
	}
	failWG.Wait()
	close(errCount)
	errs := 0
	for err := range errCount {
		if err != nil {
			errs++
			if !errors.Is(err, ErrBudget) {
				t.Fatalf("over-limit add = %v, want ErrBudget", err)
			}
		}
	}
	if errs != 23 || over.Entries() != 7 || over.Bytes() != 7*640 || over.Err() == nil {
		t.Fatalf("concurrent over-limit: errs=%d entries=%d bytes=%d err=%v", errs, over.Entries(), over.Bytes(), over.Err())
	}
}
