//go:build !windows

package sfxruntime

import "testing"

// installTestPrivateSecurity is a no-op on non-Windows: temp_other.go enforces
// the private directory mode without a DACL gate.
func installTestPrivateSecurity(t *testing.T) {
	t.Helper()
}
