package resourcebudget

import (
	"fmt"
	"math"
)

// ExtractCeilings is the fixed split of one extract run ceiling. Main and
// Verify are per-stage Limits; Main.TotalBytes + Verify.TotalBytes equals the
// run ceiling. The caller reserves the full run ceiling separately.
type ExtractCeilings struct {
	Main   Limits
	Verify Limits
}

// CreateCeilings is the derived split of one create run ceiling. Archive and
// Snapshot each receive A = (R - V)/2 bytes, and the private verify decode
// receives V = max(inputBytes, 1) bytes. ReservedBytes = V + 2*A is at most the
// run ceiling (an odd remainder of one byte is left unassigned).
//
// The formula is deliberately independent of compression: an unknown or
// highly compressible archive still needs the full V verify allowance and is
// rejected before writing when inputBytes >= R (or when A would be zero). It
// never assumes that compression makes input size unlimited.
type CreateCeilings struct {
	Archive       Limits
	Snapshot      Limits
	Verify        Limits
	InputBytes    int64
	VerifyBytes   int64
	ReservedBytes int64
}

// DeriveExtract splits a run ceiling for extract: the main stage gets
// floor(R/2) bytes and the private verify decode gets R - floor(R/2) bytes, so
// their sum is exactly R. PerFileBytes of zero stays zero; a positive cap is
// clamped to each stage total. runBytes below 2 and invalid caps are rejected.
func DeriveExtract(runBytes, perFileBytes int64) (ExtractCeilings, error) {
	if runBytes < 2 {
		return ExtractCeilings{}, fmt.Errorf("%w: runBytes must be at least 2", ErrInvalid)
	}
	if perFileBytes < 0 || perFileBytes > runBytes {
		return ExtractCeilings{}, fmt.Errorf("%w: perFileBytes must be zero or within runBytes", ErrInvalid)
	}
	mainBytes := runBytes / 2
	verifyBytes := runBytes - mainBytes
	main := Limits{TotalBytes: mainBytes, PerFileBytes: effectivePerFile(perFileBytes, mainBytes)}
	verify := Limits{TotalBytes: verifyBytes, PerFileBytes: effectivePerFile(perFileBytes, verifyBytes)}
	return ExtractCeilings{Main: main, Verify: verify}, nil
}

// DeriveCreate splits a run ceiling for create from the actual regular-file
// input total I. V = max(I, 1); I >= R (or V >= R) is rejected as a run byte
// budget refusal. A = (R - V)/2 floor; A must be positive because a stage
// limit cannot be zero. Archive and Snapshot get A each; Verify gets V.
// PerFileBytes of zero stays zero, and a positive cap is clamped per stage
// (snapshot has no per-file cap because it copies the already-capped archive).
//
// The returned error for a too-large input is a *BudgetError (errors.Is
// ErrBudget). Negative input or invalid arguments wrap ErrInvalid.
func DeriveCreate(runBytes, perFileBytes, inputBytes int64) (CreateCeilings, error) {
	if runBytes <= 0 {
		return CreateCeilings{}, fmt.Errorf("%w: runBytes must be positive", ErrInvalid)
	}
	if perFileBytes < 0 || perFileBytes > runBytes {
		return CreateCeilings{}, fmt.Errorf("%w: perFileBytes must be zero or within runBytes", ErrInvalid)
	}
	if inputBytes < 0 {
		return CreateCeilings{}, fmt.Errorf("%w: inputBytes must not be negative", ErrInvalid)
	}
	verifyBytes := inputBytes
	if verifyBytes < 1 {
		verifyBytes = 1
	}
	if inputBytes >= runBytes || verifyBytes >= runBytes {
		return CreateCeilings{}, &BudgetError{Kind: LimitRunBytes, Limit: runBytes, Value: verifyBytes}
	}
	archiveBytes := (runBytes - verifyBytes) / 2
	if archiveBytes <= 0 {
		return CreateCeilings{}, &BudgetError{Kind: LimitRunBytes, Limit: runBytes, Value: verifyBytes}
	}
	reserved := verifyBytes + 2*archiveBytes
	if reserved > runBytes {
		return CreateCeilings{}, fmt.Errorf("%w: create ceiling arithmetic overflow", ErrInvalid)
	}
	archive := Limits{TotalBytes: archiveBytes, PerFileBytes: effectivePerFile(perFileBytes, archiveBytes)}
	snapshot := Limits{TotalBytes: archiveBytes}
	verify := Limits{TotalBytes: verifyBytes, PerFileBytes: effectivePerFile(perFileBytes, verifyBytes)}
	return CreateCeilings{
		Archive:       archive,
		Snapshot:      snapshot,
		Verify:        verify,
		InputBytes:    inputBytes,
		VerifyBytes:   verifyBytes,
		ReservedBytes: reserved,
	}, nil
}

// SumInputBytes sums regular-file input sizes for a create preflight. Negative
// sizes and int64 overflow are rejected as ErrInvalid. The caller then passes
// the total to DeriveCreate, which enforces the run ceiling.
func SumInputBytes(sizes []int64) (int64, error) {
	var total int64
	for _, size := range sizes {
		if size < 0 {
			return 0, fmt.Errorf("%w: input size must not be negative", ErrInvalid)
		}
		if total > math.MaxInt64-size {
			return 0, fmt.Errorf("%w: input byte total overflows int64", ErrInvalid)
		}
		total += size
	}
	return total, nil
}

func effectivePerFile(perFile, stageTotal int64) int64 {
	if perFile == 0 {
		return 0
	}
	if perFile > stageTotal {
		return stageTotal
	}
	return perFile
}
