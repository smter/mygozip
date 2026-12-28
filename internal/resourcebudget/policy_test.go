package resourcebudget

import (
	"errors"
	"math"
	"testing"
)

func TestDefaultPolicyAndRunAdmission(t *testing.T) {
	p := DefaultPolicy()
	want := Policy{
		MaxRunBytes:       int64(64) << 30,
		SharedBytes:       int64(128) << 30,
		MaxConcurrentRuns: 2,
		MaxEntries:        500_000,
		MaxListingBytes:   int64(256) << 20,
		PerFileBytes:      0,
	}
	if p != want {
		t.Fatalf("DefaultPolicy() = %+v, want %+v", p, want)
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("default policy invalid: %v", err)
	}
	if got := p.ListingLimits(); got != (ListingLimits{MaxEntries: 500_000, MaxBytes: int64(256) << 20}) {
		t.Fatalf("ListingLimits() = %+v", got)
	}
	normal := p.RunAdmission("task-normal", false)
	if normal.TaskID != "task-normal" || normal.Bytes != p.MaxRunBytes || normal.Slots != 1 || normal.Exclusive {
		t.Fatalf("normal RunAdmission = %+v", normal)
	}
	exclusive := p.RunAdmission("task-exclusive", true)
	if exclusive.TaskID != "task-exclusive" || exclusive.Bytes != p.MaxRunBytes || exclusive.Slots != 2 || !exclusive.Exclusive {
		t.Fatalf("exclusive RunAdmission = %+v", exclusive)
	}
}

func TestPolicyValidateBounds(t *testing.T) {
	valid := []struct {
		name   string
		policy Policy
	}{
		{"defaults", DefaultPolicy()},
		{"custom raised", Policy{
			MaxRunBytes:       int64(1) << 40,
			SharedBytes:       int64(4) << 40,
			MaxConcurrentRuns: 8,
			MaxEntries:        10_000_000,
			MaxListingBytes:   int64(2) << 30,
			PerFileBytes:      int64(1) << 40,
		}},
		{"custom lowered to minimum", Policy{
			MaxRunBytes:       int64(1) << 20,
			SharedBytes:       int64(1) << 20,
			MaxConcurrentRuns: 1,
			MaxEntries:        1,
			MaxListingBytes:   int64(1) << 20,
			PerFileBytes:      int64(1) << 20,
		}},
		{"per file zero is explicit no-cap", func() Policy {
			p := DefaultPolicy()
			p.PerFileBytes = 0
			return p
		}()},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.policy.Validate(); err != nil {
				t.Fatalf("Validate(%+v) = %v", tc.policy, err)
			}
		})
	}
	invalid := []struct {
		name   string
		mutate func(*Policy)
	}{
		{"zero policy", func(p *Policy) { *p = Policy{} }},
		{"zero maxRunBytes", func(p *Policy) { p.MaxRunBytes = 0 }},
		{"negative maxRunBytes", func(p *Policy) { p.MaxRunBytes = -1 }},
		{"maxRunBytes below minimum", func(p *Policy) { p.MaxRunBytes = (int64(1) << 20) - 1 }},
		{"maxRunBytes above maximum", func(p *Policy) { p.MaxRunBytes = (int64(1) << 40) + 1 }},
		{"maxRunBytes overflow", func(p *Policy) { p.MaxRunBytes = math.MaxInt64 }},
		{"zero sharedBytes", func(p *Policy) { p.SharedBytes = 0 }},
		{"negative sharedBytes", func(p *Policy) { p.SharedBytes = -1 }},
		{"sharedBytes below minimum", func(p *Policy) { p.SharedBytes = (int64(1) << 20) - 1 }},
		{"sharedBytes above maximum", func(p *Policy) { p.SharedBytes = (int64(4) << 40) + 1 }},
		{"sharedBytes overflow", func(p *Policy) { p.SharedBytes = math.MaxInt64 }},
		{"sharedBytes below maxRunBytes", func(p *Policy) { p.MaxRunBytes = int64(2) << 20; p.SharedBytes = int64(1) << 20 }},
		{"zero maxConcurrentRuns", func(p *Policy) { p.MaxConcurrentRuns = 0 }},
		{"negative maxConcurrentRuns", func(p *Policy) { p.MaxConcurrentRuns = -1 }},
		{"maxConcurrentRuns above maximum", func(p *Policy) { p.MaxConcurrentRuns = 9 }},
		{"zero maxEntries", func(p *Policy) { p.MaxEntries = 0 }},
		{"negative maxEntries", func(p *Policy) { p.MaxEntries = -1 }},
		{"maxEntries above maximum", func(p *Policy) { p.MaxEntries = 10_000_001 }},
		{"zero maxListingBytes", func(p *Policy) { p.MaxListingBytes = 0 }},
		{"negative maxListingBytes", func(p *Policy) { p.MaxListingBytes = -1 }},
		{"maxListingBytes below minimum", func(p *Policy) { p.MaxListingBytes = (int64(1) << 20) - 1 }},
		{"maxListingBytes above maximum", func(p *Policy) { p.MaxListingBytes = (int64(2) << 30) + 1 }},
		{"maxListingBytes overflow", func(p *Policy) { p.MaxListingBytes = math.MaxInt64 }},
		{"negative perFileBytes", func(p *Policy) { p.PerFileBytes = -1 }},
		{"perFileBytes above maxRunBytes", func(p *Policy) { p.PerFileBytes = p.MaxRunBytes + 1 }},
		{"perFileBytes overflow", func(p *Policy) { p.PerFileBytes = math.MaxInt64 }},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			p := DefaultPolicy()
			tc.mutate(&p)
			if err := p.Validate(); !errors.Is(err, ErrInvalid) {
				t.Fatalf("Validate(%+v) = %v, want ErrInvalid", p, err)
			}
			if _, err := NewBudget(p); !errors.Is(err, ErrInvalid) {
				t.Fatalf("NewBudget(%+v) = %v, want ErrInvalid", p, err)
			}
		})
	}
}
