//go:build windows

package main

import (
	"runtime"
	"sort"
	"unsafe"
)

// decodeRawEntries implements the optional RawEntryDecoder seam on Windows
// through the approved extraction callback. The old archive is opened
// read-only; payloads are written only through the worker's OutputBridge.
func (b *winComBackend) decodeRawEntries(sourcePath, format string, indices []uint32, bridge Bridge, output OutputBridge) (Result, error) {
	if err := b.ready(); err != nil {
		return Result{}, err
	}
	if !b.writeEnabled {
		return Result{}, &OpenError{Status: StatusUnsupported, Message: "Windows COM adapter was started with a read-only manifest; raw entry decoding is unavailable"}
	}
	if output == nil {
		return Result{}, &OpenError{Status: StatusUnsupported, Message: "staged output is unavailable"}
	}
	sess, err := b.openBest(sourcePath, bridge)
	if err != nil {
		return Result{}, err
	}
	defer sess.close()
	if sess.format == nil || sess.format.name != format {
		return Result{}, &OpenError{Status: StatusUnsupported, Message: "the source archive format does not match the requested format"}
	}
	ordered := append([]uint32(nil), indices...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })
	unique := ordered[:0]
	for _, idx := range ordered {
		if len(unique) == 0 || unique[len(unique)-1] != idx {
			unique = append(unique, idx)
		}
	}
	if len(unique) == 0 {
		return Result{Status: StatusOK}, nil
	}
	paths, isDirs, err := winReadItemNames(sess.archive)
	if err != nil {
		return Result{}, &OpenError{Status: StatusFailed, Message: err.Error()}
	}
	for _, idx := range unique {
		if int(idx) >= len(isDirs) {
			winBridgeFailure(bridge, "", "raw entry index is out of range")
			return Result{Status: StatusFailed, FailureCount: 1}, nil
		}
		if isDirs[idx] {
			winBridgeFailure(bridge, "", "directory items have no raw payload")
			return Result{Status: StatusFailed, FailureCount: 1}, nil
		}
	}
	cb, state := winNewApprovedExtractObj(bridge, sess.cache, sess.archive, paths, isDirs, output)
	idxPtr := uintptr(unsafe.Pointer(&unique[0]))
	hr := winCallMethod(sess.archive, vtblInArchiveExtract, idxPtr, uintptr(len(unique)), 0, cb)
	runtime.KeepAlive(unique)
	state.finalize(hr)
	winComRelease(cb)
	return state.result(hr), nil
}
