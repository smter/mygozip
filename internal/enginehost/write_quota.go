package enginehost

import (
	"fmt"

	"mygozip/internal/resourcebudget"
)

// StageLimits is the optional logical byte budget for one staged write
// request. TotalBytes is required and must be positive. PerFileBytes is
// optional: zero means no per-file cap, and a positive value must not exceed
// TotalBytes. Nil keeps the legacy unlimited behavior and an unchanged
// request frame.
//
// The budget covers regular files written through the worker stage output for
// that request. It is per request and per stage output, not a whole-disk
// quota; private verification stages and snapshots taken by higher layers are
// separate and are not counted by this ledger.
type StageLimits = resourcebudget.Limits

// validateStageLimits rejects invalid budgets before any worker request is
// sent. The message never includes caller-supplied raw frame values.
func validateStageLimits(limits *StageLimits) error {
	if limits == nil {
		return nil
	}
	if err := limits.Validate(); err != nil {
		return fmt.Errorf("stage byte limits are invalid: %w", err)
	}
	return nil
}

// stageLimitsWire copies the caller's limits so the request cannot observe a
// later mutation. A nil input keeps the field absent from the JSON frame.
func stageLimitsWire(limits *StageLimits) *StageLimits {
	if limits == nil {
		return nil
	}
	cp := *limits
	return &cp
}
