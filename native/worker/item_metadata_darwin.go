//go:build darwin && cgo

package main

/*
#cgo CFLAGS: -I${SRCDIR}/../engine
#include <stdlib.h>
#include <dlfcn.h>
#include "NanaZipEngine.h"

typedef bool (*mygo_nz_get_item_attrib_fn)(NZArchive *, uint32_t, NZItemAttrib *);

// The worker may be linked against an engine library that predates the
// additive nz_get_item_attrib symbol. Resolve it at runtime so such a link
// still succeeds; when it is absent the backend does not advertise itemAttrib
// and never calls it.
static bool mygo_item_attrib_available(void)
{
    return dlsym(RTLD_DEFAULT, "nz_get_item_attrib") != NULL;
}

static bool mygo_get_item_attrib(NZArchive *archive, uint32_t index, NZItemAttrib *item)
{
    mygo_nz_get_item_attrib_fn fn =
        (mygo_nz_get_item_attrib_fn)dlsym(RTLD_DEFAULT, "nz_get_item_attrib");
    if (!fn)
        return false;
    return fn(archive, index, item);
}
*/
import "C"

import "fmt"

func metadataStateFromC(state C.uint32_t) string {
	switch uint32(state) {
	case uint32(C.NZ_METADATA_TEXT_PRESENT):
		return metadataCommentPresent
	case uint32(C.NZ_METADATA_TEXT_ABSENT):
		return metadataCommentAbsent
	case uint32(C.NZ_METADATA_TEXT_INVALID):
		return metadataCommentInvalid
	default:
		return metadataCommentUnsupported
	}
}

// metadataText copies an explicit length from C memory. It never calls
// C.GoString (which stops at NUL), so embedded NUL bytes survive.
func metadataText(ptr *C.char, length C.uint32_t) (string, bool) {
	n := uint64(length)
	if n > itemMetadataMaxTextBytes {
		return "", false
	}
	if n == 0 {
		return "", true
	}
	if ptr == nil {
		return "", false
	}
	return C.GoStringN(ptr, C.int(length)), true
}

// itemAttribAvailable reports whether the additive nz_get_item_attrib symbol
// is present in this process. An old engine library leaves it unresolved and
// the worker omits the itemAttrib feature.
func (cgoBackend) itemAttribAvailable() bool {
	return bool(C.mygo_item_attrib_available())
}

// itemMetadataStream reads raw item metadata through the additive C ABI
// getters. Every field comes from IInArchive::GetProperty/GetArchiveProperty
// on the archive opened read-only; the legacy NZItem layout is untouched.
func (cgoBackend) itemMetadataStream(path string, bridge Bridge, meta func(*ArchiveMetadata) error, item func(ItemMetadata) error) error {
	return cgoBackend{}.itemMetadataStreamImpl(path, bridge, false, meta, item)
}

// itemMetadataStreamAttrib is the negotiated includeAttrib variant. It adds
// one raw kpidAttrib query per item; a failed or unexpected-type query fails
// the request instead of being reported as a known absence.
func (cgoBackend) itemMetadataStreamAttrib(path string, bridge Bridge, meta func(*ArchiveMetadata) error, item func(ItemMetadata) error) error {
	return cgoBackend{}.itemMetadataStreamImpl(path, bridge, true, meta, item)
}

func (cgoBackend) itemMetadataStreamImpl(path string, bridge Bridge, includeAttrib bool, meta func(*ArchiveMetadata) error, item func(ItemMetadata) error) error {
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
	var cam C.NZArchiveMetadata
	if !bool(C.nz_get_archive_metadata(archive, &cam)) {
		return &OpenError{Status: StatusFailed, Message: "can't read archive metadata"}
	}
	am := ArchiveMetadata{
		Format:              goStringOrEmpty(cinfo.format),
		ItemCount:           uint32(cinfo.itemCount),
		ArchiveCommentState: metadataStateFromC(cam.commentState),
	}
	if bool(cam.hasFileTimeType) {
		am.HasFileTimeType = true
		am.FileTimeType = metadataTimeTypeName(uint32(cam.fileTimeType))
	}
	if am.ArchiveCommentState == metadataCommentPresent {
		text, ok := metadataText(cam.comment, cam.commentLen)
		if ok {
			am.ArchiveComment = text
		} else {
			am.ArchiveCommentState = metadataCommentUnsupported
		}
	} else if cam.commentLen != 0 {
		return &OpenError{Status: StatusFailed, Message: "archive metadata comment length is inconsistent"}
	}
	if err := meta(&am); err != nil {
		return err
	}

	for i := uint32(0); i < uint32(cinfo.itemCount); i++ {
		var cm C.NZItemMetadata
		if !bool(C.nz_get_item_metadata(archive, C.uint32_t(i), &cm)) {
			return &OpenError{Status: StatusUnsupported, Message: fmt.Sprintf("item metadata of item %d is unavailable or exceeds the text limit", i)}
		}
		if uint32(cm.index) != i {
			return &OpenError{Status: StatusFailed, Message: fmt.Sprintf("metadata index %d does not match item %d", uint32(cm.index), i)}
		}
		if cm.path == nil && cm.pathLen != 0 {
			return &OpenError{Status: StatusFailed, Message: fmt.Sprintf("metadata path of item %d is missing", i)}
		}
		itemPath, ok := metadataText(cm.path, cm.pathLen)
		if !ok {
			return &OpenError{Status: StatusUnsupported, Message: fmt.Sprintf("metadata path of item %d exceeds the text limit", i)}
		}
		it := ItemMetadata{
			Index:         i,
			Path:          itemPath,
			HasMTime:      bool(cm.hasMTime),
			MTimeFiletime: uint64(cm.mtimeFiletime),
			MTimePrec:     uint32(cm.mtimePrec),
			MTimeNs100:    uint32(cm.mtimeNs100),
			HasPosixMode:  bool(cm.hasPosixMode),
			PosixMode:     uint32(cm.posixMode),
			CommentState:  metadataStateFromC(cm.commentState),
		}
		if bool(cm.hasTimeType) {
			it.HasTimeType = true
			it.TimeType = metadataTimeTypeName(uint32(cm.timeType))
		}
		if it.CommentState == metadataCommentPresent {
			text, ok := metadataText(cm.comment, cm.commentLen)
			if ok {
				it.Comment = text
			} else {
				it.CommentState = metadataCommentUnsupported
			}
		} else if cm.commentLen != 0 {
			return &OpenError{Status: StatusFailed, Message: fmt.Sprintf("metadata comment of item %d is inconsistent", i)}
		}
		if includeAttrib {
			var ca C.NZItemAttrib
			if !bool(C.mygo_get_item_attrib(archive, C.uint32_t(i), &ca)) {
				return &OpenError{Status: StatusFailed, Message: fmt.Sprintf("item attrib of item %d could not be read", i)}
			}
			if uint32(ca.index) != i {
				return &OpenError{Status: StatusFailed, Message: fmt.Sprintf("attrib index %d does not match item %d", uint32(ca.index), i)}
			}
			it.HasAttrib = bool(ca.hasAttrib)
			it.Attrib = uint32(ca.attrib)
			if !it.HasAttrib && it.Attrib != 0 {
				return &OpenError{Status: StatusFailed, Message: fmt.Sprintf("item attrib of item %d is inconsistent", i)}
			}
		}
		if err := item(it); err != nil {
			return err
		}
	}
	return nil
}
