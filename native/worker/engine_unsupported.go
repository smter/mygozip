//go:build !windows && (!darwin || !cgo)

package main

// Non-macOS builds (including darwin without cgo) have no engine backend yet.
func newPlatformBackend() nativeBackend { return failClosedBackend{} }
