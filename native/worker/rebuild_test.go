package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"mygozip/internal/resourcebudget"
	"mygozip/internal/safefs"
)

// ---- rebuild/raw test helpers -------------------------------------------

type rebuildTestReceipt struct {
	Operation          string `json:"operation"`
	StageIdentity      string `json:"stageIdentity"`
	StagedArchive      string `json:"stagedArchive"`
	SourceSize         int64  `json:"sourceSize"`
	SourceMTimeNano    int64  `json:"sourceMTimeNano"`
	SourceHeaderSHA256 string `json:"sourceHeaderSha256"`
	OutputItemCount    uint32 `json:"outputItemCount"`
	CopyCount          uint32 `json:"copyCount"`
	PasswordMode       string `json:"passwordMode"`
	Cipher             string `json:"cipher"`
	SpoolBytes         uint64 `json:"spoolBytes"`
}

type rebuildTestDone struct {
	Type           string              `json:"type"`
	ID             uint64              `json:"id"`
	Status         string              `json:"status"`
	Message        string              `json:"message"`
	FileCount      *uint64             `json:"fileCount"`
	FolderCount    *uint64             `json:"folderCount"`
	FailureCount   *uint64             `json:"failureCount"`
	Archive        *ArchiveInfo        `json:"archive"`
	UpdateReceipt  *updateTestReceipt  `json:"updateReceipt"`
	RebuildReceipt *rebuildTestReceipt `json:"rebuildReceipt"`
}

type rebuildFinish struct {
	done      rebuildTestDone
	frameType string
	errorCode string
	errorMsg  string
	prompts   []updateTestPrompt
	progress  int
	failures  []recvMsg
	raws      [][]byte
}

func finishRebuild(t *testing.T, w *workerProc, answer func(testMessage) *string) rebuildFinish {
	t.Helper()
	out := rebuildFinish{}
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
				t.Fatalf("decode rebuild done: %v: %s", err, rm.raw)
			}
			out.frameType = "done"
			return out
		case "error":
			var e struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(rm.raw, &e); err != nil {
				t.Fatalf("decode rebuild error: %v: %s", err, rm.raw)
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

type rebuildFixture struct {
	base string
	src  string
}

func newRebuildFixture(t *testing.T) *rebuildFixture {
	t.Helper()
	base := t.TempDir()
	fx := &rebuildFixture{base: base, src: filepath.Join(base, "src")}
	writeFile(t, filepath.Join(fx.src, "a.txt"), []byte("alpha one\n"))
	writeFile(t, filepath.Join(fx.src, "dir", "b.txt"), []byte("beta two\n"))
	writeFile(t, filepath.Join(fx.src, "dir", "sub", "c.txt"), []byte("gamma three\n"))
	writeFile(t, filepath.Join(fx.src, "run.sh"), []byte("#!/bin/sh\necho hi\n"))
	writeFile(t, filepath.Join(fx.src, "ü.txt"), []byte("unicode 内容\n"))
	if err := os.Chmod(filepath.Join(fx.src, "run.sh"), 0o755); err != nil {
		t.Fatalf("chmod run.sh: %v", err)
	}
	if err := os.Symlink("b.txt", filepath.Join(fx.src, "dir", "link.txt")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	return fx
}

func (fx *rebuildFixture) create(t *testing.T, name string, switches ...string) string {
	t.Helper()
	archive := filepath.Join(fx.base, name)
	args := []string{"a", "-snl", "-bso0", "-bsp0"}
	args = append(args, switches...)
	args = append(args, archive, "a.txt", "dir", "run.sh", "ü.txt")
	runOracle(t, fx.src, args...)
	return archive
}

func (fx *rebuildFixture) appendFile(t *testing.T, archive, name string, switches ...string) {
	t.Helper()
	args := []string{"a", "-snl", "-bso0", "-bsp0"}
	args = append(args, switches...)
	args = append(args, archive, name)
	runOracle(t, fx.src, args...)
}

func rebuildMsg(stage *safefs.Stage, id uint64, archive string, source string, fp updateFingerprintMsg) *rebuildToStageMsg {
	return &rebuildToStageMsg{
		Type: "rebuildToStage", ID: id, StageFD: 3, StageIdentity: stage.Identity().String(),
		Archive: archive, Source: source, Format: strings.TrimPrefix(filepath.Ext(source), "."),
		SourceFingerprint: &fp,
	}
}

func runRebuild(t *testing.T, w *workerProc, stage *safefs.Stage, id uint64, msg *rebuildToStageMsg, answer func(testMessage) *string) rebuildFinish {
	t.Helper()
	msg.Type = "rebuildToStage"
	msg.ID = id
	msg.StageFD = 3
	msg.StageIdentity = stage.Identity().String()
	w.send(t, msg)
	return finishRebuild(t, w, answer)
}

func requireRebuildOK(t *testing.T, res rebuildFinish, stage *safefs.Stage, rel string, fp updateFingerprintMsg, mode, cipher string, items, copies int, spoolBytes int64) rebuildTestReceipt {
	t.Helper()
	if res.frameType != "done" || res.done.Status != "ok" {
		t.Fatalf("rebuildToStage did not succeed: type=%s status=%s msg=%q code=%s error=%q raw=%s", res.frameType, res.done.Status, res.done.Message, res.errorCode, res.errorMsg, lastRaw(res.raws))
	}
	if res.done.RebuildReceipt == nil {
		t.Fatalf("rebuildToStage success is missing rebuildReceipt: %s", lastRaw(res.raws))
	}
	r := *res.done.RebuildReceipt
	if r.Operation != "rebuildToStage" || r.StageIdentity != stage.Identity().String() || r.StagedArchive != rel {
		t.Fatalf("receipt identity mismatch: %+v", r)
	}
	if r.SourceSize != fp.Size || r.SourceMTimeNano != fp.MTimeNano || r.SourceHeaderSHA256 != strings.ToLower(fp.HeaderSHA256) {
		t.Fatalf("receipt source fingerprint mismatch: got %+v want %+v", r, fp)
	}
	if r.PasswordMode != mode || r.Cipher != cipher {
		t.Fatalf("receipt password mode/cipher = %q/%q, want %q/%q", r.PasswordMode, r.Cipher, mode, cipher)
	}
	if int(r.OutputItemCount) != items || int(r.CopyCount) != copies {
		t.Fatalf("receipt outputItemCount/copyCount = %d/%d, want %d/%d", r.OutputItemCount, r.CopyCount, items, copies)
	}
	if spoolBytes >= 0 && int64(r.SpoolBytes) != spoolBytes {
		t.Fatalf("receipt spoolBytes = %d, want %d", r.SpoolBytes, spoolBytes)
	}
	if res.done.FileCount == nil || res.done.FolderCount == nil || res.done.FailureCount == nil || *res.done.FailureCount != 0 || len(res.failures) != 0 {
		t.Fatalf("rebuild counts are not closed clean: %+v failures=%d", res.done, len(res.failures))
	}
	return r
}

func lastRaw(raws [][]byte) string {
	if len(raws) == 0 {
		return "<none>"
	}
	return string(raws[len(raws)-1])
}

func requireRebuildError(t *testing.T, res rebuildFinish, code string) {
	t.Helper()
	if res.frameType != "error" || res.errorCode != code {
		t.Fatalf("expected error code %q, got type=%s code=%s msg=%q done=%s", code, res.frameType, res.errorCode, res.errorMsg, lastRaw(res.raws))
	}
}

func stagePaths(t *testing.T, stage *safefs.Stage) []string {
	t.Helper()
	entries, err := stage.Entries(context.Background())
	if err != nil {
		t.Fatalf("Stage.Entries: %v", err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Path.String())
	}
	sort.Strings(out)
	return out
}

func requireNoSpoolEntries(t *testing.T, stage *safefs.Stage) {
	t.Helper()
	for _, p := range stagePaths(t, stage) {
		if strings.HasPrefix(strings.ToLower(p), rebuildSpoolPrefix) {
			t.Fatalf("stage still contains rebuild spool entry %q: %v", p, stagePaths(t, stage))
		}
	}
}

func requireRebuildStageEmpty(t *testing.T, stage *safefs.Stage) {
	t.Helper()
	if got := stagePaths(t, stage); len(got) != 0 {
		t.Fatalf("stage is not empty after failed rebuild: %v", got)
	}
}

func extractRebuildOracle(t *testing.T, archive, password string) string {
	t.Helper()
	if password == "" {
		runOracle(t, "", "t", archive)
	} else {
		runOracle(t, "", "t", "-p"+password, archive)
	}
	out := filepath.Join(t.TempDir(), "out")
	args := []string{"x", "-y", "-bso0", "-bsp0"}
	if password != "" {
		args = append(args, "-p"+password)
	}
	args = append(args, "-o"+out, archive)
	runOracle(t, "", args...)
	return out
}

func requireOracleFails(t *testing.T, archive string, extra ...string) {
	t.Helper()
	args := append([]string{"t"}, extra...)
	args = append(args, archive)
	cmd := exec.Command(oracle7zz(t), args...)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("oracle %v unexpectedly succeeded: %s", args, out)
	}
}

// requireRebuildTree compares extracted content, symlink targets and the
// executable bit against the fixture source tree.
func requireRebuildTree(t *testing.T, out string) {
	t.Helper()
	for rel, want := range map[string]string{
		"a.txt":         "alpha one\n",
		"dir/b.txt":     "beta two\n",
		"dir/sub/c.txt": "gamma three\n",
		"run.sh":        "#!/bin/sh\necho hi\n",
		"ü.txt":         "unicode 内容\n",
	} {
		got, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(rel)))
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v; want %q", rel, got, err, want)
		}
	}
	target, err := os.Readlink(filepath.Join(out, "dir", "link.txt"))
	if err != nil || target != "b.txt" {
		t.Fatalf("dir/link.txt target = %q, %v; want b.txt", target, err)
	}
	fi, err := os.Lstat(filepath.Join(out, "run.sh"))
	if err != nil || fi.Mode().Perm()&0o111 == 0 {
		t.Fatalf("run.sh mode = %v, %v; want executable", fi, err)
	}
}

func requireStageOnly(t *testing.T, stage *safefs.Stage, paths ...string) {
	t.Helper()
	sort.Strings(paths)
	if got := stagePaths(t, stage); strings.Join(got, "|") != strings.Join(paths, "|") {
		t.Fatalf("stage entries = %v, want %v", got, paths)
	}
}

func writeGoCommentZip(t *testing.T, path string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if err := zw.SetComment("root-comment-xyz"); err != nil {
		t.Fatalf("SetComment: %v", err)
	}
	add := func(name, comment string, mode os.FileMode, body string) {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate, Comment: comment}
		h.SetMode(mode)
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatalf("CreateHeader %s: %v", name, err)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	add("a.txt", "item-comment-a", 0o644, "alpha one\n")
	add("link.txt", "link-comment", os.ModeSymlink|0o777, "a.txt")
	if err := zw.SetComment("root-comment-xyz"); err != nil {
		t.Fatalf("SetComment 2: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	writeFile(t, path, buf.Bytes())
}

func TestRebuildToStagePlainPreserves(t *testing.T) {
	cases := []struct {
		name     string
		file     string
		switches []string
		solid    bool
	}{
		{"7z-plain", "plain.7z", nil, false},
		{"7z-solid", "solid.7z", []string{"-ms=on"}, true},
		{"7z-copy-codec", "copycodec.7z", []string{"-m0=Copy"}, false},
		{"zip-plain", "plain.zip", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newRebuildFixture(t)
			archive := fx.create(t, tc.file, tc.switches...)
			before := sha256File(t, archive)
			fp := updateTestFingerprint(t, archive)
			target, root, stage, w := stageAndStartWorker(t)
			rel := "rebuilt" + filepath.Ext(tc.file)
			res := runRebuild(t, w, stage, 1, rebuildMsg(stage, 1, rel, archive, fp), nil)
			if len(res.prompts) != 0 {
				t.Fatalf("plain archive prompted %d times", len(res.prompts))
			}
			requireRebuildOK(t, res, stage, rel, fp, "keep", "plain", 8, 0, 69)
			requireStageOnly(t, stage, rel)
			commitStagedArchive(t, root, stage, rel)
			outPath := filepath.Join(target, rel)
			out := extractRebuildOracle(t, outPath, "")
			requireRebuildTree(t, out)
			if tc.solid {
				list := runOracle(t, "", "l", "-slt", outPath)
				if !strings.Contains(list, "Solid = +") || !strings.Contains(list, "Blocks = 1") {
					t.Fatalf("solid archive was not preserved:\n%s", list)
				}
			}
			updateSourceUnchanged(t, archive, before)
			if code := w.waitExit(t); code != 0 {
				t.Fatalf("worker exit %d: %s", code, w.stderr.String())
			}
		})
	}
}

func TestRebuildZipCommentsAndSymlinkMode(t *testing.T) {
	fx := newRebuildFixture(t)
	archive := filepath.Join(fx.base, "comments.zip")
	writeGoCommentZip(t, archive)
	before := sha256File(t, archive)
	fp := updateTestFingerprint(t, archive)
	target, root, stage, w := stageAndStartWorker(t)
	rel := "comments-out.zip"
	res := runRebuild(t, w, stage, 1, rebuildMsg(stage, 1, rel, archive, fp), nil)
	requireRebuildOK(t, res, stage, rel, fp, "keep", "plain", 2, 0, -1)
	requireStageOnly(t, stage, rel)
	commitStagedArchive(t, root, stage, rel)
	outPath := filepath.Join(target, rel)
	runOracle(t, "", "t", outPath)
	zr, err := zip.OpenReader(outPath)
	if err != nil {
		t.Fatalf("open rebuilt zip: %v", err)
	}
	defer zr.Close()
	if zr.Comment != "root-comment-xyz" {
		t.Fatalf("root zip comment = %q, want root-comment-xyz", zr.Comment)
	}
	byName := map[string]*zip.File{}
	for _, f := range zr.File {
		byName[f.Name] = f
	}
	if f := byName["a.txt"]; f == nil || f.Comment != "item-comment-a" {
		t.Fatalf("a.txt item comment lost: %+v", f)
	}
	if f := byName["link.txt"]; f == nil || f.Comment != "link-comment" {
		t.Fatalf("link.txt item comment lost: %+v", f)
	}
	lf := byName["link.txt"]
	if lf == nil || lf.Mode()&os.ModeSymlink == 0 || lf.Mode().Perm()&0o777 != 0o777 {
		t.Fatalf("link.txt mode = %v, want symlink 0777", lf.Mode())
	}
	rc, err := lf.Open()
	if err != nil {
		t.Fatalf("open link payload: %v", err)
	}
	payload, _ := io.ReadAll(rc)
	rc.Close()
	if string(payload) != "a.txt" {
		t.Fatalf("link.txt payload = %q, want a.txt", payload)
	}
	updateSourceUnchanged(t, archive, before)
}

func TestRebuildCopyRenameDelete(t *testing.T) {
	fx := newRebuildFixture(t)
	archive := fx.create(t, "plain.7z")
	before := sha256File(t, archive)
	fp := updateTestFingerprint(t, archive)
	target, root, stage, w := stageAndStartWorker(t)
	items := inspectUpdateArchive(t, w, 1, archive, nil)
	if len(items) != 8 {
		t.Fatalf("old item count = %d, want 8", len(items))
	}
	aIdx := indexOfPath(t, items, "a.txt")
	dirIdx := indexOfPath(t, items, "dir")
	uIdx := indexOfPath(t, items, "ü.txt")
	rel := "copy.7z"
	msg := rebuildMsg(stage, 2, rel, archive, fp)
	msg.DeleteIndices = []uint32{uIdx}
	msg.Renames = []updateRenameMsg{{Index: aIdx, Path: "renamed-a.txt"}}
	msg.Copies = []rebuildCopyMsg{{SourceIndex: aIdx, Path: "copy-a.txt"}, {SourceIndex: dirIdx, Path: "dir2"}}
	res := runRebuild(t, w, stage, 2, msg, nil)
	requireRebuildOK(t, res, stage, rel, fp, "keep", "plain", 13, 2, 69-15)
	requireStageOnly(t, stage, rel)
	commitStagedArchive(t, root, stage, rel)
	outPath := filepath.Join(target, rel)
	out := extractRebuildOracle(t, outPath, "")
	want := map[string]string{
		"renamed-a.txt":  "alpha one\n",
		"copy-a.txt":     "alpha one\n",
		"dir/b.txt":      "beta two\n",
		"dir/sub/c.txt":  "gamma three\n",
		"dir2/b.txt":     "beta two\n",
		"dir2/sub/c.txt": "gamma three\n",
		"run.sh":         "#!/bin/sh\necho hi\n",
	}
	for f, body := range want {
		got, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(f)))
		if err != nil || string(got) != body {
			t.Fatalf("%s = %q, %v; want %q", f, got, err, body)
		}
	}
	if _, err := os.Lstat(filepath.Join(out, "ü.txt")); !os.IsNotExist(err) {
		t.Fatalf("deleted item still present: %v", err)
	}
	for _, l := range []string{"dir/link.txt", "dir2/link.txt"} {
		target, err := os.Readlink(filepath.Join(out, filepath.FromSlash(l)))
		if err != nil || target != "b.txt" {
			t.Fatalf("%s target = %q, %v; want b.txt", l, target, err)
		}
	}
	updateSourceUnchanged(t, archive, before)
}

func TestRebuildRenameDirCascadeAndDeleteDir(t *testing.T) {
	fx := newRebuildFixture(t)
	archive := fx.create(t, "plain.7z")
	fp := updateTestFingerprint(t, archive)
	target, root, stage, w := stageAndStartWorker(t)
	items := inspectUpdateArchive(t, w, 1, archive, nil)
	dirIdx := indexOfPath(t, items, "dir")
	rel := "moved.7z"
	msg := rebuildMsg(stage, 2, rel, archive, fp)
	msg.Renames = []updateRenameMsg{{Index: dirIdx, Path: "moved"}}
	res := runRebuild(t, w, stage, 2, msg, nil)
	requireRebuildOK(t, res, stage, rel, fp, "keep", "plain", 8, 0, 69)
	commitStagedArchive(t, root, stage, rel)
	out := extractRebuildOracle(t, filepath.Join(target, rel), "")
	if _, err := os.Stat(filepath.Join(out, "dir")); !os.IsNotExist(err) {
		t.Fatalf("old dir path still present: %v", err)
	}
	for _, f := range []string{"moved/b.txt", "moved/sub/c.txt"} {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(f))); err != nil {
			t.Fatalf("renamed child %s missing: %v", f, err)
		}
	}
	if targetPath, err := os.Readlink(filepath.Join(out, "moved", "link.txt")); err != nil || targetPath != "b.txt" {
		t.Fatalf("moved link target = %q, %v", targetPath, err)
	}

	// Deleting a directory cascades to its old descendants.
	target2, root2, stage2, w2 := stageAndStartWorker(t)
	rel2 := "deleted.7z"
	msg = rebuildMsg(stage2, 1, rel2, archive, fp)
	msg.DeleteIndices = []uint32{dirIdx}
	res = runRebuild(t, w2, stage2, 1, msg, nil)
	requireRebuildOK(t, res, stage2, rel2, fp, "keep", "plain", 3, 0, 69-26)
	commitStagedArchive(t, root2, stage2, rel2)
	out2 := extractRebuildOracle(t, filepath.Join(target2, rel2), "")
	if _, err := os.Stat(filepath.Join(out2, "dir")); !os.IsNotExist(err) {
		t.Fatalf("deleted directory remains: %v", err)
	}
	for _, f := range []string{"a.txt", "run.sh", "ü.txt"} {
		if _, err := os.Stat(filepath.Join(out2, f)); err != nil {
			t.Fatalf("kept file %s missing: %v", f, err)
		}
	}
}

var _ = errors.Is
var _ = sha256.New
var _ = hex.EncodeToString
var _ = resourcebudget.Limits{}

func pstr(s string) *string { return &s }

func answerQueue(t *testing.T, values ...*string) func(testMessage) *string {
	t.Helper()
	i := 0
	return func(testMessage) *string {
		if i >= len(values) {
			t.Fatalf("unexpected extra password prompt (already answered %d)", i)
		}
		v := values[i]
		i++
		return v
	}
}

func createNamedArchive(t *testing.T, fx *rebuildFixture, name string) string {
	t.Helper()
	switch name {
	case "aes-header.7z":
		return fx.create(t, name, "-pPass-1", "-mhe=on")
	case "aes-data.7z":
		return fx.create(t, name, "-pPass-1")
	case "aes-solid.7z":
		return fx.create(t, name, "-pPass-1", "-mhe=on", "-ms=on")
	case "aes.zip":
		return fx.create(t, name, "-pPass-1", "-mem=AES256")
	case "zc.zip":
		return fx.create(t, name, "-pPass-1", "-mem=ZipCrypto")
	case "solid.7z":
		return fx.create(t, name, "-ms=on")
	case "mixedsrc.zip", "mixedsrc-zc.zip", "mixedsrc.7z":
		base := "plain.zip"
		if strings.HasPrefix(name, "mixedsrc.7z") {
			base = "plain.7z"
		}
		archive := fx.create(t, base)
		writeFile(t, filepath.Join(fx.src, "new.txt"), []byte("new mixed item\n"))
		if strings.HasPrefix(name, "mixedsrc-zc") {
			fx.appendFile(t, archive, "new.txt", "-pPass-1", "-mem=ZipCrypto")
		} else if strings.HasSuffix(name, ".zip") {
			fx.appendFile(t, archive, "new.txt", "-pPass-1", "-mem=AES256")
		} else {
			fx.appendFile(t, archive, "new.txt", "-pPass-1")
		}
		return archive
	default:
		return fx.create(t, name)
	}
}

func TestRebuildEncryptionModes(t *testing.T) {
	type cryptoCase struct {
		name            string
		base            string
		mode            string
		props           []propertyMsg
		needsSource     bool
		answers         []*string
		wantPrompts     []string
		wantCipher      string
		outPass         string
		wantEncrypted   int
		listContains    []string
		listNotContains []string
		wantHeaderEnc   bool
		wantReject      string
	}
	cases := []cryptoCase{
		{name: "7z-plain-keep", base: "plain.7z", mode: "keep", wantCipher: "plain", wantEncrypted: 0},
		{name: "7z-header-keep", base: "aes-header.7z", mode: "keep", needsSource: true, answers: []*string{pstr("Pass-1")}, wantPrompts: []string{"sourcePassword"}, wantCipher: "7zAES", outPass: "Pass-1", wantEncrypted: 6, listContains: []string{"7zAES"}, wantHeaderEnc: true},
		{name: "7z-header-none", base: "aes-header.7z", mode: "none", needsSource: true, answers: []*string{pstr("Pass-1")}, wantPrompts: []string{"sourcePassword"}, wantCipher: "plain", wantEncrypted: 0},
		{name: "7z-header-set", base: "aes-header.7z", mode: "set", needsSource: true, answers: []*string{pstr("Pass-1"), pstr("NewPass-2")}, wantPrompts: []string{"sourcePassword", "newPassword"}, wantCipher: "7zAES", outPass: "NewPass-2", wantEncrypted: 6, listContains: []string{"7zAES"}, wantHeaderEnc: true},
		{name: "7z-data-keep", base: "aes-data.7z", mode: "keep", answers: []*string{pstr("Pass-1")}, wantPrompts: []string{"sourcePassword"}, wantCipher: "7zAES", outPass: "Pass-1", wantEncrypted: 6, listContains: []string{"7zAES"}},
		{name: "7z-data-none", base: "aes-data.7z", mode: "none", answers: []*string{pstr("Pass-1")}, wantPrompts: []string{"sourcePassword"}, wantCipher: "plain", wantEncrypted: 0},
		{name: "7z-data-set", base: "aes-data.7z", mode: "set", answers: []*string{pstr("Pass-1"), pstr("NewPass-2")}, wantPrompts: []string{"sourcePassword", "newPassword"}, wantCipher: "7zAES", outPass: "NewPass-2", wantEncrypted: 6, listContains: []string{"7zAES"}},
		{name: "7z-solid-keep", base: "aes-solid.7z", mode: "keep", needsSource: true, answers: []*string{pstr("Pass-1")}, wantPrompts: []string{"sourcePassword"}, wantCipher: "7zAES", outPass: "Pass-1", wantEncrypted: 6, listContains: []string{"7zAES", "Solid = +", "Blocks = 1"}, wantHeaderEnc: true},
		{name: "7z-plain-set", base: "plain.7z", mode: "set", answers: []*string{pstr("NewPass-2")}, wantPrompts: []string{"newPassword"}, wantCipher: "7zAES", outPass: "NewPass-2", wantEncrypted: 6, listContains: []string{"7zAES"}},
		{name: "7z-solid-set", base: "solid.7z", mode: "set", answers: []*string{pstr("NewPass-2")}, wantPrompts: []string{"newPassword"}, wantCipher: "7zAES", outPass: "NewPass-2", wantEncrypted: 6, listContains: []string{"7zAES", "Solid = +", "Blocks = 1"}},
		{name: "zip-aes-keep", base: "aes.zip", mode: "keep", answers: []*string{pstr("Pass-1")}, wantPrompts: []string{"sourcePassword"}, wantCipher: "AES256", outPass: "Pass-1", wantEncrypted: 6, listContains: []string{"AES-256"}, listNotContains: []string{"ZipCrypto"}},
		{name: "zip-aes-none", base: "aes.zip", mode: "none", answers: []*string{pstr("Pass-1")}, wantPrompts: []string{"sourcePassword"}, wantCipher: "plain", wantEncrypted: 0},
		{name: "zip-aes-set", base: "aes.zip", mode: "set", answers: []*string{pstr("Pass-1"), pstr("NewPass-2")}, wantPrompts: []string{"sourcePassword", "newPassword"}, wantCipher: "AES256", outPass: "NewPass-2", wantEncrypted: 6, listContains: []string{"AES-256"}},
		{name: "zip-zc-keep", base: "zc.zip", mode: "keep", answers: []*string{pstr("Pass-1")}, wantPrompts: []string{"sourcePassword"}, wantCipher: "ZipCrypto", outPass: "Pass-1", wantEncrypted: 6, listContains: []string{"ZipCrypto"}, listNotContains: []string{"AES-256"}},
		{name: "zip-zc-set-preserves", base: "zc.zip", mode: "set", answers: []*string{pstr("Pass-1"), pstr("NewPass-2")}, wantPrompts: []string{"sourcePassword", "newPassword"}, wantCipher: "ZipCrypto", outPass: "NewPass-2", wantEncrypted: 6, listContains: []string{"ZipCrypto"}, listNotContains: []string{"AES-256"}},
		{name: "zip-zc-set-explicit-aes", base: "zc.zip", mode: "set", props: []propertyMsg{{Name: "em", Value: "AES256"}}, answers: []*string{pstr("Pass-1"), pstr("NewPass-2")}, wantPrompts: []string{"sourcePassword", "newPassword"}, wantCipher: "AES256", outPass: "NewPass-2", wantEncrypted: 6, listContains: []string{"AES-256"}, listNotContains: []string{"ZipCrypto"}},
		{name: "zip-plain-set-default-aes", base: "plain.zip", mode: "set", answers: []*string{pstr("NewPass-2")}, wantPrompts: []string{"newPassword"}, wantCipher: "AES256", outPass: "NewPass-2", wantEncrypted: 6, listContains: []string{"AES-256"}, listNotContains: []string{"ZipCrypto"}},
		{name: "zip-plain-set-explicit-zc", base: "plain.zip", mode: "set", props: []propertyMsg{{Name: "em", Value: "ZipCrypto"}}, answers: []*string{pstr("NewPass-2")}, wantPrompts: []string{"newPassword"}, wantCipher: "ZipCrypto", outPass: "NewPass-2", wantEncrypted: 6, listContains: []string{"ZipCrypto"}, listNotContains: []string{"AES-256"}},
		{name: "zip-mixed-keep-rejected", base: "mixedsrc.zip", mode: "keep", wantPrompts: nil, wantReject: "unsupported"},
		{name: "zip-mixed-none", base: "mixedsrc.zip", mode: "none", answers: []*string{pstr("Pass-1")}, wantPrompts: []string{"sourcePassword"}, wantCipher: "plain", wantEncrypted: 0},
		{name: "zip-mixed-set", base: "mixedsrc.zip", mode: "set", answers: []*string{pstr("Pass-1"), pstr("NewPass-2")}, wantPrompts: []string{"sourcePassword", "newPassword"}, wantCipher: "AES256", outPass: "NewPass-2", wantEncrypted: 7, listContains: []string{"AES-256"}},
		{name: "zip-mixed-zc-set", base: "mixedsrc-zc.zip", mode: "set", answers: []*string{pstr("Pass-1"), pstr("NewPass-2")}, wantPrompts: []string{"sourcePassword", "newPassword"}, wantCipher: "ZipCrypto", outPass: "NewPass-2", wantEncrypted: 7, listContains: []string{"ZipCrypto"}, listNotContains: []string{"AES-256"}},
		{name: "7z-mixed-keep-rejected", base: "mixedsrc.7z", mode: "keep", wantPrompts: nil, wantReject: "unsupported"},
		{name: "7z-mixed-none", base: "mixedsrc.7z", mode: "none", answers: []*string{pstr("Pass-1")}, wantPrompts: []string{"sourcePassword"}, wantCipher: "plain", wantEncrypted: 0},
		{name: "7z-mixed-set", base: "mixedsrc.7z", mode: "set", answers: []*string{pstr("Pass-1"), pstr("NewPass-2")}, wantPrompts: []string{"sourcePassword", "newPassword"}, wantCipher: "7zAES", outPass: "NewPass-2", wantEncrypted: 7, listContains: []string{"7zAES"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newRebuildFixture(t)
			archive := createNamedArchive(t, fx, tc.base)
			before := sha256File(t, archive)
			fp := updateTestFingerprint(t, archive)
			target, root, stage, w := stageAndStartWorker(t)
			rel := "out" + filepath.Ext(tc.base)
			msg := rebuildMsg(stage, 1, rel, archive, fp)
			msg.PasswordMode = tc.mode
			msg.Properties = tc.props
			msg.NeedsSourcePassword = tc.needsSource
			answer := answerQueue(t, tc.answers...)
			res := runRebuild(t, w, stage, 1, msg, answer)
			for _, raw := range res.raws {
				assertNoSecret(t, tc.name+" frames", raw, "Pass-1")
				assertNoSecret(t, tc.name+" frames", raw, "NewPass-2")
			}
			if strings.Contains(w.stderr.String(), "Pass-1") || strings.Contains(w.stderr.String(), "NewPass-2") {
				t.Fatalf("stderr leaked a password: %s", w.stderr.String())
			}
			if tc.wantReject != "" {
				requireRebuildError(t, res, tc.wantReject)
				if len(res.prompts) != len(tc.wantPrompts) {
					t.Fatalf("prompts = %v, want %v", res.prompts, tc.wantPrompts)
				}
				requireRebuildStageEmpty(t, stage)
				updateSourceUnchanged(t, archive, before)
				return
			}
			wantItems := 8
			if strings.Contains(tc.base, "mixed") {
				wantItems = 9
			}
			requireRebuildOK(t, res, stage, rel, fp, tc.mode, tc.wantCipher, wantItems, 0, -1)
			gotPrompts := make([]string, len(res.prompts))
			for i, p := range res.prompts {
				gotPrompts[i] = p.Kind
			}
			if strings.Join(gotPrompts, ",") != strings.Join(tc.wantPrompts, ",") {
				t.Fatalf("prompt kinds = %v, want %v", gotPrompts, tc.wantPrompts)
			}
			requireStageOnly(t, stage, rel)
			commitStagedArchive(t, root, stage, rel)
			outPath := filepath.Join(target, rel)
			out := extractRebuildOracle(t, outPath, tc.outPass)
			if len(tc.listContains) > 0 || tc.wantEncrypted == 0 || tc.wantHeaderEnc {
				if tc.wantHeaderEnc {
					requireOracleFails(t, outPath)
				} else {
					runOracle(t, "", "l", "-slt", outPath)
				}
				listArgs := []string{"l", "-slt"}
				if tc.outPass != "" {
					listArgs = append(listArgs, "-p"+tc.outPass)
				}
				listArgs = append(listArgs, outPath)
				list := runOracle(t, "", listArgs...)
				for _, token := range tc.listContains {
					if !strings.Contains(list, token) {
						t.Fatalf("rebuilt archive listing missing %q:\n%s", token, list)
					}
				}
				for _, token := range tc.listNotContains {
					if strings.Contains(list, token) {
						t.Fatalf("rebuilt archive listing unexpectedly contains %q:\n%s", token, list)
					}
				}
				if n := strings.Count(list, "Encrypted = +"); n != tc.wantEncrypted {
					t.Fatalf("encrypted item count = %d, want %d:\n%s", n, tc.wantEncrypted, list)
				}
			}
			// Output content must still decode with the expected password.
			if filepath.Ext(tc.base) == ".7z" && !strings.Contains(tc.base, "mixed") {
				requireRebuildTree(t, out)
			}
			updateSourceUnchanged(t, archive, before)
		})
	}
}

func TestRebuildPasswordCancelAndErrors(t *testing.T) {
	fx := newRebuildFixture(t)
	header := fx.create(t, "aes-header.7z", "-pPass-1", "-mhe=on")
	plainZip := fx.create(t, "plain.zip")

	t.Run("cancel-source-prompt", func(t *testing.T) {
		fp := updateTestFingerprint(t, header)
		target, _, stage, w := stageAndStartWorker(t)
		msg := rebuildMsg(stage, 1, "out.7z", header, fp)
		msg.NeedsSourcePassword = true
		res := runRebuild(t, w, stage, 1, msg, answerQueue(t, nil))
		if res.frameType != "done" || res.done.Status != "cancelled" {
			t.Fatalf("cancel source: %s", lastRaw(res.raws))
		}
		if len(res.prompts) != 1 || res.prompts[0].Kind != "sourcePassword" {
			t.Fatalf("prompts = %v", res.prompts)
		}
		requireRebuildStageEmpty(t, stage)
		if _, err := os.Stat(filepath.Join(target, "out.7z")); !os.IsNotExist(err) {
			t.Fatalf("cancelled rebuild published output: %v", err)
		}
	})

	t.Run("cancel-new-prompt", func(t *testing.T) {
		fp := updateTestFingerprint(t, plainZip)
		_, _, stage, w := stageAndStartWorker(t)
		msg := rebuildMsg(stage, 1, "out.zip", plainZip, fp)
		msg.PasswordMode = "set"
		res := runRebuild(t, w, stage, 1, msg, answerQueue(t, nil))
		if res.frameType != "done" || res.done.Status != "cancelled" {
			t.Fatalf("cancel new: %s", lastRaw(res.raws))
		}
		if len(res.prompts) != 1 || res.prompts[0].Kind != "newPassword" {
			t.Fatalf("prompts = %v", res.prompts)
		}
		requireRebuildStageEmpty(t, stage)
	})

	t.Run("empty-new-password", func(t *testing.T) {
		fp := updateTestFingerprint(t, plainZip)
		_, _, stage, w := stageAndStartWorker(t)
		msg := rebuildMsg(stage, 1, "out.zip", plainZip, fp)
		msg.PasswordMode = "set"
		res := runRebuild(t, w, stage, 1, msg, answerQueue(t, pstr("")))
		requireRebuildError(t, res, "invalidRequest")
		requireRebuildStageEmpty(t, stage)
	})

	t.Run("wrong-source-password", func(t *testing.T) {
		fp := updateTestFingerprint(t, header)
		_, _, stage, w := stageAndStartWorker(t)
		msg := rebuildMsg(stage, 1, "out.7z", header, fp)
		msg.NeedsSourcePassword = true
		res := runRebuild(t, w, stage, 1, msg, answerQueue(t, pstr("Wrong-1")))
		if res.frameType != "done" || res.done.Status != "wrongPassword" {
			t.Fatalf("wrong source password: %s", lastRaw(res.raws))
		}
		if len(res.prompts) != 1 {
			t.Fatalf("prompts = %v", res.prompts)
		}
		requireRebuildStageEmpty(t, stage)
	})

	t.Run("wrong-source-password-does-not-hang", func(t *testing.T) {
		// Data-only encryption: inspect succeeds without a password, so the
		// handler asks for the source password before phase 1.
		aesZip := fx.create(t, "aes.zip", "-pPass-1", "-mem=AES256")
		fp := updateTestFingerprint(t, aesZip)
		_, _, stage, w := stageAndStartWorker(t)
		msg := rebuildMsg(stage, 1, "out.zip", aesZip, fp)
		res := runRebuild(t, w, stage, 1, msg, answerQueue(t, pstr("Wrong-1")))
		if res.frameType != "done" || res.done.Status != "wrongPassword" {
			t.Fatalf("wrong data password: %s", lastRaw(res.raws))
		}
		if len(res.prompts) != 1 || res.prompts[0].Kind != "sourcePassword" {
			t.Fatalf("prompts = %v", res.prompts)
		}
		requireRebuildStageEmpty(t, stage)
	})

	t.Run("header-encrypted-source-prompts-from-engine", func(t *testing.T) {
		fp := updateTestFingerprint(t, header)
		target, root, stage, w := stageAndStartWorker(t)
		msg := rebuildMsg(stage, 1, "out.7z", header, fp)
		// NeedsSourcePassword is false: inspect itself must prompt through the
		// shared bridge and the handler must reuse that answer without asking
		// a second time.
		res := runRebuild(t, w, stage, 1, msg, answerQueue(t, pstr("Pass-1")))
		requireRebuildOK(t, res, stage, "out.7z", fp, "keep", "7zAES", 8, 0, 69)
		if len(res.prompts) != 1 || res.prompts[0].Kind != "sourcePassword" {
			t.Fatalf("prompts = %v", res.prompts)
		}
		commitStagedArchive(t, root, stage, "out.7z")
		extractRebuildOracle(t, filepath.Join(target, "out.7z"), "Pass-1")
	})
}

func TestBuildRebuildPlan(t *testing.T) {
	items := []ArchiveItem{
		{Index: 0, Path: "dir", IsDirectory: true},
		{Index: 1, Path: "dir/a.txt"},
		{Index: 2, Path: "dir/sub", IsDirectory: true},
		{Index: 3, Path: "dir/sub/b.txt"},
		{Index: 4, Path: "f.txt"},
		{Index: 5, Path: "ünï.txt"},
	}
	paths := func(p RebuildPlan) []string {
		out := make([]string, 0, len(p.Items))
		for _, it := range p.Items {
			out = append(out, it.Path)
		}
		return out
	}
	t.Run("keep-all", func(t *testing.T) {
		p, err := buildRebuildPlan(items, nil, nil, nil)
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		if p.OldItemCount != 6 || len(p.Items) != 6 {
			t.Fatalf("plan = %+v", p)
		}
	})
	t.Run("delete-dir-cascades", func(t *testing.T) {
		p, err := buildRebuildPlan(items, []uint32{0}, nil, nil)
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		if got := strings.Join(paths(p), ","); got != "f.txt,ünï.txt" {
			t.Fatalf("remaining = %s", got)
		}
	})
	t.Run("rename-dir-cascades", func(t *testing.T) {
		p, err := buildRebuildPlan(items, nil, []updateRenameMsg{{Index: 0, Path: "moved"}}, nil)
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		got := strings.Join(paths(p), ",")
		for _, want := range []string{"moved", "moved/a.txt", "moved/sub", "moved/sub/b.txt"} {
			if !strings.Contains(got, want) {
				t.Fatalf("renamed paths %s missing %s", got, want)
			}
		}
	})
	t.Run("copy-dir-expands", func(t *testing.T) {
		p, err := buildRebuildPlan(items, nil, nil, []rebuildCopyMsg{{SourceIndex: 0, Path: "copy"}})
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		if len(p.Items) != 10 {
			t.Fatalf("items = %d, want 10", len(p.Items))
		}
		for _, want := range []string{"copy", "copy/a.txt", "copy/sub", "copy/sub/b.txt"} {
			found := false
			for _, q := range paths(p) {
				if q == want {
					found = true
				}
			}
			if !found {
				t.Fatalf("copied paths missing %s: %v", want, paths(p))
			}
		}
	})
	t.Run("copy-file", func(t *testing.T) {
		p, err := buildRebuildPlan(items, nil, nil, []rebuildCopyMsg{{SourceIndex: 4, Path: "f2.txt"}})
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		if len(p.Items) != 7 || p.Items[6].Path != "f2.txt" || p.Items[6].SourceIndex != 4 || p.Items[6].IsDir {
			t.Fatalf("copy file plan = %+v", p.Items)
		}
	})
	t.Run("delete-then-copy-source", func(t *testing.T) {
		p, err := buildRebuildPlan(items, []uint32{4}, nil, []rebuildCopyMsg{{SourceIndex: 4, Path: "f2.txt"}})
		if err != nil {
			t.Fatalf("copying a deleted old file must still work from the old index: %v", err)
		}
		if len(p.Items) != 6 {
			t.Fatalf("items = %d", len(p.Items))
		}
	})
	bad := []struct {
		name    string
		deletes []uint32
		renames []updateRenameMsg
		copies  []rebuildCopyMsg
		code    string
	}{
		{"delete-out-of-range", []uint32{99}, nil, nil, "invalidRequest"},
		{"delete-duplicate", []uint32{4, 4}, nil, nil, "invalidRequest"},
		{"rename-out-of-range", nil, []updateRenameMsg{{Index: 99, Path: "x"}}, nil, "invalidRequest"},
		{"rename-deleted", []uint32{4}, []updateRenameMsg{{Index: 4, Path: "x"}}, nil, "invalidRequest"},
		{"rename-duplicate-index", nil, []updateRenameMsg{{Index: 4, Path: "x"}, {Index: 4, Path: "y"}}, nil, "invalidRequest"},
		{"rename-unsafe-target", nil, []updateRenameMsg{{Index: 4, Path: "../escape"}}, nil, "invalidRequest"},
		{"rename-dir-and-child", nil, []updateRenameMsg{{Index: 0, Path: "moved"}, {Index: 1, Path: "other.txt"}}, nil, "invalidRequest"},
		{"copy-out-of-range", nil, nil, []rebuildCopyMsg{{SourceIndex: 99, Path: "x"}}, "invalidRequest"},
		{"copy-unsafe-target", nil, nil, []rebuildCopyMsg{{SourceIndex: 4, Path: "../x"}}, "invalidRequest"},
		{"duplicate-targets", nil, nil, []rebuildCopyMsg{{SourceIndex: 4, Path: "f.txt"}}, "invalidRequest"},
		{"case-insensitive-duplicate", nil, nil, []rebuildCopyMsg{{SourceIndex: 4, Path: "F.TXT"}}, "invalidRequest"},
		{"file-prefix-conflict", nil, []updateRenameMsg{{Index: 5, Path: "f.txt/child"}}, nil, "invalidRequest"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			_, err := buildRebuildPlan(items, tc.deletes, tc.renames, tc.copies)
			if err == nil {
				t.Fatalf("expected reject %s", tc.code)
			}
			if err.code != tc.code {
				t.Fatalf("code = %q, want %q (%s)", err.code, tc.code, err.message)
			}
		})
	}
	t.Run("unsafe-old-path-kept-rejected", func(t *testing.T) {
		old := []ArchiveItem{{Index: 0, Path: "../evil.txt"}, {Index: 1, Path: "ok.txt"}}
		if _, err := buildRebuildPlan(old, nil, nil, nil); err == nil || err.code != "invalidRequest" {
			t.Fatalf("unsafe old path kept: %v", err)
		}
		if _, err := buildRebuildPlan(old, []uint32{0}, nil, nil); err != nil {
			t.Fatalf("unsafe old path deleted must be allowed: %v", err)
		}
		if _, err := buildRebuildPlan(old, nil, []updateRenameMsg{{Index: 0, Path: "safe.txt"}}, nil); err != nil {
			t.Fatalf("unsafe old path renamed must be allowed: %v", err)
		}
	})
	t.Run("duplicate-old-names-not-merged", func(t *testing.T) {
		old := []ArchiveItem{{Index: 0, Path: "dup.txt"}, {Index: 1, Path: "dup.txt"}}
		if _, err := buildRebuildPlan(old, nil, nil, nil); err == nil || err.code != "invalidRequest" {
			t.Fatalf("duplicate old names: %v", err)
		}
		if _, err := buildRebuildPlan(old, nil, []updateRenameMsg{{Index: 1, Path: "dup2.txt"}}, nil); err != nil {
			t.Fatalf("renaming one duplicate must work: %v", err)
		}
	})
	t.Run("copy-unsafe-dir-descendant-rejected", func(t *testing.T) {
		old := []ArchiveItem{{Index: 0, Path: "d", IsDirectory: true}, {Index: 1, Path: "d/../../evil"}}
		if _, err := buildRebuildPlan(old, []uint32{0}, nil, []rebuildCopyMsg{{SourceIndex: 0, Path: "safe"}}); err == nil || err.code != "invalidRequest" {
			t.Fatalf("unsafe copied descendant: %v", err)
		}
	})
}

func TestRebuildQuotaAndSpoolCleanup(t *testing.T) {
	fx := newRebuildFixture(t)
	archive := fx.create(t, "plain.7z")
	before := sha256File(t, archive)
	fp := updateTestFingerprint(t, archive)
	target, root, stage, w := stageAndStartWorker(t)

	// 60 < spool K (69): phase 1 hits the budget.
	msg := rebuildMsg(stage, 1, "out.7z", archive, fp)
	msg.Limits = &resourcebudget.Limits{TotalBytes: 60}
	res := runRebuild(t, w, stage, 1, msg, nil)
	requireRebuildError(t, res, "quotaExceeded")
	requireRebuildStageEmpty(t, stage)
	requireTargetEmpty(t, target)

	// 100 >= K but < K + A: the archive write itself hits the budget; the spool
	// must still be unlinked and its reservations released.
	msg = rebuildMsg(stage, 2, "out.7z", archive, fp)
	msg.Limits = &resourcebudget.Limits{TotalBytes: 100}
	res = runRebuild(t, w, stage, 2, msg, nil)
	requireRebuildError(t, res, "quotaExceeded")
	requireRebuildStageEmpty(t, stage)
	requireTargetEmpty(t, target)
	updateSourceUnchanged(t, archive, before)

	// The same worker and inherited stage remain usable after quota failures.
	msg = rebuildMsg(stage, 3, "out.7z", archive, fp)
	res = runRebuild(t, w, stage, 3, msg, nil)
	requireRebuildOK(t, res, stage, "out.7z", fp, "keep", "plain", 8, 0, 69)
	requireStageOnly(t, stage, "out.7z")
	commitStagedArchive(t, root, stage, "out.7z")
	extractRebuildOracle(t, filepath.Join(target, "out.7z"), "")
}

func TestRebuildEmptyZipAndDeleteAll(t *testing.T) {
	t.Run("empty-zip-keep-and-set", func(t *testing.T) {
		fx := newRebuildFixture(t)
		empty := filepath.Join(fx.base, "empty.zip")
		writeFile(t, empty, []byte("PK\x05\x06"+strings.Repeat("\x00", 18)))
		fp := updateTestFingerprint(t, empty)
		target, root, stage, w := stageAndStartWorker(t)
		msg := rebuildMsg(stage, 1, "empty-out.zip", empty, fp)
		res := runRebuild(t, w, stage, 1, msg, nil)
		requireRebuildOK(t, res, stage, "empty-out.zip", fp, "keep", "plain", 0, 0, 0)
		requireStageOnly(t, stage, "empty-out.zip")
		commitStagedArchive(t, root, stage, "empty-out.zip")
		runOracle(t, "", "t", filepath.Join(target, "empty-out.zip"))

		msg = rebuildMsg(stage, 2, "empty-set.zip", empty, fp)
		msg.PasswordMode = "set"
		res = runRebuild(t, w, stage, 2, msg, answerQueue(t, pstr("NewPass-2")))
		requireRebuildOK(t, res, stage, "empty-set.zip", fp, "set", "plain", 0, 0, 0)
		requireStageOnly(t, stage, "empty-set.zip")
		commitStagedArchive(t, root, stage, "empty-set.zip")
		runOracle(t, "", "t", filepath.Join(target, "empty-set.zip"))
		runOracle(t, "", "t", "-pNewPass-2", filepath.Join(target, "empty-set.zip"))
	})

	t.Run("delete-all-7z-and-zip", func(t *testing.T) {
		for _, ext := range []string{"7z", "zip"} {
			fx := newRebuildFixture(t)
			archive := fx.create(t, "all."+ext)
			fp := updateTestFingerprint(t, archive)
			target, root, stage, w := stageAndStartWorker(t)
			items := inspectUpdateArchive(t, w, 1, archive, nil)
			del := make([]uint32, 0, len(items))
			for _, it := range items {
				del = append(del, it.Index)
			}
			rel := "zero." + ext
			msg := rebuildMsg(stage, 2, rel, archive, fp)
			msg.DeleteIndices = del
			res := runRebuild(t, w, stage, 2, msg, nil)
			requireRebuildOK(t, res, stage, rel, fp, "keep", "plain", 0, 0, 0)
			requireStageOnly(t, stage, rel)
			commitStagedArchive(t, root, stage, rel)
			runOracle(t, "", "t", filepath.Join(target, rel))
			// Deleting an index that does not exist in an empty plan is invalid.
			bad := rebuildMsg(stage, 3, "bad."+ext, archive, fp)
			bad.DeleteIndices = []uint32{uint32(len(items))}
			res = runRebuild(t, w, stage, 3, bad, nil)
			requireRebuildError(t, res, "invalidRequest")
		}
	})
}

func TestRebuildPreservesTimestampValues(t *testing.T) {
	for _, tc := range []struct{ format, file string }{{"7z", "plain.7z"}, {"zip", "plain.zip"}} {
		t.Run(tc.format, func(t *testing.T) {
			fx := newRebuildFixture(t)
			archive := fx.create(t, tc.file)
			fp := updateTestFingerprint(t, archive)
			target, root, stage, w := stageAndStartWorker(t)
			oldItems := inspectUpdateArchive(t, w, 1, archive, nil)
			res := runRebuild(t, w, stage, 2, rebuildMsg(stage, 2, "time."+tc.format, archive, fp), nil)
			requireRebuildOK(t, res, stage, "time."+tc.format, fp, "keep", "plain", 8, 0, 69)
			commitStagedArchive(t, root, stage, "time."+tc.format)
			newItems := inspectUpdateArchive(t, w, 3, filepath.Join(target, "time."+tc.format), nil)
			oldByPath := map[string]ArchiveItem{}
			for _, it := range oldItems {
				oldByPath[it.Path] = it
			}
			if len(newItems) != len(oldItems) {
				t.Fatalf("new item count = %d, want %d", len(newItems), len(oldItems))
			}
			for _, ni := range newItems {
				oi, ok := oldByPath[ni.Path]
				if !ok {
					t.Fatalf("unexpected new item %q", ni.Path)
				}
				if oi.Modified != ni.Modified || oi.HasModified != ni.HasModified {
					t.Fatalf("%s modified = %v/%v (has %v/%v), want exact value %v/%v", ni.Path, oi.Modified, ni.Modified, oi.HasModified, ni.HasModified, oi.Modified, oi.HasModified)
				}
				if oi.IsDirectory != ni.IsDirectory || oi.IsEncrypted != ni.IsEncrypted {
					t.Fatalf("%s dir/enc changed: old=%+v new=%+v", ni.Path, oi, ni)
				}
			}
		})
	}
}

func TestRebuildManifestFeaturesAndLegacyFrames(t *testing.T) {
	_ = workerBinary(t)
	w := startWorker(t)
	feats := metadataHandshakeFeatures(t, w)
	hasRaw, hasRebuild := false, false
	for _, f := range feats {
		switch f {
		case rawEntryDecodeFeature:
			hasRaw = true
		case rebuildToStageFeature:
			hasRebuild = true
		}
	}
	if !hasRaw || !hasRebuild {
		t.Fatalf("manifest protocolFeatures = %v, want %s and %s", feats, rawEntryDecodeFeature, rebuildToStageFeature)
	}
	fx := newRebuildFixture(t)
	archive := fx.create(t, "plain.7z")
	w.send(t, inspectMsg{Type: "inspect", ID: 1, Path: archive})
	res := w.finish(t, nil)
	if res.done.m.Type != "done" || res.done.m.Status != "ok" {
		t.Fatalf("inspect: %s", string(res.done.raw))
	}
	if bytes.Contains(res.done.raw, []byte("rebuildReceipt")) || bytes.Contains(res.done.raw, []byte("updateReceipt")) {
		t.Fatalf("legacy inspect done frame gained a new receipt field: %s", string(res.done.raw))
	}
	for _, raw := range res.raws {
		var m struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("frame: %v", err)
		}
		switch m.Type {
		case "progress", "done", "error", "prompt", "itemFailure":
		default:
			t.Fatalf("legacy request produced unexpected frame type %q: %s", m.Type, raw)
		}
	}
}

type bareRebuildBackend struct{ nativeBackend }

type rawOnlyBackend struct{ nativeBackend }

func (rawOnlyBackend) decodeRawEntries(string, string, []uint32, Bridge, OutputBridge) (Result, error) {
	return Result{}, nil
}

type rebuildOnlyBackend struct{ nativeBackend }

func (rebuildOnlyBackend) rebuildToStage(string, RebuildOptions, Bridge, *rebuildSpool, OutputBridge) (Result, error) {
	return Result{}, nil
}

func TestRebuildProtocolFeaturesGateFakeBackends(t *testing.T) {
	saved := platformBackend
	defer func() { platformBackend = saved }()
	cases := []struct {
		name string
		be   nativeBackend
		want []string
	}{
		{"bare", bareRebuildBackend{}, nil},
		{"raw-only", rawOnlyBackend{}, []string{rawEntryDecodeFeature}},
		{"rebuild-only", rebuildOnlyBackend{}, []string{rebuildToStageFeature}},
	}
	for _, tc := range cases {
		platformBackend = tc.be
		got := rebuildProtocolFeatures()
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Fatalf("%s features = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRebuild7zEmptyFileMixedRule(t *testing.T) {
	fx := newRebuildFixture(t)
	writeFile(t, filepath.Join(fx.src, "empty.txt"), nil)
	src := filepath.Join(fx.base, "withepmty.7z")
	runOracle(t, fx.src, "a", "-snl", "-bso0", "-bsp0", src, "a.txt", "dir", "empty.txt", "run.sh", "ü.txt")
	fp := updateTestFingerprint(t, src)
	target, root, stage, w := stageAndStartWorker(t)

	// Mode set encrypts all non-empty payloads; 7z leaves the zero-length
	// entry unencrypted (no stream exists).
	msg := rebuildMsg(stage, 1, "set.7z", src, fp)
	msg.PasswordMode = "set"
	res := runRebuild(t, w, stage, 1, msg, answerQueue(t, pstr("NewPass-2")))
	requireRebuildOK(t, res, stage, "set.7z", fp, "set", "7zAES", 9, 0, 69)
	commitStagedArchive(t, root, stage, "set.7z")
	setPath := filepath.Join(target, "set.7z")
	extractRebuildOracle(t, setPath, "NewPass-2")
	list := runOracle(t, "", "l", "-slt", "-pNewPass-2", setPath)
	if n := strings.Count(list, "Encrypted = +"); n != 6 {
		t.Fatalf("encrypted items after set = %d, want 6 (empty entry stays plain):\n%s", n, list)
	}
	// Verify the zero-length item is still present and plain.
	idxEmpty := strings.Index(list, "Path = empty.txt")
	if idxEmpty < 0 || !strings.Contains(list[idxEmpty:idxEmpty+300], "Encrypted = -") {
		t.Fatalf("empty.txt should remain a plain zero-length 7z item:\n%s", list)
	}

	// keep on the set output: only empty plain items remain, so this is not a
	// mixed per-item encryption archive and must be accepted.
	target2, root2, stage2, w2 := stageAndStartWorker(t)
	fp2 := updateTestFingerprint(t, setPath)
	msg = rebuildMsg(stage2, 1, "keep.7z", setPath, fp2)
	msg.PasswordMode = "keep"
	msg.NeedsSourcePassword = true
	res = runRebuild(t, w2, stage2, 1, msg, answerQueue(t, pstr("NewPass-2")))
	requireRebuildOK(t, res, stage2, "keep.7z", fp2, "keep", "7zAES", 9, 0, 69)
	commitStagedArchive(t, root2, stage2, "keep.7z")
	keepPath := filepath.Join(target2, "keep.7z")
	extractRebuildOracle(t, keepPath, "NewPass-2")
	requireOracleFails(t, keepPath)
	listKeep := runOracle(t, "", "l", "-slt", "-pNewPass-2", keepPath)
	if n := strings.Count(listKeep, "Encrypted = +"); n != 6 {
		t.Fatalf("encrypted items after keep = %d, want 6:\n%s", n, listKeep)
	}

	// none on the set output decrypts every non-empty payload; empty stays empty.
	target3, root3, stage3, w3 := stageAndStartWorker(t)
	msg = rebuildMsg(stage3, 1, "none.7z", setPath, fp2)
	msg.PasswordMode = "none"
	res = runRebuild(t, w3, stage3, 1, msg, answerQueue(t, pstr("NewPass-2")))
	requireRebuildOK(t, res, stage3, "none.7z", fp2, "none", "plain", 9, 0, 69)
	commitStagedArchive(t, root3, stage3, "none.7z")
	nonePath := filepath.Join(target3, "none.7z")
	runOracle(t, "", "t", nonePath)
	listNone := runOracle(t, "", "l", "-slt", nonePath)
	if strings.Contains(listNone, "Encrypted = +") {
		t.Fatalf("none output still has encrypted items:\n%s", listNone)
	}
}

func TestRebuildZipMixedWithPlainEmptyRejected(t *testing.T) {
	fx := newRebuildFixture(t)
	archive := filepath.Join(fx.base, "mixempty.zip")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, body string) {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(0o644)
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatalf("CreateHeader: %v", err)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	add("empty.txt", "")
	add("a.txt", "alpha one\n")
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	writeFile(t, archive, buf.Bytes())
	writeFile(t, filepath.Join(fx.src, "new.txt"), []byte("new encrypted item\n"))
	fx.appendFile(t, archive, "new.txt", "-pPass-1", "-mem=AES256")
	fp := updateTestFingerprint(t, archive)

	// Sanity: ZIP marks new.txt encrypted and keeps empty.txt plain, i.e. a
	// genuinely mixed archive even after ignoring empty files.
	target0, _, stage0, w0 := stageAndStartWorker(t)
	_ = target0
	items := inspectUpdateArchive(t, w0, 1, archive, nil)
	byName := map[string]ArchiveItem{}
	for _, it := range items {
		byName[it.Path] = it
	}
	if len(items) != 3 || !byName["new.txt"].IsEncrypted || byName["empty.txt"].IsEncrypted || byName["a.txt"].IsEncrypted {
		t.Fatalf("fixture is not mixed as expected: %+v", items)
	}
	_ = stage0

	t.Run("keep-rejected", func(t *testing.T) {
		_, _, stage, w := stageAndStartWorker(t)
		msg := rebuildMsg(stage, 1, "keep.zip", archive, fp)
		res := runRebuild(t, w, stage, 1, msg, answerQueue(t))
		requireRebuildError(t, res, "unsupported")
		if len(res.prompts) != 0 {
			t.Fatalf("mixed keep prompted: %v", res.prompts)
		}
		requireRebuildStageEmpty(t, stage)
	})

	t.Run("none", func(t *testing.T) {
		target, root, stage, w := stageAndStartWorker(t)
		msg := rebuildMsg(stage, 1, "none.zip", archive, fp)
		msg.PasswordMode = "none"
		res := runRebuild(t, w, stage, 1, msg, answerQueue(t, pstr("Pass-1")))
		requireRebuildOK(t, res, stage, "none.zip", fp, "none", "plain", 3, 0, -1)
		commitStagedArchive(t, root, stage, "none.zip")
		out := filepath.Join(target, "none.zip")
		extractRebuildOracle(t, out, "")
		list := runOracle(t, "", "l", "-slt", out)
		if strings.Contains(list, "Encrypted = +") {
			t.Fatalf("none output still encrypted:\n%s", list)
		}
	})

	t.Run("set", func(t *testing.T) {
		target, root, stage, w := stageAndStartWorker(t)
		msg := rebuildMsg(stage, 1, "set.zip", archive, fp)
		msg.PasswordMode = "set"
		res := runRebuild(t, w, stage, 1, msg, answerQueue(t, pstr("Pass-1"), pstr("NewPass-2")))
		requireRebuildOK(t, res, stage, "set.zip", fp, "set", "AES256", 3, 0, -1)
		commitStagedArchive(t, root, stage, "set.zip")
		out := filepath.Join(target, "set.zip")
		extractRebuildOracle(t, out, "NewPass-2")
		requireOracleFails(t, out)
		list := runOracle(t, "", "l", "-slt", "-pNewPass-2", out)
		if n := strings.Count(list, "Encrypted = +"); n != 3 {
			t.Fatalf("encrypted items after ZIP set = %d, want 3 (including empty):\n%s", n, list)
		}
	})
}
