//go:build darwin && cgo

package main

/*
#cgo CFLAGS: -I${SRCDIR}/../engine
#include <stdlib.h>
#include <string.h>
#include "NanaZipEngine.h"
#include "callbacks_darwin.h"
*/
import "C"

import "unsafe"

// updateToStage calls the C ABI update pipeline. The old archive is read by
// the engine; the new archive bytes only go through the approved output
// callbacks. Passwords are C strings for this call only and are wiped before
// the C memory is freed.
func (cgoBackend) updateToStage(archiveName string, opts UpdateOptions, bridge Bridge, output OutputBridge) (Result, error) {
	setActiveBridge(bridge)
	defer setActiveBridge(nil)
	setActiveOutput(output)
	defer setActiveOutput(nil)
	cbs := fillCallbacks()

	cname := C.CString(archiveName)
	defer C.free(unsafe.Pointer(cname))
	csource := C.CString(opts.SourcePath)
	defer C.free(unsafe.Pointer(csource))
	cformat := C.CString(opts.Format)
	defer C.free(unsafe.Pointer(cformat))

	copts := (*C.NZUpdateOptions)(C.calloc(1, C.sizeof_NZUpdateOptions))
	defer C.free(unsafe.Pointer(copts))
	copts.sourcePath = csource
	copts.format = cformat
	switch opts.UpdateMode {
	case "updateAndAdd":
		copts.updateMode = C.uint32_t(C.NZUpdateModeUpdateAndAdd)
	case "freshen":
		copts.updateMode = C.uint32_t(C.NZUpdateModeFreshen)
	case "synchronize":
		copts.updateMode = C.uint32_t(C.NZUpdateModeSynchronize)
	default:
		copts.updateMode = C.uint32_t(C.NZUpdateModeAddAndReplace)
	}

	if len(opts.Inputs) > 0 {
		mem := C.calloc(C.size_t(len(opts.Inputs)), C.size_t(C.sizeof_NZUpdateInput))
		defer C.free(mem)
		arr := unsafe.Slice((*C.NZUpdateInput)(mem), len(opts.Inputs))
		for i, in := range opts.Inputs {
			csrc := C.CString(in.Source)
			cpath := C.CString(in.Path)
			defer C.free(unsafe.Pointer(csrc))
			defer C.free(unsafe.Pointer(cpath))
			arr[i].source = csrc
			arr[i].path = cpath
		}
		copts.inputs = (*C.NZUpdateInput)(mem)
		copts.inputCount = C.uint32_t(len(opts.Inputs))
	}
	if len(opts.DeleteIndices) > 0 {
		mem := C.calloc(C.size_t(len(opts.DeleteIndices)), C.size_t(unsafe.Sizeof(C.uint32_t(0))))
		defer C.free(mem)
		arr := unsafe.Slice((*C.uint32_t)(mem), len(opts.DeleteIndices))
		for i, idx := range opts.DeleteIndices {
			arr[i] = C.uint32_t(idx)
		}
		copts.deleteIndices = (*C.uint32_t)(mem)
		copts.deleteCount = C.uint32_t(len(opts.DeleteIndices))
	}
	if len(opts.Renames) > 0 {
		mem := C.calloc(C.size_t(len(opts.Renames)), C.size_t(C.sizeof_NZUpdateRename))
		defer C.free(mem)
		arr := unsafe.Slice((*C.NZUpdateRename)(mem), len(opts.Renames))
		for i, rn := range opts.Renames {
			cpath := C.CString(rn.Path)
			defer C.free(unsafe.Pointer(cpath))
			arr[i].index = C.uint32_t(rn.Index)
			arr[i].path = cpath
		}
		copts.renames = (*C.NZUpdateRename)(mem)
		copts.renameCount = C.uint32_t(len(opts.Renames))
	}
	if len(opts.Comments) > 0 {
		mem := C.calloc(C.size_t(len(opts.Comments)), C.size_t(C.sizeof_NZUpdateComment))
		defer C.free(mem)
		arr := unsafe.Slice((*C.NZUpdateComment)(mem), len(opts.Comments))
		for i, cm := range opts.Comments {
			ctext := C.CString(cm.Comment)
			defer C.free(unsafe.Pointer(ctext))
			arr[i].index = C.uint32_t(cm.Index)
			arr[i].comment = ctext
		}
		copts.comments = (*C.NZUpdateComment)(mem)
		copts.commentCount = C.uint32_t(len(opts.Comments))
	}
	if len(opts.Props) > 0 {
		mem := C.calloc(C.size_t(len(opts.Props)), C.size_t(C.sizeof_NZProperty))
		defer C.free(mem)
		arr := unsafe.Slice((*C.NZProperty)(mem), len(opts.Props))
		for i, p := range opts.Props {
			cn := C.CString(p.Name)
			cv := C.CString(p.Value)
			defer C.free(unsafe.Pointer(cn))
			defer C.free(unsafe.Pointer(cv))
			arr[i].name = cn
			arr[i].value = cv
		}
		copts.properties = (*C.NZProperty)(mem)
		copts.propertyCount = C.uint32_t(len(opts.Props))
	}
	if opts.SourcePassword != nil {
		cpw := C.CString(*opts.SourcePassword)
		copts.sourcePassword = cpw
		defer wipeAndFree(cpw, *opts.SourcePassword)
	}
	if opts.NewPassword != nil {
		cpw := C.CString(*opts.NewPassword)
		copts.newPassword = cpw
		defer wipeAndFree(cpw, *opts.NewPassword)
	}

	var ocbs C.NZOutputCallbacks
	C.mygo_fill_output_callbacks(&ocbs, nil)
	res := C.nz_update_to_output(cname, copts, &cbs, &ocbs)
	return resultFromC(res), nil
}

// wipeAndFree best-effort clears a password C string before freeing it.
func wipeAndFree(p *C.char, password string) {
	if p == nil {
		return
	}
	if n := len(password); n > 0 {
		C.memset(unsafe.Pointer(p), 0, C.size_t(n))
	}
	C.free(unsafe.Pointer(p))
}
