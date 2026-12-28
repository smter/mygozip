//go:build windows

package safefs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	winTestSystemSID = "S-1-5-18"
	winTestWorldSID  = "S-1-1-0"
	winTestAllAccess = uint32(0x1F01FF)
)

type winTestACE struct {
	typ   byte
	flags byte
	mask  uint32
	sid   string
}

type winTestACL struct {
	owner   string
	control uint16
	aces    []winTestACE
}

func currentTestUserSID(t *testing.T) string {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatalf("GetTokenUser: %v", err)
	}
	return user.User.Sid.String()
}

func testIsWine() bool {
	return windows.NewLazySystemDLL("ntdll.dll").NewProc("wine_get_version").Find() == nil
}

func testSIDString(t *testing.T, sid *windows.SID) string {
	t.Helper()
	var raw *uint16
	if err := windows.ConvertSidToStringSid(sid, &raw); err != nil {
		t.Fatalf("ConvertSidToStringSid: %v", err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(raw)))
	return windows.UTF16PtrToString(raw)
}

func parseTestACL(t *testing.T, sd *windows.SECURITY_DESCRIPTOR) winTestACL {
	t.Helper()
	if sd == nil {
		t.Fatal("GetSecurityInfo returned a nil descriptor")
	}
	base := unsafe.Pointer(sd)
	hdr := unsafe.Slice((*byte)(base), 20)
	out := winTestACL{control: uint16(hdr[2]) | uint16(hdr[3])<<8}
	if off := int(uint32(hdr[4]) | uint32(hdr[5])<<8 | uint32(hdr[6])<<16 | uint32(hdr[7])<<24); off != 0 {
		out.owner = testSIDString(t, (*windows.SID)(unsafe.Add(base, off)))
	}
	daclOff := int(uint32(hdr[16]) | uint32(hdr[17])<<8 | uint32(hdr[18])<<16 | uint32(hdr[19])<<24)
	if daclOff == 0 {
		return out
	}
	aclBase := unsafe.Add(base, daclOff)
	aclHdr := unsafe.Slice((*byte)(aclBase), 8)
	count := int(uint16(aclHdr[4]) | uint16(aclHdr[5])<<8)
	off := unsafe.Add(aclBase, 8)
	for i := 0; i < count; i++ {
		ace := unsafe.Slice((*byte)(off), 8)
		size := int(uint16(ace[2]) | uint16(ace[3])<<8)
		if size < 8 {
			t.Fatalf("DACL ACE %d has invalid size %d", i, size)
		}
		item := winTestACE{typ: ace[0], flags: ace[1]}
		if item.typ == windows.ACCESS_ALLOWED_ACE_TYPE {
			item.mask = *(*uint32)(unsafe.Add(off, 4))
			item.sid = testSIDString(t, (*windows.SID)(unsafe.Add(off, 8)))
		}
		out.aces = append(out.aces, item)
		off = unsafe.Add(off, size)
	}
	return out
}

func readTestACL(t *testing.T, path string) winTestACL {
	t.Helper()
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatalf("UTF16PtrFromString(%q): %v", path, err)
	}
	h, err := windows.CreateFile(p, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES, winShare, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatalf("open %q for security read: %v", path, err)
	}
	defer windows.CloseHandle(h)
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetSecurityInfo(%q): %v", path, err)
	}
	return parseTestACL(t, sd)
}

func testACLHasSID(acl winTestACL, sid string) bool {
	for _, ace := range acl.aces {
		if ace.sid == sid {
			return true
		}
	}
	return false
}

// setWorldReadableDir makes path grant Everyone full control with inheritance,
// simulating a user directory such as Downloads.
func setWorldReadableDir(t *testing.T, path string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;WD)(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
	if err != nil {
		t.Fatalf("build world-readable descriptor: %v", err)
	}
	base := unsafe.Pointer(sd)
	hdr := unsafe.Slice((*byte)(base), 20)
	daclOff := int(uint32(hdr[16]) | uint32(hdr[17])<<8 | uint32(hdr[18])<<16 | uint32(hdr[19])<<24)
	if daclOff == 0 {
		t.Fatal("world-readable descriptor has no DACL")
	}
	dacl := (*windows.ACL)(unsafe.Add(base, daclOff))
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatalf("SetNamedSecurityInfo(%q): %v", path, err)
	}
}

func assertPrivateTestACL(t *testing.T, label string, acl winTestACL, userSID string, directory bool) {
	t.Helper()
	if acl.owner != userSID {
		t.Errorf("%s: owner = %q, want current token user %q", label, acl.owner, userSID)
	}
	wantFlags := byte(0)
	if directory {
		wantFlags = windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE
	}
	seen := map[string]bool{}
	for _, ace := range acl.aces {
		if ace.typ != windows.ACCESS_ALLOWED_ACE_TYPE {
			t.Errorf("%s: ACE type = %d for %q, want ACCESS_ALLOWED", label, ace.typ, ace.sid)
			continue
		}
		if ace.sid != userSID && ace.sid != winTestSystemSID {
			t.Errorf("%s: DACL grants %q (flags 0x%02x, mask 0x%08x); only current user and SYSTEM are allowed", label, ace.sid, ace.flags, ace.mask)
		}
		if ace.flags != wantFlags {
			t.Errorf("%s: ACE for %q has flags 0x%02x, want 0x%02x", label, ace.sid, ace.flags, wantFlags)
		}
		if ace.mask != winTestAllAccess {
			t.Errorf("%s: ACE for %q has mask 0x%08x, want FILE_ALL_ACCESS 0x%08x", label, ace.sid, ace.mask, winTestAllAccess)
		}
		seen[ace.sid] = true
	}
	if acl.control&uint16(windows.SE_DACL_PRESENT) == 0 {
		t.Errorf("%s: control = 0x%04x, want SE_DACL_PRESENT", label, acl.control)
	}
	if !seen[userSID] || !seen[winTestSystemSID] || len(acl.aces) != 2 {
		t.Errorf("%s: DACL ACEs = %+v, want exactly current user and SYSTEM", label, acl.aces)
	}
	if !testIsWine() && acl.control&uint16(windows.SE_DACL_PROTECTED) == 0 {
		t.Errorf("%s: control = 0x%04x, want SE_DACL_PROTECTED", label, acl.control)
	}
}

func TestWindowsStagePrivateACL(t *testing.T) {
	userSID := currentTestUserSID(t)
	if testIsWine() {
		t.Log("Wine does not retain SE_DACL_PROTECTED on created objects; protected-flag preservation and real Windows DACL inheritance are unverified")
	}
	root, dir := newRoot(t)
	setWorldReadableDir(t, filepath.Dir(dir))
	setWorldReadableDir(t, dir)
	if acl := readTestACL(t, dir); !testACLHasSID(acl, winTestWorldSID) {
		t.Fatalf("test setup: root DACL is not world-readable: %+v", acl)
	}

	stage := newStage(t, root)
	stagePath := filepath.Join(dir, stage.name)
	assertPrivateTestACL(t, "stage", readTestACL(t, stagePath), userSID, true)

	if err := stage.Mkdir(mustParsePath(t, "sub/inner")); err != nil {
		t.Fatalf("Stage.Mkdir: %v", err)
	}
	writeStaged(t, stage, "sub/inner/data.txt", "secret")
	writeStaged(t, stage, "top.txt", "secret")

	assertPrivateTestACL(t, "stage/sub", readTestACL(t, filepath.Join(stagePath, "sub")), userSID, true)
	assertPrivateTestACL(t, "stage/sub/inner", readTestACL(t, filepath.Join(stagePath, "sub", "inner")), userSID, true)
	assertPrivateTestACL(t, "stage/sub/inner/data.txt", readTestACL(t, filepath.Join(stagePath, "sub", "inner", "data.txt")), userSID, false)
	assertPrivateTestACL(t, "stage/top.txt", readTestACL(t, filepath.Join(stagePath, "top.txt")), userSID, false)
	if _, err := root.Cleanup(stage); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
}

func TestWindowsStagePrivateACLUnsupportedFailsClosed(t *testing.T) {
	root, dir := newRoot(t)
	restore := privateStageSD
	t.Cleanup(func() { privateStageSD = restore })
	privateStageSD = func(bool) (*windows.SECURITY_DESCRIPTOR, error) {
		return nil, errors.New("synthetic private descriptor failure")
	}
	if _, err := root.Stage(); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Stage without private SD = %v, want ErrUnsupported", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".mygozip-staging-") {
			t.Fatalf("Stage created staging directory %q without the private DACL", e.Name())
		}
	}

	privateStageSD = restore
	stage := newStage(t, root)
	privateStageSD = func(bool) (*windows.SECURITY_DESCRIPTOR, error) {
		return nil, errors.New("synthetic private descriptor failure")
	}
	if err := stage.Mkdir(mustParsePath(t, "sub")); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Mkdir without private SD = %v, want ErrUnsupported", err)
	}
	if _, err := stage.OpenWrite(mustParsePath(t, "file.txt")); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("OpenWrite without private SD = %v, want ErrUnsupported", err)
	}
	assertHostAbsent(t, filepath.Join(dir, stage.name, "sub"))
	assertHostAbsent(t, filepath.Join(dir, stage.name, "file.txt"))
	if _, err := root.Cleanup(stage); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
}
