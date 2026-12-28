package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mygozip/internal/resourcebudget"
	"mygozip/internal/safefs"
)

// ---- updateToStage test helpers -----------------------------------------

type updateTestReceipt struct {
	Operation          string `json:"operation"`
	StageIdentity      string `json:"stageIdentity"`
	StagedArchive      string `json:"stagedArchive"`
	SourceSize         int64  `json:"sourceSize"`
	SourceMTimeNano    int64  `json:"sourceMTimeNano"`
	SourceHeaderSHA256 string `json:"sourceHeaderSha256"`
	InputCount         int    `json:"inputCount"`
	UpdateMode         string `json:"updateMode,omitempty"`
}

type updateTestDone struct {
	Type          string             `json:"type"`
	ID            uint64             `json:"id"`
	Status        string             `json:"status"`
	Message       string             `json:"message"`
	FileCount     *uint64            `json:"fileCount"`
	FolderCount   *uint64            `json:"folderCount"`
	FailureCount  *uint64            `json:"failureCount"`
	Archive       *ArchiveInfo       `json:"archive"`
	UpdateReceipt *updateTestReceipt `json:"updateReceipt"`
}

type updateTestPrompt struct {
	Kind    string
	Message string
}

type updateFinish struct {
	done      updateTestDone
	frameType string
	errorCode string
	errorMsg  string
	prompts   []updateTestPrompt
	progress  int
	failures  []recvMsg
	raws      [][]byte
}

func finishUpdate(t *testing.T, w *workerProc, answer func(testMessage) *string) updateFinish {
	t.Helper()
	out := updateFinish{}
	for {
		rm := w.next(t)
		out.raws = append(out.raws, rm.raw)
		switch rm.m.Type {
		case "progress":
			out.progress++
		case "prompt":
			out.prompts = append(out.prompts, updateTestPrompt{Kind: rm.m.Kind, Message: rm.m.Message})
			var value *string
			if answer != nil {
				value = answer(rm.m)
			}
			w.send(t, answerMsg{Type: "answer", PromptID: rm.m.PromptID, Value: value})
		case "itemFailure":
			out.failures = append(out.failures, rm)
		case "done":
			if err := json.Unmarshal(rm.raw, &out.done); err != nil {
				t.Fatalf("decode update done: %v: %s", err, rm.raw)
			}
			out.frameType = "done"
			return out
		case "error":
			var e struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(rm.raw, &e); err != nil {
				t.Fatalf("decode update error: %v: %s", err, rm.raw)
			}
			out.errorCode = e.Code
			out.errorMsg = e.Message
			out.frameType = "error"
			return out
		default:
			t.Fatalf("unexpected worker frame %q: %s", rm.m.Type, rm.raw)
		}
	}
}

func updateTestFingerprint(t *testing.T, path string) updateFingerprintMsg {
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

func updateTestRequest(id uint64, stage *safefs.Stage, msg *updateToStageMsg) *updateToStageMsg {
	msg.Type = "updateToStage"
	msg.ID = id
	msg.StageFD = 3
	msg.StageIdentity = stage.Identity().String()
	return msg
}

func inspectUpdateArchive(t *testing.T, w *workerProc, id uint64, path string, answer func(testMessage) *string) []ArchiveItem {
	t.Helper()
	w.send(t, inspectMsg{Type: "inspect", ID: id, Path: path})
	res := finishUpdate(t, w, answer)
	if res.frameType != "done" || res.done.Status != "ok" || res.done.Archive == nil {
		t.Fatalf("inspect %s failed: %s", path, res.raws[len(res.raws)-1])
	}
	return res.done.Archive.Items
}

func indexOfPath(t *testing.T, items []ArchiveItem, path string) uint32 {
	t.Helper()
	for _, it := range items {
		if it.Path == path {
			return it.Index
		}
	}
	t.Fatalf("archive item %q not found in %v", path, items)
	return 0
}

func requireUpdateOK(t *testing.T, res updateFinish, stage *safefs.Stage, rel string, fp updateFingerprintMsg) updateTestReceipt {
	t.Helper()
	if res.frameType != "done" || res.done.Status != "ok" {
		t.Fatalf("updateToStage did not succeed: type=%s status=%s msg=%q code=%s error=%q raws=%d", res.frameType, res.done.Status, res.done.Message, res.errorCode, res.errorMsg, len(res.raws))
	}
	if res.done.UpdateReceipt == nil {
		t.Fatalf("updateToStage success is missing updateReceipt")
	}
	r := *res.done.UpdateReceipt
	if r.Operation != "updateToStage" || r.StageIdentity != stage.Identity().String() || r.StagedArchive != rel {
		t.Fatalf("receipt identity mismatch: %+v", r)
	}
	if r.SourceSize != fp.Size || r.SourceMTimeNano != fp.MTimeNano || r.SourceHeaderSHA256 != strings.ToLower(fp.HeaderSHA256) {
		t.Fatalf("receipt source fingerprint mismatch: got %+v want %+v", r, fp)
	}
	if res.done.FileCount == nil || res.done.FolderCount == nil || res.done.FailureCount == nil || *res.done.FailureCount != 0 || len(res.failures) != 0 {
		t.Fatalf("updateToStage counts are not closed clean: %+v failures=%d", res.done, len(res.failures))
	}
	return r
}

func requireStageMissing(t *testing.T, stage *safefs.Stage, rel string) {
	t.Helper()
	p, err := safefs.ParseRelativePath(rel)
	if err != nil {
		t.Fatalf("ParseRelativePath(%q): %v", rel, err)
	}
	if _, err := stage.Inspect(p); !errors.Is(err, safefs.ErrNotFound) {
		t.Fatalf("staged archive %q must not exist after failure/cancel: %v", rel, err)
	}
}

type updateFixture struct {
	base   string
	src    string
	newDir string
}

func newUpdateFixture(t *testing.T) *updateFixture {
	t.Helper()
	base := t.TempDir()
	fx := &updateFixture{base: base, src: filepath.Join(base, "src"), newDir: filepath.Join(base, "new")}
	writeFile(t, filepath.Join(fx.src, "a.txt"), []byte("alpha one\n"))
	writeFile(t, filepath.Join(fx.src, "dir", "b.txt"), []byte("beta two\n"))
	writeFile(t, filepath.Join(fx.src, "dir", "sub", "c.txt"), []byte("gamma three\n"))
	writeFile(t, filepath.Join(fx.src, "ü.txt"), []byte("unicode 内容\n"))
	writeFile(t, filepath.Join(fx.newDir, "a.txt"), []byte("updated alpha\n"))
	writeFile(t, filepath.Join(fx.newDir, "new.txt"), []byte("delta new\n"))
	return fx
}

func (fx *updateFixture) createArchive(t *testing.T, name string, switches []string) string {
	t.Helper()
	archive := filepath.Join(fx.base, name)
	args := append([]string{}, switches...)
	args = append(args, archive, "a.txt", "dir", "ü.txt")
	runOracle(t, fx.src, args...)
	return archive
}

func (fx *updateFixture) expected(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	writeFile(t, filepath.Join(dir, "a.txt"), []byte("alpha one\n"))
	writeFile(t, filepath.Join(dir, "dir", "b.txt"), []byte("beta two\n"))
	writeFile(t, filepath.Join(dir, "dir", "sub", "c.txt"), []byte("gamma three\n"))
	writeFile(t, filepath.Join(dir, "ü.txt"), []byte("unicode 内容\n"))
	return dir
}

func verifyCommittedArchive(t *testing.T, root *safefs.Root, stage *safefs.Stage, target, rel, password string, expectedDir string) string {
	t.Helper()
	commitStagedArchive(t, root, stage, rel)
	archive := filepath.Join(target, filepath.FromSlash(rel))
	if password == "" {
		runOracle(t, "", "t", archive)
	} else {
		runOracle(t, "", "t", "-p"+password, archive)
	}
	out := filepath.Join(t.TempDir(), "oracle-out")
	extractWithOracle(t, archive, out, password)
	if expectedDir != "" {
		compareTrees(t, expectedDir, out)
	}
	return archive
}

func updateSourceUnchanged(t *testing.T, path, before string) {
	t.Helper()
	if after := sha256File(t, path); after != before {
		t.Fatalf("old source archive %s changed during update", path)
	}
}

// ---- protocol schema -----------------------------------------------------

func TestUpdateToStageStrictSchema(t *testing.T) {
	valid, err := json.Marshal(updateToStageMsg{
		Type: "updateToStage", ID: 3, StageFD: 3, StageIdentity: "v1:1:2", Archive: "out.7z",
		Source: "/tmp/old.7z", Format: "7z", UpdateMode: "addAndReplace",
		Inputs:            []updateInputMsg{{Source: "/tmp/new.txt", Path: "new.txt"}},
		SourceFingerprint: &updateFingerprintMsg{Size: 1, MTimeNano: 2, HeaderSHA256: strings.Repeat("a", 64)},
	})
	if err != nil {
		t.Fatalf("marshal valid request: %v", err)
	}
	msg, perr := decodeInbound(valid)
	if perr != nil {
		t.Fatalf("decode valid updateToStage: %v", perr)
	}
	if _, ok := msg.(*updateToStageMsg); !ok {
		t.Fatalf("decoded %T, want *updateToStageMsg", msg)
	}
	// Any password field in the request is rejected before a handler runs.
	for _, field := range []string{`"password":"secret-value"`, `"sourcePassword":"secret-value"`, `"newPassword":"secret-value"`} {
		raw := strings.Replace(string(valid), `"source":`, field+",\"source\":", 1)
		_, perr := decodeInbound([]byte(raw))
		if perr == nil || perr.Code != "unknownField" {
			t.Fatalf("password-like field %s was not rejected: %+v", field, perr)
		}
		if strings.Contains(perr.Message, "secret-value") {
			t.Fatalf("rejected error echoed a secret: %s", perr.Message)
		}
	}
	// Unknown nested fields and wrong types are rejected.
	nested := strings.Replace(string(valid), `"path":"new.txt"`, `"path":"new.txt","secret":"x"`, 1)
	if _, perr := decodeInbound([]byte(nested)); perr == nil {
		t.Fatalf("unknown nested field accepted")
	}
	wrong := strings.Replace(string(valid), `"stageFd":3`, `"stageFd":"3"`, 1)
	if _, perr := decodeInbound([]byte(wrong)); perr == nil {
		t.Fatalf("wrong field type accepted")
	}
	zero := strings.Replace(string(valid), `"id":3`, `"id":0`, 1)
	if _, perr := decodeInbound([]byte(zero)); perr == nil {
		t.Fatalf("zero id accepted")
	}
}

// ---- real worker matrix --------------------------------------------------

func TestUpdateToStage7zAddReplace(t *testing.T) {
	fx := newUpdateFixture(t)
	archive := fx.createArchive(t, "old.7z", []string{"a", "-bso0", "-bsp0"})
	before := sha256File(t, archive)
	fp := updateTestFingerprint(t, archive)
	target, root, stage, w := stageAndStartWorker(t)
	req := updateTestRequest(1, stage, &updateToStageMsg{
		Archive: "updated.7z", Source: archive, Format: "7z", UpdateMode: "addAndReplace",
		Inputs: []updateInputMsg{
			{Source: filepath.Join(fx.newDir, "a.txt"), Path: "a.txt"},
			{Source: filepath.Join(fx.newDir, "new.txt"), Path: "new.txt"},
		},
		SourceFingerprint: &fp,
	})
	w.send(t, req)
	res := finishUpdate(t, w, nil)
	requireUpdateOK(t, res, stage, "updated.7z", fp)
	updateSourceUnchanged(t, archive, before)
	if _, err := os.Stat(filepath.Join(target, "updated.7z")); !os.IsNotExist(err) {
		t.Fatalf("updated archive became visible before Commit")
	}
	exp := fx.expected(t, "exp")
	writeFile(t, filepath.Join(exp, "a.txt"), []byte("updated alpha\n"))
	writeFile(t, filepath.Join(exp, "new.txt"), []byte("delta new\n"))
	verifyCommittedArchive(t, root, stage, target, "updated.7z", "", exp)
	updateSourceUnchanged(t, archive, before)
}

func TestUpdateToStage7zDeleteAndRename(t *testing.T) {
	t.Run("delete-file", func(t *testing.T) {
		fx := newUpdateFixture(t)
		archive := fx.createArchive(t, "old.7z", []string{"a", "-bso0", "-bsp0"})
		before := sha256File(t, archive)
		fp := updateTestFingerprint(t, archive)
		target, root, stage, w := stageAndStartWorker(t)
		items := inspectUpdateArchive(t, w, 1, archive, nil)
		idx := indexOfPath(t, items, "dir/b.txt")
		w.send(t, updateTestRequest(2, stage, &updateToStageMsg{
			Archive: "deleted.7z", Source: archive, Format: "7z", DeleteIndices: []uint32{idx}, SourceFingerprint: &fp,
		}))
		res := finishUpdate(t, w, nil)
		requireUpdateOK(t, res, stage, "deleted.7z", fp)
		updateSourceUnchanged(t, archive, before)
		exp := fx.expected(t, "exp")
		if err := os.Remove(filepath.Join(exp, "dir", "b.txt")); err != nil {
			t.Fatalf("remove expected: %v", err)
		}
		verifyCommittedArchive(t, root, stage, target, "deleted.7z", "", exp)
	})
	t.Run("delete-folder-cascades", func(t *testing.T) {
		fx := newUpdateFixture(t)
		archive := fx.createArchive(t, "old.7z", []string{"a", "-bso0", "-bsp0"})
		fp := updateTestFingerprint(t, archive)
		target, root, stage, w := stageAndStartWorker(t)
		items := inspectUpdateArchive(t, w, 1, archive, nil)
		idx := indexOfPath(t, items, "dir")
		w.send(t, updateTestRequest(2, stage, &updateToStageMsg{
			Archive: "deleted.7z", Source: archive, Format: "7z", DeleteIndices: []uint32{idx}, SourceFingerprint: &fp,
		}))
		res := finishUpdate(t, w, nil)
		requireUpdateOK(t, res, stage, "deleted.7z", fp)
		exp := fx.expected(t, "exp")
		_ = os.RemoveAll(filepath.Join(exp, "dir"))
		verifyCommittedArchive(t, root, stage, target, "deleted.7z", "", exp)
	})
	t.Run("rename-file", func(t *testing.T) {
		fx := newUpdateFixture(t)
		archive := fx.createArchive(t, "old.7z", []string{"a", "-bso0", "-bsp0"})
		fp := updateTestFingerprint(t, archive)
		target, root, stage, w := stageAndStartWorker(t)
		items := inspectUpdateArchive(t, w, 1, archive, nil)
		idx := indexOfPath(t, items, "a.txt")
		w.send(t, updateTestRequest(2, stage, &updateToStageMsg{
			Archive: "renamed.7z", Source: archive, Format: "7z", Renames: []updateRenameMsg{{Index: idx, Path: "renamed.txt"}}, SourceFingerprint: &fp,
		}))
		res := finishUpdate(t, w, nil)
		requireUpdateOK(t, res, stage, "renamed.7z", fp)
		exp := fx.expected(t, "exp")
		if err := os.Rename(filepath.Join(exp, "a.txt"), filepath.Join(exp, "renamed.txt")); err != nil {
			t.Fatalf("rename expected: %v", err)
		}
		verifyCommittedArchive(t, root, stage, target, "renamed.7z", "", exp)
	})
	t.Run("rename-folder-cascades", func(t *testing.T) {
		fx := newUpdateFixture(t)
		archive := fx.createArchive(t, "old.7z", []string{"a", "-bso0", "-bsp0"})
		fp := updateTestFingerprint(t, archive)
		target, root, stage, w := stageAndStartWorker(t)
		items := inspectUpdateArchive(t, w, 1, archive, nil)
		idx := indexOfPath(t, items, "dir")
		w.send(t, updateTestRequest(2, stage, &updateToStageMsg{
			Archive: "renamed.7z", Source: archive, Format: "7z", Renames: []updateRenameMsg{{Index: idx, Path: "folder"}}, SourceFingerprint: &fp,
		}))
		res := finishUpdate(t, w, nil)
		requireUpdateOK(t, res, stage, "renamed.7z", fp)
		exp := fx.expected(t, "exp")
		if err := os.Rename(filepath.Join(exp, "dir"), filepath.Join(exp, "folder")); err != nil {
			t.Fatalf("rename expected dir: %v", err)
		}
		verifyCommittedArchive(t, root, stage, target, "renamed.7z", "", exp)
	})
}

func TestUpdateToStageModes(t *testing.T) {
	makeOld := func(t *testing.T) (*updateFixture, string, updateFingerprintMsg) {
		fx := newUpdateFixture(t)
		archive := fx.createArchive(t, "old.7z", []string{"a", "-bso0", "-bsp0"})
		return fx, archive, updateTestFingerprint(t, archive)
	}
	inputs := func(fx *updateFixture) []updateInputMsg {
		return []updateInputMsg{
			{Source: filepath.Join(fx.newDir, "a.txt"), Path: "a.txt"},
			{Source: filepath.Join(fx.newDir, "new.txt"), Path: "new.txt"},
		}
	}
	t.Run("synchronize-scope", func(t *testing.T) {
		// Synchronize keeps archive items outside the input path scope and
		// removes censored items that are only in the archive. With only a.txt
		// in scope, new.txt is added and every other old item is kept.
		fx, archive, fp := makeOld(t)
		target, root, stage, w := stageAndStartWorker(t)
		w.send(t, updateTestRequest(1, stage, &updateToStageMsg{
			Archive: "sync.7z", Source: archive, Format: "7z", UpdateMode: "synchronize",
			Inputs: []updateInputMsg{{Source: filepath.Join(fx.newDir, "new.txt"), Path: "new.txt"}}, SourceFingerprint: &fp,
		}))
		res := finishUpdate(t, w, nil)
		requireUpdateOK(t, res, stage, "sync.7z", fp)
		exp := fx.expected(t, "exp")
		writeFile(t, filepath.Join(exp, "new.txt"), []byte("delta new\n"))
		verifyCommittedArchive(t, root, stage, target, "sync.7z", "", exp)
	})
	t.Run("synchronize-deletes-censored-only-in-archive", func(t *testing.T) {
		fx, archive, fp := makeOld(t)
		target, root, stage, w := stageAndStartWorker(t)
		w.send(t, updateTestRequest(1, stage, &updateToStageMsg{
			Archive: "sync.7z", Source: archive, Format: "7z", UpdateMode: "synchronize",
			Inputs: []updateInputMsg{{Source: filepath.Join(fx.src, "a.txt"), Path: "a.txt"}}, SourceFingerprint: &fp,
		}))
		res := finishUpdate(t, w, nil)
		requireUpdateOK(t, res, stage, "sync.7z", fp)
		exp := fx.expected(t, "exp")
		verifyCommittedArchive(t, root, stage, target, "sync.7z", "", exp)
	})
	t.Run("freshen-ignores-new-on-disk", func(t *testing.T) {
		fx, archive, fp := makeOld(t)
		target, root, stage, w := stageAndStartWorker(t)
		w.send(t, updateTestRequest(1, stage, &updateToStageMsg{
			Archive: "fresh.7z", Source: archive, Format: "7z", UpdateMode: "freshen",
			Inputs: inputs(fx), SourceFingerprint: &fp,
		}))
		res := finishUpdate(t, w, nil)
		requireUpdateOK(t, res, stage, "fresh.7z", fp)
		exp := fx.expected(t, "exp")
		writeFile(t, filepath.Join(exp, "a.txt"), []byte("updated alpha\n"))
		verifyCommittedArchive(t, root, stage, target, "fresh.7z", "", exp)
	})
	t.Run("update-add-only-newer", func(t *testing.T) {
		fx, archive, fp := makeOld(t)
		newerDir := filepath.Join(fx.base, "newer")
		newer := filepath.Join(newerDir, "a.txt")
		writeFile(t, newer, []byte("future alpha\n"))
		future := time.Now().Add(48 * time.Hour)
		if err := os.Chtimes(newer, future, future); err != nil {
			t.Fatalf("chtimes: %v", err)
		}
		target, root, stage, w := stageAndStartWorker(t)
		w.send(t, updateTestRequest(1, stage, &updateToStageMsg{
			Archive: "upd.7z", Source: archive, Format: "7z", UpdateMode: "updateAndAdd",
			Inputs:            []updateInputMsg{{Source: newer, Path: "a.txt"}, {Source: filepath.Join(fx.newDir, "new.txt"), Path: "new.txt"}},
			SourceFingerprint: &fp,
		}))
		res := finishUpdate(t, w, nil)
		requireUpdateOK(t, res, stage, "upd.7z", fp)
		exp := fx.expected(t, "exp")
		writeFile(t, filepath.Join(exp, "a.txt"), []byte("future alpha\n"))
		writeFile(t, filepath.Join(exp, "new.txt"), []byte("delta new\n"))
		verifyCommittedArchive(t, root, stage, target, "upd.7z", "", exp)
	})
}

func TestUpdateToStageZIPComment(t *testing.T) {
	fx := newUpdateFixture(t)
	archive := fx.createArchive(t, "old.zip", []string{"a", "-bso0", "-bsp0"})
	before := sha256File(t, archive)
	fp := updateTestFingerprint(t, archive)
	target, root, stage, w := stageAndStartWorker(t)
	items := inspectUpdateArchive(t, w, 1, archive, nil)
	idx := indexOfPath(t, items, "a.txt")
	w.send(t, updateTestRequest(2, stage, &updateToStageMsg{
		Archive: "commented.zip", Source: archive, Format: "zip",
		Comments: []updateCommentMsg{{Index: idx, Comment: "hello comment"}}, SourceFingerprint: &fp,
	}))
	res := finishUpdate(t, w, nil)
	requireUpdateOK(t, res, stage, "commented.zip", fp)
	updateSourceUnchanged(t, archive, before)
	exp := fx.expected(t, "exp")
	committed := verifyCommittedArchive(t, root, stage, target, "commented.zip", "", exp)
	listing := runOracle(t, "", "l", "-ba", "-slt", committed)
	if !strings.Contains(listing, "Comment = hello comment") {
		t.Fatalf("ZIP item comment missing from oracle listing:\n%s", listing)
	}
	// Other items keep empty comments.
	if strings.Count(listing, "Comment = hello comment") != 1 {
		t.Fatalf("item comment attached to more than one item:\n%s", listing)
	}
}

func TestUpdateToStageCommentsOnlyZIP(t *testing.T) {
	fx := newUpdateFixture(t)
	archive := fx.createArchive(t, "old.7z", []string{"a", "-bso0", "-bsp0"})
	fp := updateTestFingerprint(t, archive)
	_, _, stage, w := stageAndStartWorker(t)
	items := inspectUpdateArchive(t, w, 1, archive, nil)
	idx := indexOfPath(t, items, "a.txt")
	w.send(t, updateTestRequest(2, stage, &updateToStageMsg{
		Archive: "c.7z", Source: archive, Format: "7z",
		Comments: []updateCommentMsg{{Index: idx, Comment: "no comment storage"}}, SourceFingerprint: &fp,
	}))
	res := finishUpdate(t, w, nil)
	if res.frameType != "done" || res.done.Status != "unsupported" || res.done.UpdateReceipt != nil {
		t.Fatalf("7z comment should be unsupported without receipt: type=%s status=%s raw=%q", res.frameType, res.done.Status, res.raws[len(res.raws)-1])
	}
	requireStageMissing(t, stage, "c.7z")
}

func TestUpdateToStageEncryptedAndPreserved(t *testing.T) {
	const oldPass = "Old-Pass-1"
	const zipPass = "Zip-Pass-1"
	rollback := func(t *testing.T, archive string, fp updateFingerprintMsg, stage *safefs.Stage, w *workerProc, req *updateToStageMsg) {
		w.send(t, req)
		wrong := "Wrong-Pass-0"
		res := finishUpdate(t, w, func(p testMessage) *string {
			if p.Kind == updateSourcePasswordKind {
				return &wrong
			}
			return nil
		})
		if res.frameType != "done" || res.done.Status != "wrongPassword" || res.done.UpdateReceipt != nil {
			t.Fatalf("wrong password should fail without receipt: type=%s status=%s msg=%q", res.frameType, res.done.Status, res.done.Message)
		}
		requireStageMissing(t, stage, req.Archive)
		for _, raw := range res.raws {
			if bytes.Contains(raw, []byte(oldPass)) {
				t.Fatalf("password leaked in worker frame: %s", raw)
			}
		}
		if strings.Contains(w.stderr.String(), oldPass) {
			t.Fatalf("password leaked to stderr")
		}
	}
	t.Run("7z-aes-header-encrypted-rename", func(t *testing.T) {
		fx := newUpdateFixture(t)
		archive := fx.createArchive(t, "old-aes.7z", []string{"a", "-bso0", "-bsp0", "-mhe=on", "-p" + oldPass})
		before := sha256File(t, archive)
		fp := updateTestFingerprint(t, archive)
		target, root, stage, w := stageAndStartWorker(t)
		items := inspectUpdateArchive(t, w, 1, archive, answerPassword(oldPass))
		idx := indexOfPath(t, items, "dir/b.txt")
		w.send(t, updateTestRequest(2, stage, &updateToStageMsg{
			Archive: "aes-ren.7z", Source: archive, Format: "7z", Renames: []updateRenameMsg{{Index: idx, Path: "dir/renamed.txt"}},
			NeedsSourcePassword: true, SourceFingerprint: &fp,
		}))
		res := finishUpdate(t, w, answerPassword(oldPass))
		requireUpdateOK(t, res, stage, "aes-ren.7z", fp)
		if len(res.prompts) != 1 || res.prompts[0].Kind != updateSourcePasswordKind {
			t.Fatalf("password prompts = %+v, want one sourcePassword prompt", res.prompts)
		}
		updateSourceUnchanged(t, archive, before)
		for _, raw := range res.raws {
			if bytes.Contains(raw, []byte(oldPass)) {
				t.Fatalf("password leaked in worker frame: %s", raw)
			}
		}
		exp := fx.expected(t, "exp")
		if err := os.Rename(filepath.Join(exp, "dir", "b.txt"), filepath.Join(exp, "dir", "renamed.txt")); err != nil {
			t.Fatalf("rename expected: %v", err)
		}
		committed := verifyCommittedArchive(t, root, stage, target, "aes-ren.7z", oldPass, exp)
		if _, err := runOracleExpectFail("t", committed); err == nil {
			t.Fatalf("replacement 7z archive is not encrypted (oracle test without password succeeded)")
		}
	})
	t.Run("7z-aes-header-encrypted-add-solid", func(t *testing.T) {
		fx := newUpdateFixture(t)
		archive := fx.createArchive(t, "old-aes-solid.7z", []string{"a", "-bso0", "-bsp0", "-ms=on", "-mhe=on", "-p" + oldPass})
		fp := updateTestFingerprint(t, archive)
		target, root, stage, w := stageAndStartWorker(t)
		w.send(t, updateTestRequest(2, stage, &updateToStageMsg{
			Archive: "aes-add.7z", Source: archive, Format: "7z", UpdateMode: "addAndReplace",
			Inputs:              []updateInputMsg{{Source: filepath.Join(fx.newDir, "new.txt"), Path: "new.txt"}},
			NeedsSourcePassword: true, SourceFingerprint: &fp,
		}))
		res := finishUpdate(t, w, answerPassword(oldPass))
		requireUpdateOK(t, res, stage, "aes-add.7z", fp)
		exp := fx.expected(t, "exp")
		writeFile(t, filepath.Join(exp, "new.txt"), []byte("delta new\n"))
		verifyCommittedArchive(t, root, stage, target, "aes-add.7z", oldPass, exp)
	})
	t.Run("7z-aes-wrong-password", func(t *testing.T) {
		fx := newUpdateFixture(t)
		archive := fx.createArchive(t, "old-aes.7z", []string{"a", "-bso0", "-bsp0", "-mhe=on", "-p" + oldPass})
		fp := updateTestFingerprint(t, archive)
		_, _, stage, w := stageAndStartWorker(t)
		items := inspectUpdateArchive(t, w, 1, archive, answerPassword(oldPass))
		idx := indexOfPath(t, items, "dir/b.txt")
		rollback(t, archive, fp, stage, w, updateTestRequest(2, stage, &updateToStageMsg{
			Archive: "bad.7z", Source: archive, Format: "7z", DeleteIndices: []uint32{idx},
			NeedsSourcePassword: true, SourceFingerprint: &fp,
		}))
	})
	t.Run("7z-aes-source-prompt-missing", func(t *testing.T) {
		fx := newUpdateFixture(t)
		archive := fx.createArchive(t, "old-aes.7z", []string{"a", "-bso0", "-bsp0", "-mhe=on", "-p" + oldPass})
		fp := updateTestFingerprint(t, archive)
		_, _, stage, w := stageAndStartWorker(t)
		items := inspectUpdateArchive(t, w, 1, archive, answerPassword(oldPass))
		idx := indexOfPath(t, items, "dir/b.txt")
		w.send(t, updateTestRequest(2, stage, &updateToStageMsg{
			Archive: "cancelled.7z", Source: archive, Format: "7z", DeleteIndices: []uint32{idx},
			NeedsSourcePassword: true, SourceFingerprint: &fp,
		}))
		res := finishUpdate(t, w, func(testMessage) *string { return nil })
		if res.frameType != "done" || res.done.Status != "cancelled" || res.done.UpdateReceipt != nil {
			t.Fatalf("cancelled prompt should report cancelled without receipt: %+v", res.done)
		}
		requireStageMissing(t, stage, "cancelled.7z")
		requireAlive(t, w, new(uint64))
	})
	t.Run("zip-aes-rename-preserves-encryption", func(t *testing.T) {
		fx := newUpdateFixture(t)
		archive := fx.createArchive(t, "old-aes.zip", []string{"a", "-bso0", "-bsp0", "-mem=AES256", "-p" + zipPass})
		fp := updateTestFingerprint(t, archive)
		target, root, stage, w := stageAndStartWorker(t)
		items := inspectUpdateArchive(t, w, 1, archive, answerPassword(zipPass))
		idx := indexOfPath(t, items, "a.txt")
		w.send(t, updateTestRequest(2, stage, &updateToStageMsg{
			Archive: "aes-ren.zip", Source: archive, Format: "zip", Renames: []updateRenameMsg{{Index: idx, Path: "renamed.txt"}},
			NeedsSourcePassword: true, SourceFingerprint: &fp,
		}))
		res := finishUpdate(t, w, answerPassword(zipPass))
		requireUpdateOK(t, res, stage, "aes-ren.zip", fp)
		exp := fx.expected(t, "exp")
		if err := os.Rename(filepath.Join(exp, "a.txt"), filepath.Join(exp, "renamed.txt")); err != nil {
			t.Fatalf("rename expected: %v", err)
		}
		committed := verifyCommittedArchive(t, root, stage, target, "aes-ren.zip", zipPass, exp)
		if _, err := runOracleExpectFail("t", committed); err == nil {
			t.Fatalf("replacement ZIP archive is not encrypted (oracle test without password succeeded)")
		}
	})
	t.Run("zip-zipcrypto-preserved", func(t *testing.T) {
		fx := newUpdateFixture(t)
		archive := fx.createArchive(t, "old-zc.zip", []string{"a", "-bso0", "-bsp0", "-mem=ZipCrypto", "-p" + zipPass})
		fp := updateTestFingerprint(t, archive)
		target, root, stage, w := stageAndStartWorker(t)
		w.send(t, updateTestRequest(2, stage, &updateToStageMsg{
			Archive: "zc-upd.zip", Source: archive, Format: "zip", UpdateMode: "addAndReplace",
			Inputs:              []updateInputMsg{{Source: filepath.Join(fx.newDir, "new.txt"), Path: "new.txt"}},
			NeedsSourcePassword: true, SourceFingerprint: &fp,
		}))
		res := finishUpdate(t, w, answerPassword(zipPass))
		requireUpdateOK(t, res, stage, "zc-upd.zip", fp)
		exp := fx.expected(t, "exp")
		writeFile(t, filepath.Join(exp, "new.txt"), []byte("delta new\n"))
		committed := verifyCommittedArchive(t, root, stage, target, "zc-upd.zip", zipPass, exp)
		if _, err := runOracleExpectFail("t", committed); err == nil {
			t.Fatalf("replacement ZIP archive is not encrypted (oracle test without password succeeded)")
		}
	})
	t.Run("old-plain-new-password-role", func(t *testing.T) {
		const newPass = "New-Pass-9"
		fx := newUpdateFixture(t)
		archive := fx.createArchive(t, "old.7z", []string{"a", "-bso0", "-bsp0"})
		fp := updateTestFingerprint(t, archive)
		target, root, stage, w := stageAndStartWorker(t)
		w.send(t, updateTestRequest(2, stage, &updateToStageMsg{
			Archive: "newenc.7z", Source: archive, Format: "7z", UpdateMode: "addAndReplace",
			Inputs:     []updateInputMsg{{Source: filepath.Join(fx.newDir, "new.txt"), Path: "new.txt"}},
			Properties: []propertyMsg{{Name: "he", Value: "on"}}, NeedsNewPassword: true, SourceFingerprint: &fp,
		}))
		res := finishUpdate(t, w, answerPassword(newPass))
		requireUpdateOK(t, res, stage, "newenc.7z", fp)
		if len(res.prompts) != 1 || res.prompts[0].Kind != updateNewPasswordKind {
			t.Fatalf("password prompts = %+v, want one newPassword prompt", res.prompts)
		}
		for _, raw := range res.raws {
			if bytes.Contains(raw, []byte(newPass)) {
				t.Fatalf("new password leaked in worker frame: %s", raw)
			}
		}
		exp := fx.expected(t, "exp")
		writeFile(t, filepath.Join(exp, "new.txt"), []byte("delta new\n"))
		committed := verifyCommittedArchive(t, root, stage, target, "newenc.7z", newPass, exp)
		if _, err := runOracleExpectFail("t", committed); err == nil {
			t.Fatalf("new archive with he=on is readable without the password")
		}
	})
	t.Run("encrypted-password-change-rejected", func(t *testing.T) {
		fx := newUpdateFixture(t)
		archive := fx.createArchive(t, "old-aes.7z", []string{"a", "-bso0", "-bsp0", "-mhe=on", "-p" + oldPass})
		fp := updateTestFingerprint(t, archive)
		_, _, stage, w := stageAndStartWorker(t)
		items := inspectUpdateArchive(t, w, 1, archive, answerPassword(oldPass))
		idx := indexOfPath(t, items, "dir/b.txt")
		w.send(t, updateTestRequest(2, stage, &updateToStageMsg{
			Archive: "changed.7z", Source: archive, Format: "7z", DeleteIndices: []uint32{idx},
			NeedsSourcePassword: true, NeedsNewPassword: true, SourceFingerprint: &fp,
		}))
		res := finishUpdate(t, w, func(p testMessage) *string {
			if p.Kind == updateNewPasswordKind {
				v := "Different-Pass"
				return &v
			}
			v := oldPass
			return &v
		})
		if res.frameType != "done" || res.done.Status != "unsupported" || res.done.UpdateReceipt != nil {
			t.Fatalf("password change on encrypted archive should be unsupported: type=%s status=%s", res.frameType, res.done.Status)
		}
		requireStageMissing(t, stage, "changed.7z")
	})
}

// runOracleExpectFail runs 7zz and returns an error when it exits non-zero.
func runOracleExpectFail(args ...string) (string, error) {
	cmd := exec.Command(oracle7zzForTest(), args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func oracle7zzForTest() string {
	if p := os.Getenv("MYGOZIP_ORACLE_7ZZ"); p != "" {
		return p
	}
	return "/opt/homebrew/bin/7zz"
}

func TestUpdateToStageRejectsAndStaysAlive(t *testing.T) {
	fx := newUpdateFixture(t)
	archive := fx.createArchive(t, "old.7z", []string{"a", "-bso0", "-bsp0"})
	before := sha256File(t, archive)
	fp := updateTestFingerprint(t, archive)
	target, _, stage, w := stageAndStartWorker(t)
	items := inspectUpdateArchive(t, w, 1, archive, nil)
	delIdx := indexOfPath(t, items, "dir/b.txt")
	renIdx := indexOfPath(t, items, "a.txt")
	var nextID uint64 = 10
	send := func(msg *updateToStageMsg) updateFinish {
		t.Helper()
		nextID++
		w.send(t, updateTestRequest(nextID, stage, msg))
		return finishUpdate(t, w, nil)
	}
	cases := []struct {
		name     string
		msg      *updateToStageMsg
		code     string
		doneStat string
	}{
		{"missing-fingerprint", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", DeleteIndices: []uint32{delIdx}}, "invalidRequest", ""},
		{"bad-fingerprint-size", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", DeleteIndices: []uint32{delIdx}, SourceFingerprint: &updateFingerprintMsg{Size: fp.Size + 1, MTimeNano: fp.MTimeNano, HeaderSHA256: fp.HeaderSHA256}}, "sourceChanged", ""},
		{"bad-fingerprint-mtime", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", DeleteIndices: []uint32{delIdx}, SourceFingerprint: &updateFingerprintMsg{Size: fp.Size, MTimeNano: fp.MTimeNano + 1, HeaderSHA256: fp.HeaderSHA256}}, "sourceChanged", ""},
		{"bad-fingerprint-header", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", DeleteIndices: []uint32{delIdx}, SourceFingerprint: &updateFingerprintMsg{Size: fp.Size, MTimeNano: fp.MTimeNano, HeaderSHA256: strings.Repeat("0", 64)}}, "sourceChanged", ""},
		{"malformed-fingerprint", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", DeleteIndices: []uint32{delIdx}, SourceFingerprint: &updateFingerprintMsg{Size: fp.Size, MTimeNano: fp.MTimeNano, HeaderSHA256: "zz"}}, "invalidRequest", ""},
		{"source-dir", &updateToStageMsg{Archive: "x.7z", Source: fx.src, Format: "7z", DeleteIndices: []uint32{delIdx}, SourceFingerprint: &fp}, "sourceChanged", ""},
		{"input-unsafe-path", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", UpdateMode: "addAndReplace", Inputs: []updateInputMsg{{Source: filepath.Join(fx.newDir, "new.txt"), Path: "../new.txt"}}, SourceFingerprint: &fp}, "invalidRequest", ""},
		{"input-basename-mismatch", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", UpdateMode: "addAndReplace", Inputs: []updateInputMsg{{Source: filepath.Join(fx.newDir, "new.txt"), Path: "other.txt"}}, SourceFingerprint: &fp}, "invalidRequest", ""},
		{"input-missing", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", UpdateMode: "addAndReplace", Inputs: []updateInputMsg{{Source: filepath.Join(fx.base, "missing.txt"), Path: "missing.txt"}}, SourceFingerprint: &fp}, "inputChanged", ""},
		{"input-fingerprint-mismatch", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", UpdateMode: "addAndReplace", Inputs: []updateInputMsg{{Source: filepath.Join(fx.newDir, "new.txt"), Path: "new.txt", Size: ptrInt64(1), MTimeNano: ptrInt64(1)}}, SourceFingerprint: &fp}, "inputChanged", ""},
		{"input-bad-archive-path", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", UpdateMode: "addAndReplace", Inputs: []updateInputMsg{{Source: filepath.Join(fx.newDir, "new.txt"), Path: "/abs/new.txt"}}, SourceFingerprint: &fp}, "invalidRequest", ""},
		{"mix-inputs-and-delete", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", UpdateMode: "addAndReplace", Inputs: []updateInputMsg{{Source: filepath.Join(fx.newDir, "new.txt"), Path: "new.txt"}}, DeleteIndices: []uint32{delIdx}, SourceFingerprint: &fp}, "invalidRequest", ""},
		{"missing-mode-with-inputs", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", Inputs: []updateInputMsg{{Source: filepath.Join(fx.newDir, "new.txt"), Path: "new.txt"}}, SourceFingerprint: &fp}, "invalidRequest", ""},
		{"mode-without-inputs", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", DeleteIndices: []uint32{delIdx}, UpdateMode: "freshen", SourceFingerprint: &fp}, "invalidRequest", ""},
		{"unknown-mode", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", Inputs: []updateInputMsg{{Source: filepath.Join(fx.newDir, "new.txt"), Path: "new.txt"}}, UpdateMode: "explode", SourceFingerprint: &fp}, "invalidRequest", ""},
		{"no-operation", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", SourceFingerprint: &fp}, "invalidRequest", ""},
		{"rename-unsafe-path", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", Renames: []updateRenameMsg{{Index: renIdx, Path: "../evil.txt"}}, SourceFingerprint: &fp}, "invalidRequest", ""},
		{"rename-backslash", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", Renames: []updateRenameMsg{{Index: renIdx, Path: "a\\b.txt"}}, SourceFingerprint: &fp}, "invalidRequest", ""},
		{"duplicate-delete", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", DeleteIndices: []uint32{delIdx, delIdx}, SourceFingerprint: &fp}, "invalidRequest", ""},
		{"delete-and-rename-same-index", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", DeleteIndices: []uint32{renIdx}, Renames: []updateRenameMsg{{Index: renIdx, Path: "z.txt"}}, SourceFingerprint: &fp}, "invalidRequest", ""},
		{"duplicate-rename", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", Renames: []updateRenameMsg{{Index: renIdx, Path: "b.txt"}, {Index: renIdx, Path: "c.txt"}}, SourceFingerprint: &fp}, "invalidRequest", ""},
		{"two-comments", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", Comments: []updateCommentMsg{{Index: renIdx, Comment: "a"}, {Index: delIdx, Comment: "b"}}, SourceFingerprint: &fp}, "invalidRequest", ""},
		{"comment-too-long", &updateToStageMsg{Archive: "x.zip", Source: archive, Format: "zip", Comments: []updateCommentMsg{{Index: renIdx, Comment: strings.Repeat("x", updateMaxCommentBytes+1)}}, SourceFingerprint: &fp}, "invalidRequest", ""},
		{"rename-index-out-of-range", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", Renames: []updateRenameMsg{{Index: 1000, Path: "z.txt"}}, SourceFingerprint: &fp}, "", "failed"},
		{"delete-index-out-of-range", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", DeleteIndices: []uint32{1000}, SourceFingerprint: &fp}, "", "failed"},
		{"rename-collision", &updateToStageMsg{Archive: "x.7z", Source: archive, Format: "7z", Renames: []updateRenameMsg{{Index: renIdx, Path: "ü.txt"}}, SourceFingerprint: &fp}, "", "failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := send(tc.msg)
			if tc.code != "" {
				if res.frameType != "error" || res.errorCode != tc.code {
					t.Fatalf("want error %q, got type=%s code=%q msg=%q done=%+v", tc.code, res.frameType, res.errorCode, res.errorMsg, res.done)
				}
				if res.done.UpdateReceipt != nil {
					t.Fatalf("error frame carried an update receipt")
				}
			} else {
				if res.frameType != "done" || res.done.Status != tc.doneStat || res.done.UpdateReceipt != nil {
					t.Fatalf("want done status %q without receipt, got type=%s status=%q raw=%q", tc.doneStat, res.frameType, res.done.Status, res.raws[len(res.raws)-1])
				}
			}
			requireStageMissing(t, stage, tc.msg.Archive)
			updateSourceUnchanged(t, archive, before)
		})
	}
	if _, err := os.Stat(filepath.Join(target, "x.7z")); !os.IsNotExist(err) {
		t.Fatalf("failed update leaked a final target")
	}
	requireAlive(t, w, &nextID)
	// The worker still performs a real update after all rejected requests.
	w.send(t, updateTestRequest(nextID+1, stage, &updateToStageMsg{
		Archive: "after.7z", Source: archive, Format: "7z", DeleteIndices: []uint32{delIdx}, SourceFingerprint: &fp,
	}))
	res := finishUpdate(t, w, nil)
	requireUpdateOK(t, res, stage, "after.7z", fp)
}

func ptrInt64(v int64) *int64 { return &v }

func TestUpdateToStageRejectsSymlinkInput(t *testing.T) {
	fx := newUpdateFixture(t)
	archive := fx.createArchive(t, "old.7z", []string{"a", "-bso0", "-bsp0"})
	fp := updateTestFingerprint(t, archive)
	linkDir := filepath.Join(fx.base, "linkdir")
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	link := filepath.Join(linkDir, "link.txt")
	if err := os.Symlink(filepath.Join(fx.src, "a.txt"), link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	_, _, stage, w := stageAndStartWorker(t)
	w.send(t, updateTestRequest(1, stage, &updateToStageMsg{
		Archive: "x.7z", Source: archive, Format: "7z", UpdateMode: "addAndReplace",
		Inputs: []updateInputMsg{{Source: link, Path: "link.txt"}}, SourceFingerprint: &fp,
	}))
	res := finishUpdate(t, w, nil)
	if res.frameType != "error" || res.errorCode != "invalidRequest" || res.done.UpdateReceipt != nil {
		t.Fatalf("symlink input was not rejected: type=%s code=%q", res.frameType, res.errorCode)
	}
	requireStageMissing(t, stage, "x.7z")
	// A directory input containing a symlink is rejected too.
	linkDir2 := filepath.Join(fx.base, "linkdir2")
	writeFile(t, filepath.Join(linkDir2, "ok.txt"), []byte("ok\n"))
	if err := os.Symlink(filepath.Join(fx.src, "a.txt"), filepath.Join(linkDir2, "bad.txt")); err != nil {
		t.Fatalf("symlink 2: %v", err)
	}
	w.send(t, updateTestRequest(2, stage, &updateToStageMsg{
		Archive: "y.7z", Source: archive, Format: "7z", UpdateMode: "addAndReplace",
		Inputs: []updateInputMsg{{Source: linkDir2, Path: "linkdir2"}}, SourceFingerprint: &fp,
	}))
	res = finishUpdate(t, w, nil)
	if res.frameType != "error" || res.errorCode != "invalidRequest" {
		t.Fatalf("symlink inside input directory was not rejected: type=%s code=%q", res.frameType, res.errorCode)
	}
	requireStageMissing(t, stage, "y.7z")
}

func TestUpdateToStageSourceChangeDetected(t *testing.T) {
	// The source fingerprint is checked before opening and again before the
	// staged archive is closed. Replacing the source after the plan is stale.
	fx := newUpdateFixture(t)
	archive := fx.createArchive(t, "old.7z", []string{"a", "-bso0", "-bsp0"})
	fp := updateTestFingerprint(t, archive)
	_, _, stage, w := stageAndStartWorker(t)
	// Change only the mtime; the old fingerprint no longer matches.
	later := time.Now().Add(2 * time.Hour)
	if err := os.Chtimes(archive, later, later); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	w.send(t, updateTestRequest(1, stage, &updateToStageMsg{
		Archive: "stale.7z", Source: archive, Format: "7z", UpdateMode: "addAndReplace",
		Inputs: []updateInputMsg{{Source: filepath.Join(fx.newDir, "new.txt"), Path: "new.txt"}}, SourceFingerprint: &fp,
	}))
	res := finishUpdate(t, w, nil)
	if res.frameType != "error" || res.errorCode != "sourceChanged" {
		t.Fatalf("stale source was not rejected: type=%s code=%q", res.frameType, res.errorCode)
	}
	requireStageMissing(t, stage, "stale.7z")
}

func TestUpdateToStageQuotaAndCancel(t *testing.T) {
	t.Run("stage-quota", func(t *testing.T) {
		fx := newUpdateFixture(t)
		archive := fx.createArchive(t, "old.7z", []string{"a", "-bso0", "-bsp0"})
		fp := updateTestFingerprint(t, archive)
		_, _, stage, w := stageAndStartWorker(t)
		w.send(t, updateTestRequest(1, stage, &updateToStageMsg{
			Archive: "quota.7z", Source: archive, Format: "7z", UpdateMode: "addAndReplace",
			Inputs:            []updateInputMsg{{Source: filepath.Join(fx.newDir, "new.txt"), Path: "new.txt"}},
			SourceFingerprint: &fp, Limits: tinyStageLimits(),
		}))
		res := finishUpdate(t, w, nil)
		if res.frameType != "error" || res.errorCode != "quotaExceeded" || res.done.UpdateReceipt != nil {
			t.Fatalf("expected quotaExceeded error frame, got type=%s code=%q raw=%q", res.frameType, res.errorCode, res.raws[len(res.raws)-1])
		}
		requireStageMissing(t, stage, "quota.7z")
		requireAlive(t, w, new(uint64))
	})
	t.Run("cancel-mid-write", func(t *testing.T) {
		fx := newUpdateFixture(t)
		archive := fx.createArchive(t, "old.7z", []string{"a", "-bso0", "-bsp0"})
		before := sha256File(t, archive)
		fp := updateTestFingerprint(t, archive)
		big := filepath.Join(fx.base, "big.bin")
		writeFile(t, big, deterministicBytes("update-cancel", 24<<20))
		_, _, stage, w := stageAndStartWorker(t)
		w.send(t, updateTestRequest(1, stage, &updateToStageMsg{
			Archive: "big.7z", Source: archive, Format: "7z", UpdateMode: "addAndReplace",
			Inputs:            []updateInputMsg{{Source: big, Path: "big.bin"}},
			Properties:        []propertyMsg{{Name: "x", Value: "9"}, {Name: "0", Value: "LZMA2"}},
			SourceFingerprint: &fp,
		}))
		cancelled := false
		var last updateFinish
		deadline := time.After(testTimeout)
		for {
			select {
			case <-deadline:
				t.Fatalf("timed out waiting for cancel result; stderr: %s", w.stderr.String())
			default:
			}
			rm := w.next(t)
			last.raws = append(last.raws, rm.raw)
			switch rm.m.Type {
			case "progress":
				last.progress++
				if !cancelled {
					cancelled = true
					w.send(t, cancelMsg{Type: "cancel"})
				}
			case "prompt":
				t.Fatalf("unexpected prompt while adding a plain input")
			case "itemFailure":
				last.failures = append(last.failures, rm)
			case "done":
				if err := json.Unmarshal(rm.raw, &last.done); err != nil {
					t.Fatalf("decode done: %v", err)
				}
				last.frameType = "done"
				goto doneWait
			case "error":
				last.frameType = "error"
				goto doneWait
			}
		}
	doneWait:
		if cancelled {
			if last.frameType != "done" || last.done.Status != "cancelled" || last.done.UpdateReceipt != nil {
				t.Fatalf("cancel mid-write should end cancelled without receipt: type=%s status=%s msg=%q", last.frameType, last.done.Status, last.done.Message)
			}
			requireStageMissing(t, stage, "big.7z")
		} else {
			t.Skipf("update finished before any progress frame allowed a cancel")
		}
		updateSourceUnchanged(t, archive, before)
		requireAlive(t, w, new(uint64))
	})
}

func tinyStageLimits() *resourcebudget.Limits {
	return &resourcebudget.Limits{TotalBytes: 1}
}
