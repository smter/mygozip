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
