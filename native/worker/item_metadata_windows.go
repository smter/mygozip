//go:build windows

package main

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"
)

// IInArchive vtable slots after GetArchiveProperty, from the stable SDK
// IArchive.h interface declaration (IUnknown slots 0-2 precede Open=3).
const (
	winVtblInArchiveGetNumberOfProperties        = 9
	winVtblInArchiveGetPropertyInfo              = 10
	winVtblInArchiveGetNumberOfArchiveProperties = 11
	winVtblInArchiveGetArchivePropertyInfo       = 12
)

var procSysFreeString = oleaut32.NewProc("SysFreeString")

// winAdvertisesProp checks the handler's declared property table. ZIP lists
// kpidComment for items and archives; 7z does not. The first failed count or
// info call leaves support unknown and returns false immediately (fail closed
// -> unsupported); entries after that failure are never consulted. A match
// found before any failure returns true at once. Callers must pass this result
// to the comment readers rather than probing GetProperty/GetArchiveProperty
// first; an undeclared or unknown comment property is unsupported even if the
// handler would return a BSTR.
func winAdvertisesProp(archive uintptr, propID uint32, archiveLevel bool) bool {
	countVtbl := int(winVtblInArchiveGetNumberOfProperties)
	infoVtbl := int(winVtblInArchiveGetPropertyInfo)
	if archiveLevel {
		countVtbl = int(winVtblInArchiveGetNumberOfArchiveProperties)
		infoVtbl = int(winVtblInArchiveGetArchivePropertyInfo)
	}
	var count uint32
	hr := winCallMethod(archive, countVtbl, uintptr(unsafe.Pointer(&count)))
	runtime.KeepAlive(&count)
	if hr != winSOK {
		return false
	}
	for i := uint32(0); i < count; i++ {
		var name uintptr
		var id uint32
		var vt uint16
		hr := winCallMethod(archive, infoVtbl, uintptr(i),
			uintptr(unsafe.Pointer(&name)), uintptr(unsafe.Pointer(&id)), uintptr(unsafe.Pointer(&vt)))
		runtime.KeepAlive(&name)
		runtime.KeepAlive(&id)
		runtime.KeepAlive(&vt)
		if name != 0 {
			procSysFreeString.Call(name)
		}
		if hr != winSOK {
			return false
		}
		if id == propID {
			return true
		}
	}
	return false
}

type metadataUTF16Status uint8

const (
	metadataUTF16OK metadataUTF16Status = iota
	metadataUTF16Invalid
	metadataUTF16TooLarge
)

// metadataUTF16LE strictly decodes the raw BSTR bytes copied with
// SysStringByteLen. It preserves embedded NULs, rejects odd byte lengths and
// unpaired surrogates as invalid, and reports over-long values as too large
// rather than substituting replacement characters or truncating at NUL.
func metadataUTF16LE(raw []byte) (string, metadataUTF16Status) {
	if len(raw)%2 != 0 {
		return "", metadataUTF16Invalid
	}
	if len(raw) > 2*itemMetadataMaxTextBytes {
		return "", metadataUTF16TooLarge
	}
	n := len(raw) / 2
	units := make([]uint16, n)
	for i := range units {
		units[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	runes := make([]rune, 0, n)
	for i := 0; i < n; i++ {
		u := units[i]
		switch {
		case u >= 0xd800 && u <= 0xdbff:
			if i+1 >= n {
				return "", metadataUTF16Invalid
			}
			lo := units[i+1]
			if lo < 0xdc00 || lo > 0xdfff {
				return "", metadataUTF16Invalid
			}
			runes = append(runes, rune(0x10000+(rune(u-0xd800)<<10)+rune(lo-0xdc00)))
			i++
		case u >= 0xdc00 && u <= 0xdfff:
			return "", metadataUTF16Invalid
		default:
			runes = append(runes, rune(u))
		}
	}
	out := string(runes)
	if len(out) > itemMetadataMaxTextBytes {
		return "", metadataUTF16TooLarge
	}
	return out, metadataUTF16OK
}

func winMetadataPath(archive uintptr, index uint32) (string, error) {
	seen := false
	for _, propID := range []uint32{winKpidPath, winKpidName} {
		v, ok := winItemProp(archive, index, propID)
		if !ok || v.vt != 8 || v.raw == nil {
			continue
		}
		seen = true
		s, status := metadataUTF16LE(v.raw)
		switch status {
		case metadataUTF16TooLarge:
			return "", metadataUnsupported("metadata path of item %d exceeds the text limit", index)
		case metadataUTF16Invalid:
			return "", fmt.Errorf("metadata path of item %d is not valid UTF-16", index)
		}
		s = winNormalizeArchivePath(s)
		if s != "" {
			return s, nil
		}
	}
	if seen {
		return "", nil
	}
	return "", fmt.Errorf("can't read metadata path of item %d", index)
}

// winCommentFromProp maps a GetProperty/GetArchiveProperty result to the
// shared comment state. ok is the HRESULT==S_OK result; a failed call or an
// unexpected PROPVARIANT type is invalid, never a fake absent/empty comment.
func winCommentFromProp(v winProp, ok bool, advertised bool) (string, string) {
	// Declaration wins: a property that is not declared (or whose support
	// could not be read) is unsupported even when a BSTR value was returned.
	if !advertised {
		return metadataCommentUnsupported, ""
	}
	if ok && v.vt == 8 && v.raw != nil {
		s, status := metadataUTF16LE(v.raw)
		switch status {
		case metadataUTF16OK:
			return metadataCommentPresent, s
		case metadataUTF16TooLarge:
			return metadataCommentUnsupported, ""
		default:
			return metadataCommentInvalid, ""
		}
	}
	if !ok {
		return metadataCommentInvalid, ""
	}
	if v.vt == 0 {
		return metadataCommentAbsent, ""
	}
	return metadataCommentInvalid, ""
}

// winReadItemComment applies the declared-support gate before touching
// GetProperty. When the declaration table is absent or unknown (declared
// false), GetProperty is not called at all and the state is unsupported.
func winReadItemComment(archive uintptr, index uint32, declared bool) (string, string) {
	if !declared {
		return metadataCommentUnsupported, ""
	}
	v, ok := winItemProp(archive, index, winKpidComment)
	return winCommentFromProp(v, ok, true)
}

// winReadArchiveComment is the archive-level sibling of winReadItemComment.
func winReadArchiveComment(archive uintptr, declared bool) (string, string) {
	if !declared {
		return metadataCommentUnsupported, ""
	}
	v, ok := winArchiveProp(archive, winKpidComment)
	return winCommentFromProp(v, ok, true)
}

// winItemPropWithMeta reads GetProperty and also returns the validated
// PROPVARIANT time precision fields used by the SDK CArcTime::Set_From_Prop.
func winItemPropWithMeta(archive uintptr, index, propID uint32) (winProp, uint32, uint32, bool) {
	var pv propVariant
	hr := winCallMethod(archive, vtblInArchiveGetProperty, uintptr(index), uintptr(propID), uintptr(unsafe.Pointer(&pv)))
	runtime.KeepAlive(&pv)
	if hr != winSOK {
		winClearProp(&pv)
		return winProp{}, 0, 0, false
	}
	v := winReadProp(&pv)
	var prec, ns100 uint32
	if v.vt == 64 {
		rawPrec := uint32(pv.Reserved[0])
		if rawPrec != 0 && rawPrec <= 25 && pv.Reserved[2] == 0 {
			rawNs := uint32(pv.Reserved[1])
			if rawNs < 100 {
				prec = rawPrec
				ns100 = rawNs
			}
		}
	}
	winClearProp(&pv)
	return v, prec, ns100, true
}

func winItemMetadata(archive uintptr, index uint32, commentAdvertised bool) (ItemMetadata, error) {
	it := ItemMetadata{Index: index}
	path, err := winMetadataPath(archive, index)
	if err != nil {
		return it, err
	}
	it.Path = path
	if v, prec, ns100, ok := winItemPropWithMeta(archive, index, winKpidMTime); ok && v.vt == 64 {
		it.MTimeFiletime = v.filetime
		it.HasMTime = true
		it.MTimePrec = prec
		it.MTimeNs100 = ns100
	}
	if v, ok := winItemProp(archive, index, winKpidTimeType); ok && v.vt == 19 {
		it.HasTimeType = true
		it.TimeType = metadataTimeTypeName(uint32(v.u64))
	}
	if v, ok := winItemProp(archive, index, winKpidPosixAttrib); ok && v.vt == 19 {
		it.PosixMode = uint32(v.u64)
		it.HasPosixMode = true
	}
	it.CommentState, it.Comment = winReadItemComment(archive, index, commentAdvertised)
	return it, nil
}

// winReadItemAttrib reads the raw kpidAttrib. VT_UI4 is a present value
// (including 0) and VT_EMPTY is a known absence. A failed GetProperty or any
// other PROPVARIANT type (including VT_NULL) is a query failure that must
// fail the request, never a known absence.
func winReadItemAttrib(archive uintptr, index, itemCount uint32) (uint32, bool, error) {
	if archive == 0 {
		return 0, false, errors.New("kpidAttrib query has no archive")
	}
	if index >= itemCount {
		return 0, false, fmt.Errorf("kpidAttrib index %d is out of range (%d items)", index, itemCount)
	}
	v, ok := winItemProp(archive, index, winKpidAttrib)
	if !ok {
		return 0, false, fmt.Errorf("GetProperty(kpidAttrib) of item %d failed", index)
	}
	switch v.vt {
	case 0: // VT_EMPTY
		return 0, false, nil
	case 19: // VT_UI4
		return uint32(v.u64), true, nil
	default:
		return 0, false, fmt.Errorf("kpidAttrib of item %d has unexpected PROPVARIANT type %d", index, v.vt)
	}
}

// winItemMetadataWithAttrib is the includeAttrib sibling of winItemMetadata.
func winItemMetadataWithAttrib(archive uintptr, index, itemCount uint32, commentAdvertised bool) (ItemMetadata, error) {
	it, err := winItemMetadata(archive, index, commentAdvertised)
	if err != nil {
		return it, err
	}
	it.Attrib, it.HasAttrib, err = winReadItemAttrib(archive, index, itemCount)
	if err != nil {
		return it, err
	}
	return it, nil
}

// winArchiveFileTimeType reads IOutArchive::GetFileTimeType through
// QueryInterface on the already opened read-only handler. Some handlers do not
// implement IOutArchive; those report hasFileTimeType=false.
func winArchiveFileTimeType(archive uintptr) (uint32, bool) {
	var out uintptr
	hr := winCallMethod(archive, 0, uintptr(unsafe.Pointer(&winIIDIOutArchive)), uintptr(unsafe.Pointer(&out)))
	runtime.KeepAlive(&out)
	if hr != winSOK || out == 0 {
		return 0, false
	}
	defer winComRelease(out)
	var t uint32
	hr = winCallMethod(out, vtblOutArchiveGetFileTimeType, uintptr(unsafe.Pointer(&t)))
	runtime.KeepAlive(&t)
	if hr != winSOK {
		return 0, false
	}
	return t, true
}

// itemAttribAvailable reports that the pure-Go COM backend can query the raw
// kpidAttrib through the stable handler property.
func (b *winComBackend) itemAttribAvailable() bool { return true }

// itemMetadataStream is the Windows COM sibling of the macOS cgo reader. It
// reuses the same package helpers (openBest/readArchiveMeta/winItemProp) and
// reads every field from IInArchive::GetProperty on the read-only archive.
func (b *winComBackend) itemMetadataStream(path string, bridge Bridge, meta func(*ArchiveMetadata) error, item func(ItemMetadata) error) error {
	return b.itemMetadataStreamImpl(path, bridge, false, meta, item)
}

// itemMetadataStreamAttrib is the negotiated includeAttrib variant.
func (b *winComBackend) itemMetadataStreamAttrib(path string, bridge Bridge, meta func(*ArchiveMetadata) error, item func(ItemMetadata) error) error {
	return b.itemMetadataStreamImpl(path, bridge, true, meta, item)
}

func (b *winComBackend) itemMetadataStreamImpl(path string, bridge Bridge, includeAttrib bool, meta func(*ArchiveMetadata) error, item func(ItemMetadata) error) error {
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
	itemCommentAdvertised := winAdvertisesProp(sess.archive, winKpidComment, false)
	archiveCommentAdvertised := winAdvertisesProp(sess.archive, winKpidComment, true)
	am := ArchiveMetadata{Format: info.Format, ItemCount: info.ItemCount}
	am.ArchiveCommentState, am.ArchiveComment = winReadArchiveComment(sess.archive, archiveCommentAdvertised)
	if code, ok := winArchiveFileTimeType(sess.archive); ok {
		am.HasFileTimeType = true
		am.FileTimeType = metadataTimeTypeName(code)
	}
	if err := meta(&am); err != nil {
		return err
	}
	for i := uint32(0); i < info.ItemCount; i++ {
		var entry ItemMetadata
		var rerr error
		if includeAttrib {
			entry, rerr = winItemMetadataWithAttrib(sess.archive, i, info.ItemCount, itemCommentAdvertised)
		} else {
			entry, rerr = winItemMetadata(sess.archive, i, itemCommentAdvertised)
		}
		if rerr != nil {
			var ue *metadataUnsupportedError
			if errors.As(rerr, &ue) {
				return &OpenError{Status: StatusUnsupported, Message: rerr.Error()}
			}
			return &OpenError{Status: StatusFailed, Message: rerr.Error()}
		}
		if err := item(entry); err != nil {
			return err
		}
	}
	return nil
}
