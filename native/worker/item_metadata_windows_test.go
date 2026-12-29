//go:build windows

package main

import (
	"syscall"
	"testing"
	"unsafe"
)

// Fake IInArchive for the raw kpidAttrib contract. Callbacks are installed in
// a real COM vtable and invoked through winCallMethod, so winReadItemAttrib
// and winItemMetadataWithAttrib run unchanged.
type winFakeAttribState struct {
	itemTable   []uint32
	path        string
	attribOK    bool
	attribVT    uint16
	attribValue uint32
	attribCalls int
	pathCalls   int
}

var winFakeAttrib winFakeAttribState

func winFakeAttribReset() {
	winFakeAttrib = winFakeAttribState{attribOK: true}
}

func winFakeAttribStub3(this, a, b uintptr) uintptr { return winEFail }

func winFakeAttribWriteBSTR(pv uintptr, s string) uintptr {
	p, err := winSysAllocBSTR(s)
	if err != nil {
		return winEFail
	}
	*(*propVariant)(winPtr(pv)) = propVariant{VT: 8, U0: uint64(p)}
	return winSOK
}

func winFakeAttribGetProperty(this, index, propID, pv uintptr) uintptr {
	winResetProp((*propVariant)(winPtr(pv)))
	switch uint32(propID) {
	case winKpidPath, winKpidName:
		winFakeAttrib.pathCalls++
		if winFakeAttrib.path != "" {
			return winFakeAttribWriteBSTR(pv, winFakeAttrib.path)
		}
	case winKpidAttrib:
		winFakeAttrib.attribCalls++
		if !winFakeAttrib.attribOK {
			return winEFail
		}
		p := (*propVariant)(winPtr(pv))
		p.VT = winFakeAttrib.attribVT
		if winFakeAttrib.attribVT == 19 {
			p.U0 = uint64(winFakeAttrib.attribValue)
		}
		return winSOK
	}
	return winEFail
}

func winFakeAttribItemCount(this, out uintptr) uintptr {
	*(*uint32)(winPtr(out)) = uint32(len(winFakeAttrib.itemTable))
	return winSOK
}

func winFakeAttribItemInfo(this, index, name, id, vt uintptr) uintptr {
	i := int(index)
	if i >= len(winFakeAttrib.itemTable) {
		return winEFail
	}
	*(*uintptr)(winPtr(name)) = 0
	*(*uint32)(winPtr(id)) = winFakeAttrib.itemTable[i]
	*(*uint16)(winPtr(vt)) = 19
	return winSOK
}

var (
	winFakeAttribCBStub        = syscall.NewCallback(winFakeAttribStub3)
	winFakeAttribCBGetProperty = syscall.NewCallback(winFakeAttribGetProperty)
	winFakeAttribCBItemCount   = syscall.NewCallback(winFakeAttribItemCount)
	winFakeAttribCBItemInfo    = syscall.NewCallback(winFakeAttribItemInfo)
)

func winFakeAttribArchive(t *testing.T) (uintptr, func()) {
	t.Helper()
	vt := winMakeVtable(
		winFakeAttribCBStub, winFakeAttribCBStub, winFakeAttribCBStub,
		winFakeAttribCBStub, winFakeAttribCBStub, winFakeAttribCBStub,
		winFakeAttribCBGetProperty, winFakeAttribCBStub, winFakeAttribCBStub,
		winFakeAttribCBItemCount, winFakeAttribCBItemInfo,
		winFakeAttribCBStub, winFakeAttribCBStub,
	)
	obj := winHeapAlloc(unsafe.Sizeof(uintptr(0)))
	*(*uintptr)(winPtr(obj)) = vt
	return obj, func() {
		winHeapFree(obj)
		winHeapFree(vt)
	}
}

func TestWinReadItemAttribStates(t *testing.T) {
	defer winFakeAttribReset()
	fake, cleanup := winFakeAttribArchive(t)
	defer cleanup()
	cases := []struct {
		name       string
		vt         uint16
		value      uint32
		ok         bool
		wantAttrib uint32
		wantHas    bool
		wantErr    bool
	}{
		{"VT_UI4 zero is present", 19, 0, true, 0, true, false},
		{"VT_UI4 0644 raw is present", 19, 0x81a48020, true, 0x81a48020, true, false},
		{"VT_EMPTY is known absence", 0, 0, true, 0, false, false},
		{"HRESULT failure is a query error", 0, 0, false, 0, false, true},
		{"VT_UI8 is a query error", 21, 7, true, 0, false, true},
		{"VT_NULL is a query error", 1, 0, true, 0, false, true},
		{"VT_BOOL is a query error", 11, 1, true, 0, false, true},
	}
	for _, c := range cases {
		winFakeAttribReset()
		winFakeAttrib.attribVT = c.vt
		winFakeAttrib.attribValue = c.value
		winFakeAttrib.attribOK = c.ok
		attrib, has, err := winReadItemAttrib(fake, 0, 1)
		if (err != nil) != c.wantErr || attrib != c.wantAttrib || has != c.wantHas {
			t.Errorf("%s: got attrib=0x%08x has=%v err=%v, want 0x%08x/%v/err=%v", c.name, attrib, has, err, c.wantAttrib, c.wantHas, c.wantErr)
		}
	}
	// Index and archive bounds fail before touching GetProperty.
	winFakeAttribReset()
	winFakeAttrib.attribVT = 19
	winFakeAttrib.attribValue = 0x81a48020
	if _, _, err := winReadItemAttrib(fake, 1, 1); err == nil {
		t.Fatal("out-of-range index accepted")
	}
	if winFakeAttrib.attribCalls != 0 {
		t.Fatalf("GetProperty(kpidAttrib) called %d times for an out-of-range index", winFakeAttrib.attribCalls)
	}
	if _, _, err := winReadItemAttrib(0, 0, 1); err == nil {
		t.Fatal("nil archive accepted")
	}
	if _, _, err := winReadItemAttrib(fake, 0, 0); err == nil {
		t.Fatal("zero item count accepted an index")
	}
}

func TestWinItemMetadataWithAttribUsesGetProperty(t *testing.T) {
	defer winFakeAttribReset()
	fake, cleanup := winFakeAttribArchive(t)
	defer cleanup()
	winFakeAttribReset()
	winFakeAttrib.path = "file.txt"
	winFakeAttrib.itemTable = []uint32{winKpidPath, winKpidAttrib}
	winFakeAttrib.attribVT = 19
	winFakeAttrib.attribValue = 0x81a48020
	it, err := winItemMetadataWithAttrib(fake, 0, 1, false)
	if err != nil {
		t.Fatalf("winItemMetadataWithAttrib: %v", err)
	}
	if it.Path != "file.txt" || !it.HasAttrib || it.Attrib != 0x81a48020 {
		t.Fatalf("item = %+v, want file.txt with 0x81a48020", it)
	}
	if winFakeAttrib.attribCalls != 1 {
		t.Fatalf("GetProperty(kpidAttrib) calls = %d, want 1", winFakeAttrib.attribCalls)
	}
	// The legacy path must not query kpidAttrib at all.
	old, err := winItemMetadata(fake, 0, false)
	if err != nil {
		t.Fatalf("winItemMetadata: %v", err)
	}
	if old.HasAttrib || old.Attrib != 0 {
		t.Fatalf("legacy metadata gained attrib fields: %+v", old)
	}
	if winFakeAttrib.attribCalls != 1 {
		t.Fatalf("legacy path queried kpidAttrib: calls = %d", winFakeAttrib.attribCalls)
	}
	// Known absence is an explicit false/0 without an error.
	winFakeAttribReset()
	winFakeAttrib.path = "none.txt"
	winFakeAttrib.attribVT = 0
	it, err = winItemMetadataWithAttrib(fake, 0, 1, false)
	if err != nil || it.HasAttrib || it.Attrib != 0 {
		t.Fatalf("known absence item = %+v err = %v", it, err)
	}
	// A wrong PROPVARIANT type fails the query instead of becoming absence.
	winFakeAttribReset()
	winFakeAttrib.path = "bad.txt"
	winFakeAttrib.attribVT = 21
	winFakeAttrib.attribValue = 5
	if _, err := winItemMetadataWithAttrib(fake, 0, 1, false); err == nil {
		t.Fatal("wrong PROPVARIANT type reported as a successful absence")
	}
}

func TestWinItemAttribFeatureAvailability(t *testing.T) {
	base := platformBackend
	defer func() { platformBackend = base }()
	platformBackend = &winComBackend{}
	if !supportsItemAttrib() {
		t.Fatal("winComBackend did not advertise item attrib")
	}
	count := 0
	for _, f := range advertisedProtocolFeatures() {
		if f == itemAttribFeature {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("advertisedProtocolFeatures = %v, itemAttrib count = %d", advertisedProtocolFeatures(), count)
	}
}
