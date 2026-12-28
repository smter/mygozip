//go:build windows

package safefs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Directory handles need list, traverse, attribute, add, and child-delete
// rights. They intentionally avoid GENERIC_WRITE and DELETE: child opens carry
// their own access, and Wine rejects other opens while a directory handle is
// opened with DELETE access.
const winDirAccess = windows.FILE_LIST_DIRECTORY | windows.FILE_TRAVERSE |
	windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE | 0x2 | 0x4 | 0x40

const winShare = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE

const winOpenReparse = windows.FILE_OPEN_REPARSE_POINT | windows.FILE_OPEN_FOR_BACKUP_INTENT | windows.FILE_SYNCHRONOUS_IO_NONALERT

type winDir struct {
	h       windows.Handle
	private bool
}

type winReadFile struct {
	f    *os.File
	size int64
	id   FileIdentity
}

func (f *winReadFile) Read(p []byte) (int, error)                   { return f.f.Read(p) }
func (f *winReadFile) Seek(offset int64, whence int) (int64, error) { return f.f.Seek(offset, whence) }
func (f *winReadFile) Size() int64                                  { return f.size }
func (f *winReadFile) Identity() FileIdentity                       { return f.id }
func (f *winReadFile) close() error                                 { return f.f.Close() }

type winAttrTagInfo struct {
	FileAttributes uint32
	ReparseTag     uint32
}

type winFileIDInfo struct {
	VolumeSerialNumber uint64
	FileID             [16]byte
}

// winFileStandardInfo mirrors FILE_STANDARD_INFO. EndOfFile carries the byte
// size returned by FileStandardInfo.
type winFileStandardInfo struct {
	AllocationSize int64
	EndOfFile      int64
	NumberOfLinks  uint32
	DeletePending  byte
	Directory      byte
}

type winRenameInfo struct {
	replace       byte
	_             [7]byte
	rootDirectory windows.Handle
	fileNameLen   uint32
	fileName      [1]uint16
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

var ntSetInformationFile = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtSetInformationFile")

func winSupported() bool {
	return unsafe.Sizeof(uintptr(0)) == 8
}

func winPathErr(op, path string, err error) error {
	switch {
	case errors.Is(err, windows.STATUS_OBJECT_NAME_NOT_FOUND),
		errors.Is(err, windows.STATUS_OBJECT_PATH_NOT_FOUND),
		errors.Is(err, windows.STATUS_NO_SUCH_FILE),
		errors.Is(err, windows.ERROR_FILE_NOT_FOUND),
		errors.Is(err, windows.ERROR_PATH_NOT_FOUND):
		return fail(op, path, ErrNotFound, err)
	case errors.Is(err, windows.STATUS_OBJECT_NAME_COLLISION),
		errors.Is(err, windows.STATUS_OBJECT_NAME_EXISTS),
		errors.Is(err, windows.ERROR_FILE_EXISTS),
		errors.Is(err, windows.ERROR_ALREADY_EXISTS):
		return fail(op, path, ErrExists, err)
	case errors.Is(err, windows.STATUS_NOT_A_DIRECTORY),
		errors.Is(err, windows.STATUS_FILE_IS_A_DIRECTORY),
		errors.Is(err, windows.STATUS_REPARSE_POINT_ENCOUNTERED):
		return fail(op, path, ErrPathChanged, err)
	case errors.Is(err, windows.STATUS_ACCESS_DENIED), errors.Is(err, windows.ERROR_ACCESS_DENIED):
		return fail(op, path, nil, fmt.Errorf("%w: %v", os.ErrPermission, err))
	default:
		return fail(op, path, nil, err)
	}
}

func winAttrTag(h windows.Handle) (winAttrTagInfo, error) {
	var info winAttrTagInfo
	err := windows.GetFileInformationByHandleEx(h, uint32(windows.FileAttributeTagInfo),
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	return info, err
}

func winFileID(h windows.Handle) (FileIdentity, error) {
	var info winFileIDInfo
	err := windows.GetFileInformationByHandleEx(h, uint32(windows.FileIdInfo),
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err != nil {
		return FileIdentity{}, err
	}
	var id FileIdentity
	id.Volume = info.VolumeSerialNumber
	id.ID = info.FileID
	return id, nil
}

func winFileSize(h windows.Handle) (int64, error) {
	var info winFileStandardInfo
	err := windows.GetFileInformationByHandleEx(h, uint32(windows.FileStandardInfo),
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err != nil {
		return 0, err
	}
	return info.EndOfFile, nil
}

func winValidateDir(h windows.Handle) error {
	info, err := winAttrTag(h)
	if err != nil {
		return fail("validate directory", "", nil, err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fail("validate directory", "", ErrPathChanged, errors.New("directory is a reparse point"))
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fail("validate directory", "", ErrPathChanged, errors.New("handle is not a directory"))
	}
	return nil
}

// privateStageSD builds the initial security descriptor for a staging tree
// entry. The current token user owns it and a protected DACL grants full
// control to that user and SYSTEM. Directories carry OI|CI so descendants
// inherit the protection; every descendant created through a private handle
// also receives the descriptor at creation, so the guarantee does not depend
// on inheritance.
var privateStageSD = buildPrivateStageSD

func buildPrivateStageSD(inherit bool) (*windows.SECURITY_DESCRIPTOR, error) {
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
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, fmt.Errorf("build private staging descriptor: %w", err)
	}
	return sd, nil
}

// ntOpen creates or opens one relative entry below parent. Object names are
// single validated components and OBJ_DONT_REPARSE prevents component
// traversal through reparse points. A non-nil sd becomes the initial security
// descriptor of a newly created entry.
func ntOpen(parent windows.Handle, name string, access, disposition, options uint32, sd *windows.SECURITY_DESCRIPTOR) (windows.Handle, error) {
	ntName, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return 0, fail("open relative entry", name, ErrInvalidPath, err)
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
	err = windows.NtCreateFile(&h, access, &oa, &iosb, nil, 0, winShare, disposition, options, 0, 0)
	if err != nil {
		return 0, winPathErr("open relative entry", name, err)
	}
	return h, nil
}

func winOpenObject(parent windows.Handle, name string, access uint32) (windows.Handle, error) {
	return ntOpen(parent, name, access|windows.SYNCHRONIZE, windows.FILE_OPEN, winOpenReparse, nil)
}

func openRootDir(path string, opts RootOptions) (dirHandle, error) {
	if !winSupported() {
		return nil, fail("open root", path, ErrUnsupported, nil)
	}
	clean := filepath.Clean(path)
	if opts.Create {
		if err := os.MkdirAll(clean, 0o755); err != nil {
			return nil, fail("open root", path, nil, err)
		}
	}
	p, err := windows.UTF16PtrFromString(clean)
	if err != nil {
		return nil, fail("open root", path, ErrInvalidPath, err)
	}
	h, err := windows.CreateFile(p, winDirAccess, winShare, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, winPathErr("open root", path, err)
	}
	if err := winValidateDir(h); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return &winDir{h: h}, nil
}

func inheritDir(fd uintptr, private bool) (dirHandle, error) {
	if !winSupported() {
		return nil, fail("open inherited handle", "", ErrUnsupported, nil)
	}
	if fd == 0 {
		return nil, failf("open inherited handle", "", ErrInvalidIdentity, "invalid handle")
	}
	cur, _ := windows.GetCurrentProcess()
	var dup windows.Handle
	if err := windows.DuplicateHandle(cur, windows.Handle(fd), cur, &dup, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return nil, fail("open inherited handle", "", nil, err)
	}
	if err := winValidateDir(dup); err != nil {
		windows.CloseHandle(dup)
		return nil, err
	}
	return &winDir{h: dup, private: private}, nil
}

func symlinkUnsupported() bool { return true }

func symlinkAt(dirHandle, string, string) error {
	return fail("create symlink", "", ErrUnsupported, nil)
}

func (d *winDir) identity() (FileIdentity, error) {
	id, err := winFileID(d.h)
	if err != nil {
		return FileIdentity{}, fail("stat directory", "", nil, err)
	}
	return id, nil
}

func (d *winDir) dupDir() (dirHandle, error) {
	cur, _ := windows.GetCurrentProcess()
	var dup windows.Handle
	if err := windows.DuplicateHandle(cur, d.h, cur, &dup, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return nil, fail("duplicate directory", "", nil, err)
	}
	return &winDir{h: dup, private: d.private}, nil
}

func (d *winDir) openDir(name string) (dirHandle, error) {
	h, err := ntOpen(d.h, name, winDirAccess, windows.FILE_OPEN,
		windows.FILE_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, nil)
	if err != nil {
		return nil, err
	}
	if err := winValidateDir(h); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return &winDir{h: h, private: d.private}, nil
}

// createSD returns the initial security descriptor for a child of d, or nil
// for the target tree where normal inherited security applies.
func (d *winDir) createSD(inherit bool) (*windows.SECURITY_DESCRIPTOR, error) {
	if !d.private {
		return nil, nil
	}
	return privateStageSD(inherit)
}

func (d *winDir) mkdir(name string, mode os.FileMode) error {
	sd, err := d.createSD(true)
	if err != nil {
		return fail("make directory", name, ErrUnsupported, err)
	}
	h, err := ntOpen(d.h, name, winDirAccess, windows.FILE_CREATE,
		windows.FILE_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, sd)
	if err != nil {
		return err
	}
	if err := windows.CloseHandle(h); err != nil {
		return fail("make directory", name, nil, err)
	}
	return nil
}

func (d *winDir) createPrivateDir(name string) (dirHandle, error) {
	sd, err := privateStageSD(true)
	if err != nil {
		return nil, fail("create private directory", name, ErrUnsupported, err)
	}
	h, err := ntOpen(d.h, name, winDirAccess, windows.FILE_CREATE,
		windows.FILE_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, sd)
	if err != nil {
		return nil, err
	}
	return &winDir{h: h, private: true}, nil
}

func (d *winDir) createFile(name string, mode os.FileMode) (fileHandle, error) {
	access := uint32(windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE | windows.DELETE | windows.SYNCHRONIZE)
	sd, err := d.createSD(false)
	if err != nil {
		return nil, fail("create file", name, ErrUnsupported, err)
	}
	h, err := ntOpen(d.h, name, access, windows.FILE_CREATE,
		windows.FILE_NON_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, sd)
	if err != nil {
		return nil, err
	}
	return &osFileHandle{f: os.NewFile(uintptr(h), name)}, nil
}

func (d *winDir) inspect(name string) (Existing, error) {
	st, err := d.statEntry("inspect", name)
	if err != nil {
		return Existing{}, err
	}
	return Existing{Kind: st.Kind, Identity: st.Identity}, nil
}

// statEntry reads kind, size of a regular file, and identity of one entry
// without following a reparse point.
func (d *winDir) statEntry(op, name string) (stageStat, error) {
	h, err := winOpenObject(d.h, name, windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return stageStat{}, err
	}
	attrs, aerr := winAttrTag(h)
	id, ierr := winFileID(h)
	kind := OutputFile
	switch {
	case attrs.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0:
		kind = OutputOther
	case attrs.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0:
		kind = OutputDir
	}
	var size int64
	var serr error
	if aerr == nil && ierr == nil && kind == OutputFile {
		size, serr = winFileSize(h)
	}
	cerr := windows.CloseHandle(h)
	if aerr != nil {
		return stageStat{}, fail(op, name, nil, aerr)
	}
	if ierr != nil {
		return stageStat{}, fail(op, name, nil, ierr)
	}
	if serr != nil {
		return stageStat{}, fail(op, name, nil, serr)
	}
	if cerr != nil {
		return stageStat{}, fail(op, name, nil, cerr)
	}
	out := stageStat{Kind: kind, Identity: id}
	if kind == OutputFile {
		out.Size = size
	}
	return out, nil
}

func (d *winDir) stat(name string) (stageStat, error) {
	return d.statEntry("stat entry", name)
}

// openRead opens one regular entry for reading without following a reparse
// point. FILE_NON_DIRECTORY_FILE refuses directories before data access, and
// the attribute check refuses links, junctions, and other reparse points after
// the root-relative open.
func (d *winDir) openRead(name string) (readHandle, error) {
	access := uint32(windows.FILE_GENERIC_READ | windows.SYNCHRONIZE)
	h, err := ntOpen(d.h, name, access, windows.FILE_OPEN,
		windows.FILE_NON_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, nil)
	if err != nil {
		return nil, err
	}
	attrs, aerr := winAttrTag(h)
	if aerr != nil {
		windows.CloseHandle(h)
		return nil, fail("open read", name, nil, aerr)
	}
	if attrs.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		windows.CloseHandle(h)
		return nil, fail("open read", name, ErrPathChanged, errors.New("entry is a reparse point, not a regular file"))
	}
	if attrs.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		windows.CloseHandle(h)
		return nil, fail("open read", name, ErrPathChanged, errors.New("entry is a directory, not a regular file"))
	}
	id, ierr := winFileID(h)
	size, serr := winFileSize(h)
	if ierr != nil {
		windows.CloseHandle(h)
		return nil, fail("open read", name, nil, ierr)
	}
	if serr != nil {
		windows.CloseHandle(h)
		return nil, fail("open read", name, nil, serr)
	}
	return &winReadFile{f: os.NewFile(uintptr(h), name), size: size, id: id}, nil
}

func (d *winDir) readLink(name string) (string, error) {
	return "", fail("read link", name, ErrUnsupported, nil)
}

func (d *winDir) rename(srcName string, dst dirHandle, dstName string, replace bool) error {
	other, ok := dst.(*winDir)
	if !ok {
		return fail("rename", srcName, ErrPathChanged, nil)
	}
	h, err := winOpenObject(d.h, srcName, windows.DELETE|windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return fail("rename", srcName, ErrPathChanged, err)
		}
		return err
	}
	attrs, aerr := winAttrTag(h)
	if aerr != nil {
		windows.CloseHandle(h)
		return fail("rename", srcName, nil, aerr)
	}
	if attrs.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || attrs.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		windows.CloseHandle(h)
		return fail("rename", srcName, ErrPathChanged, errors.New("rename source is not a regular file"))
	}
	u, uerr := windows.UTF16FromString(dstName)
	if uerr != nil {
		windows.CloseHandle(h)
		return fail("rename", srcName, ErrInvalidPath, uerr)
	}
	n := len(u) - 1
	size := int(unsafe.Offsetof(winRenameInfo{}.fileName)) + n*2
	if min := int(unsafe.Sizeof(winRenameInfo{})); size < min {
		size = min
	}
	buf := make([]byte, size)
	ri := (*winRenameInfo)(unsafe.Pointer(&buf[0]))
	if replace {
		ri.replace = 1
	}
	ri.rootDirectory = other.h
	ri.fileNameLen = uint32(n * 2)
	copy(unsafe.Slice(&ri.fileName[0], n), u[:n])
	var iosb windows.IO_STATUS_BLOCK
	r0, _, _ := ntSetInformationFile.Call(uintptr(h), uintptr(unsafe.Pointer(&iosb)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(windows.FileRenameInformation))
	cerr := windows.CloseHandle(h)
	if r0 != 0 {
		st := windows.NTStatus(uint32(r0))
		if !replace && (st == windows.STATUS_OBJECT_NAME_COLLISION || st == windows.STATUS_OBJECT_NAME_EXISTS) {
			return fail("rename", srcName, ErrExists, st)
		}
		if errors.Is(st, windows.STATUS_OBJECT_NAME_NOT_FOUND) || errors.Is(st, windows.STATUS_OBJECT_PATH_NOT_FOUND) {
			return fail("rename", srcName, ErrPathChanged, st)
		}
		return fail("rename", srcName, nil, st)
	}
	if cerr != nil {
		return fail("rename", srcName, nil, cerr)
	}
	return nil
}

func (d *winDir) unlink(name string) error {
	h, err := winOpenObject(d.h, name, windows.DELETE|windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return err
	}
	del := byte(1)
	derr := windows.SetFileInformationByHandle(h, uint32(windows.FileDispositionInfo), &del, 1)
	cerr := windows.CloseHandle(h)
	if derr != nil {
		return winPathErr("unlink", name, derr)
	}
	if cerr != nil {
		return fail("unlink", name, nil, cerr)
	}
	return nil
}

func (d *winDir) rmdir(name string) error {
	h, err := winOpenObject(d.h, name, windows.DELETE|windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return err
	}
	attrs, aerr := winAttrTag(h)
	if aerr != nil {
		windows.CloseHandle(h)
		return fail("remove directory", name, nil, aerr)
	}
	if attrs.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || attrs.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		windows.CloseHandle(h)
		return fail("remove directory", name, ErrPathChanged, errors.New("entry is not a real directory"))
	}
	del := byte(1)
	derr := windows.SetFileInformationByHandle(h, uint32(windows.FileDispositionInfo), &del, 1)
	cerr := windows.CloseHandle(h)
	if derr != nil {
		return winPathErr("remove directory", name, derr)
	}
	if cerr != nil {
		return fail("remove directory", name, nil, cerr)
	}
	return nil
}

func (d *winDir) entries() ([]string, error) {
	buf := make([]byte, 64*1024)
	var names []string
	class := uint32(windows.FileIdBothDirectoryRestartInfo)
	for {
		err := windows.GetFileInformationByHandleEx(d.h, class, &buf[0], uint32(len(buf)))
		if err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				break
			}
			return nil, winPathErr("list directory", "", err)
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
	sort.Strings(names)
	return names, nil
}

func (d *winDir) inheritFile() (*os.File, error) {
	cur, _ := windows.GetCurrentProcess()
	var dup windows.Handle
	if err := windows.DuplicateHandle(cur, d.h, cur, &dup, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return nil, fail("duplicate handle", "", nil, err)
	}
	return os.NewFile(uintptr(dup), ""), nil
}

func (d *winDir) close() error {
	if err := windows.CloseHandle(d.h); err != nil {
		return fail("close directory", "", nil, err)
	}
	return nil
}
