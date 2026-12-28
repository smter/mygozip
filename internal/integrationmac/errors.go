package integrationmac

import "errors"

// Sentinel errors. Callers classify failures with errors.Is. Error text never
// includes policy values, command output, passwords, or tokens.
var (
	// ErrInvalidConfig marks a malformed Config or Deps.
	ErrInvalidConfig = errors.New("integrationmac: invalid configuration")
	// ErrUnsupportedPlatform marks adapter use on a non-darwin build.
	ErrUnsupportedPlatform = errors.New("integrationmac: unsupported platform")
	// ErrObservation marks an adapter state that could not be read or parsed
	// safely. The adapter never guesses around it.
	ErrObservation = errors.New("integrationmac: cannot observe integration state")
	// ErrFixedCommand marks a failed fixed system command.
	ErrFixedCommand = errors.New("integrationmac: fixed system command failed")
	// ErrMalformedResult marks unexpected output from a fixed system command
	// or a fixed command outside the allowlist.
	ErrMalformedResult = errors.New("integrationmac: malformed fixed command result")
	// ErrSelfIdentity marks a self bundle/extension identity that is not usable
	// for this operation.
	ErrSelfIdentity = errors.New("integrationmac: self bundle or extension identity is not usable")
	// ErrAppGroup marks an App Group precondition that is not met.
	ErrAppGroup = errors.New("integrationmac: app group precondition is not met")
	// ErrPolicyState marks an unusable shared policy or marker state.
	ErrPolicyState = errors.New("integrationmac: shared policy state is not usable")
	// ErrUnsupportedItem marks an item the macOS adapter does not own.
	ErrUnsupportedItem = errors.New("integrationmac: unsupported integration item")
	// ErrManifest marks generated manifest bytes that are absent or whose
	// payload hash does not match the wrapper manifestVersion.
	ErrManifest = errors.New("integrationmac: generated shell manifest is not trusted")
	// ErrRegistrationCleanupNotReady marks an uninstall registration cleanup
	// whose core ownership state still has claims or whose election is in use.
	ErrRegistrationCleanupNotReady = errors.New("integrationmac: core cleanup must complete before registration cleanup")
	// ErrRegistrationCleanupIncomplete marks a registration cleanup whose commands
	// or post-observation did not complete.
	ErrRegistrationCleanupIncomplete = errors.New("integrationmac: registration cleanup is incomplete")
	// ErrInvalidPlan marks a registration cleanup plan that does not match this adapter.
	ErrInvalidPlan = errors.New("integrationmac: invalid registration cleanup plan")
	// ErrRegistrationNotOwned marks a registration cleanup without a valid,
	// completed core ownership log for this platform.
	ErrRegistrationNotOwned = errors.New("integrationmac: registration cleanup has no ownership evidence")
)
