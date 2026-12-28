//go:build windows

package main

// engine_windows.go reserves the Windows platform split. The current backend
// is intentionally fail-closed: task-51 probes an official Core DLL plus a
// pure-Go COM adapter, and that adapter should replace this placeholder by
// implementing nativeBackend in pure Go (no cgo). Until then the worker must
// not report any Windows capability as available.
func newPlatformBackend() nativeBackend { return failClosedBackend{} }
