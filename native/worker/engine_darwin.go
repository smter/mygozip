//go:build darwin && cgo

package main

/*
#cgo CFLAGS: -I${SRCDIR}/../engine
#cgo LDFLAGS: -L${SRCDIR}/../../tmp/native-engine-worker/build/darwin-arm64/lib -lNanaZipEngine -lc++ -lpthread -ldl
#include <stdlib.h>
#include <string.h>
#include "NanaZipEngine.h"
#include "callbacks_darwin.h"
*/
import "C"

import (
	"fmt"
	"strings"
	"unsafe"

	"mygozip/internal/benchmark"
)

// cgoBackend is the macOS engine backend: the real NanaZip.Core module and
// the C ABI compiled from native/engine in this process. The host process
// stays CGO_ENABLED=0; only this worker child links cgo.
type cgoBackend struct{}

func newPlatformBackend() nativeBackend { return cgoBackend{} }

func (cgoBackend) init(moduleDir string) error {
	cdir := C.CString(moduleDir)
	defer C.free(unsafe.Pointer(cdir))
	var msg *C.char
	st := C.nz_initialize(cdir, &msg)
	if msg != nil {
		defer C.free(unsafe.Pointer(msg))
	}
	if st != C.NZStatusOK {
		text := ""
		if msg != nil {
			text = C.GoString(msg)
		}
		return fmt.Errorf("engine initialize failed (status %s): %s", statusFromC(st).Name(), text)
	}
	return nil
}

func (cgoBackend) abiVersion() uint32 { return uint32(C.NZ_ABI_VERSION) }

func statusFromC(st C.NZStatus) Status {
	switch st {
	case C.NZStatusOK:
		return StatusOK
	case C.NZStatusCancelled:
		return StatusCancelled
	case C.NZStatusNotAnArchive:
		return StatusNotAnArchive
	case C.NZStatusWrongPassword:
		return StatusWrongPassword
	case C.NZStatusUnsupported:
		return StatusUnsupported
	case C.NZStatusOutOfMemory:
		return StatusOutOfMemory
	case C.NZStatusIO:
		return StatusIO
	default:
		return StatusFailed
	}
}

func goStringOrEmpty(p *C.char) string {
	if p == nil {
		return ""
	}
	return C.GoString(p)
}

func (cgoBackend) capabilities() Capabilities {
	caps := &Capabilities{Formats: []formatInfo{}, Codecs: []codecInfo{}, Hashers: []hasherInfo{}}
	c := C.nz_capabilities()
	if c == nil {
		return *caps
	}
	if c.formatCount > 0 {
		items := unsafe.Slice(c.formats, int(c.formatCount))
		for i := range items {
			f := items[i]
			flags := uint32(f.flags)
			caps.Formats = append(caps.Formats, formatInfo{
				Name:          goStringOrEmpty(f.name),
				Extensions:    strings.Fields(goStringOrEmpty(f.extensions)),
				CanExtract:    flags&uint32(C.NZFormatFlagCanExtract) != 0,
				CanUpdate:     flags&uint32(C.NZFormatFlagCanUpdate) != 0,
				IsHashHandler: flags&uint32(C.NZFormatFlagIsHashHandler) != 0,
				External:      flags&uint32(C.NZFormatFlagExternal) != 0,
			})
		}
	}
	if c.codecCount > 0 {
		items := unsafe.Slice(c.codecs, int(c.codecCount))
		for i := range items {
			f := items[i]
			flags := uint32(f.flags)
			caps.Codecs = append(caps.Codecs, codecInfo{
				Name:       goStringOrEmpty(f.name),
				NumStreams: uint32(f.numStreams),
				CanEncode:  flags&uint32(C.NZCodecFlagCanEncode) != 0,
				CanDecode:  flags&uint32(C.NZCodecFlagCanDecode) != 0,
				IsFilter:   flags&uint32(C.NZCodecFlagIsFilter) != 0,
			})
		}
	}
	if c.hasherCount > 0 {
		items := unsafe.Slice(c.hashers, int(c.hasherCount))
		for i := range items {
			f := items[i]
			caps.Hashers = append(caps.Hashers, hasherInfo{
				Name:       goStringOrEmpty(f.name),
				DigestSize: uint32(f.digestSize),
			})
		}
	}
	return *caps
}

func fillCallbacks() C.NZCallbacks {
	var cbs C.NZCallbacks
	C.mygo_fill_callbacks(&cbs, nil)
	return cbs
}

func openArchive(path string, cbs *C.NZCallbacks) (*C.NZArchive, *OpenError) {
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	var st C.NZStatus
	var msg *C.char
	archive := C.nz_open(cpath, cbs, &st, &msg)
	text := ""
	if msg != nil {
		text = C.GoString(msg)
		C.free(unsafe.Pointer(msg))
	}
	if archive == nil {
		return nil, &OpenError{Status: statusFromC(st), Message: text}
	}
	return archive, nil
}

func (cgoBackend) inspect(path string, bridge Bridge) (*ArchiveInfo, error) {
	var info *ArchiveInfo
	var items []ArchiveItem
	err := cgoBackend{}.inspectStream(path, bridge, func(m *ArchiveInfo) error {
		info = m
		items = make([]ArchiveItem, 0, int(m.ItemCount))
		return nil
	}, func(it ArchiveItem) error {
		items = append(items, it)
		return nil
	})
	if err != nil {
		return nil, err
	}
	info.Items = items
	return info, nil
}

// inspectStream iterates entries through the existing nz_get_item ABI without
// materializing the whole listing. It backs protocol 1 paged inspection while
// leaving the legacy single-frame inspect response above unchanged.
func (cgoBackend) inspectStream(path string, bridge Bridge, meta func(*ArchiveInfo) error, item func(ArchiveItem) error) error {
	setActiveBridge(bridge)
	defer setActiveBridge(nil)
	cbs := fillCallbacks()
	archive, oerr := openArchive(path, &cbs)
	if oerr != nil {
		return oerr
	}
	defer C.nz_close(archive)

	var cinfo C.NZArchiveInfo
	C.nz_archive_info(archive, &cinfo)
	info := &ArchiveInfo{
		Format:       goStringOrEmpty(cinfo.format),
		Method:       goStringOrEmpty(cinfo.method),
		PhysicalSize: uint64(cinfo.physicalSize),
		HeadersSize:  uint64(cinfo.headersSize),
		BlockCount:   uint64(cinfo.blockCount),
		ItemCount:    uint32(cinfo.itemCount),
		IsSolid:      bool(cinfo.isSolid),
	}
	if err := meta(info); err != nil {
		return err
	}
	for i := 0; i < int(cinfo.itemCount); i++ {
		var ci C.NZItem
		if !bool(C.nz_get_item(archive, C.uint32_t(i), &ci)) {
			return &OpenError{Status: StatusFailed, Message: fmt.Sprintf("can't read item %d", i)}
		}
		symlink := ""
		if ci.symlinkTarget != nil {
			symlink = C.GoString(ci.symlinkTarget)
		}
		entry := ArchiveItem{
			Index:         uint32(i),
			Path:          goStringOrEmpty(ci.path),
			Method:        goStringOrEmpty(ci.method),
			SymlinkTarget: symlink,
			Size:          uint64(ci.size),
			PackedSize:    uint64(ci.packedSize),
			Modified:      float64(ci.modified),
			CRC:           uint32(ci.crc),
			PosixMode:     uint32(ci.posixMode),
			IsDirectory:   bool(ci.isDirectory),
			IsEncrypted:   bool(ci.isEncrypted),
			HasSize:       bool(ci.hasSize),
			HasPackedSize: bool(ci.hasPackedSize),
			HasModified:   bool(ci.hasModified),
			HasCRC:        bool(ci.hasCRC),
		}
		if err := item(entry); err != nil {
			return err
		}
	}
	return nil
}

func (cgoBackend) test(path string, bridge Bridge) (Result, error) {
	setActiveBridge(bridge)
	defer setActiveBridge(nil)
	cbs := fillCallbacks()
	archive, oerr := openArchive(path, &cbs)
	if oerr != nil {
		return Result{}, oerr
	}
	defer C.nz_close(archive)
	res := C.nz_extract(archive, nil, 0, nil, nil, C.uint32_t(C.NZExtractTest), &cbs)
	return resultFromC(res), nil
}

// Extract writes through the legacy path-based C ABI. It is a spike path for
// trusted samples in a fresh temporary directory; it is not the SafeFS output
// layer and must not be offered as the product extraction path.
func (cgoBackend) extract(path, destination string, bridge Bridge) (Result, error) {
	setActiveBridge(bridge)
	defer setActiveBridge(nil)
	cbs := fillCallbacks()
	archive, oerr := openArchive(path, &cbs)
	if oerr != nil {
		return Result{}, oerr
	}
	defer C.nz_close(archive)
	cdest := C.CString(destination)
	defer C.free(unsafe.Pointer(cdest))
	res := C.nz_extract(archive, nil, 0, cdest, nil, 0, &cbs)
	return resultFromC(res), nil
}

func (cgoBackend) extractApproved(path string, indices []uint32, bridge Bridge, output OutputBridge) (Result, error) {
	setActiveBridge(bridge)
	defer setActiveBridge(nil)
	setActiveOutput(output)
	defer setActiveOutput(nil)
	cbs := fillCallbacks()
	archive, oerr := openArchive(path, &cbs)
	if oerr != nil {
		return Result{}, oerr
	}
	defer C.nz_close(archive)

	var cindices []C.uint32_t
	if len(indices) > 0 {
		cindices = make([]C.uint32_t, len(indices))
		for i, index := range indices {
			cindices[i] = C.uint32_t(index)
		}
	}
	var idxPtr *C.uint32_t
	if len(cindices) > 0 {
		idxPtr = &cindices[0]
	}
	var ocbs C.NZOutputCallbacks
	C.mygo_fill_output_callbacks(&ocbs, nil)
	res := C.nz_extract_to_output(archive, idxPtr, C.uint32_t(len(cindices)), 0, &cbs, &ocbs)
	return resultFromC(res), nil
}

func (cgoBackend) create(opts CreateOptions, bridge Bridge) Result {
	setActiveBridge(bridge)
	defer setActiveBridge(nil)
	cbs := fillCallbacks()

	carchive := C.CString(opts.Archive)
	defer C.free(unsafe.Pointer(carchive))
	cformat := C.CString(opts.Format)
	defer C.free(unsafe.Pointer(cformat))

	var inputsPtr **C.char
	if len(opts.Inputs) > 0 {
		// C memory only: the array and its strings must not point back into Go
		// memory when the struct is passed to the engine.
		mem := C.calloc(C.size_t(len(opts.Inputs)), C.size_t(unsafe.Sizeof((*C.char)(nil))))
		defer C.free(mem)
		arr := unsafe.Slice((**C.char)(mem), len(opts.Inputs))
		for i, in := range opts.Inputs {
			ci := C.CString(in)
			arr[i] = ci
			defer C.free(unsafe.Pointer(ci))
		}
		inputsPtr = (**C.char)(mem)
	}

	var propsPtr *C.NZProperty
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
		propsPtr = (*C.NZProperty)(mem)
	}

	copts := (*C.NZCreateOptions)(C.calloc(1, C.sizeof_NZCreateOptions))
	defer C.free(unsafe.Pointer(copts))
	copts.format = cformat
	copts.properties = propsPtr
	copts.propertyCount = C.uint32_t(len(opts.Props))
	if opts.Password != nil {
		cpw := C.CString(*opts.Password)
		copts.password = cpw
		defer func() {
			if cpw != nil && len(*opts.Password) > 0 {
				C.memset(unsafe.Pointer(cpw), 0, C.size_t(len(*opts.Password)))
			}
			C.free(unsafe.Pointer(cpw))
		}()
	}

	res := C.nz_create(carchive, inputsPtr, C.uint32_t(len(opts.Inputs)), copts, &cbs)
	return resultFromC(res)
}

func (cgoBackend) createToStage(archiveName string, opts CreateOptions, bridge Bridge, output OutputBridge) (Result, error) {
	setActiveBridge(bridge)
	defer setActiveBridge(nil)
	setActiveOutput(output)
	defer setActiveOutput(nil)
	cbs := fillCallbacks()

	cname := C.CString(archiveName)
	defer C.free(unsafe.Pointer(cname))
	cformat := C.CString(opts.Format)
	defer C.free(unsafe.Pointer(cformat))

	var inputsPtr **C.char
	if len(opts.Inputs) > 0 {
		mem := C.calloc(C.size_t(len(opts.Inputs)), C.size_t(unsafe.Sizeof((*C.char)(nil))))
		defer C.free(mem)
		arr := unsafe.Slice((**C.char)(mem), len(opts.Inputs))
		for i, in := range opts.Inputs {
			ci := C.CString(in)
			arr[i] = ci
			defer C.free(unsafe.Pointer(ci))
		}
		inputsPtr = (**C.char)(mem)
	}

	var propsPtr *C.NZProperty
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
		propsPtr = (*C.NZProperty)(mem)
	}

	copts := (*C.NZCreateOptions)(C.calloc(1, C.sizeof_NZCreateOptions))
	defer C.free(unsafe.Pointer(copts))
	copts.format = cformat
	copts.properties = propsPtr
	copts.propertyCount = C.uint32_t(len(opts.Props))
	if opts.Password != nil {
		cpw := C.CString(*opts.Password)
		copts.password = cpw
		defer func() {
			if cpw != nil && len(*opts.Password) > 0 {
				C.memset(unsafe.Pointer(cpw), 0, C.size_t(len(*opts.Password)))
			}
			C.free(unsafe.Pointer(cpw))
		}()
	}

	var ocbs C.NZOutputCallbacks
	C.mygo_fill_output_callbacks(&ocbs, nil)
	res := C.nz_create_to_output(cname, cformat, inputsPtr, C.uint32_t(len(opts.Inputs)), copts, &cbs, &ocbs)
	return resultFromC(res), nil
}

func resultFromC(res C.NZResult) Result {
	return Result{
		Status:       statusFromC(res.status),
		FileCount:    uint64(res.fileCount),
		FolderCount:  uint64(res.folderCount),
		FailureCount: uint64(res.failureCount),
	}
}

// goNzBenchProgress and goNzBenchCancelled are the C callback shims of the
// benchmark bridge. benchmark_darwin.go fills NZBenchCallbacks with wrappers
// that call them on the worker request goroutine. Without an active bridge
// they fail closed: progress cancels and cancellation reports cancel.
//
//export goNzBenchProgress
func goNzBenchProgress(context unsafe.Pointer, phase C.uint32_t, sample C.uint32_t,
	done C.uint64_t, total C.uint64_t) C.int {
	b := loadBenchmarkBridge()
	if b == nil {
		return 0
	}
	p, ok := benchmark.PhaseFromNative(uint32(phase))
	if !ok {
		return 0
	}
	if b.Progress(p, uint32(sample), uint64(done), uint64(total)) {
		return 1
	}
	return 0
}

//export goNzBenchCancelled
func goNzBenchCancelled(context unsafe.Pointer) C.int {
	b := loadBenchmarkBridge()
	if b == nil {
		return 1
	}
	if b.Cancelled() {
		return 1
	}
	return 0
}
