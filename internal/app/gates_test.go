package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
)

func testCapabilitiesWithSafeExtract(t *testing.T, formats ...archive.FormatCapability) archive.Capabilities {
	t.Helper()
	caps := testCapabilities(t, formats...)
	caps.SupportsSafeExtract = true
	if err := caps.Validate(); err != nil {
		t.Fatalf("test capabilities with safe extract: %v", err)
	}
	return caps
}

func allAppGates() archive.StageGates {
	return archive.StageGates{
		archive.GateRead: true, archive.GateExtractSafe: true, archive.GateCreate: true,
		archive.GateNativeExtension: true, archive.GateHash: true, archive.GateShare: true,
		archive.GateSplit: true, archive.GateSFX: true, archive.GateSplitShare: true,
		archive.GateSFXShare: true, archive.GateModify: true, archive.GateFileOps: true,
		archive.GateAppUI: true, archive.GateBenchmark: true, archive.GatePlatform: true,
		archive.GateVersionControl: true,
	}
}

// TestEffectiveGatesExtractSafeIndependentOfCreate covers the gate contract
// split: safe extraction needs the live safe-extraction capability projected by
// the engine plus the verified GateExtractSafe; it never depends on Write or
// GateCreate. Creation and native-extension writes keep their own live
// capability plus verified-gate requirements.
func TestEffectiveGatesExtractSafeIndependentOfCreate(t *testing.T) {
	extractOnlyCaps := testCapabilitiesWithSafeExtract(t, archive.FormatCapability{Format: archive.FormatZip, Read: true})
	readWriteSafeCaps := testCapabilitiesWithSafeExtract(t, archive.FormatCapability{Format: archive.FormatZip, Read: true, Write: true})
	createOnlyCaps := testCapabilities(t,
		archive.FormatCapability{Format: archive.FormatZip, Read: true, Write: true},
		archive.FormatCapability{Format: archive.Format7z, Read: true, Write: true},
	)
	readOnlyCaps := readableZipCaps(t)
	writeOnlyCaps := testCapabilities(t, archive.FormatCapability{Format: archive.FormatZip, Write: true})
	cases := []struct {
		name        string
		passed      archive.StageGates
		caps        archive.Capabilities
		wantRead    bool
		wantCreate  bool
		wantExtract bool
		wantNative  bool
	}{
		{"extract-only caps with verified extract", archive.StageGates{archive.GateExtractSafe: true}, extractOnlyCaps, true, false, true, false},
		{"extract-only caps with every gate", allAppGates(), extractOnlyCaps, true, false, true, false},
		{"read+write safe caps with extract and create", archive.StageGates{archive.GateExtractSafe: true, archive.GateCreate: true}, readWriteSafeCaps, true, true, true, false},
		{"read+write safe caps with only create", archive.StageGates{archive.GateCreate: true}, readWriteSafeCaps, true, true, false, false},
		{"create-only caps with extract and create", archive.StageGates{archive.GateExtractSafe: true, archive.GateCreate: true}, createOnlyCaps, true, true, false, false},
		{"nil gates with safe-extract caps", nil, readWriteSafeCaps, true, false, false, false},
		{"read-only caps with every verified gate", allAppGates(), readOnlyCaps, true, false, false, false},
		{"write-only caps with verified extract", archive.StageGates{archive.GateExtractSafe: true}, writeOnlyCaps, false, false, false, false},
		{"empty caps with verified extract", archive.StageGates{archive.GateExtractSafe: true}, archive.Capabilities{}, false, false, false, false},
	}
	for _, tc := range cases {
		gates := effectiveGates(tc.passed, tc.caps)
		if gates[archive.GateRead] != tc.wantRead || gates[archive.GateCreate] != tc.wantCreate ||
			gates[archive.GateExtractSafe] != tc.wantExtract || gates[archive.GateNativeExtension] != tc.wantNative {
			t.Fatalf("%s: gates = %+v, want read=%v create=%v extractSafe=%v nativeExtension=%v",
				tc.name, gates, tc.wantRead, tc.wantCreate, tc.wantExtract, tc.wantNative)
		}
	}

	selection := fsSelection(1, true, true)
	extractSvc := newService(t, &fakeEngine{caps: extractOnlyCaps}, &fakePlatform{}, func(o *Options) {
		o.Gates = archive.StageGates{archive.GateExtractSafe: true}
	})
	for _, id := range []command.ID{command.IDArchiveExtract, command.IDArchiveExtractHere, command.IDArchiveExtractSmart, command.IDArchiveExtractTo} {
		inv, err := extractSvc.ResolveCommand(id, command.Context{Selection: selection})
		if err != nil {
			t.Fatalf("ResolveCommand(%s): %v", id, err)
		}
		if !inv.Availability.Available {
			t.Fatalf("%s with live extract-only caps and verified GateExtractSafe = %+v, want available", id, inv.Availability)
		}
	}
	for _, id := range []command.ID{command.IDArchiveCreate, command.IDArchiveCreate7z, command.IDArchiveCreateZip} {
		inv, err := extractSvc.ResolveCommand(id, command.Context{Selection: fsSelection(1, true, false)})
		if err != nil {
			t.Fatalf("ResolveCommand(%s): %v", id, err)
		}
		if inv.Availability.Available || inv.Availability.Reason != command.ReasonStageDeferred {
			t.Fatalf("%s on extract-only caps without GateCreate = %+v, want unavailable(stageDeferred)", id, inv.Availability)
		}
	}

	createSvc := newService(t, &fakeEngine{caps: createOnlyCaps}, &fakePlatform{}, func(o *Options) {
		o.Gates = archive.StageGates{archive.GateCreate: true, archive.GateExtractSafe: true}
	})
	inv, err := createSvc.ResolveCommand(command.IDArchiveExtractSmart, command.Context{Selection: selection})
	if err != nil {
		t.Fatalf("ResolveCommand(extract.smart): %v", err)
	}
	if inv.Availability.Available || inv.Availability.Reason != command.ReasonStageDeferred {
		t.Fatalf("extract.smart on create-only caps = %+v, want unavailable(stageDeferred)", inv.Availability)
	}
	inv, err = createSvc.ResolveCommand(command.IDArchiveCreate7z, command.Context{Selection: fsSelection(1, true, false)})
	if err != nil {
		t.Fatalf("ResolveCommand(create7z): %v", err)
	}
	if !inv.Availability.Available {
		t.Fatalf("create7z on create-only caps with verified GateCreate = %+v, want available", inv.Availability)
	}

	for _, tc := range []struct {
		name  string
		caps  archive.Capabilities
		gates archive.StageGates
	}{
		{"nil gates with safe-extract caps", extractOnlyCaps, nil},
		{"read-only caps with every verified gate", readOnlyCaps, allAppGates()},
	} {
		svc := newService(t, &fakeEngine{caps: tc.caps}, &fakePlatform{}, func(o *Options) { o.Gates = tc.gates })
		inv, err := svc.ResolveCommand(command.IDArchiveExtractSmart, command.Context{Selection: selection})
		if err != nil {
			t.Fatalf("ResolveCommand(%s): %v", tc.name, err)
		}
		if inv.Availability.Available || inv.Availability.Reason != command.ReasonStageDeferred {
			t.Fatalf("%s: archive.extract.smart = %+v, want unavailable(stageDeferred)", tc.name, inv.Availability)
		}
	}
}

func TestEffectiveGatesNativeExtensionKeepsItsOwnLiveCapability(t *testing.T) {
	extensionCaps := testCapabilitiesWithSafeExtract(t,
		archive.FormatCapability{Format: archive.FormatZip, Read: true, Write: true},
		archive.FormatCapability{Format: archive.FormatZstd, Read: true, Write: true},
	)
	passed := archive.StageGates{archive.GateNativeExtension: true, archive.GateExtractSafe: true}
	gates := effectiveGates(passed, extensionCaps)
	if !gates[archive.GateNativeExtension] {
		t.Fatalf("native extension gate with verified gate and live extension write caps = %+v, want true", gates)
	}
	if gates[archive.GateCreate] {
		t.Fatalf("GateCreate enabled without verified GateCreate: %+v", gates)
	}
	if !gates[archive.GateExtractSafe] {
		t.Fatalf("GateExtractSafe with live safe-extract caps and verified extract = %+v, want true", gates)
	}
	narrow := testCapabilitiesWithSafeExtract(t, archive.FormatCapability{Format: archive.FormatZip, Read: true, Write: true})
	gates = effectiveGates(passed, narrow)
	if gates[archive.GateNativeExtension] {
		t.Fatalf("native extension gate enabled without a live extension write capability: %+v", gates)
	}
}

func openRealEngineWithGates(t *testing.T, gates archive.StageGates) *enginehost.Engine {
	t.Helper()
	bin := os.Getenv("MYGOZIP_WORKER_BIN")
	if bin == "" {
		bin = filepath.Join(realRepoRoot(t), "tmp", "native-engine-worker", "build", "darwin-arm64", "bin", "engine-worker")
	}
	abs, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Skipf("real engine-worker not built at %s; run native/scripts/build-macos.sh or set MYGOZIP_WORKER_BIN", abs)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	engine, err := enginehost.OpenEngine(ctx, enginehost.EngineOptions{WorkerPath: abs, ModuleDir: filepath.Dir(abs), Gates: gates})
	if err != nil {
		t.Fatalf("OpenEngine: %v", err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	return engine
}

// TestRealEngineExtractOnlyGateProjection proves the real engine path: an
// engine opened with GateRead+GateExtractSafe but no GateCreate projects
// SupportsSafeExtract with zero write formats, the app unlocks extraction with
// only GateExtractSafe verified, and an actual extract Run succeeds. A read-only
// engine (nil gates) with all app gates stays unavailable, and an all-gates
// engine unlocks both extraction and creation.
func TestRealEngineExtractOnlyGateProjection(t *testing.T) {
	ctx := context.Background()
	extractEngine := openRealEngineWithGates(t, archive.StageGates{archive.GateRead: true, archive.GateExtractSafe: true})
	caps, err := extractEngine.Capabilities(ctx)
	if err != nil {
		t.Fatalf("extract-only engine Capabilities: %v", err)
	}
	if !caps.SupportsSafeExtract {
		t.Fatal("extract-only engine did not project SupportsSafeExtract")
	}
	for _, fc := range caps.Formats {
		if fc.Write {
			t.Fatalf("extract-only engine unexpectedly advertises write for %s", fc.Format)
		}
	}
	extractSvc := newService(t, extractEngine, &fakePlatform{}, func(o *Options) {
		o.Gates = archive.StageGates{archive.GateExtractSafe: true}
	})
	selection := fsSelection(1, true, true)
	inv, err := extractSvc.ResolveCommand(command.IDArchiveExtractSmart, command.Context{Selection: selection})
	if err != nil {
		t.Fatalf("ResolveCommand(extract.smart): %v", err)
	}
	if !inv.Availability.Available {
		t.Fatalf("extract.smart on real extract-only engine with verified GateExtractSafe = %+v, want available", inv.Availability)
	}
	inv, err = extractSvc.ResolveCommand(command.IDArchiveCreate7z, command.Context{Selection: fsSelection(1, true, false)})
	if err != nil {
		t.Fatalf("ResolveCommand(create7z): %v", err)
	}
	if inv.Availability.Available || inv.Availability.Reason != command.ReasonStageDeferred {
		t.Fatalf("create7z on real extract-only engine = %+v, want unavailable(stageDeferred)", inv.Availability)
	}

	dir := t.TempDir()
	src := filepath.Join(dir, "sample.zip")
	writeTestZip(t, src, 2)
	ref, err := archive.NewArchiveRef(src)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "out")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	plan, err := extractEngine.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatalf("extract-only Plan: %v", err)
	}
	result, err := extractEngine.Run(ctx, plan, archive.RunOptions{})
	if err != nil {
		t.Fatalf("extract-only Run: %v", err)
	}
	if result.Status != archive.RunCompleted || result.Files == 0 {
		t.Fatalf("extract-only Run result = %+v, want completed with files", result)
	}

	readEngine := openRealEngine(t)
	readCaps, err := readEngine.Capabilities(ctx)
	if err != nil {
		t.Fatalf("read-only engine Capabilities: %v", err)
	}
	if readCaps.SupportsSafeExtract {
		t.Fatal("read-only engine (nil gates) unexpectedly projected SupportsSafeExtract")
	}
	readSvc := newService(t, readEngine, &fakePlatform{}, func(o *Options) { o.Gates = allAppGates() })
	inv, err = readSvc.ResolveCommand(command.IDArchiveExtractSmart, command.Context{Selection: selection})
	if err != nil {
		t.Fatalf("ResolveCommand(read-only extract.smart): %v", err)
	}
	if inv.Availability.Available || inv.Availability.Reason != command.ReasonStageDeferred {
		t.Fatalf("extract.smart on read-only engine with all gates = %+v, want unavailable(stageDeferred)", inv.Availability)
	}
	inv, err = readSvc.ResolveCommand(command.IDArchiveCreate7z, command.Context{Selection: fsSelection(1, true, false)})
	if err != nil {
		t.Fatalf("ResolveCommand(read-only create7z): %v", err)
	}
	if inv.Availability.Available || inv.Availability.Reason != command.ReasonStageDeferred {
		t.Fatalf("create7z on read-only engine with all gates = %+v, want unavailable(stageDeferred)", inv.Availability)
	}

	allEngine := openRealEngineWithGates(t, allAppGates())
	allCaps, err := allEngine.Capabilities(ctx)
	if err != nil {
		t.Fatalf("all-gates engine Capabilities: %v", err)
	}
	if !allCaps.SupportsSafeExtract {
		t.Fatal("all-gates engine did not project SupportsSafeExtract")
	}
	allSvc := newService(t, allEngine, &fakePlatform{}, func(o *Options) { o.Gates = allAppGates() })
	inv, err = allSvc.ResolveCommand(command.IDArchiveExtractSmart, command.Context{Selection: selection})
	if err != nil || !inv.Availability.Available {
		t.Fatalf("extract.smart on all-gates engine = %+v, err=%v; want available", inv.Availability, err)
	}
	inv, err = allSvc.ResolveCommand(command.IDArchiveCreate7z, command.Context{Selection: fsSelection(1, true, false)})
	if err != nil || !inv.Availability.Available {
		t.Fatalf("create7z on all-gates engine = %+v, err=%v; want available", inv.Availability, err)
	}
}
