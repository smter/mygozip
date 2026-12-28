//go:build !(darwin && cgo) && !windows

package main

import (
	"errors"
	"os"
)

// Hashing is implemented only by the verified platform backends (macOS cgo and
// Windows COM). Other targets fail closed: no hasher is fabricated and no hash
// request reports success.
func newNativeHasher(name string, digestSize uint32) (nativeHasher, error) {
	return nil, errors.New("hashing is not implemented on this platform")
}

func openHashFile(path string) (*os.File, error) {
	return nil, errors.New("hashing is not implemented on this platform")
}
