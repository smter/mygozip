//go:build windows

package main

import (
	"fmt"
	"runtime"
	"sort"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// winApprovedExtractState drives the approved extraction callback. The worker
// validates the approved index/path/kind/link-target map in stageOutput; this
// state only ever writes through OutputBridge, so the engine never sees a
// destination path or a filesystem handle of its own.
type winApprovedExtractState struct {
	mu           sync.Mutex
	bridge       Bridge
	password     *winPasswordCache
	archive      uintptr
	paths        []string
	isDirs       []bool
	output       OutputBridge
	total        uint64
	completed    uint64
	currentPath  string
	lastReport   time.Time
	reported     bool
	cancelled    bool
	sawWrong     bool
	failureCount uint64
	fileCount    uint64
	folderCount  uint64
	activeKind   winApprovedActiveKind
	activeIndex  uint32
	activeFailed bool
}

type winApprovedActiveKind uint8

const (
	winActiveNone winApprovedActiveKind = iota
	winActiveFile
	winActiveDir
)

func winNewApprovedExtractObj(bridge Bridge, cache *winPasswordCache, archive uintptr, paths []string, isDirs []bool, output OutputBridge) (uintptr, *winApprovedExtractState) {
	winInitVtables()
	p, obj := winNewObject(winKindApprovedExtract, winApprovedExtractVtbl, winCryptoVtbl)
	st := &winApprovedExtractState{
		bridge: bridge, password: cache, archive: archive,
		paths: paths, isDirs: isDirs, output: output,
	}
	obj.approved = st
	return p, st
}

func winNewApprovedStreamObj(st *winApprovedExtractState, index uint32) uintptr {
	winInitVtables()
	p, obj := winNewObject(winKindExtractOut, winExtractOutVtbl, 0)
	obj.approved = st
	obj.streamIndex = index
	return p
}

func (st *winApprovedExtractState) fillPasswordBSTR(out uintptr) uintptr {
	if out == 0 {
		return winEPointer
	}
	*(*uintptr)(winPtr(out)) = 0
	st.mu.Lock()
	cancelled := st.cancelled
	cache := st.password
	st.mu.Unlock()
	if cancelled {
		return winEAbort
	}
	rc := winFillPasswordBSTR(out, cache)
	if rc == winEAbort {
		st.mu.Lock()
		st.cancelled = true
		st.mu.Unlock()
	}
	return rc
}

func (st *winApprovedExtractState) report(force bool) bool {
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

func (st *winApprovedExtractState) countFailure(path, message string) {
	if path == "" {
		st.mu.Lock()
		path = st.currentPath
		st.mu.Unlock()
	}
	st.mu.Lock()
	st.failureCount++
	st.mu.Unlock()
	winBridgeFailure(st.bridge, path, message)
}

func (st *winApprovedExtractState) markWrongPassword() {
	st.mu.Lock()
	st.sawWrong = true
	st.mu.Unlock()
}

func approvedSetTotal(this, total uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.approved == nil {
		return winEFail
	}
	obj.approved.mu.Lock()
	obj.approved.total = uint64(total)
	obj.approved.mu.Unlock()
	return winSOK
}

func approvedSetCompleted(this, completedPtr uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.approved == nil {
		return winEFail
	}
	completed := winReadPtrU64(completedPtr)
	st := obj.approved
	st.mu.Lock()
	st.completed = completed
	st.mu.Unlock()
	if !st.report(false) {
		return winEAbort
	}
	return winSOK
}

func approvedPrepareOperation(this, askMode uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.approved == nil {
		return winEFail
	}
	st := obj.approved
	_ = askMode
	if !st.report(false) {
		return winEAbort
	}
	return winSOK
}

// finishPendingDir completes a directory item for formats that move on without
// calling SetOperationResult. It is only called after the engine has started
// the next item or returned success, so the directory was accepted.
func (st *winApprovedExtractState) finishPendingDir() error {
	st.mu.Lock()
	if st.activeKind != winActiveDir {
		st.mu.Unlock()
		return nil
	}
	idx := st.activeIndex
	path := st.currentPath
	st.activeKind = winActiveNone
	output := st.output
	st.mu.Unlock()
	if err := output.EndItem(idx); err != nil {
		st.countFailure(path, "Can't create the staged directory: "+err.Error())
		return err
	}
	st.mu.Lock()
	st.folderCount++
	st.mu.Unlock()
	return nil
}

func approvedGetStream(this, index, outStream, askMode uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.approved == nil {
		return winEFail
	}
	if outStream == 0 {
		return winEPointer
	}
	*(*uintptr)(winPtr(outStream)) = 0
	st := obj.approved
	idx := uint32(index)

	st.mu.Lock()
	if st.cancelled {
		st.mu.Unlock()
		return winEAbort
	}
	prevKind := st.activeKind
	prevIdx := st.activeIndex
	prevPath := st.currentPath
	st.activeFailed = false
	st.mu.Unlock()

	if prevKind == winActiveFile {
		// A file did not receive its operation result before the next item.
		// Abort it; the extraction is already inconsistent.
		st.mu.Lock()
		st.activeKind = winActiveNone
		st.activeFailed = true
		st.failureCount++
		st.mu.Unlock()
		st.output.AbortItem(prevIdx)
		winBridgeFailure(st.bridge, prevPath, "Extraction of the file was interrupted")
		return winEFail
	}
	if prevKind == winActiveDir {
		if err := st.finishPendingDir(); err != nil {
			st.mu.Lock()
			st.activeFailed = true
			st.mu.Unlock()
			return winEFail
		}
	}

	if int(idx) >= len(st.paths) || int(idx) >= len(st.isDirs) {
		st.countFailure("", "archive item index is out of range")
		return winEInvalidArg
	}
	path := st.paths[idx]
	isDir := st.isDirs[idx]
	st.mu.Lock()
	st.currentPath = path
	st.mu.Unlock()

	if askMode != uintptr(winAskExtract) {
		if !st.report(false) {
			return winEAbort
		}
		return winSOK
	}

	if !st.report(false) {
		return winEAbort
	}

	st.mu.Lock()
	if st.cancelled {
		st.mu.Unlock()
		return winEAbort
	}
	st.activeFailed = false
	st.mu.Unlock()

	if v, ok := winItemProp(st.archive, idx, winKpidHardLink); ok && v.vt == 8 && v.str != "" {
		st.mu.Lock()
		st.failureCount++
		st.activeFailed = true
		st.mu.Unlock()
		winBridgeFailure(st.bridge, path, "Hard links are not supported by the staged output adapter")
		return winEFail
	}
	symlinkTarget := ""
	if v, ok := winItemProp(st.archive, idx, winKpidSymLink); ok && v.vt == 8 && v.str != "" {
		symlinkTarget = winNormalizeArchivePath(v.str)
	}
	kind := OutputKindFile
	switch {
	case symlinkTarget != "":
		kind = OutputKindSymlink
	case isDir:
		kind = OutputKindDirectory
	}
	if err := st.output.BeginItem(idx, kind, symlinkTarget); err != nil {
		st.mu.Lock()
		st.failureCount++
		st.activeFailed = true
		st.mu.Unlock()
		winBridgeFailure(st.bridge, path, "Can't prepare the staged output item: "+err.Error())
		return winEFail
	}

	st.mu.Lock()
	if st.cancelled {
		st.activeFailed = true
		st.mu.Unlock()
		st.output.AbortItem(idx)
		return winEAbort
	}
	st.activeIndex = idx
	st.mu.Unlock()

	switch kind {
	case OutputKindDirectory:
		st.mu.Lock()
		st.activeKind = winActiveDir
		st.mu.Unlock()
		return winSOK
	case OutputKindSymlink:
		// Formats such as tar finish symlinks inside GetStream and never call
		// SetOperationResult. Windows SafeFS does not implement symlink
		// creation, so EndItem denies it; no target-path write can occur.
		if err := st.output.EndItem(idx); err != nil {
			st.mu.Lock()
			st.activeKind = winActiveNone
			st.failureCount++
			st.activeFailed = true
			st.mu.Unlock()
			winBridgeFailure(st.bridge, path, "Can't create the staged link: "+err.Error())
			return winEFail
		}
		st.mu.Lock()
		st.fileCount++
		st.mu.Unlock()
		return winSOK
	default:
		stream := winNewApprovedStreamObj(st, idx)
		st.mu.Lock()
		st.activeKind = winActiveFile
		st.mu.Unlock()
		*(*uintptr)(winPtr(outStream)) = stream
		return winSOK
	}
}

func approvedSetOperationResult(this, opRes uintptr) uintptr {
	obj := winObjLookup(this)
	if obj == nil || obj.approved == nil {
		return winEFail
	}
	st := obj.approved
	code := int32(uint32(opRes))

	st.mu.Lock()
	if st.cancelled {
		kind := st.activeKind
		idx := st.activeIndex
		st.activeKind = winActiveNone
		st.mu.Unlock()
		if kind != winActiveNone {
			st.output.AbortItem(idx)
		}
		return winEAbort
	}
	if st.activeFailed {
		st.activeFailed = false
		st.activeKind = winActiveNone
		st.mu.Unlock()
		return winSOK
	}
	kind := st.activeKind
	idx := st.activeIndex
	path := st.currentPath
	st.activeKind = winActiveNone
	st.mu.Unlock()

	if kind == winActiveDir {
		if code == 0 {
			if err := st.output.EndItem(idx); err != nil {
				st.countFailure(path, "Can't create the staged directory: "+err.Error())
			} else {
				st.mu.Lock()
				st.folderCount++
				st.mu.Unlock()
			}
		} else {
			st.output.AbortItem(idx)
			msg := winOperationResultMessage(code)
			winBridgeFailure(st.bridge, path, msg)
			st.mu.Lock()
			st.failureCount++
			st.mu.Unlock()
		}
		return winSOK
	}
	if kind == winActiveFile {
		if code == 0 {
			if err := st.output.EndItem(idx); err != nil {
				st.countFailure(path, "Can't finish the staged file: "+err.Error())
			} else {
				st.mu.Lock()
				st.fileCount++
				st.mu.Unlock()
			}
		} else {
			st.output.AbortItem(idx)
			if encryptedItem(st.archive, idx) {
				st.markWrongPassword()
			}
			msg := winOperationResultMessage(code)
			st.countFailure(path, msg)
		}
		return winSOK
	}
	if code != 0 {
		if encryptedItem(st.archive, idx) {
			st.markWrongPassword()
		}
		st.countFailure(path, winOperationResultMessage(code))
	}
	return winSOK
}

func encryptedItem(archive uintptr, idx uint32) bool {
	if v, ok := winItemProp(archive, idx, winKpidEncrypted); ok {
		return winBoolProp(v)
	}
	return false
}

func extractOutWrite(this, data, size, processed uintptr) uintptr {
	if processed != 0 {
		*(*uint32)(winPtr(processed)) = 0
	}
	obj := winObjLookup(this)
	if obj == nil || obj.approved == nil {
		return winEFail
	}
	n := uint32(size)
	if data == 0 || n == 0 {
		return winSOK
	}
	st := obj.approved
	idx := obj.streamIndex
	st.mu.Lock()
	if st.cancelled {
		st.mu.Unlock()
		return winEAbort
	}
	if st.activeKind != winActiveFile || st.activeIndex != idx {
		st.mu.Unlock()
		return winEFail
	}
	st.mu.Unlock()
	buf := unsafe.Slice((*byte)(winPtr(data)), int(n))
	if err := st.output.WriteItem(buf); err != nil {
		path := ""
		st.mu.Lock()
		path = st.currentPath
		st.activeKind = winActiveNone
		st.activeFailed = true
		st.failureCount++
		st.mu.Unlock()
		st.output.AbortItem(idx)
		winBridgeFailure(st.bridge, path, "Can't write the staged file: "+err.Error())
		return winEFail
	}
	if processed != 0 {
		*(*uint32)(winPtr(processed)) = n
	}
	return winSOK
}

func (st *winApprovedExtractState) finalize(hr uint32) {
	st.mu.Lock()
	cancelled := st.cancelled
	kind := st.activeKind
	idx := st.activeIndex
	path := st.currentPath
	failed := st.activeFailed
	st.activeKind = winActiveNone
	st.activeFailed = false
	st.mu.Unlock()

	if kind == winActiveDir {
		if hr == winSOK && !cancelled {
			if err := st.output.EndItem(idx); err != nil {
				st.countFailure(path, "Can't create the staged directory: "+err.Error())
			} else {
				st.mu.Lock()
				st.folderCount++
				st.mu.Unlock()
			}
		} else {
			st.output.AbortItem(idx)
		}
	} else if kind == winActiveFile {
		st.output.AbortItem(idx)
		if !failed && !cancelled {
			st.countFailure(path, "Extraction of the item was interrupted")
		}
	}

	st.report(true)
	st.mu.Lock()
	sawWrong := st.sawWrong
	failures := st.failureCount
	cancelled = st.cancelled
	st.mu.Unlock()
	if hr != winSOK && hr != winEAbort && !cancelled && !sawWrong && failures == 0 {
		st.countFailure("", fmt.Sprintf("Extraction failed (HRESULT 0x%08X)", hr))
	}
}

func (st *winApprovedExtractState) result(hr uint32) Result {
	st.mu.Lock()
	defer st.mu.Unlock()
	res := Result{Status: StatusOK, FileCount: st.fileCount, FolderCount: st.folderCount, FailureCount: st.failureCount}
	switch {
	case st.cancelled || hr == winEAbort:
		res.Status = StatusCancelled
	case hr == winSFalse:
		res.Status = StatusFailed
	case hr != winSOK:
		status := winStatusFromHRESULT(hr)
		if status == StatusNotAnArchive || status == StatusOK {
			status = StatusFailed
		}
		res.Status = status
	case st.sawWrong:
		res.Status = StatusWrongPassword
	case st.failureCount > 0:
		res.Status = StatusFailed
	}
	return res
}

// extractApproved implements the optional approvedExtractor seam. All output
// goes through the worker's approved map and inherited stage bridge; indices
// are range-checked before any output callback runs.
func (b *winComBackend) extractApproved(path string, indices []uint32, bridge Bridge, output OutputBridge) (Result, error) {
	if err := b.ready(); err != nil {
		return Result{}, err
	}
	if !b.writeEnabled {
		return Result{}, &OpenError{Status: StatusUnsupported, Message: "Windows COM adapter was started with a read-only manifest; approved extraction is unavailable"}
	}
	if output == nil {
		return Result{}, &OpenError{Status: StatusUnsupported, Message: "staged output is unavailable"}
	}
	sess, err := b.openBest(path, bridge)
	if err != nil {
		return Result{}, err
	}
	defer sess.close()

	ordered := append([]uint32(nil), indices...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })
	unique := ordered[:0]
	for _, idx := range ordered {
		if len(unique) == 0 || unique[len(unique)-1] != idx {
			unique = append(unique, idx)
		}
	}
	if len(unique) == 0 {
		return Result{Status: StatusOK}, nil
	}

	n, err := winArchiveItemCount(sess.archive)
	if err != nil {
		return Result{}, &OpenError{Status: StatusFailed, Message: err.Error()}
	}
	for _, idx := range unique {
		if idx >= n {
			winBridgeFailure(bridge, "", "approved archive item index is out of range")
			return Result{Status: StatusFailed, FailureCount: 1}, nil
		}
	}
	paths, isDirs, err := winReadItemNames(sess.archive)
	if err != nil {
		return Result{}, &OpenError{Status: StatusFailed, Message: err.Error()}
	}
	cb, state := winNewApprovedExtractObj(bridge, sess.cache, sess.archive, paths, isDirs, output)
	idxPtr := uintptr(unsafe.Pointer(&unique[0]))
	hr := winCallMethod(sess.archive, vtblInArchiveExtract, idxPtr, uintptr(len(unique)), 0, cb)
	runtime.KeepAlive(unique)
	state.finalize(hr)
	winComRelease(cb)
	return state.result(hr), nil
}

var (
	cbApprovedSetTotal           uintptr
	cbApprovedSetCompleted       uintptr
	cbApprovedGetStream          uintptr
	cbApprovedPrepareOperation   uintptr
	cbApprovedSetOperationResult uintptr
	cbExtractOutWrite            uintptr
)

func init() {
	// Callback values are created after package initializers so their Go
	// functions may reference the vtable globals initialized on first use.
	cbApprovedSetTotal = syscall.NewCallback(approvedSetTotal)
	cbApprovedSetCompleted = syscall.NewCallback(approvedSetCompleted)
	cbApprovedGetStream = syscall.NewCallback(approvedGetStream)
	cbApprovedPrepareOperation = syscall.NewCallback(approvedPrepareOperation)
	cbApprovedSetOperationResult = syscall.NewCallback(approvedSetOperationResult)
	cbExtractOutWrite = syscall.NewCallback(extractOutWrite)
}
