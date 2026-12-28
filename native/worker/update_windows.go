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
	"unsafe"
)

func init() {
	updateExtraLinkCheck = winInfoReparse
}

// winUpdatePair is one entry of the update item chain passed to
// IArchiveUpdateCallback. It mirrors CUpdatePair2: a new item from disk, an
// unchanged old item, a renamed/commented old item, or a replaced old item
// whose data and properties come from a new input.
type winUpdatePair struct {
	newData        bool
	newProps       bool
	dirIndex       int
	arcIndex       int
	indexInArchive int32
	hasNewName     bool
	newName        string
	hasComment     bool
	comment        string
	path           string
	isDir          bool
}

type winOldItem struct {
	path        string
	isDir       bool
	size        int64
	modified    float64
	hasModified bool
	encrypted   bool
}

type winInputScope struct {
	path  string
	isDir bool
}

func winSafeUpdateArchivePath(p string) bool {
	return validUpdateArchivePath(p)
}

func winPathUnder(path, prefix string) bool {
	if path == "" || prefix == "" || len(path) <= len(prefix)+1 {
		return false
	}
	return strings.HasPrefix(path, prefix) && path[len(prefix)] == '/'
}

func winUpdateInScope(oldPath string, scopes []winInputScope) bool {
	for _, s := range scopes {
		if oldPath == s.path {
			return true
		}
		if s.isDir && winPathUnder(oldPath, s.path) {
			return true
		}
	}
	return false
}

func winReadOldItems(archive uintptr) ([]winOldItem, bool, error) {
	n, err := winArchiveItemCount(archive)
	if err != nil {
		return nil, false, err
	}
	items := make([]winOldItem, 0, n)
	anyEncrypted := false
	for i := uint32(0); i < n; i++ {
		it, ierr := winReadItem(archive, i)
		if ierr != nil {
			return nil, false, ierr
		}
		if it.IsEncrypted {
			anyEncrypted = true
		}
		items = append(items, winOldItem{
			path: it.Path, isDir: it.IsDirectory, size: int64(it.Size),
			modified: it.Modified, hasModified: it.HasModified, encrypted: it.IsEncrypted,
		})
	}
	return items, anyEncrypted, nil
}

// winScanUpdateInputs scans filesystem inputs, mapping each to its approved
// archive path. It rejects links, reparse points and special files.
func winScanUpdateInputs(inputs []UpdateInput) ([]winCreateItem, uint64, uint64, []winInputScope, error) {
	var dirs, files []winCreateItem
	scopes := make([]winInputScope, 0, len(inputs))
	for _, in := range inputs {
		if in.Source == "" || in.Path == "" || !winSafeUpdateArchivePath(in.Path) {
			return nil, 0, 0, nil, fmt.Errorf("invalid update input")
		}
		clean := filepath.Clean(in.Source)
		base := filepath.Base(clean)
		archBase := in.Path
		if i := strings.LastIndexByte(in.Path, '/'); i >= 0 {
			archBase = in.Path[i+1:]
		}
		if archBase != base {
			return nil, 0, 0, nil, fmt.Errorf("an update input's archive name does not match its source basename")
		}
		fi, err := os.Lstat(in.Source)
		if err != nil {
			return nil, 0, 0, nil, fmt.Errorf("can't read an update input")
		}
		if fi.Mode()&os.ModeSymlink != 0 || winInfoReparse(fi) {
			return nil, 0, 0, nil, fmt.Errorf("update inputs must not be symbolic links or reparse points")
		}
		scopes = append(scopes, winInputScope{path: in.Path, isDir: fi.IsDir()})
		var add func(source, archivePath string, info os.FileInfo) error
		add = func(source, archivePath string, info os.FileInfo) error {
			if info.Mode()&os.ModeSymlink != 0 || winInfoReparse(info) {
				return fmt.Errorf("update inputs must not contain symbolic links or reparse points")
			}
			switch {
			case info.IsDir():
				item, ierr := winNewCreateItem(source, archivePath, true, info)
				if ierr != nil {
					return ierr
				}
				dirs = append(dirs, item)
				entries, rerr := os.ReadDir(source)
				if rerr != nil {
					return fmt.Errorf("can't read the source directory")
				}
				for _, e := range entries {
					name := e.Name()
					if err := winValidateArchiveName(name); err != nil {
						return err
					}
					if name == "." || name == ".." {
						return fmt.Errorf("invalid source name")
					}
					child := filepath.Join(source, name)
					ci, cerr := os.Lstat(child)
					if cerr != nil {
						return fmt.Errorf("can't read the source entry")
					}
					if err := add(child, archivePath+"/"+name, ci); err != nil {
						return err
					}
				}
				return nil
			case info.Mode().IsRegular():
				item, ierr := winNewCreateItem(source, archivePath, false, info)
				if ierr != nil {
					return ierr
				}
				files = append(files, item)
				return nil
			default:
				return fmt.Errorf("update inputs must not contain special files")
			}
		}
		if err := add(in.Source, in.Path, fi); err != nil {
			return nil, 0, 0, nil, err
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].path < dirs[j].path })
	sort.Slice(files, func(i, j int) bool { return files[i].path < files[j].path })
	items := make([]winCreateItem, 0, len(dirs)+len(files))
	items = append(items, dirs...)
	items = append(items, files...)
	return items, uint64(len(files)), uint64(len(dirs)), scopes, nil
}

const (
	winPairOnlyInArchive = iota
	winPairOnlyOnDisk
	winPairNewInArchive
	winPairOldInArchive
	winPairSameFiles
	winPairUnknownNewer
)

const (
	winActionCopy = iota
	winActionCompress
	winActionIgnore
)

func winUpdateAction(mode string, state int, censored bool) int {
	switch mode {
	case "addAndReplace":
		if state == winPairOnlyInArchive {
			return winActionCopy
		}
		return winActionCompress
	case "updateAndAdd":
		switch state {
		case winPairOnlyInArchive, winPairNewInArchive, winPairSameFiles:
			return winActionCopy
		}
		return winActionCompress
	case "freshen":
		switch state {
		case winPairOnlyInArchive, winPairNewInArchive, winPairSameFiles:
			return winActionCopy
		case winPairOnlyOnDisk:
			return winActionIgnore
		}
		return winActionCompress
	default: // synchronize
		switch state {
		case winPairOnlyInArchive:
			if censored {
				return winActionIgnore
			}
			return winActionCopy
		case winPairNewInArchive, winPairSameFiles:
			return winActionCopy
		}
		return winActionCompress
	}
}

func winUpdateStateFor(old winOldItem, new winCreateItem) int {
	if old.hasModified {
		oldTicks := int64((old.modified + 11644473600.0) * 1e7)
		diff := int64(new.mtime) - oldTicks
		if diff < 0 {
			diff = -diff
		}
		// FILETIME round-tripped through float seconds loses a few ticks;
		// 1000 ticks (100 us) stays far below real modification differences.
		if diff > 1000 {
			if int64(new.mtime) > oldTicks {
				return winPairNewInArchive
			}
			return winPairOldInArchive
		}
		if old.size == int64(new.size) {
			return winPairSameFiles
		}
		return winPairUnknownNewer
	}
	if old.size == int64(new.size) {
		return winPairSameFiles
	}
	return winPairUnknownNewer
}

func winSortUpdatePairs(pairs []winUpdatePair) {
	sort.SliceStable(pairs, func(i, j int) bool {
		if pairs[i].path != pairs[j].path {
			return strings.ToLower(pairs[i].path) < strings.ToLower(pairs[j].path)
		}
		if pairs[i].isDir != pairs[j].isDir {
			return pairs[i].isDir
		}
		return false
	})
}

func winBuildUpdatePairs(mode string, oldItems []winOldItem, newItems []winCreateItem, scopes []winInputScope) ([]winUpdatePair, error) {
	newByPath := make(map[string]int, len(newItems))
	for i, it := range newItems {
		if _, dup := newByPath[it.path]; dup {
			return nil, fmt.Errorf("duplicate update input archive path")
		}
		newByPath[it.path] = i
	}
	usedNew := make([]bool, len(newItems))
	pairs := make([]winUpdatePair, 0, len(oldItems)+len(newItems))
	for i, oi := range oldItems {
		j, matched := newByPath[oi.path]
		if matched && newItems[j].isDir == oi.isDir {
			usedNew[j] = true
			state := winUpdateStateFor(oi, newItems[j])
			switch winUpdateAction(mode, state, false) {
			case winActionCopy:
				pairs = append(pairs, winUpdatePair{dirIndex: -1, arcIndex: i, indexInArchive: int32(i), path: oi.path, isDir: oi.isDir})
			case winActionCompress:
				pairs = append(pairs, winUpdatePair{newData: true, newProps: true, dirIndex: j, arcIndex: i, indexInArchive: int32(i), path: newItems[j].path, isDir: newItems[j].isDir})
			}
			continue
		}
		censored := winUpdateInScope(oi.path, scopes)
		if winUpdateAction(mode, winPairOnlyInArchive, censored) == winActionCopy {
			pairs = append(pairs, winUpdatePair{dirIndex: -1, arcIndex: i, indexInArchive: int32(i), path: oi.path, isDir: oi.isDir})
		}
	}
	for j, ni := range newItems {
		if usedNew[j] {
			continue
		}
		if winUpdateAction(mode, winPairOnlyOnDisk, false) == winActionCompress {
			pairs = append(pairs, winUpdatePair{newData: true, newProps: true, dirIndex: j, arcIndex: -1, indexInArchive: -1, path: ni.path, isDir: ni.isDir})
		}
	}
	winSortUpdatePairs(pairs)
	return pairs, nil
}

func winBuildExplicitPairs(oldItems []winOldItem, deleteIdx []uint32, renames []UpdateRename, comments []UpdateComment) ([]winUpdatePair, error) {
	n := len(oldItems)
	deleted := make([]bool, n)
	for _, idx := range deleteIdx {
		if int(idx) >= n {
			return nil, fmt.Errorf("A delete index is out of range")
		}
		if deleted[idx] {
			return nil, fmt.Errorf("A delete index is duplicated")
		}
		deleted[idx] = true
	}
	for i := 0; i < n; i++ {
		if !deleted[i] || !oldItems[i].isDir {
			continue
		}
		for j := 0; j < n; j++ {
			if j != i && !deleted[j] && winPathUnder(oldItems[j].path, oldItems[i].path) {
				deleted[j] = true
			}
		}
	}
	hasTarget := make([]bool, n)
	mainRename := make([]bool, n)
	target := make([]string, n)
	for _, rn := range renames {
		if int(rn.Index) >= n {
			return nil, fmt.Errorf("A rename index is out of range")
		}
		if deleted[rn.Index] {
			return nil, fmt.Errorf("A deleted archive item cannot be renamed")
		}
		if hasTarget[rn.Index] {
			return nil, fmt.Errorf("A rename index is duplicated")
		}
		if !winSafeUpdateArchivePath(rn.Path) {
			return nil, fmt.Errorf("A rename target has an unsafe archive path")
		}
		target[rn.Index] = rn.Path
		hasTarget[rn.Index] = true
		mainRename[rn.Index] = true
	}
	for i := 0; i < n; i++ {
		if !mainRename[i] || !oldItems[i].isDir {
			continue
		}
		for j := 0; j < n; j++ {
			if j == i || deleted[j] || !winPathUnder(oldItems[j].path, oldItems[i].path) {
				continue
			}
			if hasTarget[j] {
				return nil, fmt.Errorf("Renaming a folder and one of its children together is ambiguous")
			}
			expanded := target[i] + oldItems[j].path[len(oldItems[i].path):]
			if !winSafeUpdateArchivePath(expanded) {
				return nil, fmt.Errorf("An expanded rename target has an unsafe archive path")
			}
			target[j] = expanded
			hasTarget[j] = true
		}
	}
	commentIdx := -1
	commentText := ""
	if len(comments) > 1 {
		return nil, fmt.Errorf("one item comment per update is supported")
	}
	for _, cm := range comments {
		if int(cm.Index) >= n {
			return nil, fmt.Errorf("A comment index is out of range")
		}
		if deleted[cm.Index] {
			return nil, fmt.Errorf("A deleted archive item cannot be commented")
		}
		commentIdx = int(cm.Index)
		commentText = cm.Comment
	}
	finals := make([]string, 0, n)
	for i := 0; i < n; i++ {
		if deleted[i] {
			continue
		}
		if hasTarget[i] {
			finals = append(finals, target[i])
		} else {
			finals = append(finals, oldItems[i].path)
		}
	}
	sort.Slice(finals, func(i, j int) bool { return strings.ToLower(finals[i]) < strings.ToLower(finals[j]) })
	for i := 1; i < len(finals); i++ {
		if strings.EqualFold(finals[i-1], finals[i]) {
			return nil, fmt.Errorf("The update would create duplicate archive paths")
		}
	}
	pairs := make([]winUpdatePair, 0, n)
	for i := 0; i < n; i++ {
		if deleted[i] {
			continue
		}
		p := winUpdatePair{dirIndex: -1, arcIndex: i, indexInArchive: int32(i), path: oldItems[i].path, isDir: oldItems[i].isDir}
		if hasTarget[i] {
			p.newProps = true
			p.hasNewName = true
			p.newName = target[i]
			p.path = target[i]
		}
		if i == commentIdx {
			p.newProps = true
			p.hasComment = true
			p.comment = commentText
		}
		pairs = append(pairs, p)
	}
	winSortUpdatePairs(pairs)
	return pairs, nil
}

// winUpdateOpenStream supplies the new data stream for a newData pair.
func winUpdateOpenStream(st *winUpdateState, item winCreateItem, inStream uintptr) uintptr {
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

// winUpdateGetProperty supplies properties for new items and forwards old
// item properties to the existing archive handler, overriding the new name
// and comment where requested.
func winUpdateGetProperty(st *winUpdateState, idx int, propID uint32, value uintptr, pv *propVariant) uintptr {
	if idx < 0 || idx >= len(st.pairs) {
		return winEInvalidArg
	}
	pair := st.pairs[idx]
	if pair.dirIndex >= 0 {
		if pair.dirIndex >= len(st.items) {
			return winEInvalidArg
		}
		item := st.items[pair.dirIndex]
		path := item.path
		if pair.hasNewName {
			path = pair.newName
		}
		switch propID {
		case winKpidPath:
			if err := winSetPropBSTR(pv, path); err != nil {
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
		case winKpidComment:
			if pair.hasComment {
				if err := winSetPropBSTR(pv, pair.comment); err != nil {
					return winEOutOfMemory
				}
			}
		default:
		}
		runtime.KeepAlive(pv)
		return winSOK
	}
	if pair.arcIndex < 0 || st.oldArchive == 0 {
		return winEInvalidArg
	}
	switch propID {
	case winKpidPath:
		if pair.hasNewName {
			if err := winSetPropBSTR(pv, pair.newName); err != nil {
				return winEOutOfMemory
			}
			runtime.KeepAlive(pv)
			return winSOK
		}
	case winKpidComment:
		if pair.hasComment {
			if err := winSetPropBSTR(pv, pair.comment); err != nil {
				return winEOutOfMemory
			}
			runtime.KeepAlive(pv)
			return winSOK
		}
	}
	hr := winCallMethod(st.oldArchive, vtblInArchiveGetProperty, uintptr(uint32(pair.arcIndex)), uintptr(propID), value)
	runtime.KeepAlive(pv)
	return uintptr(hr)
}

// updateToStage rewrites an existing archive into a new staged archive through
// the handler's IOutArchive::UpdateItems. The old archive is opened read-only
// and stays open for the whole update. Only 7z and ZIP update handlers are
// enabled here, matching the verified Windows staged creation profile.
func (b *winComBackend) updateToStage(archiveName string, opts UpdateOptions, bridge Bridge, output OutputBridge) (Result, error) {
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
		return failPreflight(StatusUnsupported, "Windows COM adapter was started with a read-only manifest; staged updates are unavailable")
	}
	if output == nil {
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
		return failPreflight(StatusFailed, "missing update source")
	}
	if len(opts.Inputs) > 0 && (len(opts.DeleteIndices) > 0 || len(opts.Renames) > 0 || len(opts.Comments) > 0) {
		return failPreflight(StatusUnsupported, "update cannot mix filesystem inputs with delete, rename or comment operations")
	}
	if len(opts.Inputs) == 0 && len(opts.DeleteIndices) == 0 && len(opts.Renames) == 0 && len(opts.Comments) == 0 {
		return failPreflight(StatusFailed, "update requires inputs or at least one delete, rename or comment operation")
	}
	sess, err := b.openBest(opts.SourcePath, bridge)
	if err != nil {
		var oe *OpenError
		if errors.As(err, &oe) {
			return Result{}, oe
		}
		return Result{}, err
	}
	defer sess.close()
	if sess.format == nil || sess.format.name != format.name {
		return failPreflight(StatusUnsupported, "the source archive format does not match the requested format")
	}
	if !sess.format.update {
		return failPreflight(StatusUnsupported, "the archive handler does not support updating")
	}
	oldItems, anyEncrypted, rerr := winReadOldItems(sess.archive)
	if rerr != nil {
		return failPreflight(StatusFailed, rerr.Error())
	}
	oldEncrypted := anyEncrypted || (sess.cache != nil && sess.cache.wasAsked())
	if len(opts.Comments) > 0 && format.name != "zip" {
		return failPreflight(StatusUnsupported, "This archive format does not store item comments")
	}
	var newItems []winCreateItem
	var pairs []winUpdatePair
	files, folders := uint64(0), uint64(0)
	if len(opts.Inputs) > 0 {
		var scopes []winInputScope
		newItems, files, folders, scopes, err = winScanUpdateInputs(opts.Inputs)
		if err != nil {
			return failPreflight(StatusFailed, err.Error())
		}
		if len(newItems) == 0 {
			return failPreflight(StatusFailed, "no input items")
		}
		pairs, err = winBuildUpdatePairs(opts.UpdateMode, oldItems, newItems, scopes)
		if err != nil {
			return failPreflight(StatusFailed, err.Error())
		}
	} else {
		pairs, err = winBuildExplicitPairs(oldItems, opts.DeleteIndices, opts.Renames, opts.Comments)
		if err != nil {
			return failPreflight(StatusFailed, err.Error())
		}
		files, folders = 0, 0
		for _, p := range pairs {
			if p.isDir {
				folders++
			} else {
				files++
			}
		}
	}
	// Password roles. The old archive password decrypts old data; the new
	// password encrypts the replacement archive.
	var sourcePw, newPw string
	hasSource, hasNew := false, false
	if opts.SourcePassword != nil {
		sourcePw = *opts.SourcePassword
		hasSource = true
	}
	if opts.NewPassword != nil {
		newPw = *opts.NewPassword
		hasNew = true
	}
	askSource := func() bool {
		if hasSource {
			return true
		}
		pw, ok := bridge.Password()
		if !ok {
			return false
		}
		sourcePw = pw
		hasSource = true
		return true
	}
	if oldEncrypted && !hasNew {
		if !askSource() {
			return Result{Status: StatusCancelled, FailureCount: 1}, nil
		}
		newPw = sourcePw
		hasNew = true
	} else if oldEncrypted && hasNew {
		if !askSource() {
			return Result{Status: StatusCancelled, FailureCount: 1}, nil
		}
		if newPw != sourcePw {
			return failPreflight(StatusUnsupported, "Changing the password of an encrypted archive is not supported; keep the old password")
		}
	}
	iid := winIIDIOutArchive
	var outArchive uintptr
	hr := winCallMethod(sess.archive, vtblIUnknown, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&outArchive)))
	runtime.KeepAlive(&iid)
	runtime.KeepAlive(&outArchive)
	if hr != winSOK || outArchive == 0 {
		return failPreflight(StatusUnsupported, "the archive handler does not support updating")
	}
	defer winComRelease(outArchive)
	if phr, pmsg := winApplyProperties(outArchive, opts.Props); phr != winSOK {
		return failPreflight(winStatusForCreateHR(phr), pmsg)
	}
	st := &winUpdateState{
		bridge: bridge, output: output, archiveName: displayName,
		items: newItems, pairs: pairs, oldArchive: sess.archive,
		fileCount: files, folderCount: folders,
	}
	if hasSource {
		st.hasSourcePassword = true
		st.sourcePassword = sourcePw
	}
	if hasNew {
		st.hasPassword = true
		st.password = newPw
	}
	defer st.clearPassword()
	cb := winNewUpdateObj(bridge, st)
	defer winComRelease(cb)
	if err := output.BeginItem(0, OutputKindFile, ""); err != nil {
		return failPreflight(StatusFailed, "can't open the staged archive: "+err.Error())
	}
	outStream := winNewCreateOutObj(st)
	hr = winCallMethod(outArchive, vtblOutArchiveUpdateItems, outStream, uintptr(len(pairs)), cb)
	runtime.KeepAlive(pairs)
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
