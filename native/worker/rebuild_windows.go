//go:build windows

package main

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// ---- Windows rebuild COM callbacks --------------------------------------

type winRebuildStream struct {
	mu     sync.Mutex
	st     *winRebuildState
	handle uint64
}

type winRebuildState struct {
	mu          sync.Mutex
	bridge      Bridge
	crypto      *winUpdateState
	out         *winUpdateState
	archiveName string
	plan        RebuildPlan
	oldArchive  uintptr
	spool       *rebuildSpool
	freshOut    bool
	total       uint64
	completed   uint64
	currentPath string
	lastReport  time.Time
	reported    bool
	cancelled   bool
	failures    uint64
	fileCount   uint64
	folderCount uint64
}

var (
	winRebuildMu      sync.Mutex
	winRebuildStates  = map[uintptr]*winRebuildState{}
	winRebuildStreams = map[uintptr]*winRebuildStream{}
	winRebuildVtbl    uintptr
	winRebuildSpVtbl  uintptr
)

var (
	cbRebuildSetTotal           uintptr
	cbRebuildSetCompleted       uintptr
	cbRebuildGetUpdateItemInfo  uintptr
	cbRebuildGetProperty        uintptr
	cbRebuildGetStream          uintptr
	cbRebuildSetOperationResult uintptr
	cbRebuildStreamRelease      uintptr
	cbRebuildStreamRead         uintptr
	cbRebuildStreamSeek         uintptr
)

func init() {
	cbRebuildSetTotal = syscall.NewCallback(rebuildSetTotal)
	cbRebuildSetCompleted = syscall.NewCallback(rebuildSetCompleted)
	cbRebuildGetUpdateItemInfo = syscall.NewCallback(rebuildGetUpdateItemInfo)
	cbRebuildGetProperty = syscall.NewCallback(rebuildGetProperty)
	cbRebuildGetStream = syscall.NewCallback(rebuildGetStream)
	cbRebuildSetOperationResult = syscall.NewCallback(rebuildSetOperationResult)
	cbRebuildStreamRelease = syscall.NewCallback(rebuildStreamRelease)
	cbRebuildStreamRead = syscall.NewCallback(rebuildStreamRead)
	cbRebuildStreamSeek = syscall.NewCallback(rebuildStreamSeek)
}

func winInitRebuildVtables() {
	winRebuildMu.Lock()
	defer winRebuildMu.Unlock()
	if winRebuildVtbl != 0 {
		return
	}
	winInitVtables()
	winRebuildVtbl = winMakeVtable(cbStreamQI, cbCommonAddRef, cbCommonRelease,
		cbRebuildSetTotal, cbRebuildSetCompleted, cbRebuildGetUpdateItemInfo,
		cbRebuildGetProperty, cbRebuildGetStream, cbRebuildSetOperationResult)
	winRebuildSpVtbl = winMakeVtable(cbStreamQI, cbCommonAddRef, cbRebuildStreamRelease,
		cbRebuildStreamRead, cbRebuildStreamSeek)
}

func winRebuildStateFor(this uintptr) *winRebuildState {
	winRebuildMu.Lock()
	st := winRebuildStates[this]
	winRebuildMu.Unlock()
	return st
}

func (st *winRebuildState) markCancelled() {
	st.mu.Lock()
	if st.cancelled {
		st.mu.Unlock()
		return
	}
	st.cancelled = true
	st.mu.Unlock()
	for _, aux := range []*winUpdateState{st.crypto, st.out} {
		if aux != nil {
			aux.mu.Lock()
			aux.cancelled = true
			aux.mu.Unlock()
		}
	}
}

func (st *winRebuildState) isCancelled() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.cancelled
}

func (st *winRebuildState) report(force bool) bool {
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
		st.markCancelled()
		return false
	}
	return true
}

func (st *winRebuildState) fail(path, message string) {
	if path == "" {
		path = st.archiveName
	}
	st.mu.Lock()
	st.failures++
	st.mu.Unlock()
	winBridgeFailure(st.bridge, path, message)
}

func (st *winRebuildState) counts() (uint64, uint64, uint64, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.fileCount, st.folderCount, st.failures, st.cancelled
}

func (st *winRebuildState) closeStreams() {
	winRebuildMu.Lock()
	var handles []uint64
	for p, sp := range winRebuildStreams {
		if sp.st == st {
			delete(winRebuildStreams, p)
			handles = append(handles, sp.handle)
		}
	}
	winRebuildMu.Unlock()
	for _, h := range handles {
		st.spool.closeHandle(h)
	}
}

func rebuildSetTotal(this, total uintptr) uintptr {
	st := winRebuildStateFor(this)
	if st == nil {
		return winEFail
	}
	st.mu.Lock()
	st.total = uint64(total)
	st.mu.Unlock()
	return winSOK
}

func rebuildSetCompleted(this, completedPtr uintptr) uintptr {
	st := winRebuildStateFor(this)
	if st == nil {
		return winEFail
	}
	completed := winReadPtrU64(completedPtr)
	st.mu.Lock()
	st.completed = completed
	st.mu.Unlock()
	if !st.report(false) {
		return winEAbort
	}
	return winSOK
}

func rebuildGetUpdateItemInfo(this, index, newData, newProps, indexInArchive uintptr) uintptr {
	st := winRebuildStateFor(this)
	if st == nil {
		return winEFail
	}
	idx := int(uint32(index))
	if idx < 0 || idx >= len(st.plan.Items) {
		return winEInvalidArg
	}
	item := st.plan.Items[idx]
	if newData != 0 {
		*(*int32)(winPtr(newData)) = 1
	}
	if newProps != 0 {
		*(*int32)(winPtr(newProps)) = 1
	}
	if indexInArchive != 0 {
		if st.freshOut {
			*(*uint32)(winPtr(indexInArchive)) = 0xFFFFFFFF
		} else {
			*(*uint32)(winPtr(indexInArchive)) = item.SourceIndex
		}
	}
	return winSOK
}

func rebuildGetProperty(this, index, propID, value uintptr) uintptr {
	st := winRebuildStateFor(this)
	if st == nil {
		return winEFail
	}
	if value == 0 {
		return winEPointer
	}
	pv := (*propVariant)(winPtr(value))
	winResetProp(pv)
	idx := int(uint32(index))
	if idx < 0 || idx >= len(st.plan.Items) {
		return winEInvalidArg
	}
	item := st.plan.Items[idx]
	if uint32(propID) == winKpidPath {
		if err := winSetPropBSTR(pv, item.Path); err != nil {
			return winEOutOfMemory
		}
		runtime.KeepAlive(pv)
		return winSOK
	}
	hr := winCallMethod(st.oldArchive, vtblInArchiveGetProperty,
		uintptr(item.SourceIndex), propID, value)
	runtime.KeepAlive(pv)
	return uintptr(hr)
}

func rebuildGetStream(this, index, inStream uintptr) uintptr {
	st := winRebuildStateFor(this)
	if st == nil {
		return winEFail
	}
	if inStream == 0 {
		return winEPointer
	}
	*(*uintptr)(winPtr(inStream)) = 0
	idx := int(uint32(index))
	if idx < 0 || idx >= len(st.plan.Items) {
		return winEInvalidArg
	}
	item := st.plan.Items[idx]
	// Re-check the old handler's kind (and anti flag) so a changed archive
	// cannot turn a planned file into a directory or an anti-item.
	if v, ok := winItemProp(st.oldArchive, item.SourceIndex, winKpidIsDir); !ok || winBoolProp(v) != item.IsDir {
		st.fail(item.Path, "The source archive item kind no longer matches the rebuild plan")
		return winEFail
	}
	if !item.IsDir {
		if v, ok := winItemProp(st.oldArchive, item.SourceIndex, winKpidIsAnti); ok && winBoolProp(v) {
			st.fail(item.Path, "Anti items are not supported by rebuild")
			return winEFail
		}
	}
	st.mu.Lock()
	st.currentPath = item.Path
	cancelled := st.cancelled
	st.mu.Unlock()
	if cancelled {
		return winEAbort
	}
	if !st.report(false) {
		return winEAbort
	}
	if item.IsDir {
		return winSOK
	}
	handle, err := st.spool.openRead(item.SourceIndex)
	if err != nil {
		st.fail(item.Path, "Can't read the rebuild spool: "+err.Error())
		return winEFail
	}
	sp := &winRebuildStream{st: st, handle: handle}
	winInitRebuildVtables()
	p, obj := winNewObject(winKindStream, winRebuildSpVtbl, 0)
	_ = obj
	winRebuildMu.Lock()
	winRebuildStreams[p] = sp
	winRebuildMu.Unlock()
	*(*uintptr)(winPtr(inStream)) = p
	return winSOK
}

func rebuildSetOperationResult(this, opRes uintptr) uintptr {
	st := winRebuildStateFor(this)
	if st == nil {
		return winEFail
	}
	if st.isCancelled() {
		return winEAbort
	}
	code := int32(uint32(opRes))
	if code != 0 {
		st.mu.Lock()
		path := st.currentPath
		st.mu.Unlock()
		st.fail(path, fmt.Sprintf("Rebuilding the archive failed (item result %d)", code))
	}
	return winSOK
}

func rebuildStreamFor(this uintptr) *winRebuildStream {
	winRebuildMu.Lock()
	sp := winRebuildStreams[this]
	winRebuildMu.Unlock()
	return sp
}

func rebuildStreamRelease(this uintptr) uintptr {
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
	primary := obj.primary
	winObjMu.Unlock()
	winRebuildMu.Lock()
	sp := winRebuildStreams[primary]
	delete(winRebuildStreams, primary)
	winRebuildMu.Unlock()
	if sp != nil {
		sp.st.spool.closeHandle(sp.handle)
	}
	for _, h := range headers {
		winHeapFree(h)
	}
	return 0
}

func rebuildStreamRead(this, data, size, processed uintptr) uintptr {
	if processed != 0 {
		*(*uint32)(winPtr(processed)) = 0
	}
	sp := rebuildStreamFor(this)
	if sp == nil {
		return winEFail
	}
	n := uint32(size)
	if data == 0 || n == 0 {
		return winSOK
	}
	buf := unsafe.Slice((*byte)(winPtr(data)), int(n))
	sp.mu.Lock()
	nr, err := sp.st.spool.readHandle(sp.handle, buf)
	sp.mu.Unlock()
	if nr > 0 && processed != 0 {
		*(*uint32)(winPtr(processed)) = uint32(nr)
	}
	if err != nil {
		return winEFail
	}
	return winSOK
}

func rebuildStreamSeek(this, offset, origin, newPos uintptr) uintptr {
	sp := rebuildStreamFor(this)
	if sp == nil {
		return winEFail
	}
	whence := uint32(origin)
	if whence > 2 {
		return winStgEInvalidFunction
	}
	sp.mu.Lock()
	pos, err := sp.st.spool.seekHandle(sp.handle, int64(offset), int(whence))
	sp.mu.Unlock()
	if err != nil {
		return winEFail
	}
	if newPos != 0 {
		*(*uint64)(winPtr(newPos)) = uint64(pos)
	}
	return winSOK
}

func winNewRebuildCallback(st *winRebuildState, crypto *winUpdateState) uintptr {
	winInitRebuildVtables()
	p, obj := winNewObject(winKindUpdate, winRebuildVtbl, winCryptoVtbl)
	c2 := winHeapAlloc(unsafe.Sizeof(uintptr(0)))
	*(*uintptr)(winPtr(c2)) = winCrypto2Vtbl
	obj.headers = append(obj.headers, c2)
	winRegisterObject(c2, obj)
	obj.update = crypto
	winRebuildMu.Lock()
	winRebuildStates[p] = st
	winRebuildMu.Unlock()
	return p
}

func winHasRebuildProp(props []Property, name string) bool {
	for _, p := range props {
		if strings.EqualFold(p.Name, name) {
			return true
		}
	}
	return false
}

// rebuildToStage implements StagedRebuilder on Windows. Old payloads are
// decoded through the approved extraction callback into the worker's numeric
// spool; the complete new archive is then written through IOutArchive with
// newData/newProps for every item. 7z uses a fresh out-handler (so old header
// encryption/password state cannot leak into mode none); ZIP QIs the opened
// handler (so the root archive comment and AES detection stay intact).
func (b *winComBackend) rebuildToStage(archiveName string, opts RebuildOptions, bridge Bridge, spool *rebuildSpool, output OutputBridge) (Result, error) {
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
		return failPreflight(StatusUnsupported, "Windows COM adapter was started with a read-only manifest; staged rebuild is unavailable")
	}
	if output == nil || spool == nil {
		return failPreflight(StatusUnsupported, "staged output is unavailable")
	}
	format, ferr := b.winCreateFormat(opts.Format)
	if ferr != nil {
		var oe *OpenError
		if errors.As(ferr, &oe) {
			return failPreflight(oe.Status, oe.Message)
		}
		return failPreflight(StatusUnsupported, ferr.Error())
	}
	if opts.SourcePath == "" {
		return failPreflight(StatusFailed, "missing rebuild source")
	}
	mode := opts.PasswordMode
	if mode == "" {
		mode = rebuildPasswordKeep
	}
	if mode != rebuildPasswordKeep && mode != rebuildPasswordNone && mode != rebuildPasswordSet {
		return failPreflight(StatusFailed, "unknown rebuild password mode")
	}
	if mode != rebuildPasswordSet && opts.NewPassword != nil {
		return failPreflight(StatusFailed, "A new password is only valid with password mode set")
	}
	if len(opts.Plan.Items) > 0 && opts.Plan.Items == nil {
		return failPreflight(StatusFailed, "rebuild items are missing")
	}
	sess, err := b.openBest(opts.SourcePath, bridge)
	if err != nil {
		return Result{}, err
	}
	defer sess.close()
	if sess.format == nil || sess.format.name != format.name {
		return failPreflight(StatusUnsupported, "the source archive format does not match the requested format")
	}
	oldItems, _, rerr := winReadOldItems(sess.archive)
	if rerr != nil {
		return failPreflight(StatusFailed, rerr.Error())
	}
	if uint32(len(oldItems)) != opts.Plan.OldItemCount {
		return failPreflight(StatusFailed, "The source archive item count no longer matches the rebuild plan")
	}
	is7z := format.name == "7z"
	isZip := format.name == "zip"
	headerAsked := sess.cache != nil && sess.cache.wasAsked()
	anyEncryptedFile, anyPlainFile, oldZipAnyAES := false, false, false
	oldHasCTime, oldHasATime := false, false
	for i, oi := range oldItems {
		if oi.isDir {
			continue
		}
		if oi.encrypted {
			anyEncryptedFile = true
			if isZip {
				if v, ok := winItemProp(sess.archive, uint32(i), winKpidMethod); ok && v.vt == 8 && strings.Contains(strings.ToUpper(v.str), "AES") {
					oldZipAnyAES = true
				}
			}
		} else if !(is7z && oi.size == 0) {
			anyPlainFile = true
		}
		if v, ok := winItemProp(sess.archive, uint32(i), winKpidCTime); ok && v.vt == 64 {
			oldHasCTime = true
		}
		if v, ok := winItemProp(sess.archive, uint32(i), winKpidATime); ok && v.vt == 64 {
			oldHasATime = true
		}
	}
	oldEncrypted := anyEncryptedFile || headerAsked
	if mode == rebuildPasswordKeep && anyEncryptedFile && anyPlainFile {
		return failPreflight(StatusUnsupported, "Preserving per-item encryption bits in a rebuilt archive is not supported; use password mode none or set to make encryption uniform")
	}
	// Validate the plan against the opened archive before touching the stage.
	for _, it := range opts.Plan.Items {
		if int(it.SourceIndex) >= len(oldItems) {
			return failPreflight(StatusFailed, "A rebuild source index is out of range")
		}
		if it.Path == "" || !winSafeUpdateArchivePath(it.Path) {
			return failPreflight(StatusUnsupported, "A rebuild item has an unsafe archive path")
		}
		if oldItems[it.SourceIndex].isDir != it.IsDir {
			return failPreflight(StatusFailed, "The rebuild plan does not match the source archive item kind")
		}
		if !it.IsDir {
			if v, ok := winItemProp(sess.archive, it.SourceIndex, winKpidIsAnti); ok && winBoolProp(v) {
				return failPreflight(StatusUnsupported, "Anti items are not supported by rebuild")
			}
		}
	}
	sourcePw := ""
	hasSource := false
	if opts.SourcePassword != nil {
		sourcePw = *opts.SourcePassword
		hasSource = true
	}
	if oldEncrypted && !hasSource {
		pw, ok := bridge.Password()
		if !ok {
			return Result{Status: StatusCancelled, FailureCount: 1}, nil
		}
		sourcePw = pw
		hasSource = true
	}
	newPw := ""
	hasNew := false
	switch mode {
	case rebuildPasswordKeep:
		if oldEncrypted {
			newPw = sourcePw
			hasNew = true
		}
	case rebuildPasswordNone:
	case rebuildPasswordSet:
		if opts.NewPassword == nil || *opts.NewPassword == "" {
			return failPreflight(StatusFailed, "A new password is required to encrypt the rebuilt archive")
		}
		newPw = *opts.NewPassword
		hasNew = true
	}
	props := make([]Property, 0, len(opts.Props)+4)
	props = append(props, opts.Props...)
	if hasNew {
		if is7z && headerAsked && !winHasRebuildProp(props, "he") {
			props = append(props, Property{Name: "he", Value: "on"})
		}
		if isZip && !winHasRebuildProp(props, "em") {
			if oldZipAnyAES || (!anyEncryptedFile && !oldEncrypted) {
				props = append(props, Property{Name: "em", Value: "AES256"})
			}
		}
	}
	if !winHasRebuildProp(props, "tc") {
		val := "off"
		if oldHasCTime {
			val = "on"
		}
		props = append(props, Property{Name: "tc", Value: val})
	}
	if !winHasRebuildProp(props, "ta") {
		val := "off"
		if oldHasATime {
			val = "on"
		}
		props = append(props, Property{Name: "ta", Value: val})
	}
	if is7z && !opts.OldSolid && !winHasRebuildProp(props, "s") {
		props = append(props, Property{Name: "s", Value: "off"})
	}
	files, folders := uint64(0), uint64(0)
	for _, it := range opts.Plan.Items {
		if it.IsDir {
			folders++
		} else {
			files++
		}
	}
	// Phase 1: decode every needed old payload into the numeric spool.
	seen := make(map[uint32]bool)
	needed := make([]uint32, 0, len(opts.Plan.Items))
	for _, it := range opts.Plan.Items {
		if it.IsDir || seen[it.SourceIndex] {
			continue
		}
		seen[it.SourceIndex] = true
		needed = append(needed, it.SourceIndex)
	}
	if len(needed) > 0 {
		paths, isDirs, perr := winReadItemNames(sess.archive)
		if perr != nil {
			return failPreflight(StatusFailed, perr.Error())
		}
		ecb, estate := winNewApprovedExtractObj(bridge, sess.cache, sess.archive, paths, isDirs, spool)
		idxPtr := uintptr(unsafe.Pointer(&needed[0]))
		hr := winCallMethod(sess.archive, vtblInArchiveExtract, idxPtr, uintptr(len(needed)), 0, ecb)
		runtime.KeepAlive(needed)
		estate.finalize(hr)
		winComRelease(ecb)
		pres := estate.result(hr)
		if pres.Status != StatusOK {
			return Result{Status: pres.Status, FileCount: 0, FolderCount: 0, FailureCount: pres.FailureCount}, nil
		}
	}
	// Phase 2: write the complete new archive.
	var outArchive uintptr
	if is7z {
		cls := format.classID
		iid := winIIDIOutArchive
		hr := winCallExport(b.exports.createObject, uintptr(unsafe.Pointer(&cls)), uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&outArchive)))
		runtime.KeepAlive(&cls)
		runtime.KeepAlive(&iid)
		runtime.KeepAlive(&outArchive)
		if hr != winSOK || outArchive == 0 {
			return failPreflight(StatusFailed, "can't create a 7z update handler")
		}
	} else {
		iid := winIIDIOutArchive
		hr := winCallMethod(sess.archive, vtblIUnknown, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&outArchive)))
		runtime.KeepAlive(&iid)
		runtime.KeepAlive(&outArchive)
		if hr != winSOK || outArchive == 0 {
			return failPreflight(StatusUnsupported, "The archive handler does not support updating")
		}
	}
	defer winComRelease(outArchive)
	if phr, pmsg := winApplyProperties(outArchive, props); phr != winSOK {
		return failPreflight(winStatusForCreateHR(phr), pmsg)
	}
	crypto := &winUpdateState{bridge: bridge, archiveName: displayName}
	if hasNew {
		crypto.hasPassword = true
		crypto.password = newPw
	}
	outState := &winUpdateState{bridge: bridge, output: output, archiveName: displayName}
	defer crypto.clearPassword()
	defer outState.clearPassword()
	st := &winRebuildState{
		bridge: bridge, crypto: crypto, out: outState, archiveName: displayName,
		plan: opts.Plan, oldArchive: sess.archive, spool: spool, freshOut: is7z,
		fileCount: files, folderCount: folders,
	}
	defer st.closeStreams()
	cb := winNewRebuildCallback(st, crypto)
	defer func() {
		winComRelease(cb)
		winRebuildMu.Lock()
		delete(winRebuildStates, cb)
		winRebuildMu.Unlock()
	}()
	if err := output.BeginItem(0, OutputKindFile, ""); err != nil {
		return failPreflight(StatusFailed, "can't open the staged archive: "+err.Error())
	}
	outStream := winNewCreateOutObj(outState)
	hr := winCallMethod(outArchive, vtblOutArchiveUpdateItems, outStream, uintptr(len(opts.Plan.Items)), cb)
	runtime.KeepAlive(opts.Plan.Items)
	winComRelease(outStream)
	st.report(true)
	_, _, failures, cancelled := st.counts()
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
			st.fail(displayName, fmt.Sprintf("Rebuilding the archive failed (HRESULT 0x%08X)", hr))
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
