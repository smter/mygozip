package safefs

// OutputKind classifies an entry in an output mapping or an inspected target.
type OutputKind uint8

const (
	// OutputFile is a regular file.
	OutputFile OutputKind = iota + 1
	// OutputDir is a directory.
	OutputDir
	// OutputSymlink is a symbolic link.
	OutputSymlink
	// OutputOther is a special file or a Windows reparse point. It is reported
	// by Inspect but is never accepted in an output mapping.
	OutputOther
)

func (k OutputKind) String() string {
	switch k {
	case OutputFile:
		return "file"
	case OutputDir:
		return "dir"
	case OutputSymlink:
		return "symlink"
	case OutputOther:
		return "other"
	default:
		return "unknown"
	}
}

// Existing describes an entry found by [Root.Inspect].
type Existing struct {
	Kind     OutputKind
	Identity FileIdentity
}

// OverwriteIntent selects whether commit may replace an existing regular file.
// The zero value is NoOverwrite; construct values with [NoOverwrite] or
// [OverwriteConfirmed].
type OverwriteIntent struct {
	replace  bool
	expected FileIdentity
}

// NoOverwrite returns the default intent: fail with [ErrExists] if the target
// exists. Publication uses an atomic no-replace rename, so a target created
// concurrently also fails without being overwritten.
func NoOverwrite() OverwriteIntent { return OverwriteIntent{} }

// OverwriteConfirmed permits replacing an existing regular file only when its
// current identity equals expected. A missing target, a different identity, a
// link, a directory, or another non-regular entry fails with [ErrPathChanged]
// before any replacement.
func OverwriteConfirmed(expected FileIdentity) OverwriteIntent {
	return OverwriteIntent{replace: true, expected: expected}
}

func (o OverwriteIntent) allowsReplace() bool            { return o.replace }
func (o OverwriteIntent) expectedIdentity() FileIdentity { return o.expected }

// OutputMappingFile is one approved output entry for [Root.Commit]. LinkTarget
// is required only for OutputSymlink and validated relative to the root.
// Overwrite applies only to OutputFile.
type OutputMappingFile struct {
	Path       RelativePath
	Kind       OutputKind
	LinkTarget string
	Overwrite  OverwriteIntent
}

// CommitResult counts work completed before Commit returned. Files and Links
// are entries published; Dirs are directories created in the target tree.
// On error the counts include successful earlier entries.
type CommitResult struct {
	Files int
	Dirs  int
	Links int
}

// Cleanup counts entries removed from staging. Dirs includes the staging
// directory itself when Cleanup removes it.
type Cleanup struct {
	Files int
	Dirs  int
	Links int
}
