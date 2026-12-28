package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"mygozip/internal/command"
	"mygozip/internal/platform"
)

// DirEntry is one real filesystem item listed by ListDir. It reports only what
// the OS says (name, type, size, modification time); archive detection stays
// with the engine and the UI's selection type.
type DirEntry struct {
	Name      string
	Path      string
	IsDir     bool
	IsSymlink bool
	Size      int64
	Modified  time.Time
}

// DirListing is a read-only directory listing. Parent is the clean absolute
// parent directory, or empty at a filesystem root. Entries keep the OS order
// (sorted by name).
type DirListing struct {
	Path    string
	Parent  string
	Entries []DirEntry
}

// ListDir reads one directory with os.ReadDir. It never writes, creates or
// deletes anything, and it never falls back to a user home directory: the
// caller passes the path it is browsing.
func (s *Service) ListDir(path string) (DirListing, error) {
	if s.closed.Load() {
		return DirListing{}, ErrClosed
	}
	abs, err := platform.CheckPath(path)
	if err != nil {
		return DirListing{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DirListing{}, fmt.Errorf("%w: %q", platform.ErrMissing, abs)
		}
		return DirListing{}, &platform.Error{Reason: command.ReasonSelection, Message: fmt.Sprintf("can't inspect %q: %v", abs, err)}
	}
	if !info.IsDir() {
		return DirListing{}, &platform.Error{Reason: command.ReasonSelection, Message: fmt.Sprintf("%q is not a directory", abs)}
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DirListing{}, fmt.Errorf("%w: %q", platform.ErrMissing, abs)
		}
		return DirListing{}, &platform.Error{Reason: command.ReasonSelection, Message: fmt.Sprintf("can't list %q: %v", abs, err)}
	}
	parent := filepath.Dir(abs)
	if parent == abs {
		parent = ""
	}
	out := DirListing{Path: abs, Parent: parent, Entries: make([]DirEntry, 0, len(entries))}
	for _, entry := range entries {
		entryInfo, ierr := entry.Info()
		if ierr != nil {
			if errors.Is(ierr, os.ErrNotExist) {
				continue
			}
			return DirListing{}, &platform.Error{Reason: command.ReasonSelection, Message: fmt.Sprintf("can't inspect %q: %v", filepath.Join(abs, entry.Name()), ierr)}
		}
		out.Entries = append(out.Entries, DirEntry{
			Name:      entry.Name(),
			Path:      filepath.Join(abs, entry.Name()),
			IsDir:     entry.IsDir(),
			IsSymlink: entry.Type()&os.ModeSymlink != 0,
			Size:      entryInfo.Size(),
			Modified:  entryInfo.ModTime(),
		})
	}
	return out, nil
}
