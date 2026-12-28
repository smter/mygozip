package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mygozip/internal/resourcebudget"
	"mygozip/internal/safefs"
)

func runExtractApprovedLimits(t *testing.T, w *workerProc, id uint64, archive string, entries []approvedEntryMsg, stage *safefs.Stage, limits *resourcebudget.Limits) finishResult {
	t.Helper()
	w.send(t, extractApprovedMsg{
		Type: "extractApproved", ID: id, Path: archive, StageFD: 3,
		StageIdentity: stage.Identity().String(), Entries: entries, Limits: limits,
	})
	return w.finish(t, nil)
}

func runCreateToStageLimits(t *testing.T, w *workerProc, id uint64, archiveRel, format string, inputs []string, props []propertyMsg, stage *safefs.Stage, limits *resourcebudget.Limits) finishResult {
	t.Helper()
	w.send(t, createToStageMsg{
		Type: "createToStage", ID: id, StageFD: 3, StageIdentity: stage.Identity().String(),
		Archive: archiveRel, Format: format, Inputs: inputs, Properties: props, Limits: limits,
	})
	return w.finish(t, nil)
}

func requireStageError(t *testing.T, res finishResult, code string) {
	t.Helper()
	if res.done.m.Type != "error" {
		t.Fatalf("expected error frame code %q, got %s: %s", code, res.done.m.Type, res.done.raw)
	}
	if res.done.m.Code != code {
		t.Fatalf("error code = %q, want %q: %s", res.done.m.Code, code, res.done.raw)
	}
}

func stageRegularFiles(t *testing.T, stage *safefs.Stage) []safefs.StageEntry {
	t.Helper()
	entries, err := stage.Entries(context.Background())
	if err != nil {
		t.Fatalf("Stage.Entries: %v", err)
	}
	var out []safefs.StageEntry
	for _, e := range entries {
		if e.Kind == safefs.OutputFile {
			out = append(out, e)
		}
	}
	return out
}

func cleanupStageAndCheckTarget(t *testing.T, root *safefs.Root, stage *safefs.Stage, target string) {
	t.Helper()
	if _, err := root.Cleanup(stage); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", target, err)
	}
	if len(entries) != 0 {
		t.Fatalf("target %s is not empty after cleanup: %v", target, entries)
	}
}

func requireTargetEmpty(t *testing.T, target string) {
	t.Helper()
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", target, err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".mygozip-staging-") {
			continue
		}
		t.Fatalf("target %s has a published entry after quota failure: %v", target, entry.Name())
	}
}

func TestStageLimitsProtocolStrictness(t *testing.T) {
	validExtract := `{"type":"extractApproved","id":1,"path":"/tmp/a.7z","stageFd":3,"stageIdentity":"v1:1:2","entries":[],"limits":{"totalBytes":1024,"perFileBytes":512}}`
	msg, perr := decodeInbound([]byte(validExtract))
	if perr != nil {
		t.Fatalf("valid extractApproved with limits: %v", perr)
	}
	em, ok := msg.(*extractApprovedMsg)
	if !ok || em.Limits == nil || em.Limits.TotalBytes != 1024 || em.Limits.PerFileBytes != 512 {
		t.Fatalf("decoded extractApproved = %#v", msg)
	}
	validCreate := `{"type":"createToStage","id":2,"stageFd":3,"stageIdentity":"v1:1:2","archive":"out.7z","format":"7z","inputs":["/tmp/in"],"properties":[],"limits":{"totalBytes":2048}}`
	msg, perr = decodeInbound([]byte(validCreate))
	if perr != nil {
		t.Fatalf("valid createToStage with limits: %v", perr)
	}
	cm, ok := msg.(*createToStageMsg)
	if !ok || cm.Limits == nil || cm.Limits.TotalBytes != 2048 || cm.Limits.PerFileBytes != 0 {
		t.Fatalf("decoded createToStage = %#v", msg)
	}
	for _, body := range []string{
		strings.Replace(validExtract, `,"limits":{"totalBytes":1024,"perFileBytes":512}`, "", 1),
		strings.Replace(validExtract, `"limits":{"totalBytes":1024,"perFileBytes":512}`, `"limits":null`, 1),
	} {
		msg, perr = decodeInbound([]byte(body))
		if perr != nil {
			t.Fatalf("legacy/null limits rejected: %v (%s)", perr, body)
		}
		if em, ok := msg.(*extractApprovedMsg); !ok || em.Limits != nil {
			t.Fatalf("legacy/null limits = %#v", msg)
		}
	}
	marshalNil, err := json.Marshal(extractApprovedMsg{Type: "extractApproved", ID: 1, Path: "/tmp/a", StageFD: 3, StageIdentity: "v1:1:2", Entries: []approvedEntryMsg{}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(marshalNil), "limits") {
		t.Fatalf("nil limits changed the legacy JSON shape: %s", marshalNil)
	}
	cases := []struct {
		name string
		body string
		code string
	}{
		{"limits on inspect", `{"type":"inspect","id":3,"path":"/tmp/a","limits":{"totalBytes":1}}`, "unknownField"},
		{"unknown top-level extra", `{"type":"extractApproved","id":4,"path":"/tmp/a","stageFd":3,"stageIdentity":"v1:1:2","entries":[],"byteQuota":1}`, "unknownField"},
		{"unknown nested field", `{"type":"extractApproved","id":5,"path":"/tmp/a","stageFd":3,"stageIdentity":"v1:1:2","entries":[],"limits":{"totalBytes":1,"hidden":"STAGE-LIMIT-SECRET"}}`, "badField"},
		{"string total", `{"type":"createToStage","id":6,"stageFd":3,"stageIdentity":"v1:1:2","archive":"x","format":"7z","inputs":["/tmp/in"],"properties":[],"limits":{"totalBytes":"STAGE-LIMIT-SECRET"}}`, "badField"},
		{"negative total reaches handler validation", `{"type":"extractApproved","id":7,"path":"/tmp/a","stageFd":3,"stageIdentity":"v1:1:2","entries":[],"limits":{"totalBytes":-1}}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, perr := decodeInbound([]byte(tc.body))
			if tc.code == "" {
				if perr != nil {
					t.Fatalf("decode rejected handler-validated limits: %v", perr)
				}
				return
			}
			if perr == nil {
				t.Fatalf("decode accepted %s", tc.body)
			}
			if perr.Code != tc.code {
				t.Fatalf("code = %q, want %q (%s)", perr.Code, tc.code, perr.Message)
			}
			if strings.Contains(perr.Message, "STAGE-LIMIT-SECRET") {
				t.Fatalf("error echoed a rejected limits value: %q", perr.Message)
			}
		})
	}
}

func TestStageLimitsInvalidRejectedWithoutWrite(t *testing.T) {
	t.Run("create invalid limits", func(t *testing.T) {
		_, inDir := makeSampleTree(t)
		cases := []resourcebudget.Limits{
			{TotalBytes: 0},
			{TotalBytes: -1},
			{TotalBytes: 1024, PerFileBytes: -1},
			{TotalBytes: 1024, PerFileBytes: 1025},
		}
		for _, limits := range cases {
			target, root, stage, w := stageAndStartWorker(t)
			lim := limits
			res := runCreateToStageLimits(t, w, 1, "created.7z", "7z", []string{inDir}, []propertyMsg{{Name: "x", Value: "7"}}, stage, &lim)
			requireStageError(t, res, "invalidRequest")
			if files := stageRegularFiles(t, stage); len(files) != 0 {
				t.Fatalf("invalid limits staged files: %+v", files)
			}
			requireTargetEmpty(t, target)
			var id uint64 = 1
			requireAlive(t, w, &id)
			if code := w.waitExit(t); code != 0 {
				t.Fatalf("worker exit %d: %s", code, w.stderr.String())
			}
			cleanupStageAndCheckTarget(t, root, stage, target)
			_ = root.Close()
		}
	})
	t.Run("extract invalid limits", func(t *testing.T) {
		sampleDir, _ := makeSampleTree(t)
		archive := createOracleSample(t, sampleDir, "quota-invalid.7z", "a", "-bso0", "-m0=LZMA2", "-mx=7")
		target, root, stage, w := stageAndStartWorker(t)
		items := inspectForApproved(t, w, 1, archive)
		entries, _ := approvedFromItems(t, items)
		lim := resourcebudget.Limits{TotalBytes: 1024, PerFileBytes: 2048}
		res := runExtractApprovedLimits(t, w, 2, archive, entries, stage, &lim)
		requireStageError(t, res, "invalidRequest")
		if files := stageRegularFiles(t, stage); len(files) != 0 {
			t.Fatalf("invalid limits staged files: %+v", files)
		}
		requireTargetEmpty(t, target)
		var id uint64 = 2
		requireAlive(t, w, &id)
		if code := w.waitExit(t); code != 0 {
			t.Fatalf("worker exit %d: %s", code, w.stderr.String())
		}
		cleanupStageAndCheckTarget(t, root, stage, target)
		_ = root.Close()
	})
}

func TestStageQuotaRealCoreCreate(t *testing.T) {
	formats := []struct {
		format string
		props  []propertyMsg
		rel    string
	}{
		{"7z", []propertyMsg{{Name: "x", Value: "7"}}, "created.7z"},
		{"zip", []propertyMsg{{Name: "x", Value: "5"}}, "created.zip"},
		{"tar", nil, "created.tar"},
	}
	for _, tc := range formats {
		t.Run("small/"+tc.format, func(t *testing.T) {
			_, inDir := makeSampleTree(t)
			target, root, stage, w := stageAndStartWorker(t)
			lim := resourcebudget.Limits{TotalBytes: 1024}
			res := runCreateToStageLimits(t, w, 1, tc.rel, tc.format, []string{inDir}, tc.props, stage, &lim)
			requireStageError(t, res, "quotaExceeded")
			if files := stageRegularFiles(t, stage); len(files) != 0 {
				t.Fatalf("quota failure left staged files: %+v", files)
			}
			requireTargetEmpty(t, target)
			var id uint64 = 1
			requireAlive(t, w, &id)
			if code := w.waitExit(t); code != 0 {
				t.Fatalf("worker exit %d: %s", code, w.stderr.String())
			}
			cleanupStageAndCheckTarget(t, root, stage, target)
			_ = root.Close()
		})
		t.Run("high/"+tc.format, func(t *testing.T) {
			_, inDir := makeSampleTree(t)
			target, root, stage, w := stageAndStartWorker(t)
			lim := resourcebudget.Limits{TotalBytes: 8 << 20, PerFileBytes: 4 << 20}
			res := runCreateToStageLimits(t, w, 1, tc.rel, tc.format, []string{inDir}, tc.props, stage, &lim)
			done := requireDone(t, res)
			if done.Status != "ok" || done.FailureCount == nil || *done.FailureCount != 0 || len(res.failures) != 0 {
				t.Fatalf("high-budget create failed: %s", res.done.raw)
			}
			commitStagedArchive(t, root, stage, tc.rel)
			archive := filepath.Join(target, filepath.FromSlash(tc.rel))
			runOracle(t, "", "t", archive)
			out := filepath.Join(t.TempDir(), "oracle-out")
			extractWithOracle(t, archive, out, "")
			compareTrees(t, inDir, filepath.Join(out, "in"))
			if code := w.waitExit(t); code != 0 {
				t.Fatalf("worker exit %d: %s", code, w.stderr.String())
			}
			_ = root.Close()
		})
	}
}

func TestStageQuotaRealCoreExtract(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"7z", []string{"a", "-bso0", "-m0=LZMA2", "-mx=7"}},
		{"zip", []string{"a", "-bso0", "-tzip", "-mx=5"}},
		{"tar", []string{"a", "-bso0", "-ttar"}},
	}
	for _, tc := range cases {
		newArchive := func(t *testing.T) (string, string) {
			t.Helper()
			sampleDir, inDir := makeSampleTree(t)
			return createOracleSample(t, sampleDir, "quota."+tc.name, tc.args...), inDir
		}
		t.Run("small/"+tc.name, func(t *testing.T) {
			arc, _ := newArchive(t)
			target, root, stage, w := stageAndStartWorker(t)
			items := inspectForApproved(t, w, 1, arc)
			entries, _ := approvedFromItems(t, items)
			lim := resourcebudget.Limits{TotalBytes: 1024}
			res := runExtractApprovedLimits(t, w, 2, arc, entries, stage, &lim)
			requireStageError(t, res, "quotaExceeded")
			var staged int64
			for _, f := range stageRegularFiles(t, stage) {
				if f.Size > lim.TotalBytes {
					t.Fatalf("staged file %s size %d exceeds budget %d", f.Path, f.Size, lim.TotalBytes)
				}
				staged += f.Size
			}
			if staged > lim.TotalBytes {
				t.Fatalf("staged %d bytes exceeds budget %d", staged, lim.TotalBytes)
			}
			requireTargetEmpty(t, target)
			var id uint64 = 2
			requireAlive(t, w, &id)
			if code := w.waitExit(t); code != 0 {
				t.Fatalf("worker exit %d: %s", code, w.stderr.String())
			}
			cleanupStageAndCheckTarget(t, root, stage, target)
			_ = root.Close()
		})
		t.Run("high/"+tc.name, func(t *testing.T) {
			arc, inDir := newArchive(t)
			target, root, stage, w := stageAndStartWorker(t)
			items := inspectForApproved(t, w, 1, arc)
			entries, mapping := approvedFromItems(t, items)
			lim := resourcebudget.Limits{TotalBytes: 8 << 20, PerFileBytes: 4 << 20}
			res := runExtractApprovedLimits(t, w, 2, arc, entries, stage, &lim)
			done := requireDone(t, res)
			if done.Status != "ok" || done.FailureCount == nil || *done.FailureCount != 0 || len(res.failures) != 0 {
				t.Fatalf("high-budget extract failed: %s", res.done.raw)
			}
			if _, err := root.Commit(stage, mapping); err != nil {
				t.Fatalf("Commit: %v", err)
			}
			out := filepath.Join(t.TempDir(), "oracle-out")
			extractWithOracle(t, arc, out, "")
			compareTrees(t, inDir, filepath.Join(target, "in"))
			compareTrees(t, inDir, filepath.Join(out, "in"))
			if code := w.waitExit(t); code != 0 {
				t.Fatalf("worker exit %d: %s", code, w.stderr.String())
			}
			_ = root.Close()
		})
	}
}

func TestStageOutputSeekRewriteAndTruncate(t *testing.T) {
	target := filepath.Join(t.TempDir(), "target")
	root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	stage, err := root.Stage()
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	t.Cleanup(func() { _, _ = root.Cleanup(stage) })
	ledger, err := resourcebudget.NewLedger(resourcebudget.Limits{TotalBytes: 1024 * 1024})
	if err != nil {
		t.Fatal(err)
	}
	out := newStageArchiveOutput(stage, mustRel(t, "single.bin"), ledger)
	if err := out.BeginItem(0, OutputKindFile, ""); err != nil {
		t.Fatal(err)
	}
	chunk := bytes.Repeat([]byte("a"), 64*1024)
	if err := out.WriteItem(chunk); err != nil {
		t.Fatalf("initial write: %v", err)
	}
	if pos, err := out.SeekItem(512*1024, 0); err != nil || pos != 512*1024 {
		t.Fatalf("seek forward = %d, %v", pos, err)
	}
	if err := out.WriteItem([]byte("tail")); err != nil {
		t.Fatalf("hole write: %v", err)
	}
	if ledger.TotalBytes() != 512*1024+4 {
		t.Fatalf("hole reservation total = %d", ledger.TotalBytes())
	}
	if _, err := out.SeekItem(0, 0); err != nil {
		t.Fatal(err)
	}
	if err := out.WriteItem(chunk); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	if ledger.TotalBytes() != 512*1024+4 {
		t.Fatalf("rewrite changed total = %d", ledger.TotalBytes())
	}
	if err := out.TruncateItem(256 * 1024); err != nil {
		t.Fatalf("truncate down: %v", err)
	}
	if ledger.TotalBytes() != 512*1024+4 {
		t.Fatalf("truncate down released budget: total = %d", ledger.TotalBytes())
	}
	if err := out.TruncateItem(600 * 1024); err != nil {
		t.Fatalf("truncate up: %v", err)
	}
	if ledger.TotalBytes() != 600*1024 {
		t.Fatalf("truncate up total = %d", ledger.TotalBytes())
	}
	if err := out.EndItem(0); err != nil {
		t.Fatalf("EndItem: %v", err)
	}
	if !out.Finish() || out.Failure() != nil {
		t.Fatalf("Finish = %v failure = %v", out.Finish(), out.Failure())
	}
	entries, err := stage.Entries(context.Background())
	if err != nil {
		t.Fatalf("Entries: %v", err)
	}
	if len(entries) != 1 || entries[0].Kind != safefs.OutputFile || entries[0].Size != 600*1024 {
		t.Fatalf("staged entries = %+v", entries)
	}
	if ledger.TotalBytes() != 600*1024 {
		t.Fatalf("final ledger total = %d", ledger.TotalBytes())
	}
}

func TestStageOutputQuotaFailureAndRelease(t *testing.T) {
	t.Run("single archive seek beyond budget aborts and releases", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "target")
		root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		stage, err := root.Stage()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = root.Cleanup(stage) })
		ledger, err := resourcebudget.NewLedger(resourcebudget.Limits{TotalBytes: 128 * 1024})
		if err != nil {
			t.Fatal(err)
		}
		out := newStageArchiveOutput(stage, mustRel(t, "big.bin"), ledger)
		if err := out.BeginItem(0, OutputKindFile, ""); err != nil {
			t.Fatal(err)
		}
		if err := out.WriteItem(bytes.Repeat([]byte("z"), 64*1024)); err != nil {
			t.Fatal(err)
		}
		if _, err := out.SeekItem(200*1024, 0); err == nil {
			t.Fatal("seek beyond budget succeeded")
		} else if !errors.Is(err, resourcebudget.ErrLimit) {
			t.Fatalf("seek error = %v, want ErrLimit", err)
		}
		code, _ := outputFailureCode(out.Failure())
		if code != "quotaExceeded" {
			t.Fatalf("failure code = %q, want quotaExceeded (%v)", code, out.Failure())
		}
		out.Abort()
		if ledger.TotalBytes() != 0 {
			t.Fatalf("successful abort did not release reservation: %d", ledger.TotalBytes())
		}
		if !errors.Is(ledger.Err(), resourcebudget.ErrLimit) {
			t.Fatalf("ledger lost the quota failure after release: %v", ledger.Err())
		}
		entries, err := stage.Entries(context.Background())
		if err != nil {
			t.Fatalf("Entries: %v", err)
		}
		if len(entries) != 0 {
			t.Fatalf("aborted stage has entries: %+v", entries)
		}
	})
	t.Run("closed retained file is not released and blocks later writes", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "target")
		root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		stage, err := root.Stage()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = root.Cleanup(stage) })
		entries := map[uint32]*approvedEntry{
			0: {index: 0, path: mustRel(t, "a.txt"), kind: safefs.OutputFile},
			1: {index: 1, path: mustRel(t, "b.txt"), kind: safefs.OutputFile},
		}
		ledger, err := resourcebudget.NewLedger(resourcebudget.Limits{TotalBytes: 100})
		if err != nil {
			t.Fatal(err)
		}
		out := newStageOutput(stage, entries, ledger)
		if err := out.BeginItem(0, OutputKindFile, ""); err != nil {
			t.Fatal(err)
		}
		if err := out.WriteItem(bytes.Repeat([]byte("a"), 60)); err != nil {
			t.Fatal(err)
		}
		if err := out.EndItem(0); err != nil {
			t.Fatal(err)
		}
		if err := out.BeginItem(1, OutputKindFile, ""); err != nil {
			t.Fatal(err)
		}
		if err := out.WriteItem(bytes.Repeat([]byte("b"), 50)); err == nil {
			t.Fatal("write exceeding retained total succeeded")
		} else if !errors.Is(err, resourcebudget.ErrLimit) {
			t.Fatalf("second write error = %v, want ErrLimit", err)
		}
		completedAll, activeAborted := out.Finish()
		if completedAll || !activeAborted {
			t.Fatalf("Finish = completedAll=%v activeAborted=%v", completedAll, activeAborted)
		}
		if ledger.TotalBytes() != 60 {
			t.Fatalf("closed file reservation was released: total=%d", ledger.TotalBytes())
		}
		files := stageRegularFiles(t, stage)
		if len(files) != 1 || files[0].Path.String() != "a.txt" || files[0].Size != 60 {
			t.Fatalf("staged files after failure = %+v", files)
		}
	})
}

func TestStageOutputFailureClassification(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code string
	}{
		{"limit", fmt.Errorf("%w: total", resourcebudget.ErrLimit), "quotaExceeded"},
		{"invalid", fmt.Errorf("%w: closed", resourcebudget.ErrInvalid), "invalidRequest"},
		{"unsupported", fmt.Errorf("stage: %w", safefs.ErrUnsupported), "unsupported"},
		{"io", errors.New("disk write failed"), "io"},
		{"none", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, msg := outputFailureCode(tc.err)
			if code != tc.code {
				t.Fatalf("code = %q, want %q (msg %q)", code, tc.code, msg)
			}
			if tc.code == "quotaExceeded" && !strings.Contains(msg, "byte budget") {
				t.Fatalf("quota message = %q", msg)
			}
		})
	}
}
func TestStageOutputInvalidOperationsClassifyInvalidRequest(t *testing.T) {
	setup := func(t *testing.T) (*safefs.Root, *safefs.Stage) {
		t.Helper()
		target := filepath.Join(t.TempDir(), "target")
		root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		stage, err := root.Stage()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = root.Cleanup(stage) })
		return root, stage
	}
	t.Run("negative truncate", func(t *testing.T) {
		_, stage := setup(t)
		ledger, err := resourcebudget.NewLedger(resourcebudget.Limits{TotalBytes: 1024})
		if err != nil {
			t.Fatal(err)
		}
		out := newStageArchiveOutput(stage, mustRel(t, "neg.bin"), ledger)
		if err := out.BeginItem(0, OutputKindFile, ""); err != nil {
			t.Fatal(err)
		}
		if err := out.TruncateItem(-1); err == nil {
			t.Fatal("negative truncate accepted")
		} else if !errors.Is(err, resourcebudget.ErrInvalid) {
			t.Fatalf("negative truncate error = %v, want ErrInvalid", err)
		}
		code, _ := outputFailureCode(out.Failure())
		if code != "invalidRequest" {
			t.Fatalf("classification = %q, want invalidRequest (%v)", code, out.Failure())
		}
		out.Abort()
		if !errors.Is(ledger.Err(), resourcebudget.ErrInvalid) {
			t.Fatalf("ledger error = %v, want ErrInvalid", ledger.Err())
		}
	})
	t.Run("seek before start", func(t *testing.T) {
		_, stage := setup(t)
		ledger, err := resourcebudget.NewLedger(resourcebudget.Limits{TotalBytes: 1024})
		if err != nil {
			t.Fatal(err)
		}
		out := newStageArchiveOutput(stage, mustRel(t, "seek.bin"), ledger)
		if err := out.BeginItem(0, OutputKindFile, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := out.SeekItem(-1, 0); err == nil {
			t.Fatal("negative seek accepted")
		} else if !errors.Is(err, resourcebudget.ErrInvalid) {
			t.Fatalf("negative seek error = %v, want ErrInvalid", err)
		}
		code, _ := outputFailureCode(out.Failure())
		if code != "invalidRequest" {
			t.Fatalf("classification = %q, want invalidRequest (%v)", code, out.Failure())
		}
		out.Abort()
	})
	t.Run("write after close", func(t *testing.T) {
		_, stage := setup(t)
		ledger, err := resourcebudget.NewLedger(resourcebudget.Limits{TotalBytes: 1024})
		if err != nil {
			t.Fatal(err)
		}
		out := newStageArchiveOutput(stage, mustRel(t, "closed.bin"), ledger)
		if err := out.BeginItem(0, OutputKindFile, ""); err != nil {
			t.Fatal(err)
		}
		if err := out.WriteItem([]byte("ten bytes")); err != nil {
			t.Fatal(err)
		}
		if err := out.EndItem(0); err != nil {
			t.Fatal(err)
		}
		if err := out.WriteItem([]byte("more")); err == nil {
			t.Fatal("write after close accepted")
		}
		code, _ := outputFailureCode(out.Failure())
		if code != "invalidRequest" {
			t.Fatalf("classification = %q, want invalidRequest (%v)", code, out.Failure())
		}
		if ledger.TotalBytes() != 9 {
			t.Fatalf("closed file budget = %d, want 9", ledger.TotalBytes())
		}
		if out.Finish() {
			t.Fatal("Finish accepted a failed output")
		}
	})
}
