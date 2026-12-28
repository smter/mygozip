//go:build !windows

package integrationwin

import "mygozip/internal/integration"

// NewSystem is the fail-closed non-Windows fallback. There is no registry or
// Windows package subsystem to integrate with, so both components report
// unsupported, Inspect returns no items, Compile returns no targets, and every
// mutation fails with ErrUnsupported. Builds for Linux/macOS never import
// os/exec or Windows registry code from this package.
func NewSystem(_ SystemOptions) (integration.Adapter, error) {
	return &Adapter{unsupported: true}, nil
}
