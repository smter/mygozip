package fileops_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"mygozip/internal/fileops"
	"mygozip/internal/safefs"
)

func newService(trash fileops.Trash) *fileops.Service {
	return fileops.New(fileops.Config{Trash: trash})
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir parent %s: %v", path, err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func writeText(t *testing.T, path, text string) {
	t.Helper()
	writeFile(t, path, []byte(text))
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func mustExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("expected %s to exist: %v", path, err)
	}
}

func mustNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected %s not to exist, Lstat err=%v", path, err)
	}
}

func mustDir(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("Lstat %s: %v", path, err)
	}
	if !info.IsDir() {
		t.Fatalf("%s is %s, want directory", path, info.Mode())
	}
}

func mustFile(t *testing.T, path string, want string) {
	t.Helper()
	got := string(readFile(t, path))
	if got != want {
		t.Fatalf("%s content = %q, want %q", path, got, want)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symbolic link creation unavailable on Windows: %v", err)
		}
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

type treeNode struct {
	Kind string // dir, file, link, other
	Data string // sha256 hex for files
	Link string
}

func treeState(t *testing.T, root string) map[string]treeNode {
	t.Helper()
	out := make(map[string]treeNode)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return rerr
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		info, ierr := os.Lstat(path)
		if ierr != nil {
			return ierr
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, lerr := os.Readlink(path)
			if lerr != nil {
				return lerr
			}
			out[rel] = treeNode{Kind: "link", Link: target}
		case info.IsDir():
			out[rel] = treeNode{Kind: "dir"}
		case info.Mode().IsRegular():
			sum := sha256.Sum256(readFile(t, path))
			out[rel] = treeNode{Kind: "file", Data: hex.EncodeToString(sum[:])}
		default:
			out[rel] = treeNode{Kind: "other"}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}

func countTree(state map[string]treeNode) (files, dirs, links int) {
	for _, n := range state {
		switch n.Kind {
		case "file":
			files++
		case "dir":
			dirs++
		case "link":
			links++
		}
	}
	return files, dirs, links
}

func treeBytes(t *testing.T, root string) int64 {
	t.Helper()
	var total int64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, ierr := os.Lstat(path)
		if ierr != nil {
			return ierr
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk bytes %s: %v", root, err)
	}
	return total
}

func sameTree(t *testing.T, got, want map[string]treeNode, label string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %d entries, want %d; got=%v want=%v", label, len(got), len(want), got, want)
	}
	for k, v := range want {
		g, ok := got[k]
		if !ok {
			t.Fatalf("%s: missing %q", label, k)
		}
		if g != v {
			t.Fatalf("%s: %q = %+v, want %+v", label, k, g, v)
		}
	}
}

func assertNoStaging(t *testing.T, root string) {
	t.Helper()
	if !fileExists(root) {
		return
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), ".mygozip-staging-") {
			t.Errorf("staging residue at %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk staging %s: %v", root, err)
	}
}

func planOK(t *testing.T, svc *fileops.Service, req fileops.Request) *fileops.Plan {
	t.Helper()
	p, err := svc.Plan(context.Background(), req)
	if err != nil {
		t.Fatalf("Plan(%+v): %v", req, err)
	}
	return p
}

func planErr(t *testing.T, svc *fileops.Service, req fileops.Request) error {
	t.Helper()
	_, err := svc.Plan(context.Background(), req)
	if err == nil {
		t.Fatalf("Plan(%+v) succeeded, want error", req)
	}
	return err
}

func confirmOK(t *testing.T, p *fileops.Plan, repl ...fileops.Replacement) fileops.Confirmation {
	t.Helper()
	c, err := p.Confirm(repl...)
	if err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	return c
}

func runOK(t *testing.T, svc *fileops.Service, p *fileops.Plan, c fileops.Confirmation, opts fileops.RunOptions) fileops.Result {
	t.Helper()
	res, err := svc.Run(context.Background(), p, c, opts)
	if err != nil {
		t.Fatalf("Run: %v (result=%+v)", err, res)
	}
	return res
}

func expectStatus(t *testing.T, res fileops.Result, i int, want fileops.Status) {
	t.Helper()
	if i >= len(res.Items) {
		t.Fatalf("result has %d items, want item %d; result=%+v", len(res.Items), i, res)
	}
	if got := res.Items[i].Status; got != want {
		t.Fatalf("item %d (source %q) status = %s, want %s (err=%v, result=%+v)", i, res.Items[i].Source, got, want, res.Items[i].Err, res)
	}
}

func safefsInspect(t *testing.T, dir, name string) safefs.Existing {
	t.Helper()
	root, err := safefs.OpenRoot(dir, safefs.RootOptions{})
	if err != nil {
		t.Fatalf("safefs.OpenRoot(%s): %v", dir, err)
	}
	defer root.Close()
	rel, err := safefs.ParseRelativePath(name)
	if err != nil {
		t.Fatalf("ParseRelativePath(%s): %v", name, err)
	}
	info, err := root.Inspect(rel)
	if err != nil {
		t.Fatalf("Inspect(%s): %v", name, err)
	}
	return info
}

type fakeTrash struct {
	mu     sync.Mutex
	bucket string
	calls  []string
	moved  map[string]string
	err    error
	errFor map[string]error
	lie    bool
}

func newFakeTrash(t *testing.T) *fakeTrash {
	t.Helper()
	return &fakeTrash{
		bucket: filepath.Join(t.TempDir(), "trash-bucket"),
		moved:  make(map[string]string),
		errFor: make(map[string]error),
	}
}

func (f *fakeTrash) Trash(path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, path)
	if f.err != nil {
		return f.err
	}
	if e := f.errFor[path]; e != nil {
		return e
	}
	if f.lie {
		return nil
	}
	if err := os.MkdirAll(f.bucket, 0o755); err != nil {
		return err
	}
	dst := filepath.Join(f.bucket, fmt.Sprintf("%03d-%s", len(f.calls), filepath.Base(path)))
	if err := os.Rename(path, dst); err != nil {
		return err
	}
	f.moved[path] = dst
	return nil
}

func (f *fakeTrash) callList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeTrash) movedTo(path string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.moved[path]
}

func TestPlanRequiresExplicitConfirmation(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "src.txt")
	writeText(t, src, "data")
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	trash := newFakeTrash(t)
	svc := newService(trash)

	plans := []struct {
		name string
		p    *fileops.Plan
	}{
		{"create-dir", planOK(t, svc, fileops.Request{Op: fileops.OpCreateDir, TargetDir: target, Name: "newdir"})},
		{"create-file", planOK(t, svc, fileops.Request{Op: fileops.OpCreateFile, TargetDir: target, Name: "newfile"})},
		{"copy", planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: target})},
		{"move", planOK(t, svc, fileops.Request{Op: fileops.OpMove, Sources: []string{src}, TargetDir: target})},
		{"rename", planOK(t, svc, fileops.Request{Op: fileops.OpRename, Sources: []string{src}, Name: "renamed.txt"})},
		{"trash", planOK(t, svc, fileops.Request{Op: fileops.OpTrash, Sources: []string{src}})},
		{"delete", planOK(t, svc, fileops.Request{Op: fileops.OpDeletePermanent, Sources: []string{src}})},
	}
	for _, tc := range plans {
		res, err := svc.Run(context.Background(), tc.p, fileops.Confirmation{}, fileops.RunOptions{})
		if !errors.Is(err, fileops.ErrConfirmationRequired) {
			t.Errorf("%s zero confirmation: err = %v, want ErrConfirmationRequired", tc.name, err)
		}
		if len(res.Items) != 0 {
			t.Errorf("%s zero confirmation returned items %+v", tc.name, res.Items)
		}
	}
	mustExist(t, src)
	mustNotExist(t, filepath.Join(target, "newdir"))
	mustNotExist(t, filepath.Join(target, "newfile"))
	mustNotExist(t, filepath.Join(target, "src.txt"))
	mustNotExist(t, filepath.Join(base, "renamed.txt"))
	if calls := trash.callList(); len(calls) != 0 {
		t.Fatalf("zero confirmation reached trash adapter: %v", calls)
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Fatalf("zero confirmation wrote target entries: %v", entries)
	}

	confCreate := confirmOK(t, plans[0].p)
	res, err := svc.Run(context.Background(), plans[2].p, confCreate, fileops.RunOptions{})
	if !errors.Is(err, fileops.ErrConfirmationMismatch) {
		t.Fatalf("cross-plan confirmation err = %v, want ErrConfirmationMismatch", err)
	}
	if len(res.Items) != 0 {
		t.Fatalf("cross-plan confirmation returned items %+v", res.Items)
	}
	mustNotExist(t, filepath.Join(target, "src.txt"))
}

func TestCreateDirectoryConflictsAndNames(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	svc := newService(nil)

	p := planOK(t, svc, fileops.Request{Op: fileops.OpCreateDir, TargetDir: target, Name: "新建目录"})
	if items := p.Items(); len(items) != 1 || items[0].Entries != 1 || items[0].Kind != safefs.OutputDir || items[0].Target != filepath.Join(target, "新建目录") {
		t.Fatalf("unexpected create-dir plan items: %+v", items)
	}
	res := runOK(t, svc, p, confirmOK(t, p), fileops.RunOptions{})
	expectStatus(t, res, 0, fileops.StatusDone)
	if res.Items[0].Published.Dirs != 1 || res.Items[0].Published.Files != 0 || res.Items[0].Published.Links != 0 {
		t.Fatalf("create-dir published = %+v, want 1 dir", res.Items[0].Published)
	}
	mustDir(t, filepath.Join(target, "新建目录"))
	assertNoStaging(t, target)

	// Ask reports a non-replaceable conflict and Confirm refuses.
	pAsk := planOK(t, svc, fileops.Request{Op: fileops.OpCreateDir, TargetDir: target, Name: "新建目录"})
	conf := pAsk.Conflicts()
	if len(conf) != 1 || conf[0].Kind != safefs.OutputDir || conf[0].Replaceable || conf[0].Target != filepath.Join(target, "新建目录") {
		t.Fatalf("ask conflicts = %+v", conf)
	}
	if _, err := pAsk.Confirm(); !errors.Is(err, fileops.ErrConflict) {
		t.Fatalf("ask Confirm err = %v, want ErrConflict", err)
	}
	var cerr *fileops.ConflictError
	if _, err := pAsk.Confirm(); !errors.As(err, &cerr) || len(cerr.Conflicts) != 1 {
		t.Fatalf("ask Confirm error type = %v, want *ConflictError", err)
	}
	mustDir(t, filepath.Join(target, "新建目录"))

	// Skip leaves the existing directory and succeeds.
	pSkip := planOK(t, svc, fileops.Request{Op: fileops.OpCreateDir, TargetDir: target, Name: "新建目录", Conflict: fileops.ConflictSkip})
	res = runOK(t, svc, pSkip, confirmOK(t, pSkip), fileops.RunOptions{})
	expectStatus(t, res, 0, fileops.StatusSkipped)
	if res.Items[0].Published.Dirs != 0 {
		t.Fatalf("skip published = %+v", res.Items[0].Published)
	}
	mustDir(t, filepath.Join(target, "新建目录"))

	// Replace is never allowed for an existing directory.
	pRep := planOK(t, svc, fileops.Request{Op: fileops.OpCreateDir, TargetDir: target, Name: "新建目录", Conflict: fileops.ConflictReplace})
	if _, err := pRep.Confirm(); !errors.Is(err, fileops.ErrConflict) {
		t.Fatalf("replace existing dir Confirm err = %v, want ErrConflict", err)
	}

	// Create a file with the same name; create-dir must still not replace it.
	fileTarget := filepath.Join(target, "as-file")
	writeText(t, fileTarget, "keep")
	pFile := planOK(t, svc, fileops.Request{Op: fileops.OpCreateDir, TargetDir: target, Name: "as-file", Conflict: fileops.ConflictReplace})
	if conf := pFile.Conflicts(); len(conf) != 1 || conf[0].Kind != safefs.OutputFile || conf[0].Replaceable {
		t.Fatalf("create-dir vs file conflicts = %+v", conf)
	}
	if _, err := pFile.Confirm(); !errors.Is(err, fileops.ErrConflict) {
		t.Fatalf("create-dir vs existing file Confirm err = %v, want ErrConflict", err)
	}
	pFileSkip := planOK(t, svc, fileops.Request{Op: fileops.OpCreateDir, TargetDir: target, Name: "as-file", Conflict: fileops.ConflictSkip})
	res = runOK(t, svc, pFileSkip, confirmOK(t, pFileSkip), fileops.RunOptions{})
	expectStatus(t, res, 0, fileops.StatusSkipped)
	mustFile(t, fileTarget, "keep")

	for _, name := range []string{"a/b", ".", "..", "CON", "trail.", "trail ", "a:b", "a\b", ""} {
		err := planErr(t, svc, fileops.Request{Op: fileops.OpCreateDir, TargetDir: target, Name: name})
		if !errors.Is(err, fileops.ErrInvalidRequest) {
			t.Errorf("create-dir name %q: err = %v, want ErrInvalidRequest", name, err)
		}
	}
	assertNoStaging(t, target)
}

func TestCreateFileReplaceIdentityAndRaces(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	targetFile := filepath.Join(target, "note.txt")
	writeText(t, targetFile, "OLD")
	svc := newService(nil)

	// Ask: reports identity but does not allow confirmation.
	pAsk := planOK(t, svc, fileops.Request{Op: fileops.OpCreateFile, TargetDir: target, Name: "note.txt"})
	conf := pAsk.Conflicts()
	if len(conf) != 1 || !conf[0].Replaceable || conf[0].Kind != safefs.OutputFile {
		t.Fatalf("ask conflicts = %+v", conf)
	}
	actual := safefsInspect(t, target, "note.txt")
	if conf[0].Identity != actual.Identity {
		t.Fatalf("conflict identity = %s, want safefs identity %s", conf[0].Identity, actual.Identity)
	}
	if _, err := pAsk.Confirm(); !errors.Is(err, fileops.ErrConflict) {
		t.Fatalf("ask Confirm err = %v, want ErrConflict", err)
	}
	mustFile(t, targetFile, "OLD")

	// Replace requires exact identity.
	pRep := planOK(t, svc, fileops.Request{Op: fileops.OpCreateFile, TargetDir: target, Name: "note.txt", Conflict: fileops.ConflictReplace})
	conf = pRep.Conflicts()
	if len(conf) != 1 || !conf[0].Replaceable {
		t.Fatalf("replace conflicts = %+v", conf)
	}
	if _, err := pRep.Confirm(); !errors.Is(err, fileops.ErrConfirmationRequired) {
		t.Fatalf("missing replacement err = %v, want ErrConfirmationRequired", err)
	}
	wrong := safefs.FileIdentity{Volume: conf[0].Identity.Volume + 1, ID: conf[0].Identity.ID}
	if _, err := pRep.Confirm(fileops.Replacement{Target: conf[0].Target, Identity: wrong}); !errors.Is(err, fileops.ErrConfirmationMismatch) {
		t.Fatalf("wrong identity err = %v, want ErrConfirmationMismatch", err)
	}
	if _, err := pRep.Confirm(fileops.Replacement{Target: conf[0].Target, Identity: conf[0].Identity}, fileops.Replacement{Target: "elsewhere", Identity: conf[0].Identity}); !errors.Is(err, fileops.ErrConfirmationMismatch) {
		t.Fatalf("extra replacement err = %v, want ErrConfirmationMismatch", err)
	}
	consent := pRep.RequiredReplacements()
	if len(consent) != 1 || consent[0].Target != conf[0].Target || consent[0].Identity != conf[0].Identity {
		t.Fatalf("RequiredReplacements = %+v", consent)
	}
	c := confirmOK(t, pRep, consent...)
	if got := c.ReplacementConsent(); len(got) != 1 || got[0] != consent[0] {
		t.Fatalf("confirmation consent = %+v, want %+v", got, consent)
	}
	res := runOK(t, svc, pRep, c, fileops.RunOptions{})
	expectStatus(t, res, 0, fileops.StatusDone)
	if res.Items[0].Published.Files != 1 {
		t.Fatalf("replace create published = %+v", res.Items[0].Published)
	}
	mustFile(t, targetFile, "")
	assertNoStaging(t, target)

	// Target changed between plan and run: stale, never overwritten.
	writeText(t, targetFile, "BEFORE-RUN")
	pRep2 := planOK(t, svc, fileops.Request{Op: fileops.OpCreateFile, TargetDir: target, Name: "note.txt", Conflict: fileops.ConflictReplace})
	c2 := confirmOK(t, pRep2, pRep2.RequiredReplacements()...)
	if err := os.Remove(targetFile); err != nil {
		t.Fatal(err)
	}
	writeText(t, targetFile, "REPLACED-AFTER-PLAN")
	res, err := svc.Run(context.Background(), pRep2, c2, fileops.RunOptions{})
	if !errors.Is(err, fileops.ErrPlanStale) {
		t.Fatalf("stale target err = %v, want ErrPlanStale", err)
	}
	mustFile(t, targetFile, "REPLACED-AFTER-PLAN")
	if len(res.Items) != 0 {
		t.Fatalf("stale preflight returned items: %+v", res.Items)
	}

	// Target changes between preCommit check and commit: identity mismatch.
	pRep3 := planOK(t, svc, fileops.Request{Op: fileops.OpCreateFile, TargetDir: target, Name: "note.txt", Conflict: fileops.ConflictReplace})
	c3 := confirmOK(t, pRep3, pRep3.RequiredReplacements()...)
	res, err = svc.Run(context.Background(), pRep3, c3, fileops.RunOptions{Progress: func(pr fileops.Progress) {
		if pr.Phase == fileops.PhasePublish {
			_ = os.Remove(targetFile)
			_ = os.WriteFile(targetFile, []byte("RACED"), 0o644)
		}
	}})
	if !errors.Is(err, fileops.ErrPlanStale) {
		t.Fatalf("raced replace err = %v, want ErrPlanStale", err)
	}
	expectStatus(t, res, 0, fileops.StatusFailed)
	mustFile(t, targetFile, "RACED")
	mustNotExist(t, filepath.Join(target, "src.txt"))
	assertNoStaging(t, target)

	// Target appears between plan and run under Ask: ConflictError, no write.
	pAsk2 := planOK(t, svc, fileops.Request{Op: fileops.OpCreateFile, TargetDir: target, Name: "appeared.txt"})
	cAsk := confirmOK(t, pAsk2)
	writeText(t, filepath.Join(target, "appeared.txt"), "APPEARED")
	res, err = svc.Run(context.Background(), pAsk2, cAsk, fileops.RunOptions{})
	if !errors.Is(err, fileops.ErrConflict) {
		t.Fatalf("appeared target err = %v, want ErrConflict", err)
	}
	mustFile(t, filepath.Join(target, "appeared.txt"), "APPEARED")
	if len(res.Items) != 0 {
		t.Fatalf("ask preflight returned items: %+v", res.Items)
	}

	// Creating a file cannot replace an existing directory.
	if err := os.MkdirAll(filepath.Join(target, "dir-conflict"), 0o755); err != nil {
		t.Fatal(err)
	}
	pDir := planOK(t, svc, fileops.Request{Op: fileops.OpCreateFile, TargetDir: target, Name: "dir-conflict", Conflict: fileops.ConflictReplace})
	if conf := pDir.Conflicts(); len(conf) != 1 || conf[0].Kind != safefs.OutputDir || conf[0].Replaceable {
		t.Fatalf("create-file vs dir conflicts = %+v", conf)
	}
	if _, err := pDir.Confirm(); !errors.Is(err, fileops.ErrConflict) {
		t.Fatalf("create-file vs dir Confirm err = %v, want ErrConflict", err)
	}
	mustDir(t, filepath.Join(target, "dir-conflict"))
}

func TestCopyTreeAndSingleSources(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := filepath.Join(base, "src", "payload")
	writeText(t, filepath.Join(payload, "readme.txt"), "hello payload")
	writeText(t, filepath.Join(payload, "sub", "data.bin"), string(bytesPattern(200000)))
	writeText(t, filepath.Join(payload, "中文 文件.txt"), "UTF-8 内容")
	writeFile(t, filepath.Join(payload, "zero.bin"), nil)
	if err := os.MkdirAll(filepath.Join(payload, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		mustSymlink(t, "readme.txt", filepath.Join(payload, "link"))
		mustSymlink(t, "../readme.txt", filepath.Join(payload, "sub", "up"))
	}
	wantPayload := treeState(t, payload)
	wantFiles, wantDirs, wantLinks := countTree(wantPayload)
	wantBytes := treeBytes(t, payload)

	svc := newService(nil)
	p := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{payload}, TargetDir: target})
	items := p.Items()
	if len(items) != 1 {
		t.Fatalf("plan items = %+v", items)
	}
	if items[0].Source != payload || items[0].Target != filepath.Join(target, "payload") || items[0].Kind != safefs.OutputDir {
		t.Fatalf("plan item = %+v", items[0])
	}
	if wantEntries := 1 + len(wantPayload); items[0].Entries != wantEntries || items[0].Bytes != wantBytes {
		t.Fatalf("plan entries/bytes = %d/%d, want %d/%d", items[0].Entries, items[0].Bytes, wantEntries, wantBytes)
	}
	if len(p.Conflicts()) != 0 {
		t.Fatalf("unexpected conflicts: %+v", p.Conflicts())
	}
	var events []fileops.Progress
	res := runOK(t, svc, p, confirmOK(t, p), fileops.RunOptions{Progress: func(pr fileops.Progress) { events = append(events, pr) }})
	expectStatus(t, res, 0, fileops.StatusDone)
	gotPublished := res.Items[0].Published
	if gotPublished.Files != wantFiles || gotPublished.Dirs != wantDirs+1 || gotPublished.Links != wantLinks {
		t.Fatalf("published = %+v, want files=%d dirs=%d links=%d", gotPublished, wantFiles, wantDirs+1, wantLinks)
	}
	if res.Items[0].Removed != (fileops.Removed{}) || len(res.Items[0].Leftovers) != 0 {
		t.Fatalf("copy unexpectedly removed source: %+v", res.Items[0])
	}
	gotPayload := treeState(t, filepath.Join(target, "payload"))
	sameTree(t, gotPayload, wantPayload, "copied payload")
	mustExist(t, payload)
	sameTree(t, treeState(t, payload), wantPayload, "source payload after copy")
	assertNoStaging(t, target)

	// Progress shape: Prepare first, Publish present, Done last, bytes reach total.
	if len(events) < 4 {
		t.Fatalf("progress events = %d, want several", len(events))
	}
	if events[0].Phase != fileops.PhasePrepare || events[len(events)-1].Phase != fileops.PhaseDone {
		t.Fatalf("progress ends = %s..%s, want prepare..done", events[0].Phase, events[len(events)-1].Phase)
	}
	sawPublish := false
	for _, ev := range events {
		if ev.Op != fileops.OpCopy || ev.ItemIndex != 0 || ev.ItemCount != 1 {
			t.Fatalf("progress envelope = %+v", ev)
		}
		if ev.BytesTotal != wantBytes {
			t.Fatalf("progress bytes total = %d, want %d", ev.BytesTotal, wantBytes)
		}
		if ev.Phase == fileops.PhasePublish {
			sawPublish = true
			if ev.BytesDone != wantBytes {
				t.Fatalf("publish bytes done = %d, want %d", ev.BytesDone, wantBytes)
			}
		}
	}
	if !sawPublish {
		t.Fatalf("no publish progress event in %+v", events)
	}
	if got := events[len(events)-1]; got.BytesDone != wantBytes || got.EntriesDone != 1+len(wantPayload) {
		t.Fatalf("final progress = %+v", got)
	}

	// Single file copy.
	single := filepath.Join(base, "src", "single.txt")
	writeText(t, single, "single")
	p = planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{single}, TargetDir: target})
	res = runOK(t, svc, p, confirmOK(t, p), fileops.RunOptions{})
	expectStatus(t, res, 0, fileops.StatusDone)
	mustFile(t, filepath.Join(target, "single.txt"), "single")
	if res.Items[0].Published.Files != 1 || res.Items[0].Published.Dirs != 0 {
		t.Fatalf("single file published = %+v", res.Items[0].Published)
	}
	mustExist(t, single)
	assertNoStaging(t, target)

	// Empty directory copy.
	emptySrc := filepath.Join(base, "src", "empty-src")
	if err := os.MkdirAll(emptySrc, 0o755); err != nil {
		t.Fatal(err)
	}
	p = planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{emptySrc}, TargetDir: target})
	res = runOK(t, svc, p, confirmOK(t, p), fileops.RunOptions{})
	expectStatus(t, res, 0, fileops.StatusDone)
	mustDir(t, filepath.Join(target, "empty-src"))
	if res.Items[0].Published.Dirs != 1 || res.Items[0].Published.Files != 0 {
		t.Fatalf("empty dir published = %+v", res.Items[0].Published)
	}
	assertNoStaging(t, target)
}

func bytesPattern(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte(i % 251)
	}
	return out
}

func TestCopyMultipleSourcesProgressAndCollision(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	srcA := filepath.Join(base, "srcA")
	srcB := filepath.Join(base, "srcB")
	writeText(t, filepath.Join(srcA, "a.txt"), "aaa")
	writeText(t, filepath.Join(srcA, "sub", "nested.txt"), "nested")
	writeText(t, filepath.Join(srcB, "b.txt"), "bbb")
	wantA := treeState(t, srcA)
	wantB := treeState(t, srcB)

	svc := newService(nil)
	p := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{srcA, srcB}, TargetDir: target})
	if items := p.Items(); len(items) != 2 || items[0].Target != filepath.Join(target, "srcA") || items[1].Target != filepath.Join(target, "srcB") {
		t.Fatalf("plan items = %+v", items)
	}
	seenItems := map[int]int{}
	res := runOK(t, svc, p, confirmOK(t, p), fileops.RunOptions{Progress: func(pr fileops.Progress) {
		if pr.ItemCount != 2 || pr.Op != fileops.OpCopy {
			t.Errorf("progress envelope = %+v", pr)
		}
		seenItems[pr.ItemIndex]++
	}})
	if len(res.Items) != 2 {
		t.Fatalf("items = %+v", res.Items)
	}
	expectStatus(t, res, 0, fileops.StatusDone)
	expectStatus(t, res, 1, fileops.StatusDone)
	sameTree(t, treeState(t, filepath.Join(target, "srcA")), wantA, "target srcA")
	sameTree(t, treeState(t, filepath.Join(target, "srcB")), wantB, "target srcB")
	if seenItems[0] == 0 || seenItems[1] == 0 {
		t.Fatalf("progress did not cover both items: %v", seenItems)
	}
	assertNoStaging(t, target)

	// Same basename from two different sources collides in the target.
	d1 := filepath.Join(base, "d1")
	d2 := filepath.Join(base, "d2")
	writeText(t, filepath.Join(d1, "same.txt"), "one")
	writeText(t, filepath.Join(d2, "same.txt"), "two")
	err := planErr(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{filepath.Join(d1, "same.txt"), filepath.Join(d2, "same.txt")}, TargetDir: target})
	if !errors.Is(err, fileops.ErrPathCollision) {
		t.Fatalf("same-basename collision err = %v, want ErrPathCollision", err)
	}
	mustNotExist(t, filepath.Join(target, "same.txt"))
	assertNoStaging(t, target)

	// Case-fold collision across sources from different directories.
	c1 := filepath.Join(base, "c1")
	c2 := filepath.Join(base, "c2")
	writeText(t, filepath.Join(c1, "Dir", "upper.txt"), "upper")
	writeText(t, filepath.Join(c2, "dir", "lower.txt"), "lower")
	err = planErr(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{filepath.Join(c1, "Dir"), filepath.Join(c2, "dir")}, TargetDir: target})
	if !errors.Is(err, fileops.ErrPathCollision) {
		t.Fatalf("case collision err = %v, want ErrPathCollision", err)
	}
	mustNotExist(t, filepath.Join(target, "Dir"))
	mustNotExist(t, filepath.Join(target, "dir"))
	assertNoStaging(t, target)
}

func TestCopyCancelAndProgress(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(base, "big.bin")
	data := bytesPattern(1 << 20)
	writeFile(t, src, data)
	svc := newService(nil)

	// Cancel from a copy progress event.
	p := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: target})
	c := confirmOK(t, p)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var sawBytes int64
	var sawTotal int64
	res, err := svc.Run(ctx, p, c, fileops.RunOptions{Progress: func(pr fileops.Progress) {
		if pr.Phase == fileops.PhaseCopy && pr.BytesDone > 0 {
			sawBytes = pr.BytesDone
			sawTotal = pr.BytesTotal
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled copy err = %v, want context.Canceled", err)
	}
	if !res.Canceled {
		t.Fatalf("Result.Canceled = false, want true")
	}
	expectStatus(t, res, 0, fileops.StatusCanceled)
	if sawBytes <= 0 || sawBytes >= int64(len(data)) {
		t.Fatalf("progress bytes before cancel = %d, want between 1 and %d", sawBytes, len(data)-1)
	}
	if sawTotal != int64(len(data)) {
		t.Fatalf("progress total = %d, want %d", sawTotal, len(data))
	}
	mustNotExist(t, filepath.Join(target, "big.bin"))
	mustExist(t, src)
	if got := readFile(t, src); string(got) != string(data) {
		t.Fatalf("source changed after canceled copy")
	}
	assertNoStaging(t, target)
	if res.Items[0].Published != (fileops.Published{}) || res.Items[0].Removed != (fileops.Removed{}) {
		t.Fatalf("canceled item counts = %+v", res.Items[0])
	}

	// Cancel at the publish checkpoint, before Commit: no target, source intact.
	p = planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: target})
	c = confirmOK(t, p)
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	res, err = svc.Run(ctx2, p, c, fileops.RunOptions{Progress: func(pr fileops.Progress) {
		if pr.Phase == fileops.PhasePublish {
			cancel2()
		}
	}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("publish-canceled copy err = %v, want context.Canceled", err)
	}
	expectStatus(t, res, 0, fileops.StatusCanceled)
	mustNotExist(t, filepath.Join(target, "big.bin"))
	mustExist(t, src)
	assertNoStaging(t, target)

	// Already canceled context before Run: nothing happens.
	p = planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: target})
	c = confirmOK(t, p)
	ctx3, cancel3 := context.WithCancel(context.Background())
	cancel3()
	res, err = svc.Run(ctx3, p, c, fileops.RunOptions{})
	if !errors.Is(err, context.Canceled) || !res.Canceled {
		t.Fatalf("pre-canceled run err=%v canceled=%v", err, res.Canceled)
	}
	mustNotExist(t, filepath.Join(target, "big.bin"))
	assertNoStaging(t, target)
}

func TestCancelAfterFinishedItemKeepsEarlierItems(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(base, "srcA", "a.bin")
	b := filepath.Join(base, "srcB", "b.bin")
	writeFile(t, a, bytesPattern(300000))
	writeText(t, b, "second")

	svc := newService(nil)
	for _, op := range []struct {
		name   string
		op     fileops.Op
		target string
	}{
		{"copy", fileops.OpCopy, filepath.Join(base, "copy-target")},
		{"move", fileops.OpMove, filepath.Join(base, "move-target")},
	} {
		t.Run(op.name, func(t *testing.T) {
			if err := os.MkdirAll(op.target, 0o755); err != nil {
				t.Fatal(err)
			}
			p := planOK(t, svc, fileops.Request{Op: op.op, Sources: []string{a, b}, TargetDir: op.target})
			c := confirmOK(t, p)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			res, err := svc.Run(ctx, p, c, fileops.RunOptions{Progress: func(pr fileops.Progress) {
				if pr.ItemIndex == 0 && pr.Phase == fileops.PhaseDone {
					cancel()
				}
			}})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want context.Canceled", err)
			}
			if !res.Canceled || len(res.Items) != 2 {
				t.Fatalf("result canceled=%v items=%+v", res.Canceled, res.Items)
			}
			expectStatus(t, res, 0, fileops.StatusDone)
			expectStatus(t, res, 1, fileops.StatusCanceled)
			mustFile(t, filepath.Join(op.target, "a.bin"), string(bytesPattern(300000)))
			mustNotExist(t, filepath.Join(op.target, "b.bin"))
			mustExist(t, b)
			if op.op == fileops.OpMove {
				mustNotExist(t, a)
				mustFile(t, b, "second")
			} else {
				mustExist(t, a)
			}
			assertNoStaging(t, op.target)
		})
	}
}

func TestSourceChangeDetected(t *testing.T) {
	base := t.TempDir()
	svc := newService(nil)

	t.Run("file changed before run", func(t *testing.T) {
		target := filepath.Join(base, "t1")
		_ = os.MkdirAll(target, 0o755)
		src := filepath.Join(base, "c1", "f.txt")
		writeText(t, src, "before")
		p := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: target})
		c := confirmOK(t, p)
		writeText(t, src, "after-plan-change")
		res, err := svc.Run(context.Background(), p, c, fileops.RunOptions{})
		if !errors.Is(err, fileops.ErrSourceChanged) {
			t.Fatalf("err = %v, want ErrSourceChanged", err)
		}
		if len(res.Items) != 0 {
			t.Fatalf("preflight source change returned items: %+v", res.Items)
		}
		mustNotExist(t, filepath.Join(target, "f.txt"))
		mustFile(t, src, "after-plan-change")
		assertNoStaging(t, target)
	})

	t.Run("directory gained entry before run", func(t *testing.T) {
		target := filepath.Join(base, "t2")
		_ = os.MkdirAll(target, 0o755)
		srcDir := filepath.Join(base, "c2", "dir")
		writeText(t, filepath.Join(srcDir, "a.txt"), "a")
		p := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{srcDir}, TargetDir: target})
		c := confirmOK(t, p)
		writeText(t, filepath.Join(srcDir, "new.txt"), "new")
		_, err := svc.Run(context.Background(), p, c, fileops.RunOptions{})
		if !errors.Is(err, fileops.ErrSourceChanged) {
			t.Fatalf("err = %v, want ErrSourceChanged", err)
		}
		mustNotExist(t, filepath.Join(target, "dir"))
		mustExist(t, filepath.Join(srcDir, "new.txt"))
		assertNoStaging(t, target)
	})

	t.Run("file rewritten during copy", func(t *testing.T) {
		target := filepath.Join(base, "t3")
		_ = os.MkdirAll(target, 0o755)
		src := filepath.Join(base, "c3", "big.bin")
		writeFile(t, src, bytesPattern(400000))
		p := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: target})
		c := confirmOK(t, p)
		rewritten := false
		res, err := svc.Run(context.Background(), p, c, fileops.RunOptions{Progress: func(pr fileops.Progress) {
			if pr.Phase == fileops.PhaseCopy && pr.BytesDone > 0 && !rewritten {
				rewritten = true
				_ = os.WriteFile(src, bytesPattern(500000), 0o644)
			}
		}})
		if !rewritten {
			t.Fatalf("progress never fired for copy")
		}
		if !errors.Is(err, fileops.ErrSourceChanged) {
			t.Fatalf("err = %v, want ErrSourceChanged (result=%+v)", err, res)
		}
		expectStatus(t, res, 0, fileops.StatusFailed)
		mustNotExist(t, filepath.Join(target, "big.bin"))
		if got := len(readFile(t, src)); got != 500000 {
			t.Fatalf("source size = %d, want rewritten 500000", got)
		}
		assertNoStaging(t, target)
	})

	t.Run("directory grew during copy", func(t *testing.T) {
		target := filepath.Join(base, "t4")
		_ = os.MkdirAll(target, 0o755)
		srcDir := filepath.Join(base, "c4", "dir")
		writeFile(t, filepath.Join(srcDir, "big.bin"), bytesPattern(400000))
		p := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{srcDir}, TargetDir: target})
		c := confirmOK(t, p)
		added := false
		res, err := svc.Run(context.Background(), p, c, fileops.RunOptions{Progress: func(pr fileops.Progress) {
			if pr.Phase == fileops.PhaseCopy && pr.BytesDone > 0 && !added {
				added = true
				_ = os.WriteFile(filepath.Join(srcDir, "late.txt"), []byte("late"), 0o644)
			}
		}})
		if !added {
			t.Fatalf("progress never fired for directory copy")
		}
		if !errors.Is(err, fileops.ErrSourceChanged) {
			t.Fatalf("err = %v, want ErrSourceChanged (result=%+v)", err, res)
		}
		expectStatus(t, res, 0, fileops.StatusFailed)
		mustNotExist(t, filepath.Join(target, "dir"))
		mustExist(t, filepath.Join(srcDir, "late.txt"))
		assertNoStaging(t, target)
	})

	t.Run("source vanished before run", func(t *testing.T) {
		target := filepath.Join(base, "t5")
		_ = os.MkdirAll(target, 0o755)
		src := filepath.Join(base, "c5", "gone.txt")
		writeText(t, src, "x")
		p := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: target})
		c := confirmOK(t, p)
		if err := os.Remove(src); err != nil {
			t.Fatal(err)
		}
		_, err := svc.Run(context.Background(), p, c, fileops.RunOptions{})
		if !errors.Is(err, fileops.ErrSourceChanged) {
			t.Fatalf("err = %v, want ErrSourceChanged", err)
		}
		mustNotExist(t, filepath.Join(target, "gone.txt"))
		assertNoStaging(t, target)
	})
}

func TestMoveAndRename(t *testing.T) {
	base := t.TempDir()
	svc := newService(nil)

	t.Run("move file", func(t *testing.T) {
		srcDir := filepath.Join(base, "m1", "src")
		target := filepath.Join(base, "m1", "target")
		_ = os.MkdirAll(srcDir, 0o755)
		_ = os.MkdirAll(target, 0o755)
		src := filepath.Join(srcDir, "f.txt")
		writeText(t, src, "move-me")
		p := planOK(t, svc, fileops.Request{Op: fileops.OpMove, Sources: []string{src}, TargetDir: target})
		res := runOK(t, svc, p, confirmOK(t, p), fileops.RunOptions{})
		expectStatus(t, res, 0, fileops.StatusDone)
		mustFile(t, filepath.Join(target, "f.txt"), "move-me")
		mustNotExist(t, src)
		mustDir(t, srcDir)
		if res.Items[0].Published.Files != 1 || res.Items[0].Removed.Files != 1 || len(res.Items[0].Leftovers) != 0 {
			t.Fatalf("move item = %+v", res.Items[0])
		}
		assertNoStaging(t, target)
		assertNoStaging(t, srcDir)
	})

	t.Run("move tree", func(t *testing.T) {
		srcDir := filepath.Join(base, "m2", "src")
		target := filepath.Join(base, "m2", "target")
		_ = os.MkdirAll(srcDir, 0o755)
		_ = os.MkdirAll(target, 0o755)
		tree := filepath.Join(srcDir, "tree")
		writeText(t, filepath.Join(tree, "a.txt"), "a")
		writeText(t, filepath.Join(tree, "sub", "b.bin"), string(bytesPattern(70000)))
		_ = os.MkdirAll(filepath.Join(tree, "empty"), 0o755)
		if runtime.GOOS != "windows" {
			mustSymlink(t, "a.txt", filepath.Join(tree, "link"))
		}
		want := treeState(t, tree)
		wantF, wantD, wantL := countTree(want)
		p := planOK(t, svc, fileops.Request{Op: fileops.OpMove, Sources: []string{tree}, TargetDir: target})
		res := runOK(t, svc, p, confirmOK(t, p), fileops.RunOptions{})
		expectStatus(t, res, 0, fileops.StatusDone)
		sameTree(t, treeState(t, filepath.Join(target, "tree")), want, "moved tree")
		mustNotExist(t, tree)
		gotR := res.Items[0].Removed
		if gotR.Files != wantF || gotR.Links != wantL || gotR.Dirs != wantD+1 { // +1 for the tree root
			t.Fatalf("move tree removed = %+v, want files=%d links=%d dirs=%d", gotR, wantF, wantL, wantD+1)
		}
		if res.Items[0].Published.Files != wantF || res.Items[0].Published.Links != wantL || res.Items[0].Published.Dirs != wantD+1 {
			t.Fatalf("move tree published = %+v", res.Items[0].Published)
		}
		if len(res.Items[0].Leftovers) != 0 {
			t.Fatalf("move tree leftovers = %v", res.Items[0].Leftovers)
		}
		assertNoStaging(t, target)
		assertNoStaging(t, srcDir)
	})

	t.Run("move conflict ask skip replace", func(t *testing.T) {
		root := filepath.Join(base, "m3")
		srcDir := filepath.Join(root, "src")
		_ = os.MkdirAll(srcDir, 0o755)
		src := filepath.Join(srcDir, "f.txt")
		writeText(t, src, "new-content")

		targetAsk := filepath.Join(root, "target-ask")
		_ = os.MkdirAll(targetAsk, 0o755)
		writeText(t, filepath.Join(targetAsk, "f.txt"), "old")
		pAsk := planOK(t, svc, fileops.Request{Op: fileops.OpMove, Sources: []string{src}, TargetDir: targetAsk})
		conf := pAsk.Conflicts()
		if len(conf) != 1 || !conf[0].Replaceable || conf[0].Kind != safefs.OutputFile || conf[0].Source != src {
			t.Fatalf("move ask conflicts = %+v", conf)
		}
		if _, err := pAsk.Confirm(); !errors.Is(err, fileops.ErrConflict) {
			t.Fatalf("move ask Confirm err = %v", err)
		}
		mustExist(t, src)
		mustFile(t, filepath.Join(targetAsk, "f.txt"), "old")

		targetSkip := filepath.Join(root, "target-skip")
		_ = os.MkdirAll(targetSkip, 0o755)
		writeText(t, filepath.Join(targetSkip, "f.txt"), "old-skip")
		pSkip := planOK(t, svc, fileops.Request{Op: fileops.OpMove, Sources: []string{src}, TargetDir: targetSkip, Conflict: fileops.ConflictSkip})
		res := runOK(t, svc, pSkip, confirmOK(t, pSkip), fileops.RunOptions{})
		expectStatus(t, res, 0, fileops.StatusSkipped)
		mustExist(t, src)
		mustFile(t, filepath.Join(targetSkip, "f.txt"), "old-skip")
		if res.Items[0].Removed != (fileops.Removed{}) {
			t.Fatalf("skipped move removed = %+v", res.Items[0].Removed)
		}
		assertNoStaging(t, targetSkip)

		targetRep := filepath.Join(root, "target-replace")
		_ = os.MkdirAll(targetRep, 0o755)
		writeText(t, filepath.Join(targetRep, "f.txt"), "old-replace")
		pRep := planOK(t, svc, fileops.Request{Op: fileops.OpMove, Sources: []string{src}, TargetDir: targetRep, Conflict: fileops.ConflictReplace})
		c := confirmOK(t, pRep, pRep.RequiredReplacements()...)
		res = runOK(t, svc, pRep, c, fileops.RunOptions{})
		expectStatus(t, res, 0, fileops.StatusDone)
		mustFile(t, filepath.Join(targetRep, "f.txt"), "new-content")
		mustNotExist(t, src)
		if res.Items[0].Removed.Files != 1 || res.Items[0].Published.Files != 1 {
			t.Fatalf("replace move item = %+v", res.Items[0])
		}
		assertNoStaging(t, targetRep)
	})

	t.Run("move directory conflict is never replaced or merged", func(t *testing.T) {
		root := filepath.Join(base, "m4")
		srcParent := filepath.Join(root, "src")
		_ = os.MkdirAll(srcParent, 0o755)
		src := filepath.Join(srcParent, "tree")
		writeText(t, filepath.Join(src, "new.txt"), "new")
		target := filepath.Join(root, "target")
		_ = os.MkdirAll(target, 0o755)
		writeText(t, filepath.Join(target, "tree", "existing.txt"), "existing")
		for _, policy := range []fileops.ConflictPolicy{fileops.ConflictAsk, fileops.ConflictReplace} {
			p := planOK(t, svc, fileops.Request{Op: fileops.OpMove, Sources: []string{src}, TargetDir: target, Conflict: policy})
			conf := p.Conflicts()
			if len(conf) != 1 || conf[0].Replaceable || conf[0].Kind != safefs.OutputDir {
				t.Fatalf("policy %s conflicts = %+v", policy, conf)
			}
			if _, err := p.Confirm(); !errors.Is(err, fileops.ErrConflict) {
				t.Fatalf("policy %s Confirm err = %v, want ErrConflict", policy, err)
			}
		}
		pSkip := planOK(t, svc, fileops.Request{Op: fileops.OpMove, Sources: []string{src}, TargetDir: target, Conflict: fileops.ConflictSkip})
		res := runOK(t, svc, pSkip, confirmOK(t, pSkip), fileops.RunOptions{})
		expectStatus(t, res, 0, fileops.StatusSkipped)
		mustFile(t, filepath.Join(target, "tree", "existing.txt"), "existing")
		mustNotExist(t, filepath.Join(target, "tree", "new.txt"))
		mustExist(t, filepath.Join(src, "new.txt"))
		assertNoStaging(t, target)
	})

	t.Run("rename file and directory", func(t *testing.T) {
		root := filepath.Join(base, "r1")
		_ = os.MkdirAll(root, 0o755)
		oldFile := filepath.Join(root, "old.txt")
		writeText(t, oldFile, "rename-me")
		p := planOK(t, svc, fileops.Request{Op: fileops.OpRename, Sources: []string{oldFile}, Name: "新名字.txt"})
		if got := p.Items(); len(got) != 1 || got[0].Target != filepath.Join(root, "新名字.txt") || got[0].Source != oldFile {
			t.Fatalf("rename plan items = %+v", got)
		}
		res := runOK(t, svc, p, confirmOK(t, p), fileops.RunOptions{})
		expectStatus(t, res, 0, fileops.StatusDone)
		mustFile(t, filepath.Join(root, "新名字.txt"), "rename-me")
		mustNotExist(t, oldFile)
		if res.Items[0].Removed.Files != 1 || res.Items[0].Published.Files != 1 {
			t.Fatalf("rename file item = %+v", res.Items[0])
		}
		assertNoStaging(t, root)

		oldDir := filepath.Join(root, "olddir")
		writeText(t, filepath.Join(oldDir, "sub", "x.txt"), "x")
		if runtime.GOOS != "windows" {
			mustSymlink(t, "sub/x.txt", filepath.Join(oldDir, "link"))
		}
		want := treeState(t, oldDir)
		p = planOK(t, svc, fileops.Request{Op: fileops.OpRename, Sources: []string{oldDir}, Name: "newdir"})
		res = runOK(t, svc, p, confirmOK(t, p), fileops.RunOptions{})
		expectStatus(t, res, 0, fileops.StatusDone)
		sameTree(t, treeState(t, filepath.Join(root, "newdir")), want, "renamed dir")
		mustNotExist(t, oldDir)
		assertNoStaging(t, root)
	})

	t.Run("rename conflicts follow policy", func(t *testing.T) {
		root := filepath.Join(base, "r2")
		_ = os.MkdirAll(root, 0o755)
		src := filepath.Join(root, "src.txt")
		dst := filepath.Join(root, "dst.txt")
		writeText(t, src, "source")
		writeText(t, dst, "dest")
		pAsk := planOK(t, svc, fileops.Request{Op: fileops.OpRename, Sources: []string{src}, Name: "dst.txt"})
		if _, err := pAsk.Confirm(); !errors.Is(err, fileops.ErrConflict) {
			t.Fatalf("rename ask Confirm err = %v", err)
		}
		mustFile(t, dst, "dest")
		mustFile(t, src, "source")
		pSkip := planOK(t, svc, fileops.Request{Op: fileops.OpRename, Sources: []string{src}, Name: "dst.txt", Conflict: fileops.ConflictSkip})
		res := runOK(t, svc, pSkip, confirmOK(t, pSkip), fileops.RunOptions{})
		expectStatus(t, res, 0, fileops.StatusSkipped)
		mustFile(t, dst, "dest")
		mustFile(t, src, "source")
		pRep := planOK(t, svc, fileops.Request{Op: fileops.OpRename, Sources: []string{src}, Name: "dst.txt", Conflict: fileops.ConflictReplace})
		res = runOK(t, svc, pRep, confirmOK(t, pRep, pRep.RequiredReplacements()...), fileops.RunOptions{})
		expectStatus(t, res, 0, fileops.StatusDone)
		mustFile(t, dst, "source")
		mustNotExist(t, src)
		assertNoStaging(t, root)
	})

	t.Run("rename validation", func(t *testing.T) {
		root := filepath.Join(base, "r3")
		_ = os.MkdirAll(root, 0o755)
		src := filepath.Join(root, "same.txt")
		writeText(t, src, "x")
		if err := planErr(t, svc, fileops.Request{Op: fileops.OpRename, Sources: []string{src}, Name: "same.txt"}); !errors.Is(err, fileops.ErrSamePath) {
			t.Fatalf("same-name rename err = %v, want ErrSamePath", err)
		}
		for _, name := range []string{"bad/name", ".", "..", "CON"} {
			if err := planErr(t, svc, fileops.Request{Op: fileops.OpRename, Sources: []string{src}, Name: name}); !errors.Is(err, fileops.ErrInvalidRequest) {
				t.Errorf("rename name %q err = %v, want ErrInvalidRequest", name, err)
			}
		}
		mustFile(t, src, "x")
	})

	t.Run("move source changed after publish is preserved", func(t *testing.T) {
		root := filepath.Join(base, "m5")
		srcDir := filepath.Join(root, "src")
		target := filepath.Join(root, "target")
		_ = os.MkdirAll(srcDir, 0o755)
		_ = os.MkdirAll(target, 0o755)
		src := filepath.Join(srcDir, "f.txt")
		writeText(t, src, "snapshot-content")
		p := planOK(t, svc, fileops.Request{Op: fileops.OpMove, Sources: []string{src}, TargetDir: target})
		c := confirmOK(t, p)
		modified := false
		res, err := svc.Run(context.Background(), p, c, fileops.RunOptions{Progress: func(pr fileops.Progress) {
			if pr.Phase == fileops.PhasePublish && !modified {
				modified = true
				_ = os.WriteFile(src, []byte("changed-after-publish"), 0o644)
			}
		}})
		if !modified {
			t.Fatalf("publish progress never fired")
		}
		if !errors.Is(err, fileops.ErrSourceChanged) {
			t.Fatalf("err = %v, want ErrSourceChanged (result=%+v)", err, res)
		}
		expectStatus(t, res, 0, fileops.StatusPartial)
		mustFile(t, filepath.Join(target, "f.txt"), "snapshot-content")
		mustFile(t, src, "changed-after-publish")
		if res.Items[0].Removed != (fileops.Removed{}) {
			t.Fatalf("modified source was removed: %+v", res.Items[0].Removed)
		}
		if len(res.Items[0].Leftovers) != 1 || res.Items[0].Leftovers[0] != src {
			t.Fatalf("leftovers = %v, want [%s]", res.Items[0].Leftovers, src)
		}
		assertNoStaging(t, target)
	})

	t.Run("directory new entry after publish is preserved", func(t *testing.T) {
		root := filepath.Join(base, "m6")
		srcParent := filepath.Join(root, "src")
		target := filepath.Join(root, "target")
		_ = os.MkdirAll(srcParent, 0o755)
		_ = os.MkdirAll(target, 0o755)
		srcDir := filepath.Join(srcParent, "tree")
		writeText(t, filepath.Join(srcDir, "a.txt"), "a")
		writeText(t, filepath.Join(srcDir, "sub", "b.txt"), "b")
		p := planOK(t, svc, fileops.Request{Op: fileops.OpMove, Sources: []string{srcDir}, TargetDir: target})
		c := confirmOK(t, p)
		newFile := filepath.Join(srcDir, "late.txt")
		added := false
		res, err := svc.Run(context.Background(), p, c, fileops.RunOptions{Progress: func(pr fileops.Progress) {
			if pr.Phase == fileops.PhasePublish && !added {
				added = true
				_ = os.WriteFile(newFile, []byte("late"), 0o644)
			}
		}})
		if !added {
			t.Fatalf("publish progress never fired")
		}
		if !errors.Is(err, fileops.ErrSourceChanged) {
			t.Fatalf("err = %v, want ErrSourceChanged (result=%+v)", err, res)
		}
		expectStatus(t, res, 0, fileops.StatusPartial)
		want := map[string]treeNode{
			"tree":           {Kind: "dir"},
			"tree/a.txt":     {Kind: "file", Data: sha256Hex("a")},
			"tree/sub":       {Kind: "dir"},
			"tree/sub/b.txt": {Kind: "file", Data: sha256Hex("b")},
		}
		sameTree(t, treeState(t, target), want, "target after partial move")
		// New source entry must remain; snapshot entries may have been removed.
		mustFile(t, newFile, "late")
		mustDir(t, srcDir)
		if len(res.Items[0].Leftovers) == 0 {
			t.Fatalf("expected leftovers for non-empty source directory")
		}
		// The new entry must never be removed or published.
		mustNotExist(t, filepath.Join(target, "tree", "late.txt"))
		assertNoStaging(t, target)
	})

	t.Run("cancel during source cleanup reports published target and leftovers", func(t *testing.T) {
		root := filepath.Join(base, "m7")
		srcParent := filepath.Join(root, "src")
		target := filepath.Join(root, "target")
		_ = os.MkdirAll(srcParent, 0o755)
		_ = os.MkdirAll(target, 0o755)
		srcDir := filepath.Join(srcParent, "tree")
		for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
			writeText(t, filepath.Join(srcDir, name), name)
		}
		want := treeState(t, srcDir)
		p := planOK(t, svc, fileops.Request{Op: fileops.OpMove, Sources: []string{srcDir}, TargetDir: target})
		c := confirmOK(t, p)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		res, err := svc.Run(ctx, p, c, fileops.RunOptions{Progress: func(pr fileops.Progress) {
			if pr.Phase == fileops.PhaseRemoveSource && pr.EntriesDone >= 1 {
				cancel()
			}
		}})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled move cleanup err = %v, want context.Canceled (result=%+v)", err, res)
		}
		if !res.Canceled {
			t.Fatal("Result.Canceled = false")
		}
		expectStatus(t, res, 0, fileops.StatusCanceled)
		item := res.Items[0]
		// The complete tree was published before cleanup started.
		sameTree(t, treeState(t, filepath.Join(target, "tree")), want, "published target after canceled cleanup")
		if item.Published.Files != 3 || item.Published.Dirs != 1 {
			t.Fatalf("published = %+v, want 3 files + 1 dir", item.Published)
		}
		if item.Removed.Files != 1 {
			t.Fatalf("removed = %+v, want exactly 1 source file before cancel", item.Removed)
		}
		if len(item.Leftovers) == 0 {
			t.Fatal("expected leftovers for source entries not cleaned after cancel")
		}
		for _, path := range item.Leftovers {
			mustExist(t, path)
		}
		// The source tree still has two files and its root directory.
		state := treeState(t, srcDir)
		if len(state) != 2 {
			t.Fatalf("remaining source tree = %v, want 2 files", state)
		}
		assertNoStaging(t, target)
	})
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestSelfDescendOverlapAndInvalidPaths(t *testing.T) {
	base := t.TempDir()
	svc := newService(nil)
	srcDir := filepath.Join(base, "src")
	writeText(t, filepath.Join(srcDir, "a.txt"), "a")
	sub := filepath.Join(srcDir, "sub")
	_ = os.MkdirAll(sub, 0o755)
	before := treeState(t, srcDir)

	for _, tc := range []struct {
		name string
		req  fileops.Request
		want error
	}{
		{"copy into subdir", fileops.Request{Op: fileops.OpCopy, Sources: []string{srcDir}, TargetDir: sub}, fileops.ErrSelfDescend},
		{"copy into self", fileops.Request{Op: fileops.OpCopy, Sources: []string{srcDir}, TargetDir: srcDir}, fileops.ErrSelfDescend},
		{"move into subdir", fileops.Request{Op: fileops.OpMove, Sources: []string{srcDir}, TargetDir: sub}, fileops.ErrSelfDescend},
		{"copy onto self path", fileops.Request{Op: fileops.OpCopy, Sources: []string{srcDir}, TargetDir: base}, fileops.ErrSamePath},
		{"move onto self path", fileops.Request{Op: fileops.OpMove, Sources: []string{srcDir}, TargetDir: base}, fileops.ErrSamePath},
		{"copy file onto itself", fileops.Request{Op: fileops.OpCopy, Sources: []string{filepath.Join(srcDir, "a.txt")}, TargetDir: srcDir}, fileops.ErrSamePath},
		{"move file onto itself", fileops.Request{Op: fileops.OpMove, Sources: []string{filepath.Join(srcDir, "a.txt")}, TargetDir: srcDir}, fileops.ErrSamePath},
		{"overlap parent and child", fileops.Request{Op: fileops.OpCopy, Sources: []string{srcDir, sub}, TargetDir: t.TempDir()}, fileops.ErrOverlap},
		{"overlap duplicate", fileops.Request{Op: fileops.OpCopy, Sources: []string{srcDir, srcDir}, TargetDir: t.TempDir()}, fileops.ErrOverlap},
		{"delete overlap", fileops.Request{Op: fileops.OpDeletePermanent, Sources: []string{srcDir, filepath.Join(srcDir, "a.txt")}}, fileops.ErrOverlap},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := planErr(t, svc, tc.req)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
	sameTree(t, treeState(t, srcDir), before, "source after rejected plans")
	assertNoStaging(t, srcDir)

	if runtime.GOOS != "windows" {
		bad := filepath.Join(base, "bad:name")
		writeText(t, bad, "x")
		target := t.TempDir()
		err := planErr(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{bad}, TargetDir: target})
		if !errors.Is(err, fileops.ErrInvalidRequest) {
			t.Fatalf("non-portable source name err = %v, want ErrInvalidRequest", err)
		}
		mustNotExist(t, filepath.Join(target, "bad:name"))
		assertNoStaging(t, target)
	}

	target := t.TempDir()
	badRequests := []fileops.Request{
		{},
		{Op: fileops.OpCopy, TargetDir: target},
		{Op: fileops.OpCopy, Sources: []string{"relative.txt"}, TargetDir: target},
		{Op: fileops.OpCopy, Sources: []string{""}, TargetDir: target},
		{Op: fileops.OpCopy, Sources: []string{filepath.Join(srcDir, "a.txt")}, TargetDir: target, Name: "named"},
		{Op: fileops.OpCopy, Sources: []string{filepath.Join(srcDir, "a.txt")}},
		{Op: fileops.OpCopy, Sources: []string{filepath.Join(srcDir, "a.txt")}, TargetDir: "relative"},
		{Op: fileops.OpRename, Sources: []string{filepath.Join(srcDir, "a.txt"), filepath.Join(srcDir, "a.txt")}, Name: "x"},
		{Op: fileops.OpRename, Sources: []string{filepath.Join(srcDir, "a.txt")}, TargetDir: target, Name: "x"},
		{Op: fileops.OpTrash, Sources: []string{filepath.Join(srcDir, "a.txt")}, Conflict: fileops.ConflictSkip},
		{Op: fileops.OpDeletePermanent, Sources: []string{filepath.Join(srcDir, "a.txt")}, Name: "x"},
		{Op: fileops.OpCreateDir, Sources: []string{srcDir}, TargetDir: target, Name: "x"},
		{Op: fileops.OpCreateDir, TargetDir: "relative", Name: "x"},
		{Op: fileops.Op(99), TargetDir: target, Name: "x"},
		{Op: fileops.OpCreateDir, TargetDir: target, Name: "x", Conflict: fileops.ConflictPolicy(9)},
	}
	for i, req := range badRequests {
		err := planErr(t, svc, req)
		if !errors.Is(err, fileops.ErrInvalidRequest) {
			t.Errorf("bad request %d (%+v): err = %v, want ErrInvalidRequest", i, req, err)
		}
	}

	// Nonexistent source is an invalid request wrapping fs.ErrNotExist.
	absent := filepath.Join(base, "does-not-exist")
	err := planErr(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{absent}, TargetDir: target})
	if !errors.Is(err, fileops.ErrInvalidRequest) || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("absent source err = %v, want ErrInvalidRequest + fs.ErrNotExist", err)
	}

	// Target directory missing or a file is rejected without writing.
	missing := filepath.Join(base, "missing-target")
	if err := planErr(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{filepath.Join(srcDir, "a.txt")}, TargetDir: missing}); err == nil {
		t.Fatal("missing target dir accepted")
	}
	notDir := filepath.Join(base, "not-dir")
	writeText(t, notDir, "x")
	if err := planErr(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{filepath.Join(srcDir, "a.txt")}, TargetDir: notDir}); err == nil {
		t.Fatal("file target dir accepted")
	}

	// Canceled context fails Plan without touching anything.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.Plan(ctx, fileops.Request{Op: fileops.OpCreateDir, TargetDir: target, Name: "x"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Plan err = %v, want context.Canceled", err)
	}
	mustNotExist(t, filepath.Join(target, "x"))
}

func TestTrashWithoutAdapterIsUnsupported(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "keep.txt")
	writeText(t, src, "keep")
	svc := newService(nil)
	err := planErr(t, svc, fileops.Request{Op: fileops.OpTrash, Sources: []string{src}})
	if !errors.Is(err, fileops.ErrUnsupported) {
		t.Fatalf("trash without adapter err = %v, want ErrUnsupported", err)
	}
	mustFile(t, src, "keep")
	if entries, _ := os.ReadDir(base); len(entries) != 1 {
		t.Fatalf("trash without adapter changed source dir: %v", entries)
	}

	// A Service whose adapter is removed after planning cannot run trash.
	trash := newFakeTrash(t)
	trashSvc := newService(trash)
	p := planOK(t, trashSvc, fileops.Request{Op: fileops.OpTrash, Sources: []string{src}})
	c := confirmOK(t, p)
	res, err := newService(nil).Run(context.Background(), p, c, fileops.RunOptions{})
	if !errors.Is(err, fileops.ErrUnsupported) {
		t.Fatalf("trash run without adapter err = %v, want ErrUnsupported", err)
	}
	if len(res.Items) != 0 {
		t.Fatalf("trash without adapter returned items: %+v", res.Items)
	}
	mustFile(t, src, "keep")
	if calls := trash.callList(); len(calls) != 0 {
		t.Fatalf("trash adapter called without plan: %v", calls)
	}
}

func TestTypedNilTrashFuncIsUnsupported(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "keep.txt")
	writeText(t, src, "keep")
	var nilFn fileops.TrashFunc
	svc := fileops.New(fileops.Config{Trash: nilFn})
	err := planErr(t, svc, fileops.Request{Op: fileops.OpTrash, Sources: []string{src}})
	if !errors.Is(err, fileops.ErrUnsupported) {
		t.Fatalf("typed nil trash adapter err = %v, want ErrUnsupported", err)
	}
	mustFile(t, src, "keep")
}

func TestTargetRootIdentityStale(t *testing.T) {
	base := t.TempDir()
	svc := newService(nil)

	t.Run("target directory replaced", func(t *testing.T) {
		root := filepath.Join(base, "t1")
		target := filepath.Join(root, "target")
		_ = os.MkdirAll(target, 0o755)
		src := filepath.Join(root, "src.txt")
		writeText(t, src, "x")
		for _, req := range []fileops.Request{
			{Op: fileops.OpCreateDir, TargetDir: target, Name: "newdir"},
			{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: target},
		} {
			p := planOK(t, svc, req)
			c := confirmOK(t, p)
			old := filepath.Join(root, "old-target-"+req.Op.String())
			if err := os.Rename(target, old); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(target, 0o755); err != nil {
				t.Fatal(err)
			}
			res, err := svc.Run(context.Background(), p, c, fileops.RunOptions{})
			if !errors.Is(err, fileops.ErrPlanStale) {
				t.Fatalf("%s err = %v, want ErrPlanStale", req.Op, err)
			}
			if len(res.Items) != 0 {
				t.Fatalf("%s returned items: %+v", req.Op, res.Items)
			}
			if entries, _ := os.ReadDir(target); len(entries) != 0 {
				t.Fatalf("%s wrote new target dir: %v", req.Op, entries)
			}
			if entries, _ := os.ReadDir(old); len(entries) != 0 {
				t.Fatalf("%s wrote old target dir: %v", req.Op, entries)
			}
			// Restore for the next case.
			_ = os.RemoveAll(target)
			if err := os.Rename(old, target); err != nil {
				t.Fatal(err)
			}
		}
		assertNoStaging(t, target)
	})

	t.Run("source parent replaced", func(t *testing.T) {
		root := filepath.Join(base, "t2")
		work := filepath.Join(root, "work")
		_ = os.MkdirAll(work, 0o755)
		src := filepath.Join(work, "victim.txt")
		writeText(t, src, "original")
		p := planOK(t, svc, fileops.Request{Op: fileops.OpDeletePermanent, Sources: []string{src}})
		c := confirmOK(t, p)
		old := filepath.Join(root, "old-work")
		if err := os.Rename(work, old); err != nil {
			t.Fatal(err)
		}
		_ = os.MkdirAll(work, 0o755)
		writeText(t, filepath.Join(work, "victim.txt"), "new-parent-content")
		_, err := svc.Run(context.Background(), p, c, fileops.RunOptions{})
		if !errors.Is(err, fileops.ErrPlanStale) {
			t.Fatalf("delete with replaced parent err = %v, want ErrPlanStale", err)
		}
		mustFile(t, filepath.Join(work, "victim.txt"), "new-parent-content")
		mustFile(t, filepath.Join(old, "victim.txt"), "original")
		assertNoStaging(t, work)
	})
}

func TestConcurrentIndependentRuns(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	_ = os.MkdirAll(target, 0o755)
	svc := newService(nil)

	const n = 8
	sources := make([]string, n)
	for i := 0; i < n; i++ {
		sources[i] = filepath.Join(base, "src", fmt.Sprintf("file-%02d.txt", i))
		writeText(t, sources[i], fmt.Sprintf("content-%02d", i))
	}
	var wg sync.WaitGroup
	errCh := make(chan error, n*2)
	for i := 0; i < n; i++ {
		i := i
		wg.Add(2)
		go func() {
			defer wg.Done()
			p, err := svc.Plan(context.Background(), fileops.Request{Op: fileops.OpCopy, Sources: []string{sources[i]}, TargetDir: target})
			if err != nil {
				errCh <- err
				return
			}
			c, err := p.Confirm()
			if err != nil {
				errCh <- err
				return
			}
			if _, err := svc.Run(context.Background(), p, c, fileops.RunOptions{}); err != nil {
				errCh <- err
			}
		}()
		go func() {
			defer wg.Done()
			p, err := svc.Plan(context.Background(), fileops.Request{Op: fileops.OpCreateDir, TargetDir: target, Name: fmt.Sprintf("dir-%02d", i)})
			if err != nil {
				errCh <- err
				return
			}
			c, err := p.Confirm()
			if err != nil {
				errCh <- err
				return
			}
			if _, err := svc.Run(context.Background(), p, c, fileops.RunOptions{}); err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent run: %v", err)
	}
	for i := 0; i < n; i++ {
		mustFile(t, filepath.Join(target, fmt.Sprintf("file-%02d.txt", i)), fmt.Sprintf("content-%02d", i))
		mustDir(t, filepath.Join(target, fmt.Sprintf("dir-%02d", i)))
	}
	assertNoStaging(t, target)
}
