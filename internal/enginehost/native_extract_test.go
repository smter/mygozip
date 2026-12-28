package enginehost

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"mygozip/internal/archive"
)

// Minimal single-file RAR 4 fixture used only to exercise the read-only RAR
// extraction path. Provenance: Homebrew/brew tag 4.2.21, path
// Library/Homebrew/test/support/fixtures/cask/container.rar.
// Source URL: https://raw.githubusercontent.com/Homebrew/brew/4.2.21/Library/Homebrew/test/support/fixtures/cask/container.rar
// SHA-256: 419af7864c0e1f125515c49b08bd22e0f7de39f5285897c440fe03c714871763 (87 bytes).
// License: Homebrew/brew BSD-2-Clause (License.txt); fixture data only, 17 bytes "#!/bin/sh\nexit 0\n".
const nativeRARFixtureBase64 = "UmFyIRoHAM+QcwAADQAAAAAAAABbn3QgkCsAEQAAABEAAAAD4oZFw/AVFEkdMAkA7YEAAGNvbnRhaW5lcgDAIyEvYmluL3NoCmV4aXQgMArEPXsAQAcA"

const (
	nativeRARFixtureSHA256 = "419af7864c0e1f125515c49b08bd22e0f7de39f5285897c440fe03c714871763"
	nativeRARContentSHA256 = "306c6ca7407560340797866e077e053627ad409277d1b9da58106fce4cf717cb"
	nativeRARContent       = "#!/bin/sh\nexit 0\n"
)

func nativeWriteRARFixture(t *testing.T) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(nativeRARFixtureBase64)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != nativeRARFixtureSHA256 {
		t.Fatalf("embedded RAR fixture digest drifted")
	}
	path := filepath.Join(t.TempDir(), "container.rar")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNativeExtractReadOnlyAndRawFormats(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged extraction is only implemented on macOS")
	}
	e := nativeOpenEngine(t, nativeWriteGates())
	ctx := shortCtx(t)
	caps, err := e.Capabilities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []archive.Format{
		archive.Format7z, archive.FormatZip, archive.FormatGZip, archive.FormatBZip2, archive.FormatXZ, archive.FormatTar, archive.FormatWim,
		archive.FormatRar, archive.FormatRar5, archive.FormatZstd, archive.FormatBrotli, archive.FormatLZ4, archive.FormatLZ5, archive.FormatLizard,
	} {
		fc, ok := caps.Format(f)
		if !ok || !fc.Read {
			t.Fatalf("capability %s is not readable: %+v ok=%v", f, fc, ok)
		}
	}
	for _, f := range []archive.Format{archive.FormatRar, archive.FormatRar5} {
		if fc, _ := caps.Format(f); fc.Write || len(fc.WriteCodecs) != 0 || fc.WriteLevels != 0 {
			t.Fatalf("read-only %s advertised write: %+v", f, fc)
		}
	}

	t.Run("rar is extracted read-only from the pinned fixture", func(t *testing.T) {
		rarPath := nativeWriteRARFixture(t)
		ref := publishRef(t, rarPath)
		testPlan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &ref})
		if err != nil {
			t.Fatalf("Plan RAR Test: %v", err)
		}
		testRes, err := e.Run(ctx, testPlan, archive.RunOptions{})
		if err != nil || testRes.Status != archive.RunCompleted || testRes.Files != 1 || len(testRes.Failures) != 0 {
			t.Fatalf("RAR Test = %+v, %v", testRes, err)
		}
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan RAR Extract: %v", err)
		}
		if plan.Format != archive.FormatRar {
			t.Fatalf("RAR plan format = %s", plan.Format)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err != nil {
			t.Fatalf("Run RAR Extract: %v", err)
		}
		if res.Status != archive.RunCompleted || res.Files != 1 || res.Directories != 0 || len(res.Artifacts) != 1 {
			t.Fatalf("RAR extract result = %+v", res)
		}
		gotPath := filepath.Join(target, "container")
		if len(res.Artifacts) != 1 || res.Artifacts[0] != gotPath {
			t.Fatalf("RAR artifacts = %v, want [%s]", res.Artifacts, gotPath)
		}
		if got := nativeSHA256File(t, gotPath); got != nativeRARContentSHA256 {
			t.Fatalf("RAR extracted sha = %s", got)
		}
		if b, err := os.ReadFile(gotPath); err != nil || string(b) != nativeRARContent {
			t.Fatalf("RAR extracted content = %q err=%v", b, err)
		}
		if nativeTryOracle7zz(t) != "" {
			if out, err := nativeRun7zz(t, "", "t", rarPath); err != nil {
				t.Fatalf("7zz t RAR: %v\n%s", err, out)
			}
			outDir := t.TempDir()
			if out, err := nativeRun7zz(t, "", "x", "-y", "-o"+outDir, rarPath); err != nil {
				t.Fatalf("7zz x RAR: %v\n%s", err, out)
			}
			writeAssertTrees(t, "rar oracle tree", writeSnapshot(t, outDir), writeSnapshot(t, target))
		}
		for _, f := range []archive.Format{archive.FormatRar, archive.FormatRar5} {
			if _, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{errPathForRAR(t)}, TargetDir: t.TempDir(), Format: f}); err == nil {
				t.Fatalf("Plan create %s succeeded", f)
			} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
				t.Fatalf("create %s code = %s, want Unsupported (%v)", f, code, err)
			}
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("raw single-stream formats extract by actual name and content", func(t *testing.T) {
		root := t.TempDir()
		input := filepath.Join(root, "hello.txt")
		if err := os.WriteFile(input, deterministicBytes("native-raw-extract", 24<<10), 0o644); err != nil {
			t.Fatal(err)
		}
		inputSHA := nativeSHA256File(t, input)
		cases := []struct {
			name        string
			format      archive.Format
			level       archive.LevelSelection
			ext, entry  string
			unknownSize bool
		}{
			{"gzip", archive.FormatGZip, plannerLevel(t, 7), ".gz", "hello.txt", false},
			{"bzip2", archive.FormatBZip2, plannerLevel(t, 7), ".bz2", "hello", true},
			{"xz", archive.FormatXZ, plannerLevel(t, 7), ".xz", "hello", false},
			{"zstd", archive.FormatZstd, plannerLevel(t, 7), ".zst", "hello", true},
			{"brotli", archive.FormatBrotli, plannerLevel(t, 11), ".br", "hello", true},
			{"lz4", archive.FormatLZ4, plannerLevel(t, 12), ".lz4", "hello", true},
			{"lz5", archive.FormatLZ5, plannerLevel(t, 15), ".lz5", "hello", true},
			{"lizard", archive.FormatLizard, plannerLevel(t, 49), ".liz", "hello", true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, createRes, archivePath := nativeCreateAndRun(t, e, archive.Request{Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: t.TempDir(), Format: tc.format, Level: tc.level})
				if createRes.Status != archive.RunCompleted || createRes.Files != 1 {
					t.Fatalf("create result = %+v", createRes)
				}
				if filepath.Base(archivePath) != "hello"+tc.ext {
					t.Fatalf("archive name = %s", archivePath)
				}
				listing, err := e.Inspect(ctx, archive.ArchiveRef{Path: archivePath}, archive.InspectOptions{})
				if err != nil || listing.Format != tc.format || len(listing.Entries) != 1 || listing.Entries[0].Path != tc.entry || listing.Entries[0].Directory {
					t.Fatalf("listing = %+v err=%v, want entry %q", listing, err, tc.entry)
				}
				if tc.unknownSize && listing.Entries[0].Size != 0 {
					t.Fatalf("%s entry reports size %d; the unknown-size content-binding path would not be exercised", tc.name, listing.Entries[0].Size)
				}
				target := t.TempDir()
				plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &archive.ArchiveRef{Path: archivePath}, TargetDir: target, Layout: archive.ExtractSmart})
				if err != nil {
					t.Fatalf("Plan extract: %v", err)
				}
				res, err := e.Run(ctx, plan, archive.RunOptions{})
				if err != nil {
					t.Fatalf("Run extract: %v", err)
				}
				if res.Status != archive.RunCompleted || res.Files != 1 || res.Directories != 0 {
					t.Fatalf("extract result = %+v", res)
				}
				writeAssertTrees(t, "raw extracted tree", map[string]writeTreeEntry{tc.entry: {Kind: "file", SHA256: inputSHA}}, writeSnapshot(t, target))
				publishAssertNoStaging(t, target)
			})
		}
	})

	t.Run("wim container extracts with its real tree", func(t *testing.T) {
		src := filepath.Join(t.TempDir(), "wim-in")
		if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("wim-extract-a\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, "sub", "b.txt"), []byte("wim-extract-b\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, createRes, archivePath := nativeCreateAndRun(t, e, archive.Request{Operation: archive.OperationCreate, Inputs: []string{src}, TargetDir: t.TempDir(), Format: archive.FormatWim})
		if createRes.Status != archive.RunCompleted || createRes.Files != 2 {
			t.Fatalf("WIM create result = %+v", createRes)
		}
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &archive.ArchiveRef{Path: archivePath}, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan WIM extract: %v", err)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err != nil || res.Status != archive.RunCompleted {
			t.Fatalf("Run WIM extract = %+v, %v", res, err)
		}
		writeAssertTrees(t, "wim extracted tree", writeSnapshot(t, src), writeSnapshot(t, filepath.Join(target, "wim-in")))
		publishAssertNoStaging(t, target)
	})
}

func errPathForRAR(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "input.bin")
	if err := os.WriteFile(p, []byte("rar read-only input"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNativeExtractContentTamperCancelAndStale(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged extraction is only implemented on macOS")
	}
	e := nativeOpenEngine(t, nativeWriteGates())
	ctx := shortCtx(t)

	marker := []byte("RAW-TAMPER-MARKER-77\n" + "compressible raw content line\n")
	src := filepath.Join(t.TempDir(), "payload.txt")
	if err := os.WriteFile(src, append(append([]byte{}, marker...), deterministicBytes("native-raw-tamper", 4096)...), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, gzipPath := nativeCreateAndRun(t, e, archive.Request{Operation: archive.OperationCreate, Inputs: []string{src}, TargetDir: t.TempDir(), Format: archive.FormatGZip, Level: plannerLevel(t, 5)})

	for _, mode := range []string{"publish", "verify"} {
		t.Run("same-size tamper "+mode, func(t *testing.T) {
			target := t.TempDir()
			verifyTmp := t.TempDir()
			worker, moduleDir := publishContentTamperWorker(t, target, verifyTmp, "extract", mode, "RAW-TAMPER-MARKER-77")
			t.Setenv("TMPDIR", verifyTmp)
			e2 := openPublishEngineAt(t, worker, moduleDir, publishWriteGates())
			plan, err := e2.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &archive.ArchiveRef{Path: gzipPath}, TargetDir: target, Layout: archive.ExtractSmart})
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			res, err := e2.Run(ctx, plan, archive.RunOptions{})
			if err == nil {
				t.Fatalf("tampered raw extraction was published: %+v", res)
			}
			if code, _ := ErrorCodeOf(err); code != CodeVerification {
				t.Fatalf("tamper code = %s, want VerificationFailed (%v)", code, err)
			}
			if entries, _ := os.ReadDir(target); len(entries) != 0 {
				t.Fatalf("tampered raw extraction published entries: %v", entries)
			}
			publishAssertNoStaging(t, target)
			publishAssertTempCleaned(t, verifyTmp)
		})
	}

	t.Run("source archive changed after plan is stale", func(t *testing.T) {
		other := filepath.Join(t.TempDir(), "other.txt")
		if err := os.WriteFile(other, deterministicBytes("native-raw-other", 2048), 0o644); err != nil {
			t.Fatal(err)
		}
		_, _, otherGzip := nativeCreateAndRun(t, e, archive.Request{Operation: archive.OperationCreate, Inputs: []string{other}, TargetDir: t.TempDir(), Format: archive.FormatGZip, Level: plannerLevel(t, 5)})
		copyPath := filepath.Join(t.TempDir(), "source.gz")
		nativeCopyFile(t, gzipPath, copyPath)
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &archive.ArchiveRef{Path: copyPath}, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		nativeCopyFile(t, otherGzip, copyPath)
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("Run accepted a replaced source archive")
		} else {
			code, _ := ErrorCodeOf(err)
			if code != CodePlanStale && code != CodeSourceChanged {
				t.Fatalf("replaced source code = %s, want PlanStale/SourceChanged (%v)", code, err)
			}
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("stale raw extraction wrote entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("cancel cleans a raw extraction", func(t *testing.T) {
		bigSrc := filepath.Join(t.TempDir(), "big.txt")
		if err := os.WriteFile(bigSrc, deterministicBytes("native-raw-extract-cancel", 32<<20), 0o644); err != nil {
			t.Fatal(err)
		}
		_, _, bigGzip := nativeCreateAndRun(t, e, archive.Request{Operation: archive.OperationCreate, Inputs: []string{bigSrc}, TargetDir: t.TempDir(), Format: archive.FormatGZip, Level: plannerLevel(t, 5)})
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &archive.ArchiveRef{Path: bigGzip}, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		var once sync.Once
		var progress atomic.Int32
		res, err := e.Run(runCtx, plan, archive.RunOptions{OnEvent: func(ev archive.Event) {
			if ev.Kind == archive.EventProgress {
				progress.Add(1)
				once.Do(cancel)
			}
		}})
		if err != nil {
			t.Fatalf("cancelled raw extract returned error: %v", err)
		}
		if res.Status != archive.RunCancelled {
			t.Fatalf("cancelled raw extract status = %s, want cancelled (%+v)", res.Status, res)
		}
		if progress.Load() == 0 {
			t.Fatal("no progress observed before cancel")
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("cancelled raw extraction published entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})
}
