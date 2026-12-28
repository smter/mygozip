package appui

import (
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"mygozip/internal/archive"
)

// locKind says what a panel shows: a real filesystem folder or the entries of
// one archive at a directory prefix inside it.
type locKind int

const (
	locNone locKind = iota
	locFS
	locArchive
)

// location is a place a panel can show. An archive location remembers the
// physical archive file and the directory prefix inside it; the archive stays
// the same when the prefix changes.
type location struct {
	kind          locKind
	fsPath        string
	archivePath   string
	archiveFormat archive.Format
	archivePrefix string
	archiveName   string
}

func fsLocation(dir string) location {
	return location{kind: locFS, fsPath: dir}
}

func archiveLocation(archivePath string, format archive.Format, prefix, name string) location {
	return location{kind: locArchive, archivePath: archivePath, archiveFormat: format, archivePrefix: prefix, archiveName: name}
}

func (l location) valid() bool { return l.kind == locFS || l.kind == locArchive }

func (l location) key() string {
	switch l.kind {
	case locFS:
		return "fs:" + l.fsPath
	case locArchive:
		return "archive:" + l.archivePath + "|" + l.archivePrefix
	}
	return ""
}

func (l location) isArchive() bool { return l.kind == locArchive }

// up returns the parent place: the parent filesystem folder, or the parent
// folder inside an archive, or the archive's own folder from the archive root.
func (l location) up() (location, bool) {
	switch l.kind {
	case locFS:
		parent := filepath.Dir(l.fsPath)
		if parent == l.fsPath || parent == "." {
			return l, false
		}
		return fsLocation(parent), true
	case locArchive:
		if l.archivePrefix == "" {
			dir := filepath.Dir(l.archivePath)
			if dir == l.archivePath {
				return l, false
			}
			return fsLocation(dir), true
		}
		prefix := strings.TrimSuffix(l.archivePrefix, "/")
		parent := path.Dir(prefix)
		if parent == "." || parent == "/" {
			parent = ""
		} else {
			parent += "/"
		}
		return archiveLocation(l.archivePath, l.archiveFormat, parent, l.archiveName), true
	}
	return l, false
}

// item is one row shown in a panel's table. Its fields are value types so the
// row stays comparable and stable across snapshots that keep the same key.
type item struct {
	Key           string // stable across sorts: "f:<path>", "a:<archive-relative path>"
	Name          string
	Path          string // absolute path in the filesystem, or archive-relative path
	Ext           string // lower-case extension without dot, "" when none
	IsDir         bool
	IsArchive     bool
	IsSymlink     bool
	ArchiveFormat archive.Format
	ArchivePrefix string // archive items: the directory prefix they show under
	Size          int64
	PackedSize    int64
	Modified      time.Time
	Method        string
	Encrypted     bool
	LinkTarget    string
	EntryIndex    int
}

func (it item) typeKey() string {
	switch {
	case it.IsDir:
		return "0:folder"
	case it.IsArchive:
		return "1:archive:" + string(it.ArchiveFormat)
	case it.Ext != "":
		return "2:ext:" + it.Ext
	default:
		return "3:file"
	}
}

// archiveSummary is the read-only overview of the archive open in a panel. It
// is shown by the Info dialog and never claims safety of its entries.
type archiveSummary struct {
	Format      archive.Format
	Path        string
	Entries     int
	Files       int
	Dirs        int
	Encrypted   int
	Size        int64
	PackedSize  int64
	Warnings    []archive.Warning
	SnapshotBad bool // reserved: a summary is only ever filled from a real Inspect
}

// paneSnap is the complete immutable state of one panel at one point. A panel
// replaces it whole, so a row never observes a half-applied listing.
type paneSnap struct {
	Loc      location
	Entries  []item
	Summary  *archiveSummary
	Loading  bool
	Loaded   bool
	ErrKey   string
	ErrText  string
	Archive  bool
	ParentOK bool
}

// errorInfo translates a service/engine error into a message key and safe
// details. It never includes a password and never invents success.
func errorInfo(err error) (key, detail string) {
	if err == nil {
		return "", ""
	}
	detail = err.Error()
	lower := strings.ToLower(detail)
	switch {
	case strings.Contains(lower, "passwordrequired"), strings.Contains(lower, "requires a password"), strings.Contains(lower, "wrongpassword"):
		return "err.passwordRequired", detail
	case strings.Contains(lower, "notanarchive"):
		return "err.notArchive", detail
	case strings.Contains(lower, "unsupported"), strings.Contains(lower, "not provided"), strings.Contains(lower, "no archive format"):
		return "err.unsupported", detail
	case strings.Contains(lower, "corrupt"), strings.Contains(lower, "incomplete"), strings.Contains(lower, "truncated"):
		return "err.corrupt", detail
	case strings.Contains(lower, "cancelled"), strings.Contains(lower, "canceled"):
		return "err.cancelled", detail
	case strings.Contains(lower, "timeout"), strings.Contains(lower, "timed out"):
		return "err.timeout", detail
	case strings.Contains(lower, "closed"):
		return "err.closed", detail
	}
	return "err.unknown", detail
}

// archiveExtFormats maps archive-looking file extensions to the read format the
// catalog exposes. It classifies filesystem selection rows only; the engine
// still detects the real format from content when an archive is opened, and
// command availability still comes from the live capability snapshot.
func archiveFormatForName(name string) (archive.Format, bool) {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".7z"):
		return archive.Format7z, true
	case strings.HasSuffix(lower, ".zip"):
		return archive.FormatZip, true
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"), strings.HasSuffix(lower, ".gz"), strings.HasSuffix(lower, ".gzip"):
		return archive.FormatGZip, true
	case strings.HasSuffix(lower, ".tar.bz2"), strings.HasSuffix(lower, ".tbz2"), strings.HasSuffix(lower, ".bz2"), strings.HasSuffix(lower, ".bzip2"):
		return archive.FormatBZip2, true
	case strings.HasSuffix(lower, ".tar.xz"), strings.HasSuffix(lower, ".txz"), strings.HasSuffix(lower, ".xz"):
		return archive.FormatXZ, true
	case strings.HasSuffix(lower, ".tar"):
		return archive.FormatTar, true
	case strings.HasSuffix(lower, ".wim"):
		return archive.FormatWim, true
	case strings.HasSuffix(lower, ".rar"):
		return archive.FormatRar, true
	case strings.HasSuffix(lower, ".zst"):
		return archive.FormatZstd, true
	case strings.HasSuffix(lower, ".br"):
		return archive.FormatBrotli, true
	case strings.HasSuffix(lower, ".lz4"):
		return archive.FormatLZ4, true
	case strings.HasSuffix(lower, ".lz5"):
		return archive.FormatLZ5, true
	case strings.HasSuffix(lower, ".liz"):
		return archive.FormatLizard, true
	}
	return "", false
}

// extensionOf returns the lower-case extension without its dot, or "".
func extensionOf(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	return strings.TrimPrefix(ext, ".")
}

// archiveBaseName is the archive file's name without its archive extensions,
// used only for default labels and naming hints. Plan computes the actual
// output names.
func archiveBaseName(archivePath string) string {
	base := filepath.Base(archivePath)
	lower := strings.ToLower(base)
	for _, ext := range []string{".tar.gz", ".tar.bz2", ".tar.xz", ".tgz", ".tbz2", ".txz", ".7z", ".zip", ".gz", ".gzip", ".bz2", ".bzip2", ".xz", ".tar", ".wim", ".rar", ".zst", ".br", ".lz4", ".lz5", ".liz"} {
		if strings.HasSuffix(lower, ext) {
			return base[:len(base)-len(ext)]
		}
	}
	return base
}

// sortedItems returns items ordered by the given table sort order. An empty
// column keeps the input order (the "unsorted" view). Folders come before
// files, as in the original file manager; ties fall back to the name.
func sortedItems(in []item, order tableSort) []item {
	out := make([]item, len(in))
	copy(out, in)
	if order.Column == "" {
		return out
	}
	less := func(a, b item) int {
		if a.IsDir != b.IsDir {
			if a.IsDir {
				return -1
			}
			return 1
		}
		switch order.Column {
		case "size":
			return compareInt64(a.Size, b.Size)
		case "packed":
			return compareInt64(a.PackedSize, b.PackedSize)
		case "modified":
			if a.Modified.Before(b.Modified) {
				return -1
			}
			if a.Modified.After(b.Modified) {
				return 1
			}
			return 0
		case "type":
			return strings.Compare(a.typeKey(), b.typeKey())
		case "method":
			return strings.Compare(strings.ToLower(a.Method), strings.ToLower(b.Method))
		case "encrypted":
			if a.Encrypted == b.Encrypted {
				return 0
			}
			if a.Encrypted {
				return 1
			}
			return -1
		default: // name
			return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
		}
	}
	desc := order.Descending
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.IsDir != b.IsDir {
			return a.IsDir
		}
		c := less(a, b)
		if desc {
			c = -c
		}
		if c == 0 {
			if desc {
				return strings.ToLower(a.Name) > strings.ToLower(b.Name)
			}
			return strings.ToLower(a.Name) < strings.ToLower(b.Name)
		}
		return c < 0
	})
	return out
}

// tableSort mirrors ui.SortOrder without importing ui into the pure data
// helpers, so sorting stays testable without a window.
type tableSort struct {
	Column     string
	Descending bool
}

func compareInt64(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// isArchiveName reports whether a path's extension names a readable archive
// format; the engine still detects the real format from content.
func isArchiveName(path string) bool {
	_, ok := archiveFormatForName(path)
	return ok
}
