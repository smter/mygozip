package appui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/platform"
	"mygozip/internal/task"
)

// fileOpsGates is the production profile plus the independently verified
// FileOps gate. Tests never touch the real user data directory: settings stay
// in memory and MYGOZIP_USER_DATA_DIR points at a private temp tree.
func fileOpsGates() archive.StageGates {
	g := productionGates()
	g[archive.GateFileOps] = true
	return g
}

func fileOpsPrivateEnv(t *testing.T) {
	t.Helper()
	t.Setenv("MYGOZIP_USER_DATA_DIR", t.TempDir())
}

// disableAutoRefresh keeps these tests deterministic: the auto-refresh timer
// is covered by its own tests, and file operations still refresh on demand.
// It also prevents a silent background reload from replacing a selection the
// test made between frames.
func disableAutoRefresh(h *testHarness) {
	h.ctrl.autoRefresh.Set(false)
	h.ctrl.stopAutoRefresh()
	h.tt.Frame()
}

func waitFileTasks(t *testing.T, h *testHarness, n int) []app.TaskView {
	t.Helper()
	var list []app.TaskView
	h.waitFor(fmt.Sprintf("%d terminal file tasks", n), func() bool {
		list = h.tasks()
		if len(list) < n {
			return false
		}
		for _, v := range list {
			if !v.State.IsTerminal() {
				return false
			}
		}
		return true
	})
	return list
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// replaceField focuses a text field and replaces its whole value, including a
// prefilled default such as a rename name.
func (h *testHarness) replaceField(label, text string) {
	h.t.Helper()
	info, ok := h.tt.AccessByRole(ui.RoleTextField, label)
	if !ok {
		h.t.Fatalf("no text field named %q (texts=%q)", label, h.tt.Texts())
	}
	h.tt.ClickAt(ui.Point{X: info.Bounds.X + info.Bounds.W/2, Y: info.Bounds.Y + info.Bounds.H/2})
	h.tt.Key(ui.Super, ui.KeyA)
	h.tt.Type(text)
	h.tt.Frame()
}

func (h *testHarness) deselectAll() {
	h.t.Helper()
	if h.ctrl.activePane().sel.Len() > 0 {
		h.ctrl.perform(command.IDEditDeselectAll, command.Params{})
		h.waitFor("selection cleared", func() bool { return h.ctrl.activePane().sel.Len() == 0 })
	}
}

// selectActiveRows selects the named entries in the active panel directly from
// its snapshot, avoiding ambiguous row clicks when both panels show the same
// file names. Real row clicks are covered by the pre-existing UI tests.
func selectActiveRows(t *testing.T, h *testHarness, names ...string) {
	t.Helper()
	p := h.ctrl.activePane()
	h.waitFor("pane idle before selection", func() bool {
		snap := p.snapPeek()
		return !snap.Loading && !p.loadAuto
	})
	p.sel.Clear()
	want := make(map[string]bool, len(names))
	for _, n := range names {
		want[n] = true
	}
	found := 0
	for _, it := range p.snapPeek().Entries {
		if want[it.Name] {
			p.sel.Add(it.Key)
			found++
		}
	}
	if found != len(names) {
		t.Fatalf("selected %d of %d rows %v in %s; entries=%d", found, len(names), names, p.snapPeek().Loc.fsPath, len(p.snapPeek().Entries))
	}
	h.tt.Frame()
}

func dualTo(t *testing.T, h *testHarness, dest string) {
	t.Helper()
	h.ctrl.dual.Set(true)
	h.tt.Frame()
	other := h.ctrl.panes[1]
	h.ctrl.beginLoad(other, fsLocation(dest), loadPush)
	h.waitFor("second panel loaded", func() bool {
		snap := other.snapPeek()
		return snap.Loaded && !snap.Loading && snap.Loc.kind == locFS && snap.Loc.fsPath == dest
	})
	h.ctrl.setActive(0)
	h.tt.Frame()
}

func findTask(list []app.TaskView, id string) app.TaskView {
	for _, v := range list {
		if v.ID == id {
			return v
		}
	}
	return app.TaskView{}
}

func TestFileOpsGateHonestyAndUnimplementedDisabled(t *testing.T) {
	fileOpsPrivateEnv(t)
	dir := t.TempDir()
	writeFile(t, dir, "a.txt", "alpha")
	h := newHarness(t, []string{dir}, fileOpsGates(), true, nil)
	disableAutoRefresh(h)
	h.waitText("a.txt")
	selectActiveRows(t, h, "a.txt")
	p := h.ctrl.activePane()
	for _, id := range []command.ID{
		command.IDFileRename, command.IDFileCopyTo, command.IDFileMoveTo,
		command.IDFileDelete, command.IDFileDeletePermanent,
	} {
		if !h.ctrl.cmdEnabled(p, id, command.Params{}) {
			t.Errorf("%s is not enabled with the FileOps gate and one selected file", id)
		}
	}
	h.deselectAll()
	for _, id := range []command.ID{command.IDFileCreateFolder, command.IDFileCreateFile} {
		if !h.ctrl.cmdEnabled(p, id, command.Params{}) {
			t.Errorf("%s is not enabled in a filesystem folder without a selection", id)
		}
	}
	selectActiveRows(t, h, "a.txt")
	// The UI has no handler for properties in this build: the catalog may
	// report it available under the gate, but the UI must keep it disabled
	// with a reason rather than offer a command that only alerts "not
	// implemented".
	if h.ctrl.cmdEnabled(p, command.IDFileProperties, command.Params{}) {
		t.Errorf("file.properties is advertised as enabled without a handler")
	}
	inv, err := h.ctrl.resolveFileUIAware(p, command.IDFileProperties, command.Params{}, h.ctrl.baseOptions())
	if err != nil || inv.Availability.Available || inv.Availability.Reason != command.ReasonStageDeferred {
		t.Errorf("file.properties availability = %+v, err=%v; want unavailable stageDeferred", inv.Availability, err)
	}
	node := h.ctrl.menuCmd(p, command.IDFileProperties, command.Params{}, "")
	if !node.Present || node.Enabled || !strings.Contains(node.Label, "—") {
		t.Errorf("file.properties menu = present=%v enabled=%v label=%q; want present, disabled, reason", node.Present, node.Enabled, node.Label)
	}
	h.ctrl.perform(command.IDFileProperties, command.Params{})
	h.waitFor("honest disabled alert", func() bool { return h.tt.HasText("Not provided at this stage") })
	if h.tt.HasText("has not implemented") {
		t.Errorf("unimplemented file command fell through to the not-implemented alert")
	}
	h.assertUIOK()

	// The same catalog with the gate off keeps every file command disabled.
	h2 := newHarness(t, []string{dir}, productionGates(), true, nil)
	disableAutoRefresh(h2)
	h2.waitText("a.txt")
	h2.click("a.txt")
	if h2.ctrl.cmdEnabled(h2.ctrl.activePane(), command.IDFileCopyTo, command.Params{}) {
		t.Errorf("file.copyTo enabled without the FileOps gate")
	}
	h2.assertUIOK()
}

func TestFileOpsCreateFolderFileRenameReal(t *testing.T) {
	fileOpsPrivateEnv(t)
	dir := t.TempDir()
	writeFile(t, dir, "orig.txt", "hello-rename")
	h := newHarness(t, []string{dir}, fileOpsGates(), true, nil)
	disableAutoRefresh(h)
	h.waitText("orig.txt")

	// Create folder through the real dialog and real fileops service.
	h.ctrl.perform(command.IDFileCreateFolder, command.Params{})
	h.waitText("New folder")
	h.replaceField("Name", "created-dir")
	h.click("Create folder")
	createdDir := filepath.Join(dir, "created-dir")
	h.waitFor("created folder", func() bool {
		info, err := os.Stat(createdDir)
		return err == nil && info.IsDir()
	})
	list := waitFileTasks(t, h, 1)
	v := findTask(list, list[0].ID)
	if v.CommandID != command.IDFileCreateFolder || v.FileResult == nil || v.Result != nil || v.Error != nil {
		t.Fatalf("create-folder task = %+v, want FileResult only", v)
	}
	if v.FileResult.Counts.Done != 1 || len(v.FileResult.Artifacts) != 1 || v.FileResult.Artifacts[0] != createdDir {
		t.Errorf("create-folder result = %+v, artifacts=%v; want Done 1 and artifact %s", v.FileResult.Counts, v.FileResult.Artifacts, createdDir)
	}
	h.waitText("Done 1")
	if h.tt.HasText("System Share…") {
		t.Errorf("a file task shows a share action; file commands have no share follow-up")
	}
	h.ctrl.perform(command.IDViewRefresh, command.Params{})
	h.waitFor("file table refreshed", func() bool { return h.tt.HasText("created-dir") })
	// Reveal uses the real artifacts, not an invented path.
	h.click("Reveal in folder")
	h.waitFor("reveal call", func() bool {
		h.plat.mu.Lock()
		defer h.plat.mu.Unlock()
		return len(h.plat.reveals) == 1 && h.plat.reveals[0] == createdDir
	})

	// Create a zero-byte file.
	h.ctrl.perform(command.IDFileCreateFile, command.Params{})
	h.waitText("New file")
	h.replaceField("Name", "empty.bin")
	h.click("Create file")
	emptyPath := filepath.Join(dir, "empty.bin")
	h.waitFor("created file", func() bool {
		info, err := os.Stat(emptyPath)
		return err == nil && info.Mode().IsRegular() && info.Size() == 0
	})
	list = waitFileTasks(t, h, 2)
	var fileTask app.TaskView
	for _, tv := range list {
		if tv.CommandID == command.IDFileCreateFile {
			fileTask = tv
		}
	}
	if fileTask.FileResult == nil || fileTask.FileResult.Counts.Done != 1 || len(fileTask.FileResult.Artifacts) != 1 || fileTask.FileResult.Artifacts[0] != emptyPath {
		t.Errorf("create-file task = %+v", fileTask.FileResult)
	}
	h.ctrl.perform(command.IDViewRefresh, command.Params{})
	h.waitFor("empty file row", func() bool { return h.tt.HasText("empty.bin") })

	// Rename with a prefilled current name.
	selectActiveRows(t, h, "orig.txt")
	h.ctrl.perform(command.IDFileRename, command.Params{})
	h.waitText("Rename item")
	h.replaceField("New name", "renamed.txt")
	h.click("Rename")
	renamed := filepath.Join(dir, "renamed.txt")
	h.waitFor("renamed file", func() bool {
		_, errOld := os.Stat(filepath.Join(dir, "orig.txt"))
		info, errNew := os.Stat(renamed)
		return os.IsNotExist(errOld) && errNew == nil && info.Mode().IsRegular()
	})
	if got := readText(t, renamed); got != "hello-rename" {
		t.Errorf("renamed content = %q", got)
	}
	list = waitFileTasks(t, h, 3)
	var renameTask app.TaskView
	for _, tv := range list {
		if tv.CommandID == command.IDFileRename {
			renameTask = tv
		}
	}
	if renameTask.FileResult == nil || renameTask.FileResult.Counts.Done != 1 || len(renameTask.FileResult.Artifacts) != 1 || renameTask.FileResult.Artifacts[0] != renamed {
		t.Errorf("rename task = %+v", renameTask.FileResult)
	}
	h.ctrl.perform(command.IDViewRefresh, command.Params{})
	h.waitFor("renamed row", func() bool { return h.tt.HasText("renamed.txt") })

	// Invalid names are rejected inline without creating a task.
	h.ctrl.perform(command.IDFileCreateFolder, command.Params{})
	h.waitText("New folder")
	h.replaceField("Name", "bad/name")
	h.click("Create folder")
	h.waitFor("invalid name error", func() bool { return h.tt.HasText("Enter a single name") })
	if n := len(h.tasks()); n != 3 {
		t.Errorf("invalid name submitted a task: tasks=%d", n)
	}
	h.click("Cancel")
	h.assertUIOK()
}

func TestFileOpsCopyMoveDualTargetAndRevealReal(t *testing.T) {
	fileOpsPrivateEnv(t)
	base := t.TempDir()
	src := filepath.Join(base, "src")
	dest := filepath.Join(base, "dest")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, src, "a.txt", "A-content")
	writeFile(t, src, "b.txt", "B-content")
	writeFile(t, src, "m.txt", "M-content")
	writeFile(t, dest, "keep.txt", "keep")
	h := newHarness(t, []string{src}, fileOpsGates(), true, nil)
	disableAutoRefresh(h)
	h.waitText("a.txt")
	h.waitText("b.txt")
	h.waitText("m.txt")
	dualTo(t, h, dest)

	selectActiveRows(t, h, "a.txt", "b.txt")
	h.ctrl.perform(command.IDFileCopyTo, command.Params{})
	h.waitText("Copy to folder")
	st := h.ctrl.fileOpState()
	if st.targetForm == nil || st.targetForm.target.Peek() != dest {
		t.Fatalf("two-panel default target = %q, want other panel %q", st.targetForm.target.Peek(), dest)
	}
	h.waitText("Use Panel B folder")
	h.waitText("default target")
	h.click("Copy")
	h.waitFor("copied files", func() bool {
		return readFileOK(filepath.Join(dest, "a.txt"), "A-content") && readFileOK(filepath.Join(dest, "b.txt"), "B-content")
	})
	h.waitFor("source kept", func() bool {
		return readFileOK(filepath.Join(src, "a.txt"), "A-content") && readFileOK(filepath.Join(src, "b.txt"), "B-content")
	})
	list := waitFileTasks(t, h, 1)
	v := list[0]
	if v.CommandID != command.IDFileCopyTo || v.FileResult == nil || v.FileResult.Counts.Done != 2 {
		t.Fatalf("copy task = %+v", v)
	}
	if len(v.FileResult.Artifacts) != 2 {
		t.Errorf("copy artifacts = %v, want 2", v.FileResult.Artifacts)
	}
	for _, art := range v.FileResult.Artifacts {
		if !strings.HasPrefix(art, dest+string(filepath.Separator)) {
			t.Errorf("artifact %q is not in target dir %s", art, dest)
		}
	}
	h.click("Reveal in folder")
	h.waitFor("reveal call", func() bool {
		h.plat.mu.Lock()
		defer h.plat.mu.Unlock()
		return len(h.plat.reveals) == 1 && h.plat.reveals[0] == v.FileResult.Artifacts[0]
	})

	// Move a non-conflicting file to the other panel target.
	h.deselectAll()
	selectActiveRows(t, h, "m.txt")
	h.ctrl.perform(command.IDFileMoveTo, command.Params{})
	h.waitText("Move to folder")
	h.click("Move")
	h.waitFor("moved file", func() bool {
		_, errSrc := os.Stat(filepath.Join(src, "m.txt"))
		return os.IsNotExist(errSrc) && readFileOK(filepath.Join(dest, "m.txt"), "M-content")
	})
	list = waitFileTasks(t, h, 2)
	var moveTask app.TaskView
	for _, tv := range list {
		if tv.CommandID == command.IDFileMoveTo {
			moveTask = tv
		}
	}
	if moveTask.FileResult == nil || moveTask.FileResult.Counts.Done != 1 {
		t.Fatalf("move task = %+v", moveTask)
	}
	if len(moveTask.FileResult.Artifacts) != 1 || moveTask.FileResult.Artifacts[0] != filepath.Join(dest, "m.txt") {
		t.Errorf("move artifacts = %v", moveTask.FileResult.Artifacts)
	}
	h.assertUIOK()
}

func readFileOK(path, want string) bool {
	data, err := os.ReadFile(path)
	return err == nil && string(data) == want
}

func TestFileOpsConflictReplaceSkipMixedReal(t *testing.T) {
	fileOpsPrivateEnv(t)
	base := t.TempDir()
	src := filepath.Join(base, "src")
	dest := filepath.Join(base, "dest")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, src, "c1.txt", "new1")
	writeFile(t, src, "c2.txt", "new2")
	writeFile(t, src, "safe.txt", "safe")
	writeFile(t, dest, "c1.txt", "old1")
	writeFile(t, dest, "c2.txt", "old2")
	h := newHarness(t, []string{src}, fileOpsGates(), true, nil)
	disableAutoRefresh(h)
	h.waitText("c1.txt")
	h.waitText("safe.txt")
	dualTo(t, h, dest)

	// Mixed per-item Replace/Skip splits into two plans with the same batch.
	selectActiveRows(t, h, "c1.txt", "c2.txt")
	h.ctrl.perform(command.IDFileCopyTo, command.Params{})
	h.waitText("Copy to folder")
	h.click("Copy")
	h.waitText("Resolve conflicting targets")
	cf := h.ctrl.fileOpState().conflictForm
	if cf == nil || len(cf.conflicts) != 2 {
		t.Fatalf("conflict form = %+v", cf)
	}
	h.waitText("Replace \"c1.txt\"")
	h.waitText("Replace \"c2.txt\"")
	h.click("Replace \"c1.txt\"")
	h.click("Apply")
	h.waitFor("mixed result", func() bool {
		return readFileOK(filepath.Join(dest, "c1.txt"), "new1") && readFileOK(filepath.Join(dest, "c2.txt"), "old2")
	})
	list := waitFileTasks(t, h, 2)
	if len(list) != 2 {
		t.Fatalf("mixed copy tasks = %d, want 2 plans in one batch", len(list))
	}
	if list[0].BatchID != list[1].BatchID || list[0].BatchID == "" {
		t.Errorf("mixed plans batch ids = %q/%q, want same non-empty batch", list[0].BatchID, list[1].BatchID)
	}
	doneSeen, skippedSeen := false, false
	for _, v := range list {
		if v.CommandID != command.IDFileCopyTo || v.FileResult == nil {
			t.Errorf("mixed task = %+v", v)
			continue
		}
		switch {
		case v.FileResult.Counts.Done == 1:
			doneSeen = true
			if len(v.FileResult.Artifacts) != 1 || v.FileResult.Artifacts[0] != filepath.Join(dest, "c1.txt") {
				t.Errorf("replace artifacts = %v", v.FileResult.Artifacts)
			}
		case v.FileResult.Counts.Skipped == 1:
			skippedSeen = true
			if len(v.FileResult.Artifacts) != 0 {
				t.Errorf("skip artifacts = %v, want none", v.FileResult.Artifacts)
			}
		}
		if v.FileResult.Error != nil {
			t.Errorf("mixed task error = %+v", v.FileResult.Error)
		}
	}
	if !doneSeen || !skippedSeen {
		t.Errorf("mixed counts done=%v skipped=%v; want one of each", doneSeen, skippedSeen)
	}
	h.waitText("Done 1")
	h.waitText("Skipped 1")

	// Clear the finished tasks, then Skip all conflicts while copying a
	// non-conflicting file in the same single intent.
	h.ctrl.perform(command.IDTaskClearFinished, command.Params{})
	h.waitFor("tasks cleared", func() bool { return len(h.tasks()) == 0 })
	h.deselectAll()
	selectActiveRows(t, h, "c2.txt", "safe.txt")
	h.ctrl.perform(command.IDFileCopyTo, command.Params{})
	h.waitText("Copy to folder")
	h.click("Copy")
	h.waitText("Resolve conflicting targets")
	h.waitText("Replace \"c2.txt\"")
	h.click("Apply") // default: unchecked = skip c2, copy safe
	h.waitFor("skip result", func() bool {
		return readFileOK(filepath.Join(dest, "c2.txt"), "old2") && readFileOK(filepath.Join(dest, "safe.txt"), "safe")
	})
	list = waitFileTasks(t, h, 1)
	if len(list) != 1 || list[0].FileResult == nil {
		t.Fatalf("skip-all tasks = %+v", list)
	}
	if c := list[0].FileResult.Counts; c.Done != 1 || c.Skipped != 1 {
		t.Errorf("skip-all counts = %+v, want Done 1 Skipped 1", c)
	}

	// Clear again, then an explicit Replace of one target.
	h.ctrl.perform(command.IDTaskClearFinished, command.Params{})
	h.waitFor("tasks cleared again", func() bool { return len(h.tasks()) == 0 })
	h.deselectAll()
	selectActiveRows(t, h, "c2.txt")
	h.ctrl.perform(command.IDFileCopyTo, command.Params{})
	h.waitText("Copy to folder")
	h.click("Copy")
	h.waitText("Resolve conflicting targets")
	h.click("Replace \"c2.txt\"")
	h.click("Apply")
	h.waitFor("replace result", func() bool { return readFileOK(filepath.Join(dest, "c2.txt"), "new2") })
	list = waitFileTasks(t, h, 1)
	if len(list) != 1 || list[0].FileResult == nil || list[0].FileResult.Counts.Done != 1 || len(list[0].FileResult.Artifacts) != 1 {
		t.Fatalf("replace task = %+v", list)
	}
	if got := list[0].FileResult.Artifacts[0]; got != filepath.Join(dest, "c2.txt") {
		t.Errorf("replace artifact = %q", got)
	}

	// A directory target cannot be replaced: the checkbox stays disabled and
	// skip leaves the existing directory (and its contents) untouched.
	h.ctrl.perform(command.IDTaskClearFinished, command.Params{})
	h.waitFor("tasks cleared for dir conflict", func() bool { return len(h.tasks()) == 0 })
	if err := os.MkdirAll(filepath.Join(src, "dirTarget"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, src, "dirTarget/new-inner.txt", "new")
	if err := os.MkdirAll(filepath.Join(dest, "dirTarget"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dest, "dirTarget/old-inner.txt", "old")
	h.ctrl.perform(command.IDViewRefresh, command.Params{})
	h.waitText("dirTarget")
	selectActiveRows(t, h, "dirTarget")
	h.ctrl.perform(command.IDFileCopyTo, command.Params{})
	h.waitText("Copy to folder")
	h.click("Copy")
	h.waitText("Resolve conflicting targets")
	h.waitText("cannot be replaced")
	if info, ok := h.tt.AccessByRole(ui.RoleCheckBox, "Replace \"dirTarget\""); !ok || !info.Disabled {
		t.Errorf("non-replaceable directory conflict checkbox = ok:%v disabled:%v, want disabled", ok, info.Disabled)
	}
	h.click("Apply")
	list = waitFileTasks(t, h, 1)
	if len(list) != 1 || list[0].FileResult == nil || list[0].FileResult.Counts.Skipped != 1 || len(list[0].FileResult.Artifacts) != 0 {
		t.Errorf("directory skip task = %+v", list)
	}
	if readText(t, filepath.Join(dest, "dirTarget", "old-inner.txt")) != "old" || !fileExists(filepath.Join(src, "dirTarget", "new-inner.txt")) {
		t.Errorf("non-replaceable directory conflict modified a source or target")
	}
	h.assertUIOK()
}

func TestFileOpsCancelQueuedTask(t *testing.T) {
	fileOpsPrivateEnv(t)
	src := t.TempDir()
	big := filepath.Join(src, "big.bin")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(11))
	if _, err := io.CopyN(f, rng, 160<<20); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, []string{src}, fileOpsGates(), true, nil)
	disableAutoRefresh(h)
	h.waitText("big.bin")
	selectActiveRows(t, h, "big.bin")

	// Hold the source/target directory lock with a real archive create, then
	// queue a file operation on the same directory and cancel it while queued.
	h.openAddDialog()
	h.waitText("Add to archive")
	h.click("Compression level")
	h.click("Ultra (9)")
	h.click("Add")
	var archiveID string
	h.waitFor("archive task running", func() bool {
		for _, v := range h.tasks() {
			if v.FileResult == nil && v.State == task.Running {
				archiveID = v.ID
				return true
			}
		}
		return false
	})
	h.ctrl.perform(command.IDFileCreateFolder, command.Params{})
	h.waitText("New folder")
	h.replaceField("Name", "queued-dir")
	h.click("Create folder")
	var queuedID string
	h.waitFor("file task queued behind the archive task", func() bool {
		for _, v := range h.tasks() {
			if v.CommandID == command.IDFileCreateFolder {
				queuedID = v.ID
				if v.State == task.Queued {
					return true
				}
			}
		}
		return false
	})
	h.ctrl.cancelTask(queuedID)
	var cancelled app.TaskView
	h.waitFor("queued file task cancelled", func() bool {
		for _, v := range h.tasks() {
			if v.ID == queuedID {
				cancelled = v
				return v.State == task.Cancelled
			}
		}
		return false
	})
	if cancelled.FileResult == nil {
		t.Fatalf("cancelled queued file task has no FileResult: %+v", cancelled)
	}
	if cancelled.FileResult.Op != app.OpCreateDir || !cancelled.FileResult.Canceled {
		t.Errorf("cancelled file result = op:%v canceled:%v", cancelled.FileResult.Op, cancelled.FileResult.Canceled)
	}
	if c := cancelled.FileResult.Counts; c.Done != 0 || c.Skipped != 0 || c.Partial != 0 || c.Failed != 0 || c.Canceled != 0 {
		t.Errorf("queued-before-start cancellation counts = %+v, want zero", c)
	}
	if len(cancelled.FileResult.Artifacts) != 0 || cancelled.FileResult.Error != nil {
		t.Errorf("queued cancellation artifacts=%v error=%v, want none/nil", cancelled.FileResult.Artifacts, cancelled.FileResult.Error)
	}
	if fileExists(filepath.Join(src, "queued-dir")) {
		t.Errorf("cancelled queued create made the folder")
	}
	h.waitText("Cancelled")
	h.waitText("Partial output may remain")

	// Stop the archive task so the test leaves no running work.
	h.ctrl.cancelTask(archiveID)
	h.waitFor("archive task stopped", func() bool {
		for _, v := range h.tasks() {
			if v.ID == archiveID {
				return v.State.IsTerminal()
			}
		}
		return false
	})
	h.assertUIOK()
}

// TestFileOpsTaskCenterRendersFileProgressAndErrors injects TaskViews only to
// exercise the file-task rendering paths (running byte/entry/item progress and
// terminal counts/errors/Reveal); the file operations themselves are tested
// with the real service in the other tests.
func TestFileOpsTaskCenterRendersFileProgressAndErrors(t *testing.T) {
	fileOpsPrivateEnv(t)
	dir := t.TempDir()
	writeFile(t, dir, "a.txt", "a")
	h := newHarness(t, []string{dir}, fileOpsGates(), true, nil)
	disableAutoRefresh(h)
	h.waitText("a.txt")
	h.ctrl.taskOpen.Set(true)
	h.tt.Frame()
	h.ctrl.tasks.Set([]app.TaskView{{
		ID:        "synthetic-file-running",
		BatchID:   "ui-synthetic",
		CommandID: command.IDFileCopyTo,
		State:     task.Running,
		Progress: app.Progress{
			Phase: "running",
			Done:  2,
			Total: 5,
			File: &app.FileProgress{
				Phase:      app.FilePhaseCopy,
				BytesDone:  2048,
				BytesTotal: 8192,
				ItemIndex:  0,
				ItemCount:  2,
				Source:     filepath.Join(dir, "a.txt"),
				Target:     filepath.Join(dir, "out-a.txt"),
			},
		},
	}})
	h.waitFor("running file progress rendering", func() bool {
		return h.tt.HasText("Copying") && h.tt.HasText("2.0 KB / 8.0 KB") && h.tt.HasText("item 1/2") &&
			h.tt.HasText("40%") && h.tt.HasText("2 / 5") && h.tt.HasText("Running")
	})
	h.assertUIOK()

	artifact := filepath.Join(dir, "out-a.txt")
	h.ctrl.tasks.Set([]app.TaskView{{
		ID:        "synthetic-file-terminal",
		BatchID:   "ui-synthetic",
		CommandID: command.IDFileCopyTo,
		State:     task.CompletedWithFailures,
		FileResult: &app.FileResult{
			Counts:    app.FileCounts{Done: 1, Skipped: 1, Partial: 0, Failed: 1, Canceled: 0},
			Artifacts: []string{artifact},
			Error:     &app.FileError{Code: app.FileErrorTrashFailed, Message: "synthetic detail"},
		},
	}})
	h.waitFor("terminal file result rendering", func() bool {
		return h.tt.HasText("Done 1 · Skipped 1 · Partial 0 · Failed 1 · Canceled 0") &&
			h.tt.HasText("Moving to the Trash failed") &&
			h.tt.HasText("synthetic detail") &&
			h.tt.HasText("Artifacts: "+artifact) &&
			h.tt.HasText("Reveal in folder")
	})
	if h.tt.HasText("System Share…") {
		t.Errorf("terminal file task renders a Share action")
	}
	h.assertUIOK()
	h.ctrl.tasks.Set(nil)
	h.tt.Frame()
	h.assertUIOK()
}

func TestFileOpsArchiveEntriesNeverFilesystemTargets(t *testing.T) {
	fileOpsPrivateEnv(t)
	_, zipPath, _, _ := makeArchiveFixtures(t)
	before, err := os.Stat(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, []string{zipPath}, fileOpsGates(), true, nil)
	disableAutoRefresh(h)
	h.waitText("alpha.txt")
	h.click("alpha.txt")
	p := h.ctrl.activePane()
	if p.snapPeek().Loc.kind != locArchive {
		t.Fatalf("pane is not in an archive session: %+v", p.snapPeek().Loc)
	}
	if h.ctrl.cmdEnabled(p, command.IDFileDelete, command.Params{}) {
		t.Errorf("file.delete enabled for an archive entry")
	}
	h.ctrl.perform(command.IDFileDelete, command.Params{})
	h.waitFor("archive file command alert", func() bool {
		return h.ctrl.alert.Peek().Key == "reason.unavailable"
	})
	h.waitText("Not applicable to the current selection")
	if h.ctrl.fileOpState().deleteOpen.Peek() {
		t.Errorf("delete dialog opened for an archive entry")
	}
	// Even a direct start is guarded and never turns a virtual entry into an
	// absolute filesystem path.
	h.ctrl.clearAlert()
	h.ctrl.startFileOperation(p, command.IDFileDelete)
	if h.ctrl.fileOpState().deleteOpen.Peek() || h.ctrl.alert.Peek().Key != "reason.selection" {
		t.Errorf("direct startFileOperation on an archive entry was not refused")
	}
	if len(h.tasks()) != 0 {
		t.Errorf("archive entry command created tasks: %+v", h.tasks())
	}
	after, err := os.Stat(zipPath)
	if err != nil {
		t.Fatalf("archive disappeared: %v", err)
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("archive was modified by a rejected file command: before=%v after=%v", before, after)
	}
	h.assertUIOK()
}

// bucketPlatform fakes only the platform boundary: Trash moves the entry into
// a private bucket inside t.TempDir instead of the real OS trash. Tests using
// it never call the real trash and do not claim real system-trash success.
type bucketPlatform struct {
	mu       sync.Mutex
	bucket   string
	trashErr error
	trashed  []string
	reveals  []string
}

func (p *bucketPlatform) Share(files []platform.ShareFile, title string) error { return nil }

func (p *bucketPlatform) Reveal(path string) error {
	p.mu.Lock()
	p.reveals = append(p.reveals, path)
	p.mu.Unlock()
	return nil
}

func (p *bucketPlatform) Trash(path string) error {
	p.mu.Lock()
	err := p.trashErr
	bucket := p.bucket
	p.mu.Unlock()
	if err != nil {
		return err
	}
	if err := os.Rename(path, filepath.Join(bucket, filepath.Base(path))); err != nil {
		return err
	}
	p.mu.Lock()
	p.trashed = append(p.trashed, path)
	p.mu.Unlock()
	return nil
}

func (p *bucketPlatform) OpenExternal(path string) error { return nil }

func newBucketHarness(t *testing.T, initial []string) (*testHarness, *bucketPlatform) {
	t.Helper()
	worker, moduleDir := locateTestWorker(t)
	ctx := context.Background()
	gates := fileOpsGates()
	eng, err := enginehost.OpenEngine(ctx, enginehost.EngineOptions{WorkerPath: worker, ModuleDir: moduleDir, Gates: gates})
	if err != nil {
		t.Fatalf("OpenEngine(%s): %v", worker, err)
	}
	bucket := filepath.Join(t.TempDir(), "bucket")
	if err := os.MkdirAll(bucket, 0o700); err != nil {
		_ = eng.Close()
		t.Fatal(err)
	}
	plat := &bucketPlatform{bucket: bucket}
	svc, err := app.New(ctx, app.Options{Engine: eng, Platform: plat, Gates: gates, PlatformName: archive.PlatformMacOS})
	if err != nil {
		_ = eng.Close()
		t.Fatalf("app.New: %v", err)
	}
	opts := Options{
		Service:      svc,
		Version:      "0.1.0-test",
		BuildType:    "development",
		Platform:     "macOS",
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		InitialPaths: initial,
		PickOpen: func(o mygo.OpenDialogOptions) ([]string, error) {
			return nil, errors.New("test: native open dialog must not be called")
		},
		PickSave: func(o mygo.SaveDialogOptions) (string, error) {
			return "", errors.New("test: native save dialog must not be called")
		},
		Quit: func() {},
	}
	ctrl, err := New(opts)
	if err != nil {
		_ = svc.Close()
		_ = eng.Close()
		t.Fatalf("New: %v", err)
	}
	h := &testHarness{t: t, ctrl: ctrl, svc: svc, eng: eng, tt: ui.NewTester(ctrl.View(), 1180, 760)}
	if len(initial) > 0 {
		if info, err := os.Stat(initial[0]); err == nil && info.IsDir() {
			ctrl.panes[1].resetLocation(fsLocation(initial[0]), "")
		}
	}
	t.Cleanup(func() {
		ctrl.Close()
		_ = svc.Close()
		_ = eng.Close()
	})
	return h, plat
}

func TestFileOpsDeleteTrashPermanentBucketReal(t *testing.T) {
	fileOpsPrivateEnv(t)
	src := t.TempDir()
	writeFile(t, src, "one.txt", "one")
	writeFile(t, src, "two.txt", "two")
	writeFile(t, src, "perm.txt", "perm")
	h, plat := newBucketHarness(t, []string{src})
	disableAutoRefresh(h)
	h.waitText("one.txt")
	h.waitText("perm.txt")

	// Cancel in the confirm dialog moves nothing.
	selectActiveRows(t, h, "one.txt")
	h.ctrl.perform(command.IDFileDelete, command.Params{})
	h.waitText("Move items to Trash")
	h.click("Cancel")
	h.waitFor("dialog cancelled", func() bool { return !h.ctrl.fileOpState().deleteOpen.Peek() })
	if len(h.tasks()) != 0 || !fileExists(filepath.Join(src, "one.txt")) {
		t.Fatalf("cancel in delete dialog changed state")
	}

	// Trash a multi-selection: one intent, fake bucket only.
	h.deselectAll()
	selectActiveRows(t, h, "one.txt", "two.txt")
	h.ctrl.perform(command.IDFileDelete, command.Params{})
	h.waitText("Move items to Trash")
	h.click("Move to Trash")
	h.waitFor("trashed files", func() bool {
		_, errOne := os.Stat(filepath.Join(src, "one.txt"))
		_, errTwo := os.Stat(filepath.Join(src, "two.txt"))
		return os.IsNotExist(errOne) && os.IsNotExist(errTwo)
	})
	list := waitFileTasks(t, h, 1)
	if len(list) != 1 {
		t.Fatalf("multi-select trash tasks = %d, want 1", len(list))
	}
	v := list[0]
	if v.CommandID != command.IDFileDelete || v.FileResult == nil {
		t.Fatalf("trash task = %+v", v)
	}
	if v.FileResult.Counts.Done != 2 || len(v.FileResult.Artifacts) != 0 || v.FileResult.Error != nil {
		t.Errorf("trash result = %+v, artifacts=%v", v.FileResult.Counts, v.FileResult.Artifacts)
	}
	plat.mu.Lock()
	trashed := append([]string(nil), plat.trashed...)
	plat.mu.Unlock()
	if len(trashed) != 2 {
		t.Errorf("fake bucket trash calls = %v, want 2", trashed)
	}
	if !fileExists(filepath.Join(plat.bucket, "one.txt")) || !fileExists(filepath.Join(plat.bucket, "two.txt")) {
		t.Errorf("bucket does not hold the trashed entries: %v", mustReadDir(t, plat.bucket))
	}
	h.waitText("Done 2")
	if h.tt.HasText("Reveal in folder") {
		t.Errorf("trash task shows Reveal although it has no artifacts")
	}
	if h.tt.HasText("System Share…") {
		t.Errorf("trash task shows Share; file commands have no share follow-up")
	}
	h.assertUIOK()

	// Permanent delete requires the explicit acknowledgement.
	h.deselectAll()
	selectActiveRows(t, h, "perm.txt")
	h.ctrl.perform(command.IDFileDeletePermanent, command.Params{})
	h.waitText("Permanently delete items")
	h.waitText("I understand this cannot be undone")
	// The primary action is disabled until acknowledged.
	if err := h.tt.Click("Delete permanently"); err == nil {
		h.tt.Frame()
	}
	h.tt.Frame()
	if !fileExists(filepath.Join(src, "perm.txt")) || len(h.tasks()) != 1 {
		t.Errorf("permanent delete ran before acknowledgement")
	}
	h.click("I understand this cannot be undone")
	h.click("Delete permanently")
	h.waitFor("permanent delete", func() bool {
		_, err := os.Stat(filepath.Join(src, "perm.txt"))
		return os.IsNotExist(err)
	})
	list = waitFileTasks(t, h, 2)
	var permTask app.TaskView
	for _, tv := range list {
		if tv.CommandID == command.IDFileDeletePermanent {
			permTask = tv
		}
	}
	if permTask.FileResult == nil || permTask.FileResult.Counts.Done != 1 || len(permTask.FileResult.Artifacts) != 0 {
		t.Errorf("permanent task = %+v", permTask)
	}
	if fileExists(filepath.Join(plat.bucket, "perm.txt")) {
		t.Errorf("permanent delete unexpectedly used the trash bucket")
	}

	// Trash adapter failure keeps the source and reports trashFailed.
	writeFile(t, src, "keep.txt", "keep")
	h.ctrl.perform(command.IDViewRefresh, command.Params{})
	h.waitText("keep.txt")
	h.deselectAll()
	selectActiveRows(t, h, "keep.txt")
	plat.mu.Lock()
	plat.trashErr = errors.New("trash unavailable (synthetic)")
	plat.mu.Unlock()
	h.ctrl.perform(command.IDFileDelete, command.Params{})
	h.waitText("Move items to Trash")
	h.click("Move to Trash")
	list = waitFileTasks(t, h, 3)
	var failTask app.TaskView
	for _, tv := range list {
		if tv.CommandID == command.IDFileDelete && tv.FileResult != nil && tv.FileResult.Error != nil {
			failTask = tv
		}
	}
	if failTask.FileResult == nil || failTask.FileResult.Error == nil || failTask.FileResult.Error.Code != app.FileErrorTrashFailed {
		t.Fatalf("trash failure task = %+v", failTask)
	}
	if !fileExists(filepath.Join(src, "keep.txt")) {
		t.Errorf("source was not preserved after trash failure")
	}
	if failTask.State != task.Failed && failTask.State != task.CompletedWithFailures {
		t.Errorf("trash failure state = %v", failTask.State)
	}
	h.waitText("Moving to the Trash failed")
	h.assertUIOK()
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func mustReadDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}
