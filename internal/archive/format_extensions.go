package archive

import "strings"

// FormatExtensions groups the simple readable file extensions for one
// statically cataloged archive format. Extensions are lowercase, without a
// leading dot, and are registration material only: runtime availability still
// comes from a live capability snapshot and verified gates.
type FormatExtensions struct {
	Format     Format
	Extensions []string
}

// simpleFormatExtensions is the canonical static simple-extension metadata for
// the catalog-readable archive formats. It is the single owner used by the
// shell integration generator; the UI open-filter list is only a subset
// cross-check, never a narrowing source.
//
// RAR5 shares .rar with RAR and therefore shares the RAR document type/UTI
// rather than introducing a duplicate extension. Runtime-only handlers that
// have no static catalog FormatProfile are deliberately absent: this table
// claims only the 20 static readable-format aliases, not all raw runtime
// handlers.
var simpleFormatExtensions = []FormatExtensions{
	{Format: Format7z, Extensions: []string{"7z"}},
	{Format: FormatZip, Extensions: []string{"zip"}},
	{Format: FormatGZip, Extensions: []string{"gz", "gzip", "tgz"}},
	{Format: FormatBZip2, Extensions: []string{"bz2", "bzip2", "tbz2"}},
	{Format: FormatXZ, Extensions: []string{"xz", "txz"}},
	{Format: FormatTar, Extensions: []string{"tar"}},
	{Format: FormatWim, Extensions: []string{"wim"}},
	{Format: FormatRar, Extensions: []string{"rar"}},
	{Format: FormatZstd, Extensions: []string{"zst"}},
	{Format: FormatBrotli, Extensions: []string{"br", "brotli", "tbr"}},
	{Format: FormatLZ4, Extensions: []string{"lz4"}},
	{Format: FormatLZ5, Extensions: []string{"lz5"}},
	{Format: FormatLizard, Extensions: []string{"liz"}},
}

// ReadableFormatExtensions returns defensive copies of the catalog-owned
// simple extensions grouped by static format, in catalog order.
func ReadableFormatExtensions() []FormatExtensions {
	out := make([]FormatExtensions, len(simpleFormatExtensions))
	for i, group := range simpleFormatExtensions {
		out[i] = FormatExtensions{
			Format:     group.Format,
			Extensions: append([]string(nil), group.Extensions...),
		}
	}
	return out
}

// ReadableSimpleExtensions returns the flattened simple extensions in catalog
// order. Callers must not use it as a complete claim about runtime-only raw
// handlers; it covers only statically cataloged readable formats.
func ReadableSimpleExtensions() []string {
	out := make([]string, 0, len(simpleFormatExtensions))
	for _, group := range simpleFormatExtensions {
		out = append(out, group.Extensions...)
	}
	return out
}

// FormatForReadableExtension maps a simple lowercase extension (no dot) to its
// statically readable catalog format. Unknown, multi-dot, uppercase, or
// diagnostic tokens fail closed.
func FormatForReadableExtension(extension string) (Format, bool) {
	if extension == "" || extension != strings.ToLower(extension) {
		return "", false
	}
	for _, group := range simpleFormatExtensions {
		for _, candidate := range group.Extensions {
			if candidate == extension {
				return group.Format, true
			}
		}
	}
	return "", false
}
