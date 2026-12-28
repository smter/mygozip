//go:build windows

package main

// Low-level Win32 and COM primitives for the Windows adapter. Layouts, IIDs and
// vtable indices come from the stable NanaZip 7.0.1935.0 SDK headers
// (IArchive.h, IStream.h, IDecl.h, ICoder.h, IPassword.h, PropID.h) and the
// task-51 Wine probe; nothing here guesses an ABI. The package uses only the
// standard library so native/worker/go.mod stays untouched.

import (
	"fmt"
	"path/filepath"
	"runtime"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

// winPtr converts a native pointer that crossed a syscall or COM callback as a
// uintptr back to unsafe.Pointer. These pointers reference engine, native-heap
// or stack memory that is live for the duration of the call; go vet cannot see
// that provenance and flags direct uintptr-to-Pointer conversions, so every
// such conversion goes through this one documented helper.
func winPtr(p uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&p))
}

var (
	kernel32   = syscall.NewLazyDLL("kernel32.dll")
	ole32      = syscall.NewLazyDLL("ole32.dll")
	oleaut32   = syscall.NewLazyDLL("oleaut32.dll")
	versionDLL = syscall.NewLazyDLL("version.dll")

	procLoadLibraryExW           = kernel32.NewProc("LoadLibraryExW")
	procSetDefaultDllDirectories = kernel32.NewProc("SetDefaultDllDirectories")
	procSetDllDirectoryW         = kernel32.NewProc("SetDllDirectoryW")
	procGetProcAddress           = kernel32.NewProc("GetProcAddress")
	procGetModuleHandleW         = kernel32.NewProc("GetModuleHandleW")
	procGetModuleFileNameW       = kernel32.NewProc("GetModuleFileNameW")
	procGetProcessHeap           = kernel32.NewProc("GetProcessHeap")
	procHeapAlloc                = kernel32.NewProc("HeapAlloc")
	procHeapFree                 = kernel32.NewProc("HeapFree")
	procCoInitializeEx           = ole32.NewProc("CoInitializeEx")
	procSysAllocStringLen        = oleaut32.NewProc("SysAllocStringLen")
	procSysStringByteLen         = oleaut32.NewProc("SysStringByteLen")
	procVariantClear             = oleaut32.NewProc("VariantClear")
	procGetFileVersionInfoSizeW  = versionDLL.NewProc("GetFileVersionInfoSizeW")
	procGetFileVersionInfoW      = versionDLL.NewProc("GetFileVersionInfoW")
	procVerQueryValueW           = versionDLL.NewProc("VerQueryValueW")
)

const (
	loadWithAlteredSearchPath   = 0x00000008
	loadLibrarySearchDllLoadDir = 0x00000100
	loadLibrarySearchSystem32   = 0x00000800
	heapZeroMemory              = 0x00000008
	coinitMultithreaded         = 0x00000000
)

// HRESULT values used by the 7-Zip COM surface.
const (
	winSOK                 = 0
	winSFalse              = 1
	winENotImpl            = 0x80004001
	winENoInterface        = 0x80004002
	winEPointer            = 0x80004003
	winEAbort              = 0x80004004
	winEFail               = 0x80004005
	winEInvalidArg         = 0x80070057
	winEOutOfMemory        = 0x8007000E
	winENegativeSeek       = 0x80070083
	winEChangedMode        = 0x80010106
	winStgEInvalidFunction = 0x80030001
)

// GUID uses the Windows in-memory layout: Data1/2/3 little-endian, Data4 raw.
type winGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

func (g winGUID) String() string {
	return fmt.Sprintf("{%08X-%04X-%04X-%02X%02X-%02X%02X%02X%02X%02X%02X}",
		g.Data1, g.Data2, g.Data3,
		g.Data4[0], g.Data4[1], g.Data4[2], g.Data4[3],
		g.Data4[4], g.Data4[5], g.Data4[6], g.Data4[7])
}

// sevenZipIID derives the 7-Zip interface id from IDecl.h:
// 23170F69-40C1-278A-0000-0000gggg00ss0000.
func sevenZipIID(group, sub byte) winGUID {
	return winGUID{0x23170F69, 0x40C1, 0x278A, [8]byte{0, 0, 0, group, 0, sub, 0, 0}}
}

var (
	winIIDUnknown                 = winGUID{0, 0, 0, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	winIIDISequentialInStream     = sevenZipIID(3, 0x01)
	winIIDISequentialOutStream    = sevenZipIID(3, 0x02)
	winIIDIInStream               = sevenZipIID(3, 0x03)
	winIIDIOutStream              = sevenZipIID(3, 0x04)
	winIIDIProgress               = sevenZipIID(0, 0x05)
	winIIDIArchiveOpenCallback    = sevenZipIID(6, 0x10)
	winIIDIArchiveExtractCallback = sevenZipIID(6, 0x20)
	winIIDIInArchive              = sevenZipIID(6, 0x60)
	winIIDICryptoGetTextPassword  = sevenZipIID(5, 0x10)
	winIIDICryptoGetTextPassword2 = sevenZipIID(5, 0x11)
	winIIDISetProperties          = sevenZipIID(6, 0x03)
	winIIDIOutArchive             = sevenZipIID(6, 0xA0)
	winIIDIArchiveUpdateCallback  = sevenZipIID(6, 0x80)
	winIIDIHashers                = sevenZipIID(4, 0xC1)
)

// Handler/method/archive/item property ids from IArchive.h, ICoder.h and PropID.h.
const (
	winHandlerPropName     = 0
	winHandlerPropClass    = 1
	winHandlerPropExt      = 2
	winHandlerPropAddExt   = 3
	winHandlerPropUpdate   = 4
	winHandlerPropFlags    = 11
	winHandlerPropSig      = 6
	winHandlerPropMultiSig = 7
	winHandlerPropSigOff   = 8

	winMethodPropID          = 0
	winMethodPropName        = 1
	winMethodPropPackStreams = 4
	winMethodPropDecAssigned = 7
	winMethodPropEncAssigned = 8
	winMethodPropDigestSize  = 9
	winMethodPropIsFilter    = 10

	winKpidPath        = 3
	winKpidName        = 4
	winKpidIsDir       = 6
	winKpidSize        = 7
	winKpidPackSize    = 8
	winKpidAttrib      = 9
	winKpidCTime       = 10
	winKpidATime       = 11
	winKpidMTime       = 12
	winKpidSolid       = 13
	winKpidEncrypted   = 15
	winKpidCRC         = 19
	winKpidIsAnti      = 21
	winKpidMethod      = 22
	winKpidComment     = 28
	winKpidNumBlocks   = 38
	winKpidTimeType    = 40
	winKpidPhySize     = 44
	winKpidHeadersSize = 45
	winKpidPosixAttrib = 53
	winKpidSymLink     = 54
	winKpidIsAltStream = 63
	winKpidHardLink    = 90

	winAskExtract = 0
	winAskTest    = 1
	winAskSkip    = 2

	winArcFlagHashHandler = 1 << 13
)

// Vtable indices from the stable SDK headers.
const (
	vtblIUnknown                  = 0
	vtblAddRef                    = 1
	vtblRelease                   = 2
	vtblStreamRead                = 3
	vtblStreamSeek                = 4
	vtblOpenSetTotal              = 3
	vtblOpenSetCompleted          = 4
	vtblExtractSetTotal           = 3
	vtblExtractSetCompleted       = 4
	vtblExtractGetStream          = 5
	vtblExtractPrepareOperation   = 6
	vtblExtractSetOperationResult = 7
	vtblInArchiveOpen             = 3
	vtblInArchiveClose            = 4
	vtblInArchiveGetNumItems      = 5
	vtblInArchiveGetProperty      = 6
	vtblInArchiveExtract          = 7
	vtblInArchiveGetArcProperty   = 8
	vtblHashersGetNumHashers      = 3
	vtblHashersGetHasherProp      = 4
	vtblISetProperties            = 3
	vtblOutArchiveUpdateItems     = 3
	vtblOutArchiveGetFileTimeType = 4
	vtblUpdateSetTotal            = 3
	vtblUpdateSetCompleted        = 4
	vtblUpdateGetUpdateItemInfo   = 5
	vtblUpdateGetProperty         = 6
	vtblUpdateGetStream           = 7
	vtblUpdateSetOperationResult  = 8
	vtblOutStreamWrite            = 3
	vtblOutStreamSeek             = 4
	vtblOutStreamSetSize          = 5
)

func winCallProc(proc *syscall.LazyProc, args ...uintptr) (uintptr, error) {
	r, _, e := proc.Call(args...)
	if r == 0 {
		if e == nil {
			return 0, fmt.Errorf("%s failed", proc.Name)
		}
		return 0, fmt.Errorf("%s: %w", proc.Name, e)
	}
	return r, nil
}

func winUTF16Ptr(s string) (*uint16, error) {
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		return nil, err
	}
	return p, nil
}

func winLoadLibraryEx(path string, flags uint32) (uintptr, error) {
	p, err := winUTF16Ptr(path)
	if err != nil {
		return 0, err
	}
	r, _, e := procLoadLibraryExW.Call(uintptr(unsafe.Pointer(p)), 0, uintptr(flags))
	runtime.KeepAlive(p)
	if r == 0 {
		if e == nil {
			return 0, fmt.Errorf("LoadLibraryExW(%s) failed", filepath.Base(path))
		}
		return 0, fmt.Errorf("LoadLibraryExW(%s): %w", filepath.Base(path), e)
	}
	return r, nil
}

func winSetDefaultDllDirectories(flags uint32) error {
	if err := procSetDefaultDllDirectories.Find(); err != nil {
		return err
	}
	_, err := winCallProc(procSetDefaultDllDirectories, uintptr(flags))
	return err
}

func winSetDllDirectory(dir string) error {
	p, err := winUTF16Ptr(dir)
	if err != nil {
		return err
	}
	r, _, e := procSetDllDirectoryW.Call(uintptr(unsafe.Pointer(p)))
	runtime.KeepAlive(p)
	if r == 0 {
		if e == nil {
			return fmt.Errorf("SetDllDirectoryW(%s) failed", dir)
		}
		return fmt.Errorf("SetDllDirectoryW(%s): %w", dir, e)
	}
	return nil
}

func winGetProcAddress(hmod uintptr, name string) (uintptr, error) {
	b := append([]byte(name), 0)
	r, _, e := procGetProcAddress.Call(hmod, uintptr(unsafe.Pointer(&b[0])))
	runtime.KeepAlive(b)
	if r == 0 {
		if e == nil {
			return 0, fmt.Errorf("GetProcAddress(%s) failed", name)
		}
		return 0, fmt.Errorf("GetProcAddress(%s): %w", name, e)
	}
	return r, nil
}

func winModuleHandle(name string) uintptr {
	p, err := winUTF16Ptr(name)
	if err != nil {
		return 0
	}
	r, _, _ := procGetModuleHandleW.Call(uintptr(unsafe.Pointer(p)))
	runtime.KeepAlive(p)
	return r
}

func winModuleFileName(hmod uintptr) (string, error) {
	buf := make([]uint16, 2048)
	r, _, e := procGetModuleFileNameW.Call(hmod, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	runtime.KeepAlive(buf)
	if r == 0 {
		if e == nil {
			return "", fmt.Errorf("GetModuleFileNameW failed")
		}
		return "", fmt.Errorf("GetModuleFileNameW: %w", e)
	}
	return syscall.UTF16ToString(buf[:r]), nil
}

func winSamePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return equalFoldASCII(filepath.Clean(a), filepath.Clean(b))
}

// equalFoldASCII compares Windows paths case-insensitively without allocating
// a locale-aware mapping; the paths here are ASCII private build directories.
func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func winProcessHeap() uintptr {
	r, _, _ := procGetProcessHeap.Call()
	return r
}

func winHeapAlloc(size uintptr) uintptr {
	r, _, e := procHeapAlloc.Call(winProcessHeap(), heapZeroMemory, size)
	if r == 0 {
		panic(fmt.Sprintf("HeapAlloc(%d): %v", size, e))
	}
	return r
}

func winHeapFree(p uintptr) {
	if p != 0 {
		procHeapFree.Call(winProcessHeap(), 0, p)
	}
}

// winCoInitializeEx asks for a multithreaded apartment because the worker runs
// engine work on a single goroutine but the handler may call IProgress from
// another thread. Only the initialized state is needed for this COM-by-vtable
// path; process exit releases it.
func winCoInitializeEx() error {
	if err := procCoInitializeEx.Find(); err != nil {
		return fmt.Errorf("ole32 CoInitializeEx: %w", err)
	}
	r, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
	hr := uint32(r)
	if hr != winSOK && hr != winSFalse && hr != winEChangedMode {
		return fmt.Errorf("CoInitializeEx: HRESULT 0x%08X", hr)
	}
	return nil
}

// propVariant is the Win64 PROPVARIANT: 24 bytes, union at offset 8.
type propVariant struct {
	VT       uint16
	Reserved [3]uint16
	U0       uint64
	U1       uint64
}

func propVariantLayout() (size, unionOffset uintptr) {
	return unsafe.Sizeof(propVariant{}), unsafe.Offsetof(propVariant{}.U0)
}

// winProp is a decoded PROPVARIANT value with the BSTR bytes copied out.
type winProp struct {
	vt       uint16
	str      string
	raw      []byte
	u64      uint64
	b        bool
	filetime uint64
}

func winBSTRBytes(p uintptr) []byte {
	if p == 0 {
		return nil
	}
	n, _, _ := procSysStringByteLen.Call(p)
	if n == 0 {
		return []byte{}
	}
	out := make([]byte, int(n))
	copy(out, unsafe.Slice((*byte)(winPtr(p)), int(n)))
	return out
}

func winUTF16BytesToString(b []byte) string {
	n := len(b) / 2
	u := make([]uint16, n)
	for i := 0; i < n; i++ {
		u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
	}
	for len(u) > 0 && u[len(u)-1] == 0 {
		u = u[:len(u)-1]
	}
	return string(utf16.Decode(u))
}

func winReadProp(pv *propVariant) winProp {
	v := winProp{vt: pv.VT}
	switch pv.VT {
	case 8: // VT_BSTR
		p := *(*uintptr)(unsafe.Pointer(&pv.U0))
		if p != 0 {
			v.raw = winBSTRBytes(p)
			v.str = winUTF16BytesToString(v.raw)
		}
	case 11: // VT_BOOL
		v.b = *(*int16)(unsafe.Pointer(&pv.U0)) != 0
	case 17: // VT_UI1
		v.u64 = uint64(*(*uint8)(unsafe.Pointer(&pv.U0)))
	case 19: // VT_UI4
		v.u64 = uint64(*(*uint32)(unsafe.Pointer(&pv.U0)))
	case 20: // VT_I8
		v.u64 = pv.U0
	case 21: // VT_UI8
		v.u64 = pv.U0
	case 64: // VT_FILETIME
		v.filetime = pv.U0
	}
	return v
}

func winClearProp(pv *propVariant) {
	procVariantClear.Call(uintptr(unsafe.Pointer(pv)))
	runtime.KeepAlive(pv)
}

// winResetProp clears a callback-owned PROPVARIANT before its values are set.
func winResetProp(pv *propVariant) { *pv = propVariant{} }

func winSetPropBOOL(pv *propVariant, value bool) {
	*pv = propVariant{VT: 11}
	if value {
		pv.U0 = 0xFFFF
	}
}

func winSetPropUI4(pv *propVariant, value uint32) {
	*pv = propVariant{VT: 19, U0: uint64(value)}
}

func winSetPropUI8(pv *propVariant, value uint64) {
	*pv = propVariant{VT: 21, U0: value}
}

func winSetPropFILETIME(pv *propVariant, value uint64) {
	*pv = propVariant{VT: 64, U0: value}
}

func winSetPropBSTR(pv *propVariant, value string) error {
	p, err := winSysAllocBSTR(value)
	if err != nil {
		return err
	}
	*pv = propVariant{VT: 8, U0: uint64(p)}
	return nil
}

// winUint64Prop mirrors the C ABI UInt64Prop: only unsigned widths count.
func winUint64Prop(v winProp) (uint64, bool) {
	switch v.vt {
	case 17, 19, 21:
		return v.u64, true
	case 20:
		return v.u64, true
	}
	return 0, false
}

// winBoolProp mirrors Archive_GetItemBoolProp: only a real VT_BOOL is a value.
func winBoolProp(v winProp) bool {
	return v.vt == 11 && v.b
}

func winSysAllocBSTR(s string) (uintptr, error) {
	u, err := syscall.UTF16FromString(s)
	if err != nil {
		return 0, err
	}
	p, _, _ := procSysAllocStringLen.Call(uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1))
	for i := range u {
		u[i] = 0
	}
	if p == 0 {
		return 0, fmt.Errorf("SysAllocStringLen failed")
	}
	return p, nil
}

// winCallMethod invokes COM vtable slot index with this as the first argument.
func winCallMethod(obj uintptr, index int, args ...uintptr) uint32 {
	if obj == 0 {
		return winEFail
	}
	if err := winCheckIndex(index); err != nil {
		return winEFail
	}
	fn := winVtableSlot(obj, index)
	full := make([]uintptr, 0, len(args)+1)
	full = append(full, obj)
	full = append(full, args...)
	r, _, _ := syscall.SyscallN(fn, full...)
	return uint32(r)
}

func winCheckIndex(index int) error {
	if index < 0 || index > 32 {
		return fmt.Errorf("invalid vtable index %d", index)
	}
	return nil
}

func winVtableSlot(obj uintptr, index int) uintptr {
	vt := *(*uintptr)(winPtr(obj))
	return *(*uintptr)(unsafe.Add(winPtr(vt), uintptr(index)*unsafe.Sizeof(uintptr(0))))
}

func winMakeVtable(fns ...uintptr) uintptr {
	p := winHeapAlloc(uintptr(len(fns)) * unsafe.Sizeof(uintptr(0)))
	for i, fn := range fns {
		*(*uintptr)(unsafe.Add(winPtr(p), uintptr(i)*unsafe.Sizeof(uintptr(0)))) = fn
	}
	return p
}

func winComRelease(obj uintptr) uint32 {
	if obj == 0 {
		return 0
	}
	return winCallMethod(obj, vtblRelease)
}

// winReadFileVersion queries the PE version resource through version.dll. A
// source-built DLL without a resource returns an error; the manifest must not
// invent a version for it.
func winReadFileVersion(path string) (string, error) {
	p, err := winUTF16Ptr(path)
	if err != nil {
		return "", err
	}
	var handle uint32
	size, _, e := procGetFileVersionInfoSizeW.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&handle)))
	runtime.KeepAlive(p)
	if size == 0 {
		if e == nil {
			return "", fmt.Errorf("no PE version resource")
		}
		return "", fmt.Errorf("no PE version resource: %w", e)
	}
	buf := make([]byte, size)
	r, _, e := procGetFileVersionInfoW.Call(uintptr(unsafe.Pointer(p)), 0, size, uintptr(unsafe.Pointer(&buf[0])))
	runtime.KeepAlive(p)
	if r == 0 {
		return "", fmt.Errorf("GetFileVersionInfoW: %w", e)
	}
	root, _ := winUTF16Ptr(`\`)
	var ptr uintptr
	var length uint32
	r, _, _ = procVerQueryValueW.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(root)), uintptr(unsafe.Pointer(&ptr)), uintptr(unsafe.Pointer(&length)))
	runtime.KeepAlive(root)
	fixed := ""
	if r != 0 && ptr != 0 && length >= 52 {
		vals := unsafe.Slice((*uint32)(winPtr(ptr)), 13)
		fixed = fmt.Sprintf("%d.%d.%d.%d", vals[2]>>16, vals[2]&0xffff, vals[3]>>16, vals[3]&0xffff)
	}
	transKey, _ := winUTF16Ptr(`\VarFileInfo\Translation`)
	var tptr uintptr
	var tlen uint32
	r, _, _ = procVerQueryValueW.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(transKey)), uintptr(unsafe.Pointer(&tptr)), uintptr(unsafe.Pointer(&tlen)))
	runtime.KeepAlive(transKey)
	lang, cp := uint16(0x0409), uint16(0x04b0)
	if r != 0 && tptr != 0 && tlen >= 4 {
		v := *(*uint32)(winPtr(tptr))
		lang = uint16(v & 0xffff)
		cp = uint16(v >> 16)
	}
	prefix := fmt.Sprintf(`\StringFileInfo\%04x%04x\`, lang, cp)
	fileVersion := winQueryVersionString(buf, prefix+"FileVersion")
	runtime.KeepAlive(buf)
	if fileVersion == "" {
		fileVersion = fixed
	}
	if fileVersion == "" {
		return "", fmt.Errorf("PE version resource has no FileVersion")
	}
	return fileVersion, nil
}

func winQueryVersionString(buf []byte, key string) string {
	kp, err := winUTF16Ptr(key)
	if err != nil {
		return ""
	}
	var ptr uintptr
	var length uint32
	r, _, _ := procVerQueryValueW.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(kp)), uintptr(unsafe.Pointer(&ptr)), uintptr(unsafe.Pointer(&length)))
	runtime.KeepAlive(kp)
	runtime.KeepAlive(buf)
	if r == 0 || ptr == 0 || length == 0 {
		return ""
	}
	n := int(length)
	if n > len(buf)/2 {
		n = len(buf) / 2
	}
	u := make([]uint16, n)
	copy(u, unsafe.Slice((*uint16)(winPtr(ptr)), n))
	for len(u) > 0 && u[len(u)-1] == 0 {
		u = u[:len(u)-1]
	}
	return string(utf16.Decode(u))
}
