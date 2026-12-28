package fileops

import (
	"fmt"

	"mygozip/internal/safefs"
)

// ValidateConfirmation reports whether confirm is an explicit Confirmation
// issued for plan by Plan.Confirm and carrying every required replacement
// identity. It is a pure in-memory check: it reads no files, calls no trash
// adapter and writes nothing. It applies exactly the confirmation rules Run
// enforces before any filesystem action:
//
//   - a nil plan is ErrInvalidRequest;
//   - a missing or zero token is ErrConfirmationRequired;
//   - a token issued for another plan is ErrConfirmationMismatch;
//   - a token matching a malformed plan is ErrInvalidRequest;
//   - replacements are accepted only for ConflictReplace, must match every
//     planned replaceable conflict identity exactly, and are never duplicated.
//
// Callers use it to reject an unconfirmed or foreign plan before queuing it;
// it does not authorize a run by itself and does not replace Plan.Confirm.
func ValidateConfirmation(plan *Plan, confirm Confirmation) error {
	if err := confirmationHeader(plan, confirm); err != nil {
		return err
	}
	if _, err := plannedReplacements(plan, confirm); err != nil {
		return err
	}
	// Require the token's replacements to satisfy the plan's confirmation rules
	// exactly as Plan.Confirm does: every Replace conflict identity must be
	// present (a missing one is ErrConfirmationRequired), and an Ask plan that
	// still has unresolved conflicts cannot be confirmed (ErrConflict).
	if _, err := plan.Confirm(confirm.ReplacementConsent()...); err != nil {
		return err
	}
	return nil
}

// confirmationHeader performs the plan/token binding checks Run applies before
// any filesystem action. It never writes or touches disk.
func confirmationHeader(plan *Plan, confirm Confirmation) error {
	if plan == nil {
		return invalidf("nil plan")
	}
	if !confirm.ok {
		return fmt.Errorf("%w: %s requires a Confirmation from Plan.Confirm", ErrConfirmationRequired, plan.req.Op)
	}
	if confirm.plan != plan.id {
		return fmt.Errorf("%w: confirmation belongs to another plan", ErrConfirmationMismatch)
	}
	if err := plan.validate(); err != nil {
		return err
	}
	return nil
}

// plannedReplacements validates the explicit replacement identities and returns
// the confirmed target-to-identity map Run uses for preflight and commit. It
// assumes confirmationHeader already accepted plan and confirm.
func plannedReplacements(plan *Plan, confirm Confirmation) (map[string]safefs.FileIdentity, error) {
	if len(confirm.repl) > 0 && plan.req.Conflict != ConflictReplace {
		return nil, fmt.Errorf("%w: only replace plans take replacement confirmations", ErrConfirmationMismatch)
	}
	confirmed := make(map[string]safefs.FileIdentity, len(confirm.repl))
	for _, r := range confirm.repl {
		if r.Target == "" || r.Identity == (safefs.FileIdentity{}) {
			return nil, fmt.Errorf("%w: replacement confirmation is incomplete", ErrConfirmationMismatch)
		}
		if _, dup := confirmed[r.Target]; dup {
			return nil, fmt.Errorf("%w: duplicate replacement confirmation for %q", ErrConfirmationMismatch, r.Target)
		}
		matched := false
		for _, c := range plan.conflicts {
			if c.Target == r.Target && c.Identity == r.Identity && c.Replaceable {
				matched = true
				break
			}
		}
		if !matched {
			return nil, fmt.Errorf("%w: replacement for %q does not match a replaceable planned conflict", ErrConfirmationMismatch, r.Target)
		}
		confirmed[r.Target] = r.Identity
	}
	return confirmed, nil
}
