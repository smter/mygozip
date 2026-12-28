//go:build windows

package main

// engine_windows.go selects the pure-Go COM read backend for the Windows worker.
// It needs no cgo and keeps the existing nativeBackend seam: inspect and test
// read archives through the pinned NanaZip.Core.dll; extract/create stay
// fail-closed until the safe output callback unit exists.
func newPlatformBackend() nativeBackend { return &winComBackend{} }
