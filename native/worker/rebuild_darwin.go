//go:build darwin && cgo

package main

/*
#cgo CFLAGS: -I${SRCDIR}/../engine
#include <stdint.h>
#include <string.h>
#include <stdlib.h>
#include "NanaZipEngine.h"
#include "callbacks_darwin.h"

extern int goNzSpoolBegin(void *context, uint32_t index, uint32_t kind,
                          const char *linkTarget, char *error, uint32_t errorSize);
extern int goNzSpoolWrite(void *context, const uint8_t *data, uint64_t size,
                          char *error, uint32_t errorSize);
extern int goNzSpoolEnd(void *context, uint32_t index, char *error, uint32_t errorSize);
extern void goNzSpoolAbort(void *context, uint32_t index);
extern int goNzSpoolOpen(void *context, uint32_t index, uint64_t *handle,
                         char *error, uint32_t errorSize);
extern int goNzSpoolRead(void *context, uint64_t handle, uint8_t *buffer, uint32_t capacity,
                         uint32_t *readOut, char *error, uint32_t errorSize);
extern void goNzSpoolClose(void *context, uint64_t handle);

static int cb_spool_begin(void *context, uint32_t index, uint32_t kind, const char *linkTarget,
                          char *error, uint32_t errorSize)
{
    return goNzSpoolBegin(context, index, kind, linkTarget, error, errorSize);
}
static int cb_spool_write(void *context, const uint8_t *data, uint64_t size,
                          char *error, uint32_t errorSize)
{
    return goNzSpoolWrite(context, data, size, error, errorSize);
}
static int cb_spool_end(void *context, uint32_t index, char *error, uint32_t errorSize)
{
    return goNzSpoolEnd(context, index, error, errorSize);
}
static void cb_spool_abort(void *context, uint32_t index)
{
    goNzSpoolAbort(context, index);
}
static int cb_spool_open(void *context, uint32_t index, uint64_t *handle,
                         char *error, uint32_t errorSize)
{
    return goNzSpoolOpen(context, index, handle, error, errorSize);
}
static int cb_spool_read(void *context, uint64_t handle, uint8_t *buffer, uint32_t capacity,
                         uint32_t *readOut, char *error, uint32_t errorSize)
{
    return goNzSpoolRead(context, handle, buffer, capacity, readOut, error, errorSize);
}
static void cb_spool_close(void *context, uint64_t handle)
{
    goNzSpoolClose(context, handle);
}

static void mygo_fill_rebuild_callbacks(NZRebuildCallbacks *callbacks)
{
    callbacks->structSize = (uint32_t)sizeof(NZRebuildCallbacks);
    callbacks->version = NZ_REBUILD_CALLBACKS_VERSION;
    callbacks->context = NULL;
    callbacks->spool_begin_item = cb_spool_begin;
    callbacks->spool_write_item = cb_spool_write;
    callbacks->spool_end_item = cb_spool_end;
    callbacks->spool_abort_item = cb_spool_abort;
    callbacks->spool_open = cb_spool_open;
    callbacks->spool_read = cb_spool_read;
    callbacks->spool_close = cb_spool_close;
}
*/
import "C"

import "unsafe"

func cWipeFree(p *C.char, n int) {
	if p == nil {
		return
	}
	if n > 0 {
		C.memset(unsafe.Pointer(p), 0, C.size_t(n))
	}
	C.free(unsafe.Pointer(p))
}

func rebuildModeToC(mode string) (C.uint32_t, bool) {
	switch mode {
	case "", rebuildPasswordKeep:
		return C.uint32_t(C.NZRebuildPasswordKeep), true
	case rebuildPasswordNone:
		return C.uint32_t(C.NZRebuildPasswordNone), true
	case rebuildPasswordSet:
		return C.uint32_t(C.NZRebuildPasswordSet), true
	}
	return 0, false
}

// rebuildToStage implements StagedRebuilder on macOS through the additive ABI2
// nz_rebuild_to_output entry. All payload and archive bytes flow through Go
// callbacks into the inherited stage; no destination path is opened.
func (cgoBackend) rebuildToStage(archiveName string, opts RebuildOptions, bridge Bridge, spool *rebuildSpool, output OutputBridge) (Result, error) {
	mode, ok := rebuildModeToC(opts.PasswordMode)
	if !ok {
		return Result{}, &OpenError{Status: StatusFailed, Message: "unknown rebuild password mode"}
	}
	setActiveBridge(bridge)
	defer setActiveBridge(nil)
	setActiveOutput(output)
	defer setActiveOutput(nil)
	setActiveRebuildSpool(spool)
	defer setActiveRebuildSpool(nil)
	cbs := fillCallbacks()
	var ocbs C.NZOutputCallbacks
	C.mygo_fill_output_callbacks(&ocbs, nil)
	var rcbs C.NZRebuildCallbacks
	C.mygo_fill_rebuild_callbacks(&rcbs)
	cname := C.CString(archiveName)
	defer C.free(unsafe.Pointer(cname))
	csource := C.CString(opts.SourcePath)
	defer C.free(unsafe.Pointer(csource))
	cfmt := C.CString(opts.Format)
	defer C.free(unsafe.Pointer(cfmt))
	copts := (*C.NZRebuildOptions)(C.calloc(1, C.sizeof_NZRebuildOptions))
	defer C.free(unsafe.Pointer(copts))
	copts.sourcePath = csource
	copts.format = cfmt
	copts.passwordMode = mode
	copts.oldItemCount = C.uint32_t(opts.Plan.OldItemCount)
	if opts.SourcePassword != nil {
		cpw := C.CString(*opts.SourcePassword)
		copts.sourcePassword = cpw
		defer cWipeFree(cpw, len(*opts.SourcePassword))
	}
	if opts.NewPassword != nil {
		cpw := C.CString(*opts.NewPassword)
		copts.newPassword = cpw
		defer cWipeFree(cpw, len(*opts.NewPassword))
	}
	if n := len(opts.Plan.Items); n > 0 {
		mem := C.calloc(C.size_t(n), C.size_t(C.sizeof_NZRebuildItem))
		defer C.free(mem)
		arr := unsafe.Slice((*C.NZRebuildItem)(mem), n)
		for i, it := range opts.Plan.Items {
			ci := C.CString(it.Path)
			defer C.free(unsafe.Pointer(ci))
			arr[i].sourceIndex = C.uint32_t(it.SourceIndex)
			arr[i].path = ci
		}
		copts.items = (*C.NZRebuildItem)(mem)
		copts.itemCount = C.uint32_t(n)
	}
	if n := len(opts.Props); n > 0 {
		mem := C.calloc(C.size_t(n), C.size_t(C.sizeof_NZProperty))
		defer C.free(mem)
		arr := unsafe.Slice((*C.NZProperty)(mem), n)
		for i, p := range opts.Props {
			cn := C.CString(p.Name)
			cv := C.CString(p.Value)
			defer C.free(unsafe.Pointer(cn))
			defer C.free(unsafe.Pointer(cv))
			arr[i].name = cn
			arr[i].value = cv
		}
		copts.properties = (*C.NZProperty)(mem)
		copts.propertyCount = C.uint32_t(n)
	}
	res := C.nz_rebuild_to_output(cname, copts, &rcbs, &cbs, &ocbs)
	return resultFromC(res), nil
}
