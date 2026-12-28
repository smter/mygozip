//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"unsafe"
)

// IHasher/IHashers vtable indices from ICoder.h (IUnknown occupies 0..2).
const (
	vtblHashersCreateHasher = 5
	vtblHasherInit          = 3
	vtblHasherUpdate        = 4
	vtblHasherFinal         = 5
)

// winComHasher wraps one official Core DLL IHasher. The hasher is created from
// the live IHashers GetHashers export and matched by runtime name; no fallback
// algorithm exists and no stub success is reported when the DLL lacks it.
type winComHasher struct {
	ptr  uintptr
	size uint32
}

func winHasherBackend() (*winComBackend, uintptr, error) {
	b, ok := platformBackend.(*winComBackend)
	if !ok || b == nil {
		return nil, 0, errors.New("Windows COM backend is unavailable")
	}
	b.mu.Lock()
	inited := b.inited
	export := b.exports.getHashers
	b.mu.Unlock()
	if !inited || export == 0 {
		return nil, 0, errors.New("Windows COM engine is not initialized")
	}
	return b, export, nil
}

func newNativeHasher(name string, digestSize uint32) (nativeHasher, error) {
	if digestSize == 0 || digestSize > 128 {
		return nil, fmt.Errorf("invalid digest size %d", digestSize)
	}
	_, export, err := winHasherBackend()
	if err != nil {
		return nil, err
	}
	var hashers uintptr
	hr := winCallExport(export, uintptr(unsafe.Pointer(&hashers)))
	runtime.KeepAlive(&hashers)
	if hr != winSOK || hashers == 0 {
		return nil, fmt.Errorf("GetHashers: HRESULT 0x%08X", hr)
	}
	defer winComRelease(hashers)
	count := winCallMethod(hashers, vtblHashersGetNumHashers)
	if count > 4096 {
		return nil, fmt.Errorf("GetNumHashers returned implausible count %d", count)
	}
	for i := uint32(0); i < count; i++ {
		nameV, perr := winHasherProp(hashers, i, winMethodPropName)
		if perr != nil {
			return nil, perr
		}
		if !strings.EqualFold(nameV.str, name) {
			continue
		}
		sizeV, perr := winHasherProp(hashers, i, winMethodPropDigestSize)
		if perr != nil {
			return nil, perr
		}
		size := uint32(0)
		if u, ok := winUint64Prop(sizeV); ok {
			size = uint32(u)
		}
		if size == 0 || size != digestSize {
			return nil, fmt.Errorf("hasher digest size does not match the live capability snapshot")
		}
		var h uintptr
		hr = winCallMethod(hashers, vtblHashersCreateHasher, uintptr(i), uintptr(unsafe.Pointer(&h)))
		if hr != winSOK || h == 0 {
			return nil, fmt.Errorf("CreateHasher: HRESULT 0x%08X", hr)
		}
		// IHasher::Init/Update/Final are declared with Z7_IFACEM_IHasher's
		// x##2(void, ...) form: they return void, not HRESULT. Do not
		// inspect the return register for these calls.
		winCallMethod(h, vtblHasherInit)
		return &winComHasher{ptr: h, size: size}, nil
	}
	return nil, errors.New("hash algorithm is not available in the loaded modules")
}

func (h *winComHasher) Update(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	if h == nil || h.ptr == 0 {
		return errors.New("hasher is not initialized")
	}
	// Update returns void in 7-Zip's IHasher interface.
	winCallMethod(h.ptr, vtblHasherUpdate, uintptr(unsafe.Pointer(&p[0])), uintptr(len(p)))
	return nil
}

func (h *winComHasher) Final() ([]byte, error) {
	if h == nil || h.ptr == 0 {
		return nil, errors.New("hasher is not initialized")
	}
	if h.size == 0 || h.size > 128 {
		return nil, fmt.Errorf("invalid digest size %d", h.size)
	}
	buf := make([]byte, h.size)
	// Final returns void in 7-Zip's IHasher interface.
	winCallMethod(h.ptr, vtblHasherFinal, uintptr(unsafe.Pointer(&buf[0])))
	return buf, nil
}

func (h *winComHasher) Close() {
	if h != nil && h.ptr != 0 {
		winComRelease(h.ptr)
		h.ptr = 0
	}
}

// openHashFile opens the target normally on Windows. hashOneFile checks Lstat
// before the open and the opened identity/size/mtime afterwards, rejecting any
// replacement or reparse-point redirect before bytes are accepted.
func openHashFile(path string) (*os.File, error) {
	return os.Open(path)
}
