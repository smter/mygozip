package archive

import (
	"reflect"
	"strings"
	"testing"
)

func TestReadableFormatExtensionsAreCatalogOwnedAndExact(t *testing.T) {
	wantGroups := []FormatExtensions{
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
	got := ReadableFormatExtensions()
	if !reflect.DeepEqual(got, wantGroups) {
		t.Fatalf("ReadableFormatExtensions() = %#v, want %#v", got, wantGroups)
	}
	var wantFlat []string
	seen := map[string]bool{}
	for _, group := range got {
		for _, ext := range group.Extensions {
			if ext == "" || ext != strings.ToLower(ext) || strings.ContainsAny(ext, ".*/\\") {
				t.Errorf("format %q extension %q is not a safe simple lowercase token", group.Format, ext)
			}
			for _, r := range ext {
				if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
					t.Errorf("format %q extension %q contains a non-token character", group.Format, ext)
				}
			}
			if seen[ext] {
				t.Errorf("duplicate simple extension %q", ext)
			}
			seen[ext] = true
			wantFlat = append(wantFlat, ext)
		}
	}
	if len(wantFlat) != 20 {
		t.Fatalf("simple readable extension count=%d want 20", len(wantFlat))
	}
	if flat := ReadableSimpleExtensions(); !reflect.DeepEqual(flat, wantFlat) {
		t.Errorf("ReadableSimpleExtensions() = %v, want %v", flat, wantFlat)
	}

	// Returned slices are copies: callers cannot mutate the catalog metadata.
	got[0].Extensions[0] = "mutated"
	flat := ReadableSimpleExtensions()
	flat[0] = "mutated"
	if again := ReadableFormatExtensions(); again[0].Extensions[0] != "7z" {
		t.Error("ReadableFormatExtensions exposes shared mutable slices")
	}
	if again := ReadableSimpleExtensions(); again[0] != "7z" {
		t.Error("ReadableSimpleExtensions exposes shared mutable slices")
	}
}

func TestReadableFormatExtensionsCoverStaticCatalogAndRuntimeNames(t *testing.T) {
	byFormat := map[Format][]string{}
	for _, group := range ReadableFormatExtensions() {
		if _, dup := byFormat[group.Format]; dup {
			t.Errorf("format %q appears twice in extension metadata", group.Format)
		}
		byFormat[group.Format] = group.Extensions
		profile, ok := catalogFormatProfile(group.Format)
		if !ok {
			t.Errorf("extension metadata format %q has no catalog profile", group.Format)
			continue
		}
		if !profile.Readable {
			t.Errorf("extension metadata format %q is not statically readable", group.Format)
		}
		if len(group.Extensions) == 0 {
			t.Errorf("extension metadata format %q has no extensions", group.Format)
		}
	}

	// Forward compatibility: every static readable profile must be covered,
	// except RAR5 which shares .rar with RAR.
	for _, profile := range DefaultCatalog().FormatProfiles() {
		if !profile.Readable {
			continue
		}
		if profile.Format == FormatRar5 {
			if len(byFormat[FormatRar]) == 0 || byFormat[FormatRar5] != nil {
				t.Errorf("RAR5 must share RAR's .rar extension without a duplicate .rar5 entry")
			}
			continue
		}
		if len(byFormat[profile.Format]) == 0 {
			t.Errorf("statically readable format %q has no simple extension metadata", profile.Format)
		}
	}

	// Every statically readable source truth is covered and its runtime handler
	// name resolves back through the catalog runtime-name mapping.
	for _, truth := range formatSourceTruths {
		if !truth.NativeRead {
			continue
		}
		profile, ok := catalogFormatProfile(truth.Format)
		if !ok || !profile.Readable {
			continue
		}
		if truth.Format == FormatRar5 {
			if len(byFormat[FormatRar]) == 0 || byFormat[FormatRar5] != nil {
				t.Errorf("RAR5 source truth is not covered through the RAR extension")
			}
			continue
		}
		if len(byFormat[truth.Format]) == 0 {
			t.Errorf("runtime-readable format %q has no simple extension metadata", truth.Format)
		}
		runtimeFormat, ok := FormatForRuntimeName(truth.HandlerName)
		if !ok || runtimeFormat != truth.Format {
			t.Errorf("runtime handler %q maps to %q, want %q", truth.HandlerName, runtimeFormat, truth.Format)
		}
	}

	// Runtime-only handlers and multi-dot/alias guesses must not leak into the
	// static registration metadata.
	for _, ext := range []string{"cab", "apfs", "img", "dmg", "rar5", "tar.gz", "tar.bz2", "tar.xz"} {
		if _, ok := FormatForReadableExtension(ext); ok {
			t.Errorf("runtime-only or multi-dot token %q must not be in simple readable metadata", ext)
		}
	}
}

func TestFormatForReadableExtensionStrictTokensAndRar5(t *testing.T) {
	want := map[string]Format{
		"7z": Format7z, "zip": FormatZip,
		"gz": FormatGZip, "gzip": FormatGZip, "tgz": FormatGZip,
		"bz2": FormatBZip2, "bzip2": FormatBZip2, "tbz2": FormatBZip2,
		"xz": FormatXZ, "txz": FormatXZ,
		"tar": FormatTar, "wim": FormatWim, "rar": FormatRar,
		"zst": FormatZstd, "br": FormatBrotli, "brotli": FormatBrotli, "tbr": FormatBrotli,
		"lz4": FormatLZ4, "lz5": FormatLZ5, "liz": FormatLizard,
	}
	for ext, format := range want {
		got, ok := FormatForReadableExtension(ext)
		if !ok || got != format {
			t.Errorf("FormatForReadableExtension(%q) = %q, %v; want %q, true", ext, got, ok, format)
		}
	}
	for _, bad := range []string{"", "7Z", "tar.gz", ".7z", "*.7z", "7z ", " 7z", "zip/7z", "unknown"} {
		if got, ok := FormatForReadableExtension(bad); ok || got != "" {
			t.Errorf("FormatForReadableExtension(%q) = %q, %v; want false", bad, got, ok)
		}
	}
	if _, ok := FormatForReadableExtension("rar5"); ok {
		t.Error("RAR5 must not get a separate .rar5 extension; it shares .rar with RAR")
	}
	if got, ok := FormatForReadableExtension("rar"); !ok || got != FormatRar {
		t.Errorf("shared .rar must map to RAR, got %q, %v", got, ok)
	}
}
