package enginehost

import (
	"archive/tar"
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/safefs"
)

const plannerEncryptedPassword = "PlanSecret-123"

func plannerRuntime(t *testing.T) (string, string) {
	t.Helper()
	if p := os.Getenv("MYGOZIP_WORKER_BIN"); p != "" {
		abs, err := filepath.Abs(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(abs); err != nil {
			t.Fatalf("MYGOZIP_WORKER_BIN %s is unavailable: %v", abs, err)
		}
		return abs, filepath.Dir(abs)
	}
	private := filepath.Join(repoRoot(t), "tmp", "engine-planner", "runtime", "bin", "engine-worker")
	if _, err := os.Stat(private); err == nil {
		abs, err := filepath.Abs(private)
		if err != nil {
			t.Fatal(err)
		}
		return abs, filepath.Dir(abs)
	}
	return realWorkerPaths(t)
}

func openPlannerEngine(t *testing.T, gates archive.StageGates) *Engine {
	t.Helper()
	bin, moduleDir := plannerRuntime(t)
	e, err := OpenEngine(shortCtx(t), EngineOptions{WorkerPath: bin, ModuleDir: moduleDir, Gates: gates})
	if err != nil {
		t.Fatalf("OpenEngine: %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

type plannerTarEntry struct {
	name string
	dir  bool
	data string
	link string
}

func writePlannerTar(t *testing.T, path string, entries []plannerTarEntry) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := tar.NewWriter(f)
	for _, entry := range entries {
		hdr := &tar.Header{Name: entry.name, Mode: 0o644, Size: int64(len(entry.data))}
		switch {
		case entry.dir:
			hdr.Typeflag = tar.TypeDir
			hdr.Mode = 0o755
			hdr.Size = 0
		case entry.link != "":
			hdr.Typeflag = tar.TypeSymlink
			hdr.Linkname = entry.link
			hdr.Size = 0
		default:
			hdr.Typeflag = tar.TypeReg
		}
		if err := w.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %q: %v", entry.name, err)
		}
		if hdr.Typeflag == tar.TypeReg && len(entry.data) > 0 {
			if _, err := w.Write([]byte(entry.data)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func writePlannerZip(t *testing.T, path string, entries []plannerTarEntry) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	for _, entry := range entries {
		name := entry.name
		if entry.dir && !strings.HasSuffix(name, "/") {
			name += "/"
		}
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		if entry.link != "" {
			hdr.SetMode(os.ModeSymlink | 0o777)
		}
		writer, werr := w.CreateHeader(hdr)
		if werr != nil {
			t.Fatalf("zip header %q: %v", entry.name, werr)
		}
		data := entry.data
		if entry.link != "" {
			data = entry.link
		}
		if len(data) > 0 {
			if _, err := writer.Write([]byte(data)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func plannerArchive(t *testing.T, archiveDir, cwd, name string, switches []string, sources ...string) string {
	t.Helper()
	archivePath := filepath.Join(archiveDir, name)
	args := append([]string{"a", "-bso0"}, switches...)
	args = append(args, archivePath)
	args = append(args, sources...)
	runOracle(t, cwd, args...)
	return archivePath
}

type plannerFixtures struct {
	root, src, archives string
	single7z            string
	onedir7z            string
	multi7z             string
	singleZip           string
	multiZip            string
	enc7z               string
	encZip              string
	emptyZip            string
	emptyTar            string
	leadingTar          string
	singleLeadingTar    string
	onedirLeadingTar    string
	helloSize           int
}

func newPlannerFixtures(t *testing.T) *plannerFixtures {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, "src")
	archives := filepath.Join(root, "archives")
	for _, dir := range []string{filepath.Join(src, "in", "sub"), filepath.Join(src, "other"), archives} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	hello := "hello mygozip"
	files := map[string]string{
		filepath.Join(src, "hello.txt"):               hello,
		filepath.Join(src, "in", "sub", "nested.txt"): "nested-content",
		filepath.Join(src, "in", "中文.txt"):            "中文内容",
		filepath.Join(src, "in", "empty.txt"):         "",
		filepath.Join(src, "other", "other.txt"):      "other-content",
	}
	for path, data := range files {
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fx := &plannerFixtures{root: root, src: src, archives: archives, helloSize: len(hello)}
	fx.single7z = plannerArchive(t, archives, src, "single.7z", []string{"-m0=LZMA2", "-mx=7"}, "hello.txt")
	fx.onedir7z = plannerArchive(t, archives, src, "onedir.7z", []string{"-m0=LZMA2", "-mx=7"}, "in")
	fx.multi7z = plannerArchive(t, archives, src, "multi.7z", []string{"-m0=LZMA2", "-mx=7"}, "in", "hello.txt")
	fx.singleZip = plannerArchive(t, archives, src, "single.zip", []string{"-tzip", "-mx=5"}, "hello.txt")
	fx.multiZip = plannerArchive(t, archives, src, "multi.zip", []string{"-tzip", "-mx=5"}, "in", "hello.txt")
	fx.enc7z = plannerArchive(t, archives, src, "enc.7z", []string{"-m0=LZMA2", "-mx=7", "-p" + plannerEncryptedPassword, "-mhe=on"}, "hello.txt")
	fx.encZip = plannerArchive(t, archives, src, "enc.zip", []string{"-tzip", "-mem=AES256", "-mx=5", "-p" + plannerEncryptedPassword}, "hello.txt")
	fx.emptyZip = filepath.Join(archives, "empty.zip")
	writePlannerZip(t, fx.emptyZip, nil)
	fx.emptyTar = filepath.Join(archives, "empty.tar")
	writePlannerTar(t, fx.emptyTar, nil)
	fx.leadingTar = filepath.Join(archives, "leading.tar")
	writePlannerTar(t, fx.leadingTar, []plannerTarEntry{
		{name: "./hello.txt", data: "leading-hello"},
		{name: "./in/sub/nested.txt", data: "leading-nested"},
	})
	fx.singleLeadingTar = filepath.Join(archives, "single-leading.tar")
	writePlannerTar(t, fx.singleLeadingTar, []plannerTarEntry{{name: "./hello.txt", data: "single-leading"}})
	fx.onedirLeadingTar = filepath.Join(archives, "onedir-leading.tar")
	writePlannerTar(t, fx.onedirLeadingTar, []plannerTarEntry{
		{name: "./", dir: true},
		{name: "./in", dir: true},
		{name: "./in/sub", dir: true},
		{name: "./in/sub/nested.txt", data: "nested-leading"},
	})
	return fx
}

func plannerRef(t *testing.T, path string) archive.ArchiveRef {
	t.Helper()
	ref, err := archive.NewArchiveRef(path)
	if err != nil {
		t.Fatalf("NewArchiveRef(%s): %v", path, err)
	}
	return ref
}

func plannerMax(t *testing.T) archive.LevelSelection {
	t.Helper()
	level, err := archive.ExplicitLevel(archive.LevelMaximum)
	if err != nil {
		t.Fatal(err)
	}
	return level
}

func plannerLevel(t *testing.T, value archive.CompressionLevel) archive.LevelSelection {
	t.Helper()
	level, err := archive.ExplicitLevel(value)
	if err != nil {
		t.Fatal(err)
	}
	return level
}

func plannerPlanJSON(t *testing.T, plan archive.OperationPlan) string {
	t.Helper()
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("marshal plan: %v", err)
	}
	return string(raw)
}

func TestEngineCapabilitiesRealCore(t *testing.T) {
	e := openPlannerEngine(t, nil)
	ctx := shortCtx(t)
	caps, err := e.Capabilities(ctx)
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	caps2, err := e.Capabilities(ctx)
	if err != nil {
		t.Fatalf("Capabilities again: %v", err)
	}
	if !reflect.DeepEqual(caps, caps2) {
		t.Fatalf("Capabilities are not stable across calls")
	}
	if caps.Build.UpstreamTag != "7.0.1935.0" || caps.Build.UpstreamCommit != "b41904d1c7d5ea8401af91b107f8f6c9411d3df5" || caps.Build.Protocol != ProtocolVersion {
		t.Fatalf("build = %+v", caps.Build)
	}
	if !strings.HasPrefix(caps.Build.Patch, "sha256:") || !strings.HasPrefix(caps.SnapshotID, "snapshot:sha256:") {
		t.Fatalf("patch/snapshot id = %q / %q", caps.Build.Patch, caps.SnapshotID)
	}
	for _, fc := range caps.Formats {
		if fc.Write || fc.WriteLevels != 0 || len(fc.WriteCodecs) > 0 || len(fc.WriteEncryption) > 0 {
			t.Fatalf("published capabilities advertise write for %s: %+v", fc.Format, fc)
		}
	}
	for _, format := range []archive.Format{archive.Format7z, archive.FormatZip, archive.FormatTar, archive.FormatZstd} {
		fc, ok := caps.Format(format)
		if !ok || !fc.Read {
			t.Fatalf("readable format %s missing: %+v ok=%v", format, fc, ok)
		}
	}
	// Native extension formats appear only when the actual runtime manifest
	// supplies their raw handler. Core-only builds lack them; builds with the
	// optional ZS/Codecs modules expose them.
	runtimeFormat := func(format archive.Format) bool {
		for _, rf := range e.manifest.Capabilities.Formats {
			if !rf.CanExtract || rf.IsHashHandler {
				continue
			}
			if f, ok := archive.FormatForRuntimeName(rf.Name); ok && f == format {
				return true
			}
		}
		return false
	}
	for _, format := range []archive.Format{archive.FormatBrotli, archive.FormatLZ4, archive.FormatLZ5, archive.FormatLizard} {
		fc, ok := caps.Format(format)
		if runtimeFormat(format) {
			if !ok || !fc.Read {
				t.Fatalf("compiled native format %s missing from capabilities: %+v ok=%v", format, fc, ok)
			}
		} else if ok {
			t.Fatalf("uncompiled native format %s appeared in capabilities", format)
		}
	}
	// The projection comes from the actual Hello runtime snapshot, not a
	// hard-coded table: recomputing from the verified manifest matches.
	expected, err := projectCapabilities(e.manifest, e.build, e.snapshot, engineGates(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(caps, expected) {
		t.Fatalf("capabilities differ from live runtime projection")
	}
	if len(caps.Formats) == 0 {
		t.Fatalf("capability projection is empty")
	}
	// The returned snapshot is a copy; mutating it cannot change the engine.
	idx := -1
	for i := range caps.Formats {
		if caps.Formats[i].Format == archive.Format7z {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.Fatalf("7z missing")
	}
	caps.Formats[idx].Read = false
	caps.Formats[idx].Write = true
	again, err := e.Capabilities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if fc, _ := again.Format(archive.Format7z); !fc.Read || fc.Write {
		t.Fatalf("Capabilities returned internal slice: %+v", fc)
	}
	// A second engine on the same runtime derives the same deterministic
	// snapshot and build identity.
	e2 := openPlannerEngine(t, nil)
	caps3, err := e2.Capabilities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if caps3.SnapshotID != caps.SnapshotID || caps3.Build != caps.Build {
		t.Fatalf("second engine identity differs: %q vs %q", caps3.SnapshotID, caps.SnapshotID)
	}
}

func TestEngineGatesFailClosedAndWriteCapabilityHardcap(t *testing.T) {
	fx := newPlannerFixtures(t)
	ref := plannerRef(t, fx.single7z)
	ctx := shortCtx(t)
	zero := openPlannerEngine(t, archive.StageGates{})
	caps, err := zero.Capabilities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(caps.Formats) != 0 {
		t.Fatalf("zero gates advertised %d formats", len(caps.Formats))
	}
	if _, err := zero.Inspect(ctx, ref, archive.InspectOptions{}); err == nil {
		t.Fatalf("zero-gate Inspect succeeded")
	} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
		t.Fatalf("zero-gate Inspect code = %s, want Unsupported", code)
	}
	if _, err := zero.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &ref}); err == nil {
		t.Fatalf("zero-gate Test plan succeeded")
	} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
		t.Fatalf("zero-gate Test plan code = %s, want Unsupported", code)
	}

	// Nil gates are the verified read-only checkpoint: no write is advertised
	// and Create Run stays Unsupported with zero writes even though planning
	// resolves the real runtime.
	readOnly := openPlannerEngine(t, nil)
	caps, err = readOnly.Capabilities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, fc := range caps.Formats {
		if fc.Write || fc.WriteLevels != 0 || len(fc.WriteCodecs) > 0 || len(fc.WriteEncryption) > 0 {
			t.Fatalf("nil gates advertised write for %s: %+v", fc.Format, fc)
		}
	}
	inDir := filepath.Join(fx.src, "in")
	out := filepath.Join(fx.root, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	plan, err := readOnly.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.Format7z, Level: plannerMax(t)})
	if err != nil {
		t.Fatalf("Create plan under nil gates: %v", err)
	}
	if _, err := readOnly.Run(ctx, plan, archive.RunOptions{}); err == nil {
		t.Fatalf("Create Run succeeded without a verified write gate")
	} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
		t.Fatalf("Create Run code = %s, want Unsupported", code)
	}
	if entries, _ := os.ReadDir(out); len(entries) != 0 {
		t.Fatalf("Run wrote files without a verified write gate: %v", entries)
	}

	// Explicit write gates are honored only when this platform actually
	// implements the staged write bridge. Every catalog-writable format whose
	// handler reports CanUpdate and whose encoder is compiled into the runtime
	// becomes writable; read-only formats never gain write fields.
	writeGates := archive.StageGates{
		archive.GateRead: true, archive.GateCreate: true, archive.GateNativeExtension: true, archive.GateExtractSafe: true,
	}
	e := openPlannerEngine(t, writeGates)
	caps, err = e.Capabilities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cat := archive.DefaultCatalog()
	runtimeCanUpdate := map[archive.Format]bool{}
	for _, rf := range e.manifest.Capabilities.Formats {
		f, ok := archive.FormatForRuntimeName(rf.Name)
		if ok {
			runtimeCanUpdate[f] = rf.CanUpdate
		}
	}
	writable := map[archive.Format]bool{}
	for _, fc := range caps.Formats {
		profile, hasProfile := cat.FormatProfile(fc.Format)
		if !stagedWriteSupported() {
			if fc.Write || fc.WriteLevels != 0 || len(fc.WriteCodecs) > 0 || len(fc.WriteEncryption) > 0 {
				t.Fatalf("unsupported platform advertised write for %s: %+v", fc.Format, fc)
			}
			continue
		}
		wantWrite := hasProfile && profile.Writable && runtimeCanUpdate[fc.Format] && writeGates.Verified(profile.WriteGate)
		if fc.Write != wantWrite {
			t.Fatalf("write capability for %s = %v, want %v (profile=%v canUpdate=%v): %+v", fc.Format, fc.Write, wantWrite, hasProfile, runtimeCanUpdate[fc.Format], fc)
		}
		if !wantWrite {
			continue
		}
		writable[fc.Format] = true
		if fc.WriteLevels == 0 {
			t.Fatalf("verified write format %s advertises no levels: %+v", fc.Format, fc)
		}
		if len(profile.Methods) > 0 && len(fc.WriteCodecs) == 0 {
			t.Fatalf("verified write format %s advertises no method: %+v", fc.Format, fc)
		}
		if len(profile.Encryption) > 0 && len(fc.WriteEncryption) == 0 {
			t.Fatalf("verified write format %s advertises no encryption: %+v", fc.Format, fc)
		}
	}
	if stagedWriteSupported() {
		for _, required := range []archive.Format{archive.Format7z, archive.FormatZip, archive.FormatGZip, archive.FormatBZip2, archive.FormatXZ, archive.FormatTar, archive.FormatWim} {
			if runtimeCanUpdate[required] && !writable[required] {
				t.Fatalf("verified write gate did not advertise writable %s", required)
			}
		}
		if runtimeCanUpdate[archive.FormatZstd] && !writable[archive.FormatZstd] {
			t.Fatalf("verified native extension gate did not advertise writable zstd")
		}
	}
	if writable[archive.FormatRar] || writable[archive.FormatRar5] {
		t.Fatalf("read-only RAR formats advertised write: %+v", writable)
	}
	out2 := filepath.Join(t.TempDir(), "out")
	if err := os.MkdirAll(out2, 0o755); err != nil {
		t.Fatal(err)
	}
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out2, Format: archive.Format7z, Level: plannerMax(t)})
	if err != nil {
		t.Fatalf("Create plan under write gates: %v", err)
	}
	if !stagedWriteSupported() {
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("Create Run succeeded on a platform without staged writes")
		} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("Create Run code = %s, want Unsupported", code)
		}
		if entries, _ := os.ReadDir(out2); len(entries) != 0 {
			t.Fatalf("unsupported platform wrote files: %v", entries)
		}
		return
	}
	res, err := e.Run(ctx, plan, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Create Run under verified write gates: %v", err)
	}
	final := filepath.Join(out2, "in.7z")
	if res.Status != archive.RunCompleted || len(res.Artifacts) != 1 || res.Artifacts[0] != final || res.Files != 3 || res.Directories != 2 || res.Bytes <= 0 {
		t.Fatalf("Create Run result = %+v", res)
	}
	if _, err := os.Stat(final); err != nil {
		t.Fatalf("Create Run did not publish %s: %v", final, err)
	}
	if entries, _ := os.ReadDir(out2); len(entries) != 1 || entries[0].Name() != "in.7z" {
		t.Fatalf("Create Run left unexpected target entries: %v", entries)
	}
}

func TestEngineInspectAndTestRealCore(t *testing.T) {
	e := openPlannerEngine(t, nil)
	fx := newPlannerFixtures(t)
	ctx := shortCtx(t)
	ref := plannerRef(t, fx.single7z)
	listing, err := e.Inspect(ctx, ref, archive.InspectOptions{})
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if listing.Format != archive.Format7z || len(listing.Entries) != 1 {
		t.Fatalf("single listing = %+v", listing)
	}
	entry := listing.Entries[0]
	if entry.Path != "hello.txt" || entry.Directory || entry.Size != int64(fx.helloSize) || entry.Method != archive.CodecLZMA2 {
		t.Fatalf("single entry = %+v", entry)
	}
	// A non-empty legacy hint is explicitly unavailable; no value is cast into
	// a fake format.
	for _, hint := range []archive.Format{archive.FormatZip, archive.Format("#"), archive.Format("*")} {
		if _, err := e.Inspect(ctx, ref, archive.InspectOptions{FormatHint: hint}); err == nil {
			t.Fatalf("format hint %q accepted", hint)
		} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("format hint %q code = %s, want Unsupported", hint, code)
		}
	}
	// Directory listing maps to the domain entries including dirs and Unicode.
	onedir := plannerRef(t, fx.onedir7z)
	listing, err = e.Inspect(ctx, onedir, archive.InspectOptions{})
	if err != nil {
		t.Fatalf("Inspect onedir: %v", err)
	}
	if listing.Format != archive.Format7z || len(listing.Entries) != 5 {
		t.Fatalf("onedir listing = %d entries, %+v", len(listing.Entries), listing.Format)
	}
	foundDir, foundUnicode := false, false
	for _, entry := range listing.Entries {
		if entry.Path == "in" && entry.Directory {
			foundDir = true
		}
		if entry.Path == "in/中文.txt" && !entry.Directory && entry.Size == int64(len("中文内容")) {
			foundUnicode = true
		}
	}
	if !foundDir || !foundUnicode {
		t.Fatalf("onedir entries = %+v", listing.Entries)
	}
	// tar entries keep the raw worker paths in Inspect; the path guard strips
	// harmless leading "./" only in Plan.
	tarRef := plannerRef(t, fx.leadingTar)
	listing, err = e.Inspect(ctx, tarRef, archive.InspectOptions{})
	if err != nil {
		t.Fatalf("Inspect tar: %v", err)
	}
	if listing.Format != archive.FormatTar || len(listing.Entries) != 2 {
		t.Fatalf("tar listing = %+v", listing)
	}
	if listing.Entries[0].Path != "./hello.txt" || listing.Entries[1].Path != "./in/sub/nested.txt" {
		t.Fatalf("tar raw paths = %+v", listing.Entries)
	}

	// Test Plan + Run on the real multi-top archive with events.
	multi := plannerRef(t, fx.multi7z)
	plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &multi})
	if err != nil {
		t.Fatalf("Plan(Test): %v", err)
	}
	if plan.Operation != archive.OperationTest || plan.Format != archive.Format7z || plan.Target != (archive.Target{}) || plan.Parameters != nil || plan.Overwrite != archive.OverwriteAsk {
		t.Fatalf("test plan = %+v", plan)
	}
	if plan.Source.Archive == nil || plan.Source.Archive.Path != fx.multi7z || !strings.HasPrefix(plan.Source.Fingerprint, "fp1:sha256:") {
		t.Fatalf("test plan source = %+v", plan.Source)
	}
	var events []archive.Event
	res, err := e.Run(ctx, plan, archive.RunOptions{OnEvent: func(event archive.Event) { events = append(events, event) }})
	if err != nil {
		t.Fatalf("Run(Test): %v", err)
	}
	if res.Status != archive.RunCompleted || res.Files != 4 || res.Directories != 2 || len(res.Failures) != 0 || len(res.Warnings) != 0 {
		t.Fatalf("test result = %+v", res)
	}
	if err := res.Validate(); err != nil {
		t.Fatalf("result validation: %v", err)
	}
	progress := 0
	for _, event := range events {
		if err := event.Validate(); err != nil {
			t.Fatalf("invalid event %+v: %v", event, err)
		}
		if event.Kind == archive.EventProgress {
			progress++
		}
	}
	if progress == 0 {
		t.Fatalf("test Run emitted no progress events: %+v", events)
	}
	// No files were written by Test and the plan JSON contains no credential.
	if planJSON := plannerPlanJSON(t, plan); strings.Contains(planJSON, "\"password\"") || strings.Contains(planJSON, "credential") {
		t.Fatalf("plan JSON mentions password: %s", planJSON)
	}
}

func TestEngineExtractPlanSmartLayouts(t *testing.T) {
	e := openPlannerEngine(t, nil)
	fx := newPlannerFixtures(t)
	ctx := shortCtx(t)

	// Single ordinary file: direct in target root, no archive-named layer.
	single := plannerRef(t, fx.single7z)
	target1 := t.TempDir()
	plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &single, TargetDir: target1, Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatalf("Plan single smart: %v", err)
	}
	if plan.Operation != archive.OperationExtract || plan.Format != archive.Format7z || plan.Target.Root != target1 || plan.Target.Name != "" || plan.Overwrite != archive.OverwriteAsk || plan.Parameters != nil {
		t.Fatalf("single smart plan = %+v", plan)
	}
	if len(plan.Warnings) != 0 {
		t.Fatalf("single smart warnings = %+v", plan.Warnings)
	}
	st := e.planState(plan.PlanID)
	if st == nil || st.listing == nil || len(st.guard.entries) != 1 || st.guard.singleDir || len(st.guard.topLevels) != 1 || st.guard.topLevels[0] != "hello.txt" {
		t.Fatalf("single smart state = %+v", st)
	}
	if st.guard.entries[0].Path.String() != "hello.txt" || st.guard.entries[0].Kind != safefs.OutputFile {
		t.Fatalf("single smart entry = %+v", st.guard.entries[0])
	}
	if entries, _ := os.ReadDir(target1); len(entries) != 0 {
		t.Fatalf("Plan wrote target entries: %v", entries)
	}
	if len(st.fp.Entries) != 2 || st.fp.Entries[0].Kind != "archive" || st.fp.Entries[0].Path != fx.single7z || st.fp.Entries[0].Header == "" || st.fp.Entries[1].Kind != "target-root" || st.fp.Entries[1].Path != target1 || st.fp.Entries[1].ID == "absent" {
		t.Fatalf("extract fingerprint entries = %+v", st.fp.Entries)
	}
	// Empty TargetDir defaults to the archive's parent directory (product default).
	planDefault, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &single, Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatalf("Plan default target: %v", err)
	}
	if planDefault.Target.Root != filepath.Dir(fx.single7z) {
		t.Fatalf("default target = %q, want archive parent %q", planDefault.Target.Root, filepath.Dir(fx.single7z))
	}

	// Single root directory: keep the directory, no archive-name wrapper.
	onedir := plannerRef(t, fx.onedir7z)
	target2 := t.TempDir()
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &onedir, TargetDir: target2, Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatalf("Plan onedir smart: %v", err)
	}
	if plan.Target.Name != "" {
		t.Fatalf("onedir smart container = %q, want empty", plan.Target.Name)
	}
	st = e.planState(plan.PlanID)
	if !st.guard.singleDir || st.guard.singleName != "in" || len(st.guard.entries) != 5 {
		t.Fatalf("onedir smart state = %+v", st.guard)
	}

	// Multi top-level: create an archive-named container directory.
	multi := plannerRef(t, fx.multi7z)
	target3 := t.TempDir()
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &multi, TargetDir: target3, Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatalf("Plan multi smart: %v", err)
	}
	if plan.Target.Name != "multi" {
		t.Fatalf("multi smart container = %q, want multi", plan.Target.Name)
	}
	st = e.planState(plan.PlanID)
	if st.guard.singleDir || len(st.guard.topLevels) != 2 || st.guard.topLevels[0] != "in" || st.guard.topLevels[1] != "hello.txt" {
		t.Fatalf("multi smart state = %+v", st.guard)
	}
	// OutputName overrides the container name for multi-top smart.
	target4 := t.TempDir()
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &multi, TargetDir: target4, Layout: archive.ExtractSmart, OutputName: "custom-container"})
	if err != nil {
		t.Fatalf("Plan multi smart with OutputName: %v", err)
	}
	if plan.Target.Name != "custom-container" {
		t.Fatalf("custom container = %q", plan.Target.Name)
	}
	// A container name is not used for single-top smart/here layouts.
	for _, name := range []string{"custom", "../escape"} {
		if _, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &single, TargetDir: t.TempDir(), Layout: archive.ExtractSmart, OutputName: name}); err == nil {
			t.Fatalf("single smart accepted OutputName %q", name)
		}
	}
	for _, bad := range []string{"../escape", "a/b", "CON", "a.", "a:b"} {
		if _, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &multi, TargetDir: t.TempDir(), Layout: archive.ExtractSmart, OutputName: bad}); err == nil {
			t.Fatalf("multi smart accepted unsafe OutputName %q", bad)
		}
	}

	// Empty archive: no container, no writes, emptyArchive warning only.
	emptyRef := plannerRef(t, fx.emptyZip)
	target5 := t.TempDir()
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &emptyRef, TargetDir: target5, Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatalf("Plan empty smart: %v", err)
	}
	if plan.Target.Name != "" || len(plan.Warnings) != 1 || plan.Warnings[0].Code != warnEmptyArchive {
		t.Fatalf("empty smart plan = %+v", plan)
	}
	if entries, _ := os.ReadDir(target5); len(entries) != 0 {
		t.Fatalf("empty Plan created target entries: %v", entries)
	}
	// Empty tar behaves the same.
	emptyTar := plannerRef(t, fx.emptyTar)
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &emptyTar, TargetDir: t.TempDir(), Layout: archive.ExtractSmart})
	if err != nil || len(plan.Warnings) != 1 || plan.Warnings[0].Code != warnEmptyArchive {
		t.Fatalf("empty tar plan = %+v err=%v", plan, err)
	}

	// tar leading "./" is a harmless prefix: multi smart container is derived
	// from the tar name and approved entries are normalized.
	leading := plannerRef(t, fx.leadingTar)
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &leading, TargetDir: t.TempDir(), Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatalf("Plan leading tar smart: %v", err)
	}
	if plan.Format != archive.FormatTar || plan.Target.Name != "leading" {
		t.Fatalf("leading tar plan = %+v", plan)
	}
	st = e.planState(plan.PlanID)
	if len(st.guard.entries) != 2 || st.guard.entries[0].Path.String() != "hello.txt" || st.guard.entries[1].Path.String() != "in/sub/nested.txt" {
		t.Fatalf("leading tar approved = %+v", st.guard.entries)
	}
	// tar "./" root marker + single "./in" directory keeps the directory.
	onedirLeading := plannerRef(t, fx.onedirLeadingTar)
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &onedirLeading, TargetDir: t.TempDir(), Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatalf("Plan onedir leading tar: %v", err)
	}
	if plan.Target.Name != "" {
		t.Fatalf("onedir leading container = %q", plan.Target.Name)
	}
	st = e.planState(plan.PlanID)
	if !st.guard.singleDir || st.guard.singleName != "in" || len(st.guard.entries) != 3 {
		t.Fatalf("onedir leading approved = %+v", st.guard)
	}
	// single "./hello.txt" tar is a single ordinary file.
	singleLeading := plannerRef(t, fx.singleLeadingTar)
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &singleLeading, TargetDir: t.TempDir(), Layout: archive.ExtractSmart})
	if err != nil || plan.Target.Name != "" {
		t.Fatalf("single leading tar plan = %+v err=%v", plan, err)
	}

	// Extract Here: entries land directly in the target root.
	hereTarget := t.TempDir()
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &multi, TargetDir: hereTarget, Layout: archive.ExtractHere})
	if err != nil {
		t.Fatalf("Plan here: %v", err)
	}
	if plan.Target.Name != "" {
		t.Fatalf("here container = %q", plan.Target.Name)
	}
	st = e.planState(plan.PlanID)
	if len(st.guard.entries) != 6 {
		t.Fatalf("here entries = %d", len(st.guard.entries))
	}

	// Extract To: fixed container named after the archive; a single root
	// directory is stripped (-spe) so it is not duplicated inside the container.
	toTarget := t.TempDir()
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &onedir, TargetDir: toTarget, Layout: archive.ExtractTo})
	if err != nil {
		t.Fatalf("Plan to: %v", err)
	}
	if plan.Target.Name != "onedir" {
		t.Fatalf("to container = %q", plan.Target.Name)
	}
	st = e.planState(plan.PlanID)
	for _, entry := range st.guard.entries {
		if p := entry.Path.String(); p == "in" || strings.HasPrefix(p, "in/") {
			t.Fatalf("to layout kept duplicated root folder: %q", p)
		}
	}
	foundNested := false
	for _, entry := range st.guard.entries {
		if entry.Path.String() == "sub/nested.txt" {
			foundNested = true
		}
	}
	if !foundNested || len(st.guard.entries) != 4 {
		t.Fatalf("to approved entries = %+v", st.guard.entries)
	}
	// To with multi top-level keeps entries under the container (no strip).
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &multi, TargetDir: t.TempDir(), Layout: archive.ExtractTo})
	if err != nil || plan.Target.Name != "multi" {
		t.Fatalf("to multi plan = %+v err=%v", plan, err)
	}
	if st = e.planState(plan.PlanID); len(st.guard.entries) != 6 {
		t.Fatalf("to multi entries = %d", len(st.guard.entries))
	}
	// To single file: the file goes inside the named container.
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &single, TargetDir: t.TempDir(), Layout: archive.ExtractTo})
	if err != nil || plan.Target.Name != "single" {
		t.Fatalf("to single plan = %+v err=%v", plan, err)
	}

	// Run stays Unsupported and zero-write for extract plans.
	runTarget := t.TempDir()
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &multi, TargetDir: runTarget, Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.Run(ctx, plan, archive.RunOptions{})
	if err == nil {
		t.Fatalf("extract Run succeeded without a safe bridge")
	}
	if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
		t.Fatalf("extract Run code = %s, want Unsupported", code)
	}
	if !strings.Contains(err.Error(), "stageDeferred") || !strings.Contains(err.Error(), "no files were written") {
		t.Fatalf("extract Run message = %q", err.Error())
	}
	if res.Artifacts != nil || res.Files != 0 || res.Directories != 0 {
		t.Fatalf("extract Run returned fabricated result: %+v", res)
	}
	if entries, _ := os.ReadDir(runTarget); len(entries) != 0 {
		t.Fatalf("extract Run wrote files: %v", entries)
	}
}

func plannerHasWarning(warnings []archive.Warning, code string) bool {
	for _, warning := range warnings {
		if warning.Code == code {
			return true
		}
	}
	return false
}

func TestEngineExtractPlanTargetExistsAsk(t *testing.T) {
	e := openPlannerEngine(t, nil)
	fx := newPlannerFixtures(t)
	ctx := shortCtx(t)
	single := plannerRef(t, fx.single7z)
	multi := plannerRef(t, fx.multi7z)
	onedir := plannerRef(t, fx.onedir7z)

	// Existing single-file target: default Ask warning, nothing overwritten.
	target := t.TempDir()
	existingFile := filepath.Join(target, "hello.txt")
	if err := os.WriteFile(existingFile, []byte("keep-me"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &single, TargetDir: target, Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatalf("Plan single with existing target: %v", err)
	}
	if plan.Overwrite != archive.OverwriteAsk {
		t.Fatalf("default overwrite = %q, want ask", plan.Overwrite)
	}
	if !plannerHasWarning(plan.Warnings, warnTargetExists) || len(plan.Warnings) != 1 {
		t.Fatalf("warnings = %+v, want one targetExists", plan.Warnings)
	}
	if data, err := os.ReadFile(existingFile); err != nil || string(data) != "keep-me" {
		t.Fatalf("existing target changed by Plan: %q err=%v", data, err)
	}

	// Existing smart container for multi top-level.
	target2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(target2, "multi"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target2, "multi", "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &multi, TargetDir: target2, Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatalf("Plan multi with existing container: %v", err)
	}
	if plan.Target.Name != "multi" || !plannerHasWarning(plan.Warnings, warnTargetExists) || plan.Overwrite != archive.OverwriteAsk {
		t.Fatalf("multi target plan = %+v", plan)
	}
	if data, _ := os.ReadFile(filepath.Join(target2, "multi", "keep.txt")); string(data) != "keep" {
		t.Fatalf("existing container contents changed: %q", data)
	}

	// Existing Extract-To container (even a file at the container path).
	target3 := t.TempDir()
	if err := os.WriteFile(filepath.Join(target3, "onedir"), []byte("occupying-file"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &onedir, TargetDir: target3, Layout: archive.ExtractTo})
	if err != nil {
		t.Fatalf("Plan to with existing container: %v", err)
	}
	if plan.Target.Name != "onedir" || !plannerHasWarning(plan.Warnings, warnTargetExists) {
		t.Fatalf("to target plan = %+v", plan)
	}

	// No conflict on an empty target.
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &single, TargetDir: t.TempDir(), Layout: archive.ExtractSmart})
	if err != nil || plannerHasWarning(plan.Warnings, warnTargetExists) {
		t.Fatalf("empty target warnings = %+v err=%v", plan.Warnings, err)
	}

	// An explicit replace policy still warns about the existing name and stays
	// zero-write while no bridge exists; the file is never touched.
	plan, err = e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &single, TargetDir: target, Layout: archive.ExtractSmart, Overwrite: archive.OverwriteReplace})
	if err != nil {
		t.Fatalf("Plan explicit replace: %v", err)
	}
	if plan.Overwrite != archive.OverwriteReplace || !plannerHasWarning(plan.Warnings, warnTargetExists) {
		t.Fatalf("explicit replace plan = %+v", plan)
	}
	if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
		t.Fatalf("explicit replace Run succeeded without a write bridge")
	}
	if data, _ := os.ReadFile(existingFile); string(data) != "keep-me" {
		t.Fatalf("explicit replace Run changed the existing target: %q", data)
	}
}

func TestEngineExtractPlanRejectsUnsafeAndCollidingArchives(t *testing.T) {
	e := openPlannerEngine(t, nil)
	ctx := shortCtx(t)
	dir := t.TempDir()
	combining := string(rune(0x301))
	nul := string(rune(0))
	cases := []struct {
		name    string
		ext     string
		entries []plannerTarEntry
		code    ErrorCode
	}{
		{"parent traversal", ".tar", []plannerTarEntry{{name: "../evil.txt", data: "x"}, {name: "safe.txt", data: "y"}}, CodeUnsafePath},
		{"absolute", ".tar", []plannerTarEntry{{name: "/abs/evil.txt", data: "x"}}, CodeUnsafePath},
		{"drive", ".tar", []plannerTarEntry{{name: "C:/evil.txt", data: "x"}}, CodeUnsafePath},
		{"reserved", ".tar", []plannerTarEntry{{name: "CON", data: "x"}}, CodeUnsafePath},
		{"interior dotdot", ".tar", []plannerTarEntry{{name: "a/../b.txt", data: "x"}}, CodeUnsafePath},
		// NanaZip refuses to open a zip carrying a NUL name (NotAnArchive); the
		// path guard separately proves a NUL entry would be UnsafePath.
		{"nul path", ".zip", []plannerTarEntry{{name: "a" + nul + "b.txt", data: "x"}}, CodeNotAnArchive},
		{"case collision", ".zip", []plannerTarEntry{{name: "A.txt", data: "a"}, {name: "a.txt", data: "b"}}, CodePathConflict},
		{"unicode normalization collision", ".zip", []plannerTarEntry{{name: "é.txt", data: "a"}, {name: "e" + combining + ".txt", data: "b"}}, CodePathConflict},
		{"parent child conflict", ".tar", []plannerTarEntry{{name: "a", data: "x"}, {name: "a/b.txt", data: "y"}}, CodePathConflict},
		{"duplicate path", ".tar", []plannerTarEntry{{name: "dup.txt", data: "x"}, {name: "dup.txt", data: "y"}}, CodePathConflict},
		{"symlink escape", ".tar", []plannerTarEntry{{name: "link", link: "../outside"}}, CodeUnsafeLink},
		{"absolute symlink", ".tar", []plannerTarEntry{{name: "link", link: "/etc/passwd"}}, CodeUnsafeLink},
	}
	for _, tc := range cases {
		archivePath := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "-")+tc.ext)
		if tc.ext == ".tar" {
			writePlannerTar(t, archivePath, tc.entries)
		} else {
			writePlannerZip(t, archivePath, tc.entries)
		}
		ref := plannerRef(t, archivePath)
		parent := t.TempDir()
		target := filepath.Join(parent, "target")
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
		if err == nil {
			t.Fatalf("%s: unsafe archive planned", tc.name)
		}
		if code, _ := ErrorCodeOf(err); code != tc.code {
			t.Fatalf("%s: code = %s, want %s (%v)", tc.name, code, tc.code, err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("%s: Plan wrote target entries: %v", tc.name, entries)
		}
		if _, statErr := os.Lstat(filepath.Join(parent, "evil.txt")); statErr == nil {
			t.Fatalf("%s: escaped file exists outside target", tc.name)
		}
	}
}

func plannerFindParam(t *testing.T, params []archive.ParameterValue, key string) archive.ParameterValue {
	t.Helper()
	for _, param := range params {
		if param.Key == key {
			return param
		}
	}
	t.Fatalf("parameter %q missing from %+v", key, params)
	return archive.ParameterValue{}
}

func TestEngineCreatePlanAndUnsupportedRun(t *testing.T) {
	e := openPlannerEngine(t, nil)
	ctx := shortCtx(t)
	root := t.TempDir()
	inDir := filepath.Join(root, "in")
	if err := os.MkdirAll(filepath.Join(inDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inDir, "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inDir, "sub", "b.txt"), []byte("beta"), 0o644); err != nil {
		t.Fatal(err)
	}
	loose := filepath.Join(root, "loose.txt")
	if err := os.WriteFile(loose, []byte("loose"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(root, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	max := plannerMax(t)

	// 7z Maximum: x=7 plus Auto memuse=80%; no fixed parameter pack.
	plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.Format7z, Level: max})
	if err != nil {
		t.Fatalf("Plan create 7z max: %v", err)
	}
	if plan.Operation != archive.OperationCreate || plan.Format != archive.Format7z || plan.Target.Root != out || plan.Target.Name != "in.7z" || plan.Overwrite != archive.OverwriteAsk {
		t.Fatalf("create plan = %+v", plan)
	}
	if plan.Source.Archive != nil || len(plan.Source.Inputs) != 1 || plan.Source.Inputs[0] != inDir || !strings.HasPrefix(plan.Source.Fingerprint, "fp1:sha256:") {
		t.Fatalf("create source = %+v", plan.Source)
	}
	if plan.Parameters == nil || plan.Parameters.Codec != "" || plan.Parameters.Level != max || plan.Parameters.Encryption.Mode != archive.EncryptionNone {
		t.Fatalf("create parameters = %+v", plan.Parameters)
	}
	memuse := plannerFindParam(t, plan.Parameters.Parameters, "memuse")
	if memuse.State != archive.AutoSendDefault || memuse.Value != "80%" {
		t.Fatalf("memuse = %+v", memuse)
	}
	props, omitted := resolvedProperties(t, plan)
	if !reflect.DeepEqual(props, map[string]string{"x": "7", "memuse": "80%"}) {
		t.Fatalf("7z max props = %v", props)
	}
	if _, ok := omitted["m"]; !ok {
		t.Fatalf("7z max omitted = %v, want m", omitted)
	}
	if _, ok := omitted["x"]; ok {
		t.Fatalf("7z max omitted x although level is explicit")
	}
	planJSON := plannerPlanJSON(t, plan)
	if strings.Contains(strings.ToLower(planJSON), "password") || strings.Contains(planJSON, plannerEncryptedPassword) {
		t.Fatalf("create plan JSON mentions a password: %s", planJSON)
	}

	// Run has no safe write bridge: Unsupported, zero writes, zero artifacts.
	res, err := e.Run(ctx, plan, archive.RunOptions{})
	if err == nil {
		t.Fatalf("create Run succeeded without a bridge")
	}
	if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
		t.Fatalf("create Run code = %s, want Unsupported", code)
	}
	if !strings.Contains(err.Error(), "stageDeferred") || !strings.Contains(err.Error(), "no files were written") {
		t.Fatalf("create Run message = %q", err.Error())
	}
	if res.Artifacts != nil || res.Files != 0 || res.Directories != 0 {
		t.Fatalf("create Run returned fabricated result: %+v", res)
	}
	if entries, _ := os.ReadDir(out); len(entries) != 0 {
		t.Fatalf("create Run wrote output: %v", entries)
	}

	// Format empty defaults to 7z; Auto sends only memuse=80% and omits x/m.
	planAuto, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{loose}, TargetDir: out})
	if err != nil {
		t.Fatalf("Plan create auto: %v", err)
	}
	if planAuto.Format != archive.Format7z || planAuto.Target.Name != "loose.7z" || !planAuto.Parameters.Level.IsAuto() || planAuto.Parameters.Codec != "" {
		t.Fatalf("auto plan = %+v", planAuto)
	}
	autoProps, autoOmitted := resolvedProperties(t, planAuto)
	if !reflect.DeepEqual(autoProps, map[string]string{"memuse": "80%"}) {
		t.Fatalf("7z auto props = %v", autoProps)
	}
	for _, key := range []string{"x", "m"} {
		if _, ok := autoOmitted[key]; !ok {
			t.Fatalf("7z auto omitted lacks %q: %v", key, autoOmitted)
		}
	}
	if params := planAuto.Parameters.Parameters; len(params) == 0 {
		t.Fatalf("auto plan has no schema parameters")
	} else if mem := plannerFindParam(t, params, "memuse"); mem.State != archive.AutoSendDefault || mem.Value != "80%" {
		t.Fatalf("auto memuse = %+v", mem)
	}

	// Zip explicit Deflate with bare fb/pass keys; pass is a legal pass count.
	planZip, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.FormatZip, Codec: archive.CodecDeflate, Level: max,
		CustomParameters: []archive.Property{{Key: "fb", Value: "64"}, {Key: "pass", Value: "3"}},
	})
	if err != nil {
		t.Fatalf("Plan create zip: %v", err)
	}
	if planZip.Target.Name != "in.zip" || planZip.Parameters.Codec != archive.CodecDeflate {
		t.Fatalf("zip plan = %+v", planZip)
	}
	zipProps, _ := resolvedProperties(t, planZip)
	if !reflect.DeepEqual(zipProps, map[string]string{"x": "7", "m": "Deflate", "memuse": "80%", "fb": "64", "pass": "3"}) {
		t.Fatalf("zip properties = %v", zipProps)
	}

	// OutputName overrides the derived archive name.
	planNamed, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.Format7z, OutputName: "custom-archive.7z", Level: max})
	if err != nil || planNamed.Target.Name != "custom-archive.7z" {
		t.Fatalf("named plan = %+v err=%v", planNamed, err)
	}

	// Existing output: Ask warning, never overwritten, Run still Unsupported.
	existing := filepath.Join(out, "in.7z")
	if err := os.WriteFile(existing, []byte("existing-archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	planExisting, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.Format7z, Level: max})
	if err != nil {
		t.Fatalf("Plan create existing: %v", err)
	}
	if planExisting.Overwrite != archive.OverwriteAsk || !plannerHasWarning(planExisting.Warnings, warnTargetExists) {
		t.Fatalf("existing output plan = %+v", planExisting)
	}
	if _, err := e.Run(ctx, planExisting, archive.RunOptions{}); err == nil {
		t.Fatalf("existing output Run succeeded without a bridge")
	}
	if data, _ := os.ReadFile(existing); string(data) != "existing-archive" {
		t.Fatalf("existing output changed: %q", data)
	}

	// Encryption is resolved through the catalog into typed engine props, and
	// warnings surface compatibility; no password exists in a plan.
	planEnc, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.Format7z, Level: max,
		Encryption: archive.Encryption{Mode: archive.EncryptionAES256, EncryptHeaders: true},
	})
	if err != nil {
		t.Fatalf("Plan create encrypted: %v", err)
	}
	if !plannerHasWarning(planEnc.Warnings, archive.WarningReceiverEncryption) {
		t.Fatalf("encrypted 7z warnings = %+v", planEnc.Warnings)
	}
	encProps, _ := resolvedProperties(t, planEnc)
	if !reflect.DeepEqual(encProps, map[string]string{"x": "7", "memuse": "80%", "he": "on"}) {
		t.Fatalf("encrypted 7z props = %v", encProps)
	}
	if planJSON := plannerPlanJSON(t, planEnc); strings.Contains(strings.ToLower(planJSON), "password") || strings.Contains(planJSON, plannerEncryptedPassword) {
		t.Fatalf("encrypted plan JSON mentions a password: %s", planJSON)
	}
	planZipCrypto, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.FormatZip, Level: max,
		Encryption: archive.Encryption{Mode: archive.EncryptionZipCrypto},
	})
	if err != nil {
		t.Fatalf("Plan create zipcrypto: %v", err)
	}
	if !plannerHasWarning(planZipCrypto.Warnings, archive.WarningWeakEncryption) || !plannerHasWarning(planZipCrypto.Warnings, archive.WarningReceiverEncryption) {
		t.Fatalf("zipcrypto warnings = %+v", planZipCrypto.Warnings)
	}
	zcProps, _ := resolvedProperties(t, planZipCrypto)
	if zcProps["em"] != "ZipCrypto" {
		t.Fatalf("zipcrypto props = %v", zcProps)
	}

	// Store level 0: x=0 only; Tar Auto stays Store without compression props.
	planStore, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.Format7z, Level: plannerLevel(t, archive.LevelStore)})
	if err != nil {
		t.Fatalf("Plan create store: %v", err)
	}
	if storeProps, _ := resolvedProperties(t, planStore); !reflect.DeepEqual(storeProps, map[string]string{"x": "0"}) {
		t.Fatalf("store props = %v", storeProps)
	}
	planTar, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.FormatTar})
	if err != nil {
		t.Fatalf("Plan create tar: %v", err)
	}
	if planTar.Target.Name != "in.tar" {
		t.Fatalf("tar name = %q", planTar.Target.Name)
	}
	if tarProps, _ := resolvedProperties(t, planTar); len(tarProps) != 0 {
		t.Fatalf("tar auto props = %v, want none", tarProps)
	}

	// Levels outside the format's schema or codecs not compiled into this
	// build are rejected, never clamped or mapped to another algorithm.
	for _, tc := range []struct {
		name string
		req  archive.Request
	}{
		{"7z level 49", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.Format7z, Level: plannerLevel(t, 49)}},
		{"native Lizard 49 uncompiled", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.FormatLizard, Level: plannerLevel(t, 49)}},
		{"native Brotli 11 uncompiled", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.FormatBrotli, Level: plannerLevel(t, 11)}},
	} {
		if _, err := e.Plan(ctx, tc.req); err == nil {
			t.Fatalf("%s: accepted", tc.name)
		} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("%s: code = %s, want Unsupported (%v)", tc.name, code, err)
		}
	}
}

func TestEngineCreatePlanInvalidAndCredentials(t *testing.T) {
	e := openPlannerEngine(t, nil)
	ctx := shortCtx(t)
	root := t.TempDir()
	inDir := filepath.Join(root, "in")
	if err := os.MkdirAll(inDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fileInput := filepath.Join(root, "loose.txt")
	if err := os.WriteFile(fileInput, []byte("loose"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(root, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	ref := plannerRef(t, fileInput)
	secret := "TopSecret-9"

	cases := []struct {
		name string
		req  archive.Request
		code ErrorCode
	}{
		{"archive source", archive.Request{Operation: archive.OperationCreate, Archive: &ref, Inputs: []string{inDir}, TargetDir: out}, CodeInvalidRequest},
		{"layout", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Layout: archive.ExtractSmart}, CodeInvalidRequest},
		{"format hint", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, FormatHint: archive.Format7z}, CodeInvalidRequest},
		{"no inputs", archive.Request{Operation: archive.OperationCreate, TargetDir: out}, CodeInvalidRequest},
		{"duplicate inputs", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir, inDir}, TargetDir: out}, CodeInvalidRequest},
		{"missing input", archive.Request{Operation: archive.OperationCreate, Inputs: []string{filepath.Join(root, "missing")}, TargetDir: out}, CodeSourceUnavailable},
		{"missing target", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}}, CodeInvalidRequest},
		{"relative target", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: "relative/out"}, CodeInvalidRequest},
		{"file target", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: fileInput}, CodeUnsafeTarget},
		{"unsafe output name", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, OutputName: "../escape.7z"}, CodeInvalidRequest},
		{"unknown format", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.Format("bogus")}, CodeUnsupported},
		{"read-only rar", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.FormatRar}, CodeUnsupported},
		{"hash unsupported", archive.Request{Operation: archive.OperationHash, Archive: &ref}, CodeUnsupported},
		{"modify without update request", archive.Request{Operation: archive.OperationModify, Archive: &ref}, CodeInvalidRequest},
		{"unknown overwrite", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Overwrite: archive.OverwritePolicy("bogus")}, CodeInvalidRequest},
		{"store with parameter", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.Format7z, Level: plannerLevel(t, archive.LevelStore), CustomParameters: []archive.Property{{Key: "d", Value: "1m"}}}, CodeInvalidRequest},
		{"credential password key", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, CustomParameters: []archive.Property{{Key: "password", Value: secret}}}, CodeInvalidRequest},
		{"credential embedded key", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, CustomParameters: []archive.Property{{Key: "-p" + secret, Value: "x"}}}, CodeInvalidRequest},
		{"credential secret value key", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, CustomParameters: []archive.Property{{Key: "secret", Value: secret}}}, CodeInvalidRequest},
	}
	for _, tc := range cases {
		plan, err := e.Plan(ctx, tc.req)
		if err == nil {
			t.Fatalf("%s: accepted: %+v", tc.name, plan)
		}
		if code, _ := ErrorCodeOf(err); code != tc.code {
			t.Fatalf("%s: code = %s, want %s (%v)", tc.name, code, tc.code, err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("%s: error leaked the secret value: %v", tc.name, err)
		}
		if strings.Contains(plannerPlanJSON(t, plan), secret) {
			t.Fatalf("%s: plan leaked the secret value", tc.name)
		}
	}
	// A legal pass parameter is not a credential and resolves normally.
	if _, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.FormatZip, Codec: archive.CodecDeflate, CustomParameters: []archive.Property{{Key: "pass", Value: "3"}}}); err != nil {
		t.Fatalf("legal pass parameter rejected: %v", err)
	}
}

func TestEngineCreatePlanNativeLevelsSyntheticRuntime(t *testing.T) {
	manifest := EngineManifest{
		Protocol: 1, ABIVersion: 2,
		Upstream:     UpstreamInfo{Repository: "repo", Tag: "7.0.1935.0", TagObject: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Commit: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Version: "7.0.1935.0"},
		Patches:      []PatchInfo{{File: "0001.patch", SHA256: strings.Repeat("1", 64)}},
		Source:       SourceInfo{PreparedTreeCommit: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", PatchOverallSHA256: strings.Repeat("2", 64), MileMobilityCommit: "cccccccccccccccccccccccccccccccccccccccc", FileCount: 10},
		Platform:     PlatformInfo{OS: "darwin", Arch: "arm64"},
		BuildSchema:  1,
		BuiltAt:      "synthetic",
		Artifacts:    map[string]ArtifactInfo{"bin/engine-worker": {SHA256: strings.Repeat("3", 64), Bytes: 10}},
		Capabilities: plannerSyntheticCapabilities(),
	}
	build, err := manifestBuildInfo(manifest)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := capabilitySnapshotID(build, manifest.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	gates := engineGates(nil)
	caps, err := projectCapabilities(manifest, build, snapshot, gates)
	if err != nil {
		t.Fatal(err)
	}
	for _, fc := range caps.Formats {
		if fc.Write {
			t.Fatalf("published synthetic projection advertises write for %s", fc.Format)
		}
	}
	planningGates := make(archive.StageGates, len(gates)+2)
	for gate, verified := range gates {
		planningGates[gate] = verified
	}
	planningGates[archive.GateCreate] = true
	planningGates[archive.GateNativeExtension] = true
	writeCaps, err := projectCapabilities(manifest, build, snapshot, planningGates)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{
		catalog: archive.DefaultCatalog(), manifest: manifest, build: build, snapshot: snapshot, gates: gates,
		caps: caps, writeCaps: writeCaps, plans: make(map[string]*planState),
	}
	ctx := shortCtx(t)
	root := t.TempDir()
	inDir := filepath.Join(root, "in")
	if err := os.MkdirAll(inDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inDir, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	single := filepath.Join(inDir, "a.txt")
	out := filepath.Join(root, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}

	// Native Lizard accepts 10..49 only; level 49 resolves to x=49.
	plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{single}, TargetDir: out, Format: archive.FormatLizard, Level: plannerLevel(t, 49)})
	if err != nil {
		t.Fatalf("Plan Lizard 49: %v", err)
	}
	if plan.Format != archive.FormatLizard || plan.Target.Name != "a.liz" {
		t.Fatalf("lizard plan = %+v", plan)
	}
	if props, _ := resolvedProperties(t, plan); !reflect.DeepEqual(props, map[string]string{"x": "49"}) {
		t.Fatalf("lizard 49 props = %v", props)
	}
	// Even with write planning caps, Run is Unsupported and writes nothing.
	if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
		t.Fatalf("synthetic Create Run succeeded without a bridge")
	} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
		t.Fatalf("synthetic Create Run code = %s", code)
	}
	if entries, _ := os.ReadDir(out); len(entries) != 0 {
		t.Fatalf("synthetic Run wrote output: %v", entries)
	}
	// Brotli 0..11; 12 is rejected. Lizard 9 is rejected. 7z 49 is rejected.
	planBrotli, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{single}, TargetDir: out, Format: archive.FormatBrotli, Level: plannerLevel(t, 11)})
	if err != nil || planBrotli.Target.Name != "a.br" {
		t.Fatalf("brotli 11 plan = %+v err=%v", planBrotli, err)
	}
	if props, _ := resolvedProperties(t, planBrotli); !reflect.DeepEqual(props, map[string]string{"x": "11"}) {
		t.Fatalf("brotli 11 props = %v", props)
	}
	for _, tc := range []struct {
		name string
		req  archive.Request
	}{
		{"Brotli 12", archive.Request{Operation: archive.OperationCreate, Inputs: []string{single}, TargetDir: out, Format: archive.FormatBrotli, Level: plannerLevel(t, 12)}},
		{"Lizard 9", archive.Request{Operation: archive.OperationCreate, Inputs: []string{single}, TargetDir: out, Format: archive.FormatLizard, Level: plannerLevel(t, 9)}},
		{"Lizard directory", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.FormatLizard, Level: plannerLevel(t, 49)}},
		{"7z 49", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.Format7z, Level: plannerLevel(t, 49)}},
		{"7z uncompiled method", archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.Format7z, Codec: archive.CodecBZip2, Level: plannerMax(t)}},
	} {
		if _, err := e.Plan(ctx, tc.req); err == nil {
			t.Fatalf("%s: accepted", tc.name)
		} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("%s: code = %s, want Unsupported (%v)", tc.name, code, err)
		}
	}
	// 7z external Lizard uses the format's level domain (x=7) and the 7z
	// method property (0=LIZARD); 7z Zstd at Maximum stays x=7 (never 16/22).
	planExt, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.Format7z, Codec: archive.CodecLizard, Level: plannerMax(t)})
	if err != nil {
		t.Fatalf("Plan 7z Lizard: %v", err)
	}
	if props, _ := resolvedProperties(t, planExt); !reflect.DeepEqual(props, map[string]string{"x": "7", "0": "LIZARD", "memuse": "80%"}) {
		t.Fatalf("7z Lizard props = %v", props)
	}
	planZstd, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.Format7z, Codec: archive.CodecZstd, Level: plannerMax(t)})
	if err != nil {
		t.Fatalf("Plan 7z Zstd: %v", err)
	}
	zstdProps, _ := resolvedProperties(t, planZstd)
	if !reflect.DeepEqual(zstdProps, map[string]string{"x": "7", "0": "ZSTD", "memuse": "80%"}) {
		t.Fatalf("7z Zstd props = %v", zstdProps)
	}
	// Native Zstd Maximum is x=7 on the native format too.
	planNativeZstd, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{single}, TargetDir: out, Format: archive.FormatZstd, Level: plannerMax(t)})
	if err != nil || planNativeZstd.Target.Name != "a.zst" {
		t.Fatalf("native zstd plan = %+v err=%v", planNativeZstd, err)
	}
	if props, _ := resolvedProperties(t, planNativeZstd); !reflect.DeepEqual(props, map[string]string{"x": "7"}) {
		t.Fatalf("native zstd props = %v", props)
	}
}

// plannerSyntheticCapabilities is a test-only extended runtime snapshot: it is
// not a claim that these codecs are compiled into the real worker build.
func plannerSyntheticCapabilities() RawCapabilities {
	codec := func(name string) RawCodec {
		return RawCodec{Name: name, NumStreams: 1, CanEncode: true, CanDecode: true}
	}
	format := func(name string, extensions ...string) RawFormat {
		return RawFormat{Name: name, Extensions: extensions, CanExtract: true, CanUpdate: true}
	}
	return RawCapabilities{
		Formats: []RawFormat{format("7z", "7z"), format("zip", "zip"), format("zstd", "zst", "zstd"), format("brotli", "br", "brotli", "tbr"), format("lizard", "liz")},
		Codecs:  []RawCodec{codec("LZMA2"), codec("Deflate"), codec("Copy"), codec("ZSTD"), codec("BROTLI"), codec("LIZARD")},
		Hashers: []RawHasher{{Name: "CRC32", DigestSize: 4}},
	}
}

func TestEnginePlanTestEncryptedPasswordAndCancellation(t *testing.T) {
	e := openPlannerEngine(t, nil)
	fx := newPlannerFixtures(t)
	ctx := shortCtx(t)
	enc7 := plannerRef(t, fx.enc7z)

	// No prompter: stable PasswordRequired, never an automatic empty password
	// and never a password in the error.
	if _, err := e.Inspect(ctx, enc7, archive.InspectOptions{}); err == nil {
		t.Fatalf("encrypted header inspected without a prompter")
	} else {
		requireCode(t, err, CodePasswordRequired)
		if strings.Contains(err.Error(), plannerEncryptedPassword) {
			t.Fatalf("error leaked a password: %v", err)
		}
	}
	if _, err := e.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &enc7}); err == nil {
		t.Fatalf("encrypted Test planned without a prompter")
	} else {
		requireCode(t, err, CodePasswordRequired)
		if strings.Contains(err.Error(), plannerEncryptedPassword) {
			t.Fatalf("plan error leaked a password: %v", err)
		}
	}

	var planPrompts int
	planPrompter := promptFunc(func(pctx context.Context, p Prompt) (Secret, error) {
		planPrompts++
		if p.Kind != "password" || p.Message == "" {
			return Secret{}, errors.New("invalid password prompt")
		}
		return NewSecret([]byte(plannerEncryptedPassword)), nil
	})
	plan, err := e.Plan(WithPrompter(ctx, planPrompter), archive.Request{Operation: archive.OperationTest, Archive: &enc7})
	if err != nil {
		t.Fatalf("Plan encrypted 7z with prompter: %v", err)
	}
	if planPrompts != 1 {
		t.Fatalf("plan prompts = %d, want 1", planPrompts)
	}
	planJSON := plannerPlanJSON(t, plan)
	if strings.Contains(planJSON, plannerEncryptedPassword) || strings.Contains(planJSON, "\"password\"") || strings.Contains(planJSON, "credential") {
		t.Fatalf("plan JSON contains password material: %s", planJSON)
	}
	if planPrompts != 1 {
		t.Fatalf("plan JSON marshaling triggered a prompt")
	}

	// Wrong password: unambiguous or ambiguous error, no leak, no automatic
	// retry (one prompt for one Run).
	wrongSecret := "Wrong-Password-9"
	var wrongPrompts int
	wrongPrompter := promptFunc(func(pctx context.Context, p Prompt) (Secret, error) {
		wrongPrompts++
		return NewSecret([]byte(wrongSecret)), nil
	})
	if _, err := e.Run(WithPrompter(ctx, wrongPrompter), plan, archive.RunOptions{}); err == nil {
		t.Fatalf("wrong password accepted")
	} else {
		code, _ := ErrorCodeOf(err)
		if code != CodeWrongPassword && code != CodeWrongPasswordUnknown {
			t.Fatalf("wrong password code = %s", code)
		}
		if strings.Contains(err.Error(), wrongSecret) || strings.Contains(err.Error(), plannerEncryptedPassword) {
			t.Fatalf("wrong-password error leaked a secret: %v", err)
		}
	}
	if wrongPrompts != 1 {
		t.Fatalf("wrong password prompts = %d, want exactly 1 (no auto retry)", wrongPrompts)
	}
	// Correct password still works and is not asked twice for one Test.
	var runPrompts int
	runPrompter := promptFunc(func(pctx context.Context, p Prompt) (Secret, error) {
		runPrompts++
		return NewSecret([]byte(plannerEncryptedPassword)), nil
	})
	res, err := e.Run(WithPrompter(ctx, runPrompter), plan, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run encrypted 7z with correct password: %v", err)
	}
	if res.Status != archive.RunCompleted || res.Files != 1 || res.Directories != 0 || runPrompts != 1 {
		t.Fatalf("encrypted 7z result = %+v prompts=%d", res, runPrompts)
	}

	// Zip AES leaves names visible: Plan needs no password, Run does.
	encZip := plannerRef(t, fx.encZip)
	planZip, err := e.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &encZip})
	if err != nil {
		t.Fatalf("Plan encrypted zip without prompter: %v", err)
	}
	if _, err := e.Run(ctx, planZip, archive.RunOptions{}); err == nil {
		t.Fatalf("encrypted zip tested without a prompter")
	} else {
		requireCode(t, err, CodePasswordRequired)
		if strings.Contains(err.Error(), plannerEncryptedPassword) {
			t.Fatalf("zip password error leaked a secret: %v", err)
		}
	}
	var zipWrongPrompts int
	zipWrong := promptFunc(func(pctx context.Context, p Prompt) (Secret, error) {
		zipWrongPrompts++
		return NewSecret([]byte(wrongSecret)), nil
	})
	if _, err := e.Run(WithPrompter(ctx, zipWrong), planZip, archive.RunOptions{}); err == nil {
		t.Fatalf("zip wrong password accepted")
	} else {
		code, _ := ErrorCodeOf(err)
		if code != CodeWrongPassword && code != CodeWrongPasswordUnknown {
			t.Fatalf("zip wrong password code = %s", code)
		}
		if strings.Contains(err.Error(), wrongSecret) || strings.Contains(err.Error(), plannerEncryptedPassword) {
			t.Fatalf("zip wrong-password error leaked a secret: %v", err)
		}
	}
	if zipWrongPrompts != 1 {
		t.Fatalf("zip wrong password prompts = %d, want 1", zipWrongPrompts)
	}
	var zipPrompts int
	zipOK := promptFunc(func(pctx context.Context, p Prompt) (Secret, error) {
		zipPrompts++
		return NewSecret([]byte(plannerEncryptedPassword)), nil
	})
	res, err = e.Run(WithPrompter(ctx, zipOK), planZip, archive.RunOptions{})
	if err != nil || res.Status != archive.RunCompleted || res.Files != 1 || zipPrompts != 1 {
		t.Fatalf("zip correct password result = %+v err=%v prompts=%d", res, err, zipPrompts)
	}

	// Cancelling while the prompter waits is a normal RunCancelled result;
	// the worker stays usable and a later correct Run succeeds.
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	entered := make(chan struct{})
	var once sync.Once
	blocking := WithPrompter(runCtx, promptFunc(func(pctx context.Context, p Prompt) (Secret, error) {
		once.Do(func() { close(entered) })
		<-pctx.Done()
		return Secret{}, pctx.Err()
	}))
	type outcome struct {
		res archive.RunResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		r, rerr := e.Run(blocking, plan, archive.RunOptions{})
		done <- outcome{r, rerr}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatalf("blocking prompter was not called")
	}
	cancel()
	select {
	case out := <-done:
		if out.err != nil {
			t.Fatalf("cancelled Run returned error: %v", out.err)
		}
		if out.res.Status != archive.RunCancelled {
			t.Fatalf("cancelled Run status = %q", out.res.Status)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("cancelled Run did not return")
	}
	if _, err := e.Capabilities(ctx); err != nil {
		t.Fatalf("worker unusable after cancelled prompt: %v", err)
	}
	if _, err := e.Run(WithPrompter(ctx, promptFunc(func(pctx context.Context, p Prompt) (Secret, error) {
		return NewSecret([]byte(plannerEncryptedPassword)), nil
	})), plan, archive.RunOptions{}); err != nil {
		t.Fatalf("Run after cancelled prompt: %v", err)
	}
	// Cancellation before Run is also a normal cancelled result.
	cancelledCtx, cancelEarly := context.WithCancel(ctx)
	cancelEarly()
	early, err := e.Run(cancelledCtx, plan, archive.RunOptions{})
	if err != nil || early.Status != archive.RunCancelled {
		t.Fatalf("pre-cancelled Run = %+v err=%v", early, err)
	}
}

func TestEngineRunFingerprintStaleTamperAndCreate(t *testing.T) {
	e := openPlannerEngine(t, nil)
	fx := newPlannerFixtures(t)
	ctx := shortCtx(t)
	root := t.TempDir()
	copyFile := func(src, dst string) {
		t.Helper()
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Source archive mutation after planning: Run rejects as PlanStale.
	sample := filepath.Join(root, "sample.7z")
	copyFile(fx.single7z, sample)
	sampleRef := plannerRef(t, sample)
	plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &sampleRef})
	if err != nil {
		t.Fatalf("Plan test: %v", err)
	}
	f, err := os.OpenFile(sample, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("mutated-after-plan")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
		t.Fatalf("Run accepted a mutated source archive")
	} else {
		if code, _ := ErrorCodeOf(err); code != CodePlanStale {
			t.Fatalf("mutated source code = %s, want PlanStale", code)
		}
		if errObj := errObject(t, err); errObj.Path != sample || !strings.Contains(errObj.Message, "SourceChanged") {
			t.Fatalf("stale source error = %+v", errObj)
		}
	}

	// A tampered plan (format edited) no longer matches its content digest.
	second := filepath.Join(root, "second.7z")
	copyFile(fx.onedir7z, second)
	secondRef := plannerRef(t, second)
	plan2, err := e.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &secondRef})
	if err != nil {
		t.Fatal(err)
	}
	tampered := plan2
	tampered.Format = archive.FormatZip
	if _, err := e.Run(ctx, tampered, archive.RunOptions{}); err == nil {
		t.Fatalf("tampered plan accepted")
	} else if code, _ := ErrorCodeOf(err); code != CodeInvalidRequest || !strings.Contains(err.Error(), "plan id") {
		t.Fatalf("tampered plan error = %v", err)
	}

	// Target root identity replacement after planning: Extract Run is stale
	// before the write-unavailable check.
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	extractPlan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &secondRef, TargetDir: target, Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatalf("Plan extract: %v", err)
	}
	if err := os.RemoveAll(target); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Run(ctx, extractPlan, archive.RunOptions{}); err == nil {
		t.Fatalf("Extract Run accepted a replaced target root")
	} else {
		if code, _ := ErrorCodeOf(err); code != CodePlanStale {
			t.Fatalf("replaced target root code = %s, want PlanStale", code)
		}
		if errObj := errObject(t, err); errObj.Path != target {
			t.Fatalf("target stale path = %q, want %q", errObj.Path, target)
		}
	}

	// Create: adding content inside a directory input is an ordinary content
	// change (not stale), while a changed file input is stale.
	inDir := filepath.Join(root, "input")
	if err := os.MkdirAll(inDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inDir, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(root, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	createPlan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: out, Format: archive.Format7z, Level: plannerMax(t)})
	if err != nil {
		t.Fatalf("Plan create: %v", err)
	}
	if _, err := e.Run(ctx, createPlan, archive.RunOptions{}); err == nil {
		t.Fatalf("Create Run succeeded without a bridge")
	} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
		t.Fatalf("Create Run code = %s, want Unsupported", code)
	}
	if err := os.WriteFile(filepath.Join(inDir, "added.txt"), []byte("added"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Run(ctx, createPlan, archive.RunOptions{}); err == nil {
		t.Fatalf("Create Run after dir content change succeeded without a bridge")
	} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
		t.Fatalf("Create Run after dir content change code = %s, want Unsupported (not stale)", code)
	}
	fileInput := filepath.Join(root, "input-file.txt")
	if err := os.WriteFile(fileInput, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	filePlan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{fileInput}, TargetDir: out, Format: archive.Format7z, Level: plannerMax(t)})
	if err != nil {
		t.Fatalf("Plan create file input: %v", err)
	}
	if err := os.WriteFile(fileInput, []byte("two-changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Run(ctx, filePlan, archive.RunOptions{}); err == nil {
		t.Fatalf("Create Run accepted a changed file input")
	} else {
		if code, _ := ErrorCodeOf(err); code != CodePlanStale {
			t.Fatalf("changed file input code = %s, want PlanStale", code)
		}
		if errObj := errObject(t, err); errObj.Path != fileInput {
			t.Fatalf("changed input path = %q, want %q", errObj.Path, fileInput)
		}
	}
	// Replacing the output directory is stale for Create too.
	if err := os.RemoveAll(out); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Run(ctx, createPlan, archive.RunOptions{}); err == nil {
		t.Fatalf("Create Run accepted a replaced output directory")
	} else if code, _ := ErrorCodeOf(err); code != CodePlanStale {
		t.Fatalf("replaced output directory code = %s, want PlanStale", code)
	}
}

func TestEngineClosed(t *testing.T) {
	bin, moduleDir := plannerRuntime(t)
	e, err := OpenEngine(shortCtx(t), EngineOptions{WorkerPath: bin, ModuleDir: moduleDir})
	if err != nil {
		t.Fatalf("OpenEngine: %v", err)
	}
	if err := e.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := e.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	ctx := shortCtx(t)
	requireClosed := func(name string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: succeeded on closed engine", name)
		}
		if code, _ := ErrorCodeOf(err); code != CodeClosed {
			t.Fatalf("%s: code = %s, want Closed (%v)", name, code, err)
		}
	}
	_, err = e.Capabilities(ctx)
	requireClosed("capabilities", err)
	root := t.TempDir()
	archivePath := filepath.Join(root, "sample.7z")
	if err := os.WriteFile(archivePath, []byte("not-a-real-archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	ref := plannerRef(t, archivePath)
	_, err = e.Inspect(ctx, ref, archive.InspectOptions{})
	requireClosed("inspect", err)
	_, err = e.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &ref})
	requireClosed("plan test", err)
	_, err = e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{archivePath}, TargetDir: root})
	requireClosed("plan create", err)
	_, err = e.Run(ctx, archive.OperationPlan{}, archive.RunOptions{})
	requireClosed("run", err)
}

func TestEngineSplitVolumesFingerprint(t *testing.T) {
	e := openPlannerEngine(t, nil)
	ctx := shortCtx(t)
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "big.bin"), deterministicBytes("volume", 48*1024), 0o644); err != nil {
		t.Fatal(err)
	}
	archiveBase := filepath.Join(root, "split.7z")
	runOracle(t, src, "a", "-bso0", "-m0=LZMA2", "-mx=7", "-v10k", archiveBase, "big.bin")
	volumes, gerr := filepath.Glob(archiveBase + ".00*")
	if gerr != nil || len(volumes) < 2 {
		t.Fatalf("split volumes = %v err=%v", volumes, gerr)
	}
	ref, err := archive.NewArchiveRef(volumes[0])
	if err != nil {
		t.Fatal(err)
	}
	ref.Volumes = append([]string(nil), volumes...)
	listing, err := e.Inspect(ctx, ref, archive.InspectOptions{})
	if err != nil {
		t.Fatalf("Inspect split archive: %v", err)
	}
	if listing.Format != archive.Format7z || len(listing.Entries) != 1 {
		t.Fatalf("split listing = %+v", listing)
	}
	plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &ref})
	if err != nil {
		t.Fatalf("Plan split Test: %v", err)
	}
	res, err := e.Run(ctx, plan, archive.RunOptions{})
	if err != nil || res.Status != archive.RunCompleted || res.Files != 1 {
		t.Fatalf("Run split Test = %+v err=%v", res, err)
	}
	// A later volume change is stale even though the first volume is intact.
	f, err := os.OpenFile(volumes[1], os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("tampered-volume")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
		t.Fatalf("Run accepted a mutated volume")
	} else {
		if code, _ := ErrorCodeOf(err); code != CodePlanStale {
			t.Fatalf("mutated volume code = %s, want PlanStale", code)
		}
		if errObj := errObject(t, err); errObj.Path != volumes[1] {
			t.Fatalf("mutated volume path = %q, want %q", errObj.Path, volumes[1])
		}
	}
	// A missing volume is rejected before any operation.
	missing := ref
	missing.Volumes = []string{volumes[0], filepath.Join(root, "missing.7z.002")}
	if _, err := e.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &missing}); err == nil {
		t.Fatalf("Plan accepted a missing volume")
	} else if code, _ := ErrorCodeOf(err); code != CodeSourceUnavailable {
		t.Fatalf("missing volume code = %s, want SourceUnavailable", code)
	}
}
