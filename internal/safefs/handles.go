package safefs

import (
	"io"
	"os"
)

// dirHandle is the platform seam for one opened directory. All names are
// single path components; no method resolves a multi-component path string.
type dirHandle interface {
	identity() (FileIdentity, error)
	dupDir() (dirHandle, error)
	openDir(name string) (dirHandle, error)
	mkdir(name string, mode os.FileMode) error
	// createPrivateDir creates a new private staging directory (mode 0700 on
	// Unix, a protected current-user plus SYSTEM DACL on Windows) and returns
	// its opened handle.
	createPrivateDir(name string) (dirHandle, error)
	createFile(name string, mode os.FileMode) (fileHandle, error)
	// openRead opens an existing regular file for reading without following a
	// link. Directories, links, reparse points, and special files fail with
	// ErrPathChanged and are never opened.
	openRead(name string) (readHandle, error)
	// stat reads the kind, size, and identity of one entry without following
	// a link. Size is reported only for regular files.
	stat(name string) (stageStat, error)
	inspect(name string) (Existing, error)
	readLink(name string) (string, error)
	rename(srcName string, dst dirHandle, dstName string, replace bool) error
	unlink(name string) error
	rmdir(name string) error
	entries() ([]string, error)
	inheritFile() (*os.File, error)
	close() error
}

// fileHandle is a staged file opened for sequential writes. Seek and Truncate
// are optional pass-through capabilities of the underlying file handle.
type fileHandle interface {
	io.Writer
	io.Seeker
	Truncate(size int64) error
	close() error
}

// readHandle is one staged file opened for reading. Size and Identity describe
// the opened handle, not a later path lookup.
type readHandle interface {
	io.Reader
	io.Seeker
	Size() int64
	Identity() FileIdentity
	close() error
}

// stageStat is the no-follow metadata of one directory entry. Size is non-zero
// only for a regular file.
type stageStat struct {
	Kind     OutputKind
	Size     int64
	Identity FileIdentity
}

type osFileHandle struct {
	f *os.File
}

func (h *osFileHandle) Write(p []byte) (int, error)                  { return h.f.Write(p) }
func (h *osFileHandle) Seek(offset int64, whence int) (int64, error) { return h.f.Seek(offset, whence) }
func (h *osFileHandle) Truncate(size int64) error                    { return h.f.Truncate(size) }
func (h *osFileHandle) close() error                                 { return h.f.Close() }
