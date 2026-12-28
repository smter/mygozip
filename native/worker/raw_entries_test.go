package main

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"mygozip/internal/resourcebudget"
	"mygozip/internal/safefs"
)

func rawDecodeMsg(stage *safefs.Stage, id uint64, source, format string, fp updateFingerprintMsg, entries []rawEntryRefMsg) *rawEntryDecodeMsg {
	return &rawEntryDecodeMsg{
		Type: "rawEntryDecode", ID: id, StageFD: 3, StageIdentity: stage.Identity().String(),
		Source: source, Format: format, Entries: entries, SourceFingerprint: &fp,
	}
}

func runRawDecode(t *testing.T, w *workerProc, stage *safefs.Stage, id uint64, msg *rawEntryDecodeMsg, answer func(testMessage) *string) rebuildFinish {
	t.Helper()
	msg.Type = "rawEntryDecode"
	msg.ID = id
	msg.StageFD = 3
	msg.StageIdentity = stage.Identity().String()
	w.send(t, msg)
	return finishRebuild(t, w, answer)
}

func rawEntryPaths(entries []rawEntryRefMsg) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Path)
	}
	sort.Strings(out)
	return out
}

func requireRawStageEmpty(t *testing.T, stage *safefs.Stage) {
	t.Helper()
	if got := stagePaths(t, stage); len(got) != 0 {
		t.Fatalf("stage is not empty after rejected raw decode: %v", got)
	}
}

func TestRawEntryDecodeRegularFiles(t *testing.T) {
	for _, tc := range []struct{ format, file string }{{"7z", "plain.7z"}, {"zip", "plain.zip"}} {
		t.Run(tc.format, func(t *testing.T) {
			fx := newRebuildFixture(t)
			archive := fx.create(t, tc.file)
			before := sha256File(t, archive)
			fp := updateTestFingerprint(t, archive)
			target, root, stage, w := stageAndStartWorker(t)
			items := inspectUpdateArchive(t, w, 1, archive, nil)
			aIdx := indexOfPath(t, items, "a.txt")
			dirIdx := indexOfPath(t, items, "dir")
			linkIdx := indexOfPath(t, items, "dir/link.txt")
			runIdx := indexOfPath(t, items, "run.sh")
			uIdx := indexOfPath(t, items, "ü.txt")
			entries := []rawEntryRefMsg{
				{Index: aIdx, Path: "raw-a.bin"},
				{Index: linkIdx, Path: "raw/link.bin"},
				{Index: runIdx, Path: "raw-run.bin"},
				{Index: uIdx, Path: "raw-ü.bin"},
			}
			msg := rawDecodeMsg(stage, 2, archive, tc.format, fp, entries)
			res := runRawDecode(t, w, stage, 2, msg, nil)
			if res.frameType != "done" || res.done.Status != "ok" {
				t.Fatalf("rawEntryDecode failed: %s", lastRaw(res.raws))
			}
			if len(res.prompts) != 0 {
				t.Fatalf("plain raw decode prompted %v", res.prompts)
			}
			if res.done.RebuildReceipt != nil || res.done.UpdateReceipt != nil {
				t.Fatalf("rawEntryDecode must not return a rebuild/update receipt: %s", lastRaw(res.raws))
			}
			if res.done.FileCount == nil || *res.done.FileCount != 4 || res.done.FolderCount == nil || *res.done.FolderCount != 0 || res.done.FailureCount == nil || *res.done.FailureCount != 0 {
				t.Fatalf("raw counts not closed: %s", lastRaw(res.raws))
			}
			requireNoSpoolEntries(t, stage)
			maps := make([]safefs.OutputMappingFile, 0, len(entries))
			for _, e := range entries {
				rel, err := safefs.ParseRelativePath(e.Path)
				if err != nil {
					t.Fatalf("ParseRelativePath(%q): %v", e.Path, err)
				}
				maps = append(maps, safefs.OutputMappingFile{Path: rel, Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite()})
			}
			cr, err := root.Commit(stage, maps)
			if err != nil {
				t.Fatalf("Commit raw files: %v", err)
			}
			if cr.Files != 4 {
				t.Fatalf("Commit raw files = %+v", cr)
			}
			read := func(rel string) string {
				t.Helper()
				b, err := os.ReadFile(filepath.Join(target, filepath.FromSlash(rel)))
				if err != nil {
					t.Fatalf("read %s: %v", rel, err)
				}
				return string(b)
			}
			if got := read("raw-a.bin"); got != "alpha one\n" {
				t.Fatalf("raw-a.bin = %q", got)
			}
			if got := read("raw/link.bin"); got != "b.txt" {
				t.Fatalf("raw/link.bin = %q", got)
			}
			if got := read("raw-run.bin"); got != "#!/bin/sh\necho hi\n" {
				t.Fatalf("raw-run.bin = %q", got)
			}
			if got := read("raw-ü.bin"); got != "unicode 内容\n" {
				t.Fatalf("raw-ü.bin = %q", got)
			}
			// A 7z/ZIP symlink payload must become a regular file containing the
			// link target bytes, never an OS link.
			linkPath := filepath.Join(target, "raw", "link.bin")
			fi, err := os.Lstat(linkPath)
			if err != nil || !fi.Mode().IsRegular() {
				t.Fatalf("raw/link.bin is not a regular file: %v, %v", fi, err)
			}
			if got := read("raw/link.bin"); got != "b.txt" {
				t.Fatalf("raw/link.bin payload = %q, want b.txt", got)
			}
			updateSourceUnchanged(t, archive, before)
			_ = dirIdx
		})
	}
}

func TestRawEntryDecodeValidation(t *testing.T) {
	fx := newRebuildFixture(t)
	archive := fx.create(t, "plain.zip")
	fp := updateTestFingerprint(t, archive)
	_, _, stage, w := stageAndStartWorker(t)
	items := inspectUpdateArchive(t, w, 1, archive, nil)
	aIdx := indexOfPath(t, items, "a.txt")
	dirIdx := indexOfPath(t, items, "dir")
	id := uint64(1)
	expectErr := func(t *testing.T, msg *rawEntryDecodeMsg, code string) {
		t.Helper()
		id++
		res := runRawDecode(t, w, stage, id, msg, nil)
		requireRebuildError(t, res, code)
		requireRawStageEmpty(t, stage)
	}
	t.Run("directory-index", func(t *testing.T) {
		expectErr(t, rawDecodeMsg(stage, 0, archive, "zip", fp, []rawEntryRefMsg{{Index: dirIdx, Path: "x.bin"}}), "invalidRequest")
	})
	t.Run("out-of-range", func(t *testing.T) {
		expectErr(t, rawDecodeMsg(stage, 0, archive, "zip", fp, []rawEntryRefMsg{{Index: 999, Path: "x.bin"}}), "invalidRequest")
	})
	t.Run("empty-entries", func(t *testing.T) {
		expectErr(t, rawDecodeMsg(stage, 0, archive, "zip", fp, nil), "invalidRequest")
	})
	t.Run("duplicate-index", func(t *testing.T) {
		expectErr(t, rawDecodeMsg(stage, 0, archive, "zip", fp, []rawEntryRefMsg{{Index: aIdx, Path: "x.bin"}, {Index: aIdx, Path: "y.bin"}}), "invalidApprovedMap")
	})
	t.Run("duplicate-path", func(t *testing.T) {
		expectErr(t, rawDecodeMsg(stage, 0, archive, "zip", fp, []rawEntryRefMsg{{Index: aIdx, Path: "x.bin"}, {Index: aIdx + 1, Path: "x.bin"}}), "invalidApprovedMap")
	})
	t.Run("unsafe-path", func(t *testing.T) {
		expectErr(t, rawDecodeMsg(stage, 0, archive, "zip", fp, []rawEntryRefMsg{{Index: aIdx, Path: "../escape.bin"}}), "invalidApprovedMap")
	})
	t.Run("reserved-spool-path", func(t *testing.T) {
		expectErr(t, rawDecodeMsg(stage, 0, archive, "zip", fp, []rawEntryRefMsg{{Index: aIdx, Path: "mygozip-rebuild-spool-1"}}), "invalidApprovedMap")
	})
	t.Run("format-mismatch", func(t *testing.T) {
		expectErr(t, rawDecodeMsg(stage, 0, archive, "7z", fp, []rawEntryRefMsg{{Index: aIdx, Path: "x.bin"}}), "unsupported")
	})
	t.Run("bad-format", func(t *testing.T) {
		expectErr(t, rawDecodeMsg(stage, 0, archive, "tar", fp, []rawEntryRefMsg{{Index: aIdx, Path: "x.bin"}}), "invalidRequest")
	})
	t.Run("malformed-fingerprint", func(t *testing.T) {
		bad := fp
		bad.HeaderSHA256 = "not-a-hash"
		expectErr(t, rawDecodeMsg(stage, 0, archive, "zip", bad, []rawEntryRefMsg{{Index: aIdx, Path: "x.bin"}}), "invalidRequest")
	})
}

func TestRawEntryDecodeEncrypted(t *testing.T) {
	fx := newRebuildFixture(t)
	aesZip := fx.create(t, "aes.zip", "-pPass-1", "-mem=AES256")
	header7z := fx.create(t, "aes-header.7z", "-pPass-1", "-mhe=on")

	runCase := func(t *testing.T, archive, format string, needsSource bool, answer *string) rebuildFinish {
		t.Helper()
		fp := updateTestFingerprint(t, archive)
		target, root, stage, w := stageAndStartWorker(t)
		items := inspectUpdateArchive(t, w, 1, archive, answerPassword("Pass-1"))
		aIdx := indexOfPath(t, items, "a.txt")
		msg := rawDecodeMsg(stage, 2, archive, format, fp, []rawEntryRefMsg{{Index: aIdx, Path: "raw-a.bin"}})
		msg.NeedsSourcePassword = needsSource
		res := runRawDecode(t, w, stage, 2, msg, answerQueue(t, answer))
		if res.frameType != "done" || res.done.Status != "ok" {
			t.Fatalf("encrypted raw decode failed: %s", lastRaw(res.raws))
		}
		if len(res.prompts) != 1 || res.prompts[0].Kind != "sourcePassword" {
			t.Fatalf("prompts = %v, want one sourcePassword", res.prompts)
		}
		for _, raw := range res.raws {
			assertNoSecret(t, "raw encrypted frames", raw, "Pass-1")
		}
		for _, p := range stagePaths(t, stage) {
			if strings.HasPrefix(p, rebuildSpoolPrefix) {
				t.Fatalf("unexpected spool entry %q", p)
			}
		}
		rel, _ := safefs.ParseRelativePath("raw-a.bin")
		if _, err := root.Commit(stage, []safefs.OutputMappingFile{{Path: rel, Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite()}}); err != nil {
			t.Fatalf("Commit encrypted raw: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(target, "raw-a.bin"))
		if err != nil || string(got) != "alpha one\n" {
			t.Fatalf("raw-a.bin = %q, %v", got, err)
		}
		return res
	}

	t.Run("aes-zip-upfront-password", func(t *testing.T) {
		runCase(t, aesZip, "zip", true, pstr("Pass-1"))
	})
	t.Run("aes-zip-engine-prompt", func(t *testing.T) {
		runCase(t, aesZip, "zip", false, pstr("Pass-1"))
	})
	t.Run("header-7z-inspect-prompt", func(t *testing.T) {
		runCase(t, header7z, "7z", false, pstr("Pass-1"))
	})
	t.Run("header-7z-upfront-password", func(t *testing.T) {
		runCase(t, header7z, "7z", true, pstr("Pass-1"))
	})

	t.Run("aes-zip-wrong-password", func(t *testing.T) {
		fp := updateTestFingerprint(t, aesZip)
		_, _, stage, w := stageAndStartWorker(t)
		items := inspectUpdateArchive(t, w, 1, aesZip, answerPassword("Pass-1"))
		aIdx := indexOfPath(t, items, "a.txt")
		msg := rawDecodeMsg(stage, 2, aesZip, "zip", fp, []rawEntryRefMsg{{Index: aIdx, Path: "raw-a.bin"}})
		msg.NeedsSourcePassword = true
		res := runRawDecode(t, w, stage, 2, msg, answerQueue(t, pstr("Wrong-1")))
		if res.frameType != "done" || res.done.Status != "wrongPassword" {
			t.Fatalf("wrong password raw decode: %s", lastRaw(res.raws))
		}
		requireRawStageEmpty(t, stage)
	})

	t.Run("aes-zip-cancel-password", func(t *testing.T) {
		fp := updateTestFingerprint(t, aesZip)
		_, _, stage, w := stageAndStartWorker(t)
		items := inspectUpdateArchive(t, w, 1, aesZip, nil)
		aIdx := indexOfPath(t, items, "a.txt")
		msg := rawDecodeMsg(stage, 2, aesZip, "zip", fp, []rawEntryRefMsg{{Index: aIdx, Path: "raw-a.bin"}})
		msg.NeedsSourcePassword = true
		res := runRawDecode(t, w, stage, 2, msg, answerQueue(t, nil))
		if res.frameType != "done" || res.done.Status != "cancelled" {
			t.Fatalf("cancel raw password: %s", lastRaw(res.raws))
		}
		requireRawStageEmpty(t, stage)
	})
}

func TestRawEntryDecodeQuotaReleasesStage(t *testing.T) {
	fx := newRebuildFixture(t)
	archive := fx.create(t, "plain.zip")
	fp := updateTestFingerprint(t, archive)
	target, root, stage, w := stageAndStartWorker(t)
	items := inspectUpdateArchive(t, w, 1, archive, nil)
	aIdx := indexOfPath(t, items, "a.txt")
	runIdx := indexOfPath(t, items, "run.sh")
	msg := rawDecodeMsg(stage, 2, archive, "zip", fp, []rawEntryRefMsg{{Index: aIdx, Path: "raw-a.bin"}, {Index: runIdx, Path: "raw-run.bin"}})
	msg.Limits = &resourcebudget.Limits{TotalBytes: 20}
	res := runRawDecode(t, w, stage, 2, msg, nil)
	requireRebuildError(t, res, "quotaExceeded")
	// raw-a.bin completed before raw-run.bin exceeded the budget; it stays in
	// the stage for the host to clean (no partial raw-run.bin, no spool entry).
	requireStageOnly(t, stage, "raw-a.bin")
	requireNoSpoolEntries(t, stage)
	requireTargetEmpty(t, target)
	if _, err := root.Cleanup(stage); err != nil {
		t.Fatalf("Cleanup after raw quota failure: %v", err)
	}
	requireTargetEmpty(t, target)
}

var _ = errors.Is
