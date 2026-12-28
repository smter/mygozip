package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"mygozip/internal/command"
	"mygozip/internal/platform"
	"mygozip/internal/task"
)

// filePlatform is the synthetic OS adapter for file-management tests. Its
// Trash moves entries into a private bucket inside t.TempDir (never the real OS
// trash) and can be gated for deterministic cancel/lock tests. It counts share
// calls separately so file trash and share stay distinct bridges.
type filePlatform struct {
	mu         sync.Mutex
	bucket     string
	trashCalls []string
	trashErr   error
	lie        bool
	shareCalls int
	revealHits []string
	openHits   []string
	blockPath  string
	moveFirst  bool
	started    chan string
	release    chan struct{}
}

func (p *filePlatform) Trash(path string) error {
	p.mu.Lock()
	p.trashCalls = append(p.trashCalls, path)
	n := len(p.trashCalls)
	err := p.trashErr
	lie := p.lie
	block := p.blockPath == path
	moveFirst := p.moveFirst
	p.mu.Unlock()
	if err != nil {
		return err
	}
	if lie {
		return nil
	}
	move := func() error {
		if err := os.MkdirAll(p.bucket, 0o755); err != nil {
			return err
		}
		return os.Rename(path, filepath.Join(p.bucket, fmt.Sprintf("%03d-%s", n, filepath.Base(path))))
	}
	if block && !moveFirst {
		p.started <- path
		<-p.release
	}
	if err := move(); err != nil {
		return err
	}
	if block && moveFirst {
		p.started <- path
		<-p.release
	}
	return nil
}

func (p *filePlatform) Share(files []platform.ShareFile, title string) error {
	p.mu.Lock()
	p.shareCalls++
	p.mu.Unlock()
	return nil
}

func (p *filePlatform) Reveal(path string) error {
	p.mu.Lock()
	p.revealHits = append(p.revealHits, path)
	p.mu.Unlock()
	return nil
}

func (p *filePlatform) OpenExternal(path string) error {
	p.mu.Lock()
	p.openHits = append(p.openHits, path)
	p.mu.Unlock()
	return nil
}

func (p *filePlatform) trashList() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.trashCalls...)
}

func appMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
}

func appWrite(t *testing.T, path, content string) {
	t.Helper()
	appMkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func appRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func appAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s absent, Lstat err = %v", path, err)
	}
}

func newFileApp(t *testing.T, plat Platform) *Service {
	t.Helper()
	return newService(t, &fakeEngine{caps: readableZipCaps(t)}, plat, nil)
}

// runAppFile plans, explicitly confirms and submits one file operation, then
// returns the terminal view and the plan for assertions.
func runAppFile(t *testing.T, svc *Service, batch string, cmd command.ID, req FileRequest, repl ...FileReplacement) (TaskView, *FilePlan) {
	t.Helper()
	p, err := svc.PlanFile(context.Background(), req)
	if err != nil {
		t.Fatalf("PlanFile(%+v): %v", req, err)
	}
	c, err := svc.ConfirmFile(p, repl...)
	if err != nil {
		t.Fatalf("ConfirmFile(%+v): %v", req, err)
	}
	views, err := svc.SubmitFileBatch([]FileIntent{{BatchID: task.BatchID(batch), CommandID: cmd, Plan: p, Confirmation: c}})
	if err != nil {
		t.Fatalf("SubmitFileBatch(%s): %v", cmd, err)
	}
	if len(views) != 1 {
		t.Fatalf("SubmitFileBatch returned %d views, want 1", len(views))
	}
	return awaitAppTerminal(t, svc, views[0].ID), p
}

func TestAppFilePlanConfirmSubmitRealFS(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	appMkdir(t, target)
	plat := &filePlatform{bucket: filepath.Join(base, "bucket")}
	svc := newFileApp(t, plat)
	srcFile := filepath.Join(base, "src", "hello.txt")
	appWrite(t, srcFile, "hello world")
	srcMove := filepath.Join(base, "src", "move.txt")
	appWrite(t, srcMove, "move me")
	srcTree := filepath.Join(base, "src", "tree")
	appWrite(t, filepath.Join(srcTree, "a.txt"), "A")
	appWrite(t, filepath.Join(srcTree, "sub", "b.txt"), "B")
	appWrite(t, filepath.Join(base, "ren", "old.txt"), "REN")
	appWrite(t, filepath.Join(base, "del", "gone.txt"), "DELETE")

	type tc struct {
		name      string
		batch     string
		cmd       command.ID
		req       FileRequest
		op        FileOp
		artifacts []string
		check     func(t *testing.T, view TaskView)
	}
	cases := []tc{
		{
			name: "create folder", batch: "app-create-dir", cmd: command.IDFileCreateFolder,
			req: FileRequest{Op: OpCreateDir, TargetDir: target, Name: "newdir"}, op: OpCreateDir,
			artifacts: []string{filepath.Join(target, "newdir")},
			check: func(t *testing.T, view TaskView) {
				if info, err := os.Stat(filepath.Join(target, "newdir")); err != nil || !info.IsDir() {
					t.Fatalf("created folder stat = %+v err=%v", info, err)
				}
			},
		},
		{
			name: "create empty file", batch: "app-create-file", cmd: command.IDFileCreateFile,
			req: FileRequest{Op: OpCreateFile, TargetDir: target, Name: "empty.txt"}, op: OpCreateFile,
			artifacts: []string{filepath.Join(target, "empty.txt")},
			check: func(t *testing.T, view TaskView) {
				if got := appRead(t, filepath.Join(target, "empty.txt")); got != "" {
					t.Fatalf("empty file content = %q", got)
				}
			},
		},
		{
			name: "copy file", batch: "app-copy-file", cmd: command.IDFileCopyTo,
			req: FileRequest{Op: OpCopy, Sources: []string{srcFile}, TargetDir: target, Conflict: ConflictAsk}, op: OpCopy,
			artifacts: []string{filepath.Join(target, "hello.txt")},
			check: func(t *testing.T, view TaskView) {
				if got := appRead(t, filepath.Join(target, "hello.txt")); got != "hello world" {
					t.Fatalf("copied = %q", got)
				}
				if got := appRead(t, srcFile); got != "hello world" {
					t.Fatalf("copy changed source = %q", got)
				}
				if view.FileResult.Items[0].Published.Files != 1 || view.FileResult.Items[0].Removed.Files != 0 {
					t.Fatalf("copy counts = %+v / %+v", view.FileResult.Items[0].Published, view.FileResult.Items[0].Removed)
				}
			},
		},
		{
			name: "copy tree", batch: "app-copy-tree", cmd: command.IDFileCopyTo,
			req: FileRequest{Op: OpCopy, Sources: []string{srcTree}, TargetDir: target}, op: OpCopy,
			artifacts: []string{filepath.Join(target, "tree")},
			check: func(t *testing.T, view TaskView) {
				if got := appRead(t, filepath.Join(target, "tree", "sub", "b.txt")); got != "B" {
					t.Fatalf("copied tree = %q", got)
				}
				if view.FileResult.Items[0].Published.Files != 2 || view.FileResult.Items[0].Published.Dirs != 2 {
					t.Fatalf("copy tree published = %+v", view.FileResult.Items[0].Published)
				}
			},
		},
		{
			name: "move file", batch: "app-move", cmd: command.IDFileMoveTo,
			req: FileRequest{Op: OpMove, Sources: []string{srcMove}, TargetDir: target}, op: OpMove,
			artifacts: []string{filepath.Join(target, "move.txt")},
			check: func(t *testing.T, view TaskView) {
				appAbsent(t, srcMove)
				if got := appRead(t, filepath.Join(target, "move.txt")); got != "move me" {
					t.Fatalf("moved = %q", got)
				}
				if view.FileResult.Items[0].Removed.Files != 1 || view.FileResult.Items[0].Published.Files != 1 {
					t.Fatalf("move counts = %+v / %+v", view.FileResult.Items[0].Published, view.FileResult.Items[0].Removed)
				}
			},
		},
		{
			name: "rename", batch: "app-rename", cmd: command.IDFileRename,
			req: FileRequest{Op: OpRename, Sources: []string{filepath.Join(base, "ren", "old.txt")}, Name: "new.txt"}, op: OpRename,
			artifacts: []string{filepath.Join(base, "ren", "new.txt")},
			check: func(t *testing.T, view TaskView) {
				appAbsent(t, filepath.Join(base, "ren", "old.txt"))
				if got := appRead(t, filepath.Join(base, "ren", "new.txt")); got != "REN" {
					t.Fatalf("renamed = %q", got)
				}
			},
		},
		{
			name: "permanent delete", batch: "app-delete", cmd: command.IDFileDeletePermanent,
			req: FileRequest{Op: OpDeletePermanent, Sources: []string{filepath.Join(base, "del", "gone.txt")}}, op: OpDeletePermanent,
			artifacts: nil,
			check: func(t *testing.T, view TaskView) {
				appAbsent(t, filepath.Join(base, "del", "gone.txt"))
				if view.FileResult.Items[0].Removed.Files != 1 || len(view.FileResult.Artifacts) != 0 {
					t.Fatalf("permanent delete result = %+v", view.FileResult)
				}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			view, _ := runAppFile(t, svc, c.batch, c.cmd, c.req)
			if view.State != task.Completed {
				t.Fatalf("state = %s, want completed; fileResult=%+v", view.State, view.FileResult)
			}
			if view.Result != nil || view.Error != nil {
				t.Fatalf("file task populated archive fields: result=%v err=%v", view.Result, view.Error)
			}
			fr := view.FileResult
			if fr == nil || fr.Error != nil || fr.Canceled || fr.Op != c.op {
				t.Fatalf("file result = %+v", fr)
			}
			if fr.Counts.Done != 1 || fr.Counts.Failed != 0 || fr.Counts.Canceled != 0 || fr.Counts.Skipped != 0 {
				t.Fatalf("counts = %+v", fr.Counts)
			}
			if len(fr.Artifacts) != len(c.artifacts) {
				t.Fatalf("artifacts = %v, want %v", fr.Artifacts, c.artifacts)
			}
			for i := range c.artifacts {
				if fr.Artifacts[i] != c.artifacts[i] {
					t.Fatalf("artifacts = %v, want %v", fr.Artifacts, c.artifacts)
				}
				if !filepath.IsAbs(fr.Artifacts[i]) || filepath.Clean(fr.Artifacts[i]) != fr.Artifacts[i] {
					t.Fatalf("artifact %q is not a clean absolute path", fr.Artifacts[i])
				}
			}
			c.check(t, view)
		})
	}

	// Trash: planning/confirming never calls the adapter; running goes through
	// the app platform adapter once per source and reports no artifacts.
	trashA := filepath.Join(base, "trash", "a.txt")
	trashB := filepath.Join(base, "trash", "b.txt")
	appWrite(t, trashA, "TA")
	appWrite(t, trashB, "TB")
	p, err := svc.PlanFile(context.Background(), FileRequest{Op: OpTrash, Sources: []string{trashA, trashB}})
	if err != nil {
		t.Fatalf("PlanFile(trash): %v", err)
	}
	if len(plat.trashList()) != 0 {
		t.Fatalf("PlanFile called trash: %v", plat.trashList())
	}
	c, err := svc.ConfirmFile(p)
	if err != nil {
		t.Fatalf("ConfirmFile(trash): %v", err)
	}
	if len(plat.trashList()) != 0 {
		t.Fatalf("ConfirmFile called trash: %v", plat.trashList())
	}
	views, err := svc.SubmitFileBatch([]FileIntent{{BatchID: "app-trash", CommandID: command.IDFileDelete, Plan: p, Confirmation: c}})
	if err != nil {
		t.Fatalf("SubmitFileBatch(trash): %v", err)
	}
	tv := awaitAppTerminal(t, svc, views[0].ID)
	if tv.State != task.Completed || tv.FileResult == nil || tv.FileResult.Error != nil {
		t.Fatalf("trash view = %+v", tv)
	}
	if calls := plat.trashList(); len(calls) != 2 || calls[0] != trashA || calls[1] != trashB {
		t.Fatalf("trash calls = %v, want [%s %s]", calls, trashA, trashB)
	}
	if len(tv.FileResult.Artifacts) != 0 || tv.FileResult.Counts.Done != 2 {
		t.Fatalf("trash result = %+v", tv.FileResult)
	}
	appAbsent(t, trashA)
	appAbsent(t, trashB)
	if got := appRead(t, filepath.Join(plat.bucket, "001-a.txt")); got != "TA" {
		t.Fatalf("bucket a = %q", got)
	}
	if got := appRead(t, filepath.Join(plat.bucket, "002-b.txt")); got != "TB" {
		t.Fatalf("bucket b = %q", got)
	}
	if plat.shareCalls != 0 {
		t.Fatalf("file operations triggered share %d times", plat.shareCalls)
	}
}

func TestAppFileConflictPoliciesExplicitConfirmation(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	src := filepath.Join(base, "src")
	appMkdir(t, target)
	appWrite(t, filepath.Join(target, "a.txt"), "oldA")
	appWrite(t, filepath.Join(target, "b.txt"), "oldB")
	appWrite(t, filepath.Join(target, "c.txt"), "oldC")
	appWrite(t, filepath.Join(target, "e.txt"), "oldE")
	appWrite(t, filepath.Join(src, "a.txt"), "newA")
	appWrite(t, filepath.Join(src, "b.txt"), "newB")
	appWrite(t, filepath.Join(src, "c.txt"), "newC")
	appWrite(t, filepath.Join(src, "d.txt"), "newD")
	appWrite(t, filepath.Join(src, "e.txt"), "newE")
	plat := &filePlatform{bucket: filepath.Join(base, "bucket")}
	svc := newFileApp(t, plat)

	// Ask reports every conflict and refuses confirmation; nothing is written.
	pAsk, err := svc.PlanFile(context.Background(), FileRequest{Op: OpCopy, Sources: []string{filepath.Join(src, "a.txt")}, TargetDir: target})
	if err != nil {
		t.Fatalf("PlanFile(ask): %v", err)
	}
	conflicts := pAsk.Conflicts()
	if len(conflicts) != 1 || conflicts[0].Target != filepath.Join(target, "a.txt") || !conflicts[0].Replaceable {
		t.Fatalf("ask conflicts = %+v", conflicts)
	}
	_, err = svc.ConfirmFile(pAsk)
	var conflictErr *FileConflictError
	if !errors.As(err, &conflictErr) || !errors.Is(err, ErrFileConflict) {
		t.Fatalf("ask ConfirmFile err = %v, want *FileConflictError", err)
	}
	if got := FileErrorCodeOf(err); got != FileErrorConflict {
		t.Fatalf("FileErrorCodeOf(ask conflict) = %q, want %q", got, FileErrorConflict)
	}
	if got := appRead(t, filepath.Join(target, "a.txt")); got != "oldA" {
		t.Fatalf("ask changed target = %q", got)
	}
	if n := len(svc.Tasks()); n != 0 {
		t.Fatalf("ask confirmation created %d tasks", n)
	}

	// Replace requires one exact identity per conflict; missing, swapped,
	// extra and duplicate identities are rejected before anything is queued.
	pRep, err := svc.PlanFile(context.Background(), FileRequest{
		Op: OpCopy, Sources: []string{filepath.Join(src, "a.txt"), filepath.Join(src, "b.txt")},
		TargetDir: target, Conflict: ConflictReplace,
	})
	if err != nil {
		t.Fatalf("PlanFile(replace): %v", err)
	}
	repConflicts := pRep.Conflicts()
	if len(repConflicts) != 2 {
		t.Fatalf("replace conflicts = %+v", repConflicts)
	}
	if repConflicts[0].Identity == repConflicts[1].Identity {
		t.Fatalf("test fixture identities unexpectedly equal")
	}
	if _, err := svc.ConfirmFile(pRep); !errors.Is(err, ErrFileConfirmationRequired) {
		t.Fatalf("replace missing identity err = %v, want ErrFileConfirmationRequired", err)
	}
	repl := pRep.RequiredReplacements()
	if len(repl) != 2 || repl[0].Target != repConflicts[0].Target || repl[1].Target != repConflicts[1].Target {
		t.Fatalf("RequiredReplacements = %+v, conflicts = %+v", repl, repConflicts)
	}
	swapped := []FileReplacement{{Target: repl[0].Target, Identity: repl[1].Identity}, {Target: repl[1].Target, Identity: repl[0].Identity}}
	if _, err := svc.ConfirmFile(pRep, swapped...); !errors.Is(err, ErrFileConfirmationMismatch) {
		t.Fatalf("replace swapped identity err = %v, want ErrFileConfirmationMismatch", err)
	}
	extra := append(append([]FileReplacement(nil), repl...), FileReplacement{Target: filepath.Join(target, "elsewhere.txt"), Identity: repConflicts[0].Identity})
	if _, err := svc.ConfirmFile(pRep, extra...); !errors.Is(err, ErrFileConfirmationMismatch) {
		t.Fatalf("replace extra identity err = %v, want ErrFileConfirmationMismatch", err)
	}
	dup := []FileReplacement{repl[0], repl[0]}
	if _, err := svc.ConfirmFile(pRep, dup...); !errors.Is(err, ErrFileConfirmationMismatch) {
		t.Fatalf("replace duplicate identity err = %v, want ErrFileConfirmationMismatch", err)
	}
	confirm, err := svc.ConfirmFile(pRep, repl...)
	if err != nil {
		t.Fatalf("ConfirmFile(replace): %v", err)
	}
	views, err := svc.SubmitFileBatch([]FileIntent{{BatchID: "app-replace", CommandID: command.IDFileCopyTo, Plan: pRep, Confirmation: confirm}})
	if err != nil {
		t.Fatalf("SubmitFileBatch(replace): %v", err)
	}
	rv := awaitAppTerminal(t, svc, views[0].ID)
	if rv.State != task.Completed || rv.FileResult == nil || rv.FileResult.Error != nil {
		t.Fatalf("replace view = %+v", rv)
	}
	if got := appRead(t, filepath.Join(target, "a.txt")); got != "newA" {
		t.Fatalf("replaced a = %q", got)
	}
	if got := appRead(t, filepath.Join(target, "b.txt")); got != "newB" {
		t.Fatalf("replaced b = %q", got)
	}
	if got := appRead(t, filepath.Join(src, "a.txt")); got != "newA" {
		t.Fatalf("replace changed source a = %q", got)
	}
	if rv.FileResult.Counts.Done != 2 || len(rv.FileResult.Artifacts) != 2 {
		t.Fatalf("replace result = %+v", rv.FileResult)
	}

	// Skip leaves the target untouched and reports the skipped item.
	skView, _ := runAppFile(t, svc, "app-skip", command.IDFileCopyTo, FileRequest{
		Op: OpCopy, Sources: []string{filepath.Join(src, "c.txt")}, TargetDir: target, Conflict: ConflictSkip,
	})
	if skView.State != task.Completed || skView.FileResult == nil || skView.FileResult.Error != nil {
		t.Fatalf("skip view = %+v", skView)
	}
	if got := appRead(t, filepath.Join(target, "c.txt")); got != "oldC" {
		t.Fatalf("skip changed target = %q", got)
	}
	if got := appRead(t, filepath.Join(src, "c.txt")); got != "newC" {
		t.Fatalf("skip changed source = %q", got)
	}
	if skView.FileResult.Counts.Skipped != 1 || len(skView.FileResult.Items) != 1 || skView.FileResult.Items[0].Status != FileStatusSkipped {
		t.Fatalf("skip result = %+v", skView.FileResult)
	}
	if len(skView.FileResult.Artifacts) != 0 {
		t.Fatalf("skip artifacts = %v, want empty", skView.FileResult.Artifacts)
	}

	// A target that appears after a confirmed Ask plan is a conflict at Run:
	// the task fails, the source is intact, and the plan is never re-run or
	// silently overwritten.
	appAbsent(t, filepath.Join(target, "d.txt"))
	dp, err := svc.PlanFile(context.Background(), FileRequest{Op: OpCopy, Sources: []string{filepath.Join(src, "d.txt")}, TargetDir: target})
	if err != nil {
		t.Fatalf("PlanFile(d): %v", err)
	}
	dc, err := svc.ConfirmFile(dp)
	if err != nil {
		t.Fatalf("ConfirmFile(d): %v", err)
	}
	appWrite(t, filepath.Join(target, "d.txt"), "appeared")
	dv, err := svc.SubmitFileBatch([]FileIntent{{BatchID: "app-stale-ask", CommandID: command.IDFileCopyTo, Plan: dp, Confirmation: dc}})
	if err != nil {
		t.Fatalf("SubmitFileBatch(d): %v", err)
	}
	dview := awaitAppTerminal(t, svc, dv[0].ID)
	if dview.State != task.Failed || dview.FileResult == nil || dview.FileResult.Error == nil {
		t.Fatalf("stale ask view = %+v", dview)
	}
	if dview.FileResult.Error.Code != FileErrorConflict {
		t.Fatalf("stale ask code = %q, want %q", dview.FileResult.Error.Code, FileErrorConflict)
	}
	if got := appRead(t, filepath.Join(target, "d.txt")); got != "appeared" {
		t.Fatalf("stale ask overwrote target = %q", got)
	}
	if got := appRead(t, filepath.Join(src, "d.txt")); got != "newD" {
		t.Fatalf("stale ask changed source = %q", got)
	}
	if len(dview.FileResult.Artifacts) != 0 || dview.FileResult.Counts != (FileCounts{}) {
		t.Fatalf("stale ask result = %+v", dview.FileResult)
	}

	// A target whose identity changed after Replace confirmation fails stale
	// and is never overwritten; the confirmation is not reused implicitly.
	ep, err := svc.PlanFile(context.Background(), FileRequest{Op: OpCopy, Sources: []string{filepath.Join(src, "e.txt")}, TargetDir: target, Conflict: ConflictReplace})
	if err != nil {
		t.Fatalf("PlanFile(e): %v", err)
	}
	ec, err := svc.ConfirmFile(ep, ep.RequiredReplacements()...)
	if err != nil {
		t.Fatalf("ConfirmFile(e): %v", err)
	}
	if err := os.Remove(filepath.Join(target, "e.txt")); err != nil {
		t.Fatal(err)
	}
	appWrite(t, filepath.Join(target, "e.txt"), "tampered")
	ev, err := svc.SubmitFileBatch([]FileIntent{{BatchID: "app-stale-replace", CommandID: command.IDFileCopyTo, Plan: ep, Confirmation: ec}})
	if err != nil {
		t.Fatalf("SubmitFileBatch(e): %v", err)
	}
	eview := awaitAppTerminal(t, svc, ev[0].ID)
	if eview.State != task.Failed || eview.FileResult == nil || eview.FileResult.Error == nil {
		t.Fatalf("stale replace view = %+v", eview)
	}
	if eview.FileResult.Error.Code != FileErrorPlanStale {
		t.Fatalf("stale replace code = %q, want %q", eview.FileResult.Error.Code, FileErrorPlanStale)
	}
	if got := appRead(t, filepath.Join(target, "e.txt")); got != "tampered" {
		t.Fatalf("stale replace overwrote target = %q", got)
	}
	if got := appRead(t, filepath.Join(src, "e.txt")); got != "newE" {
		t.Fatalf("stale replace changed source = %q", got)
	}
}

func TestAppFileZeroPlanAndInvalidIntentRejected(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	appMkdir(t, target)
	plat := &filePlatform{bucket: filepath.Join(base, "bucket")}
	svc := newFileApp(t, plat)
	src := filepath.Join(base, "src", "f.txt")
	appWrite(t, src, "payload")

	zero := &FilePlan{}
	if _, err := svc.ConfirmFile(zero); !errors.Is(err, ErrFileInvalidRequest) {
		t.Fatalf("ConfirmFile(zero plan) err = %v, want ErrFileInvalidRequest", err)
	}
	if _, err := svc.PlanFile(context.Background(), FileRequest{Op: OpCopy, TargetDir: target}); !errors.Is(err, ErrFileInvalidRequest) {
		t.Fatalf("PlanFile(copy without sources) err = %v, want ErrFileInvalidRequest", err)
	}
	if _, err := svc.PlanFile(context.Background(), FileRequest{Op: OpTrash}); !errors.Is(err, ErrFileInvalidRequest) {
		t.Fatalf("PlanFile(trash without sources) err = %v, want ErrFileInvalidRequest", err)
	}

	planA, err := svc.PlanFile(context.Background(), FileRequest{Op: OpCopy, Sources: []string{src}, TargetDir: target})
	if err != nil {
		t.Fatalf("PlanFile(A): %v", err)
	}
	confirmA, err := svc.ConfirmFile(planA)
	if err != nil {
		t.Fatalf("ConfirmFile(A): %v", err)
	}
	planB, err := svc.PlanFile(context.Background(), FileRequest{Op: OpCreateDir, TargetDir: target, Name: "other"})
	if err != nil {
		t.Fatalf("PlanFile(B): %v", err)
	}
	confirmB, err := svc.ConfirmFile(planB)
	if err != nil {
		t.Fatalf("ConfirmFile(B): %v", err)
	}
	var zeroConf FileConfirmation
	bad := map[string][]FileIntent{
		"empty":                nil,
		"nil plan":             {{BatchID: "b", CommandID: command.IDFileCopyTo, Plan: nil, Confirmation: confirmA}},
		"zero plan":            {{BatchID: "b", CommandID: command.IDFileCopyTo, Plan: zero, Confirmation: confirmA}},
		"zero confirmation":    {{BatchID: "b", CommandID: command.IDFileCopyTo, Plan: planA, Confirmation: zeroConf}},
		"foreign confirmation": {{BatchID: "b", CommandID: command.IDFileCopyTo, Plan: planA, Confirmation: confirmB}},
		"wrong command":        {{BatchID: "b", CommandID: command.IDFileMoveTo, Plan: planA, Confirmation: confirmA}},
		"unknown command":      {{BatchID: "b", CommandID: command.ID("file.nope"), Plan: planA, Confirmation: confirmA}},
	}
	for name, intents := range bad {
		if _, err := svc.SubmitFileBatch(intents); !errors.Is(err, ErrInvalidIntent) {
			t.Fatalf("%s: err = %v, want ErrInvalidIntent", name, err)
		}
	}
	if n := len(svc.Tasks()); n != 0 {
		t.Fatalf("invalid file intents created %d tasks", n)
	}
	// Atomic rejection: one valid and one invalid intent creates nothing.
	if _, err := svc.SubmitFileBatch([]FileIntent{
		{BatchID: "b", CommandID: command.IDFileCopyTo, Plan: planA, Confirmation: confirmA},
		{BatchID: "b", CommandID: command.IDFileCreateFolder, Plan: planA, Confirmation: confirmA},
	}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("atomic invalid batch err = %v, want ErrInvalidIntent", err)
	}
	if n := len(svc.Tasks()); n != 0 {
		t.Fatalf("partially invalid batch created %d tasks", n)
	}
	appAbsent(t, filepath.Join(target, "f.txt"))
	appAbsent(t, filepath.Join(target, "other"))
	if calls := plat.trashList(); len(calls) != 0 {
		t.Fatalf("rejected intents called trash: %v", calls)
	}

	// File error code mapping used by both FileError.Code and FileErrorCodeOf.
	checks := map[error]FileErrorCode{
		nil:                         "",
		ErrFileInvalidRequest:       FileErrorInvalidRequest,
		ErrFileUnsupported:          FileErrorUnsupported,
		ErrFileConflict:             FileErrorConflict,
		ErrFileConfirmationRequired: FileErrorConfirmation,
		ErrFilePlanStale:            FileErrorPlanStale,
		ErrFileSourceChanged:        FileErrorSourceChanged,
		ErrFileSamePath:             FileErrorUnsafePath,
		ErrFileTrashFailed:          FileErrorTrashFailed,
		errors.New("other"):         FileErrorFailed,
	}
	for err, want := range checks {
		if got := FileErrorCodeOf(err); got != want {
			t.Fatalf("FileErrorCodeOf(%v) = %q, want %q", err, got, want)
		}
	}
}

func TestAppFileTrashFailureAndNoFallback(t *testing.T) {
	base := t.TempDir()
	refusedSrc := filepath.Join(base, "refused", "keep.txt")
	appWrite(t, refusedSrc, "keep")
	refusedPlat := &filePlatform{bucket: filepath.Join(base, "bucket-refused"), trashErr: errors.New("the OS refused")}
	refused := newFileApp(t, refusedPlat)
	rview, _ := runAppFile(t, refused, "app-refused", command.IDFileDelete, FileRequest{Op: OpTrash, Sources: []string{refusedSrc}})
	if rview.State != task.Failed || rview.FileResult == nil || rview.FileResult.Error == nil {
		t.Fatalf("refused trash view = %+v", rview)
	}
	if rview.FileResult.Error.Code != FileErrorTrashFailed || rview.FileResult.Counts.Failed != 1 {
		t.Fatalf("refused trash result = %+v", rview.FileResult)
	}
	if got := appRead(t, refusedSrc); got != "keep" {
		t.Fatalf("refused trash changed/deleted source: %q", got)
	}
	if calls := refusedPlat.trashList(); len(calls) != 1 || calls[0] != refusedSrc {
		t.Fatalf("refused trash calls = %v", calls)
	}
	if len(rview.FileResult.Artifacts) != 0 {
		t.Fatalf("refused trash artifacts = %v", rview.FileResult.Artifacts)
	}

	lieSrc := filepath.Join(base, "lie", "still-here.txt")
	appWrite(t, lieSrc, "still")
	liePlat := &filePlatform{bucket: filepath.Join(base, "bucket-lie"), lie: true}
	lie := newFileApp(t, liePlat)
	lview, _ := runAppFile(t, lie, "app-lie", command.IDFileDelete, FileRequest{Op: OpTrash, Sources: []string{lieSrc}})
	if lview.State != task.Failed || lview.FileResult == nil || lview.FileResult.Error == nil {
		t.Fatalf("lying trash view = %+v", lview)
	}
	if lview.FileResult.Error.Code != FileErrorTrashFailed {
		t.Fatalf("lying trash code = %q, want %q", lview.FileResult.Error.Code, FileErrorTrashFailed)
	}
	if got := appRead(t, lieSrc); got != "still" {
		t.Fatalf("lying trash changed/deleted source: %q", got)
	}
	if calls := liePlat.trashList(); len(calls) != 1 {
		t.Fatalf("lying trash calls = %v", calls)
	}

	// The default System adapter is wired as the trash bridge, but PlanFile is
	// read-only: it must not invoke the real OS trash. Share without a window is
	// still unavailable and leaves the source in place.
	defSrc := filepath.Join(base, "default", "plan-only.txt")
	appWrite(t, defSrc, "plan-only")
	svc, err := New(context.Background(), Options{Engine: &fakeEngine{caps: readableZipCaps(t)}})
	if err != nil {
		t.Fatalf("New(default): %v", err)
	}
	defer func() { _ = svc.Close() }()
	tp, err := svc.PlanFile(context.Background(), FileRequest{Op: OpTrash, Sources: []string{defSrc}})
	if err != nil {
		t.Fatalf("PlanFile(default trash): %v", err)
	}
	if _, err := svc.ConfirmFile(tp); err != nil {
		t.Fatalf("ConfirmFile(default trash): %v", err)
	}
	if got := appRead(t, defSrc); got != "plan-only" {
		t.Fatalf("plan-only default trash changed source: %q", got)
	}
	if _, err := svc.PlanFile(context.Background(), FileRequest{Op: OpTrash, Sources: []string{defSrc}}); err != nil {
		t.Fatalf("second default PlanFile: %v", err)
	}
	if err := svc.Share([]string{defSrc}, "MyGoZip"); !errors.Is(err, ErrWindowUnavailable) {
		t.Fatalf("default Share error = %v, want ErrWindowUnavailable", err)
	}
	if got := appRead(t, defSrc); got != "plan-only" {
		t.Fatalf("share without window changed source: %q", got)
	}
}

func TestAppFileCancelPartialThroughSubscription(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "cancel")
	a := filepath.Join(dir, "a.txt")
	b := filepath.Join(dir, "b.txt")
	appWrite(t, a, "A")
	appWrite(t, b, "B")
	plat := &filePlatform{
		bucket:    filepath.Join(base, "bucket"),
		blockPath: a,
		moveFirst: true,
		started:   make(chan string, 1),
		release:   make(chan struct{}),
	}
	svc := newFileApp(t, plat)
	p, err := svc.PlanFile(context.Background(), FileRequest{Op: OpTrash, Sources: []string{a, b}})
	if err != nil {
		t.Fatalf("PlanFile: %v", err)
	}
	c, err := svc.ConfirmFile(p)
	if err != nil {
		t.Fatalf("ConfirmFile: %v", err)
	}
	sub := svc.Subscribe()
	defer sub.Close()
	views, err := svc.SubmitFileBatch([]FileIntent{{BatchID: "app-cancel", CommandID: command.IDFileDelete, Plan: p, Confirmation: c}})
	if err != nil {
		t.Fatalf("SubmitFileBatch: %v", err)
	}
	id := views[0].ID
	select {
	case <-plat.started:
	case <-time.After(5 * time.Second):
		t.Fatal("trash adapter was not called")
	}
	sawFileProgress := false
	progressDeadline := time.After(5 * time.Second)
	for !sawFileProgress {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				t.Fatal("subscription closed before progress")
			}
			if ev.TaskID == id && ev.Progress != nil && ev.Progress.File != nil {
				sawFileProgress = true
			}
		case <-progressDeadline:
			t.Fatal("no file progress event arrived through the app subscription")
		}
	}
	if err := svc.Cancel(id); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	close(plat.release)
	deadline := time.After(10 * time.Second)
	var view TaskView
	var terminalEvent *TaskEvent
	for terminalEvent == nil {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				t.Fatal("subscription closed before terminal")
			}
			if ev.TaskID == id && ev.State.IsTerminal() {
				copyEv := ev
				terminalEvent = &copyEv
				view = awaitAppTerminal(t, svc, id)
			}
		case <-deadline:
			t.Fatalf("task %s did not reach terminal; view=%+v", id, findTask(svc, id))
		}
	}
	if terminalEvent.FileResult == nil {
		t.Fatalf("terminal event has nil FileResult: %+v", *terminalEvent)
	}
	if view.State != task.Cancelled || view.FileResult == nil {
		t.Fatalf("cancelled view = %+v", view)
	}
	fr := view.FileResult
	if !fr.Canceled || fr.Error != nil {
		t.Fatalf("cancelled result = %+v", fr)
	}
	if fr.Counts.Done != 1 || fr.Counts.Canceled != 1 || fr.Counts.Failed != 0 {
		t.Fatalf("cancelled counts = %+v", fr.Counts)
	}
	if len(fr.Items) != 2 || fr.Items[0].Status != FileStatusDone || fr.Items[1].Status != FileStatusCanceled {
		t.Fatalf("cancelled items = %+v", fr.Items)
	}
	if len(fr.Artifacts) != 0 {
		t.Fatalf("cancelled trash artifacts = %v, want empty", fr.Artifacts)
	}
	appAbsent(t, a)
	if got := appRead(t, b); got != "B" {
		t.Fatalf("second source changed: %q", got)
	}
	if calls := plat.trashList(); len(calls) != 1 || calls[0] != a {
		t.Fatalf("trash calls = %v, want only [%s]", calls, a)
	}
	if got := appRead(t, filepath.Join(plat.bucket, "001-a.txt")); got != "A" {
		t.Fatalf("bucket content = %q", got)
	}
}

func TestAppFileBatchMultiIntentAtomicAndSameBatch(t *testing.T) {
	base := t.TempDir()
	targetA := filepath.Join(base, "dstA")
	targetB := filepath.Join(base, "dstB")
	appMkdir(t, targetA)
	appMkdir(t, targetB)
	srcA := filepath.Join(base, "src", "a.txt")
	srcB := filepath.Join(base, "src", "b.txt")
	appWrite(t, srcA, "A")
	appWrite(t, srcB, "B")
	plat := &filePlatform{bucket: filepath.Join(base, "bucket")}
	svc := newFileApp(t, plat)

	pA, err := svc.PlanFile(context.Background(), FileRequest{Op: OpCopy, Sources: []string{srcA}, TargetDir: targetA})
	if err != nil {
		t.Fatalf("PlanFile(A): %v", err)
	}
	cA, err := svc.ConfirmFile(pA)
	if err != nil {
		t.Fatalf("ConfirmFile(A): %v", err)
	}
	pB, err := svc.PlanFile(context.Background(), FileRequest{Op: OpCopy, Sources: []string{srcB}, TargetDir: targetB})
	if err != nil {
		t.Fatalf("PlanFile(B): %v", err)
	}
	cB, err := svc.ConfirmFile(pB)
	if err != nil {
		t.Fatalf("ConfirmFile(B): %v", err)
	}
	views, err := svc.SubmitFileBatch([]FileIntent{
		{BatchID: "app-multi", CommandID: command.IDFileCopyTo, Plan: pA, Confirmation: cA},
		{BatchID: "app-multi", CommandID: command.IDFileCopyTo, Plan: pB, Confirmation: cB},
	})
	if err != nil {
		t.Fatalf("SubmitFileBatch(multi): %v", err)
	}
	if len(views) != 2 || views[0].BatchID != views[1].BatchID {
		t.Fatalf("multi views = %+v", views)
	}
	for _, v := range views {
		got := awaitAppTerminal(t, svc, v.ID)
		if got.State != task.Completed || got.FileResult == nil || got.FileResult.Error != nil {
			t.Fatalf("multi task view = %+v", got)
		}
		if got.FileResult.Counts.Done != 1 || len(got.FileResult.Artifacts) != 1 {
			t.Fatalf("multi result = %+v", got.FileResult)
		}
	}
	if got := appRead(t, filepath.Join(targetA, "a.txt")); got != "A" {
		t.Fatalf("targetA a = %q", got)
	}
	if got := appRead(t, filepath.Join(targetB, "b.txt")); got != "B" {
		t.Fatalf("targetB b = %q", got)
	}
}
