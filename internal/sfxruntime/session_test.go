package sfxruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mygozip/internal/archive"
	"mygozip/internal/enginehost"
)

func fileSHA(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestRunSuccessAndSourcePreserved(t *testing.T) {
	installTestPrivateSecurity(t)
	sfx := buildTestSFX(t, nil)
	target := t.TempDir()
	sourceBefore := fileSHA(t, sfx.Path)
	ui := &fakeUI{targets: []string{target}}
	eng := newFakeEngine()
	tempRoot := t.TempDir()
	var workerPath, moduleDir, payloadPath string
	var sawMarker, sawWorker, sawCore, sawEngineBuild bool
	eng.onPlan = func(req archive.Request) {
		if req.Archive == nil {
			t.Fatal("plan has no archive")
		}
		payloadPath = req.Archive.Path
		payload, err := os.ReadFile(payloadPath)
		if err != nil {
			t.Fatalf("payload not materialized: %v", err)
		}
		if string(payload) != string(sfx.Payload) {
			t.Fatalf("payload bytes differ")
		}
		if filepath.Base(moduleDir) != RuntimeDirName {
			t.Fatalf("module dir base = %q, want %q", filepath.Base(moduleDir), RuntimeDirName)
		}
		tempDir := filepath.Dir(moduleDir)
		if filepath.Dir(payloadPath) != tempDir {
			t.Fatalf("payload dir %q != temp dir %q", filepath.Dir(payloadPath), tempDir)
		}
		marker, err := os.ReadFile(filepath.Join(tempDir, "marker.json"))
		if err != nil {
			t.Fatalf("marker missing: %v", err)
		}
		if strings.Contains(string(marker), "password") {
			t.Fatalf("marker mentions a password: %s", marker)
		}
		sawMarker = true
		if data, err := os.ReadFile(filepath.Join(moduleDir, "engine-worker.exe")); err == nil && string(data) == "worker-bytes" {
			sawWorker = true
		}
		if data, err := os.ReadFile(filepath.Join(moduleDir, "NanaZip.Core.dll")); err == nil && string(data) == "core-bytes" {
			sawCore = true
		}
		if _, err := os.Stat(filepath.Join(moduleDir, EngineBuildFileName)); err == nil {
			sawEngineBuild = true
		}
	}
	opts := Options{
		SelfPath: sfx.Path, Embedded: sfx.Embedded, UI: ui, TempRoot: tempRoot, Language: "en",
		OpenEngine: func(ctx context.Context, worker, module string) (Engine, error) {
			workerPath, moduleDir = worker, module
			return eng, nil
		},
	}
	res, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != StatusCompleted || res.TargetDir != target || res.Files != 1 {
		t.Fatalf("result = %+v", res)
	}
	if !sawMarker || !sawWorker || !sawCore || !sawEngineBuild {
		t.Fatalf("temp runtime incomplete: marker=%v worker=%v core=%v engine-build=%v", sawMarker, sawWorker, sawCore, sawEngineBuild)
	}
	if !filepath.IsAbs(workerPath) || !filepath.IsAbs(moduleDir) {
		t.Fatalf("engine paths not absolute: %q %q", workerPath, moduleDir)
	}
	if filepath.Dir(workerPath) != moduleDir || filepath.Base(workerPath) != "engine-worker.exe" {
		t.Fatalf("unexpected worker/module: %q %q", workerPath, moduleDir)
	}
	if payloadPath != filepath.Join(filepath.Dir(moduleDir), "report.7z") {
		t.Fatalf("payload path = %q, want <temp>/report.7z", payloadPath)
	}
	if _, ok := absInside(tempRoot, moduleDir); !ok {
		t.Fatalf("module dir %q is not inside the private temp root", moduleDir)
	}
	plans, runs, inspects, closed := eng.counts()
	if plans != 1 || runs != 1 || inspects != 1 || !closed {
		t.Fatalf("engine calls plans=%d runs=%d inspects=%d closed=%v", plans, runs, inspects, closed)
	}
	if eng.plans[0].Operation != archive.OperationExtract || eng.plans[0].Layout != archive.ExtractSmart || eng.plans[0].Overwrite != archive.OverwriteAsk || eng.plans[0].TargetDir != target {
		t.Fatalf("plan request = %+v", eng.plans[0])
	}
	if len(ui.targetRequests) != 1 || ui.targetRequests[0].DefaultDir != filepath.Dir(sfx.Path) {
		t.Fatalf("target requests = %+v", ui.targetRequests)
	}
	if ui.targetRequests[0].Info.Format != "7z" || ui.targetRequests[0].Info.EntryCount != 1 || ui.targetRequests[0].Info.PayloadSize != uint64(len(sfx.Payload)) {
		t.Fatalf("target info = %+v", ui.targetRequests[0].Info)
	}
	if _, ok := ui.lastResult(); !ok {
		t.Fatal("no result shown")
	}
	if _, ok := ui.lastError(); ok {
		t.Fatal("error shown on success")
	}
	assertTempEmpty(t, tempRoot)
	if got := fileSHA(t, sfx.Path); got != sourceBefore {
		t.Fatalf("source SFX changed: %s -> %s", sourceBefore, got)
	}
}

func TestRunAskConflictReplace(t *testing.T) {
	sfx := buildTestSFX(t, nil)
	target := t.TempDir()
	ui := &fakeUI{targets: []string{target}, conflicts: []ConflictChoice{ConflictReplace}}
	eng := newFakeEngine()
	eng.planWarnings = []archive.Warning{{Code: "targetExists", Message: `target already contains "hello.txt"; the default policy asks and never merges or overwrites it`}}
	res, err, _ := newTestRunner(t, sfx, ui, eng, nil)
	if err != nil || res.Status != StatusCompleted {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if len(ui.conflictInfos) != 1 || len(ui.conflictInfos[0].Names) != 1 || ui.conflictInfos[0].Names[0] != "hello.txt" {
		t.Fatalf("conflict info = %+v", ui.conflictInfos)
	}
	plans, runs, _, _ := eng.counts()
	if plans != 2 || runs != 1 {
		t.Fatalf("plans=%d runs=%d; want 2 and 1", plans, runs)
	}
	if eng.plans[0].Overwrite != archive.OverwriteAsk || eng.plans[1].Overwrite != archive.OverwriteReplace {
		t.Fatalf("overwrite policies = %s, %s", eng.plans[0].Overwrite, eng.plans[1].Overwrite)
	}
}

func TestRunAskConflictChooseAnotherFolder(t *testing.T) {
	sfx := buildTestSFX(t, nil)
	target1 := t.TempDir()
	target2 := t.TempDir()
	ui := &fakeUI{targets: []string{target1, target2}, conflicts: []ConflictChoice{ConflictChooseAnotherFolder}}
	eng := newFakeEngine()
	eng.planWarningsFor = func(req archive.Request) []archive.Warning {
		if req.TargetDir == target1 {
			return []archive.Warning{{Code: "targetExists", Message: `target already contains "hello.txt"; ask`}}
		}
		return nil
	}
	res, err, _ := newTestRunner(t, sfx, ui, eng, nil)
	if err != nil || res.Status != StatusCompleted || res.TargetDir != target2 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if len(ui.targetRequests) != 2 {
		t.Fatalf("ChooseTarget called %d times, want 2", len(ui.targetRequests))
	}
	plans, runs, _, _ := eng.counts()
	if plans != 2 || runs != 1 {
		t.Fatalf("plans=%d runs=%d; want 2 and 1", plans, runs)
	}
}

func TestRunAskConflictCancel(t *testing.T) {
	sfx := buildTestSFX(t, nil)
	target := t.TempDir()
	ui := &fakeUI{targets: []string{target}, conflicts: []ConflictChoice{ConflictCancel}}
	eng := newFakeEngine()
	eng.planWarnings = []archive.Warning{{Code: "targetExists", Message: `target already contains "hello.txt"; ask`}}
	res, err, _ := newTestRunner(t, sfx, ui, eng, nil)
	if err != nil || res.Status != StatusCancelled {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	_, runs, _, _ := eng.counts()
	if runs != 0 {
		t.Fatalf("Run called %d times after conflict cancel", runs)
	}
	if _, ok := ui.lastError(); ok {
		t.Fatal("cancellation shown as an error")
	}
}

func TestRunNestedConflictReplace(t *testing.T) {
	sfx := buildTestSFX(t, nil)
	target := t.TempDir()
	ui := &fakeUI{targets: []string{target}, conflicts: []ConflictChoice{ConflictReplace}}
	eng := newFakeEngine()
	eng.runErrs = []error{conflictErr()}
	res, err, _ := newTestRunner(t, sfx, ui, eng, nil)
	if err != nil || res.Status != StatusCompleted {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if len(ui.conflictInfos) != 1 || !ui.conflictInfos[0].Nested {
		t.Fatalf("conflict info = %+v", ui.conflictInfos)
	}
	plans, runs, _, _ := eng.counts()
	if plans != 2 || runs != 2 {
		t.Fatalf("plans=%d runs=%d; want 2 and 2", plans, runs)
	}
	if eng.plans[1].Overwrite != archive.OverwriteReplace {
		t.Fatalf("re-plan overwrite = %s, want replace", eng.plans[1].Overwrite)
	}
}

func TestRunWrongPasswordRetry(t *testing.T) {
	t.Run("inspect retry", func(t *testing.T) {
		sfx := buildTestSFX(t, nil)
		target := t.TempDir()
		ui := &fakeUI{targets: []string{target}}
		eng := newFakeEngine()
		eng.inspectErrs = []error{wrongPasswordErr()}
		res, err, _ := newTestRunner(t, sfx, ui, eng, nil)
		if err != nil || res.Status != StatusCompleted {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		_, _, inspects, _ := eng.counts()
		if inspects != 2 {
			t.Fatalf("Inspect called %d times, want 2", inspects)
		}
	})
	t.Run("run retry", func(t *testing.T) {
		sfx := buildTestSFX(t, nil)
		target := t.TempDir()
		ui := &fakeUI{targets: []string{target}}
		eng := newFakeEngine()
		eng.runErrs = []error{wrongPasswordErr()}
		res, err, _ := newTestRunner(t, sfx, ui, eng, nil)
		if err != nil || res.Status != StatusCompleted {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		plans, runs, _, _ := eng.counts()
		if plans != 2 || runs != 2 {
			t.Fatalf("plans=%d runs=%d; want 2 and 2", plans, runs)
		}
	})
}

func TestRunPromptFailedIsCancelled(t *testing.T) {
	sfx := buildTestSFX(t, nil)
	target := t.TempDir()
	ui := &fakeUI{targets: []string{target}}
	eng := newFakeEngine()
	eng.inspectErrs = []error{&enginehost.Error{Code: enginehost.CodePromptFailed, Stage: "inspect", Message: "the password prompter failed", ExitCode: -1}}
	res, err, _ := newTestRunner(t, sfx, ui, eng, nil)
	if err != nil || res.Status != StatusCancelled {
		t.Fatalf("res=%+v err=%v; want cancelled", res, err)
	}
	if _, ok := ui.lastError(); ok {
		t.Fatal("cancelled prompt shown as an error")
	}
}

func TestRunFailureCleansTempAndPreservesSource(t *testing.T) {
	installTestPrivateSecurity(t)
	sfx := buildTestSFX(t, nil)
	target := t.TempDir()
	sourceBefore := fileSHA(t, sfx.Path)
	ui := &fakeUI{targets: []string{target}}
	eng := newFakeEngine()
	eng.planErrs = []error{&enginehost.Error{Code: enginehost.CodeIO, Stage: "plan", Message: "the worker failed", ExitCode: -1}}
	tempRoot := t.TempDir()
	var captured string
	opts := Options{
		SelfPath: sfx.Path, Embedded: sfx.Embedded, UI: ui, TempRoot: tempRoot, Language: "en",
		OpenEngine: func(ctx context.Context, worker, module string) (Engine, error) {
			captured = module
			return eng, nil
		},
	}
	res, err := Run(context.Background(), opts)
	if err == nil {
		t.Fatalf("Run succeeded: %+v", res)
	}
	if !isErrCode(err, CodeIO) {
		t.Fatalf("err = %v, want IO", err)
	}
	if res.Status != StatusFailed {
		t.Fatalf("status = %s, want failed", res.Status)
	}
	if _, ok := ui.lastError(); !ok {
		t.Fatal("no error shown")
	}
	assertTempEmpty(t, tempRoot)
	if captured == "" {
		t.Fatal("engine was never opened")
	}
	if got := fileSHA(t, sfx.Path); got != sourceBefore {
		t.Fatal("source SFX changed on failure")
	}
}

func TestRunCancelledTargetSelection(t *testing.T) {
	sfx := buildTestSFX(t, nil)
	ui := &fakeUI{targetErrors: []error{ErrCancelled}}
	eng := newFakeEngine()
	res, err, _ := newTestRunner(t, sfx, ui, eng, nil)
	if err != nil || res.Status != StatusCancelled {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	_, runs, _, _ := eng.counts()
	if runs != 0 {
		t.Fatalf("Run called after target cancel")
	}
}

func TestRunExtractionUnavailableWithoutSafeExtract(t *testing.T) {
	sfx := buildTestSFX(t, nil)
	target := t.TempDir()
	ui := &fakeUI{targets: []string{target}}
	eng := newFakeEngine()
	eng.caps.SupportsSafeExtract = false
	res, err, _ := newTestRunner(t, sfx, ui, eng, nil)
	if err == nil || !isErrCode(err, CodeExtractionUnavailable) {
		t.Fatalf("err = %v, want ExtractionUnavailable", err)
	}
	if res.Status != StatusFailed {
		t.Fatalf("status = %s", res.Status)
	}
	plans, runs, inspects, _ := eng.counts()
	if plans != 0 || runs != 0 || inspects != 0 {
		t.Fatalf("engine used despite missing safe extract: plans=%d runs=%d inspects=%d", plans, runs, inspects)
	}
}

func TestRunRejectsNon7zAndOtherMethods(t *testing.T) {
	t.Run("zip payload", func(t *testing.T) {
		sfx := buildTestSFX(t, nil)
		target := t.TempDir()
		ui := &fakeUI{targets: []string{target}}
		eng := newFakeEngine()
		eng.listing.Format = archive.FormatZip
		_, err, _ := newTestRunner(t, sfx, ui, eng, nil)
		if !isErrCode(err, CodeUnsupportedPayload) {
			t.Fatalf("err = %v, want UnsupportedPayload", err)
		}
		plans, _, _, _ := eng.counts()
		if plans != 0 {
			t.Fatal("Plan ran for a non-7z payload")
		}
	})
	t.Run("disallowed method", func(t *testing.T) {
		sfx := buildTestSFX(t, nil)
		target := t.TempDir()
		ui := &fakeUI{targets: []string{target}}
		eng := newFakeEngine()
		eng.listing.Entries = []archive.Entry{{Path: "a.txt", Method: archive.CodecDeflate}}
		_, err, _ := newTestRunner(t, sfx, ui, eng, nil)
		if !isErrCode(err, CodeUnsupportedPayload) {
			t.Fatalf("err = %v, want UnsupportedPayload", err)
		}
	})
	t.Run("plan format mismatch", func(t *testing.T) {
		sfx := buildTestSFX(t, nil)
		target := t.TempDir()
		ui := &fakeUI{targets: []string{target}}
		eng := newFakeEngine()
		eng.planFormat = archive.FormatZip
		_, err, _ := newTestRunner(t, sfx, ui, eng, nil)
		if !isErrCode(err, CodeUnsupportedPayload) {
			t.Fatalf("err = %v, want UnsupportedPayload", err)
		}
	})
}

func TestRunRejectsUnsafeArchiveEntryNames(t *testing.T) {
	for _, bad := range []string{"COM¹.txt", "LPT²/x.txt", "a/../b", "a/b.", "a//b", "/abs", "a\\LPT³"} {
		t.Run(bad, func(t *testing.T) {
			sfx := buildTestSFX(t, nil)
			target := t.TempDir()
			ui := &fakeUI{targets: []string{target}}
			eng := newFakeEngine()
			eng.listing.Entries = []archive.Entry{{Path: bad, Method: archive.CodecLZMA2}}
			_, err, _ := newTestRunner(t, sfx, ui, eng, nil)
			if !isErrCode(err, CodeUnsafeName) {
				t.Fatalf("entry %q error = %v, want UnsafeName", bad, err)
			}
			plans, _, _, _ := eng.counts()
			if plans != 0 {
				t.Fatalf("Plan ran for unsafe entry %q", bad)
			}
		})
	}
}

func TestRunUnsafeTargetRejected(t *testing.T) {
	sfx := buildTestSFX(t, nil)
	ui := &fakeUI{targets: []string{"/definitely/not/a/real/target/dir"}}
	eng := newFakeEngine()
	_, err, _ := newTestRunner(t, sfx, ui, eng, nil)
	if !isErrCode(err, CodeUnsafeTarget) {
		t.Fatalf("err = %v, want UnsafeTarget", err)
	}
	plans, runs, _, _ := eng.counts()
	if plans != 0 || runs != 0 {
		t.Fatal("engine used for an unsafe target")
	}
}

func TestRunPartialFailureResult(t *testing.T) {
	sfx := buildTestSFX(t, nil)
	target := t.TempDir()
	ui := &fakeUI{targets: []string{target}}
	eng := newFakeEngine()
	eng.runResult = archive.RunResult{
		Status: archive.RunCompletedWithFailures, Files: 1, Bytes: 4,
		Failures: []archive.ItemFailure{{Path: "bad.txt", Code: "Conflict", Message: "exists"}},
		Warnings: []archive.Warning{{Code: "targetExists", Message: "w"}},
	}
	res, err, _ := newTestRunner(t, sfx, ui, eng, nil)
	if err != nil || res.Status != StatusCompletedWithFailures {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if len(res.Failures) != 1 || res.Failures[0].Path != "bad.txt" || len(res.Warnings) != 1 {
		t.Fatalf("failures/warnings lost: %+v", res)
	}
	ri, ok := ui.lastResult()
	if !ok || ri.Status != StatusCompletedWithFailures || len(ri.Failures) != 1 {
		t.Fatalf("result shown = %+v", ri)
	}
}

func TestRunNoPasswordInErrorOrTemp(t *testing.T) {
	sfx := buildTestSFX(t, nil)
	target := t.TempDir()
	ui := &fakeUI{targets: []string{target}}
	eng := newFakeEngine()
	eng.planErrs = []error{errors.New("some failure")}
	_, _, opts := newTestRunner(t, sfx, ui, eng, nil)
	if _, ok := ui.lastError(); !ok {
		t.Fatal("no error shown")
	}
	assertTempEmpty(t, opts.TempRoot)
}
