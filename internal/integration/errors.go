package integration

import "errors"

// Sentinel errors. Callers classify failures with errors.Is. Error text
// carries fixed context, command/item identifiers, and adapter error text, but
// never plan values, tokens, passwords, or other secrets.
var (
	// ErrInvalidOptions marks invalid Manager options.
	ErrInvalidOptions = errors.New("integration: invalid options")
	// ErrInvalidDesired marks an invalid desired configuration.
	ErrInvalidDesired = errors.New("integration: invalid desired configuration")
	// ErrInvalidAdapter marks malformed data or an invalid contract reply from
	// the adapter.
	ErrInvalidAdapter = errors.New("integration: adapter returned invalid data")
	// ErrInvalidPlan marks a plan of the wrong kind or a malformed plan.
	ErrInvalidPlan = errors.New("integration: invalid plan")
	// ErrConfirmationRequired marks a call without explicit confirmation.
	ErrConfirmationRequired = errors.New("integration: explicit confirmation required")
	// ErrConfirmationMismatch marks a confirmation digest that does not match
	// the supplied plan.
	ErrConfirmationMismatch = errors.New("integration: confirmation does not match plan")
	// ErrStalePlan marks a plan whose digest no longer matches the current
	// live state, ownership log, manifest, or app version.
	ErrStalePlan = errors.New("integration: plan is stale; inspect and plan again")
	// ErrIncomplete marks an apply or cleanup that finished executing safe
	// steps but could not achieve the full request because items were
	// preserved or otherwise blocked.
	ErrIncomplete = errors.New("integration: requested integration state is incomplete")
	// ErrRollbackFailed marks an apply whose per-item rollback did not restore
	// every step. Earlier rollback results are in the returned Result.
	ErrRollbackFailed = errors.New("integration: rollback incomplete; see step outcomes")
	// ErrPrecondition marks a live state that no longer matches the item
	// precondition expected by a step or its rollback.
	ErrPrecondition = errors.New("integration: item precondition not met")
	// ErrStateUnsafe marks a state directory, file, or lock path that is a
	// symbolic link, reparse point, or otherwise not a regular safe object.
	ErrStateUnsafe = errors.New("integration: state path is unsafe")
	// ErrStateChanged marks a state file whose identity changed between read
	// and replace, or a state directory replaced during an operation.
	ErrStateChanged = errors.New("integration: state changed during update")
	// ErrStateCorrupt marks an unreadable or schema-invalid ownership log.
	ErrStateCorrupt = errors.New("integration: ownership state is invalid")
	// ErrStateTooLarge marks an ownership log beyond its size limit.
	ErrStateTooLarge = errors.New("integration: ownership state is too large")
	// ErrStateInsecure marks state permissions that are more open than
	// 0700/0600 on Unix-like systems.
	ErrStateInsecure = errors.New("integration: state permissions are too open")
	// ErrStatePlatform marks an ownership log recorded for a different
	// platform than the active adapter.
	ErrStatePlatform = errors.New("integration: ownership state belongs to another platform")
	// ErrInvalidPolicy marks a malformed or internally inconsistent shell
	// policy document.
	ErrInvalidPolicy = errors.New("integration: invalid shell policy")
)
