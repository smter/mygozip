//go:build darwin && cgo

package main

/*
#include <stdint.h>
*/
import "C"
import "unsafe"

//export goNzPassword
func goNzPassword(context unsafe.Pointer) *C.char {
	b := loadBridge()
	if b == nil {
		return nil
	}
	pw, ok := b.Password()
	if !ok {
		return nil
	}
	return C.CString(pw)
}

//export goNzProgress
func goNzProgress(context unsafe.Pointer, completed C.uint64_t, total C.uint64_t, path *C.char) C.int {
	b := loadBridge()
	if b == nil {
		return 0
	}
	p := ""
	if path != nil {
		p = C.GoString(path)
	}
	if b.Progress(uint64(completed), uint64(total), p) {
		return 1
	}
	return 0
}

//export goNzOverwrite
func goNzOverwrite(context unsafe.Pointer, existingPath *C.char, existingSize C.uint64_t,
	existingModified C.double, incomingPath *C.char, incomingSize C.uint64_t,
	incomingModified C.double) C.int {
	b := loadBridge()
	if b == nil {
		return C.int(OverwriteCancel)
	}
	ep := ""
	if existingPath != nil {
		ep = C.GoString(existingPath)
	}
	ip := ""
	if incomingPath != nil {
		ip = C.GoString(incomingPath)
	}
	ans := b.Overwrite(ep, FileStamp{Size: uint64(existingSize), Modified: float64(existingModified)},
		ip, FileStamp{Size: uint64(incomingSize), Modified: float64(incomingModified)})
	return C.int(ans)
}

//export goNzFailure
func goNzFailure(context unsafe.Pointer, path *C.char, message *C.char) {
	b := loadBridge()
	if b == nil {
		return
	}
	p := ""
	if path != nil {
		p = C.GoString(path)
	}
	m := ""
	if message != nil {
		m = C.GoString(message)
	}
	b.Failure(p, m)
}

func setCError(buf *C.char, size C.uint32_t, message string) {
	if buf == nil || size == 0 {
		return
	}
	out := unsafe.Slice((*byte)(unsafe.Pointer(buf)), int(size))
	n := copy(out, message)
	if n >= len(out) {
		n = len(out) - 1
	}
	out[n] = 0
}

//export goNzOutputBegin
func goNzOutputBegin(context unsafe.Pointer, index C.uint32_t, kind C.uint32_t,
	linkTarget *C.char, errbuf *C.char, errSize C.uint32_t) C.int {
	out := loadOutput()
	if out == nil {
		setCError(errbuf, errSize, "no output bridge is active")
		return 1
	}
	target := ""
	if linkTarget != nil {
		target = C.GoString(linkTarget)
	}
	if err := out.BeginItem(uint32(index), OutputKind(kind), target); err != nil {
		setCError(errbuf, errSize, err.Error())
		return 1
	}
	return 0
}

//export goNzOutputWrite
func goNzOutputWrite(context unsafe.Pointer, data *C.uint8_t, size C.uint64_t,
	errbuf *C.char, errSize C.uint32_t) C.int {
	out := loadOutput()
	if out == nil {
		setCError(errbuf, errSize, "no output bridge is active")
		return 1
	}
	if size == 0 {
		return 0
	}
	if uint64(size) > 1<<30 {
		setCError(errbuf, errSize, "output write chunk is too large")
		return 1
	}
	buf := unsafe.Slice((*byte)(unsafe.Pointer(data)), int(size))
	if err := out.WriteItem(buf); err != nil {
		setCError(errbuf, errSize, err.Error())
		return 1
	}
	return 0
}

//export goNzOutputEnd
func goNzOutputEnd(context unsafe.Pointer, index C.uint32_t, errbuf *C.char, errSize C.uint32_t) C.int {
	out := loadOutput()
	if out == nil {
		setCError(errbuf, errSize, "no output bridge is active")
		return 1
	}
	if err := out.EndItem(uint32(index)); err != nil {
		setCError(errbuf, errSize, err.Error())
		return 1
	}
	return 0
}

//export goNzOutputAbort
func goNzOutputAbort(context unsafe.Pointer, index C.uint32_t) {
	if out := loadOutput(); out != nil {
		out.AbortItem(uint32(index))
	}
}

//export goNzOutputSeek
func goNzOutputSeek(context unsafe.Pointer, offset C.int64_t, origin C.uint32_t,
	newPosition *C.uint64_t, errbuf *C.char, errSize C.uint32_t) C.int {
	out := loadOutput()
	seeker, ok := out.(OutputSeeker)
	if !ok {
		setCError(errbuf, errSize, "output bridge does not support seeking")
		return 1
	}
	pos, err := seeker.SeekItem(int64(offset), int(origin))
	if err != nil {
		setCError(errbuf, errSize, err.Error())
		return 1
	}
	if newPosition != nil {
		*newPosition = C.uint64_t(pos)
	}
	return 0
}

//export goNzOutputTruncate
func goNzOutputTruncate(context unsafe.Pointer, size C.uint64_t, errbuf *C.char, errSize C.uint32_t) C.int {
	out := loadOutput()
	truncater, ok := out.(OutputTruncater)
	if !ok {
		setCError(errbuf, errSize, "output bridge does not support resizing")
		return 1
	}
	if uint64(size) > 1<<62 {
		setCError(errbuf, errSize, "output resize is too large")
		return 1
	}
	if err := truncater.TruncateItem(int64(size)); err != nil {
		setCError(errbuf, errSize, err.Error())
		return 1
	}
	return 0
}
