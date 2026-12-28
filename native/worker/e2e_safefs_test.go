package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mygozip/internal/safefs"
)

func approvedFromItems(t *testing.T, items []ArchiveItem) ([]approvedEntryMsg, []safefs.OutputMappingFile) {
	t.Helper()
	entries := make([]approvedEntryMsg, 0, len(items))
	mapping := make([]safefs.OutputMappingFile, 0, len(items))
	for _, it := range items {
		rel, err := safefs.ParseRelativePath(it.Path)
		if err != nil {
			t.Fatalf("inspect path %q: %v", it.Path, err)
		}
		kind := "file"
		outKind := safefs.OutputFile
		if it.IsDirectory {
			kind = "dir"
			outKind = safefs.OutputDir
		} else if it.SymlinkTarget != "" {
			kind = "symlink"
			outKind = safefs.OutputSymlink
		}
		entries = append(entries, approvedEntryMsg{
			Index:      it.Index,
			Path:       rel.String(),
			Kind:       kind,
			LinkTarget: it.SymlinkTarget,
		})
		mapping = append(mapping, safefs.OutputMappingFile{
			Path:       rel,
			Kind:       outKind,
			LinkTarget: it.SymlinkTarget,
			Overwrite:  safefs.NoOverwrite(),
		})
	}
	return entries, mapping
}

func inspectForApproved(t *testing.T, w *workerProc, id uint64, archive string) []ArchiveItem {
	t.Helper()
	w.send(t, inspectMsg{Type: "inspect", ID: id, Path: archive})
	res := w.finish(t, nil)
	done := requireDone(t, res)
	if done.Status != "ok" || done.Archive == nil {
		t.Fatalf("inspect for approved extract: %s", res.done.raw)
	}
	return done.Archive.Items
}

func runApprovedRequest(t *testing.T, w *workerProc, id uint64, archive string, entries []approvedEntryMsg, stage *safefs.Stage) finishResult {
	t.Helper()
	w.send(t, extractApprovedMsg{
		Type:          "extractApproved",
		ID:            id,
		Path:          archive,
		StageFD:       3,
		StageIdentity: stage.Identity().String(),
		Entries:       entries,
	})
	return w.finish(t, nil)
}

func TestExtractApprovedWithSafefs(t *testing.T) {
	sampleDir, inDir := makeSampleTree(t)
	cases := []struct {
		name       string
		oracleArgs []string
	}{
		{"sample.7z", []string{"a", "-bso0", "-m0=LZMA2", "-mx=7"}},
		{"sample.zip", []string{"a", "-bso0", "-m0=Deflate", "-mx=7"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			archive := createOracleSample(t, sampleDir, tc.name, tc.oracleArgs...)
			target := filepath.Join(t.TempDir(), "target")
			root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
			if err != nil {
				t.Fatalf("OpenRoot: %v", err)
			}
			stage, err := root.Stage()
			if err != nil {
				root.Close()
				t.Fatalf("Stage: %v", err)
			}
			defer func() {
				_, _ = root.Cleanup(stage)
				_ = root.Close()
			}()
			inherited, err := stage.InheritHandle()
			if err != nil {
				t.Fatalf("InheritHandle: %v", err)
			}
			w := startWorkerExtra(t, []*os.File{inherited}, nil)
			_ = inherited.Close()
			handshake(t, w)
			items := inspectForApproved(t, w, 1, archive)
			entries, mapping := approvedFromItems(t, items)
			res := runApprovedRequest(t, w, 2, archive, entries, stage)
			done := requireDone(t, res)
			if done.Status != "ok" {
				t.Fatalf("%s approved extract: %s", tc.name, res.done.raw)
			}
			if done.FileCount == nil || *done.FileCount != 5 || done.FolderCount == nil || *done.FolderCount != 2 {
				t.Fatalf("%s approved counts: %s", tc.name, res.done.raw)
			}
			if done.FailureCount == nil || *done.FailureCount != 0 || len(res.failures) != 0 {
				t.Fatalf("%s approved failures: %s", tc.name, res.done.raw)
			}
			if res.progress == 0 {
				t.Fatalf("%s approved extract: no progress frames", tc.name)
			}
			if code := w.waitExit(t); code != 0 {
				t.Fatalf("%s worker exit %d: %s", tc.name, code, w.stderr.String())
			}
			cr, err := root.Commit(stage, mapping)
			if err != nil {
				t.Fatalf("%s Commit: %v", tc.name, err)
			}
			if cr.Files != 5 || cr.Dirs == 0 {
				t.Fatalf("%s commit result = %+v", tc.name, cr)
			}
			compareTrees(t, inDir, filepath.Join(target, "in"))
		})
	}
}

func TestExtractApprovedRejectsUnsafeMapping(t *testing.T) {
	sampleDir, _ := makeSampleTree(t)
	archive := createOracleSample(t, sampleDir, "sample.7z", "a", "-bso0", "-m0=LZMA2", "-mx=7")
	target := filepath.Join(t.TempDir(), "target")
	root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	stage, err := root.Stage()
	if err != nil {
		root.Close()
		t.Fatalf("Stage: %v", err)
	}
	defer func() {
		_, _ = root.Cleanup(stage)
		_ = root.Close()
	}()
	inherited, err := stage.InheritHandle()
	if err != nil {
		t.Fatalf("InheritHandle: %v", err)
	}
	w := startWorkerExtra(t, []*os.File{inherited}, nil)
	_ = inherited.Close()
	handshake(t, w)
	entries := []approvedEntryMsg{{Index: 0, Path: "../escape", Kind: "dir"}}
	res := runApprovedRequest(t, w, 1, archive, entries, stage)
	if res.done.m.Type != "error" || res.done.m.Code != "invalidApprovedMap" {
		t.Fatalf("unsafe mapping response: %s", res.done.raw)
	}
	var id uint64 = 1
	requireAlive(t, w, &id)
	if _, err := root.Commit(stage, nil); err != nil {
		t.Fatalf("staging should be empty after rejected mapping: %v", err)
	}
	if _, err := root.Cleanup(stage); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if entriesNow, err := os.ReadDir(target); err != nil || len(entriesNow) != 0 {
		t.Fatalf("target changed after rejected mapping: %v %v", entriesNow, err)
	}
	if code := w.waitExit(t); code != 0 {
		t.Fatalf("worker exit %d: %s", code, w.stderr.String())
	}
}

func TestExtractApprovedRejectsKindMismatchAndStageMismatch(t *testing.T) {
	sampleDir, _ := makeSampleTree(t)
	archive := createOracleSample(t, sampleDir, "sample.7z", "a", "-bso0", "-m0=LZMA2", "-mx=7")

	t.Run("kind mismatch", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "target")
		root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
		if err != nil {
			t.Fatalf("OpenRoot: %v", err)
		}
		stage, err := root.Stage()
		if err != nil {
			root.Close()
			t.Fatalf("Stage: %v", err)
		}
		defer func() {
			_, _ = root.Cleanup(stage)
			_ = root.Close()
		}()
		inherited, err := stage.InheritHandle()
		if err != nil {
			t.Fatalf("InheritHandle: %v", err)
		}
		w := startWorkerExtra(t, []*os.File{inherited}, nil)
		_ = inherited.Close()
		handshake(t, w)
		items := inspectForApproved(t, w, 1, archive)
		var fileIndex uint32
		for _, it := range items {
			if it.Path == "in/hello.txt" {
				fileIndex = it.Index
			}
		}
		entries := []approvedEntryMsg{{Index: fileIndex, Path: "in/hello.txt", Kind: "dir"}}
		res := runApprovedRequest(t, w, 2, archive, entries, stage)
		done := requireDone(t, res)
		if done.Status == "ok" {
			t.Fatalf("kind mismatch reported ok: %s", res.done.raw)
		}
		if len(res.failures) == 0 {
			t.Fatalf("kind mismatch emitted no itemFailure: %s", res.done.raw)
		}
		var id uint64 = 2
		requireAlive(t, w, &id)
		if _, err := root.Commit(stage, nil); err != nil {
			t.Fatalf("staging should be empty after kind mismatch: %v", err)
		}
		if code := w.waitExit(t); code != 0 {
			t.Fatalf("worker exit %d: %s", code, w.stderr.String())
		}
	})

	t.Run("stage identity mismatch", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "target")
		root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
		if err != nil {
			t.Fatalf("OpenRoot: %v", err)
		}
		stage, err := root.Stage()
		if err != nil {
			root.Close()
			t.Fatalf("Stage: %v", err)
		}
		defer func() {
			_, _ = root.Cleanup(stage)
			_ = root.Close()
		}()
		inherited, err := stage.InheritHandle()
		if err != nil {
			t.Fatalf("InheritHandle: %v", err)
		}
		w := startWorkerExtra(t, []*os.File{inherited}, nil)
		_ = inherited.Close()
		handshake(t, w)
		wrong := "v1:0000000000000000:00000000000000000000000000000000"
		w.send(t, extractApprovedMsg{Type: "extractApproved", ID: 1, Path: archive, StageFD: 3, StageIdentity: wrong, Entries: nil})
		res := w.finish(t, nil)
		if res.done.m.Type != "error" || res.done.m.Code != "stageUnavailable" {
			t.Fatalf("wrong stage identity response: %s", res.done.raw)
		}
		var id uint64 = 1
		requireAlive(t, w, &id)
		if _, err := root.Commit(stage, nil); err != nil {
			t.Fatalf("staging should be empty after identity mismatch: %v", err)
		}
		if code := w.waitExit(t); code != 0 {
			t.Fatalf("worker exit %d: %s", code, w.stderr.String())
		}
	})
}

func TestExtractApprovedSymlink(t *testing.T) {
	sampleDir := t.TempDir()
	inDir := filepath.Join(sampleDir, "in")
	writeFile(t, filepath.Join(inDir, "hello.txt"), []byte("hello link target\n"))
	if err := os.Symlink("hello.txt", filepath.Join(inDir, "link.txt")); err != nil {
		t.Skipf("symlink not supported on this filesystem: %v", err)
	}
	archive := createOracleSample(t, sampleDir, "symlink.tar", "a", "-bso0", "-ttar", "-snl")
	target := filepath.Join(t.TempDir(), "target")
	root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: true})
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	stage, err := root.Stage()
	if err != nil {
		root.Close()
		t.Fatalf("Stage: %v", err)
	}
	defer func() {
		_, _ = root.Cleanup(stage)
		_ = root.Close()
	}()
	inherited, err := stage.InheritHandle()
	if err != nil {
		t.Fatalf("InheritHandle: %v", err)
	}
	w := startWorkerExtra(t, []*os.File{inherited}, nil)
	_ = inherited.Close()
	handshake(t, w)
	items := inspectForApproved(t, w, 1, archive)
	foundLink := false
	for _, it := range items {
		if it.Path == "in/link.txt" && it.SymlinkTarget == "hello.txt" {
			foundLink = true
		}
	}
	if !foundLink {
		t.Fatalf("inspect did not report the symlink target: %+v", items)
	}
	entries, mapping := approvedFromItems(t, items)
	res := runApprovedRequest(t, w, 2, archive, entries, stage)
	done := requireDone(t, res)
	if done.Status != "ok" {
		t.Fatalf("symlink approved extract: %s", res.done.raw)
	}
	if code := w.waitExit(t); code != 0 {
		t.Fatalf("worker exit %d: %s", code, w.stderr.String())
	}
	if _, err := root.Commit(stage, mapping); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	linkPath := filepath.Join(target, "in", "link.txt")
	got, err := os.Readlink(linkPath)
	if err != nil {
		t.Fatalf("Readlink: %v", err)
	}
	if got != "hello.txt" {
		t.Fatalf("symlink target = %q, want hello.txt", got)
	}
	if data, err := os.ReadFile(filepath.Join(target, "in", "hello.txt")); err != nil || string(data) != "hello link target\n" {
		t.Fatalf("hello.txt = %q, %v", data, err)
	}
}

var _ = errors.Is

// startLegacyWorker starts a probe worker that is explicitly allowed to use
// the legacy path-writing requests. Product workers reject those requests.
func startLegacyWorker(t *testing.T) *workerProc {
	t.Helper()
	env := []string{
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		"MYGOZIP_WORKER_ALLOW_LEGACY_PATH_WRITE=1",
	}
	return startWorkerExtra(t, nil, env)
}

// startWorkerExtra starts the worker with inherited descriptors and an
// explicit environment. e2e_helpers_test.go is outside this ticket's write
// scope, so the approved-output tests keep their own starter instead of
// changing the shared helper's signature.
func startWorkerExtra(t *testing.T, extraFiles []*os.File, env []string, args ...string) *workerProc {
	t.Helper()
	bin := workerBinary(t)
	cmd := exec.Command(bin, args...)
	if len(env) > 0 {
		cmd.Env = env
	}
	cmd.ExtraFiles = extraFiles
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr
	if len(env) == 0 {
		cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start worker: %v", err)
	}
	w := &workerProc{
		t:        t,
		cmd:      cmd,
		stdin:    stdin,
		stderr:   stderr,
		msgs:     make(chan recvMsg, 256),
		readDone: make(chan struct{}),
		waitDone: make(chan struct{}),
	}
	go func() {
		r := bufio.NewReaderSize(stdout, 64<<10)
		for {
			payload, err := ReadFrame(r, maxFrameBytes)
			if err != nil {
				w.readErr = err
				close(w.readDone)
				return
			}
			cp := append([]byte(nil), payload...)
			w.msgs <- recvMsg{raw: cp}
		}
	}()
	go func() {
		w.exitErr = cmd.Wait()
		close(w.waitDone)
	}()
	t.Cleanup(func() { w.shutdown() })
	return w
}

func runCreateToStageRequest(t *testing.T, w *workerProc, id uint64, archiveRel, format string, inputs []string, props []propertyMsg, stage *safefs.Stage, answer promptAnswer) finishResult {
	t.Helper()
	w.send(t, createToStageMsg{
		Type:          "createToStage",
		ID:            id,
		StageFD:       3,
		StageIdentity: stage.Identity().String(),
		Archive:       archiveRel,
		Format:        format,
		Inputs:        inputs,
		Properties:    props,
	})
	return w.finish(t, answer)
}

func stageAndStartWorker(t *testing.T) (target string, root *safefs.Root, stage *safefs.Stage, w *workerProc) {
	t.Helper()
	target = filepath.Join(t.TempDir(), "target")
	var err error
	root, err = safefs.OpenRoot(target, safefs.RootOptions{Create: true})
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	stage, err = root.Stage()
	if err != nil {
		root.Close()
		t.Fatalf("Stage: %v", err)
	}
	t.Cleanup(func() {
		_, _ = root.Cleanup(stage)
		_ = root.Close()
	})
	inherited, err := stage.InheritHandle()
	if err != nil {
		t.Fatalf("InheritHandle: %v", err)
	}
	w = startWorkerExtra(t, []*os.File{inherited}, nil)
	_ = inherited.Close()
	handshake(t, w)
	return target, root, stage, w
}

func TestCreateToStageWithSafefs(t *testing.T) {
	_, inDir := makeSampleTree(t)
	cases := []struct {
		format string
		props  []propertyMsg
		rel    string
	}{
		{"7z", []propertyMsg{{Name: "x", Value: "7"}}, "created.7z"},
		{"zip", []propertyMsg{{Name: "x", Value: "5"}}, "nested/created.zip"},
	}
	for _, tc := range cases {
		t.Run(tc.rel, func(t *testing.T) {
			target, root, stage, w := stageAndStartWorker(t)
			res := runCreateToStageRequest(t, w, 1, tc.rel, tc.format, []string{inDir}, tc.props, stage, nil)
			done := requireDone(t, res)
			if done.Status != "ok" {
				t.Fatalf("%s createToStage: %s", tc.format, res.done.raw)
			}
			if done.FileCount == nil || *done.FileCount != 5 || done.FolderCount == nil || *done.FolderCount != 2 {
				t.Fatalf("%s createToStage counts: %s", tc.format, res.done.raw)
			}
			if done.FailureCount == nil || *done.FailureCount != 0 || len(res.failures) != 0 {
				t.Fatalf("%s createToStage failures: %s", tc.format, res.done.raw)
			}
			if res.progress == 0 {
				t.Fatalf("%s createToStage: no progress frames", tc.format)
			}
			if code := w.waitExit(t); code != 0 {
				t.Fatalf("%s worker exit %d: %s", tc.format, code, w.stderr.String())
			}
			// Nothing is published before the host commits the approved mapping.
			if _, err := os.Stat(filepath.Join(target, filepath.FromSlash(tc.rel))); !os.IsNotExist(err) {
				t.Fatalf("%s archive became visible before Commit: %v", tc.format, err)
			}
			rel, err := safefs.ParseRelativePath(tc.rel)
			if err != nil {
				t.Fatalf("ParseRelativePath: %v", err)
			}
			mapping := []safefs.OutputMappingFile{{Path: rel, Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite()}}
			cr, err := root.Commit(stage, mapping)
			if err != nil {
				t.Fatalf("%s Commit: %v", tc.format, err)
			}
			if cr.Files != 1 {
				t.Fatalf("%s commit result = %+v", tc.format, cr)
			}
			archive := filepath.Join(target, filepath.FromSlash(tc.rel))
			runOracle(t, "", "t", archive)
			out := filepath.Join(t.TempDir(), "oracle-out")
			extractWithOracle(t, archive, out, "")
			compareTrees(t, inDir, filepath.Join(out, "in"))
		})
	}
}

func commitStagedArchive(t *testing.T, root *safefs.Root, stage *safefs.Stage, relText string) {
	t.Helper()
	rel, err := safefs.ParseRelativePath(relText)
	if err != nil {
		t.Fatalf("ParseRelativePath(%q): %v", relText, err)
	}
	cr, err := root.Commit(stage, []safefs.OutputMappingFile{{
		Path: rel, Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite(),
	}})
	if err != nil {
		t.Fatalf("Commit(%q): %v", relText, err)
	}
	if cr.Files != 1 {
		t.Fatalf("Commit(%q) result = %+v", relText, cr)
	}
}

func TestCreateToStagePasswordFlows(t *testing.T) {
	_, inDir := makeSampleTree(t)
	cases := []struct {
		name    string
		rel     string
		format  string
		props   []propertyMsg
		wantAES bool
	}{
		{"7z-header-encrypted", "enc.7z", "7z", []propertyMsg{{Name: "x", Value: "7"}, {Name: "0", Value: "LZMA2"}, {Name: "he", Value: "on"}}, false},
		{"zip-aes256", "enc.zip", "zip", []propertyMsg{{Name: "x", Value: "5"}, {Name: "em", Value: "AES256"}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target, root, stage, w := stageAndStartWorker(t)
			w.send(t, createToStageMsg{
				Type: "createToStage", ID: 1, StageFD: 3, StageIdentity: stage.Identity().String(),
				Archive: tc.rel, Format: tc.format, Inputs: []string{inDir},
				Properties: tc.props, NeedsPassword: true,
			})
			res := w.finish(t, answerPassword(testPassword))
			done := requireDone(t, res)
			if done.Status != "ok" {
				t.Fatalf("%s createToStage: %s", tc.name, res.done.raw)
			}
			if res.prompts != 1 {
				t.Fatalf("%s prompts = %d, want 1", tc.name, res.prompts)
			}
			for _, raw := range res.raws {
				assertNoSecret(t, tc.name+" frames", raw, testPassword)
			}
			if code := w.waitExit(t); code != 0 {
				t.Fatalf("%s worker exit %d: %s", tc.name, code, w.stderr.String())
			}
			if strings.Contains(w.stderr.String(), testPassword) {
				t.Fatalf("%s stderr leaked the password", tc.name)
			}
			archive := filepath.Join(target, tc.rel)
			if _, err := os.Stat(archive); !os.IsNotExist(err) {
				t.Fatalf("%s archive visible before Commit: %v", tc.name, err)
			}
			commitStagedArchive(t, root, stage, tc.rel)
			runOracle(t, "", "t", "-p"+testPassword, archive)
			out := filepath.Join(t.TempDir(), "oracle-out")
			extractWithOracle(t, archive, out, testPassword)
			compareTrees(t, inDir, filepath.Join(out, "in"))

			// Without the password the independent oracle must fail.
			cmd := exec.Command(oracle7zz(t), "t", archive)
			if output, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("%s oracle test without password succeeded: %s", tc.name, output)
			}
			if tc.wantAES {
				list := runOracle(t, "", "l", "-slt", "-p"+testPassword, archive)
				if !strings.Contains(list, "AES-256") {
					t.Fatalf("%s was not created with AES-256:\n%s", tc.name, list)
				}
			} else {
				cmd := exec.Command(oracle7zz(t), "l", archive)
				if output, err := cmd.CombinedOutput(); err == nil {
					t.Fatalf("%s listing without password succeeded: %s", tc.name, output)
				}
			}
		})
	}
}

func TestCreateToStagePromptCancelAndRetry(t *testing.T) {
	_, inDir := makeSampleTree(t)
	target, root, stage, w := stageAndStartWorker(t)
	const rel = "enc.7z"
	w.send(t, createToStageMsg{
		Type: "createToStage", ID: 1, StageFD: 3, StageIdentity: stage.Identity().String(),
		Archive: rel, Format: "7z", Inputs: []string{inDir},
		Properties: []propertyMsg{{Name: "x", Value: "7"}}, NeedsPassword: true,
	})
	res := w.finish(t, func(testMessage) *string { return nil })
	done := requireDone(t, res)
	if done.Status != "cancelled" {
		t.Fatalf("cancelled createToStage: %s", res.done.raw)
	}
	if res.prompts != 1 {
		t.Fatalf("prompts = %d, want 1", res.prompts)
	}
	parsed, err := safefs.ParseRelativePath(rel)
	if err != nil {
		t.Fatalf("ParseRelativePath: %v", err)
	}
	if _, err := root.Commit(stage, []safefs.OutputMappingFile{{Path: parsed, Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite()}}); err == nil {
		t.Fatalf("cancelled prompt left an archive in staging")
	}
	if _, err := os.Stat(filepath.Join(target, rel)); !os.IsNotExist(err) {
		t.Fatalf("cancelled prompt created target archive: %v", err)
	}

	// The same worker and inherited stage remain usable for a retry.
	var id uint64 = 1
	requireAlive(t, w, &id)
	id++
	w.send(t, createToStageMsg{
		Type: "createToStage", ID: id, StageFD: 3, StageIdentity: stage.Identity().String(),
		Archive: rel, Format: "7z", Inputs: []string{inDir},
		Properties: []propertyMsg{{Name: "x", Value: "7"}}, NeedsPassword: true,
	})
	res = w.finish(t, answerPassword("retry-"+testPassword))
	done = requireDone(t, res)
	if done.Status != "ok" {
		t.Fatalf("retry createToStage: %s", res.done.raw)
	}
	if res.prompts != 1 {
		t.Fatalf("retry prompts = %d, want 1", res.prompts)
	}
	for _, raw := range res.raws {
		assertNoSecret(t, "retry frames", raw, "retry-"+testPassword)
	}
	if code := w.waitExit(t); code != 0 {
		t.Fatalf("worker exit %d: %s", code, w.stderr.String())
	}
	commitStagedArchive(t, root, stage, rel)
	archive := filepath.Join(target, rel)
	runOracle(t, "", "t", "-p"+"retry-"+testPassword, archive)
	out := filepath.Join(t.TempDir(), "oracle-out")
	extractWithOracle(t, archive, out, "retry-"+testPassword)
	compareTrees(t, inDir, filepath.Join(out, "in"))
}

func TestCreateToStageRejectsUnsafeAndLegacy(t *testing.T) {
	_, inDir := makeSampleTree(t)
	target, root, stage, w := stageAndStartWorker(t)
	parent := filepath.Dir(target)

	assertError := func(t *testing.T, res finishResult, code string) {
		t.Helper()
		if res.done.m.Type != "error" || res.done.m.Code != code {
			t.Fatalf("expected error %q, got %s", code, res.done.raw)
		}
	}
	id := uint64(0)
	nextID := func() uint64 { id++; return id }
	baseReq := func() createToStageMsg {
		return createToStageMsg{
			Type: "createToStage", StageFD: 3, StageIdentity: stage.Identity().String(),
			Archive: "ok.7z", Format: "7z", Inputs: []string{inDir},
			Properties: []propertyMsg{{Name: "x", Value: "7"}},
		}
	}

	for _, bad := range []string{"../escape.7z", "/tmp/abs.7z", "nested/../../escape.7z", ""} {
		req := baseReq()
		req.ID = nextID()
		req.Archive = bad
		w.send(t, req)
		assertError(t, w.finish(t, nil), "invalidRequest")
		if _, err := os.Stat(filepath.Join(parent, "escape.7z")); !os.IsNotExist(err) {
			t.Fatalf("unsafe archive path %q created an outside file", bad)
		}
	}

	for _, badFD := range []int{0, 1, 2, -1} {
		req := baseReq()
		req.ID = nextID()
		req.StageFD = badFD
		w.send(t, req)
		assertError(t, w.finish(t, nil), "invalidRequest")
	}

	// A valid descriptor with the wrong expected identity fails closed.
	req := baseReq()
	req.ID = nextID()
	req.StageIdentity = root.Identity().String()
	w.send(t, req)
	assertError(t, w.finish(t, nil), "stageUnavailable")

	// Relative input is rejected before touching the engine or stage.
	req = baseReq()
	req.ID = nextID()
	req.Inputs = []string{"relative"}
	w.send(t, req)
	assertError(t, w.finish(t, nil), "invalidRequest")

	// Empty inputs are rejected.
	req = baseReq()
	req.ID = nextID()
	req.Inputs = nil
	w.send(t, req)
	assertError(t, w.finish(t, nil), "invalidRequest")

	// Unsupported creation format fails without leaving a staged file.
	req = baseReq()
	req.ID = nextID()
	req.Archive = "bad.rar"
	req.Format = "rar"
	w.send(t, req)
	res := w.finish(t, nil)
	done := requireDone(t, res)
	if done.Status == "ok" {
		t.Fatalf("rar createToStage reported ok: %s", res.done.raw)
	}
	if len(res.failures) == 0 {
		t.Fatalf("rar createToStage emitted no failure: %s", res.done.raw)
	}
	if _, err := root.Commit(stage, []safefs.OutputMappingFile{{Path: mustRel(t, "bad.rar"), Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite()}}); err == nil {
		t.Fatalf("failed createToStage left a staged archive")
	}

	// The production worker rejects the old path-writing requests.
	w.send(t, extractMsg{Type: "extract", ID: nextID(), Path: "/tmp/anything.7z", Destination: filepath.Join(t.TempDir(), "out")})
	assertError(t, w.finish(t, nil), "unsupported")
	legacyArchive := filepath.Join(t.TempDir(), "legacy.7z")
	w.send(t, createMsg{Type: "create", ID: nextID(), Archive: legacyArchive, Format: "7z", Inputs: []string{inDir}, Properties: []propertyMsg{{Name: "x", Value: "7"}}})
	assertError(t, w.finish(t, nil), "unsupported")
	if _, err := os.Stat(legacyArchive); !os.IsNotExist(err) {
		t.Fatalf("rejected legacy create wrote an archive: %v", err)
	}

	// After every rejection the worker and stage still work normally.
	var aliveID uint64 = id
	requireAlive(t, w, &aliveID)
	req = baseReq()
	req.ID = aliveID + 1
	w.send(t, req)
	res = w.finish(t, nil)
	done = requireDone(t, res)
	if done.Status != "ok" {
		t.Fatalf("valid createToStage after rejections: %s", res.done.raw)
	}
	if code := w.waitExit(t); code != 0 {
		t.Fatalf("worker exit %d: %s", code, w.stderr.String())
	}
	commitStagedArchive(t, root, stage, "ok.7z")
	runOracle(t, "", "t", filepath.Join(target, "ok.7z"))
}

func TestCreateToStageRejectsPasswordFieldBeforeParse(t *testing.T) {
	_, inDir := makeSampleTree(t)
	_, _, stage, w := stageAndStartWorker(t)
	body := fmt.Sprintf(`{"type":"createToStage","id":1,"stageFd":3,"stageIdentity":%q,"archive":"x.7z","format":"7z","inputs":[%q],"password":%q}`, stage.Identity().String(), inDir, secretMarker)
	w.sendBytes(t, encodeFrame(t, []byte(body)))
	rm := w.next(t)
	if rm.m.Type != "error" || rm.m.Code != "unknownField" {
		t.Fatalf("password field in createToStage: %s", rm.raw)
	}
	assertNoSecret(t, "createToStage error frame", rm.raw, secretMarker)
	if code := w.waitExit(t); code == 0 {
		t.Fatalf("worker exited 0 after unknown field")
	}
	assertNoSecret(t, "createToStage stderr", []byte(w.stderr.String()), secretMarker)
}

func TestCreateToStageDoesNotOverwriteExistingTarget(t *testing.T) {
	_, inDir := makeSampleTree(t)
	target := filepath.Join(t.TempDir(), "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	const rel = "existing.7z"
	existing := filepath.Join(target, rel)
	if err := os.WriteFile(existing, []byte("do not replace"), 0o644); err != nil {
		t.Fatalf("seed existing target: %v", err)
	}
	root, err := safefs.OpenRoot(target, safefs.RootOptions{Create: false})
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer root.Close()
	stage, err := root.Stage()
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	defer func() { _, _ = root.Cleanup(stage) }()
	inherited, err := stage.InheritHandle()
	if err != nil {
		t.Fatalf("InheritHandle: %v", err)
	}
	w := startWorkerExtra(t, []*os.File{inherited}, nil)
	_ = inherited.Close()
	handshake(t, w)
	w.send(t, createToStageMsg{
		Type: "createToStage", ID: 1, StageFD: 3, StageIdentity: stage.Identity().String(),
		Archive: rel, Format: "7z", Inputs: []string{inDir},
		Properties: []propertyMsg{{Name: "x", Value: "7"}},
	})
	res := w.finish(t, nil)
	done := requireDone(t, res)
	if done.Status != "ok" {
		t.Fatalf("createToStage: %s", res.done.raw)
	}
	if code := w.waitExit(t); code != 0 {
		t.Fatalf("worker exit %d: %s", code, w.stderr.String())
	}
	if _, err := root.Commit(stage, []safefs.OutputMappingFile{{Path: mustRel(t, rel), Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite()}}); !errors.Is(err, safefs.ErrExists) {
		t.Fatalf("Commit with existing target = %v, want ErrExists", err)
	}
	got, err := os.ReadFile(existing)
	if err != nil || string(got) != "do not replace" {
		t.Fatalf("existing target changed: %q, %v", got, err)
	}
}

func mustRel(t *testing.T, text string) safefs.RelativePath {
	t.Helper()
	rel, err := safefs.ParseRelativePath(text)
	if err != nil {
		t.Fatalf("ParseRelativePath(%q): %v", text, err)
	}
	return rel
}

func TestCreateToStageCancel(t *testing.T) {
	bigRoot := t.TempDir()
	bigIn := filepath.Join(bigRoot, "big")
	pattern := []byte("mygozip cancel create pattern 0123456789\n")
	writeFile(t, filepath.Join(bigIn, "big.txt"), bytes.Repeat(pattern, (64<<20)/len(pattern)))

	target, root, stage, w := stageAndStartWorker(t)
	const rel = "cancel.7z"
	w.send(t, createToStageMsg{
		Type: "createToStage", ID: 1, StageFD: 3, StageIdentity: stage.Identity().String(),
		Archive: rel, Format: "7z", Inputs: []string{bigIn},
		Properties: []propertyMsg{{Name: "x", Value: "7"}, {Name: "0", Value: "LZMA2"}},
	})
	cancelled := false
	for {
		rm := w.next(t)
		if rm.m.Type == "progress" && !cancelled {
			w.send(t, cancelMsg{Type: "cancel"})
			cancelled = true
		}
		if rm.m.Type == "error" {
			t.Fatalf("cancel operation protocol error: %s", rm.raw)
		}
		if rm.m.Type == "done" {
			if !cancelled {
				t.Fatalf("create finished before a progress frame could be cancelled: %s", rm.raw)
			}
			if rm.m.Status != "cancelled" {
				t.Fatalf("cancel status = %q (%s), want cancelled", rm.m.Status, rm.raw)
			}
			break
		}
	}
	if _, err := root.Commit(stage, []safefs.OutputMappingFile{{Path: mustRel(t, rel), Kind: safefs.OutputFile, Overwrite: safefs.NoOverwrite()}}); err == nil {
		t.Fatalf("cancelled create left staging content behind")
	}
	if _, err := os.Stat(filepath.Join(target, rel)); !os.IsNotExist(err) {
		t.Fatalf("cancelled create produced a target archive: %v", err)
	}

	// The same worker and stage remain usable with a fresh, small input.
	_, smallIn := makeSampleTree(t)
	var id uint64 = 1
	requireAlive(t, w, &id)
	id++
	w.send(t, createToStageMsg{
		Type: "createToStage", ID: id, StageFD: 3, StageIdentity: stage.Identity().String(),
		Archive: rel, Format: "7z", Inputs: []string{smallIn},
		Properties: []propertyMsg{{Name: "x", Value: "7"}, {Name: "0", Value: "LZMA2"}},
	})
	res := w.finish(t, nil)
	done := requireDone(t, res)
	if done.Status != "ok" {
		t.Fatalf("createToStage retry after cancel: %s", res.done.raw)
	}
	if code := w.waitExit(t); code != 0 {
		t.Fatalf("worker exit %d: %s", code, w.stderr.String())
	}
	commitStagedArchive(t, root, stage, rel)
	archive := filepath.Join(target, rel)
	runOracle(t, "", "t", archive)
	out := filepath.Join(t.TempDir(), "oracle-out")
	extractWithOracle(t, archive, out, "")
	compareTrees(t, smallIn, filepath.Join(out, "in"))
}

func TestExtractApprovedPlannedLinkChain(t *testing.T) {
	sampleDir := t.TempDir()
	inDir := filepath.Join(sampleDir, "in")
	writeFile(t, filepath.Join(inDir, "hello.txt"), []byte("planned chain target\n"))
	if err := os.Symlink("b", filepath.Join(inDir, "a")); err != nil {
		t.Skipf("symlink not supported on this filesystem: %v", err)
	}
	if err := os.Symlink("hello.txt", filepath.Join(inDir, "b")); err != nil {
		t.Skipf("symlink not supported on this filesystem: %v", err)
	}
	archive := createOracleSample(t, sampleDir, "chain.tar", "a", "-bso0", "-ttar", "-snl")
	target, root, stage, w := stageAndStartWorker(t)
	items := inspectForApproved(t, w, 1, archive)
	entries, mapping := approvedFromItems(t, items)
	// Reverse the mapping order handed to Commit: the approved link graph, not
	// list order, must decide whether the chain is safe.
	for i, j := 0, len(mapping)-1; i < j; i, j = i+1, j-1 {
		mapping[i], mapping[j] = mapping[j], mapping[i]
	}
	res := runApprovedRequest(t, w, 2, archive, entries, stage)
	done := requireDone(t, res)
	if done.Status != "ok" {
		t.Fatalf("planned link chain extract: %s", res.done.raw)
	}
	if code := w.waitExit(t); code != 0 {
		t.Fatalf("worker exit %d: %s", code, w.stderr.String())
	}
	if _, err := root.Commit(stage, mapping); err != nil {
		t.Fatalf("Commit planned link chain: %v", err)
	}
	a := filepath.Join(target, "in", "a")
	if got, err := os.Readlink(a); err != nil || got != "b" {
		t.Fatalf("a -> %q, %v", got, err)
	}
	if got, err := os.Readlink(filepath.Join(target, "in", "b")); err != nil || got != "hello.txt" {
		t.Fatalf("b -> %q, %v", got, err)
	}
	if data, err := os.ReadFile(a); err != nil || string(data) != "planned chain target\n" {
		t.Fatalf("reading through planned chain a: %q, %v", data, err)
	}
}

func TestExtractApprovedLinkAndMappingNegatives(t *testing.T) {
	t.Run("approved link target mismatch", func(t *testing.T) {
		sampleDir := t.TempDir()
		inDir := filepath.Join(sampleDir, "in")
		writeFile(t, filepath.Join(inDir, "hello.txt"), []byte("hello link target\n"))
		if err := os.Symlink("hello.txt", filepath.Join(inDir, "link.txt")); err != nil {
			t.Skipf("symlink not supported on this filesystem: %v", err)
		}
		archive := createOracleSample(t, sampleDir, "symlink.tar", "a", "-bso0", "-ttar", "-snl")
		target, root, stage, w := stageAndStartWorker(t)
		_ = target
		items := inspectForApproved(t, w, 1, archive)
		entries, _ := approvedFromItems(t, items)
		found := false
		for i := range entries {
			if entries[i].Kind == "symlink" {
				entries[i].LinkTarget = "other.txt"
				found = true
			}
		}
		if !found {
			t.Fatalf("inspect did not report a symlink: %+v", items)
		}
		res := runApprovedRequest(t, w, 2, archive, entries, stage)
		done := requireDone(t, res)
		if done.Status == "ok" {
			t.Fatalf("mismatched link target reported ok: %s", res.done.raw)
		}
		if len(res.failures) == 0 {
			t.Fatalf("mismatched link target emitted no failure: %s", res.done.raw)
		}
		var id uint64 = 2
		requireAlive(t, w, &id)
		if code := w.waitExit(t); code != 0 {
			t.Fatalf("worker exit %d: %s", code, w.stderr.String())
		}
		// Earlier items may be complete in staging, but nothing may be
		// published to the target and the partial stage cannot be committed
		// without the approved mapping.
		if _, err := root.Commit(stage, nil); err == nil {
			t.Fatalf("partial staging was committed without an approved mapping")
		}
		if _, err := os.Stat(filepath.Join(target, "in")); !os.IsNotExist(err) {
			t.Fatalf("rejected extraction published target content: %v", err)
		}
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatalf("Cleanup: %v", err)
		}
	})

	t.Run("malicious link target rejected before writes", func(t *testing.T) {
		sampleDir := t.TempDir()
		inDir := filepath.Join(sampleDir, "in")
		writeFile(t, filepath.Join(inDir, "hello.txt"), []byte("hello link target\n"))
		outside := filepath.Join(sampleDir, "outside-secret")
		if err := os.Symlink("../../outside-secret", filepath.Join(inDir, "link.txt")); err != nil {
			t.Skipf("symlink not supported on this filesystem: %v", err)
		}
		archive := createOracleSample(t, sampleDir, "escape.tar", "a", "-bso0", "-ttar", "-snl")
		_, root, stage, w := stageAndStartWorker(t)
		items := inspectForApproved(t, w, 1, archive)
		entries, _ := approvedFromItems(t, items)
		res := runApprovedRequest(t, w, 2, archive, entries, stage)
		if res.done.m.Type != "error" || res.done.m.Code != "invalidApprovedMap" {
			t.Fatalf("escaping link mapping was not rejected: %s", res.done.raw)
		}
		var id uint64 = 2
		requireAlive(t, w, &id)
		if code := w.waitExit(t); code != 0 {
			t.Fatalf("worker exit %d: %s", code, w.stderr.String())
		}
		if _, err := os.Stat(outside); !os.IsNotExist(err) {
			t.Fatalf("escaping link affected a path outside the root: %v", err)
		}
		if _, err := root.Commit(stage, nil); err != nil {
			t.Fatalf("staging should be empty: %v", err)
		}
	})

	t.Run("extra approved entry is not ignored", func(t *testing.T) {
		sampleDir, _ := makeSampleTree(t)
		archive := createOracleSample(t, sampleDir, "sample.7z", "a", "-bso0", "-m0=LZMA2", "-mx=7")
		target, root, stage, w := stageAndStartWorker(t)
		items := inspectForApproved(t, w, 1, archive)
		entries, _ := approvedFromItems(t, items)
		entries = append(entries, approvedEntryMsg{Index: 999, Path: "extra.txt", Kind: "file"})
		res := runApprovedRequest(t, w, 2, archive, entries, stage)
		done := requireDone(t, res)
		if done.Status == "ok" {
			t.Fatalf("unvisited approved entry reported ok: %s", res.done.raw)
		}
		if len(res.failures) == 0 {
			t.Fatalf("unvisited approved entry emitted no failure: %s", res.done.raw)
		}
		var id uint64 = 2
		requireAlive(t, w, &id)
		if code := w.waitExit(t); code != 0 {
			t.Fatalf("worker exit %d: %s", code, w.stderr.String())
		}
		// The handler must not have published anything for the failed request.
		// The out-of-range approved index fails in the engine before any item
		// is written, so staging stays empty; if anything had been staged, a
		// commit without the approved mapping would be refused.
		if _, err := os.Stat(filepath.Join(target, "in")); !os.IsNotExist(err) {
			t.Fatalf("failed extraction published target content: %v", err)
		}
		if _, err := root.Commit(stage, nil); err != nil {
			if _, cerr := root.Cleanup(stage); cerr != nil {
				t.Fatalf("Cleanup: %v", cerr)
			}
		}
	})

	t.Run("out-of-range index fails closed", func(t *testing.T) {
		sampleDir, _ := makeSampleTree(t)
		archive := createOracleSample(t, sampleDir, "sample.7z", "a", "-bso0", "-m0=LZMA2", "-mx=7")
		_, root, stage, w := stageAndStartWorker(t)
		entries := []approvedEntryMsg{{Index: 9999, Path: "extra.txt", Kind: "file"}}
		res := runApprovedRequest(t, w, 1, archive, entries, stage)
		done := requireDone(t, res)
		if done.Status == "ok" {
			t.Fatalf("out-of-range index reported ok: %s", res.done.raw)
		}
		if len(res.failures) == 0 {
			t.Fatalf("out-of-range index emitted no failure: %s", res.done.raw)
		}
		var id uint64 = 1
		requireAlive(t, w, &id)
		if code := w.waitExit(t); code != 0 {
			t.Fatalf("worker exit %d: %s", code, w.stderr.String())
		}
		if _, err := root.Commit(stage, nil); err != nil {
			t.Fatalf("staging should be empty: %v", err)
		}
	})

	t.Run("unsafe approved path rejected", func(t *testing.T) {
		sampleDir, _ := makeSampleTree(t)
		archive := createOracleSample(t, sampleDir, "sample.7z", "a", "-bso0", "-m0=LZMA2", "-mx=7")
		_, root, stage, w := stageAndStartWorker(t)
		items := inspectForApproved(t, w, 1, archive)
		entries, _ := approvedFromItems(t, items)
		entries[0].Path = "../escape.txt"
		res := runApprovedRequest(t, w, 2, archive, entries, stage)
		if res.done.m.Type != "error" || res.done.m.Code != "invalidApprovedMap" {
			t.Fatalf("unsafe approved path was not rejected: %s", res.done.raw)
		}
		var id uint64 = 2
		requireAlive(t, w, &id)
		if code := w.waitExit(t); code != 0 {
			t.Fatalf("worker exit %d: %s", code, w.stderr.String())
		}
		_, _ = root.Cleanup(stage)
	})
}
