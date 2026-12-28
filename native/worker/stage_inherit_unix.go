//go:build darwin || linux

package main

import (
	"mygozip/internal/safefs"
)

// validInheritedStageHandle reports whether fd can name an inherited stage
// directory on this platform. 0-2 are the standard streams and are never
// accepted.
func validInheritedStageHandle(fd int) bool {
	return fd >= 3 && fd <= 1<<20
}

// openInheritedStage duplicates the inherited stage descriptor and validates
// its identity. It does not take ownership of fd: the worker keeps inherited
// descriptors open for its lifetime so several requests may use the same
// stage.
func openInheritedStage(fd int, identityText string) (*safefs.Stage, error) {
	id, err := safefs.ParseFileIdentity(identityText)
	if err != nil {
		return nil, err
	}
	return safefs.StageFromInheritedHandle(uintptr(fd), id)
}
