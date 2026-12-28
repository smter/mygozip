//go:build darwin || linux

package safefs

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"

	"golang.org/x/sys/unix"
)

type unixDir struct {
	fd int
}

type unixReadFile struct {
	f    *os.File
	size int64
	id   FileIdentity
}

func (f *unixReadFile) Read(p []byte) (int, error)                   { return f.f.Read(p) }
func (f *unixReadFile) Seek(offset int64, whence int) (int64, error) { return f.f.Seek(offset, whence) }
func (f *unixReadFile) Size() int64                                  { return f.size }
func (f *unixReadFile) Identity() FileIdentity                       { return f.id }
func (f *unixReadFile) close() error                                 { return f.f.Close() }

func newUnixIdentity(st *unix.Stat_t) FileIdentity {
	var id FileIdentity
	id.Volume = uint64(st.Dev)
	binary.BigEndian.PutUint64(id.ID[:8], st.Ino)
	return id
}

func unixPathErr(op, path string, err error) error {
	switch {
	case errors.Is(err, unix.ENOENT):
		return fail(op, path, ErrNotFound, err)
	case errors.Is(err, unix.EEXIST), errors.Is(err, unix.ENOTEMPTY):
		return fail(op, path, ErrExists, err)
	case errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENOTDIR), errors.Is(err, unix.EISDIR):
		return fail(op, path, ErrPathChanged, err)
	default:
		return fail(op, path, nil, err)
	}
}

func openRootDir(path string, opts RootOptions) (dirHandle, error) {
	clean := filepath.Clean(path)
	if opts.Create {
		if err := os.MkdirAll(clean, 0o755); err != nil {
			return nil, fail("open root", path, nil, err)
		}
	}
	fd, err := unix.Open(clean, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, unixPathErr("open root", path, err)
	}
	return &unixDir{fd: fd}, nil
}

func inheritDir(fd uintptr, _ bool) (dirHandle, error) {
	raw := int(fd)
	if raw < 0 || uintptr(raw) != fd {
		return nil, failf("open inherited handle", "", ErrInvalidIdentity, "invalid file descriptor")
	}
	dup, err := unix.Dup(raw)
	if err != nil {
		return nil, fail("open inherited handle", "", nil, err)
	}
	unix.CloseOnExec(dup)
	var st unix.Stat_t
	if err := unix.Fstat(dup, &st); err != nil {
		unix.Close(dup)
		return nil, fail("open inherited handle", "", nil, err)
	}
	if uint32(st.Mode)&uint32(unix.S_IFMT) != uint32(unix.S_IFDIR) {
		unix.Close(dup)
		return nil, fail("open inherited handle", "", ErrPathChanged, errors.New("inherited handle is not a directory"))
	}
	return &unixDir{fd: dup}, nil
}

func symlinkUnsupported() bool { return false }

func symlinkAt(parent dirHandle, name, target string) error {
	d, ok := parent.(*unixDir)
	if !ok {
		return fail("create symlink", name, ErrPathChanged, nil)
	}
	if err := unix.Symlinkat(target, d.fd, name); err != nil {
		return unixPathErr("create symlink", name, err)
	}
	return nil
}

func (d *unixDir) identity() (FileIdentity, error) {
	var st unix.Stat_t
	if err := unix.Fstat(d.fd, &st); err != nil {
		return FileIdentity{}, fail("stat directory", "", nil, err)
	}
	if uint32(st.Mode)&uint32(unix.S_IFMT) != uint32(unix.S_IFDIR) {
		return FileIdentity{}, fail("stat directory", "", ErrPathChanged, errors.New("handle is not a directory"))
	}
	return newUnixIdentity(&st), nil
}

func (d *unixDir) dupDir() (dirHandle, error) {
	fd, err := unix.Openat(d.fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, unixPathErr("duplicate directory", "", err)
	}
	return &unixDir{fd: fd}, nil
}

func (d *unixDir) openDir(name string) (dirHandle, error) {
	fd, err := unix.Openat(d.fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, unixPathErr("open directory", name, err)
	}
	return &unixDir{fd: fd}, nil
}

func (d *unixDir) mkdir(name string, mode os.FileMode) error {
	if err := unix.Mkdirat(d.fd, name, uint32(mode.Perm())); err != nil {
		return unixPathErr("make directory", name, err)
	}
	return nil
}

func (d *unixDir) createPrivateDir(name string) (dirHandle, error) {
	if err := unix.Mkdirat(d.fd, name, 0o700); err != nil {
		return nil, unixPathErr("make private directory", name, err)
	}
	fd, err := unix.Openat(d.fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		unix.Unlinkat(d.fd, name, unix.AT_REMOVEDIR)
		return nil, unixPathErr("open private directory", name, err)
	}
	return &unixDir{fd: fd}, nil
}

func (d *unixDir) createFile(name string, mode os.FileMode) (fileHandle, error) {
	fd, err := unix.Openat(d.fd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(mode.Perm()))
	if err != nil {
		return nil, unixPathErr("create file", name, err)
	}
	return &osFileHandle{f: os.NewFile(uintptr(fd), name)}, nil
}

func (d *unixDir) inspect(name string) (Existing, error) {
	st, err := d.statEntry("inspect", name)
	if err != nil {
		return Existing{}, err
	}
	return Existing{Kind: st.Kind, Identity: st.Identity}, nil
}

// statEntry reads kind, size, and identity of one entry without following a
// link. Size is reported only for a regular file.
func (d *unixDir) statEntry(op, name string) (stageStat, error) {
	var st unix.Stat_t
	if err := unix.Fstatat(d.fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return stageStat{}, unixPathErr(op, name, err)
	}
	kind := OutputOther
	switch uint32(st.Mode) & uint32(unix.S_IFMT) {
	case uint32(unix.S_IFREG):
		kind = OutputFile
	case uint32(unix.S_IFDIR):
		kind = OutputDir
	case uint32(unix.S_IFLNK):
		kind = OutputSymlink
	}
	out := stageStat{Kind: kind, Identity: newUnixIdentity(&st)}
	if kind == OutputFile {
		out.Size = st.Size
	}
	return out, nil
}

func (d *unixDir) stat(name string) (stageStat, error) {
	return d.statEntry("stat entry", name)
}

// openRead opens one regular entry for reading without following links. The
// stat pre-check keeps special files from being opened at all, O_NOFOLLOW and
// O_NONBLOCK close the link and FIFO races, and the fstat re-check verifies the
// opened descriptor is still a regular file.
func (d *unixDir) openRead(name string) (readHandle, error) {
	st, err := d.statEntry("open read", name)
	if err != nil {
		return nil, err
	}
	if st.Kind != OutputFile {
		return nil, failf("open read", name, ErrPathChanged, "entry is %s, not a regular file", st.Kind)
	}
	fd, err := unix.Openat(d.fd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, unixPathErr("open read", name, err)
	}
	var fst unix.Stat_t
	if err := unix.Fstat(fd, &fst); err != nil {
		unix.Close(fd)
		return nil, fail("open read", name, nil, err)
	}
	if uint32(fst.Mode)&uint32(unix.S_IFMT) != uint32(unix.S_IFREG) {
		unix.Close(fd)
		return nil, failf("open read", name, ErrPathChanged, "entry changed to a non-regular file while opening")
	}
	return &unixReadFile{f: os.NewFile(uintptr(fd), name), size: fst.Size, id: newUnixIdentity(&fst)}, nil
}

func (d *unixDir) readLink(name string) (string, error) {
	buf := make([]byte, 4096)
	for {
		n, err := unix.Readlinkat(d.fd, name, buf)
		if err != nil {
			if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTDIR) {
				return "", fail("read link", name, ErrPathChanged, err)
			}
			return "", unixPathErr("read link", name, err)
		}
		if n < len(buf) {
			return string(buf[:n]), nil
		}
		if len(buf) >= 64*1024 {
			return "", failf("read link", name, ErrPathChanged, "link target is too long")
		}
		buf = make([]byte, len(buf)*2)
	}
}

func (d *unixDir) rename(srcName string, dst dirHandle, dstName string, replace bool) error {
	other, ok := dst.(*unixDir)
	if !ok {
		return fail("rename", srcName, ErrPathChanged, nil)
	}
	var err error
	if replace {
		err = unix.Renameat(d.fd, srcName, other.fd, dstName)
	} else {
		err = renameNoReplace(d.fd, srcName, other.fd, dstName)
	}
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return fail("rename", srcName, ErrPathChanged, err)
		}
		if !replace && (errors.Is(err, unix.EEXIST) || errors.Is(err, unix.ENOTEMPTY)) {
			return fail("rename", srcName, ErrExists, err)
		}
		return fail("rename", srcName, nil, err)
	}
	return nil
}

func (d *unixDir) unlink(name string) error {
	if err := unix.Unlinkat(d.fd, name, 0); err != nil {
		return unixPathErr("unlink", name, err)
	}
	return nil
}

func (d *unixDir) rmdir(name string) error {
	if err := unix.Unlinkat(d.fd, name, unix.AT_REMOVEDIR); err != nil {
		if errors.Is(err, unix.ENOTEMPTY) {
			return fail("remove directory", name, nil, err)
		}
		return unixPathErr("remove directory", name, err)
	}
	return nil
}

func (d *unixDir) entries() ([]string, error) {
	fd, err := unix.Openat(d.fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, unixPathErr("list directory", "", err)
	}
	f := os.NewFile(uintptr(fd), "")
	names, rerr := f.Readdirnames(-1)
	cerr := f.Close()
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		return nil, fail("list directory", "", nil, rerr)
	}
	if cerr != nil {
		return nil, fail("list directory", "", nil, cerr)
	}
	sort.Strings(names)
	return names, nil
}

func (d *unixDir) inheritFile() (*os.File, error) {
	dup, err := unix.Dup(d.fd)
	if err != nil {
		return nil, fail("duplicate handle", "", nil, err)
	}
	unix.CloseOnExec(dup)
	return os.NewFile(uintptr(dup), ""), nil
}

func (d *unixDir) close() error {
	if err := unix.Close(d.fd); err != nil {
		return fail("close directory", "", nil, err)
	}
	return nil
}
