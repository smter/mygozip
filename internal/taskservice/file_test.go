package taskservice

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/fileops"
	"mygozip/internal/task"
)

func mustMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	mustMkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func mustNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s to be absent, Lstat err = %v", path, err)
	}
}

// bucketTrash is a synthetic trash adapter inside the test temp directory. It
// never touches the real OS trash and records calls for assertions.
type bucketTrash struct {
	mu     sync.Mutex
	bucket string
	calls  []string
}

func (b *bucketTrash) Trash(path string) error {
	b.mu.Lock()
	b.calls = append(b.calls, path)
	n := len(b.calls)
	b.mu.Unlock()
	if err := os.MkdirAll(b.bucket, 0o755); err != nil {
		return err
	}
	return os.Rename(path, filepath.Join(b.bucket, fmt.Sprintf("%03d-%s", n, filepath.Base(path))))
}

func (b *bucketTrash) callList() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.calls...)
}

// gatedTrash is a synthetic trash adapter whose call for blockPath can be held
// open deterministically. moveFirst moves blockPath into the private bucket
// before signalling and blocking, which lets a test cancel after one item
// already completed. With moveFirst false the adapter blocks before moving.
type gatedTrash struct {
	mu        sync.Mutex
	bucket    string
	calls     []string
	blockPath string
	moveFirst bool
	started   chan string
	release   chan struct{}
}

func (g *gatedTrash) Trash(path string) error {
	g.mu.Lock()
	g.calls = append(g.calls, path)
	n := len(g.calls)
	g.mu.Unlock()
	block := path == g.blockPath
	move := func() error {
		if err := os.MkdirAll(g.bucket, 0o755); err != nil {
			return err
		}
		return os.Rename(path, filepath.Join(g.bucket, fmt.Sprintf("%03d-%s", n, filepath.Base(path))))
	}
	if block && !g.moveFirst {
		g.started <- path
		<-g.release
	}
	if err := move(); err != nil {
		return err
	}
	if block && g.moveFirst {
		g.started <- path
		<-g.release
	}
	return nil
}

func (g *gatedTrash) callList() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.calls...)
}

// newFileTaskService builds a queue whose archive side is a scripted no-op
// engine and whose file side is the real fileops service. File scenarios never
// run through the archive engine; the scripted engine only serves archive
// batch-lifecycle cases.
func newFileTaskService(t *testing.T, trash fileops.Trash) (*Service, *fileops.Service) {
	t.Helper()
	files := fileops.New(fileops.Config{Trash: trash})
	engine := &fakeEngine{run: func(context.Context, archive.OperationPlan, archive.RunOptions) (archive.RunResult, error) {
		return archive.RunResult{Status: archive.RunCompleted}, nil
	}}
	svc, err := New(Options{Engine: engine, FileOps: files})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc, files
}

func filePlanOK(t *testing.T, files *fileops.Service, req fileops.Request) *fileops.Plan {
	t.Helper()
	p, err := files.Plan(context.Background(), req)
	if err != nil {
		t.Fatalf("fileops Plan(%+v): %v", req, err)
	}
	return p
}

func confirmFilePlan(t *testing.T, p *fileops.Plan, repl ...fileops.Replacement) fileops.Confirmation {
	t.Helper()
	c, err := p.Confirm(repl...)
	if err != nil {
		t.Fatalf("fileops Confirm: %v", err)
	}
	return c
}

func submitFileIntent(t *testing.T, svc *Service, batch string, cmd command.ID, p *fileops.Plan, c fileops.Confirmation) string {
	t.Helper()
	views, err := svc.SubmitFileBatch([]FileIntent{{BatchID: task.BatchID(batch), CommandID: cmd, Plan: p, Confirmation: c}})
	if err != nil {
		t.Fatalf("SubmitFileBatch(%s): %v", cmd, err)
	}
	if len(views) != 1 {
		t.Fatalf("SubmitFileBatch returned %d views, want 1", len(views))
	}
	return views[0].ID
}

func awaitTerminalEvent(t *testing.T, svc *Service, sub *Subscription, taskID string) (TaskView, []TaskEvent) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	var collected []TaskEvent
	for {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				t.Fatalf("subscription closed while waiting for %s", taskID)
			}
			collected = append(collected, ev)
			if ev.TaskID == taskID && ev.State.IsTerminal() {
				if ev.FileResult == nil {
					t.Fatalf("terminal event for %s has nil FileResult: %+v", taskID, ev)
				}
				return awaitTerminal(t, svc, taskID), collected
			}
		case <-deadline:
			t.Fatalf("task %s terminal event timed out; view=%+v", taskID, findView(svc, taskID))
		}
	}
}

func TestFileSubmitValidatesPlanConfirmationAndCommand(t *testing.T) {
	svc, files := newFileTaskService(t, nil)
	base := t.TempDir()
	target := filepath.Join(base, "target")
	mustMkdir(t, target)
	src := filepath.Join(base, "src", "f.txt")
	mustWrite(t, src, "payload")

	copyPlan := filePlanOK(t, files, fileops.Request{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: target})
	copyConfirm := confirmFilePlan(t, copyPlan)
	otherPlan := filePlanOK(t, files, fileops.Request{Op: fileops.OpCreateDir, TargetDir: target, Name: "other"})
	otherConfirm := confirmFilePlan(t, otherPlan)

	zeroPlan := &fileops.Plan{}
	badCases := map[string][]FileIntent{
		"empty intents":   nil,
		"nil plan":        {{BatchID: "b", CommandID: command.IDFileCopyTo, Plan: nil, Confirmation: copyConfirm}},
		"zero plan":       {{BatchID: "b", CommandID: command.IDFileCopyTo, Plan: zeroPlan, Confirmation: copyConfirm}},
		"zero confirm":    {{BatchID: "b", CommandID: command.IDFileCopyTo, Plan: copyPlan}},
		"foreign confirm": {{BatchID: "b", CommandID: command.IDFileCopyTo, Plan: copyPlan, Confirmation: otherConfirm}},
		"wrong command":   {{BatchID: "b", CommandID: command.IDFileMoveTo, Plan: copyPlan, Confirmation: copyConfirm}},
		"unknown command": {{BatchID: "b", CommandID: command.ID("file.nope"), Plan: copyPlan, Confirmation: copyConfirm}},
		"bad batch":       {{BatchID: "  ", CommandID: command.IDFileCopyTo, Plan: copyPlan, Confirmation: copyConfirm}},
	}
	for name, intents := range badCases {
		if _, err := svc.SubmitFileBatch(intents); !errors.Is(err, ErrInvalidIntent) {
			t.Fatalf("%s: error = %v, want ErrInvalidIntent", name, err)
		}
	}
	if n := len(svc.Tasks()); n != 0 {
		t.Fatalf("rejected file intents created %d tasks", n)
	}
	mustNotExist(t, filepath.Join(target, "f.txt"))
	mustNotExist(t, filepath.Join(target, "other"))

	// A batch with one valid and one invalid intent is rejected atomically.
	if _, err := svc.SubmitFileBatch([]FileIntent{
		{BatchID: "b", CommandID: command.IDFileCopyTo, Plan: copyPlan, Confirmation: copyConfirm},
		{BatchID: "b", CommandID: command.IDFileMoveTo, Plan: copyPlan, Confirmation: copyConfirm},
	}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("mixed-validity batch error = %v, want ErrInvalidIntent", err)
	}
	if n := len(svc.Tasks()); n != 0 {
		t.Fatalf("partially valid batch created %d tasks", n)
	}

	// A valid confirmed plan is accepted and runs through real fileops.
	id := submitFileIntent(t, svc, "ok-batch", command.IDFileCopyTo, copyPlan, copyConfirm)
	view := awaitTerminal(t, svc, id)
	if view.State != task.Completed || view.FileResult == nil || view.Result != nil || view.Error != nil {
		t.Fatalf("valid copy view = %+v", view)
	}
	if got := mustRead(t, filepath.Join(target, "f.txt")); got != "payload" {
		t.Fatalf("copy target = %q, want payload", got)
	}

	// An Ask plan with an existing target cannot be confirmed or submitted.
	mustWrite(t, filepath.Join(target, "f.txt"), "old")
	askPlan := filePlanOK(t, files, fileops.Request{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: target})
	if _, err := svc.SubmitFileBatch([]FileIntent{{BatchID: "b", CommandID: command.IDFileCopyTo, Plan: askPlan}}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("unconfirmed ask plan error = %v, want ErrInvalidIntent", err)
	}
}

func TestFileCreateCopyMoveRenameAndDeleteRealFS(t *testing.T) {
	svc, files := newFileTaskService(t, nil)
	base := t.TempDir()
	target := filepath.Join(base, "target")
	mustMkdir(t, target)
	srcFile := filepath.Join(base, "src", "hello.txt")
	mustWrite(t, srcFile, "hello world")
	srcMove := filepath.Join(base, "src", "move.txt")
	mustWrite(t, srcMove, "move me")
	srcTree := filepath.Join(base, "src", "tree")
	mustWrite(t, filepath.Join(srcTree, "a.txt"), "A")
	mustWrite(t, filepath.Join(srcTree, "sub", "b.txt"), "B")

	sub := svc.Subscribe()
	defer sub.Close()

	type runCase struct {
		name      string
		batch     string
		cmd       command.ID
		req       fileops.Request
		op        fileops.Op
		artifacts []string
		counts    FileCounts
		check     func(t *testing.T, view TaskView)
	}
	cases := []runCase{
		{
			name: "create dir", batch: "f-create-dir", cmd: command.IDFileCreateFolder, op: fileops.OpCreateDir,
			req:       fileops.Request{Op: fileops.OpCreateDir, TargetDir: target, Name: "newdir"},
			artifacts: []string{filepath.Join(target, "newdir")}, counts: FileCounts{Done: 1},
			check: func(t *testing.T, view TaskView) {
				item := view.FileResult.Items[0]
				if item.Published.Dirs != 1 || item.Published.Files != 0 {
					t.Fatalf("create dir published = %+v", item.Published)
				}
				if info, err := os.Stat(filepath.Join(target, "newdir")); err != nil || !info.IsDir() {
					t.Fatalf("created dir stat = %+v, err=%v", info, err)
				}
			},
		},
		{
			name: "create file", batch: "f-create-file", cmd: command.IDFileCreateFile, op: fileops.OpCreateFile,
			req:       fileops.Request{Op: fileops.OpCreateFile, TargetDir: target, Name: "empty.txt"},
			artifacts: []string{filepath.Join(target, "empty.txt")}, counts: FileCounts{Done: 1},
			check: func(t *testing.T, view TaskView) {
				item := view.FileResult.Items[0]
				if item.Published.Files != 1 || item.Published.Dirs != 0 {
					t.Fatalf("create file published = %+v", item.Published)
				}
				if got := mustRead(t, filepath.Join(target, "empty.txt")); got != "" {
					t.Fatalf("created file content = %q, want empty", got)
				}
			},
		},
		{
			name: "copy file", batch: "f-copy-file", cmd: command.IDFileCopyTo, op: fileops.OpCopy,
			req:       fileops.Request{Op: fileops.OpCopy, Sources: []string{srcFile}, TargetDir: target},
			artifacts: []string{filepath.Join(target, "hello.txt")}, counts: FileCounts{Done: 1},
			check: func(t *testing.T, view TaskView) {
				item := view.FileResult.Items[0]
				if item.Published.Files != 1 || item.Removed.Files != 0 || len(item.Leftovers) != 0 {
					t.Fatalf("copy file item = %+v", item)
				}
				if got := mustRead(t, filepath.Join(target, "hello.txt")); got != "hello world" {
					t.Fatalf("copied file = %q", got)
				}
				if got := mustRead(t, srcFile); got != "hello world" {
					t.Fatalf("copy changed source to %q", got)
				}
			},
		},
		{
			name: "copy tree", batch: "f-copy-tree", cmd: command.IDFileCopyTo, op: fileops.OpCopy,
			req:       fileops.Request{Op: fileops.OpCopy, Sources: []string{srcTree}, TargetDir: target},
			artifacts: []string{filepath.Join(target, "tree")}, counts: FileCounts{Done: 1},
			check: func(t *testing.T, view TaskView) {
				item := view.FileResult.Items[0]
				if item.Published.Files != 2 || item.Published.Dirs != 2 || item.Removed.Files != 0 {
					t.Fatalf("copy tree counts = %+v", item.Published)
				}
				if got := mustRead(t, filepath.Join(target, "tree", "sub", "b.txt")); got != "B" {
					t.Fatalf("copied tree file = %q", got)
				}
			},
		},
		{
			name: "move file", batch: "f-move", cmd: command.IDFileMoveTo, op: fileops.OpMove,
			req:       fileops.Request{Op: fileops.OpMove, Sources: []string{srcMove}, TargetDir: target},
			artifacts: []string{filepath.Join(target, "move.txt")}, counts: FileCounts{Done: 1},
			check: func(t *testing.T, view TaskView) {
				item := view.FileResult.Items[0]
				if item.Published.Files != 1 || item.Removed.Files != 1 || len(item.Leftovers) != 0 {
					t.Fatalf("move item = %+v", item)
				}
				if got := mustRead(t, filepath.Join(target, "move.txt")); got != "move me" {
					t.Fatalf("moved target = %q", got)
				}
				mustNotExist(t, srcMove)
			},
		},
		{
			name: "rename", batch: "f-rename", cmd: command.IDFileRename, op: fileops.OpRename,
			req:       fileops.Request{Op: fileops.OpRename, Sources: []string{filepath.Join(base, "ren", "old.txt")}, Name: "new.txt"},
			artifacts: []string{filepath.Join(base, "ren", "new.txt")}, counts: FileCounts{Done: 1},
			check: func(t *testing.T, view TaskView) {
				item := view.FileResult.Items[0]
				if item.Published.Files != 1 || item.Removed.Files != 1 {
					t.Fatalf("rename item = %+v", item)
				}
				if got := mustRead(t, filepath.Join(base, "ren", "new.txt")); got != "REN" {
					t.Fatalf("renamed target = %q", got)
				}
				mustNotExist(t, filepath.Join(base, "ren", "old.txt"))
			},
		},
		{
			name: "delete permanent", batch: "f-delete", cmd: command.IDFileDeletePermanent, op: fileops.OpDeletePermanent,
			req:       fileops.Request{Op: fileops.OpDeletePermanent, Sources: []string{filepath.Join(base, "del", "gone.txt")}},
			artifacts: nil, counts: FileCounts{Done: 1},
			check: func(t *testing.T, view TaskView) {
				item := view.FileResult.Items[0]
				if item.Published != (fileops.Published{}) || item.Removed.Files != 1 || len(item.Leftovers) != 0 {
					t.Fatalf("delete item = %+v", item)
				}
				mustNotExist(t, filepath.Join(base, "del", "gone.txt"))
			},
		},
	}
	// Seed the rename and permanent-delete sources before planning.
	mustWrite(t, filepath.Join(base, "ren", "old.txt"), "REN")
	mustWrite(t, filepath.Join(base, "del", "gone.txt"), "DELETE")

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filePlanOK(t, files, tc.req)
			c := confirmFilePlan(t, p)
			// Each task uses its own subscription so progress and terminal
			// events for the exact task are observed from the start.
			sub2 := svc.Subscribe()
			defer sub2.Close()
			views, err := svc.SubmitFileBatch([]FileIntent{{BatchID: task.BatchID(tc.batch), CommandID: tc.cmd, Plan: p, Confirmation: c}})
			if err != nil {
				t.Fatalf("SubmitFileBatch: %v", err)
			}
			view, events := awaitTerminalEvent(t, svc, sub2, views[0].ID)
			if view.State != task.Completed {
				t.Fatalf("state = %s, want completed; fileResult=%+v", view.State, view.FileResult)
			}
			if view.Result != nil || view.Error != nil || view.FileResult == nil {
				t.Fatalf("file task view has archive fields or no FileResult: result=%v err=%v file=%v", view.Result, view.Error, view.FileResult)
			}
			fr := view.FileResult
			if fr.Op != tc.op || fr.Canceled || fr.Error != nil || len(fr.Items) != 1 {
				t.Fatalf("file result = %+v", fr)
			}
			if fr.Items[0].Status != fileops.StatusDone {
				t.Fatalf("item status = %s, want done", fr.Items[0].Status)
			}
			if fr.Counts != tc.counts {
				t.Fatalf("counts = %+v, want %+v", fr.Counts, tc.counts)
			}
			if len(fr.Artifacts) != len(tc.artifacts) {
				t.Fatalf("artifacts = %v, want %v", fr.Artifacts, tc.artifacts)
			}
			for i := range tc.artifacts {
				if fr.Artifacts[i] != tc.artifacts[i] {
					t.Fatalf("artifacts = %v, want %v", fr.Artifacts, tc.artifacts)
				}
			}
			// The running snapshot must expose a known aggregate entry total.
			sawRunningTotal := false
			for _, ev := range events {
				if ev.TaskID != views[0].ID || ev.State != task.Running || ev.Progress == nil {
					continue
				}
				sawRunningTotal = true
				if ev.Progress.Total <= 0 {
					t.Fatalf("running total = %d, want > 0", ev.Progress.Total)
				}
				if ev.Progress.Total != int64(p.Items()[0].Entries) {
					t.Fatalf("running total = %d, want planned entries %d", ev.Progress.Total, p.Items()[0].Entries)
				}
			}
			if !sawRunningTotal {
				t.Fatalf("no running progress snapshot observed for %s", tc.name)
			}
			tc.check(t, view)

			// Snapshots and events are deep copies: mutating a returned view
			// never changes what the service reports next.
			if len(fr.Artifacts) > 0 {
				fr.Artifacts[0] = "tampered"
			}
			fr.Items[0].Leftovers = []string{"tampered"}
			fresh := findView(svc, view.ID)
			if fresh == nil || fresh.FileResult == nil {
				t.Fatalf("task disappeared after mutation")
			}
			for _, a := range fresh.FileResult.Artifacts {
				if a == "tampered" {
					t.Fatalf("mutating a view changed service artifacts")
				}
			}
			if len(fresh.FileResult.Items[0].Leftovers) != 0 {
				t.Fatalf("mutating a view changed service leftovers: %v", fresh.FileResult.Items[0].Leftovers)
			}
		})
	}
}

func TestFileTrashUsesInjectedAdapterAndNeverFallsBack(t *testing.T) {
	base := t.TempDir()
	trash := &bucketTrash{bucket: filepath.Join(base, "bucket")}
	svc, files := newFileTaskService(t, trash)
	src := filepath.Join(base, "src", "trash-me.txt")
	mustWrite(t, src, "trash-me")

	p := filePlanOK(t, files, fileops.Request{Op: fileops.OpTrash, Sources: []string{src}})
	if calls := trash.callList(); len(calls) != 0 {
		t.Fatalf("Plan called the trash adapter: %v", calls)
	}
	c := confirmFilePlan(t, p)
	if calls := trash.callList(); len(calls) != 0 {
		t.Fatalf("Confirm called the trash adapter: %v", calls)
	}
	id := submitFileIntent(t, svc, "trash-ok", command.IDFileDelete, p, c)
	view := awaitTerminal(t, svc, id)
	if view.State != task.Completed || view.FileResult == nil || view.FileResult.Error != nil {
		t.Fatalf("trash view = %+v", view)
	}
	if got := trash.callList(); len(got) != 1 || got[0] != src {
		t.Fatalf("trash calls = %v, want [%s]", got, src)
	}
	mustNotExist(t, src)
	if got := mustRead(t, filepath.Join(trash.bucket, "001-trash-me.txt")); got != "trash-me" {
		t.Fatalf("bucket content = %q", got)
	}
	if len(view.FileResult.Artifacts) != 0 || view.FileResult.Items[0].Removed.Files != 1 {
		t.Fatalf("trash result = %+v", view.FileResult)
	}

	// Refused trash: source stays, no permanent-delete fallback.
	refusedSrc := filepath.Join(base, "refused", "keep.txt")
	mustWrite(t, refusedSrc, "keep")
	refused, refusedFiles := newFileTaskService(t, fileops.TrashFunc(func(string) error {
		return errors.New("the OS refused to trash")
	}))
	rp := filePlanOK(t, refusedFiles, fileops.Request{Op: fileops.OpTrash, Sources: []string{refusedSrc}})
	rc := confirmFilePlan(t, rp)
	rid := submitFileIntent(t, refused, "trash-refused", command.IDFileDelete, rp, rc)
	rview := awaitTerminal(t, refused, rid)
	if rview.State != task.Failed || rview.FileResult == nil || rview.FileResult.Error == nil {
		t.Fatalf("refused trash view = %+v", rview)
	}
	if rview.FileResult.Error.Code != FileErrorTrashFailed {
		t.Fatalf("refused trash code = %q, want %q", rview.FileResult.Error.Code, FileErrorTrashFailed)
	}
	if len(rview.FileResult.Items) != 1 || rview.FileResult.Items[0].Status != fileops.StatusFailed {
		t.Fatalf("refused trash items = %+v", rview.FileResult.Items)
	}
	if rview.FileResult.Counts.Failed != 1 || rview.FileResult.Counts.Done != 0 {
		t.Fatalf("refused trash counts = %+v", rview.FileResult.Counts)
	}
	if got := mustRead(t, refusedSrc); got != "keep" {
		t.Fatalf("refused trash deleted or changed source: %q", got)
	}

	// A lying adapter that reports success without removing the source: the
	// source stays and the task fails; it is never treated as trashed.
	lieSrc := filepath.Join(base, "lie", "still-here.txt")
	mustWrite(t, lieSrc, "still")
	lier, lieFiles := newFileTaskService(t, fileops.TrashFunc(func(string) error { return nil }))
	lp := filePlanOK(t, lieFiles, fileops.Request{Op: fileops.OpTrash, Sources: []string{lieSrc}})
	lc := confirmFilePlan(t, lp)
	lid := submitFileIntent(t, lier, "trash-lie", command.IDFileDelete, lp, lc)
	lview := awaitTerminal(t, lier, lid)
	if lview.State != task.Failed || lview.FileResult == nil || lview.FileResult.Error == nil || lview.FileResult.Error.Code != FileErrorTrashFailed {
		t.Fatalf("lying trash view = %+v", lview)
	}
	if got := mustRead(t, lieSrc); got != "still" {
		t.Fatalf("lying trash changed source: %q", got)
	}
}

func TestFileCancelPartialAndQueuedCancel(t *testing.T) {
	base := t.TempDir()
	trash := &gatedTrash{
		bucket:    filepath.Join(base, "bucket"),
		blockPath: filepath.Join(base, "cancel", "a.txt"),
		moveFirst: true,
		started:   make(chan string, 1),
		release:   make(chan struct{}),
	}
	svc, files := newFileTaskService(t, trash)
	dir := filepath.Join(base, "cancel")
	a := filepath.Join(dir, "a.txt")
	b := filepath.Join(dir, "b.txt")
	mustWrite(t, a, "A")
	mustWrite(t, b, "B")

	p := filePlanOK(t, files, fileops.Request{Op: fileops.OpTrash, Sources: []string{a, b}})
	c := confirmFilePlan(t, p)
	sub := svc.Subscribe()
	defer sub.Close()
	views, err := svc.SubmitFileBatch([]FileIntent{{BatchID: "cancel-batch", CommandID: command.IDFileDelete, Plan: p, Confirmation: c}})
	if err != nil {
		t.Fatalf("SubmitFileBatch: %v", err)
	}
	id := views[0].ID
	select {
	case <-trash.started:
	case <-time.After(5 * time.Second):
		t.Fatal("trash adapter was not called")
	}
	// While the first item is held in the adapter, a synchronous file progress
	// event must be observable.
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
			t.Fatal("no fileops progress event was published while the first item was held")
		}
	}
	if err := svc.Cancel(id); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	close(trash.release)
	view, _ := awaitTerminalEvent(t, svc, sub, id)
	if view.State != task.Cancelled {
		t.Fatalf("state = %s, want cancelled; fileResult=%+v", view.State, view.FileResult)
	}
	fr := view.FileResult
	if fr == nil || !fr.Canceled || fr.Error != nil {
		t.Fatalf("cancelled file result = %+v", fr)
	}
	if fr.Counts.Done != 1 || fr.Counts.Canceled != 1 || fr.Counts.Failed != 0 {
		t.Fatalf("cancelled counts = %+v", fr.Counts)
	}
	if len(fr.Items) != 2 || fr.Items[0].Status != fileops.StatusDone || fr.Items[1].Status != fileops.StatusCanceled {
		t.Fatalf("cancelled items = %+v", fr.Items)
	}
	if fr.Items[0].Removed.Files != 1 {
		t.Fatalf("first cancelled item removed = %+v", fr.Items[0].Removed)
	}
	if len(fr.Artifacts) != 0 {
		t.Fatalf("trash artifacts = %v, want empty", fr.Artifacts)
	}
	mustNotExist(t, a)
	if got := mustRead(t, b); got != "B" {
		t.Fatalf("second source changed to %q", got)
	}
	if calls := trash.callList(); len(calls) != 1 || calls[0] != a {
		t.Fatalf("trash calls = %v, want only [%s]", calls, a)
	}

	// A queued file task cancelled before start becomes Cancelled with a typed
	// empty FileResult and never writes.
	lockTrash := &gatedTrash{
		bucket:    filepath.Join(base, "bucket2"),
		blockPath: filepath.Join(base, "queued", "hold.txt"),
		started:   make(chan string, 1),
		release:   make(chan struct{}),
	}
	svc2, files2 := newFileTaskService(t, lockTrash)
	qdir := filepath.Join(base, "queued")
	hold := filepath.Join(qdir, "hold.txt")
	mustWrite(t, hold, "HOLD")
	t1 := filePlanOK(t, files2, fileops.Request{Op: fileops.OpTrash, Sources: []string{hold}})
	t1id := submitFileIntent(t, svc2, "queued-1", command.IDFileDelete, t1, confirmFilePlan(t, t1))
	select {
	case <-lockTrash.started:
	case <-time.After(5 * time.Second):
		t.Fatal("blocking trash task did not start")
	}
	createReq := fileops.Request{Op: fileops.OpCreateFile, TargetDir: qdir, Name: "new.txt"}
	p2 := filePlanOK(t, files2, createReq)
	c2 := confirmFilePlan(t, p2)
	views2, err := svc2.SubmitFileBatch([]FileIntent{{BatchID: "queued-2", CommandID: command.IDFileCreateFile, Plan: p2, Confirmation: c2}})
	if err != nil {
		t.Fatalf("SubmitFileBatch queued: %v", err)
	}
	t2id := views2[0].ID
	awaitView(t, svc2, t2id, func(v TaskView) bool { return v.State == task.Queued })
	if err := svc2.Cancel(t2id); err != nil {
		t.Fatalf("Cancel queued: %v", err)
	}
	t2view := awaitTerminal(t, svc2, t2id)
	if t2view.State != task.Cancelled || t2view.FileResult == nil {
		t.Fatalf("queued cancel view = %+v", t2view)
	}
	if t2view.FileResult.Op != fileops.OpCreateFile || !t2view.FileResult.Canceled || t2view.FileResult.Error != nil {
		t.Fatalf("queued cancel result = %+v", t2view.FileResult)
	}
	if len(t2view.FileResult.Items) != 0 || t2view.FileResult.Counts != (FileCounts{}) || len(t2view.FileResult.Artifacts) != 0 {
		t.Fatalf("queued cancel items/counts/artifacts = %+v", t2view.FileResult)
	}
	mustNotExist(t, filepath.Join(qdir, "new.txt"))
	if tv := findView(svc2, t1id); tv == nil || tv.State != task.Running {
		t.Fatalf("blocking task state = %+v, want running", tv)
	}
	close(lockTrash.release)
	t1view := awaitTerminal(t, svc2, t1id)
	if t1view.State != task.Completed || t1view.FileResult == nil || t1view.FileResult.Error != nil {
		t.Fatalf("blocking trash view = %+v", t1view)
	}
	mustNotExist(t, hold)
}

func TestFilePathLocksSerializeAncestorAndAllowDisjoint(t *testing.T) {
	base := t.TempDir()
	blockPath := filepath.Join(base, "dirA", "v1.txt")
	trash := &gatedTrash{
		bucket:    filepath.Join(base, "bucket"),
		blockPath: blockPath,
		started:   make(chan string, 1),
		release:   make(chan struct{}),
	}
	svc, files := newFileTaskService(t, trash)
	dirA := filepath.Join(base, "dirA")
	dirASub := filepath.Join(dirA, "sub")
	dirB := filepath.Join(base, "dirB")
	v1 := blockPath
	x := filepath.Join(dirASub, "x.txt")
	y := filepath.Join(dirB, "y.txt")
	mustWrite(t, v1, "v1")
	mustWrite(t, x, "x")
	mustWrite(t, y, "y")

	p1 := filePlanOK(t, files, fileops.Request{Op: fileops.OpTrash, Sources: []string{v1}})
	id1 := submitFileIntent(t, svc, "lock-1", command.IDFileDelete, p1, confirmFilePlan(t, p1))
	select {
	case <-trash.started:
	case <-time.After(5 * time.Second):
		t.Fatal("first trash task did not start")
	}
	// dirA/sub is a descendant of dirA, so its task must wait.
	p2 := filePlanOK(t, files, fileops.Request{Op: fileops.OpTrash, Sources: []string{x}})
	id2 := submitFileIntent(t, svc, "lock-2", command.IDFileDelete, p2, confirmFilePlan(t, p2))
	awaitView(t, svc, id2, func(v TaskView) bool { return v.State == task.Queued })
	// dirB is disjoint, so its task runs while dirA is still held.
	p3 := filePlanOK(t, files, fileops.Request{Op: fileops.OpTrash, Sources: []string{y}})
	id3 := submitFileIntent(t, svc, "lock-3", command.IDFileDelete, p3, confirmFilePlan(t, p3))
	v3 := awaitTerminal(t, svc, id3)
	if v3.State != task.Completed || v3.FileResult == nil || v3.FileResult.Error != nil {
		t.Fatalf("disjoint trash view = %+v", v3)
	}
	mustNotExist(t, y)
	if calls := trash.callList(); len(calls) != 2 || calls[0] != v1 || calls[1] != y {
		t.Fatalf("trash calls while first task held = %v, want [%s %s]", calls, v1, y)
	}
	if v2 := findView(svc, id2); v2 == nil || v2.State != task.Queued {
		t.Fatalf("descendant task state while ancestor held = %+v, want queued", v2)
	}
	close(trash.release)
	v1view := awaitTerminal(t, svc, id1)
	if v1view.State != task.Completed || v1view.FileResult == nil || v1view.FileResult.Error != nil {
		t.Fatalf("first trash view = %+v", v1view)
	}
	v2view := awaitTerminal(t, svc, id2)
	if v2view.State != task.Completed || v2view.FileResult == nil || v2view.FileResult.Error != nil {
		t.Fatalf("descendant trash view = %+v", v2view)
	}
	mustNotExist(t, v1)
	mustNotExist(t, x)
}

func TestFileBatchKindIsolationKeepsArchiveBatchIntact(t *testing.T) {
	base := t.TempDir()
	blockPath := filepath.Join(base, "mix", "v.txt")
	trash := &gatedTrash{
		bucket:    filepath.Join(base, "bucket"),
		blockPath: blockPath,
		started:   make(chan string, 1),
		release:   make(chan struct{}),
	}
	svc, files := newFileTaskService(t, trash)
	mustWrite(t, blockPath, "v")
	fp := filePlanOK(t, files, fileops.Request{Op: fileops.OpTrash, Sources: []string{blockPath}})
	fileID := submitFileIntent(t, svc, "mixed-batch", command.IDFileDelete, fp, confirmFilePlan(t, fp))
	select {
	case <-trash.started:
	case <-time.After(5 * time.Second):
		t.Fatal("file task did not start")
	}
	cred := NewBatchCredential([]byte("cred"))
	defer cred.Destroy()
	root := t.TempDir()
	if _, err := svc.Submit(testIntent(t, "a", "mixed-batch", root, "a.7z", command.IDArchiveCreate7z, nil), SubmitOptions{Credential: cred}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("archive submit into live file batch error = %v, want ErrInvalidIntent", err)
	}
	if cred.IsDestroyed() {
		t.Fatal("rejected mixed submit destroyed the credential")
	}
	if n := len(svc.Tasks()); n != 1 {
		t.Fatalf("tasks after rejected mixed submit = %d, want 1", n)
	}
	close(trash.release)
	if v := awaitTerminal(t, svc, fileID); v.State != task.Completed {
		t.Fatalf("file task state = %s, want completed", v.State)
	}

	// Reverse: an active archive batch with a credential and a share follow-up
	// rejects a file intent with the same batch id; neither the credential nor
	// the share runs before the archive task ends.
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	engine := &fakeEngine{run: func(ctx context.Context, plan archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
		started <- struct{}{}
		select {
		case <-release:
			return archive.RunResult{Status: archive.RunCompleted, Files: 1, Artifacts: []string{filepath.Join(plan.Target.Root, plan.Target.Name)}}, nil
		case <-ctx.Done():
			return archive.RunResult{Status: archive.RunCancelled}, nil
		}
	}}
	var shareMu sync.Mutex
	shareCalls := 0
	svc2, err := New(Options{
		Engine:  engine,
		Share:   func([]string, string) error { shareMu.Lock(); shareCalls++; shareMu.Unlock(); return nil },
		FileOps: fileops.New(fileops.Config{}),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = svc2.Close() }()
	archRoot := t.TempDir()
	if _, err := svc2.Submit(testIntent(t, "a", "archive-batch", archRoot, "a.7z", command.IDArchiveCreate7zAndShare, shareFollowUps(t)), SubmitOptions{Credential: cred}); err != nil {
		t.Fatalf("archive Submit: %v", err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("archive task did not start")
	}
	mixedFile := filePlanOK(t, files, fileops.Request{Op: fileops.OpCreateDir, TargetDir: base, Name: "nope"})
	if _, err := svc2.SubmitFileBatch([]FileIntent{{BatchID: "archive-batch", CommandID: command.IDFileCreateFolder, Plan: mixedFile, Confirmation: confirmFilePlan(t, mixedFile)}}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("file submit into live archive batch error = %v, want ErrInvalidIntent", err)
	}
	if cred.IsDestroyed() {
		t.Fatal("rejected file submit destroyed the archive batch credential")
	}
	shareMu.Lock()
	gotShare := shareCalls
	shareMu.Unlock()
	if gotShare != 0 {
		t.Fatalf("share ran before the archive batch ended: %d", gotShare)
	}
	if n := len(svc2.Tasks()); n != 1 {
		t.Fatalf("tasks after rejected file submit = %d, want 1", n)
	}
	mustNotExist(t, filepath.Join(base, "nope"))
	close(release)
	views := svc2.Tasks()
	if len(views) != 1 {
		t.Fatalf("archive tasks = %d", len(views))
	}
	av := awaitTerminal(t, svc2, views[0].ID)
	if av.State != task.Completed {
		t.Fatalf("archive state = %s, want completed", av.State)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if cur := findView(svc2, views[0].ID); cur != nil && cur.FollowUp != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("archive follow-up did not finish")
		}
		time.Sleep(time.Millisecond)
	}
	shareMu.Lock()
	gotShare = shareCalls
	shareMu.Unlock()
	if gotShare != 1 {
		t.Fatalf("share calls = %d, want 1", gotShare)
	}
	if !cred.IsDestroyed() {
		t.Fatal("archive batch credential was not destroyed after the batch ended")
	}
}
