//go:build darwin && cgo

package main

/*
#cgo CFLAGS: -I${SRCDIR}/../engine
#include <stdlib.h>
#include "NanaZipEngine.h"
*/
import "C"

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

// cgoHasher wraps one streaming NZHasher from the C ABI. The C++ engine resolves
// the algorithm against the loaded modules' IHashers; nothing here chooses a
// fallback algorithm or reads a static hasher table.
type cgoHasher struct {
	h    *C.NZHasher
	size uint32
}

func cgoHashError(prefix string, msg *C.char) error {
	if msg != nil {
		defer C.free(unsafe.Pointer(msg))
		if *msg != 0 {
			return fmt.Errorf("%s: %s", prefix, C.GoString(msg))
		}
	}
	return fmt.Errorf("%s", prefix)
}

func newNativeHasher(name string, digestSize uint32) (nativeHasher, error) {
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	var h *C.NZHasher
	var msg *C.char
	st := C.nz_hash_create(cname, &h, &msg)
	if st != C.NZStatusOK || h == nil {
		if msg != nil {
			C.free(unsafe.Pointer(msg))
		}
		return nil, fmt.Errorf("hash algorithm is not available: %s", name)
	}
	if msg != nil {
		C.free(unsafe.Pointer(msg))
	}
	return &cgoHasher{h: h, size: digestSize}, nil
}

func (h *cgoHasher) Update(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	var msg *C.char
	st := C.nz_hash_update(h.h, (*C.uint8_t)(unsafe.Pointer(&p[0])), C.uint64_t(len(p)), &msg)
	if st != C.NZStatusOK {
		return cgoHashError("hash update failed", msg)
	}
	if msg != nil {
		C.free(unsafe.Pointer(msg))
	}
	return nil
}

func (h *cgoHasher) Final() ([]byte, error) {
	if h.size == 0 || h.size > 128 {
		return nil, fmt.Errorf("invalid digest size %d", h.size)
	}
	buf := make([]byte, h.size)
	var got C.uint32_t
	var msg *C.char
	st := C.nz_hash_final(h.h, (*C.uint8_t)(unsafe.Pointer(&buf[0])), C.uint32_t(len(buf)), &got, &msg)
	if st != C.NZStatusOK {
		return nil, cgoHashError("hash finalization failed", msg)
	}
	if msg != nil {
		C.free(unsafe.Pointer(msg))
	}
	if uint32(got) != h.size {
		return nil, fmt.Errorf("hash digest size changed")
	}
	return buf, nil
}

func (h *cgoHasher) Close() {
	if h != nil && h.h != nil {
		C.nz_hash_destroy(h.h)
		h.h = nil
	}
}

// openHashFile opens the final path component without following a symbolic link
// or blocking on a FIFO. Identity, size and mtime are checked again by hashOneFile.
func openHashFile(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}
