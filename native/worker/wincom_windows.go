//go:build windows

package main

// winComBackend is the Windows adapter. It talks to the pinned NanaZip Core
// DLL through hand-written COM vtables (no cgo, no CLI, no third-party proxy).
// It implements the existing seven-method nativeBackend seam for read
// operations and the optional approvedExtractor/stagedCreator seams for safe
// staged output. The legacy path-based extract/create methods stay fail-closed.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// ---- backend state -------------------------------------------------------

type winCoreExports struct {
	numberOfFormats  uintptr
	handlerProperty2 uintptr
	createObject     uintptr
	numberOfMethods  uintptr
	methodProperty   uintptr
	getHashers       uintptr
}

type winFormat struct {
	index           uint32
	name            string
	extensions      []string
	update          bool
	flags           uint32
	classID         winGUID
	signatures      [][]byte
	signatureOffset uint32
}

type winComBackend struct {
	mu           sync.Mutex
	inited       bool
	writeEnabled bool
	moduleDir    string
	module       *winModule
	core         uintptr
	exports      winCoreExports
	formats      []winFormat
	caps         Capabilities
}

func (b *winComBackend) ready() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.inited {
		return &OpenError{Status: StatusFailed, Message: "Windows COM engine is not initialized"}
	}
	return nil
}

func (b *winComBackend) abiVersion() uint32 { return winComABIVersion }

func (b *winComBackend) capabilities() Capabilities {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.inited {
		return Capabilities{Formats: []formatInfo{}, Codecs: []codecInfo{}, Hashers: []hasherInfo{}}
	}
	return b.caps
}

func (b *winComBackend) init(moduleDir string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.inited {
		if winSamePath(b.moduleDir, moduleDir) {
			return nil
		}
		return fmt.Errorf("Windows COM engine already initialized from another resource directory")
	}
	mod, err := validateWindowsModule(moduleDir)
	if err != nil {
		return err
	}
	if err := winCoInitializeEx(); err != nil {
		return err
	}
	core, err := winLoadPrivateCore(mod)
	if err != nil {
		return err
	}
	exports, err := winResolveCoreExports(core)
	if err != nil {
		return err
	}
	formats, err := winEnumerateFormats(exports)
	if err != nil {
		return err
	}
	caps, err := winEnumerateCapabilities(exports, formats)
	if err != nil {
		return err
	}
	if err := mod.verifyLiveCapabilities(caps); err != nil {
		winFreeLibrary(core)
		return err
	}
	b.moduleDir = mod.dir
	b.module = mod
	b.core = core
	b.exports = exports
	b.formats = formats
	b.caps = caps
	b.writeEnabled = mod.writeEnabled
	b.inited = true
	return nil
}

// ---- module loading and export discovery ---------------------------------

func winLoadPrivateCore(mod *winModule) (uintptr, error) {
	coreName := ""
	for _, f := range mod.files {
		if f.role == "core" {
			coreName = f.name
		}
	}
	if coreName == "" {
		return 0, fmt.Errorf("Windows module has no core DLL")
	}
	corePath := filepath.Join(mod.dir, coreName)
	var h uintptr
	var loadErr error
	// Preferred: search only the Core DLL directory and System32. The current
	// directory, PATH and the user application directory are never searched.
	strict := winSetDefaultDllDirectories(loadLibrarySearchSystem32) == nil
	if strict {
		h, loadErr = winLoadLibraryEx(corePath, loadLibrarySearchDllLoadDir|loadLibrarySearchSystem32)
	}
	if h == 0 {
		// Fallback for loaders without LOAD_LIBRARY_SEARCH_*: SetDllDirectory
		// removes the current directory and the altered search path puts the
		// DLL directory first; loaded module paths are still verified below.
		if err := winSetDllDirectory(mod.dir); err != nil {
			return 0, fmt.Errorf("can't restrict DLL search path: %w", err)
		}
		h, loadErr = winLoadLibraryEx(corePath, loadWithAlteredSearchPath)
	}
	if h == 0 {
		return 0, fmt.Errorf("can't load %s: %w", coreName, loadErr)
	}
	if err := winVerifyLoadedModules(mod); err != nil {
		return 0, err
	}
	return h, nil
}

func winVerifyLoadedModules(mod *winModule) error {
	for _, f := range mod.files {
		hm := winModuleHandle(f.name)
		if hm == 0 {
			return fmt.Errorf("expected private module %s is not loaded", f.name)
		}
		got, err := winModuleFileName(hm)
		if err != nil {
			return fmt.Errorf("private module %s: %w", f.name, err)
		}
		want := filepath.Join(mod.dir, f.name)
		if !winSamePath(got, want) {
			return fmt.Errorf("private module %s was loaded from an unexpected path", f.name)
		}
	}
	// Extra modules must not be picked up implicitly. ZS codecs are a later
	// stage; loading them here would misrepresent Brotli/LZ4/LZ5/Lizard as
	// present in this read adapter.
	for _, name := range []string{"NanaZip.ZS.Codecs.dll", "K7User.dll"} {
		if winModuleHandle(name) != 0 {
			return fmt.Errorf("unexpected auxiliary module loaded: %s", name)
		}
	}
	return nil
}

func winResolveCoreExports(core uintptr) (winCoreExports, error) {
	var e winCoreExports
	items := []struct {
		name string
		dst  *uintptr
	}{
		{"GetNumberOfFormats", &e.numberOfFormats},
		{"GetHandlerProperty2", &e.handlerProperty2},
		{"CreateObject", &e.createObject},
		{"GetNumberOfMethods", &e.numberOfMethods},
		{"GetMethodProperty", &e.methodProperty},
		{"GetHashers", &e.getHashers},
	}
	for _, it := range items {
		p, err := winGetProcAddress(core, it.name)
		if err != nil {
			return e, fmt.Errorf("Core export %s: %w", it.name, err)
		}
		*it.dst = p
	}
	return e, nil
}

func winCallExport(fn uintptr, args ...uintptr) uint32 {
	r, _, _ := syscall.SyscallN(fn, args...)
	return uint32(r)
}

// winHandlerProp reads one handler property and clears the PROPVARIANT.
func winHandlerProp(fn uintptr, index uint32, propID uint32) (winProp, error) {
	var pv propVariant
	hr := winCallExport(fn, uintptr(index), uintptr(propID), uintptr(unsafe.Pointer(&pv)))
	runtime.KeepAlive(&pv)
	if hr != winSOK {
		winClearProp(&pv)
		return winProp{}, fmt.Errorf("GetHandlerProperty2(%d,%d): HRESULT 0x%08X", index, propID, hr)
	}
	v := winReadProp(&pv)
	winClearProp(&pv)
	return v, nil
}

func winMethodProp(fn uintptr, index uint32, propID uint32) (winProp, error) {
	var pv propVariant
	hr := winCallExport(fn, uintptr(index), uintptr(propID), uintptr(unsafe.Pointer(&pv)))
	runtime.KeepAlive(&pv)
	if hr != winSOK {
		winClearProp(&pv)
		return winProp{}, fmt.Errorf("GetMethodProperty(%d,%d): HRESULT 0x%08X", index, propID, hr)
	}
	v := winReadProp(&pv)
	winClearProp(&pv)
	return v, nil
}

// parseWinSignatures decodes the length-prefixed multi-signature blob used by
// NArchive::NHandlerPropID::kMultiSignature (ParseSignatures in LoadCodecs.cpp).
func parseWinSignatures(data []byte) [][]byte {
	var out [][]byte
	for len(data) > 0 {
		n := int(data[0])
		data = data[1:]
		if n == 0 || n > len(data) {
			return nil
		}
		out = append(out, append([]byte(nil), data[:n]...))
		data = data[n:]
	}
	return out
}

func winGUIDFromBytes(b []byte) (winGUID, bool) {
	if len(b) < 16 {
		return winGUID{}, false
	}
	return winGUID{
		Data1: uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24,
		Data2: uint16(b[4]) | uint16(b[5])<<8,
		Data3: uint16(b[6]) | uint16(b[7])<<8,
		Data4: [8]byte{b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15]},
	}, true
}

func winEnumerateFormats(exports winCoreExports) ([]winFormat, error) {
	var count uint32
	hr := winCallExport(exports.numberOfFormats, uintptr(unsafe.Pointer(&count)))
	runtime.KeepAlive(&count)
	if hr != winSOK {
		return nil, fmt.Errorf("GetNumberOfFormats: HRESULT 0x%08X", hr)
	}
	if count == 0 || count > 4096 {
		return nil, fmt.Errorf("GetNumberOfFormats returned implausible count %d", count)
	}
	formats := make([]winFormat, 0, count)
	for i := uint32(0); i < count; i++ {
		nameV, err := winHandlerProp(exports.handlerProperty2, i, winHandlerPropName)
		if err != nil {
			return nil, err
		}
		if nameV.vt != 8 || nameV.str == "" {
			return nil, fmt.Errorf("format %d has no name", i)
		}
		classV, err := winHandlerProp(exports.handlerProperty2, i, winHandlerPropClass)
		if err != nil {
			return nil, err
		}
		classID, ok := winGUIDFromBytes(classV.raw)
		if !ok {
			return nil, fmt.Errorf("format %s has no class id", nameV.str)
		}
		extV, err := winHandlerProp(exports.handlerProperty2, i, winHandlerPropExt)
		if err != nil {
			return nil, err
		}
		addV, err := winHandlerProp(exports.handlerProperty2, i, winHandlerPropAddExt)
		if err != nil {
			return nil, err
		}
		updateV, err := winHandlerProp(exports.handlerProperty2, i, winHandlerPropUpdate)
		if err != nil {
			return nil, err
		}
		flagsV, err := winHandlerProp(exports.handlerProperty2, i, winHandlerPropFlags)
		if err != nil {
			return nil, err
		}
		sigV, err := winHandlerProp(exports.handlerProperty2, i, winHandlerPropSig)
		if err != nil {
			return nil, err
		}
		multiV, err := winHandlerProp(exports.handlerProperty2, i, winHandlerPropMultiSig)
		if err != nil {
			return nil, err
		}
		offV, err := winHandlerProp(exports.handlerProperty2, i, winHandlerPropSigOff)
		if err != nil {
			return nil, err
		}
		f := winFormat{index: i, name: nameV.str, update: updateV.vt == 11 && updateV.b, flags: uint32(flagsV.u64), classID: classID}
		if extV.vt == 8 {
			f.extensions = append(f.extensions, strings.Fields(extV.str)...)
		}
		if addV.vt == 8 {
			f.extensions = append(f.extensions, strings.Fields(addV.str)...)
		}
		if len(sigV.raw) > 0 {
			f.signatures = append(f.signatures, append([]byte(nil), sigV.raw...))
		} else if len(multiV.raw) > 0 {
			f.signatures = parseWinSignatures(multiV.raw)
		}
		f.signatureOffset = uint32(offV.u64)
		formats = append(formats, f)
	}
	return formats, nil
}

func winEnumerateCapabilities(exports winCoreExports, formats []winFormat) (Capabilities, error) {
	caps := Capabilities{
		Formats: make([]formatInfo, 0, len(formats)),
		Codecs:  []codecInfo{},
		Hashers: []hasherInfo{},
	}
	for _, f := range formats {
		// Every handler registered by the pinned Core is created through its
		// CreateObject export and implements the in-archive interface. This is
		// the same rule the macOS C ABI uses for external handlers.
		caps.Formats = append(caps.Formats, formatInfo{
			Name:          f.name,
			Extensions:    append([]string(nil), f.extensions...),
			CanExtract:    true,
			CanUpdate:     f.update,
			IsHashHandler: f.flags&winArcFlagHashHandler != 0,
			External:      false,
		})
	}
	var methodCount uint32
	hr := winCallExport(exports.numberOfMethods, uintptr(unsafe.Pointer(&methodCount)))
	runtime.KeepAlive(&methodCount)
	if hr != winSOK {
		return caps, fmt.Errorf("GetNumberOfMethods: HRESULT 0x%08X", hr)
	}
	if methodCount > 4096 {
		return caps, fmt.Errorf("GetNumberOfMethods returned implausible count %d", methodCount)
	}
	for i := uint32(0); i < methodCount; i++ {
		nameV, err := winMethodProp(exports.methodProperty, i, winMethodPropName)
		if err != nil {
			return caps, err
		}
		streamsV, err := winMethodProp(exports.methodProperty, i, winMethodPropPackStreams)
		if err != nil {
			return caps, err
		}
		decV, err := winMethodProp(exports.methodProperty, i, winMethodPropDecAssigned)
		if err != nil {
			return caps, err
		}
		encV, err := winMethodProp(exports.methodProperty, i, winMethodPropEncAssigned)
		if err != nil {
			return caps, err
		}
		filterV, err := winMethodProp(exports.methodProperty, i, winMethodPropIsFilter)
		if err != nil {
			return caps, err
		}
		streams := uint32(1)
		if u, ok := winUint64Prop(streamsV); ok {
			streams = uint32(u)
		}
		caps.Codecs = append(caps.Codecs, codecInfo{
			Name:       nameV.str,
			NumStreams: streams,
			CanEncode:  encV.vt == 11 && encV.b,
			CanDecode:  decV.vt == 11 && decV.b,
			IsFilter:   filterV.vt == 11 && filterV.b,
		})
	}
	var hashers uintptr
	hr = winCallExport(exports.getHashers, uintptr(unsafe.Pointer(&hashers)))
	runtime.KeepAlive(&hashers)
	if hr != winSOK || hashers == 0 {
		return caps, fmt.Errorf("GetHashers: HRESULT 0x%08X", hr)
	}
	defer winComRelease(hashers)
	hasherCount := winCallMethod(hashers, vtblHashersGetNumHashers)
	if hasherCount > 4096 {
		return caps, fmt.Errorf("GetNumHashers returned implausible count %d", hasherCount)
	}
	for i := uint32(0); i < hasherCount; i++ {
		nameV, err := winHasherProp(hashers, i, winMethodPropName)
		if err != nil {
			return caps, err
		}
		digestV, err := winHasherProp(hashers, i, winMethodPropDigestSize)
		if err != nil {
			return caps, err
		}
		size := uint32(0)
		if u, ok := winUint64Prop(digestV); ok {
			size = uint32(u)
		}
		caps.Hashers = append(caps.Hashers, hasherInfo{Name: nameV.str, DigestSize: size})
	}
	return caps, nil
}

func winHasherProp(hashers uintptr, index uint32, propID uint32) (winProp, error) {
	var pv propVariant
	hr := winCallMethod(hashers, vtblHashersGetHasherProp, uintptr(index), uintptr(propID), uintptr(unsafe.Pointer(&pv)))
	runtime.KeepAlive(&pv)
	if hr != winSOK {
		winClearProp(&pv)
		return winProp{}, fmt.Errorf("GetHasherProp(%d,%d): HRESULT 0x%08X", index, propID, hr)
	}
	v := winReadProp(&pv)
	winClearProp(&pv)
	return v, nil
}

// ---- archive properties --------------------------------------------------

func winArchiveProp(archive uintptr, propID uint32) (winProp, bool) {
	var pv propVariant
	hr := winCallMethod(archive, vtblInArchiveGetArcProperty, uintptr(propID), uintptr(unsafe.Pointer(&pv)))
	runtime.KeepAlive(&pv)
	if hr != winSOK {
		winClearProp(&pv)
		return winProp{}, false
	}
	v := winReadProp(&pv)
	winClearProp(&pv)
	return v, true
}

func winItemProp(archive uintptr, index uint32, propID uint32) (winProp, bool) {
	var pv propVariant
	hr := winCallMethod(archive, vtblInArchiveGetProperty, uintptr(index), uintptr(propID), uintptr(unsafe.Pointer(&pv)))
	runtime.KeepAlive(&pv)
	if hr != winSOK {
		winClearProp(&pv)
		return winProp{}, false
	}
	v := winReadProp(&pv)
	winClearProp(&pv)
	return v, true
}

func winArchiveItemCount(archive uintptr) (uint32, error) {
	var n uint32
	hr := winCallMethod(archive, vtblInArchiveGetNumItems, uintptr(unsafe.Pointer(&n)))
	runtime.KeepAlive(&n)
	if hr != winSOK {
		return 0, fmt.Errorf("GetNumberOfItems: HRESULT 0x%08X", hr)
	}
	return n, nil
}

// winNormalizeArchivePath converts the Windows handler separator to the
// archive-relative forward-slash form the shared model and protocol use.
// 7-Zip replaces literal backslashes in stored names before returning the OS
// path, so this maps separators only.
func winNormalizeArchivePath(s string) string {
	return strings.ReplaceAll(s, "\\", "/")
}

func winReadItem(archive uintptr, index uint32) (ArchiveItem, error) {
	item := ArchiveItem{Index: index}
	pathV, ok := winItemProp(archive, index, winKpidPath)
	if !ok {
		return item, fmt.Errorf("can't read path of item %d", index)
	}
	if pathV.vt == 8 {
		item.Path = winNormalizeArchivePath(pathV.str)
	}
	if item.Path == "" {
		if nameV, ok := winItemProp(archive, index, winKpidName); ok && nameV.vt == 8 {
			item.Path = winNormalizeArchivePath(nameV.str)
		}
	}
	if v, ok := winItemProp(archive, index, winKpidIsDir); ok {
		item.IsDirectory = winBoolProp(v)
	}
	if v, ok := winItemProp(archive, index, winKpidEncrypted); ok {
		item.IsEncrypted = winBoolProp(v)
	}
	if v, ok := winItemProp(archive, index, winKpidSize); ok {
		if u, defined := winUint64Prop(v); defined {
			item.Size = u
			item.HasSize = true
		}
	}
	if v, ok := winItemProp(archive, index, winKpidPackSize); ok {
		if u, defined := winUint64Prop(v); defined {
			item.PackedSize = u
			item.HasPackedSize = true
		}
	}
	if v, ok := winItemProp(archive, index, winKpidMTime); ok && v.vt == 64 {
		item.Modified = float64(v.filetime)/1e7 - 11644473600.0
		item.HasModified = true
	}
	if v, ok := winItemProp(archive, index, winKpidCRC); ok && v.vt == 19 {
		item.CRC = uint32(v.u64)
		item.HasCRC = true
	}
	if v, ok := winItemProp(archive, index, winKpidPosixAttrib); ok && v.vt == 19 {
		item.PosixMode = uint32(v.u64)
	}
	if v, ok := winItemProp(archive, index, winKpidMethod); ok && v.vt == 8 {
		item.Method = v.str
	}
	if v, ok := winItemProp(archive, index, winKpidSymLink); ok && v.vt == 8 {
		item.SymlinkTarget = winNormalizeArchivePath(v.str)
	}
	return item, nil
}

func (b *winComBackend) readArchiveInfo(sess *winOpenSession) (*ArchiveInfo, error) {
	info, err := b.readArchiveMeta(sess)
	if err != nil {
		return nil, err
	}
	info.Items = make([]ArchiveItem, 0, info.ItemCount)
	for i := uint32(0); i < info.ItemCount; i++ {
		entry, rerr := winReadItem(sess.archive, i)
		if rerr != nil {
			return nil, &OpenError{Status: StatusFailed, Message: rerr.Error()}
		}
		info.Items = append(info.Items, entry)
	}
	return info, nil
}

func (b *winComBackend) readArchiveMeta(sess *winOpenSession) (*ArchiveInfo, error) {
	archive := sess.archive
	info := &ArchiveInfo{
		Format:       sess.format.name,
		PhysicalSize: uint64(sess.fileSize),
		Items:        []ArchiveItem{},
	}
	if v, ok := winArchiveProp(archive, winKpidMethod); ok && v.vt == 8 {
		info.Method = v.str
	}
	n, err := winArchiveItemCount(archive)
	if err != nil {
		return nil, &OpenError{Status: StatusFailed, Message: err.Error()}
	}
	info.ItemCount = n
	if v, ok := winArchiveProp(archive, winKpidPhySize); ok {
		if u, defined := winUint64Prop(v); defined {
			info.PhysicalSize = u
		}
	}
	if v, ok := winArchiveProp(archive, winKpidHeadersSize); ok {
		if u, defined := winUint64Prop(v); defined {
			info.HeadersSize = u
		}
	}
	if v, ok := winArchiveProp(archive, winKpidNumBlocks); ok {
		if u, defined := winUint64Prop(v); defined {
			info.BlockCount = u
		}
	}
	if v, ok := winArchiveProp(archive, winKpidSolid); ok && v.vt == 11 {
		info.IsSolid = v.b
	}
	return info, nil
}

// ---- handler selection and open -----------------------------------------

func (b *winComBackend) formatsByExtension(ext string) []*winFormat {
	if ext == "" {
		return nil
	}
	var out []*winFormat
	for i := range b.formats {
		f := &b.formats[i]
		for _, e := range f.extensions {
			if strings.EqualFold(e, ext) {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

func (b *winComBackend) formatsBySignature(head []byte) []*winFormat {
	if len(head) == 0 {
		return nil
	}
	var out []*winFormat
	for i := range b.formats {
		f := &b.formats[i]
		if f.signatureOffset != 0 || len(f.signatures) == 0 {
			continue
		}
		for _, sig := range f.signatures {
			if len(sig) > 0 && len(sig) <= len(head) && bytes.Equal(head[:len(sig)], sig) {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

func winReadHead(f *os.File, max int) []byte {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil
	}
	buf := make([]byte, max)
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil
	}
	return buf[:n]
}

func winFatalOpenError(err error) bool {
	var oe *OpenError
	if !errors.As(err, &oe) {
		return false
	}
	switch oe.Status {
	case StatusWrongPassword, StatusCancelled, StatusOutOfMemory, StatusIO, StatusUnsupported:
		return true
	}
	return false
}

func (b *winComBackend) openBest(path string, bridge Bridge) (*winOpenSession, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, &OpenError{Status: StatusIO, Message: "can't open archive: " + err.Error()}
	}
	if fi.IsDir() {
		return nil, &OpenError{Status: StatusNotAnArchive, Message: "This is a folder, not an archive"}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, &OpenError{Status: StatusIO, Message: "can't open archive: " + err.Error()}
	}
	tried := make(map[*winFormat]bool)
	var lastErr error
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))
	try := func(format *winFormat) (*winOpenSession, bool) {
		sess, oerr := b.tryOpen(format, f, fi.Size(), bridge)
		if oerr == nil {
			return sess, true
		}
		lastErr = oerr
		return nil, winFatalOpenError(oerr)
	}
	for _, format := range b.formatsByExtension(ext) {
		if tried[format] {
			continue
		}
		tried[format] = true
		if sess, stop := try(format); sess != nil || stop {
			if sess != nil {
				return sess, nil
			}
			f.Close()
			return nil, lastErr
		}
	}
	// Extension did not open the file; fall back to single-signature detection
	// so a renamed archive still opens, without trying arbitrary handlers.
	if head := winReadHead(f, 1<<20); len(head) > 0 {
		for _, format := range b.formatsBySignature(head) {
			if tried[format] {
				continue
			}
			tried[format] = true
			if sess, stop := try(format); sess != nil || stop {
				if sess != nil {
					return sess, nil
				}
				f.Close()
				return nil, lastErr
			}
		}
	}
	f.Close()
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, &OpenError{Status: StatusNotAnArchive, Message: "NanaZip can't open this file as an archive"}
}

// tryOpen creates a handler for format, opens the archive with a private
// in-memory stream and callback objects, and returns a session. On failure it
// releases everything it created; the caller owns f.
func (b *winComBackend) tryOpen(format *winFormat, f *os.File, size int64, bridge Bridge) (*winOpenSession, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, &OpenError{Status: StatusIO, Message: "can't rewind archive"}
	}
	cache := &winPasswordCache{bridge: bridge}
	stream := winNewStreamObj(f, size)
	openCb := winNewOpenObj(bridge, cache)
	var archive uintptr
	cls := format.classID
	iid := winIIDIInArchive
	hr := winCallExport(b.exports.createObject, uintptr(unsafe.Pointer(&cls)), uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&archive)))
	runtime.KeepAlive(&cls)
	runtime.KeepAlive(&iid)
	runtime.KeepAlive(&archive)
	if hr != winSOK || archive == 0 {
		winComRelease(openCb)
		winComRelease(stream)
		return nil, &OpenError{Status: StatusNotAnArchive, Message: "can't create handler for " + format.name}
	}
	maxCheck := uint64(1 << 62)
	ohr := uint32(winCallMethod(archive, vtblInArchiveOpen, stream, uintptr(unsafe.Pointer(&maxCheck)), openCb))
	runtime.KeepAlive(&maxCheck)
	if ohr != winSOK {
		winCallMethod(archive, vtblInArchiveClose)
		winComRelease(archive)
		winComRelease(openCb)
		winComRelease(stream)
		asked := cache.wasAsked()
		switch ohr {
		case winSFalse:
			if asked {
				return nil, &OpenError{Status: StatusWrongPassword, Message: "Can't open the encrypted archive. Wrong password?"}
			}
			return nil, &OpenError{Status: StatusNotAnArchive, Message: "NanaZip can't open this file as an archive"}
		case winEAbort:
			return nil, &OpenError{Status: StatusCancelled, Message: "Cancelled"}
		case winENotImpl:
			return nil, &OpenError{Status: StatusUnsupported, Message: "NanaZip doesn't support this archive format"}
		case winEOutOfMemory:
			return nil, &OpenError{Status: StatusOutOfMemory, Message: "Out of memory"}
		default:
			return nil, &OpenError{Status: StatusFailed, Message: fmt.Sprintf("can't open archive (HRESULT 0x%08X)", ohr)}
		}
	}
	return &winOpenSession{backend: b, format: format, archive: archive, stream: stream, openCb: openCb, cache: cache, fileSize: size, file: f}, nil
}

// ---- public nativeBackend methods ---------------------------------------

func (b *winComBackend) inspect(path string, bridge Bridge) (*ArchiveInfo, error) {
	var info *ArchiveInfo
	var items []ArchiveItem
	err := b.inspectStream(path, bridge, func(m *ArchiveInfo) error {
		info = m
		items = make([]ArchiveItem, 0, m.ItemCount)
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

// inspectStream iterates entries through winReadItem without materializing the
// whole listing. It backs protocol 1 paged inspection on the Windows COM read
// backend while the legacy inspect response above stays unchanged.
func (b *winComBackend) inspectStream(path string, bridge Bridge, meta func(*ArchiveInfo) error, item func(ArchiveItem) error) error {
	if err := b.ready(); err != nil {
		return err
	}
	sess, err := b.openBest(path, bridge)
	if err != nil {
		return err
	}
	defer sess.close()
	info, err := b.readArchiveMeta(sess)
	if err != nil {
		return err
	}
	if err := meta(info); err != nil {
		return err
	}
	for i := uint32(0); i < info.ItemCount; i++ {
		entry, rerr := winReadItem(sess.archive, i)
		if rerr != nil {
			return &OpenError{Status: StatusFailed, Message: rerr.Error()}
		}
		if err := item(entry); err != nil {
			return err
		}
	}
	return nil
}

func winReadItemNames(archive uintptr) ([]string, []bool, error) {
	n, err := winArchiveItemCount(archive)
	if err != nil {
		return nil, nil, err
	}
	paths := make([]string, n)
	isDirs := make([]bool, n)
	for i := uint32(0); i < n; i++ {
		if v, ok := winItemProp(archive, i, winKpidPath); ok && v.vt == 8 {
			paths[i] = winNormalizeArchivePath(v.str)
		}
		if v, ok := winItemProp(archive, i, winKpidIsDir); ok {
			isDirs[i] = winBoolProp(v)
		}
	}
	return paths, isDirs, nil
}

func winStatusFromHRESULT(hr uint32) Status {
	switch hr {
	case winSOK:
		return StatusOK
	case winEAbort:
		return StatusCancelled
	case winSFalse:
		return StatusNotAnArchive
	case winEOutOfMemory:
		return StatusOutOfMemory
	case winENotImpl:
		return StatusUnsupported
	default:
		return StatusFailed
	}
}

func (b *winComBackend) test(path string, bridge Bridge) (Result, error) {
	if err := b.ready(); err != nil {
		return Result{}, err
	}
	sess, err := b.openBest(path, bridge)
	if err != nil {
		return Result{}, err
	}
	defer sess.close()
	paths, isDirs, err := winReadItemNames(sess.archive)
	if err != nil {
		return Result{}, &OpenError{Status: StatusFailed, Message: err.Error()}
	}
	extractCb, state := winNewExtractObj(bridge, sess.cache, paths, isDirs)
	defer winComRelease(extractCb)
	hr := winCallMethod(sess.archive, vtblInArchiveExtract, 0, 0xFFFFFFFF, 1, extractCb)
	// Flush a final progress point so the host can observe completion; a
	// cancelled session simply returns false here and the status below is
	// derived from the Extract HRESULT.
	winExtractReport(state, true)
	res := state.snapshot()
	switch {
	case hr == winEAbort:
		res.Status = StatusCancelled
	case hr != winSOK:
		status := winStatusFromHRESULT(hr)
		if status == StatusNotAnArchive {
			status = StatusFailed
		}
		res.Status = status
	case res.FailureCount > 0:
		res.Status = StatusFailed
	default:
		res.Status = StatusOK
	}
	return res, nil
}

// extract and create are intentionally fail-closed for this read-only unit.
// No output stream or output path is accepted, so the adapter can never write.
func (b *winComBackend) extract(path, destination string, bridge Bridge) (Result, error) {
	return Result{}, &OpenError{Status: StatusUnsupported, Message: "Windows read adapter: extraction is not implemented (read-only backend, no output stream)"}
}

func (b *winComBackend) create(opts CreateOptions, bridge Bridge) Result {
	return Result{Status: StatusUnsupported}
}

// ---- COM object registry, vtables and callbacks --------------------------

type winObjKind uint8

const (
	winKindStream winObjKind = iota + 1
	winKindOpen
	winKindExtract
	winKindApprovedExtract
	winKindExtractOut
	winKindCreateOut
	winKindUpdate
)

type winStreamState struct {
	mu             sync.Mutex
	file           *os.File
	size           int64
	closeOnRelease bool
}

type winOpenState struct {
	mu        sync.Mutex
	bridge    Bridge
	password  *winPasswordCache
	total     uint64
	cancelled bool
}

type winExtractState struct {
	mu            sync.Mutex
	bridge        Bridge
	password      *winPasswordCache
	paths         []string
	isDirs        []bool
	total         uint64
	completed     uint64
	currentPath   string
	currentIsDir  bool
	currentWanted bool
	cancelled     bool
	reported      bool
	lastReport    time.Time
	fileCount     uint64
	folderCount   uint64
	failureCount  uint64
}

type winComObject struct {
	kind        winObjKind
	refs        int32
	primary     uintptr
	headers     []uintptr
	stream      *winStreamState
	open        *winOpenState
	extract     *winExtractState
	approved    *winApprovedExtractState
	streamIndex uint32
	createOut   *winUpdateState
	update      *winUpdateState
}

var (
	winObjMu               sync.Mutex
	winObjects             = map[uintptr]*winComObject{}
	winBridgeMu            sync.Mutex
	winVtablesOK           bool
	winStreamVtbl          uintptr
	winOpenVtbl            uintptr
	winExtractVtbl         uintptr
	winCryptoVtbl          uintptr
	winApprovedExtractVtbl uintptr
	winExtractOutVtbl      uintptr
	winCreateOutVtbl       uintptr
	winUpdateVtbl          uintptr
	winCrypto2Vtbl         uintptr
)

type winPasswordCache struct {
	mu      sync.Mutex
	bridge  Bridge
	asked   bool
	defined bool
	value   string
}

func (c *winPasswordCache) get() (string, bool) {
	c.mu.Lock()
	c.asked = true
	if c.defined {
		v := c.value
		c.mu.Unlock()
		return v, true
	}
	v, ok := winBridgePassword(c.bridge)
	if !ok {
		c.mu.Unlock()
		return "", false
	}
	c.defined = true
	c.value = v
	c.mu.Unlock()
	return v, true
}

func (c *winPasswordCache) wasAsked() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.asked
}

func winBridgePassword(b Bridge) (string, bool) {
	if b == nil {
		return "", false
	}
	winBridgeMu.Lock()
	defer winBridgeMu.Unlock()
	return b.Password()
}

func winBridgeProgress(b Bridge, completed, total uint64, path string) bool {
	if b == nil {
		return true
	}
	winBridgeMu.Lock()
	defer winBridgeMu.Unlock()
	return b.Progress(completed, total, path)
}

func winBridgeFailure(b Bridge, path, message string) {
	if b == nil {
		return
	}
	winBridgeMu.Lock()
	defer winBridgeMu.Unlock()
	b.Failure(path, message)
}

func winInitVtables() {
	if winVtablesOK {
		return
	}
	winStreamVtbl = winMakeVtable(cbStreamQI, cbCommonAddRef, cbCommonRelease, cbStreamRead, cbStreamSeek)
	winOpenVtbl = winMakeVtable(cbOpenQI, cbCommonAddRef, cbCommonRelease, cbOpenSetTotal, cbOpenSetCompleted)
	winExtractVtbl = winMakeVtable(cbExtractQI, cbCommonAddRef, cbCommonRelease, cbExtractSetTotal, cbExtractSetCompleted, cbExtractGetStream, cbExtractPrepareOperation, cbExtractSetOperationResult)
	// ICryptoGetTextPassword has its own vtable: slot 3 is CryptoGetTextPassword,
	// not SetTotal. Returning the primary pointer for this IID would call the
	// wrong method through a vtable that is not layout-compatible.
	winCryptoVtbl = winMakeVtable(cbCryptoQI, cbCommonAddRef, cbCommonRelease, cbCryptoGetPassword)
	winApprovedExtractVtbl = winMakeVtable(cbExtractQI, cbCommonAddRef, cbCommonRelease, cbApprovedSetTotal, cbApprovedSetCompleted, cbApprovedGetStream, cbApprovedPrepareOperation, cbApprovedSetOperationResult)
	winExtractOutVtbl = winMakeVtable(cbStreamQI, cbCommonAddRef, cbCommonRelease, cbExtractOutWrite)
	winCreateOutVtbl = winMakeVtable(cbStreamQI, cbCommonAddRef, cbCommonRelease, cbCreateOutWrite, cbCreateOutSeek, cbCreateOutSetSize)
	winUpdateVtbl = winMakeVtable(cbStreamQI, cbCommonAddRef, cbCommonRelease, cbUpdateSetTotal, cbUpdateSetCompleted, cbUpdateGetUpdateItemInfo, cbUpdateGetProperty, cbUpdateGetStream, cbUpdateSetOperationResult)
	winCrypto2Vtbl = winMakeVtable(cbCryptoQI, cbCommonAddRef, cbCommonRelease, cbCryptoGetPassword2)
	winVtablesOK = true
}

func winRegisterObject(p uintptr, obj *winComObject) {
	winObjMu.Lock()
	winObjects[p] = obj
	winObjMu.Unlock()
}

func winNewObject(kind winObjKind, vtblPrimary, vtblCrypto uintptr) (uintptr, *winComObject) {
	winInitVtables()
	p := winHeapAlloc(unsafe.Sizeof(uintptr(0)))
	*(*uintptr)(winPtr(p)) = vtblPrimary
	obj := &winComObject{kind: kind, refs: 1, primary: p, headers: []uintptr{p}}
	winRegisterObject(p, obj)
	if vtblCrypto != 0 {
		// Separate interface pointer with its own vtable, sharing one refcount.
		// QI returns it for IID_ICryptoGetTextPassword; Releasing either pointer
		// drops the shared count and frees both native headers together.
		c := winHeapAlloc(unsafe.Sizeof(uintptr(0)))
		*(*uintptr)(winPtr(c)) = vtblCrypto
		obj.headers = append(obj.headers, c)
		winRegisterObject(c, obj)
	}
	return p, obj
}

func winNewStreamObj(f *os.File, size int64) uintptr {
	// Initialize before evaluating the vtable global: winNewObject would do it
	// too late for a zero-valued argument passed by value.
	winInitVtables()
	p, obj := winNewObject(winKindStream, winStreamVtbl, 0)
	obj.stream = &winStreamState{file: f, size: size}
	return p
}

// winNewOwnedStreamObj is the update-callback source stream: releasing the
// last COM reference closes the source file. Archive-open streams stay owned
// by winOpenSession and never set closeOnRelease.
func winNewOwnedStreamObj(f *os.File, size int64) uintptr {
	winInitVtables()
	p, obj := winNewObject(winKindStream, winStreamVtbl, 0)
	obj.stream = &winStreamState{file: f, size: size, closeOnRelease: true}
	return p
}

func winNewOpenObj(bridge Bridge, cache *winPasswordCache) uintptr {
	winInitVtables()
	p, obj := winNewObject(winKindOpen, winOpenVtbl, winCryptoVtbl)
	obj.open = &winOpenState{bridge: bridge, password: cache}
	return p
}

func winNewExtractObj(bridge Bridge, cache *winPasswordCache, paths []string, isDirs []bool) (uintptr, *winExtractState) {
	winInitVtables()
	p, obj := winNewObject(winKindExtract, winExtractVtbl, winCryptoVtbl)
	state := &winExtractState{bridge: bridge, password: cache, paths: paths, isDirs: isDirs}
	obj.extract = state
	return p, state
}

func winObjLookup(p uintptr) *winComObject {
	winObjMu.Lock()
	obj := winObjects[p]
	winObjMu.Unlock()
	return obj
}

func winIIDTarget(obj *winComObject, g winGUID) (uintptr, bool) {
	if obj == nil {
		return 0, false
	}
	if g == winIIDUnknown {
		return obj.primary, true
	}
	switch obj.kind {
	case winKindStream:
		if g == winIIDIInStream || g == winIIDISequentialInStream {
			return obj.primary, true
		}
	case winKindOpen:
		if g == winIIDIArchiveOpenCallback {
			return obj.primary, true
		}
		if g == winIIDICryptoGetTextPassword && len(obj.headers) > 1 {
			return obj.headers[1], true
		}
	case winKindExtract:
		if g == winIIDIArchiveExtractCallback || g == winIIDIProgress {
			return obj.primary, true
		}
		if g == winIIDICryptoGetTextPassword && len(obj.headers) > 1 {
			return obj.headers[1], true
		}
	case winKindApprovedExtract:
		if g == winIIDIArchiveExtractCallback || g == winIIDIProgress {
			return obj.primary, true
		}
		if g == winIIDICryptoGetTextPassword && len(obj.headers) > 1 {
			return obj.headers[1], true
		}
	case winKindExtractOut:
		if g == winIIDISequentialOutStream {
			return obj.primary, true
		}
	case winKindCreateOut:
		if g == winIIDISequentialOutStream || g == winIIDIOutStream {
			return obj.primary, true
		}
	case winKindUpdate:
		if g == winIIDIArchiveUpdateCallback || g == winIIDIProgress {
			return obj.primary, true
		}
		if g == winIIDICryptoGetTextPassword && len(obj.headers) > 1 {
			return obj.headers[1], true
		}
		if g == winIIDICryptoGetTextPassword2 && len(obj.headers) > 2 {
			return obj.headers[2], true
		}
	}
	return 0, false
}

func winQueryInterface(this, riid, ppv uintptr) uintptr {
	if ppv != 0 {
		*(*uintptr)(winPtr(ppv)) = 0
	}
	if riid == 0 || ppv == 0 {
		return winEInvalidArg
	}
	g := *(*winGUID)(winPtr(riid))
	winObjMu.Lock()
	obj := winObjects[this]
	target, ok := winIIDTarget(obj, g)
	if !ok {
		winObjMu.Unlock()
		return winENoInterface
	}
	obj.refs++
	*(*uintptr)(winPtr(ppv)) = target
	winObjMu.Unlock()
	return winSOK
}

func commonAddRef(this uintptr) uintptr {
	winObjMu.Lock()
	defer winObjMu.Unlock()
	obj := winObjects[this]
	if obj == nil {
		return 0
	}
	obj.refs++
	return uintptr(obj.refs)
}

func commonRelease(this uintptr) uintptr {
	winObjMu.Lock()
	obj := winObjects[this]
	if obj == nil {
		winObjMu.Unlock()
		return 0
	}
	obj.refs--
	if obj.refs > 0 {
		r := obj.refs
		winObjMu.Unlock()
		return uintptr(r)
	}
	headers := append([]uintptr(nil), obj.headers...)
	for _, h := range headers {
		delete(winObjects, h)
	}
	stream := obj.stream
	winObjMu.Unlock()
	for _, h := range headers {
		winHeapFree(h)
	}
	if stream != nil && stream.closeOnRelease {
		stream.mu.Lock()
		f := stream.file
		stream.file = nil
		stream.mu.Unlock()
		if f != nil {
			_ = f.Close()
		}
	}
	return 0
}

func winLiveComObjects() int {
	winObjMu.Lock()
	defer winObjMu.Unlock()
	return len(winObjects)
}

func streamQI(this, riid, ppv uintptr) uintptr  { return winQueryInterface(this, riid, ppv) }
func openQI(this, riid, ppv uintptr) uintptr    { return winQueryInterface(this, riid, ppv) }
func extractQI(this, riid, ppv uintptr) uintptr { return winQueryInterface(this, riid, ppv) }

func winReadPtrU64(p uintptr) uint64 {
	if p == 0 {
		return 0
	}
	return *(*uint64)(winPtr(p))
}

func streamRead(this, data, size, processed uintptr) uintptr {
	if processed != 0 {
		*(*uint32)(winPtr(processed)) = 0
	}
	obj := winObjLookup(this)
	if obj == nil || obj.stream == nil {
		return winEFail
	}
	n := uint32(size)
	if data == 0 || n == 0 {
		return winSOK
	}
	buf := unsafe.Slice((*byte)(winPtr(data)), int(n))
	st := obj.stream
	st.mu.Lock()
	nr, err := st.file.Read(buf)
	st.mu.Unlock()
	if nr > 0 && processed != 0 {
		*(*uint32)(winPtr(processed)) = uint32(nr)
	}
	if err != nil && err != io.EOF {
		return winEFail
	}
	return winSOK
}

func streamSeek(this, offset, origin, newPos uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.stream == nil {
		return winEFail
	}
	st := obj.stream
	off := int64(offset)
	st.mu.Lock()
	var base int64
	switch uint32(origin) {
	case 0:
		base = 0
	case 1:
		cur, err := st.file.Seek(0, io.SeekCurrent)
		if err != nil {
			st.mu.Unlock()
			return winEFail
		}
		base = cur
	case 2:
		base = st.size
	default:
		st.mu.Unlock()
		return winStgEInvalidFunction
	}
	np := base + off
	if np < 0 {
		st.mu.Unlock()
		return winENegativeSeek
	}
	if _, err := st.file.Seek(np, io.SeekStart); err != nil {
		st.mu.Unlock()
		return winEFail
	}
	st.mu.Unlock()
	if newPos != 0 {
		*(*uint64)(winPtr(newPos)) = uint64(np)
	}
	return winSOK
}

func openSetTotal(this, files, bytes uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.open == nil {
		return winEFail
	}
	st := obj.open
	st.mu.Lock()
	st.total = winReadPtrU64(bytes)
	st.mu.Unlock()
	return winSOK
}

func openSetCompleted(this, files, bytes uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.open == nil {
		return winEFail
	}
	st := obj.open
	completed := winReadPtrU64(bytes)
	st.mu.Lock()
	total, bridge, cancelled := st.total, st.bridge, st.cancelled
	st.mu.Unlock()
	if cancelled {
		return winEAbort
	}
	if !winBridgeProgress(bridge, completed, total, "") {
		st.mu.Lock()
		st.cancelled = true
		st.mu.Unlock()
		return winEAbort
	}
	return winSOK
}

func winFillPasswordBSTR(out uintptr, cache *winPasswordCache) uintptr {
	if out == 0 {
		return winEPointer
	}
	*(*uintptr)(winPtr(out)) = 0
	if cache == nil {
		return winEAbort
	}
	pw, ok := cache.get()
	if !ok {
		return winEAbort
	}
	bstr, err := winSysAllocBSTR(pw)
	if err != nil {
		return winEOutOfMemory
	}
	*(*uintptr)(winPtr(out)) = bstr
	return winSOK
}

// cryptoGetPassword is called through the separate ICryptoGetTextPassword
// vtable. The same shared object state carries the password cache for either
// an open or an extract callback.
func cryptoGetPassword(this, out uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil {
		return winEFail
	}
	switch obj.kind {
	case winKindOpen:
		if obj.open == nil {
			return winEFail
		}
		obj.open.mu.Lock()
		cancelled := obj.open.cancelled
		obj.open.mu.Unlock()
		if cancelled {
			return winEAbort
		}
		return winFillPasswordBSTR(out, obj.open.password)
	case winKindExtract:
		if obj.extract == nil {
			return winEFail
		}
		obj.extract.mu.Lock()
		cancelled := obj.extract.cancelled
		obj.extract.mu.Unlock()
		if cancelled {
			return winEAbort
		}
		return winFillPasswordBSTR(out, obj.extract.password)
	case winKindApprovedExtract:
		if obj.approved == nil {
			return winEFail
		}
		return obj.approved.fillPasswordBSTR(out)
	case winKindUpdate:
		if obj.update == nil {
			return winEFail
		}
		return updateCryptoGetTextPassword(this, out)
	}
	return winEFail
}

func extractSetTotal(this, total uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.extract == nil {
		return winEFail
	}
	obj.extract.mu.Lock()
	obj.extract.total = uint64(total)
	obj.extract.mu.Unlock()
	return winSOK
}

func extractSetCompleted(this, completedPtr uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.extract == nil {
		return winEFail
	}
	completed := winReadPtrU64(completedPtr)
	obj.extract.mu.Lock()
	obj.extract.completed = completed
	obj.extract.mu.Unlock()
	if !winExtractReport(obj.extract, false) {
		return winEAbort
	}
	return winSOK
}

// winExtractReport forwards progress with the same ~30ms throttle the macOS
// C ABI uses. Bridge calls are serialized because 7-Zip may call IProgress
// from another thread while the extract callback is still running.
func winExtractReport(st *winExtractState, force bool) bool {
	st.mu.Lock()
	if st.cancelled {
		st.mu.Unlock()
		return false
	}
	now := time.Now()
	if !force && st.reported && now.Sub(st.lastReport) < 30*time.Millisecond {
		st.mu.Unlock()
		return true
	}
	bridge := st.bridge
	completed, total, path := st.completed, st.total, st.currentPath
	st.reported = true
	st.lastReport = now
	st.mu.Unlock()
	if !winBridgeProgress(bridge, completed, total, path) {
		st.mu.Lock()
		st.cancelled = true
		st.mu.Unlock()
		return false
	}
	return true
}

func extractGetStream(this, index, outStream, askMode uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.extract == nil {
		return winEFail
	}
	if outStream == 0 {
		return winEPointer
	}
	*(*uintptr)(winPtr(outStream)) = 0
	st := obj.extract
	idx := int(uint32(index))
	st.mu.Lock()
	if st.cancelled {
		st.mu.Unlock()
		return winEAbort
	}
	if idx < 0 || idx >= len(st.paths) {
		st.mu.Unlock()
		return winEInvalidArg
	}
	st.currentPath = st.paths[idx]
	st.currentIsDir = st.isDirs[idx]
	st.mu.Unlock()
	switch uint32(askMode) {
	case winAskTest, winAskSkip:
		return winSOK
	case winAskExtract:
		// Read-only adapter: never hand the handler an output stream.
		return winENotImpl
	default:
		return winENotImpl
	}
}

func extractPrepareOperation(this, askMode uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.extract == nil {
		return winEFail
	}
	st := obj.extract
	st.mu.Lock()
	if st.cancelled {
		st.mu.Unlock()
		return winEAbort
	}
	st.currentWanted = uint32(askMode) != winAskSkip
	st.mu.Unlock()
	if !winExtractReport(st, false) {
		return winEAbort
	}
	return winSOK
}

func winOperationResultMessage(code int32) string {
	switch code {
	case 1:
		return "Unsupported compression method"
	case 2:
		return "Data error"
	case 3:
		return "CRC failed"
	case 4:
		return "Data is unavailable"
	case 5:
		return "Unexpected end of data"
	case 6:
		return "There is data after the end of the payload"
	case 7:
		return "Is not an archive"
	case 8:
		return "Headers error"
	case 9:
		return "Wrong password"
	default:
		return "Unknown error"
	}
}

func extractSetOperationResult(this, opRes uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.extract == nil {
		return winEFail
	}
	code := int32(uint32(opRes))
	st := obj.extract
	st.mu.Lock()
	wanted := st.currentWanted
	isDir := st.currentIsDir
	path := st.currentPath
	bridge := st.bridge
	cancelled := st.cancelled
	st.currentWanted = false
	failMsg := ""
	if code == 0 {
		if wanted {
			if isDir {
				st.folderCount++
			} else {
				st.fileCount++
			}
		}
	} else {
		st.failureCount++
		failMsg = winOperationResultMessage(code)
	}
	st.mu.Unlock()
	if code != 0 {
		winBridgeFailure(bridge, path, failMsg)
	}
	if cancelled {
		return winEAbort
	}
	return winSOK
}

func (st *winExtractState) snapshot() Result {
	st.mu.Lock()
	defer st.mu.Unlock()
	return Result{Status: StatusOK, FileCount: st.fileCount, FolderCount: st.folderCount, FailureCount: st.failureCount}
}

type winOpenSession struct {
	backend  *winComBackend
	format   *winFormat
	archive  uintptr
	stream   uintptr
	openCb   uintptr
	cache    *winPasswordCache
	fileSize int64
	file     *os.File
}

func (s *winOpenSession) close() {
	if s.archive != 0 {
		winCallMethod(s.archive, vtblInArchiveClose)
		winComRelease(s.archive)
		s.archive = 0
	}
	if s.openCb != 0 {
		winComRelease(s.openCb)
		s.openCb = 0
	}
	if s.stream != 0 {
		winComRelease(s.stream)
		s.stream = 0
	}
	if s.file != nil {
		s.file.Close()
		s.file = nil
	}
}

var (
	cbCommonAddRef              = syscall.NewCallback(commonAddRef)
	cbCommonRelease             = syscall.NewCallback(commonRelease)
	cbStreamQI                  = syscall.NewCallback(streamQI)
	cbStreamRead                = syscall.NewCallback(streamRead)
	cbStreamSeek                = syscall.NewCallback(streamSeek)
	cbOpenQI                    = syscall.NewCallback(openQI)
	cbOpenSetTotal              = syscall.NewCallback(openSetTotal)
	cbOpenSetCompleted          = syscall.NewCallback(openSetCompleted)
	cbCryptoQI                  = syscall.NewCallback(streamQI)
	cbCryptoGetPassword         = syscall.NewCallback(cryptoGetPassword)
	cbExtractQI                 = syscall.NewCallback(extractQI)
	cbExtractSetTotal           = syscall.NewCallback(extractSetTotal)
	cbExtractSetCompleted       = syscall.NewCallback(extractSetCompleted)
	cbExtractGetStream          = syscall.NewCallback(extractGetStream)
	cbExtractPrepareOperation   = syscall.NewCallback(extractPrepareOperation)
	cbExtractSetOperationResult = syscall.NewCallback(extractSetOperationResult)
)
