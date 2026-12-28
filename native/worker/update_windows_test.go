//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mygozip/internal/safefs"
)

func winUpdateFingerprintForTest(t *testing.T, path string) updateFingerprintMsg {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	limit := info.Size()
	if limit > updateHeaderHashBytes {
		limit = updateHeaderHashBytes
	}
	h := sha256.New()
	if _, err := io.CopyN(h, f, limit); err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("hash header %s: %v", path, err)
	}
	return updateFingerprintMsg{Size: info.Size(), MTimeNano: info.ModTime().UnixNano(), HeaderSHA256: hex.EncodeToString(h.Sum(nil))}
}

func winUpdateCopyTree(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dst, err)
	}
	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatalf("copy tree %s -> %s: %v", src, dst, err)
	}
}

// winUpdateExtractTree extracts archive through the backend's approved output
// path into target and returns target. It checks content on the real Windows
// COM handler; the macOS oracle tests cover independent byte comparison.
func winUpdateExtractTree(t *testing.T, b *winComBackend, archive, pass string) string {
	t.Helper()
	info, err := b.inspect(archive, &winTestBridge{password: pass})
	if err != nil {
		t.Fatalf("inspect new archive %s: %v", archive, err)
	}
	msgs, entries, maps := winWriteEntries(t, info)
	target := t.TempDir()
	root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer root.Close()
	stage, err := root.Stage()
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	out := newStageOutput(stage, entries)
	res, xerr := b.extractApproved(archive, winWriteIndices(msgs), &winTestBridge{password: pass}, out)
	if xerr != nil {
		t.Fatalf("extractApproved: %v", xerr)
	}
	completed, aborted := out.Finish()
	if res.Status != StatusOK || res.FailureCount != 0 || !completed || aborted {
		t.Fatalf("extract new archive failed: result=%+v completed=%v aborted=%v", res, completed, aborted)
	}
	winCommitStage(t, root, stage, maps)
	if winLiveComObjects() != 0 {
		t.Fatalf("COM objects alive after verification extract: %d", winLiveComObjects())
	}
	return target
}

func winUpdateSend(t *testing.T, w *winProtoWorker, stage *safefs.Stage, stageFD int, req *updateToStageMsg, opts winProtoOpts) winProtoReply {
	t.Helper()
	req.Type = "updateToStage"
	req.ID = 1
	req.StageFD = stageFD
	req.StageIdentity = stage.Identity().String()
	reply, err := w.request(req, opts)
	if err != nil {
		t.Fatalf("updateToStage request: %v", err)
	}
	return reply
}

func winUpdateCommitTarget(t *testing.T, work, name string) (target string, root *safefs.Root, stage *safefs.Stage) {
	t.Helper()
	target = filepath.Join(work, name)
	_ = os.RemoveAll(target)
	var err error
	root, err = safefs.OpenRoot(target, safefs.RootOptions{Create: true})
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	stage, err = root.Stage()
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	return target, root, stage
}

func winUpdateCommitArchive(t *testing.T, root *safefs.Root, stage *safefs.Stage, rel string) {
	t.Helper()
	p, err := safefs.ParseRelativePath(rel)
	if err != nil {
		t.Fatalf("ParseRelativePath(%q): %v", rel, err)
	}
	if _, err := root.Commit(stage, []safefs.OutputMappingFile{{Path: p, Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite()}}); err != nil {
		t.Fatalf("Commit(%q): %v", rel, err)
	}
}

func TestWinComWriteProtocolUpdate(t *testing.T) {
	module := winTestEnv(t, "MYGOZIP_WINCOM_TEST_MODULE")
	workerPath := winTestEnv(t, "MYGOZIP_WINCOM_TEST_WORKER")
	fixtures := winTestEnv(t, "MYGOZIP_WINCOM_TEST_FIXTURES")
	work := winWriteWork(t)
	b := &winComBackend{}
	if err := b.init(module); err != nil {
		t.Fatalf("init: %v", err)
	}
	sample := filepath.Join(fixtures, "sample.7z")
	// New input files: basename must match the archive path's last component.
	newDir := filepath.Join(work, "upd-new")
	_ = os.RemoveAll(newDir)
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatalf("mkdir new inputs: %v", err)
	}
	writeWinTestFile(t, filepath.Join(newDir, "hello.txt"), []byte("updated hello through windows update\n"))
	writeWinTestFile(t, filepath.Join(newDir, "new.txt"), []byte("brand new through windows update\n"))

	t.Run("add-replace", func(t *testing.T) {
		fp := winUpdateFingerprintForTest(t, sample)
		target, root, stage := winUpdateCommitTarget(t, work, "update-add")
		w, stageFD := winStartWorkerHello(t, workerPath, module, stage)
		reply := winUpdateSend(t, w, stage, stageFD, &updateToStageMsg{
			Archive: "updated.7z", Source: sample, Format: "7z", UpdateMode: "addAndReplace",
			Inputs: []updateInputMsg{
				{Source: filepath.Join(newDir, "hello.txt"), Path: "in/hello.txt"},
				{Source: filepath.Join(newDir, "new.txt"), Path: "in/new.txt"},
			},
			SourceFingerprint: &fp,
		}, winProtoOpts{})
		if reply.frame["type"] != "done" || reply.frame["status"] != "ok" || len(reply.itemFailures) != 0 {
			t.Fatalf("update add reply = %+v failures=%v", reply.frame, reply.itemFailures)
		}
		receipt, ok := reply.frame["updateReceipt"].(map[string]any)
		if !ok || winMapStr(receipt, "operation") != "updateToStage" || winMapStr(receipt, "stagedArchive") != "updated.7z" || winMapStr(receipt, "stageIdentity") != stage.Identity().String() {
			t.Fatalf("update receipt = %+v", reply.frame["updateReceipt"])
		}
		if winMapStr(receipt, "sourceHeaderSha256") != fp.HeaderSHA256 || int64(winMapUint(receipt, "sourceSize")) != fp.Size {
			t.Fatalf("receipt source fingerprint = %+v want %+v", receipt, fp)
		}
		winUpdateCommitArchive(t, root, stage, "updated.7z")
		updated := filepath.Join(target, "updated.7z")
		winProtoCloseWorker(t, w, "")
		exp := t.TempDir()
		winUpdateCopyTree(t, filepath.Join(fixtures, "in"), filepath.Join(exp, "in"))
		writeWinTestFile(t, filepath.Join(exp, "in", "hello.txt"), []byte("updated hello through windows update\n"))
		writeWinTestFile(t, filepath.Join(exp, "in", "new.txt"), []byte("brand new through windows update\n"))
		out := winUpdateExtractTree(t, b, updated, "")
		winCompareTrees(t, exp, out)
	})

	t.Run("rename-and-delete", func(t *testing.T) {
		info, err := b.inspect(sample, &winTestBridge{})
		if err != nil {
			t.Fatalf("inspect sample: %v", err)
		}
		var helloIdx, emptyIdx int32 = -1, -1
		for _, it := range info.Items {
			switch it.Path {
			case "in/hello.txt":
				helloIdx = int32(it.Index)
			case "in/empty.txt":
				emptyIdx = int32(it.Index)
			}
		}
		if helloIdx < 0 || emptyIdx < 0 {
			t.Fatalf("fixture items missing")
		}
		fp := winUpdateFingerprintForTest(t, sample)
		target, root, stage := winUpdateCommitTarget(t, work, "update-rename")
		w, stageFD := winStartWorkerHello(t, workerPath, module, stage)
		reply := winUpdateSend(t, w, stage, stageFD, &updateToStageMsg{
			Archive: "renamed.7z", Source: sample, Format: "7z",
			Renames:           []updateRenameMsg{{Index: uint32(helloIdx), Path: "in/renamed.txt"}},
			DeleteIndices:     []uint32{uint32(emptyIdx)},
			SourceFingerprint: &fp,
		}, winProtoOpts{})
		if reply.frame["type"] != "done" || reply.frame["status"] != "ok" || reply.frame["updateReceipt"] == nil {
			t.Fatalf("update rename reply = %+v", reply.frame)
		}
		winUpdateCommitArchive(t, root, stage, "renamed.7z")
		updated := filepath.Join(target, "renamed.7z")
		winProtoCloseWorker(t, w, "")
		exp := t.TempDir()
		winUpdateCopyTree(t, filepath.Join(fixtures, "in"), filepath.Join(exp, "in"))
		data, rerr := os.ReadFile(filepath.Join(fixtures, "in", "hello.txt"))
		if rerr != nil {
			t.Fatalf("read fixture hello: %v", rerr)
		}
		_ = os.Remove(filepath.Join(exp, "in", "hello.txt"))
		_ = os.Remove(filepath.Join(exp, "in", "empty.txt"))
		writeWinTestFile(t, filepath.Join(exp, "in", "renamed.txt"), data)
		out := winUpdateExtractTree(t, b, updated, "")
		winCompareTrees(t, exp, out)
	})

	t.Run("encrypted-rename-keeps-encryption", func(t *testing.T) {
		const pass = "win-pass-123"
		enc := filepath.Join(fixtures, "enc.7z")
		info, err := b.inspect(enc, &winTestBridge{password: pass})
		if err != nil {
			t.Fatalf("inspect enc.7z: %v", err)
		}
		var helloIdx int32 = -1
		for _, it := range info.Items {
			if it.Path == "in/hello.txt" {
				helloIdx = int32(it.Index)
			}
		}
		if helloIdx < 0 {
			t.Fatalf("enc.7z is missing in/hello.txt")
		}
		fp := winUpdateFingerprintForTest(t, enc)
		target, root, stage := winUpdateCommitTarget(t, work, "update-enc")
		w, stageFD := winStartWorkerHello(t, workerPath, module, stage)
		reply := winUpdateSend(t, w, stage, stageFD, &updateToStageMsg{
			Archive: "enc-updated.7z", Source: enc, Format: "7z",
			Renames:             []updateRenameMsg{{Index: uint32(helloIdx), Path: "in/renamed.txt"}},
			NeedsSourcePassword: true,
			SourceFingerprint:   &fp,
		}, winProtoOpts{password: pass})
		if reply.prompts != 1 {
			t.Fatalf("encrypted update prompts = %d, want 1 sourcePassword prompt", reply.prompts)
		}
		if reply.frame["type"] != "done" || reply.frame["status"] != "ok" || reply.frame["updateReceipt"] == nil {
			t.Fatalf("update encrypted reply = %+v", reply.frame)
		}
		winUpdateCommitArchive(t, root, stage, "enc-updated.7z")
		updated := filepath.Join(target, "enc-updated.7z")
		winProtoCloseWorker(t, w, pass)
		if _, err := b.inspect(updated, &winTestBridge{}); err == nil {
			t.Fatalf("updated encrypted archive opened without a password")
		}
		if _, err := b.inspect(updated, &winTestBridge{password: pass}); err != nil {
			t.Fatalf("updated encrypted archive does not open with the old password: %v", err)
		}
		exp := t.TempDir()
		winUpdateCopyTree(t, filepath.Join(fixtures, "in"), filepath.Join(exp, "in"))
		data, rerr := os.ReadFile(filepath.Join(fixtures, "in", "hello.txt"))
		if rerr != nil {
			t.Fatalf("read fixture hello: %v", rerr)
		}
		_ = os.Remove(filepath.Join(exp, "in", "hello.txt"))
		writeWinTestFile(t, filepath.Join(exp, "in", "renamed.txt"), data)
		out := winUpdateExtractTree(t, b, updated, pass)
		winCompareTrees(t, exp, out)
	})

	t.Run("wrong-password-no-receipt", func(t *testing.T) {
		const pass = "win-pass-123"
		enc := filepath.Join(fixtures, "enc.7z")
		info, err := b.inspect(enc, &winTestBridge{password: pass})
		if err != nil {
			t.Fatalf("inspect enc.7z: %v", err)
		}
		var helloIdx int32 = -1
		for _, it := range info.Items {
			if it.Path == "in/hello.txt" {
				helloIdx = int32(it.Index)
			}
		}
		fp := winUpdateFingerprintForTest(t, enc)
		target, _, stage := winUpdateCommitTarget(t, work, "update-wrong")
		w, stageFD := winStartWorkerHello(t, workerPath, module, stage)
		reply := winUpdateSend(t, w, stage, stageFD, &updateToStageMsg{
			Archive: "bad.7z", Source: enc, Format: "7z",
			Renames:             []updateRenameMsg{{Index: uint32(helloIdx), Path: "in/renamed.txt"}},
			NeedsSourcePassword: true,
			SourceFingerprint:   &fp,
		}, winProtoOpts{password: "definitely-wrong"})
		if reply.frame["type"] != "done" || reply.frame["status"] != "wrongPassword" {
			t.Fatalf("wrong old password should report wrongPassword: %+v", reply.frame)
		}
		if _, ok := reply.frame["updateReceipt"]; ok {
			t.Fatalf("wrong password returned an update receipt: %+v", reply.frame)
		}
		if _, err := os.Stat(filepath.Join(target, "bad.7z")); !os.IsNotExist(err) {
			t.Fatalf("wrong password leaked a final archive: %v", err)
		}
		rel, perr := safefs.ParseRelativePath("bad.7z")
		if perr != nil {
			t.Fatalf("parse rel: %v", perr)
		}
		if _, ierr := stage.Inspect(rel); !errors.Is(ierr, safefs.ErrNotFound) {
			t.Fatalf("wrong password left a staged archive: %v", ierr)
		}
		winProtoCloseWorker(t, w, "")
	})

	t.Run("stale-fingerprint", func(t *testing.T) {
		fp := winUpdateFingerprintForTest(t, sample)
		fp.HeaderSHA256 = strings.Repeat("0", 64)
		_, _, stage := winUpdateCommitTarget(t, work, "update-stale")
		w, stageFD := winStartWorkerHello(t, workerPath, module, stage)
		reply := winUpdateSend(t, w, stage, stageFD, &updateToStageMsg{
			Archive: "stale.7z", Source: sample, Format: "7z", DeleteIndices: []uint32{0},
			SourceFingerprint: &fp,
		}, winProtoOpts{})
		if reply.frame["type"] != "error" || reply.frame["code"] != "sourceChanged" {
			t.Fatalf("stale fingerprint should be an error frame: %+v", reply.frame)
		}
		winProtoCloseWorker(t, w, "")
	})
}

func writeWinTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

var _ = json.Marshal
