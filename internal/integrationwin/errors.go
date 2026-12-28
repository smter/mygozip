package integrationwin

import "errors"

var (
	// ErrUnsupported marks a mutation requested from an adapter whose
	// platform is not Windows (the non-Windows fail-closed fallback).
	ErrUnsupported = errors.New("integrationwin: unsupported on this platform")
	// ErrInvalidConfig marks invalid adapter configuration. Configuration is
	// validated by New/NewSystem before any read or mutation.
	ErrInvalidConfig = errors.New("integrationwin: invalid configuration")
	// ErrInvalidItem marks an item or mutation that does not name one of the
	// adapter's own self-scoped items with a structurally valid value.
	ErrInvalidItem = errors.New("integrationwin: invalid adapter item")
	// ErrUnexpectedState marks an observed live state the adapter cannot
	// classify (for example an ambiguous installed package); nothing is
	// written or claimed in that case.
	ErrUnexpectedState = errors.New("integrationwin: unexpected system integration state")
	// ErrObservation marks a state the adapter cannot observe completely
	// (for example own OpenWith values exist while their discovery markers are
	// missing/corrupt). The adapter fails closed instead of presenting a
	// partial snapshot that could make the core release ownership claims for
	// real registry values it cannot see; nothing is deleted in that case.
	ErrObservation = errors.New("integrationwin: observation incomplete")
)
