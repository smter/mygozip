package resourcebudget

import (
	"errors"
	"math"
	"testing"
)

func TestDeriveExtractCeilings(t *testing.T) {
	cases := []struct {
		name                       string
		runBytes, perFile          int64
		wantMain, wantVerify       int64
		wantMainPer, wantVerifyPer int64
	}{
		{"default split", int64(64) << 30, 0, int64(32) << 30, int64(32) << 30, 0, 0},
		{"odd run keeps the ceiling", 7, 0, 3, 4, 0, 0},
		{"per file clamped to both stages", 10, 8, 5, 5, 5, 5},
		{"per file smaller than stages", 10, 3, 5, 5, 3, 3},
		{"per file exact stage size", 100, 40, 50, 50, 40, 40},
		{"per file clamped by each stage", 101, 101, 50, 51, 50, 51},
		{"smallest split", 2, 0, 1, 1, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := DeriveExtract(tc.runBytes, tc.perFile)
			if err != nil {
				t.Fatalf("DeriveExtract(%d, %d): %v", tc.runBytes, tc.perFile, err)
			}
			if c.Main.TotalBytes != tc.wantMain || c.Verify.TotalBytes != tc.wantVerify {
				t.Fatalf("totals = %+v, want main=%d verify=%d", c, tc.wantMain, tc.wantVerify)
			}
			if c.Main.PerFileBytes != tc.wantMainPer || c.Verify.PerFileBytes != tc.wantVerifyPer {
				t.Fatalf("per-file = %+v, want main=%d verify=%d", c, tc.wantMainPer, tc.wantVerifyPer)
			}
			if err := c.Main.Validate(); err != nil {
				t.Fatalf("main limits invalid: %v", err)
			}
			if err := c.Verify.Validate(); err != nil {
				t.Fatalf("verify limits invalid: %v", err)
			}
			if c.Main.TotalBytes+c.Verify.TotalBytes != tc.runBytes {
				t.Fatalf("split does not cover run ceiling: %d + %d != %d", c.Main.TotalBytes, c.Verify.TotalBytes, tc.runBytes)
			}
		})
	}
	invalid := []struct {
		name         string
		run, perFile int64
	}{
		{"zero run", 0, 0},
		{"negative run", -1, 0},
		{"unit run cannot split", 1, 0},
		{"negative per file", 10, -1},
		{"per file above run", 10, 11},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DeriveExtract(tc.run, tc.perFile); !errors.Is(err, ErrInvalid) {
				t.Fatalf("DeriveExtract(%d, %d) = %v, want ErrInvalid", tc.run, tc.perFile, err)
			}
		})
	}
}

func TestDeriveCreateCeilings(t *testing.T) {
	cases := []struct {
		name                          string
		run, perFile                  int64
		input                         int64
		wantA, wantV                  int64
		wantArchivePer, wantVerifyPer int64
	}{
		{"empty input reserves one verify byte", 100, 0, 0, 49, 1, 0, 0},
		{"one input byte", 100, 0, 1, 49, 1, 0, 0},
		{"fit leaves one byte of slack", 100, 0, 30, 35, 30, 0, 0},
		{"per file applies to both stages", 100, 10, 30, 35, 30, 10, 10},
		{"per file clamped per stage", 100, 50, 30, 35, 30, 35, 30},
		{"smallest fitting run", 3, 0, 0, 1, 1, 0, 0},
		{"odd remainder", 4, 0, 1, 1, 1, 0, 0},
		{"even exact fit", 4, 0, 2, 1, 2, 0, 0},
		{"even split", 6, 0, 2, 2, 2, 0, 0},
		{"per file above archive cap clamps", 100, 35, 30, 35, 30, 35, 30},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := DeriveCreate(tc.run, tc.perFile, tc.input)
			if err != nil {
				t.Fatalf("DeriveCreate(%d, %d, %d): %v", tc.run, tc.perFile, tc.input, err)
			}
			if c.InputBytes != tc.input || c.VerifyBytes != tc.wantV {
				t.Fatalf("input/verify = %+v, want input=%d verify=%d", c, tc.input, tc.wantV)
			}
			if c.Archive.TotalBytes != tc.wantA || c.Snapshot.TotalBytes != tc.wantA || c.Verify.TotalBytes != tc.wantV {
				t.Fatalf("ceilings = %+v, want archive/snapshot=%d verify=%d", c, tc.wantA, tc.wantV)
			}
			if c.Archive.PerFileBytes != tc.wantArchivePer || c.Snapshot.PerFileBytes != 0 || c.Verify.PerFileBytes != tc.wantVerifyPer {
				t.Fatalf("per-file = %+v, want archive=%d snapshot=0 verify=%d", c, tc.wantArchivePer, tc.wantVerifyPer)
			}
			if c.ReservedBytes != c.Archive.TotalBytes+c.Snapshot.TotalBytes+c.Verify.TotalBytes || c.ReservedBytes > tc.run {
				t.Fatalf("reserved = %d, totals sum = %d, run = %d", c.ReservedBytes, c.Archive.TotalBytes+c.Snapshot.TotalBytes+c.Verify.TotalBytes, tc.run)
			}
			for _, l := range []Limits{c.Archive, c.Snapshot, c.Verify} {
				if err := l.Validate(); err != nil {
					t.Fatalf("derived limits invalid: %v", err)
				}
			}
		})
	}
	limits := []struct {
		name                 string
		run, perFile, input  int64
		wantLimit, wantValue int64
	}{
		{"input equals run", 100, 0, 100, 100, 100},
		{"input above run", 100, 0, 101, 100, 101},
		{"no archive room", 100, 0, 99, 100, 99},
		{"unit run", 1, 0, 0, 1, 1},
		{"two byte run empty input", 2, 0, 0, 2, 1},
		{"two byte run one input", 2, 0, 1, 2, 1},
	}
	for _, tc := range limits {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DeriveCreate(tc.run, tc.perFile, tc.input)
			if !errors.Is(err, ErrBudget) {
				t.Fatalf("DeriveCreate(%d, %d, %d) = %v, want ErrBudget", tc.run, tc.perFile, tc.input, err)
			}
			if errors.Is(err, ErrInvalid) {
				t.Fatalf("limit refusal must not also be ErrInvalid: %v", err)
			}
			var be *BudgetError
			if !errors.As(err, &be) {
				t.Fatalf("error %v is not *BudgetError", err)
			}
			if be.Kind != LimitRunBytes || be.Limit != tc.wantLimit || be.Value != tc.wantValue {
				t.Fatalf("BudgetError = %+v, want kind=%s limit=%d value=%d", be, LimitRunBytes, tc.wantLimit, tc.wantValue)
			}
		})
	}
	invalid := []struct {
		name                string
		run, perFile, input int64
	}{
		{"zero run", 0, 0, 0},
		{"negative run", -1, 0, 0},
		{"negative per file", 10, -1, 0},
		{"per file above run", 10, 11, 0},
		{"negative input", 10, 0, -1},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DeriveCreate(tc.run, tc.perFile, tc.input); !errors.Is(err, ErrInvalid) {
				t.Fatalf("DeriveCreate(%d, %d, %d) = %v, want ErrInvalid", tc.run, tc.perFile, tc.input, err)
			}
		})
	}
}

func TestDeriveCreateMaxIntAndSumInputBytes(t *testing.T) {
	max := int64(math.MaxInt64)
	c, err := DeriveCreate(max, 0, 0)
	if err != nil {
		t.Fatalf("DeriveCreate(MaxInt64, 0, 0): %v", err)
	}
	if c.VerifyBytes != 1 || c.Archive.TotalBytes != (max-1)/2 || c.ReservedBytes != max {
		t.Fatalf("max-int derive = %+v", c)
	}
	if c.ReservedBytes > max {
		t.Fatalf("reserved overflowed: %d", c.ReservedBytes)
	}
	_, err = DeriveCreate(max, 0, max-1)
	if !errors.Is(err, ErrBudget) {
		t.Fatalf("DeriveCreate(MaxInt64, 0, MaxInt64-1) = %v, want ErrBudget", err)
	}
	valid := []struct {
		name  string
		sizes []int64
		want  int64
	}{
		{"empty", nil, 0},
		{"zero files", []int64{0, 0}, 0},
		{"normal", []int64{0, 1, 2, 3}, 6},
		{"max single", []int64{math.MaxInt64}, math.MaxInt64},
		{"max plus zero", []int64{math.MaxInt64, 0}, math.MaxInt64},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SumInputBytes(tc.sizes)
			if err != nil || got != tc.want {
				t.Fatalf("SumInputBytes(%v) = %d, %v, want %d", tc.sizes, got, err, tc.want)
			}
		})
	}
	invalid := []struct {
		name  string
		sizes []int64
	}{
		{"negative", []int64{-1}},
		{"negative after valid", []int64{1, -1}},
		{"overflow", []int64{math.MaxInt64, 1}},
		{"double overflow", []int64{math.MaxInt64, math.MaxInt64}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := SumInputBytes(tc.sizes); !errors.Is(err, ErrInvalid) {
				t.Fatalf("SumInputBytes(%v) = %v, want ErrInvalid", tc.sizes, err)
			}
		})
	}
}
