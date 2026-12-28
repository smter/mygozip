package enginehost

import "mygozip/internal/resourcebudget"

// RunPolicy returns a copy of the fixed logical resource policy snapshot
// selected at OpenEngine. It is read-only: there is no setter, context
// override or reopen on an open engine. A caller that changes the policy must
// start a new engine process/instance and re-open the composition, so the
// engine's run/listing limits and the task admission ledger always choose the
// same fixed value. A nil receiver has no open engine and returns the Auto
// defaults rather than an invalid zero policy.
func (e *Engine) RunPolicy() resourcebudget.Policy {
	if e == nil {
		return resourcebudget.DefaultPolicy()
	}
	return e.runPolicy
}
