package enginehost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/resourcebudget"
	"mygozip/internal/safefs"
)

const resourceMiB = int64(1 << 20)

func resourcePolicy(runBytes, perFile int64, entries int, listingBytes int64) resourcebudget.Policy {
	return resourcebudget.Policy{
		MaxRunBytes: runBytes, SharedBytes: runBytes, MaxConcurrentRuns: 1,
		MaxEntries: entries, MaxListingBytes: listingBytes, PerFileBytes: perFile,
	}
}

func resourceLowPolicy(entries int) resourcebudget.Policy {
	return resourcePolicy(resourceMiB, 0, entries, resourceMiB)
}

func resourceNewWorkerPaths(t *testing.T) (string, string) {
	t.Helper()
	bin := os.Getenv("MYGOZIP_WORKER_BIN")
	if bin == "" {
		bin = filepath.Join(repoRoot(t), "tmp", "engine-resource-budget", "runtime-new", "bin", "engine-worker")
	}
	abs, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Skipf("resource budget runtime not built at %s; set MYGOZIP_WORKER_BIN", abs)
	}
	return abs, filepath.Dir(abs)
}

func resourceOldWorkerPaths(t *testing.T) (string, string) {
	t.Helper()
	bin := os.Getenv("MYGOZIP_OLD_WORKER_BIN")
	if bin == "" {
		bin = filepath.Join(repoRoot(t), "tmp", "engine-resource-budget", "runtime-old", "bin", "engine-worker")
	}
	abs, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Skipf("old worker runtime not built at %s; set MYGOZIP_OLD_WORKER_BIN", abs)
	}
	return abs, filepath.Dir(abs)
}

func resourceOpenEngine(t *testing.T, worker, moduleDir string, gates archive.StageGates, policy *resourcebudget.Policy) *Engine {
	t.Helper()
	e, err := OpenEngine(shortCtx(t), EngineOptions{WorkerPath: worker, ModuleDir: moduleDir, Gates: gates, RunPolicy: policy})
	if err != nil {
		t.Fatalf("OpenEngine: %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

func resourceOpenFakeEngine(t *testing.T, f *fakeSetup, policy *resourcebudget.Policy) *Engine {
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
	e, err := OpenEngine(shortCtx(t), EngineOptions{
		WorkerPath: f.workerPath, ModuleDir: f.moduleDir,
		Gates: archive.StageGates{archive.GateRead: true}, RunPolicy: policy,
	})
	if err != nil {
		t.Fatalf("OpenEngine fake: %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

func resourceTar(t *testing.T, name string, entries []plannerTarEntry) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	writePlannerTar(t, path, entries)
	return path
}

func resourceInputDir(t *testing.T, files map[string][]byte) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "in")
	for name, data := range files {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func resourceAssertDirEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("target %s is not empty after refused/failed run: %v", dir, names)
	}
}

func resourceTempDirs(t *testing.T, prefix string) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) {
			out[e.Name()] = true
		}
	}
	return out
}

func resourceAssertNoNewTempDirs(t *testing.T, prefix string, before map[string]bool) {
	t.Helper()
	for name := range resourceTempDirs(t, prefix) {
		if !before[name] {
			t.Fatalf("leftover private temp directory %q (prefix %q)", name, prefix)
		}
	}
}

func resourceFindWarning(result archive.RunResult, code string) bool {
	for _, w := range result.Warnings {
		if w.Code == code {
			return true
		}
	}
	return false
}

func TestResourceRunPolicyValidationCopyAndDefaultAuto(t *testing.T) {
	invalid := []*resourcebudget.Policy{
		{},
		{MaxRunBytes: resourceMiB, SharedBytes: resourceMiB / 2, MaxConcurrentRuns: 1, MaxEntries: 1, MaxListingBytes: resourceMiB},
		{MaxRunBytes: resourceMiB, SharedBytes: resourceMiB, MaxConcurrentRuns: 0, MaxEntries: 1, MaxListingBytes: resourceMiB},
		{MaxRunBytes: resourceMiB, SharedBytes: resourceMiB, MaxConcurrentRuns: 1, MaxEntries: 0, MaxListingBytes: resourceMiB},
		{MaxRunBytes: resourceMiB, SharedBytes: resourceMiB, MaxConcurrentRuns: 1, MaxEntries: 1, MaxListingBytes: resourceMiB, PerFileBytes: resourceMiB + 1},
	}
	for i, p := range invalid {
		_, err := OpenEngine(context.Background(), EngineOptions{WorkerPath: "/nonexistent/engine-worker", ModuleDir: "/nonexistent", RunPolicy: p})
		if err == nil {
			t.Fatalf("invalid explicit RunPolicy %d was accepted", i)
		}
		code, ok := ErrorCodeOf(err)
		if !ok || code != CodeInvalidRequest {
			t.Fatalf("invalid policy %d error = %v (code=%q ok=%v), want InvalidRequest", i, err, code, ok)
		}
	}

	defaultSetup, _ := newPagedSetup(t, "", 2, 1)
	e := resourceOpenFakeEngine(t, defaultSetup, nil)
	if e.runPolicy != resourcebudget.DefaultPolicy() {
		t.Fatalf("nil RunPolicy = %+v, want Auto defaults", e.runPolicy)
	}
	if e.stageLimits {
		t.Fatalf("a fake manifest without stageLimits was treated as enforcing stage limits")
	}
	listing, err := e.Inspect(shortCtx(t), archive.ArchiveRef{Path: resourceFakeArchivePath(t)}, archive.InspectOptions{})
	if err != nil || len(listing.Entries) != 2 {
		t.Fatalf("default Auto inspect = %d entries, err %v", len(listing.Entries), err)
	}

	// The explicit policy is copied at OpenEngine: mutating the caller's value
	// after open cannot lower the engine's fixed listing/run policy.
	policy := resourceLowPolicy(5)
	freezeSetup, _ := newPagedSetup(t, "", 3, 1)
	frozen := resourceOpenFakeEngine(t, freezeSetup, &policy)
	policy.MaxEntries = 1
	policy.MaxRunBytes = 2
	policy.SharedBytes = 2
	policy.MaxListingBytes = 1
	listing, err = frozen.Inspect(shortCtx(t), archive.ArchiveRef{Path: resourceFakeArchivePath(t)}, archive.InspectOptions{})
	if err != nil || len(listing.Entries) != 3 {
		t.Fatalf("engine did not freeze a copy of RunPolicy: entries=%d err=%v", len(listing.Entries), err)
	}
}

func resourceFakeArchivePath(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sample.7z")
	if err := os.WriteFile(path, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestResourceRunBudgetDerivations(t *testing.T) {
	auto := newRunBudget(resourcebudget.DefaultPolicy())
	if got := auto.ListingLimits(); got.MaxEntries != resourcebudget.DefaultMaxEntries || got.MaxBytes != resourcebudget.DefaultMaxListingBytes {
		t.Fatalf("Auto listing limits = %+v", got)
	}
	ex, err := auto.Extract()
	if err != nil {
		t.Fatal(err)
	}
	if ex.Main.TotalBytes != 32<<30 || ex.Verify.TotalBytes != 32<<30 || ex.Main.TotalBytes+ex.Verify.TotalBytes != 64<<30 {
		t.Fatalf("Auto extract split = %+v + %+v", ex.Main, ex.Verify)
	}
	cr, err := auto.Create(1000)
	if err != nil {
		t.Fatal(err)
	}
	wantArchive := (int64(64<<30) - 1000) / 2
	if cr.InputBytes != 1000 || cr.VerifyBytes != 1000 || cr.Archive.TotalBytes != wantArchive || cr.Snapshot.TotalBytes != wantArchive || cr.Verify.TotalBytes != 1000 {
		t.Fatalf("Auto create split = %+v", cr)
	}
	if cr.ReservedBytes != cr.VerifyBytes+2*cr.Archive.TotalBytes || cr.ReservedBytes > 64<<30 {
		t.Fatalf("Auto create reserved = %d", cr.ReservedBytes)
	}
	if cr.Archive.PerFileBytes != 0 || cr.Snapshot.PerFileBytes != 0 || cr.Verify.PerFileBytes != 0 {
		t.Fatalf("Auto per-file should stay zero: %+v", cr)
	}

	customPolicy := resourcePolicy(resourceMiB, 10000, 10, resourceMiB)
	custom := newRunBudget(customPolicy)
	if got := custom.Stage(500); got.TotalBytes != 500 || got.PerFileBytes != 500 {
		t.Fatalf("Stage clamp = %+v", got)
	}
	if got := custom.Stage(20000); got.TotalBytes != 20000 || got.PerFileBytes != 10000 {
		t.Fatalf("Stage per-file = %+v", got)
	}
	ex, err = custom.Extract()
	if err != nil {
		t.Fatal(err)
	}
	if ex.Main.TotalBytes != resourceMiB/2 || ex.Verify.TotalBytes != resourceMiB/2 || ex.Main.PerFileBytes != 10000 || ex.Verify.PerFileBytes != 10000 {
		t.Fatalf("custom extract split = %+v", ex)
	}
	cr, err = custom.Create(100)
	if err != nil {
		t.Fatal(err)
	}
	if cr.Archive.TotalBytes != (resourceMiB-100)/2 || cr.Archive.PerFileBytes != 10000 || cr.Snapshot.TotalBytes != (resourceMiB-100)/2 || cr.Snapshot.PerFileBytes != 0 || cr.Verify.TotalBytes != 100 || cr.Verify.PerFileBytes != 100 {
		t.Fatalf("custom create split = %+v", cr)
	}
	if cr.ReservedBytes != 100+2*((resourceMiB-100)/2) || cr.ReservedBytes > resourceMiB {
		t.Fatalf("custom create reserved = %d", cr.ReservedBytes)
	}

	odd := newRunBudget(resourcePolicy(1001, 0, 10, resourceMiB))
	ex, err = odd.Extract()
	if err != nil {
		t.Fatal(err)
	}
	if ex.Main.TotalBytes != 500 || ex.Verify.TotalBytes != 501 {
		t.Fatalf("odd extract split = %+v", ex)
	}
	cr, err = odd.Create(100)
	if err != nil {
		t.Fatal(err)
	}
	if cr.VerifyBytes != 100 || cr.Archive.TotalBytes != 450 || cr.Snapshot.TotalBytes != 450 || cr.ReservedBytes != 1000 || cr.ReservedBytes > 1001 {
		t.Fatalf("odd create split = %+v", cr)
	}

	// Create input boundaries are rejected before any stage is created.
	for _, input := range []int64{resourceMiB, resourceMiB - 1} {
		_, derr := custom.Create(input)
		if !errors.Is(derr, resourcebudget.ErrBudget) {
			t.Fatalf("Create(%d) error = %v, want ErrBudget", input, derr)
		}
		qe := quotaErrorFromBudget("run", "/public/target", derr)
		if qe.Code != CodeQuotaExceeded || !strings.Contains(qe.Message, "limit") || strings.Contains(qe.Message, "/public/target") {
			t.Fatalf("quota mapping = %+v", qe)
		}
	}
	if _, serr := resourcebudget.SumInputBytes([]int64{math.MaxInt64, 1}); !errors.Is(serr, resourcebudget.ErrInvalid) {
		t.Fatalf("sum overflow error = %v", serr)
	} else if qe := quotaErrorFromBudget("run", "", serr); qe.Code != CodeInvalidRequest {
		t.Fatalf("overflow classified as %s, want InvalidRequest for invalid budget input", qe.Code)
	}
	if pe := snapshotQuotaError(4096, 8192); pe.Code != CodeQuotaExceeded || !strings.Contains(pe.Message, "4096") || !strings.Contains(pe.Message, "8192") {
		t.Fatalf("snapshot quota error = %+v", pe)
	}

	// CleanupIncomplete is structured, never inferred from error text.
	ioErr := &Error{Code: CodeIO, Path: "/p", Message: "write failed"}
	if CleanupIncomplete(archive.RunResult{}, ioErr) {
		t.Fatalf("IO error without cleanup flag reported cleanup incomplete")
	}
	textOnly := &Error{Code: CodeIO, Path: "/p", Message: "staging cleanup failed"}
	if CleanupIncomplete(archive.RunResult{}, textOnly) {
		t.Fatalf("cleanup state was inferred from error text")
	}
	if !CleanupIncomplete(archive.RunResult{Warnings: []archive.Warning{{Code: warnCleanupFailed, Message: "cleanup failed"}}}, nil) {
		t.Fatalf("cleanupFailed warning not detected")
	}
	marked := markCleanupIncomplete(ioErr, "; staging cleanup failed")
	ee, ok := marked.(*Error)
	if !ok || ee.Code != CodeIO || !ee.CleanupIncomplete || !strings.Contains(ee.Message, "staging cleanup failed") {
		t.Fatalf("marked IO error = %#v", marked)
	}
	if !CleanupIncomplete(archive.RunResult{}, marked) || ioErr.CleanupIncomplete {
		t.Fatalf("markCleanupIncomplete mutated the original or helper missed the copy")
	}
	inv := markCleanupIncomplete(&Error{Code: CodeInvalidRequest, Path: "/p", Message: "bad request"}, "; staging cleanup failed")
	if invErr, ok := inv.(*Error); !ok || invErr.Code != CodeInvalidRequest || !invErr.CleanupIncomplete {
		t.Fatalf("InvalidRequest code was not preserved: %#v", inv)
	}
	cancelWrapped := markCleanupIncomplete(context.Canceled, "; private verification cleanup failed")
	if !errors.Is(cancelWrapped, context.Canceled) || !CleanupIncomplete(archive.RunResult{}, cancelWrapped) {
		t.Fatalf("wrapped cancellation lost identity/flag: %v", cancelWrapped)
	}
	plan := archive.OperationPlan{Operation: archive.OperationExtract}
	res, werr := writeInterrupted(context.Background(), plan, cancelWrapped)
	if werr != nil || res.Status != archive.RunCancelled || !resourceFindWarning(res, warnCleanupFailed) || !CleanupIncomplete(res, werr) {
		t.Fatalf("cancelled run with cleanup failure = %+v, %v", res, werr)
	}
}

func TestResourceOldWorkerReadsAndRefusesBudgetedWrites(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged writes are only implemented on macOS")
	}
	oldWorker, oldDir := resourceOldWorkerPaths(t)
	e := resourceOpenEngine(t, oldWorker, oldDir, publishWriteGates(), nil)
	if e.stageLimits {
		t.Fatalf("old worker without stageLimits feature was treated as enforcing stage limits")
	}
	if e.runPolicy != resourcebudget.DefaultPolicy() {
		t.Fatalf("old worker engine default policy = %+v", e.runPolicy)
	}
	ctx := shortCtx(t)
	tarPath := resourceTar(t, "small.tar", []plannerTarEntry{{name: "small.txt", data: "small old worker content"}})
	ref := publishRef(t, tarPath)

	testPlan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &ref})
	if err != nil {
		t.Fatalf("old worker Plan Test: %v", err)
	}
	testRes, err := e.Run(ctx, testPlan, archive.RunOptions{})
	if err != nil || testRes.Status != archive.RunCompleted || testRes.Files != 1 {
		t.Fatalf("old worker Test = %+v, %v", testRes, err)
	}
	extractTarget := t.TempDir()
	extractPlan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: extractTarget, Layout: archive.ExtractHere})
	if err != nil {
		t.Fatalf("old worker Plan Extract: %v", err)
	}
	_, err = e.Run(ctx, extractPlan, archive.RunOptions{})
	ee := requireCode(t, err, CodeUnsupported)
	if !strings.Contains(ee.Message, stageLimitsFeature) {
		t.Fatalf("old worker extract refusal = %+v", ee)
	}
	resourceAssertDirEmpty(t, extractTarget)

	inputDir := resourceInputDir(t, map[string][]byte{"a.txt": []byte("create me")})
	createTarget := t.TempDir()
	createPlan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inputDir}, TargetDir: createTarget, Format: archive.FormatTar})
	if err != nil {
		t.Fatalf("old worker Plan Create: %v", err)
	}
	_, err = e.Run(ctx, createPlan, archive.RunOptions{})
	ee = requireCode(t, err, CodeUnsupported)
	if !strings.Contains(ee.Message, stageLimitsFeature) {
		t.Fatalf("old worker create refusal = %+v", ee)
	}
	resourceAssertDirEmpty(t, createTarget)
	if CleanupIncomplete(archive.RunResult{}, err) {
		t.Fatalf("unsupported write refusal claimed cleanup was incomplete")
	}
	// Read-only operations must still work on the old worker after the refused
	// writes, and no limits field can have been sent to it.
	listing, ierr := e.Inspect(ctx, ref, archive.InspectOptions{})
	if ierr != nil || len(listing.Entries) != 1 || listing.Entries[0].Path != "small.txt" {
		t.Fatalf("old worker Inspect after refusals = %+v, %v", listing, ierr)
	}
	// A policy listing cap on an old legacy single-frame worker returns quota
	// without killing the old reader; a second inspect still works at the
	// protocol level and reports the same quota.
	quotaPolicy := resourceLowPolicy(1)
	quotaEngine := resourceOpenEngine(t, oldWorker, oldDir, publishWriteGates(), &quotaPolicy)
	two := resourceTar(t, "two.tar", []plannerTarEntry{{name: "a.txt", data: "a"}, {name: "b.txt", data: "b"}})
	twoRef := publishRef(t, two)
	out, qerr := quotaEngine.Inspect(ctx, twoRef, archive.InspectOptions{})
	requireCode(t, qerr, CodeQuotaExceeded)
	if len(out.Entries) != 0 {
		t.Fatalf("old worker legacy quota returned partial listing: %+v", out)
	}
	if _, again := quotaEngine.Inspect(ctx, twoRef, archive.InspectOptions{}); again == nil {
		t.Fatalf("second old worker quota inspect succeeded unexpectedly")
	} else {
		requireCode(t, again, CodeQuotaExceeded)
	}
}

func TestResourceRealExtractQuotaAndSuccess(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged writes are only implemented on macOS")
	}
	worker, moduleDir := resourceNewWorkerPaths(t)
	policy := resourceLowPolicy(1000)
	e := resourceOpenEngine(t, worker, moduleDir, publishWriteGates(), &policy)
	if !e.stageLimits {
		t.Fatalf("new worker did not advertise stageLimits")
	}
	ctx := shortCtx(t)

	t.Run("main stage over R/2 is QuotaExceeded with zero artifacts", func(t *testing.T) {
		big := strings.Repeat("x", 600*1024)
		tarPath := resourceTar(t, "big.tar", []plannerTarEntry{{name: "big.bin", data: big}})
		ref := publishRef(t, tarPath)
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractHere})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		requireCode(t, err, CodeQuotaExceeded)
		if res.Status != "" || len(res.Artifacts) != 0 || CleanupIncomplete(res, err) {
			t.Fatalf("quota extract result = %+v, err=%v", res, err)
		}
		resourceAssertDirEmpty(t, target)
	})

	t.Run("small extract under the same budget succeeds", func(t *testing.T) {
		tarPath := resourceTar(t, "small.tar", []plannerTarEntry{{name: "small.txt", data: "hello budget"}})
		ref := publishRef(t, tarPath)
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractHere})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err != nil || res.Status != archive.RunCompleted || len(res.Artifacts) != 1 {
			t.Fatalf("small extract = %+v, %v", res, err)
		}
		got, rerr := os.ReadFile(filepath.Join(target, "small.txt"))
		if rerr != nil || string(got) != "hello budget" {
			t.Fatalf("extracted content = %q, %v", got, rerr)
		}
		if CleanupIncomplete(res, err) {
			t.Fatalf("successful extract reported incomplete cleanup")
		}
		entries, rerr := os.ReadDir(target)
		if rerr != nil || len(entries) != 1 || entries[0].Name() != "small.txt" {
			t.Fatalf("target after small extract = %v, %v", entries, rerr)
		}
	})
}

func TestResourceExtractVerifyDecodeQuota(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged writes are only implemented on macOS")
	}
	worker, moduleDir := resourceNewWorkerPaths(t)
	policy := resourceLowPolicy(1000)
	e := resourceOpenEngine(t, worker, moduleDir, publishWriteGates(), &policy)
	ctx := shortCtx(t)
	tarPath := resourceTar(t, "small.tar", []plannerTarEntry{{name: "small.txt", data: "hello verify budget"}})
	ref := publishRef(t, tarPath)
	target := t.TempDir()
	plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractHere})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	state := e.planState(plan.PlanID)
	if state == nil {
		t.Fatalf("plan state missing")
	}
	approved, aerr := stagedApprovedEntries(state.guard, plan.Target.Name)
	if aerr != nil {
		t.Fatal(aerr)
	}
	entries := make([]ApprovedEntry, 0, len(approved))
	for _, entry := range approved {
		entries = append(entries, ApprovedEntry{Index: entry.Index, Path: entry.Path, Kind: entry.Kind, LinkTarget: entry.LinkTarget})
	}
	src, err := NewFileSource(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	before := resourceTempDirs(t, "mygozip-verify-")
	_, derr := e.decodeToPrivateStage(ctx, src, entries, &StageLimits{TotalBytes: 8}, e.listingLimits())
	requireCode(t, derr, CodeQuotaExceeded)
	resourceAssertNoNewTempDirs(t, "mygozip-verify-", before)
	resourceAssertDirEmpty(t, target)
}

func TestResourceRealCreateQuotaAndSuccess(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged writes are only implemented on macOS")
	}
	worker, moduleDir := resourceNewWorkerPaths(t)
	policy := resourceLowPolicy(1000)
	e := resourceOpenEngine(t, worker, moduleDir, publishWriteGates(), &policy)
	ctx := shortCtx(t)

	t.Run("input total at the run ceiling is rejected before writing", func(t *testing.T) {
		inputDir := resourceInputDir(t, map[string][]byte{"big.bin": bytes.Repeat([]byte("z"), int(resourceMiB))})
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inputDir}, TargetDir: target, Format: archive.FormatTar})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		requireCode(t, err, CodeQuotaExceeded)
		if res.Status != "" || len(res.Artifacts) != 0 || CleanupIncomplete(res, err) {
			t.Fatalf("input-too-large result = %+v, %v", res, err)
		}
		resourceAssertDirEmpty(t, target)
	})

	t.Run("archive peak V+2A rejects an incompressible tar", func(t *testing.T) {
		// R=1MiB, I=600KiB => V=600KiB and A=(R-V)/2=212KiB. The tar output
		// exceeds A even though the input itself fits below R.
		inputDir := resourceInputDir(t, map[string][]byte{"big.bin": bytes.Repeat([]byte("y"), 600*1024)})
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inputDir}, TargetDir: target, Format: archive.FormatTar})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		requireCode(t, err, CodeQuotaExceeded)
		if res.Status != "" || len(res.Artifacts) != 0 || CleanupIncomplete(res, err) {
			t.Fatalf("archive quota result = %+v, %v", res, err)
		}
		resourceAssertDirEmpty(t, target)
	})

	t.Run("small create fits archive, snapshot and verify", func(t *testing.T) {
		data := bytes.Repeat([]byte("k"), 16*1024)
		inputDir := resourceInputDir(t, map[string][]byte{"small.bin": data})
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inputDir}, TargetDir: target, Format: archive.FormatTar})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err != nil || res.Status != archive.RunCompleted || len(res.Artifacts) != 1 {
			t.Fatalf("small create = %+v, %v", res, err)
		}
		info, serr := os.Stat(res.Artifacts[0])
		if serr != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			t.Fatalf("created artifact = %v, %v", info, serr)
		}
		entries, rerr := os.ReadDir(target)
		if rerr != nil || len(entries) != 1 || entries[0].Name() != "in.tar" {
			t.Fatalf("target after create = %v, %v", entries, rerr)
		}
		if CleanupIncomplete(res, err) {
			t.Fatalf("successful create reported incomplete cleanup")
		}
	})

	t.Run("create input tree over MaxEntries is rejected before writing", func(t *testing.T) {
		smallPolicy := resourceLowPolicy(3)
		smallEngine := resourceOpenEngine(t, worker, moduleDir, publishWriteGates(), &smallPolicy)
		inputDir := resourceInputDir(t, map[string][]byte{
			"a.txt": []byte("a"), "b.txt": []byte("b"), "c.txt": []byte("c"), "d.txt": []byte("d"),
		})
		target := t.TempDir()
		plan, err := smallEngine.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inputDir}, TargetDir: target, Format: archive.FormatTar})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		res, err := smallEngine.Run(ctx, plan, archive.RunOptions{})
		ee := requireCode(t, err, CodeQuotaExceeded)
		if res.Status != "" || len(res.Artifacts) != 0 || !strings.Contains(ee.Message, "entry limit 3") {
			t.Fatalf("create entry quota = %+v, %v", res, ee)
		}
		resourceAssertDirEmpty(t, target)
	})
}

func TestResourceSnapshotCapAndDigest(t *testing.T) {
	_, root, stage := newWriteStageOnly(t)
	rel := writeRel(t, "archive.bin")
	data := bytes.Repeat([]byte("s"), 4096)
	if _, err := stage.Write(context.Background(), rel, bytes.NewReader(data)); err != nil {
		t.Fatalf("stage.Write: %v", err)
	}
	before := resourceTempDirs(t, "mygozip-verify-")
	_, _, _, err := snapshotStagedArchive(context.Background(), stage, rel, 1024)
	ee := requireCode(t, err, CodeQuotaExceeded)
	if !strings.Contains(ee.Message, "1024") || !strings.Contains(ee.Message, "4096") || strings.Contains(ee.Message, "archive.bin") {
		t.Fatalf("snapshot quota error = %+v", ee)
	}
	resourceAssertNoNewTempDirs(t, "mygozip-verify-", before)

	path, cleanup, digest, err := snapshotStagedArchive(context.Background(), stage, rel, 4096)
	if err != nil {
		t.Fatalf("snapshot within cap: %v", err)
	}
	if digest.Size != int64(len(data)) || path == "" {
		t.Fatalf("snapshot digest/path = %+v %q", digest, path)
	}
	if cerr := cleanup(); cerr != nil {
		t.Fatalf("snapshot cleanup: %v", cerr)
	}
	resourceAssertNoNewTempDirs(t, "mygozip-verify-", before)
	_ = root
}

func TestResourceCleanupIncompleteStructured(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged writes are only implemented on macOS")
	}
	worker, moduleDir := resourceNewWorkerPaths(t)
	policy := resourceLowPolicy(1000)
	e := resourceOpenEngine(t, worker, moduleDir, publishWriteGates(), &policy)
	ctx := shortCtx(t)

	t.Run("extract success with staging cleanup failure carries warning helper", func(t *testing.T) {
		cleanupStageHook = func(root *safefs.Root, stage *safefs.Stage) error {
			if err := cleanupStage(root, stage); err != nil {
				return err
			}
			return errors.New("injected staging cleanup failure")
		}
		t.Cleanup(func() { cleanupStageHook = nil })
		tarPath := resourceTar(t, "small.tar", []plannerTarEntry{{name: "small.txt", data: "cleanup ok"}})
		ref := publishRef(t, tarPath)
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractHere})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err != nil || res.Status != archive.RunCompleted || len(res.Artifacts) != 1 {
			t.Fatalf("extract with cleanup warning = %+v, %v", res, err)
		}
		if !resourceFindWarning(res, warnCleanupFailed) || !CleanupIncomplete(res, err) {
			t.Fatalf("cleanupFailed warning/helper missing: %+v", res)
		}
		entries, _ := os.ReadDir(target)
		if len(entries) != 1 || entries[0].Name() != "small.txt" {
			t.Fatalf("target after extract cleanup warning = %v", entries)
		}
	})

	t.Run("extract quota error with staging cleanup failure keeps QuotaExceeded and flags", func(t *testing.T) {
		cleanupStageHook = func(root *safefs.Root, stage *safefs.Stage) error {
			if err := cleanupStage(root, stage); err != nil {
				return err
			}
			return errors.New("injected staging cleanup failure")
		}
		t.Cleanup(func() { cleanupStageHook = nil })
		tarPath := resourceTar(t, "big.tar", []plannerTarEntry{{name: "big.bin", data: strings.Repeat("q", 600*1024)}})
		ref := publishRef(t, tarPath)
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractHere})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		ee := requireCode(t, err, CodeQuotaExceeded)
		if !ee.CleanupIncomplete || !CleanupIncomplete(res, err) || !strings.Contains(ee.Message, "staging cleanup failed") {
			t.Fatalf("quota+cleanup error lost structure: %+v", ee)
		}
		resourceAssertDirEmpty(t, target)
	})

	t.Run("create success with staging cleanup failure carries warning helper", func(t *testing.T) {
		cleanupStageHook = func(root *safefs.Root, stage *safefs.Stage) error {
			if err := cleanupStage(root, stage); err != nil {
				return err
			}
			return errors.New("injected staging cleanup failure")
		}
		t.Cleanup(func() { cleanupStageHook = nil })
		inputDir := resourceInputDir(t, map[string][]byte{"a.txt": []byte("create cleanup")})
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inputDir}, TargetDir: target, Format: archive.FormatTar})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err != nil || res.Status != archive.RunCompleted || len(res.Artifacts) != 1 || !resourceFindWarning(res, warnCleanupFailed) || !CleanupIncomplete(res, err) {
			t.Fatalf("create with cleanup warning = %+v, %v", res, err)
		}
	})

	t.Run("create snapshot cleanup failure is IO with flag and no publish", func(t *testing.T) {
		removeSnapshotDirHook = func(path string) error {
			if err := os.RemoveAll(path); err != nil {
				return err
			}
			return errors.New("injected snapshot cleanup failure")
		}
		t.Cleanup(func() { removeSnapshotDirHook = nil })
		inputDir := resourceInputDir(t, map[string][]byte{"a.txt": []byte("snapshot cleanup")})
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inputDir}, TargetDir: target, Format: archive.FormatTar})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		before := resourceTempDirs(t, "mygozip-verify-")
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		ee := requireCode(t, err, CodeIO)
		if !ee.CleanupIncomplete || !CleanupIncomplete(res, err) {
			t.Fatalf("snapshot cleanup failure flag missing: %+v", ee)
		}
		resourceAssertDirEmpty(t, target)
		resourceAssertNoNewTempDirs(t, "mygozip-verify-", before)
	})

	t.Run("private verify cleanup failure is IO with flag and no publish", func(t *testing.T) {
		removeVerifyRootDirHook = func(path string) error {
			if err := os.RemoveAll(path); err != nil {
				return err
			}
			return errors.New("injected verify cleanup failure")
		}
		t.Cleanup(func() { removeVerifyRootDirHook = nil })
		tarPath := resourceTar(t, "small.tar", []plannerTarEntry{{name: "small.txt", data: "verify cleanup"}})
		ref := publishRef(t, tarPath)
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractHere})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		before := resourceTempDirs(t, "mygozip-verify-")
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		ee := requireCode(t, err, CodeIO)
		if !ee.CleanupIncomplete || !CleanupIncomplete(res, err) {
			t.Fatalf("verify cleanup failure flag missing: %+v", ee)
		}
		resourceAssertDirEmpty(t, target)
		resourceAssertNoNewTempDirs(t, "mygozip-verify-", before)
	})
}

func TestResourceCanceledRunLeavesNoArtifacts(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged writes are only implemented on macOS")
	}
	worker, moduleDir := resourceNewWorkerPaths(t)
	policy := resourceLowPolicy(1000)
	e := resourceOpenEngine(t, worker, moduleDir, publishWriteGates(), &policy)
	ctx := shortCtx(t)
	tarPath := resourceTar(t, "small.tar", []plannerTarEntry{{name: "small.txt", data: "cancel me"}})
	ref := publishRef(t, tarPath)
	target := t.TempDir()
	plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractHere})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	res, err := e.Run(canceled, plan, archive.RunOptions{})
	if err != nil || res.Status != archive.RunCancelled || len(res.Artifacts) != 0 || CleanupIncomplete(res, err) {
		t.Fatalf("canceled extract = %+v, %v", res, err)
	}
	resourceAssertDirEmpty(t, target)

	inputDir := resourceInputDir(t, map[string][]byte{"a.txt": []byte("cancel create")})
	createTarget := t.TempDir()
	createPlan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inputDir}, TargetDir: createTarget, Format: archive.FormatTar})
	if err != nil {
		t.Fatalf("Plan create: %v", err)
	}
	createCanceled, createCancel := context.WithCancel(ctx)
	createCancel()
	res, err = e.Run(createCanceled, createPlan, archive.RunOptions{})
	if err != nil || res.Status != archive.RunCancelled || len(res.Artifacts) != 0 {
		t.Fatalf("canceled create = %+v, %v", res, err)
	}
	resourceAssertDirEmpty(t, createTarget)
}

func TestResourceWriteGateStillRefusesWithoutBudgetWork(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged writes are only implemented on macOS")
	}
	worker, moduleDir := resourceNewWorkerPaths(t)
	policy := resourceLowPolicy(1000)
	readOnly := resourceOpenEngine(t, worker, moduleDir, archive.StageGates{archive.GateRead: true}, &policy)
	ctx := shortCtx(t)
	tarPath := resourceTar(t, "small.tar", []plannerTarEntry{{name: "small.txt", data: "gate"}})
	ref := publishRef(t, tarPath)
	target := t.TempDir()
	plan, err := readOnly.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractHere})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	_, err = readOnly.Run(ctx, plan, archive.RunOptions{})
	requireCode(t, err, CodeUnsupported)
	resourceAssertDirEmpty(t, target)
}

func TestResourceListingQuotaPaths(t *testing.T) {
	policy := resourceLowPolicy(3)
	ctx := shortCtx(t)

	t.Run("paged Engine.Inspect rejects without partial and cancels cooperatively", func(t *testing.T) {
		f, _ := newPagedSetup(t, "cancel-ack", 5, 5)
		e := resourceOpenFakeEngine(t, f, &policy)
		out, err := e.Inspect(ctx, archive.ArchiveRef{Path: resourceFakeArchivePath(t)}, archive.InspectOptions{})
		requireCode(t, err, CodeQuotaExceeded)
		if len(out.Entries) != 0 || out.Format != "" {
			t.Fatalf("quota inspect returned partial listing: %+v", out)
		}
		if _, cerr := e.client.CapabilitiesRaw(ctx); cerr != nil {
			t.Fatalf("worker was not reusable after cooperative paged quota cancel: %v", cerr)
		}
	})

	t.Run("paged quota cancel grace kills an uncooperative worker", func(t *testing.T) {
		f, _ := newPagedSetup(t, "cancel-hang", 5, 5)
		e := resourceOpenFakeEngine(t, f, &policy)
		e.client.cancelGrace = 60 * time.Millisecond
		start := time.Now()
		_, err := e.Inspect(ctx, archive.ArchiveRef{Path: resourceFakeArchivePath(t)}, archive.InspectOptions{})
		ee := requireCode(t, err, CodeQuotaExceeded)
		if !ee.Killed {
			t.Fatalf("uncooperative worker kill was not reported: %+v", ee)
		}
		select {
		case <-e.client.waitDone:
		default:
			t.Fatalf("worker was not reaped after quota grace kill")
		}
		if elapsed := time.Since(start); elapsed > 3*time.Second {
			t.Fatalf("quota kill waited too long: %v", elapsed)
		}
	})

	t.Run("legacy single-frame quota rejects without killing the worker", func(t *testing.T) {
		f := newFakeSetup(t, "paged")
		f.scenario.Archive = &archiveWire{Format: "7z", ItemCount: 5, Items: []archiveItemWire{
			{Index: 0, Path: "a"}, {Index: 1, Path: "b"}, {Index: 2, Path: "c"}, {Index: 3, Path: "d"}, {Index: 4, Path: "e"},
		}}
		f.scenario.Paged = &pagedScenario{Variant: "legacy"}
		e := resourceOpenFakeEngine(t, f, &policy)
		out, err := e.Inspect(ctx, archive.ArchiveRef{Path: resourceFakeArchivePath(t)}, archive.InspectOptions{})
		requireCode(t, err, CodeQuotaExceeded)
		if len(out.Entries) != 0 || out.Format != "" {
			t.Fatalf("legacy quota inspect returned partial listing: %+v", out)
		}
		if _, cerr := e.client.CapabilitiesRaw(ctx); cerr != nil {
			t.Fatalf("worker was not reusable after legacy quota refusal: %v", cerr)
		}
	})

	t.Run("listing byte estimate quota rejects over 1 MiB with no partial", func(t *testing.T) {
		bytePolicy := resourcePolicy(resourceMiB, 0, 500000, resourceMiB)
		f, _ := newPagedSetup(t, "cancel-ack", 1700, 1700)
		e := resourceOpenFakeEngine(t, f, &bytePolicy)
		out, err := e.Inspect(ctx, archive.ArchiveRef{Path: resourceFakeArchivePath(t)}, archive.InspectOptions{})
		ee := requireCode(t, err, CodeQuotaExceeded)
		if len(out.Entries) != 0 || out.Format != "" {
			t.Fatalf("byte-quota inspect returned partial listing: %+v", out)
		}
		if !strings.Contains(ee.Message, "estimated byte limit") {
			t.Fatalf("byte quota error = %+v", ee)
		}
		if _, cerr := e.client.CapabilitiesRaw(ctx); cerr != nil {
			t.Fatalf("worker was not reusable after byte quota cancel: %v", cerr)
		}
	})

	t.Run("Plan test and extract reject a listing over MaxEntries and store no plan", func(t *testing.T) {
		f, _ := newPagedSetup(t, "cancel-ack", 5, 5)
		e := resourceOpenFakeEngine(t, f, &policy)
		source := resourceFakeArchivePath(t)
		ref := publishRef(t, source)
		if _, err := e.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &ref}); err == nil {
			t.Fatalf("Plan test accepted an over-limit listing")
		} else {
			requireCode(t, err, CodeQuotaExceeded)
		}
		if _, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: t.TempDir(), Layout: archive.ExtractHere}); err == nil {
			t.Fatalf("Plan extract accepted an over-limit listing")
		} else {
			requireCode(t, err, CodeQuotaExceeded)
		}
		if len(e.plans) != 0 {
			t.Fatalf("quota-refused Plan stored %d plan states", len(e.plans))
		}
	})

	t.Run("raw paged and legacy inspectRawLimited reject with no partial", func(t *testing.T) {
		limits := resourcebudget.ListingLimits{MaxEntries: 3, MaxBytes: resourceMiB}
		f, _ := newPagedSetup(t, "cancel-ack", 5, 5)
		c := f.start(t)
		if _, err := c.Hello(ctx); err != nil {
			t.Fatalf("Hello: %v", err)
		}
		src := sampleInspectSource(t)
		raw, err := c.inspectRawLimited(ctx, src, &limits)
		requireCode(t, err, CodeQuotaExceeded)
		if len(raw.Items) != 0 || len(raw.Listing.Items) != 0 || raw.Listing.Format != "" {
			t.Fatalf("raw paged quota returned partial: %+v", raw)
		}
		if _, cerr := c.CapabilitiesRaw(ctx); cerr != nil {
			t.Fatalf("paged raw worker not reusable: %v", cerr)
		}

		legacy := newFakeSetup(t, "paged")
		legacy.scenario.Archive = &archiveWire{Format: "7z", ItemCount: 5, Items: []archiveItemWire{
			{Index: 0, Path: "a"}, {Index: 1, Path: "b"}, {Index: 2, Path: "c"}, {Index: 3, Path: "d"}, {Index: 4, Path: "e"},
		}}
		legacy.scenario.Paged = &pagedScenario{Variant: "legacy"}
		lc := legacy.start(t)
		if _, err := lc.Hello(ctx); err != nil {
			t.Fatalf("legacy Hello: %v", err)
		}
		raw, err = lc.inspectRawLimited(ctx, sampleInspectSource(t), &limits)
		requireCode(t, err, CodeQuotaExceeded)
		if len(raw.Items) != 0 || len(raw.Listing.Items) != 0 || raw.Listing.Format != "" {
			t.Fatalf("raw legacy quota returned partial: %+v", raw)
		}
		if _, cerr := lc.CapabilitiesRaw(ctx); cerr != nil {
			t.Fatalf("legacy raw worker not reusable: %v", cerr)
		}
	})

	t.Run("real paged worker inspect quota cancels without partial and stays usable", func(t *testing.T) {
		if !stagedWriteSupported() {
			t.Skip("staged writes are only implemented on macOS")
		}
		worker, moduleDir := resourceNewWorkerPaths(t)
		p := resourceLowPolicy(1)
		re := resourceOpenEngine(t, worker, moduleDir, publishWriteGates(), &p)
		two := resourceTar(t, "two.tar", []plannerTarEntry{{name: "a.txt", data: "a"}, {name: "b.txt", data: "b"}})
		ref := publishRef(t, two)
		out, err := re.Inspect(ctx, ref, archive.InspectOptions{})
		requireCode(t, err, CodeQuotaExceeded)
		if len(out.Entries) != 0 || out.Format != "" {
			t.Fatalf("real paged quota returned partial listing: %+v", out)
		}
		if _, again := re.Inspect(ctx, ref, archive.InspectOptions{}); again == nil {
			t.Fatalf("second real worker quota inspect succeeded unexpectedly")
		} else {
			requireCode(t, again, CodeQuotaExceeded)
		}
	})
}

func TestResourceHashPlanAndRunAreNotListingMetered(t *testing.T) {
	worker, moduleDir := resourceNewWorkerPaths(t)
	policy := resourceLowPolicy(1)
	e := resourceOpenEngine(t, worker, moduleDir, archive.StageGates{archive.GateHash: true}, &policy)
	ctx := shortCtx(t)
	inputDir := resourceInputDir(t, map[string][]byte{"a.txt": []byte("a"), "b.txt": []byte("b"), "c.txt": []byte("c")})
	plan, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationHash, Inputs: []string{inputDir},
		Hash: &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}, Recursive: true},
	})
	if err != nil {
		t.Fatalf("Plan hash under MaxEntries=1: %v", err)
	}
	res, err := e.Run(ctx, plan, archive.RunOptions{})
	if err != nil || res.Status != archive.RunCompleted || len(res.Hashes) != 3 {
		t.Fatalf("hash run under MaxEntries=1 = %+v, %v", res, err)
	}
}
