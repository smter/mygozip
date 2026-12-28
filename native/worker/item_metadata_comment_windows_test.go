//go:build windows

package main

import (
	"syscall"
	"testing"
	"unicode/utf16"
	"unsafe"
)

// Fake IInArchive for the Windows comment contract. The callbacks below are
// installed in a COM vtable and invoked through winCallMethod exactly like the
// real handler, so the test exercises winAdvertisesProp, winItemMetadata and
// winReadArchiveComment instead of replacing them.
type winFakeCommentState struct {
	itemTable           []uint32
	archiveTable        []uint32
	failItemCount       bool
	failArchiveCount    bool
	failItemInfoAt      int
	failArchiveInfoAt   int
	path                string
	itemComment         string
	itemCommentOK       bool
	archiveComment      string
	archiveCommentOK    bool
	itemCommentCalls    int
	archiveCommentCalls int
}

var winFakeComment winFakeCommentState

func winFakeCommentReset() {
	winFakeComment = winFakeCommentState{failItemInfoAt: -1, failArchiveInfoAt: -1}
}

func winFakeWriteBSTR(pv uintptr, s string) uintptr {
	p, err := winSysAllocBSTR(s)
	if err != nil {
		return winEFail
	}
	*(*propVariant)(winPtr(pv)) = propVariant{VT: 8, U0: uint64(p)}
	return winSOK
}

func winFakeStub3(this, a, b uintptr) uintptr { return winEFail }

func winFakeGetProperty(this, index, propID, pv uintptr) uintptr {
	winResetProp((*propVariant)(winPtr(pv)))
	switch uint32(propID) {
	case winKpidPath, winKpidName:
		if winFakeComment.path != "" {
			return winFakeWriteBSTR(pv, winFakeComment.path)
		}
	case winKpidComment:
		winFakeComment.itemCommentCalls++
		if winFakeComment.itemCommentOK {
			return winFakeWriteBSTR(pv, winFakeComment.itemComment)
		}
	}
	return winEFail
}

func winFakeGetArchiveProperty(this, propID, pv uintptr) uintptr {
	winResetProp((*propVariant)(winPtr(pv)))
	if uint32(propID) == winKpidComment {
		winFakeComment.archiveCommentCalls++
		if winFakeComment.archiveCommentOK {
			return winFakeWriteBSTR(pv, winFakeComment.archiveComment)
		}
	}
	return winEFail
}

func winFakeGetItemCount(this, out uintptr) uintptr {
	if winFakeComment.failItemCount {
		return winEFail
	}
	*(*uint32)(winPtr(out)) = uint32(len(winFakeComment.itemTable))
	return winSOK
}

func winFakeGetItemInfo(this, index, name, id, vt uintptr) uintptr {
	i := int(index)
	if i >= len(winFakeComment.itemTable) || i == winFakeComment.failItemInfoAt {
		return winEFail
	}
	*(*uintptr)(winPtr(name)) = 0
	*(*uint32)(winPtr(id)) = winFakeComment.itemTable[i]
	*(*uint16)(winPtr(vt)) = 19
	return winSOK
}

func winFakeGetArchiveCount(this, out uintptr) uintptr {
	if winFakeComment.failArchiveCount {
		return winEFail
	}
	*(*uint32)(winPtr(out)) = uint32(len(winFakeComment.archiveTable))
	return winSOK
}

func winFakeGetArchiveInfo(this, index, name, id, vt uintptr) uintptr {
	i := int(index)
	if i >= len(winFakeComment.archiveTable) || i == winFakeComment.failArchiveInfoAt {
		return winEFail
	}
	*(*uintptr)(winPtr(name)) = 0
	*(*uint32)(winPtr(id)) = winFakeComment.archiveTable[i]
	*(*uint16)(winPtr(vt)) = 19
	return winSOK
}

var (
	winFakeCBStub         = syscall.NewCallback(winFakeStub3)
	winFakeCBGetProperty  = syscall.NewCallback(winFakeGetProperty)
	winFakeCBGetArcProp   = syscall.NewCallback(winFakeGetArchiveProperty)
	winFakeCBItemCount    = syscall.NewCallback(winFakeGetItemCount)
	winFakeCBItemInfo     = syscall.NewCallback(winFakeGetItemInfo)
	winFakeCBArchiveCount = syscall.NewCallback(winFakeGetArchiveCount)
	winFakeCBArchiveInfo  = syscall.NewCallback(winFakeGetArchiveInfo)
)

func winFakeCommentArchive(t *testing.T) (uintptr, func()) {
	t.Helper()
	vt := winMakeVtable(
		winFakeCBStub, winFakeCBStub, winFakeCBStub,
		winFakeCBStub, winFakeCBStub, winFakeCBStub,
		winFakeCBGetProperty, winFakeCBStub, winFakeCBGetArcProp,
		winFakeCBItemCount, winFakeCBItemInfo,
		winFakeCBArchiveCount, winFakeCBArchiveInfo,
	)
	obj := winHeapAlloc(unsafe.Sizeof(uintptr(0)))
	*(*uintptr)(winPtr(obj)) = vt
	return obj, func() {
		winHeapFree(obj)
		winHeapFree(vt)
	}
}

func winTestUTF16LE(s string) []byte {
	u := utf16.Encode([]rune(s))
	out := make([]byte, 2*len(u))
	for i, c := range u {
		out[2*i] = byte(c)
		out[2*i+1] = byte(c >> 8)
	}
	return out
}

func TestWinCommentFromPropDeclarationPrecedence(t *testing.T) {
	bstr := func(s string) winProp { return winProp{vt: 8, raw: winTestUTF16LE(s)} }
	cases := []struct {
		name       string
		v          winProp
		ok         bool
		advertised bool
		wantState  string
		wantValue  string
	}{
		{"undeclared BSTR is unsupported", bstr("should-not-leak"), true, false, metadataCommentUnsupported, ""},
		{"undeclared VT_EMPTY is unsupported", winProp{vt: 0}, true, false, metadataCommentUnsupported, ""},
		{"undeclared error is unsupported", winProp{}, false, false, metadataCommentUnsupported, ""},
		{"declared BSTR present", bstr("hello"), true, true, metadataCommentPresent, "hello"},
		{"declared empty BSTR present", bstr(""), true, true, metadataCommentPresent, ""},
		{"declared NUL BSTR present", bstr("a\x00b"), true, true, metadataCommentPresent, "a\x00b"},
		{"declared VT_EMPTY absent", winProp{vt: 0}, true, true, metadataCommentAbsent, ""},
		{"declared HR failure invalid", winProp{}, false, true, metadataCommentInvalid, ""},
		{"declared non-BSTR invalid", winProp{vt: 19, u64: 7}, true, true, metadataCommentInvalid, ""},
		{"declared odd UTF-16 invalid", winProp{vt: 8, raw: []byte{0x41}}, true, true, metadataCommentInvalid, ""},
		{"declared lone surrogate invalid", winProp{vt: 8, raw: []byte{0x00, 0xd8}}, true, true, metadataCommentInvalid, ""},
		{"declared over limit unsupported", winProp{vt: 8, raw: make([]byte, 2*(itemMetadataMaxTextBytes+1))}, true, true, metadataCommentUnsupported, ""},
	}
	for _, c := range cases {
		state, value := winCommentFromProp(c.v, c.ok, c.advertised)
		if state != c.wantState || value != c.wantValue {
			t.Errorf("%s: got (%q, %q), want (%q, %q)", c.name, state, value, c.wantState, c.wantValue)
		}
	}
}

func TestWinItemCommentDeclarationGateSkipsGetProperty(t *testing.T) {
	defer winFakeCommentReset()
	fake, cleanup := winFakeCommentArchive(t)
	defer cleanup()

	// Table lists another property only; a stray BSTR value must not be read
	// and must not turn into present.
	winFakeCommentReset()
	winFakeComment.path = "file.txt"
	winFakeComment.itemTable = []uint32{winKpidPath}
	winFakeComment.itemCommentOK = true
	winFakeComment.itemComment = "stray-value"
	declared := winAdvertisesProp(fake, winKpidComment, false)
	if declared {
		t.Fatal("GetPropertyInfo table without kpidComment reported declared")
	}
	it, err := winItemMetadata(fake, 0, declared)
	if err != nil {
		t.Fatalf("winItemMetadata: %v", err)
	}
	if it.Path != "file.txt" {
		t.Fatalf("item path = %q", it.Path)
	}
	if it.CommentState != metadataCommentUnsupported || it.Comment != "" {
		t.Fatalf("item comment state/value = %q/%q", it.CommentState, it.Comment)
	}
	if winFakeComment.itemCommentCalls != 0 {
		t.Fatalf("GetProperty(kpidComment) called %d times for undeclared property", winFakeComment.itemCommentCalls)
	}

	// Declared property: GetProperty is called and its BSTR becomes present.
	winFakeCommentReset()
	winFakeComment.path = "file.txt"
	winFakeComment.itemTable = []uint32{winKpidPath, winKpidComment}
	winFakeComment.itemCommentOK = true
	winFakeComment.itemComment = "hello-comment"
	declared = winAdvertisesProp(fake, winKpidComment, false)
	if !declared {
		t.Fatal("GetPropertyInfo table with kpidComment reported undeclared")
	}
	it, err = winItemMetadata(fake, 0, declared)
	if err != nil {
		t.Fatalf("winItemMetadata declared: %v", err)
	}
	if it.CommentState != metadataCommentPresent || it.Comment != "hello-comment" {
		t.Fatalf("declared item comment = %q/%q", it.CommentState, it.Comment)
	}
	if winFakeComment.itemCommentCalls != 1 {
		t.Fatalf("declared GetProperty(kpidComment) calls = %d, want 1", winFakeComment.itemCommentCalls)
	}

	// Declaration table read fails: support is unknown, fail closed, and no
	// GetProperty(kpidComment) is attempted.
	winFakeCommentReset()
	winFakeComment.path = "file.txt"
	winFakeComment.itemTable = []uint32{winKpidComment}
	winFakeComment.failItemInfoAt = 0
	winFakeComment.itemCommentOK = true
	winFakeComment.itemComment = "stray-value"
	declared = winAdvertisesProp(fake, winKpidComment, false)
	if declared {
		t.Fatal("GetPropertyInfo failure reported declared")
	}
	it, err = winItemMetadata(fake, 0, declared)
	if err != nil {
		t.Fatalf("winItemMetadata unknown: %v", err)
	}
	if it.CommentState != metadataCommentUnsupported || winFakeComment.itemCommentCalls != 0 {
		t.Fatalf("unknown support = %q calls=%d", it.CommentState, winFakeComment.itemCommentCalls)
	}

	// GetNumberOfProperties fails: unknown support, fail closed, no getter.
	winFakeCommentReset()
	winFakeComment.path = "file.txt"
	winFakeComment.itemTable = []uint32{winKpidComment}
	winFakeComment.failItemCount = true
	winFakeComment.itemCommentOK = true
	winFakeComment.itemComment = "stray-value"
	declared = winAdvertisesProp(fake, winKpidComment, false)
	it, err = winItemMetadata(fake, 0, declared)
	if err != nil {
		t.Fatalf("winItemMetadata count failure: %v", err)
	}
	if declared || it.CommentState != metadataCommentUnsupported || winFakeComment.itemCommentCalls != 0 {
		t.Fatalf("count failure declared=%v state=%q calls=%d", declared, it.CommentState, winFakeComment.itemCommentCalls)
	}

	// kpidComment was enumerated before a later info failure: it stays declared.
	winFakeCommentReset()
	winFakeComment.path = "file.txt"
	winFakeComment.itemTable = []uint32{winKpidComment, winKpidPath}
	winFakeComment.failItemInfoAt = 1
	winFakeComment.itemCommentOK = true
	winFakeComment.itemComment = "hello-comment"
	declared = winAdvertisesProp(fake, winKpidComment, false)
	if !declared {
		t.Fatal("kpidComment before info failure should stay declared")
	}
	it, err = winItemMetadata(fake, 0, declared)
	if err != nil {
		t.Fatalf("winItemMetadata mixed: %v", err)
	}
	if it.CommentState != metadataCommentPresent || it.Comment != "hello-comment" {
		t.Fatalf("mixed declared item comment = %q/%q", it.CommentState, it.Comment)
	}

	// Declared, but GetProperty fails: invalid, never a fake empty comment.
	winFakeCommentReset()
	winFakeComment.path = "file.txt"
	winFakeComment.itemTable = []uint32{winKpidComment}
	winFakeComment.itemCommentOK = false
	declared = winAdvertisesProp(fake, winKpidComment, false)
	it, err = winItemMetadata(fake, 0, declared)
	if err != nil {
		t.Fatalf("winItemMetadata declared failure: %v", err)
	}
	if it.CommentState != metadataCommentInvalid || it.Comment != "" {
		t.Fatalf("declared failed prop = %q/%q", it.CommentState, it.Comment)
	}
}

func TestWinArchiveCommentDeclarationGateSkipsGetArchiveProperty(t *testing.T) {
	defer winFakeCommentReset()
	fake, cleanup := winFakeCommentArchive(t)
	defer cleanup()

	winFakeCommentReset()
	winFakeComment.archiveTable = []uint32{winKpidPath}
	winFakeComment.archiveCommentOK = true
	winFakeComment.archiveComment = "stray-archive"
	declared := winAdvertisesProp(fake, winKpidComment, true)
	if declared {
		t.Fatal("archive table without kpidComment reported declared")
	}
	state, value := winReadArchiveComment(fake, declared)
	if state != metadataCommentUnsupported || value != "" || winFakeComment.archiveCommentCalls != 0 {
		t.Fatalf("undeclared archive comment = %q/%q calls=%d", state, value, winFakeComment.archiveCommentCalls)
	}

	winFakeCommentReset()
	winFakeComment.archiveTable = []uint32{winKpidComment}
	winFakeComment.archiveCommentOK = true
	winFakeComment.archiveComment = "archive-comment"
	declared = winAdvertisesProp(fake, winKpidComment, true)
	if !declared {
		t.Fatal("archive table with kpidComment reported undeclared")
	}
	state, value = winReadArchiveComment(fake, declared)
	if state != metadataCommentPresent || value != "archive-comment" || winFakeComment.archiveCommentCalls != 1 {
		t.Fatalf("declared archive comment = %q/%q calls=%d", state, value, winFakeComment.archiveCommentCalls)
	}

	winFakeCommentReset()
	winFakeComment.archiveTable = []uint32{winKpidComment}
	winFakeComment.failArchiveInfoAt = 0
	winFakeComment.archiveCommentOK = true
	winFakeComment.archiveComment = "stray-archive"
	declared = winAdvertisesProp(fake, winKpidComment, true)
	state, value = winReadArchiveComment(fake, declared)
	if declared || state != metadataCommentUnsupported || value != "" || winFakeComment.archiveCommentCalls != 0 {
		t.Fatalf("archive unknown support declared=%v state=%q value=%q calls=%d", declared, state, value, winFakeComment.archiveCommentCalls)
	}

	winFakeCommentReset()
	winFakeComment.archiveTable = []uint32{winKpidComment}
	winFakeComment.failArchiveCount = true
	winFakeComment.archiveCommentOK = true
	winFakeComment.archiveComment = "stray-archive"
	declared = winAdvertisesProp(fake, winKpidComment, true)
	state, value = winReadArchiveComment(fake, declared)
	if declared || state != metadataCommentUnsupported || value != "" || winFakeComment.archiveCommentCalls != 0 {
		t.Fatalf("archive count failure declared=%v state=%q value=%q calls=%d", declared, state, value, winFakeComment.archiveCommentCalls)
	}

	winFakeCommentReset()
	winFakeComment.archiveTable = []uint32{winKpidComment, winKpidPath}
	winFakeComment.failArchiveInfoAt = 1
	winFakeComment.archiveCommentOK = true
	winFakeComment.archiveComment = "archive-comment"
	declared = winAdvertisesProp(fake, winKpidComment, true)
	state, value = winReadArchiveComment(fake, declared)
	if !declared || state != metadataCommentPresent || value != "archive-comment" {
		t.Fatalf("archive seen-before-failure declared=%v state=%q value=%q", declared, state, value)
	}
}

// A declaration-table read failure before a later kpidComment entry must stay
// unknown: winAdvertisesProp returns false at the first failed info call, the
// comment getter is never invoked, and a later retry after the table recovers
// can report declared again (no unknown result is cached).
func TestWinCommentDeclarationFailureOrder(t *testing.T) {
	defer winFakeCommentReset()
	fake, cleanup := winFakeCommentArchive(t)
	defer cleanup()

	// Item: index 0 info fails, index 1 would be kpidComment.
	winFakeCommentReset()
	winFakeComment.path = "file.txt"
	winFakeComment.itemTable = []uint32{winKpidPath, winKpidComment}
	winFakeComment.failItemInfoAt = 0
	winFakeComment.itemCommentOK = true
	winFakeComment.itemComment = "stray-value"
	declared := winAdvertisesProp(fake, winKpidComment, false)
	if declared {
		t.Fatal("failed item info entry before later kpidComment reported declared")
	}
	it, err := winItemMetadata(fake, 0, declared)
	if err != nil {
		t.Fatalf("winItemMetadata failed-before-comment: %v", err)
	}
	if it.CommentState != metadataCommentUnsupported || it.Comment != "" || winFakeComment.itemCommentCalls != 0 {
		t.Fatalf("failed-before-comment item = %q/%q calls=%d", it.CommentState, it.Comment, winFakeComment.itemCommentCalls)
	}

	// Retry after the declaration table recovers: unknown was not cached.
	winFakeComment.failItemInfoAt = -1
	declared = winAdvertisesProp(fake, winKpidComment, false)
	if !declared {
		t.Fatal("item declaration retry should report declared")
	}
	it, err = winItemMetadata(fake, 0, declared)
	if err != nil {
		t.Fatalf("winItemMetadata retry: %v", err)
	}
	if it.CommentState != metadataCommentPresent || it.Comment != "stray-value" || winFakeComment.itemCommentCalls != 1 {
		t.Fatalf("retry item = %q/%q calls=%d", it.CommentState, it.Comment, winFakeComment.itemCommentCalls)
	}

	// Archive: index 0 info fails, index 1 would be kpidComment.
	winFakeCommentReset()
	winFakeComment.archiveTable = []uint32{winKpidPath, winKpidComment}
	winFakeComment.failArchiveInfoAt = 0
	winFakeComment.archiveCommentOK = true
	winFakeComment.archiveComment = "stray-archive"
	declared = winAdvertisesProp(fake, winKpidComment, true)
	if declared {
		t.Fatal("failed archive info entry before later kpidComment reported declared")
	}
	state, value := winReadArchiveComment(fake, declared)
	if state != metadataCommentUnsupported || value != "" || winFakeComment.archiveCommentCalls != 0 {
		t.Fatalf("failed-before-comment archive = %q/%q calls=%d", state, value, winFakeComment.archiveCommentCalls)
	}

	// Retry after the archive table recovers.
	winFakeComment.failArchiveInfoAt = -1
	declared = winAdvertisesProp(fake, winKpidComment, true)
	if !declared {
		t.Fatal("archive declaration retry should report declared")
	}
	state, value = winReadArchiveComment(fake, declared)
	if state != metadataCommentPresent || value != "stray-archive" || winFakeComment.archiveCommentCalls != 1 {
		t.Fatalf("retry archive = %q/%q calls=%d", state, value, winFakeComment.archiveCommentCalls)
	}
}
