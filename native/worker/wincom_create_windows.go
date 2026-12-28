//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	winFileAttrReparsePoint = 0x400
	winFileAttrDirectory    = 0x10
	winFileAttrArchive      = 0x20
)

type winCreateItem struct {
	path   string
	source string
	isDir  bool
	size   uint64
	attrib uint32
	ctime  uint64
	atime  uint64
	mtime  uint64
}

type winUpdateState struct {
	mu          sync.Mutex
	bridge      Bridge
	output      OutputBridge
	archiveName string
	items       []winCreateItem
	password    string
	hasPassword bool
	// Staged update of an existing archive. pairs is nil for create, which
	// keeps the create-only callback behavior unchanged.
	pairs             []winUpdatePair
	oldArchive        uintptr
	sourcePassword    string
	hasSourcePassword bool
	total             uint64
	completed         uint64
	currentPath       string
	lastReport        time.Time
	reported          bool
	cancelled         bool
	failures          uint64
	fileCount         uint64
	folderCount       uint64
}

func (st *winUpdateState) report(force bool) bool {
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

func (st *winUpdateState) fail(path, message string) {
	if path == "" {
		path = st.archiveName
	}
	st.mu.Lock()
	st.failures++
	st.mu.Unlock()
	winBridgeFailure(st.bridge, path, message)
}

func (st *winUpdateState) isCancelled() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.cancelled
}

func (st *winUpdateState) clearPassword() {
	st.mu.Lock()
	st.password = ""
	st.hasPassword = false
	st.sourcePassword = ""
	st.hasSourcePassword = false
	st.mu.Unlock()
}

func (st *winUpdateState) counts() (uint64, uint64, uint64, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.fileCount, st.folderCount, st.failures, st.cancelled
}

func winNewUpdateObj(bridge Bridge, st *winUpdateState) uintptr {
	winInitVtables()
	p, obj := winNewObject(winKindUpdate, winUpdateVtbl, winCryptoVtbl)
	c2 := winHeapAlloc(unsafe.Sizeof(uintptr(0)))
	*(*uintptr)(winPtr(c2)) = winCrypto2Vtbl
	obj.headers = append(obj.headers, c2)
	winRegisterObject(c2, obj)
	obj.update = st
	return p
}

func winNewCreateOutObj(st *winUpdateState) uintptr {
	winInitVtables()
	p, obj := winNewObject(winKindCreateOut, winCreateOutVtbl, 0)
	obj.createOut = st
	return p
}

func updateSetTotal(this, total uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.update == nil {
		return winEFail
	}
	obj.update.mu.Lock()
	obj.update.total = uint64(total)
	obj.update.mu.Unlock()
	return winSOK
}

func updateSetCompleted(this, completedPtr uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.update == nil {
		return winEFail
	}
	completed := winReadPtrU64(completedPtr)
	st := obj.update
	st.mu.Lock()
	st.completed = completed
	st.mu.Unlock()
	if !st.report(false) {
		return winEAbort
	}
	return winSOK
}

func updateGetUpdateItemInfo(this, index, newData, newProps, indexInArchive uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.update == nil {
		return winEFail
	}
	st := obj.update
	if st.pairs != nil {
		idx := int(uint32(index))
		if idx < 0 || idx >= len(st.pairs) {
			return winEInvalidArg
		}
		pair := st.pairs[idx]
		if newData != 0 {
			if pair.newData {
				*(*int32)(winPtr(newData)) = 1
			} else {
				*(*int32)(winPtr(newData)) = 0
			}
		}
		if newProps != 0 {
			if pair.newProps {
				*(*int32)(winPtr(newProps)) = 1
			} else {
				*(*int32)(winPtr(newProps)) = 0
			}
		}
		if indexInArchive != 0 {
			if pair.indexInArchive < 0 {
				*(*uint32)(winPtr(indexInArchive)) = 0xFFFFFFFF
			} else {
				*(*uint32)(winPtr(indexInArchive)) = uint32(pair.indexInArchive)
			}
		}
		return winSOK
	}
	_ = index
	if newData != 0 {
		*(*int32)(winPtr(newData)) = 1
	}
	if newProps != 0 {
		*(*int32)(winPtr(newProps)) = 1
	}
	if indexInArchive != 0 {
		*(*uint32)(winPtr(indexInArchive)) = 0xFFFFFFFF
	}
	return winSOK
}

func updateGetProperty(this, index, propID, value uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.update == nil {
		return winEFail
	}
	if value == 0 {
		return winEPointer
	}
	pv := (*propVariant)(winPtr(value))
	winResetProp(pv)
	st := obj.update
	idx := int(uint32(index))
	if st.pairs != nil {
		return winUpdateGetProperty(st, idx, uint32(propID), value, pv)
	}
	if idx < 0 || idx >= len(st.items) {
		return winEInvalidArg
	}
	item := st.items[idx]
	switch uint32(propID) {
	case winKpidPath:
		if err := winSetPropBSTR(pv, item.path); err != nil {
			return winEOutOfMemory
		}
	case winKpidIsDir:
		winSetPropBOOL(pv, item.isDir)
	case winKpidSize:
		winSetPropUI8(pv, item.size)
	case winKpidAttrib:
		winSetPropUI4(pv, item.attrib)
	case winKpidCTime:
		if item.ctime != 0 {
			winSetPropFILETIME(pv, item.ctime)
		}
	case winKpidATime:
		if item.atime != 0 {
			winSetPropFILETIME(pv, item.atime)
		}
	case winKpidMTime:
		if item.mtime != 0 {
			winSetPropFILETIME(pv, item.mtime)
		}
	case winKpidPosixAttrib:
		if item.isDir {
			winSetPropUI4(pv, 0o040755)
		} else {
			winSetPropUI4(pv, 0o100644)
		}
	case winKpidIsAnti, winKpidIsAltStream, winKpidComment, winKpidTimeType, winKpidHardLink, winKpidSymLink:
		// VT_EMPTY is the correct "not set" value for these optional props.
	default:
		// Optional properties not supplied by this adapter stay VT_EMPTY.
	}
	runtime.KeepAlive(pv)
	return winSOK
}

func updateGetStream(this, index, inStream uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.update == nil {
		return winEFail
	}
	if inStream == 0 {
		return winEPointer
	}
	*(*uintptr)(winPtr(inStream)) = 0
	st := obj.update
	idx := int(uint32(index))
	if st.pairs != nil {
		if idx < 0 || idx >= len(st.pairs) {
			return winEInvalidArg
		}
		pair := st.pairs[idx]
		if !pair.newData || pair.dirIndex < 0 || pair.dirIndex >= len(st.items) {
			return winEFail
		}
		return winUpdateOpenStream(st, st.items[pair.dirIndex], inStream)
	}
	if idx < 0 || idx >= len(st.items) {
		return winEInvalidArg
	}
	item := st.items[idx]
	st.mu.Lock()
	st.currentPath = item.path
	cancelled := st.cancelled
	st.mu.Unlock()
	if cancelled {
		return winEAbort
	}
	if !st.report(false) {
		return winEAbort
	}
	if item.isDir {
		return winSOK
	}
	if item.source == "" {
		st.fail(item.path, "Can't open the source file")
		return winEFail
	}
	fi, err := os.Lstat(item.source)
	if err != nil {
		st.fail(item.path, "Can't open the source file: "+err.Error())
		return winEFail
	}
	if fi.Mode()&os.ModeSymlink != 0 || winInfoReparse(fi) || !fi.Mode().IsRegular() {
		st.fail(item.path, "Can't open the source file: it is not a regular file")
		return winEFail
	}
	if uint64(fi.Size()) != item.size {
		st.fail(item.path, "The source file changed after scanning")
		return winEFail
	}
	f, err := os.Open(item.source)
	if err != nil {
		st.fail(item.path, "Can't open the source file: "+err.Error())
		return winEFail
	}
	stream := winNewOwnedStreamObj(f, int64(item.size))
	*(*uintptr)(winPtr(inStream)) = stream
	return winSOK
}

func updateSetOperationResult(this, opRes uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.update == nil {
		return winEFail
	}
	st := obj.update
	code := int32(uint32(opRes))
	if st.isCancelled() {
		return winEAbort
	}
	if code != 0 {
		st.mu.Lock()
		path := st.currentPath
		st.mu.Unlock()
		st.fail(path, fmt.Sprintf("Creating the archive failed (item result %d)", code))
		return winSOK
	}
	return winSOK
}

func updateCryptoGetTextPassword2(this, passwordIsDefined, password uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.update == nil {
		return winEFail
	}
	if passwordIsDefined == 0 {
		return winEPointer
	}
	*(*int32)(winPtr(passwordIsDefined)) = 0
	if password != 0 {
		*(*uintptr)(winPtr(password)) = 0
	}
	st := obj.update
	st.mu.Lock()
	cancelled, has, pw := st.cancelled, st.hasPassword, st.password
	st.mu.Unlock()
	if cancelled {
		return winEAbort
	}
	if has {
		*(*int32)(winPtr(passwordIsDefined)) = 1
	}
	if password != 0 {
		bstr, err := winSysAllocBSTR(pw)
		if err != nil {
			return winEOutOfMemory
		}
		*(*uintptr)(winPtr(password)) = bstr
	}
	return winSOK
}

func updateCryptoGetTextPassword(this, password uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.update == nil {
		return winEFail
	}
	if password == 0 {
		return winEPointer
	}
	*(*uintptr)(winPtr(password)) = 0
	st := obj.update
	st.mu.Lock()
	cancelled, has, pw := st.cancelled, st.hasPassword, st.password
	hasSource, sourcePw := st.hasSourcePassword, st.sourcePassword
	st.mu.Unlock()
	if cancelled {
		return winEAbort
	}
	if hasSource {
		has = true
		pw = sourcePw
	}
	if !has {
		return winEAbort
	}
	bstr, err := winSysAllocBSTR(pw)
	if err != nil {
		return winEOutOfMemory
	}
	*(*uintptr)(winPtr(password)) = bstr
	return winSOK
}

func createOutWrite(this, data, size, processed uintptr) uintptr {
	if processed != 0 {
		*(*uint32)(winPtr(processed)) = 0
	}
	obj := winObjLookup(this)
	if obj == nil || obj.createOut == nil {
		return winEFail
	}
	n := uint32(size)
	if data == 0 || n == 0 {
		return winSOK
	}
	st := obj.createOut
	st.mu.Lock()
	cancelled, out := st.cancelled, st.output
	st.mu.Unlock()
	if cancelled {
		return winEAbort
	}
	buf := unsafe.Slice((*byte)(winPtr(data)), int(n))
	if err := out.WriteItem(buf); err != nil {
		st.fail(st.archiveName, "Can't write the staged archive: "+err.Error())
		return winEFail
	}
	if processed != 0 {
		*(*uint32)(winPtr(processed)) = n
	}
	return winSOK
}

func createOutSeek(this, offset, origin, newPos uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.createOut == nil {
		return winEFail
	}
	if newPos != 0 {
		*(*uint64)(winPtr(newPos)) = 0
	}
	st := obj.createOut
	st.mu.Lock()
	cancelled, out := st.cancelled, st.output
	st.mu.Unlock()
	if cancelled {
		return winEAbort
	}
	seekOrigin := uint32(origin)
	if seekOrigin > 2 {
		return winStgEInvalidFunction
	}
	seeker, ok := out.(OutputSeeker)
	if !ok {
		return winENotImpl
	}
	pos, err := seeker.SeekItem(int64(offset), int(seekOrigin))
	if err != nil {
		st.fail(st.archiveName, "Can't seek the staged archive: "+err.Error())
		return winEFail
	}
	if newPos != 0 {
		*(*uint64)(winPtr(newPos)) = uint64(pos)
	}
	return winSOK
}

func createOutSetSize(this, newSize uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.createOut == nil {
		return winEFail
	}
	st := obj.createOut
	st.mu.Lock()
	cancelled, out := st.cancelled, st.output
	st.mu.Unlock()
	if cancelled {
		return winEAbort
	}
	size := uint64(newSize)
	if size > 1<<62 {
		st.fail(st.archiveName, "Can't resize the staged archive: size is too large")
		return winEFail
	}
	truncater, ok := out.(OutputTruncater)
	if !ok {
		return winENotImpl
	}
	if err := truncater.TruncateItem(int64(size)); err != nil {
		st.fail(st.archiveName, "Can't resize the staged archive: "+err.Error())
		return winEFail
	}
	return winSOK
}

func winInfoReparse(fi os.FileInfo) bool {
	if w, ok := fi.Sys().(*syscall.Win32FileAttributeData); ok {
		return w.FileAttributes&winFileAttrReparsePoint != 0
	}
	return false
}

func winFiletimeU64(ft syscall.Filetime) uint64 {
	return uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime)
}

func winTimeToFiletime(t time.Time) uint64 {
	if t.IsZero() {
		return 0
	}
	ns := t.UnixNano()
	if ns < 0 {
		return 0
	}
	return uint64(ns/100) + 116444736000000000
}

func winNewCreateItem(source, path string, isDir bool, fi os.FileInfo) (winCreateItem, error) {
	item := winCreateItem{source: source, path: path, isDir: isDir}
	if !isDir {
		if fi.Size() < 0 {
			return item, fmt.Errorf("source file has a negative size")
		}
		item.size = uint64(fi.Size())
	}
	if w, ok := fi.Sys().(*syscall.Win32FileAttributeData); ok {
		item.attrib = w.FileAttributes
		item.ctime = winFiletimeU64(w.CreationTime)
		item.atime = winFiletimeU64(w.LastAccessTime)
		item.mtime = winFiletimeU64(w.LastWriteTime)
	}
	if isDir {
		item.attrib |= winFileAttrDirectory
	} else {
		item.attrib &^= winFileAttrDirectory
		if item.attrib == 0 {
			item.attrib = winFileAttrArchive
		}
	}
	if item.mtime == 0 {
		item.mtime = winTimeToFiletime(fi.ModTime())
	}
	return item, nil
}

func winValidateArchiveName(name string) error {
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("invalid source name")
	}
	if strings.ContainsAny(name, "/\\") || strings.ContainsRune(name, 0) {
		return fmt.Errorf("source name contains a path separator or NUL")
	}
	return nil
}

func winScanSourceTree(inputs []string) ([]winCreateItem, uint64, uint64, error) {
	var dirs, files []winCreateItem
	seen := make(map[string]bool)
	var add func(source, archivePath string, fi os.FileInfo) error
	add = func(source, archivePath string, fi os.FileInfo) error {
		if fi.Mode()&os.ModeSymlink != 0 || winInfoReparse(fi) {
			return fmt.Errorf("source contains a symbolic link or reparse point")
		}
		key := strings.ToLower(archivePath)
		if seen[key] {
			return fmt.Errorf("duplicate source path in archive")
		}
		seen[key] = true
		switch {
		case fi.IsDir():
			item, err := winNewCreateItem(source, archivePath, true, fi)
			if err != nil {
				return err
			}
			dirs = append(dirs, item)
			entries, err := os.ReadDir(source)
			if err != nil {
				return fmt.Errorf("can't read the source directory: %w", err)
			}
			for _, entry := range entries {
				name := entry.Name()
				if err := winValidateArchiveName(name); err != nil {
					return err
				}
				childSource := filepath.Join(source, name)
				childInfo, err := os.Lstat(childSource)
				if err != nil {
					return fmt.Errorf("can't read the source entry: %w", err)
				}
				if err := add(childSource, archivePath+"/"+name, childInfo); err != nil {
					return err
				}
			}
			return nil
		case fi.Mode().IsRegular():
			item, err := winNewCreateItem(source, archivePath, false, fi)
			if err != nil {
				return err
			}
			files = append(files, item)
			return nil
		default:
			return fmt.Errorf("source contains a special file")
		}
	}
	for _, input := range inputs {
		if input == "" {
			return nil, 0, 0, fmt.Errorf("input is required")
		}
		clean := filepath.Clean(input)
		base := filepath.Base(clean)
		if err := winValidateArchiveName(base); err != nil {
			return nil, 0, 0, fmt.Errorf("invalid input name")
		}
		fi, err := os.Lstat(input)
		if err != nil {
			return nil, 0, 0, fmt.Errorf("can't open the source path: %w", err)
		}
		if err := add(input, base, fi); err != nil {
			return nil, 0, 0, err
		}
	}
	if len(dirs)+len(files) == 0 {
		return nil, 0, 0, fmt.Errorf("no input items")
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].path < dirs[j].path })
	sort.Slice(files, func(i, j int) bool { return files[i].path < files[j].path })
	items := make([]winCreateItem, 0, len(dirs)+len(files))
	items = append(items, dirs...)
	items = append(items, files...)
	return items, uint64(len(files)), uint64(len(dirs)), nil
}

func winParseDecimalUint64(s string) (uint64, bool) {
	if s == "" {
		return 0, false
	}
	var n uint64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		d := uint64(c - '0')
		if n > (^uint64(0)-d)/10 {
			return 0, false
		}
		n = n*10 + d
	}
	return n, true
}

// winFillPropertyValue mirrors 7-Zip's SetProperties value conversion: empty
// values with +/- name suffixes are booleans, decimal values up to UInt32 are
// VT_UI4, larger decimal values are VT_UI8, and everything else is a BSTR.
func winFillPropertyValue(name, value string) (string, propVariant, error) {
	if value == "" {
		if strings.HasSuffix(name, "-") && len(name) > 1 {
			return name[:len(name)-1], propVariant{VT: 11, U0: 0}, nil
		}
		if strings.HasSuffix(name, "+") && len(name) > 1 {
			return name[:len(name)-1], propVariant{VT: 11, U0: 0xFFFF}, nil
		}
		return name, propVariant{}, nil
	}
	if n, ok := winParseDecimalUint64(value); ok {
		if n <= 0xFFFFFFFF {
			return name, propVariant{VT: 19, U0: n}, nil
		}
		return name, propVariant{VT: 21, U0: n}, nil
	}
	bstr, err := winSysAllocBSTR(value)
	if err != nil {
		return name, propVariant{}, err
	}
	return name, propVariant{VT: 8, U0: uint64(bstr)}, nil
}

func winApplyProperties(outArchive uintptr, props []Property) (uint32, string) {
	if len(props) == 0 {
		return winSOK, ""
	}
	for _, p := range props {
		if p.Name == "" {
			return winEInvalidArg, "property name is required"
		}
	}
	iid := winIIDISetProperties
	var setProps uintptr
	hr := winCallMethod(outArchive, vtblIUnknown, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&setProps)))
	runtime.KeepAlive(&iid)
	runtime.KeepAlive(&setProps)
	if hr != winSOK || setProps == 0 {
		return winENotImpl, "archive handler does not expose ISetProperties"
	}
	defer winComRelease(setProps)

	names := make([]string, len(props))
	vals := make([]propVariant, len(props))
	for i, p := range props {
		name, pv, err := winFillPropertyValue(p.Name, p.Value)
		if err != nil {
			for j := 0; j < i; j++ {
				if vals[j].VT == 8 {
					winClearProp(&vals[j])
				}
			}
			return winEOutOfMemory, "can't allocate a property string"
		}
		names[i] = name
		vals[i] = pv
	}
	u16 := make([][]uint16, len(names))
	namePtrs := make([]uintptr, len(names))
	for i, name := range names {
		buf, err := syscall.UTF16FromString(name)
		if err != nil {
			for j := 0; j < len(vals); j++ {
				if vals[j].VT == 8 {
					winClearProp(&vals[j])
				}
			}
			return winEInvalidArg, "invalid property name"
		}
		u16[i] = buf
		namePtrs[i] = uintptr(unsafe.Pointer(&buf[0]))
	}
	hr = winCallMethod(setProps, vtblISetProperties,
		uintptr(unsafe.Pointer(&namePtrs[0])),
		uintptr(unsafe.Pointer(&vals[0])),
		uintptr(len(props)))
	runtime.KeepAlive(namePtrs)
	runtime.KeepAlive(u16)
	runtime.KeepAlive(vals)
	for i := range vals {
		if vals[i].VT == 8 {
			winClearProp(&vals[i])
		}
	}
	if hr != winSOK {
		return hr, fmt.Sprintf("SetProperties failed (HRESULT 0x%08X)", hr)
	}
	return winSOK, ""
}

func winStatusForCreateHR(hr uint32) Status {
	switch hr {
	case winSOK:
		return StatusOK
	case winEAbort:
		return StatusCancelled
	case winENotImpl:
		return StatusUnsupported
	case winEOutOfMemory:
		return StatusOutOfMemory
	default:
		status := winStatusFromHRESULT(hr)
		if status == StatusNotAnArchive || status == StatusOK {
			status = StatusFailed
		}
		return status
	}
}

func winCreateFailureMessage(hr uint32) string {
	switch hr {
	case winEOutOfMemory:
		return "Out of memory"
	case winENotImpl:
		return "NanaZip doesn't support this creation request"
	case winEAbort:
		return "Cancelled"
	default:
		return fmt.Sprintf("Creating the archive failed (HRESULT 0x%08X)", hr)
	}
}

func (b *winComBackend) winCreateFormat(name string) (*winFormat, error) {
	if name == "" {
		return nil, &OpenError{Status: StatusUnsupported, Message: "format is required"}
	}
	var found *winFormat
	for i := range b.formats {
		if b.formats[i].name == name {
			found = &b.formats[i]
			break
		}
	}
	if found == nil || !found.update {
		return nil, &OpenError{Status: StatusUnsupported, Message: "NanaZip can't create archives of this format"}
	}
	if found.name != "7z" && found.name != "zip" {
		return nil, &OpenError{Status: StatusUnsupported, Message: "Windows staged creation supports 7z and zip in this unit"}
	}
	return found, nil
}

func (b *winComBackend) createToStage(archiveName string, opts CreateOptions, bridge Bridge, output OutputBridge) (Result, error) {
	if err := b.ready(); err != nil {
		return Result{}, err
	}
	displayName := archiveName
	if displayName == "" {
		displayName = "archive"
	}
	failPreflight := func(status Status, message string) (Result, error) {
		winBridgeFailure(bridge, displayName, message)
		return Result{Status: status, FailureCount: 1}, nil
	}
	if !b.writeEnabled {
		return failPreflight(StatusUnsupported, "Windows COM adapter was started with a read-only manifest; staged creation is unavailable")
	}
	if output == nil {
		return failPreflight(StatusUnsupported, "staged output is unavailable")
	}
	format, err := b.winCreateFormat(opts.Format)
	if err != nil {
		var oe *OpenError
		if errors.As(err, &oe) {
			return failPreflight(oe.Status, oe.Message)
		}
		return failPreflight(StatusUnsupported, err.Error())
	}
	if len(opts.Inputs) == 0 {
		return failPreflight(StatusFailed, "missing create options or inputs")
	}
	items, files, folders, err := winScanSourceTree(opts.Inputs)
	if err != nil {
		return failPreflight(StatusFailed, err.Error())
	}
	if len(items) == 0 {
		return failPreflight(StatusFailed, "no input items")
	}

	cls := format.classID
	iid := winIIDIOutArchive
	var outArchive uintptr
	hr := winCallExport(b.exports.createObject, uintptr(unsafe.Pointer(&cls)), uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&outArchive)))
	runtime.KeepAlive(&cls)
	runtime.KeepAlive(&iid)
	runtime.KeepAlive(&outArchive)
	if hr != winSOK || outArchive == 0 {
		return failPreflight(StatusFailed, "can't create an archive handler for "+format.name)
	}
	defer winComRelease(outArchive)

	if phr, pmsg := winApplyProperties(outArchive, opts.Props); phr != winSOK {
		return failPreflight(winStatusForCreateHR(phr), pmsg)
	}

	st := &winUpdateState{
		bridge: bridge, output: output, archiveName: displayName,
		items: items, fileCount: files, folderCount: folders,
	}
	if opts.Password != nil {
		st.hasPassword = true
		st.password = *opts.Password
	}
	defer st.clearPassword()
	cb := winNewUpdateObj(bridge, st)
	defer winComRelease(cb)

	if err := output.BeginItem(0, OutputKindFile, ""); err != nil {
		return failPreflight(StatusFailed, "can't open the staged archive: "+err.Error())
	}
	outStream := winNewCreateOutObj(st)
	hr = winCallMethod(outArchive, vtblOutArchiveUpdateItems, outStream, uintptr(len(items)), cb)
	runtime.KeepAlive(items)
	winComRelease(outStream)
	st.report(true)

	cancelled, failures := func() (bool, uint64) {
		_, _, failures, cancelled := st.counts()
		return cancelled, failures
	}()
	if cancelled || hr == winEAbort {
		output.AbortItem(0)
		return Result{Status: StatusCancelled, FileCount: files, FolderCount: folders, FailureCount: failures}, nil
	}
	if hr != winSOK || failures > 0 {
		output.AbortItem(0)
		status := winStatusForCreateHR(hr)
		if hr == winSOK {
			status = StatusFailed
		}
		if failures == 0 {
			st.fail(displayName, winCreateFailureMessage(hr))
			failures = 1
		}
		return Result{Status: status, FileCount: files, FolderCount: folders, FailureCount: failures}, nil
	}
	if err := output.EndItem(0); err != nil {
		output.AbortItem(0)
		st.fail(displayName, "Can't finish the staged archive: "+err.Error())
		return Result{Status: StatusFailed, FileCount: files, FolderCount: folders, FailureCount: failures + 1}, nil
	}
	return Result{Status: StatusOK, FileCount: files, FolderCount: folders, FailureCount: 0}, nil
}

var (
	cbUpdateSetTotal           uintptr
	cbUpdateSetCompleted       uintptr
	cbUpdateGetUpdateItemInfo  uintptr
	cbUpdateGetProperty        uintptr
	cbUpdateGetStream          uintptr
	cbUpdateSetOperationResult uintptr
	cbCryptoGetPassword2       uintptr
	cbCreateOutWrite           uintptr
	cbCreateOutSeek            uintptr
	cbCreateOutSetSize         uintptr
)

func init() {
	// Callback values are created after package initializers so their Go
	// functions may reference the vtable globals initialized on first use.
	cbUpdateSetTotal = syscall.NewCallback(updateSetTotal)
	cbUpdateSetCompleted = syscall.NewCallback(updateSetCompleted)
	cbUpdateGetUpdateItemInfo = syscall.NewCallback(updateGetUpdateItemInfo)
	cbUpdateGetProperty = syscall.NewCallback(updateGetProperty)
	cbUpdateGetStream = syscall.NewCallback(updateGetStream)
	cbUpdateSetOperationResult = syscall.NewCallback(updateSetOperationResult)
	cbCryptoGetPassword2 = syscall.NewCallback(updateCryptoGetTextPassword2)
	cbCreateOutWrite = syscall.NewCallback(createOutWrite)
	cbCreateOutSeek = syscall.NewCallback(createOutSeek)
	cbCreateOutSetSize = syscall.NewCallback(createOutSetSize)
}
