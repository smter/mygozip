//go:build darwin && cgo

package main

/*
#include <stdlib.h>
#include <stdint.h>
#include "NanaZipEngine.h"
#include "callbacks_darwin.h"
*/
import "C"
import "unsafe"

// The //export functions below bridge the C rebuild spool callbacks to the
// worker's active rebuildSpool. They live in this file because a file with
// //export may only carry declarations in its cgo preamble; the C wrapper
// definitions live in rebuild_darwin.go.

//export goNzSpoolBegin
func goNzSpoolBegin(context unsafe.Pointer, index C.uint32_t, kind C.uint32_t,
	linkTarget *C.char, errbuf *C.char, errSize C.uint32_t) C.int {
	s := loadRebuildSpool()
	if s == nil {
		setCError(errbuf, errSize, "no rebuild spool is active")
		return 1
	}
	target := ""
	if linkTarget != nil {
		target = C.GoString(linkTarget)
	}
	if err := s.BeginItem(uint32(index), OutputKind(kind), target); err != nil {
		setCError(errbuf, errSize, err.Error())
		return 1
	}
	return 0
}

//export goNzSpoolWrite
func goNzSpoolWrite(context unsafe.Pointer, data *C.uint8_t, size C.uint64_t,
	errbuf *C.char, errSize C.uint32_t) C.int {
	s := loadRebuildSpool()
	if s == nil {
		setCError(errbuf, errSize, "no rebuild spool is active")
		return 1
	}
	if size == 0 {
		return 0
	}
	if uint64(size) > 1<<30 {
		setCError(errbuf, errSize, "spool write chunk is too large")
		return 1
	}
	buf := unsafe.Slice((*byte)(unsafe.Pointer(data)), int(size))
	if err := s.WriteItem(buf); err != nil {
		setCError(errbuf, errSize, err.Error())
		return 1
	}
	return 0
}

//export goNzSpoolEnd
func goNzSpoolEnd(context unsafe.Pointer, index C.uint32_t, errbuf *C.char, errSize C.uint32_t) C.int {
	s := loadRebuildSpool()
	if s == nil {
		setCError(errbuf, errSize, "no rebuild spool is active")
		return 1
	}
	if err := s.EndItem(uint32(index)); err != nil {
		setCError(errbuf, errSize, err.Error())
		return 1
	}
	return 0
}

//export goNzSpoolAbort
func goNzSpoolAbort(context unsafe.Pointer, index C.uint32_t) {
	if s := loadRebuildSpool(); s != nil {
		s.AbortItem(uint32(index))
	}
}

//export goNzSpoolOpen
func goNzSpoolOpen(context unsafe.Pointer, index C.uint32_t, handle *C.uint64_t,
	errbuf *C.char, errSize C.uint32_t) C.int {
	s := loadRebuildSpool()
	if s == nil {
		setCError(errbuf, errSize, "no rebuild spool is active")
		return 1
	}
	h, err := s.openRead(uint32(index))
	if err != nil {
		setCError(errbuf, errSize, err.Error())
		return 1
	}
	if handle != nil {
		*handle = C.uint64_t(h)
	}
	return 0
}

//export goNzSpoolRead
func goNzSpoolRead(context unsafe.Pointer, handle C.uint64_t, buffer *C.uint8_t,
	capacity C.uint32_t, readOut *C.uint32_t, errbuf *C.char, errSize C.uint32_t) C.int {
	s := loadRebuildSpool()
	if s == nil {
		setCError(errbuf, errSize, "no rebuild spool is active")
		return 1
	}
	if uint64(capacity) > 1<<30 {
		setCError(errbuf, errSize, "spool read size is too large")
		return 1
	}
	var n int
	if capacity > 0 && buffer != nil {
		buf := unsafe.Slice((*byte)(unsafe.Pointer(buffer)), int(capacity))
		var err error
		n, err = s.readHandle(uint64(handle), buf)
		if err != nil {
			setCError(errbuf, errSize, err.Error())
			return 1
		}
	}
	if readOut != nil {
		*readOut = C.uint32_t(n)
	}
	return 0
}

//export goNzSpoolClose
func goNzSpoolClose(context unsafe.Pointer, handle C.uint64_t) {
	if s := loadRebuildSpool(); s != nil {
		s.closeHandle(uint64(handle))
	}
}

// decodeRawEntries implements the optional RawEntryDecoder seam on macOS.
func (cgoBackend) decodeRawEntries(sourcePath, format string, indices []uint32, bridge Bridge, output OutputBridge) (Result, error) {
	setActiveBridge(bridge)
	defer setActiveBridge(nil)
	setActiveOutput(output)
	defer setActiveOutput(nil)
	cbs := fillCallbacks()
	var ocbs C.NZOutputCallbacks
	C.mygo_fill_output_callbacks(&ocbs, nil)
	csrc := C.CString(sourcePath)
	defer C.free(unsafe.Pointer(csrc))
	cfmt := C.CString(format)
	defer C.free(unsafe.Pointer(cfmt))
	var copts C.NZRawDecodeOptions
	copts.sourcePath = csrc
	copts.format = cfmt
	var cindices []C.uint32_t
	if len(indices) > 0 {
		mem := C.calloc(C.size_t(len(indices)), C.size_t(unsafe.Sizeof(C.uint32_t(0))))
		if mem == nil {
			return Result{Status: StatusOutOfMemory}, nil
		}
		defer C.free(mem)
		cindices = unsafe.Slice((*C.uint32_t)(mem), len(indices))
		for i, idx := range indices {
			cindices[i] = C.uint32_t(idx)
		}
		copts.indices = (*C.uint32_t)(mem)
		copts.indexCount = C.uint32_t(len(indices))
	}
	res := C.nz_decode_raw_entries_to_output(&copts, &cbs, &ocbs)
	return resultFromC(res), nil
}
