//go:build windows

package sfxruntime

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"mygozip/internal/safefs"
)

const (
	// winDirAccess lists/traverses/reads attributes and allows adding children.
	winDirAccess = windows.FILE_LIST_DIRECTORY | windows.FILE_TRAVERSE |
		windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE | 0x2 | 0x4 | 0x40
	winShare    = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	winOpenOpts = windows.FILE_OPEN_REPARSE_POINT | windows.FILE_SYNCHRONOUS_IO_NONALERT
)

var getTempPath2W = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetTempPath2W")

// winPrivateSD builds the protected owner+SYSTEM DACL used for the private
// per-run directory and every file created inside it. Directories carry OICI
// inheritance; files carry an explicit protected DACL at creation time. There
// is no public-ACL fallback.
func winPrivateSD(inherit bool) (*windows.SECURITY_DESCRIPTOR, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("read current token user: %w", err)
	}
	if user.User.Sid == nil {
		return nil, errors.New("current token user has no SID")
	}
	sid := user.User.Sid.String()
	flags := ""
	if inherit {
		flags = "OICI"
	}
	sddl := "O:" + sid + "D:P(A;" + flags + ";FA;;;SY)(A;" + flags + ";FA;;;" + sid + ")"
	return windows.SecurityDescriptorFromString(sddl)
}

// winFileAllAccess is FILE_ALL_ACCESS (STANDARD_RIGHTS_REQUIRED | SYNCHRONIZE |
// 0x1FF), the exact mask granted by the private SDDL.
const winFileAllAccess = 0x1F01FF

// winVerifyPrivateSecurity is the production DACL gate for a freshly created
// private directory or file. It is a variable only so package tests can
// substitute a controlled fake to exercise the surrounding flow on platforms
// that cannot persist SE_DACL_PROTECTED (Wine); the shipped value is the
// strict check and never consults the environment, the OS name or a config
// flag. The production default fails closed when the platform cannot confirm
// the protected owner+SYSTEM DACL.
var winVerifyPrivateSecurity = verifyPrivateSecurityHandle

// verifyPrivateSecurityHandle reads the security descriptor of an open handle
// (the same handle used to create the object, so there is no path TOCTOU) and
// enforces checkPrivateSecurityDescriptor.
func verifyPrivateSecurityHandle(h windows.Handle, wantInherit bool) error {
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read the private security descriptor: %w", err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || user.User.Sid == nil {
		return fmt.Errorf("read the current user SID: %w", err)
	}
	return checkPrivateSecurityDescriptor(sd, user.User.Sid, wantInherit)
}

// checkPrivateSecurityDescriptor enforces the exact private DACL policy: the
// owner is the current user, the DACL is protected (SE_DACL_PROTECTED), and it
// contains exactly two ACCESS_ALLOWED ACEs (SYSTEM and the current user, both
// FILE_ALL_ACCESS) with no inherited ACEs and no other flags. wantInherit
// selects the directory form (OI|CI) or the file form (no inheritance).
func checkPrivateSecurityDescriptor(sd *windows.SECURITY_DESCRIPTOR, user *windows.SID, wantInherit bool) error {
	if sd == nil || user == nil {
		return errors.New("missing security descriptor or user SID")
	}
	control, _, err := sd.Control()
	if err != nil {
		return fmt.Errorf("read DACL control: %w", err)
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		return errors.New("the private DACL is not protected (SE_DACL_PROTECTED is absent)")
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("read owner: %w", err)
	}
	if !windows.EqualSid(owner, user) {
		return errors.New("the private object owner is not the current user")
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return fmt.Errorf("read DACL: %w", err)
	}
	if dacl.AceCount != 2 {
		return fmt.Errorf("the private DACL has %d ACEs, want exactly 2 (SYSTEM and current user)", dacl.AceCount)
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return fmt.Errorf("build SYSTEM SID: %w", err)
	}
	wantFlags := byte(0)
	if wantInherit {
		wantFlags = windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE
	}
	var sawUser, sawSystem bool
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return fmt.Errorf("read ACE %d: %w", i, err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return fmt.Errorf("the private DACL has a non-allow ACE (type %d)", ace.Header.AceType)
		}
		if ace.Header.AceFlags&windows.INHERITED_ACE != 0 {
			return errors.New("the private DACL has an inherited ACE")
		}
		if ace.Header.AceFlags != wantFlags {
			return fmt.Errorf("the private DACL ACE flags are 0x%x, want 0x%x", ace.Header.AceFlags, wantFlags)
		}
		if ace.Mask != winFileAllAccess {
			return fmt.Errorf("the private DACL ACE mask is 0x%x, want FILE_ALL_ACCESS", uint32(ace.Mask))
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		switch {
		case windows.EqualSid(sid, user):
			if sawUser {
				return errors.New("the private DACL has a duplicate current-user ACE")
			}
			sawUser = true
		case windows.EqualSid(sid, system):
			if sawSystem {
				return errors.New("the private DACL has a duplicate SYSTEM ACE")
			}
			sawSystem = true
		default:
			return fmt.Errorf("the private DACL grants access to a foreign SID %s", sid.String())
		}
	}
	if !sawUser || !sawSystem {
		return errors.New("the private DACL lacks the current-user or SYSTEM ACE")
	}
	return nil
}

type winAttrTagInfo struct {
	FileAttributes uint32
	ReparseTag     uint32
}

type winFileIDInfo struct {
	VolumeSerialNumber uint64
	FileID             [16]byte
}

type winFileStandardInfo struct {
	AllocationSize int64
	EndOfFile      int64
	NumberOfLinks  uint32
	DeletePending  byte
	Directory      byte
}

type winFileIDBothDirInfo struct {
	NextEntryOffset uint32
	FileIndex       uint32
	CreationTime    int64
	LastAccessTime  int64
	LastWriteTime   int64
	ChangeTime      int64
	EndOfFile       int64
	AllocationSize  int64
	FileAttributes  uint32
	FileNameLength  uint32
	EaSize          uint32
	ShortNameLength int8
	ShortName       [12]uint16
	FileID          int64
	FileName        [1]uint16
}

func winMapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, windows.STATUS_OBJECT_NAME_NOT_FOUND),
		errors.Is(err, windows.STATUS_OBJECT_PATH_NOT_FOUND),
		errors.Is(err, windows.STATUS_NO_SUCH_FILE),
		errors.Is(err, windows.ERROR_FILE_NOT_FOUND),
		errors.Is(err, windows.ERROR_PATH_NOT_FOUND):
		return fmt.Errorf("%w: %v", fs.ErrNotExist, err)
	case errors.Is(err, windows.STATUS_OBJECT_NAME_COLLISION),
		errors.Is(err, windows.STATUS_OBJECT_NAME_EXISTS),
		errors.Is(err, windows.ERROR_FILE_EXISTS),
		errors.Is(err, windows.ERROR_ALREADY_EXISTS):
		return fmt.Errorf("%w: %v", fs.ErrExist, err)
	case errors.Is(err, windows.STATUS_REPARSE_POINT_ENCOUNTERED),
		errors.Is(err, windows.STATUS_NOT_A_DIRECTORY),
		errors.Is(err, windows.STATUS_FILE_IS_A_DIRECTORY):
		return fmt.Errorf("not a plain directory/file: %w", err)
	default:
		return err
	}
}

func winAttrTag(h windows.Handle) (winAttrTagInfo, error) {
	var info winAttrTagInfo
	err := windows.GetFileInformationByHandleEx(h, uint32(windows.FileAttributeTagInfo),
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	return info, err
}

func winFileID(h windows.Handle) (safefs.FileIdentity, error) {
	var info winFileIDInfo
	err := windows.GetFileInformationByHandleEx(h, uint32(windows.FileIdInfo),
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err != nil {
		return safefs.FileIdentity{}, err
	}
	var id safefs.FileIdentity
	id.Volume = info.VolumeSerialNumber
	id.ID = info.FileID
	return id, nil
}

func winFileSize(h windows.Handle) (int64, error) {
	var info winFileStandardInfo
	err := windows.GetFileInformationByHandleEx(h, uint32(windows.FileStandardInfo),
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	return info.EndOfFile, err
}

func winValidateDir(h windows.Handle) error {
	attrs, err := winAttrTag(h)
	if err != nil {
		return err
	}
	if attrs.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.New("entry is a reparse point")
	}
	if attrs.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return errors.New("entry is not a directory")
	}
	return nil
}

func winValidateFile(h windows.Handle) error {
	attrs, err := winAttrTag(h)
	if err != nil {
		return err
	}
	if attrs.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.New("entry is a reparse point")
	}
	if attrs.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return errors.New("entry is a directory")
	}
	return nil
}

// ntOpen creates or opens one relative entry below parent with OBJ_DONT_REPARSE.
func ntOpen(parent windows.Handle, name string, access, disposition, options uint32, sd *windows.SECURITY_DESCRIPTOR) (windows.Handle, error) {
	ntName, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return 0, err
	}
	oa := windows.OBJECT_ATTRIBUTES{
		Length:             uint32(unsafe.Sizeof(windows.OBJECT_ATTRIBUTES{})),
		RootDirectory:      parent,
		ObjectName:         ntName,
		Attributes:         windows.OBJ_CASE_INSENSITIVE | windows.OBJ_DONT_REPARSE,
		SecurityDescriptor: sd,
	}
	var iosb windows.IO_STATUS_BLOCK
	var h windows.Handle
	if err := windows.NtCreateFile(&h, access, &oa, &iosb, nil, 0, winShare, disposition, options, 0, 0); err != nil {
		return 0, winMapErr(err)
	}
	return h, nil
}

func openDirByPath(path string, access uint32) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateFile(p, access, winShare, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, winMapErr(err)
	}
	if verr := winValidateDir(h); verr != nil {
		windows.CloseHandle(h)
		return 0, verr
	}
	return h, nil
}

// openParents opens the parent directories of rel below dirPath without
// following reparse points. When create is true, missing parents are created
// with the private DACL. It returns the final parent handle and base name.
func openParents(dirPath, rel string, create bool) (windows.Handle, string, []windows.Handle, error) {
	relp, err := safefs.ParseRelativePath(rel)
	if err != nil || relp.String() != rel {
		return 0, "", nil, errors.New("unsafe relative path")
	}
	comps := strings.Split(rel, "/")
	cur, err := openDirByPath(dirPath, winDirAccess)
	if err != nil {
		return 0, "", nil, err
	}
	var opened []windows.Handle
	for i := 0; i < len(comps)-1; i++ {
		var sd *windows.SECURITY_DESCRIPTOR
		if create {
			sd, err = winPrivateSD(true)
			if err != nil {
				windows.CloseHandle(cur)
				for _, h := range opened {
					windows.CloseHandle(h)
				}
				return 0, "", nil, err
			}
		}
		disp := uint32(windows.FILE_OPEN)
		if create {
			disp = windows.FILE_OPEN_IF
		}
		h, oerr := ntOpen(cur, comps[i], winDirAccess|windows.READ_CONTROL, disp, windows.FILE_DIRECTORY_FILE|winOpenOpts, sd)
		if oerr != nil {
			windows.CloseHandle(cur)
			for _, oh := range opened {
				windows.CloseHandle(oh)
			}
			return 0, "", nil, oerr
		}
		if verr := winValidateDir(h); verr != nil {
			windows.CloseHandle(h)
			windows.CloseHandle(cur)
			for _, oh := range opened {
				windows.CloseHandle(oh)
			}
			return 0, "", nil, verr
		}
		if create {
			// Every directory created under the private temp tree must carry the
			// protected owner+SYSTEM DACL, not only the root of the run.
			if serr := winVerifyPrivateSecurity(h, true); serr != nil {
				windows.CloseHandle(h)
				windows.CloseHandle(cur)
				for _, oh := range opened {
					windows.CloseHandle(oh)
				}
				return 0, "", nil, fmt.Errorf("%w: %v", errPrivateDACL, serr)
			}
		}
		opened = append(opened, cur)
		cur = h
	}
	return cur, comps[len(comps)-1], opened, nil
}

func closeHandles(hs []windows.Handle) {
	for _, h := range hs {
		windows.CloseHandle(h)
	}
}

func platformCreatePrivateDir(root, name string) (safefs.FileIdentity, error) {
	rootH, err := openDirByPath(root, winDirAccess)
	if err != nil {
		return safefs.FileIdentity{}, err
	}
	defer windows.CloseHandle(rootH)
	sd, err := winPrivateSD(true)
	if err != nil {
		return safefs.FileIdentity{}, err
	}
	h, err := ntOpen(rootH, name, winDirAccess|windows.DELETE|windows.READ_CONTROL, windows.FILE_CREATE,
		windows.FILE_DIRECTORY_FILE|winOpenOpts, sd)
	if err != nil {
		return safefs.FileIdentity{}, err
	}
	if verr := winVerifyPrivateSecurity(h, true); verr != nil {
		// The DACL gate failed: do not leave the new directory behind.
		del := byte(1)
		_ = windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &del, 1)
		_ = windows.CloseHandle(h)
		return safefs.FileIdentity{}, fmt.Errorf("%w: %v", errPrivateDACL, verr)
	}
	id, ierr := winFileID(h)
	cerr := windows.CloseHandle(h)
	if ierr != nil {
		return safefs.FileIdentity{}, ierr
	}
	if cerr != nil {
		return safefs.FileIdentity{}, cerr
	}
	return id, nil
}

func platformIdentityOfDir(path string) (safefs.FileIdentity, error) {
	h, err := openDirByPath(path, winDirAccess)
	if err != nil {
		return safefs.FileIdentity{}, err
	}
	defer windows.CloseHandle(h)
	return winFileID(h)
}

func writeAllHandle(h windows.Handle, p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		var written uint32
		if err := windows.WriteFile(h, p, &written, nil); err != nil {
			return total, err
		}
		if written == 0 {
			return total, io.ErrShortWrite
		}
		p = p[written:]
		total += int(written)
	}
	return total, nil
}

func readHandle(h windows.Handle, max int64) ([]byte, error) {
	var out []byte
	buf := make([]byte, 64<<10)
	for {
		var n uint32
		err := windows.ReadFile(h, buf, &n, nil)
		if err != nil && !errors.Is(err, windows.ERROR_HANDLE_EOF) {
			return nil, err
		}
		if n > 0 {
			out = append(out, buf[:n]...)
			if max >= 0 && int64(len(out)) > max {
				return nil, errors.New("file exceeds the bounded read limit")
			}
		}
		if err != nil || n == 0 {
			break
		}
	}
	return out, nil
}

func platformWriteFile(dirPath, rel string, r io.Reader, wantSize int64, wantSHA string) (safefs.FileIdentity, error) {
	parent, base, opened, err := openParents(dirPath, rel, true)
	if err != nil {
		return safefs.FileIdentity{}, err
	}
	defer closeHandles(opened)
	defer windows.CloseHandle(parent)
	sd, err := winPrivateSD(false)
	if err != nil {
		return safefs.FileIdentity{}, err
	}
	h, err := ntOpen(parent, base, windows.FILE_GENERIC_READ|windows.FILE_GENERIC_WRITE|windows.DELETE|windows.SYNCHRONIZE|windows.READ_CONTROL,
		windows.FILE_CREATE, windows.FILE_NON_DIRECTORY_FILE|winOpenOpts, sd)
	if err != nil {
		return safefs.FileIdentity{}, err
	}
	if verr := winVerifyPrivateSecurity(h, false); verr != nil {
		del := byte(1)
		_ = windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &del, 1)
		_ = windows.CloseHandle(h)
		return safefs.FileIdentity{}, fmt.Errorf("%w: %v", errPrivateDACL, verr)
	}
	hash := sha256.New()
	buf := make([]byte, 64<<10)
	var total int64
	var werr error
	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			if _, err := writeAllHandle(h, buf[:n]); err != nil {
				werr = err
				break
			}
			_, _ = hash.Write(buf[:n])
			total += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			werr = rerr
			break
		}
		if n == 0 {
			werr = io.ErrNoProgress
			break
		}
	}
	if werr == nil && total != wantSize {
		werr = fmt.Errorf("written size %d want %d", total, wantSize)
	}
	if werr == nil && wantSHA != "" && hex.EncodeToString(hash.Sum(nil)) != wantSHA {
		werr = errors.New("written digest mismatch")
	}
	if werr == nil {
		werr = windows.FlushFileBuffers(h)
	}
	var id safefs.FileIdentity
	if werr == nil {
		id, werr = winFileID(h)
	}
	if werr != nil {
		del := byte(1)
		_ = windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &del, 1)
		windows.CloseHandle(h)
		return safefs.FileIdentity{}, werr
	}
	if cerr := windows.CloseHandle(h); cerr != nil {
		return safefs.FileIdentity{}, cerr
	}
	return id, nil
}

func platformVerifyFile(dirPath, rel string, wantID safefs.FileIdentity, wantSize int64, wantSHA string) error {
	parent, base, opened, err := openParents(dirPath, rel, false)
	if err != nil {
		return err
	}
	defer closeHandles(opened)
	defer windows.CloseHandle(parent)
	h, err := ntOpen(parent, base, windows.FILE_GENERIC_READ|windows.SYNCHRONIZE, windows.FILE_OPEN,
		windows.FILE_NON_DIRECTORY_FILE|winOpenOpts, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if err := winValidateFile(h); err != nil {
		return err
	}
	id, err := winFileID(h)
	if err != nil {
		return err
	}
	if id != wantID {
		return errors.New("file identity changed")
	}
	size, err := winFileSize(h)
	if err != nil {
		return err
	}
	if size != wantSize {
		return fmt.Errorf("file size %d want %d", size, wantSize)
	}
	data, err := readHandle(h, wantSize)
	if err != nil {
		return err
	}
	if int64(len(data)) != wantSize {
		return fmt.Errorf("file size %d want %d", len(data), wantSize)
	}
	if wantSHA != "" && sha256Hex(data) != wantSHA {
		return errors.New("file digest mismatch")
	}
	return nil
}

func platformReadFileBounded(dirPath, rel string, max int64) ([]byte, error) {
	parent, base, opened, err := openParents(dirPath, rel, false)
	if err != nil {
		return nil, err
	}
	defer closeHandles(opened)
	defer windows.CloseHandle(parent)
	h, err := ntOpen(parent, base, windows.FILE_GENERIC_READ|windows.SYNCHRONIZE, windows.FILE_OPEN,
		windows.FILE_NON_DIRECTORY_FILE|winOpenOpts, nil)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(h)
	if err := winValidateFile(h); err != nil {
		return nil, err
	}
	return readHandle(h, max)
}

func winDirNames(h windows.Handle) ([]string, error) {
	buf := make([]byte, 64<<10)
	var names []string
	class := uint32(windows.FileIdBothDirectoryRestartInfo)
	for {
		err := windows.GetFileInformationByHandleEx(h, class, &buf[0], uint32(len(buf)))
		if err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				break
			}
			return nil, err
		}
		class = uint32(windows.FileIdBothDirectoryInfo)
		off := 0
		for {
			if off+int(unsafe.Sizeof(winFileIDBothDirInfo{})) > len(buf) {
				break
			}
			e := (*winFileIDBothDirInfo)(unsafe.Pointer(&buf[off]))
			if e.FileNameLength > 0 {
				n := int(e.FileNameLength) / 2
				name := windows.UTF16ToString(unsafe.Slice(&e.FileName[0], n))
				if name != "." && name != ".." {
					names = append(names, name)
				}
			}
			if e.NextEntryOffset == 0 {
				break
			}
			off += int(e.NextEntryOffset)
			if off >= len(buf) {
				break
			}
		}
	}
	return names, nil
}

func removeWinChildren(dirHandle windows.Handle) error {
	names, err := winDirNames(dirHandle)
	if err != nil {
		return err
	}
	for _, name := range names {
		h, oerr := ntOpen(dirHandle, name, windows.DELETE|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
			windows.FILE_OPEN, winOpenOpts, nil)
		if oerr != nil {
			if errors.Is(oerr, fs.ErrNotExist) {
				continue
			}
			return oerr
		}
		attrs, aerr := winAttrTag(h)
		if aerr != nil {
			windows.CloseHandle(h)
			return aerr
		}
		if attrs.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || attrs.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
			del := byte(1)
			derr := windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &del, 1)
			cerr := windows.CloseHandle(h)
			if derr != nil {
				return derr
			}
			if cerr != nil {
				return cerr
			}
			continue
		}
		if cerr := windows.CloseHandle(h); cerr != nil {
			return cerr
		}
		dh, derr := ntOpen(dirHandle, name, winDirAccess|windows.DELETE, windows.FILE_OPEN,
			windows.FILE_DIRECTORY_FILE|winOpenOpts, nil)
		if derr != nil {
			if errors.Is(derr, fs.ErrNotExist) {
				continue
			}
			return derr
		}
		if verr := winValidateDir(dh); verr != nil {
			windows.CloseHandle(dh)
			return verr
		}
		rerr := removeWinChildren(dh)
		var derr2 error
		if rerr == nil {
			del := byte(1)
			derr2 = windows.SetFileInformationByHandle(dh, windows.FileDispositionInfo, &del, 1)
		}
		cerr := windows.CloseHandle(dh)
		if rerr != nil {
			return rerr
		}
		if derr2 != nil {
			return derr2
		}
		if cerr != nil {
			return cerr
		}
	}
	return nil
}

func platformCleanupDir(path string, expected safefs.FileIdentity) error {
	h, err := openDirByPath(path, winDirAccess|windows.DELETE)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	id, ierr := winFileID(h)
	if ierr != nil {
		windows.CloseHandle(h)
		return ierr
	}
	if id != expected {
		windows.CloseHandle(h)
		return errors.New("the temp directory identity changed")
	}
	if rerr := removeWinChildren(h); rerr != nil {
		windows.CloseHandle(h)
		return rerr
	}
	del := byte(1)
	derr := windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &del, 1)
	cerr := windows.CloseHandle(h)
	if derr != nil {
		return derr
	}
	return cerr
}

func platformTempRoot() (string, error) {
	buf := make([]uint16, 260)
	for {
		var n uint32
		if getTempPath2W.Find() == nil {
			r1, _, _ := getTempPath2W.Call(uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
			n = uint32(r1)
		}
		if n == 0 {
			var gerr error
			n, gerr = windows.GetTempPath(uint32(len(buf)), &buf[0])
			if gerr != nil {
				return "", gerr
			}
		}
		if n == 0 {
			return "", errors.New("can't read the OS temp path")
		}
		if int(n) < len(buf) {
			s := windows.UTF16ToString(buf[:n])
			if s == "" {
				return "", errors.New("the OS temp path is empty")
			}
			return strings.TrimRight(s, "\\/"), nil
		}
		buf = make([]uint16, n+1)
	}
}

func platformCurrentUserSID() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	if user.User.Sid == nil {
		return "", errors.New("current token user has no SID")
	}
	return user.User.Sid.String(), nil
}

func winProcessStart(h windows.Handle) (string, error) {
	var c, e, k, u windows.Filetime
	if err := windows.GetProcessTimes(h, &c, &e, &k, &u); err != nil {
		return "", err
	}
	ft := uint64(c.HighDateTime)<<32 | uint64(c.LowDateTime)
	return strconv.FormatUint(ft, 10), nil
}

func platformProcessStart(pid int) (string, error) {
	if pid <= 0 {
		return "", errors.New("invalid pid")
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	return winProcessStart(h)
}

func platformProcessAlive(pid int, start string) (bool, error) {
	if pid <= 0 {
		return false, nil
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		switch {
		case errors.Is(err, windows.ERROR_INVALID_PARAMETER):
			return false, nil
		case errors.Is(err, windows.ERROR_ACCESS_DENIED):
			// Can't prove the process is gone: preserve the directory.
			return true, nil
		default:
			return true, err
		}
	}
	defer windows.CloseHandle(h)
	got, serr := winProcessStart(h)
	if serr != nil {
		return true, serr
	}
	return got == start, nil
}

func platformAcquireSingleton(key string) (func(), error) {
	if len(key) > 40 {
		key = key[:40]
	}
	name := "Local\\MyGoZipSFX-" + key
	ptr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateMutex(nil, false, ptr)
	if err != nil {
		if h != 0 {
			windows.CloseHandle(h)
		}
		if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return nil, errors.New("already running")
		}
		return nil, err
	}
	return func() { windows.CloseHandle(h) }, nil
}
