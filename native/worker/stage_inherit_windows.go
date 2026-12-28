//go:build windows

package main

import (
	"mygozip/internal/safefs"
)

// validInheritedStageHandle reports whether handle can name an inherited
// staging directory. Windows HANDLEs are pointer-sized values, not small
// descriptor numbers, so only NULL is rejected here.
func validInheritedStageHandle(handle int) bool {
	return handle != 0
}

// openInheritedStage duplicates the inherited stage HANDLE and validates its
// identity. It does not take ownership of handle: the worker keeps inherited
// handles open for its lifetime so several requests may use the same stage.
func openInheritedStage(handle int, identityText string) (*safefs.Stage, error) {
	id, err := safefs.ParseFileIdentity(identityText)
	if err != nil {
		return nil, err
	}
	return safefs.StageFromInheritedHandle(uintptr(handle), id)
}
