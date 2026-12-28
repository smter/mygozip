package archive_test

import (
	"strings"
	"testing"

	"mygozip/internal/archive"
)

// The production NanaZip.Codecs worker reports these seven handlers with
// friendly names that contain spaces or parentheses; the host maps them to
// the canonical short format identifiers shared with capabilities and plans.
var friendlyRuntimeFormatAliases = []struct {
	runtimeName string
	format      archive.Format
}{
	{".Electron Archive (asar)", archive.Format("asar")},
	{".NET Single File Application", archive.Format("dotnet")},
	{"Linear Executable (LE)", archive.Format("le")},
	{"New Executable (NE)", archive.Format("ne")},
	{"Package Resource Index (PRI)", archive.Format("pri")},
	{"WebAssembly (WASM)", archive.Format("wasm")},
	{"Windows Registry Hive", archive.Format("registry")},
}

func TestRuntimeFriendlyFormatAliases(t *testing.T) {
	for _, tc := range friendlyRuntimeFormatAliases {
		for _, name := range []string{
			tc.runtimeName,
			"  " + tc.runtimeName + "  ",
			strings.ToUpper(tc.runtimeName),
			strings.ToLower(tc.runtimeName),
			string(tc.format),
			strings.ToUpper(string(tc.format)),
		} {
			got, ok := archive.FormatForRuntimeName(name)
			if !ok || got != tc.format {
				t.Errorf("FormatForRuntimeName(%q) = %q, %v; want %q, true", name, got, ok, tc.format)
			}
		}
	}
}

func TestRuntimeAliasesPreserveExistingMapping(t *testing.T) {
	cases := []struct {
		name string
		want archive.Format
	}{
		{"zstd", archive.FormatZstd},
		{"ZSTD", archive.FormatZstd},
		{"  zStD  ", archive.FormatZstd},
		{"zst", archive.FormatZstd},
		{"brotli", archive.FormatBrotli},
		{"BROTLI", archive.FormatBrotli},
		{"  br\n", archive.FormatBrotli},
		{"lizard", archive.FormatLizard},
		{"LIZARD", archive.FormatLizard},
		{"liz", archive.FormatLizard},
		{"lz4", archive.FormatLZ4},
		{"LZ5", archive.FormatLZ5},
		{"Rar", archive.FormatRar},
		{"Rar5", archive.FormatRar5},
		{"7z", archive.Format7z},
		{"ZIP", archive.FormatZip},
		{"GZip", archive.FormatGZip},
		{"Tar", archive.FormatTar},
		{"BZip2", archive.FormatBZip2},
		{"XZ", archive.FormatXZ},
		{"Cab", archive.Format("cab")},
		{"APFS", archive.Format("apfs")},
		{"GGUF", archive.Format("gguf")},
		{"SafeTensors", archive.Format("safetensors")},
		{"LittleFS", archive.Format("littlefs")},
		{"WebAssembly", archive.Format("webassembly")},
		{"Custom-1.2", archive.Format("custom-1.2")},
		{"foo_bar+baz", archive.Format("foo_bar+baz")},
	}
	for _, tc := range cases {
		got, ok := archive.FormatForRuntimeName(tc.name)
		if !ok || got != tc.want {
			t.Errorf("FormatForRuntimeName(%q) = %q, %v; want %q, true", tc.name, got, ok, tc.want)
		}
	}
}

func TestRuntimeUnknownFriendlyNamesFailClosed(t *testing.T) {
	names := []string{
		"",
		"   ",
		".Electron Archive",
		"Linear Executable (XX)",
		"Windows Registry",
		"Package Resource Index (PRI) extra",
		"Mystery Archive (XYZ)",
		"asar file",
		"asar/zip",
		"bad name!",
		"未知格式",
	}
	for _, name := range names {
		if got, ok := archive.FormatForRuntimeName(name); ok {
			t.Errorf("FormatForRuntimeName(%q) = %q, true; want fail closed", name, got)
		}
	}
}

func TestFriendlyRuntimeNamesProjectReadOnlyFormats(t *testing.T) {
	runtime := archive.RuntimeSnapshot{}
	for _, tc := range friendlyRuntimeFormatAliases {
		runtime.Formats = append(runtime.Formats, archive.RuntimeFormat{Name: tc.runtimeName, CanExtract: true, External: true})
	}
	runtime.Formats = append(runtime.Formats, archive.RuntimeFormat{Name: "Mystery Archive (XYZ)", CanExtract: true, External: true})
	caps := catCapabilities(t, runtime, archive.PlatformMacOS, archive.StageGates{archive.GateRead: true})
	if len(caps.Formats) != len(friendlyRuntimeFormatAliases) {
		t.Fatalf("projected formats = %d, want %d: %+v", len(caps.Formats), len(friendlyRuntimeFormatAliases), caps.Formats)
	}
	for _, tc := range friendlyRuntimeFormatAliases {
		fc, ok := caps.Format(tc.format)
		if !ok {
			t.Errorf("canonical format %q missing from projected capabilities", tc.format)
			continue
		}
		if !fc.Read || fc.Write {
			t.Errorf("format %q = %+v; want read-only", tc.format, fc)
		}
	}
	if _, ok := caps.Format(archive.Format7z); ok {
		t.Error("unknown friendly runtime names must not be mapped to 7z")
	}
}
