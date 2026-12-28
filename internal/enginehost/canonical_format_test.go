package enginehost

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"mygozip/internal/archive"
)

// These tests exercise the public Inspect/Plan surface with a synthetic worker
// for metadata normalization, catalog alignment and strict rejection only.
// Real extended format interoperability is proven against a compiled runtime
// in a private harness, not by this file.
func canonicalInspectSource(t *testing.T) FileSource {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sample.bin")
	if err := os.WriteFile(path, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := NewFileSource(path)
	if err != nil {
		t.Fatal(err)
	}
	return src
}

func canonicalOpenFakeEngine(t *testing.T, f *fakeSetup) *Engine {
	t.Helper()
	raw, err := json.MarshalIndent(f.diskBuild, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.moduleDir, "engine-build.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	f.scenario.Manifest = mustJSON(f.ackManifest)
	f.scenario.Capabilities = f.ackCaps
	f.scenario.Protocol = f.ackProtocol
	f.scenario.ABIVersion = f.ackABI
	f.scenario.Limits = f.ackLimits
	if err := os.WriteFile(filepath.Join(f.moduleDir, "scenario.json"), mustJSON(f.scenario), 0o644); err != nil {
		t.Fatal(err)
	}
	e, err := OpenEngine(shortCtx(t), EngineOptions{WorkerPath: f.workerPath, ModuleDir: f.moduleDir, Gates: archive.StageGates{archive.GateRead: true}})
	if err != nil {
		t.Fatalf("OpenEngine: %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

func TestRuntimeFormatMetadataCanonicalAliases(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want archive.Format
	}{
		{"zstd-lower", "zstd", archive.FormatZstd},
		{"zstd-alias", "zst", archive.FormatZstd},
		{"zstd-handler-case", "Zstd", archive.FormatZstd},
		{"zstd-trim-case", "  ZSTD  ", archive.FormatZstd},
		{"brotli-handler", "Brotli", archive.FormatBrotli},
		{"brotli-alias", "br", archive.FormatBrotli},
		{"brotli-trim-case", "\tbRoTLi ", archive.FormatBrotli},
		{"lizard-handler", "Lizard", archive.FormatLizard},
		{"lizard-alias", "liz", archive.FormatLizard},
		{"lizard-trim-case", "  LIZARD\n", archive.FormatLizard},
		{"lz4-handler", "LZ4", archive.FormatLZ4},
		{"lz5-handler", "LZ5", archive.FormatLZ5},
		{"7z-lower", "7z", archive.Format7z},
		{"zip-upper", "ZIP", archive.FormatZip},
		{"tar-title", "Tar", archive.FormatTar},
		{"gzip-lower", "gzip", archive.FormatGZip},
		{"rar-handler", "Rar", archive.FormatRar},
		{"rar5-handler", "Rar5", archive.FormatRar5},
		{"unknown-valid-cab", "Cab", archive.Format("cab")},
		{"unknown-valid-apfs", "APFS", archive.Format("apfs")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeSetup(t, "serve")
			f.scenario.Archive = &archiveWire{Format: tc.raw}
			c := f.start(t)
			ctx := shortCtx(t)
			if _, err := c.Hello(ctx); err != nil {
				t.Fatalf("Hello: %v", err)
			}
			listing, err := c.InspectIndexed(ctx, canonicalInspectSource(t), "")
			if err != nil {
				t.Fatalf("InspectIndexed(%q): %v", tc.raw, err)
			}
			if listing.Format != tc.want {
				t.Fatalf("Format(%q) = %q, want %q", tc.raw, listing.Format, tc.want)
			}
			if listing.Meta.RawFormat != tc.raw {
				t.Fatalf("RawFormat(%q) = %q", tc.raw, listing.Meta.RawFormat)
			}
		})
	}
}

func TestRuntimeFormatMetadataRejectsInvalidFormat(t *testing.T) {
	cases := []struct {
		name string
		meta archiveWire
	}{
		{"empty", archiveWire{Format: ""}},
		{"spaces", archiveWire{Format: "   "}},
		{"tab", archiveWire{Format: "\t"}},
		{"space-in-name", archiveWire{Format: "bad name!"}},
		{"slash-in-name", archiveWire{Format: "bad/name"}},
		{"non-ascii", archiveWire{Format: "café"}},
		{"embedded-newline", archiveWire{Format: "7z\nbad"}},
		{"count-mismatch", archiveWire{Format: "7z", ItemCount: 2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeSetup(t, "serve")
			f.scenario.Archive = &tc.meta
			c := f.start(t)
			ctx := shortCtx(t)
			if _, err := c.Hello(ctx); err != nil {
				t.Fatalf("Hello: %v", err)
			}
			listing, err := c.InspectIndexed(ctx, canonicalInspectSource(t), "")
			if err == nil {
				t.Fatalf("InspectIndexed accepted invalid metadata: %+v", listing)
			}
			code, _ := ErrorCodeOf(err)
			if code != CodeEngineProtocol {
				t.Fatalf("error code = %s, want %s (%v)", code, CodeEngineProtocol, err)
			}
			if listing.Format != "" || listing.Meta.RawFormat != "" || len(listing.Items) != 0 {
				t.Fatalf("invalid metadata leaked a listing: %+v", listing)
			}
		})
	}
}

func TestEngineCanonicalRuntimeFormatMatchesCapabilities(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("verified product platforms are macOS and Windows")
	}
	cases := []struct {
		raw  string
		want archive.Format
	}{
		{"Brotli", archive.FormatBrotli},
		{"Zstd", archive.FormatZstd},
		{"Lizard", archive.FormatLizard},
		{"LZ4", archive.FormatLZ4},
		{"lz5", archive.FormatLZ5},
	}
	for _, tc := range cases {
		t.Run(string(tc.want), func(t *testing.T) {
			f := newFakeSetup(t, "serve")
			f.ackCaps.Formats = []RawFormat{
				{Name: "7z", Extensions: []string{"7z"}, CanExtract: true, CanUpdate: true},
				{Name: "zstd", Extensions: []string{"zstd"}, CanExtract: true, CanUpdate: true},
				{Name: "brotli", Extensions: []string{"br"}, CanExtract: true, CanUpdate: true},
				{Name: "lizard", Extensions: []string{"liz"}, CanExtract: true, CanUpdate: true},
				{Name: "lz4", Extensions: []string{"lz4"}, CanExtract: true, CanUpdate: true},
				{Name: "lz5", Extensions: []string{"lz5"}, CanExtract: true, CanUpdate: true},
			}
			f.scenario.Archive = &archiveWire{
				Format: tc.raw, ItemCount: 1,
				Items: []archiveItemWire{{Index: 0, Path: "fresh-mixed.bin", Size: 5, PackedSize: 5}},
			}
			e := canonicalOpenFakeEngine(t, f)
			ctx := shortCtx(t)
			path := filepath.Join(t.TempDir(), "sample.bin")
			if err := os.WriteFile(path, []byte("fixture"), 0o644); err != nil {
				t.Fatal(err)
			}
			ref := archive.ArchiveRef{Path: path}
			listing, err := e.Inspect(ctx, ref, archive.InspectOptions{})
			if err != nil {
				t.Fatalf("Inspect: %v", err)
			}
			if listing.Format != tc.want {
				t.Fatalf("Inspect format = %q, want %q", listing.Format, tc.want)
			}
			testPlan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &ref})
			if err != nil {
				t.Fatalf("Plan(Test): %v", err)
			}
			if testPlan.Format != tc.want {
				t.Fatalf("Test plan format = %q, want %q", testPlan.Format, tc.want)
			}
			extractPlan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: t.TempDir()})
			if err != nil {
				t.Fatalf("Plan(Extract): %v", err)
			}
			if extractPlan.Format != tc.want {
				t.Fatalf("Extract plan format = %q, want %q", extractPlan.Format, tc.want)
			}
			if _, herr := e.Inspect(ctx, ref, archive.InspectOptions{FormatHint: tc.want}); herr == nil {
				t.Fatalf("Inspect accepted FormatHint %q", tc.want)
			} else if code, _ := ErrorCodeOf(herr); code != CodeUnsupported {
				t.Fatalf("FormatHint error code = %s, want %s (%v)", code, CodeUnsupported, herr)
			}
		})
	}
}
