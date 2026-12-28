//go:build !darwin || !cgo

package main

import "errors"

var errEngineUnavailable = errors.New("native engine backend is unavailable: macOS needs cgo; the Windows adapter is not implemented yet")

// failClosedBackend reports no capability and fails every operation instead of
// pretending a backend is available. A real platform adapter replaces it.
type failClosedBackend struct{}

func (failClosedBackend) abiVersion() uint32 { return 2 }

func (failClosedBackend) init(string) error { return errEngineUnavailable }

func (failClosedBackend) capabilities() Capabilities {
	return Capabilities{Formats: []formatInfo{}, Codecs: []codecInfo{}, Hashers: []hasherInfo{}}
}

func (failClosedBackend) inspect(string, Bridge) (*ArchiveInfo, error) {
	return nil, errEngineUnavailable
}

func (failClosedBackend) test(string, Bridge) (Result, error) {
	return Result{}, errEngineUnavailable
}

func (failClosedBackend) extract(string, string, Bridge) (Result, error) {
	return Result{}, errEngineUnavailable
}

func (failClosedBackend) create(CreateOptions, Bridge) Result {
	return Result{Status: StatusUnsupported}
}
