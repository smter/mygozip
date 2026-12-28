package appui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mygozip/internal/app"
	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/task"
)

// arMenuByID finds one command in the flattened menu plan.
func arMenuByID(menu []menuEntry, id string) (menuEntry, bool) {
	for _, e := range menu {
		if e.ID == id {
			return e, true
		}
	}
	return menuEntry{}, false
}

// arEntry finds one row in a panel's current snapshot.
func arEntry(p *Pane, name string) (item, bool) {
	for _, it := range p.snapPeek().Entries {
		if it.Name == name {
			return it, true
		}
	}
	return item{}, false
}

// arWaitTimer waits until the next poll timer is armed and no probe is running.
func arWaitTimer(h *testHarness) {
	h.t.Helper()
	h.waitFor("auto refresh poll timer", func() bool { return h.ctrl.autoTimer != nil && !h.ctrl.autoBusy })
}

// arPoll advances the Tester clock to the next poll timer, proving the timer is
// the controlled ticker (no wall-clock sleep), then waits for the probe to
// settle and the following timer to be armed.
func arPoll(h *testHarness) {
	h.t.Helper()
	arWaitTimer(h)
	d, ok := h.tt.NextTimer()
	if !ok || d <= 0 {
		h.t.Fatalf("NextTimer() = (%v, %v), want a pending poll timer", d, ok)
	}
	h.tt.Advance(d)
	h.waitFor("probe settled", func() bool { return !h.ctrl.autoBusy && h.ctrl.autoTimer != nil })
}

// arUseLongInterval restarts the watcher with a one-hour poll period, so any
// refresh during the test can only come from an explicit kick (a task reaching
// a terminal state) rather than from the periodic poll.
func arUseLongInterval(t *testing.T, h *testHarness) {
	t.Helper()
	h.ctrl.post(func() {
		h.ctrl.autoInterval = time.Hour
		h.ctrl.stopAutoRefresh()
		h.ctrl.startAutoRefresh(false)
	})
	h.waitFor("long poll timer", func() bool { return h.ctrl.autoTimer != nil && !h.ctrl.autoBusy })
}

// TestAutoRefreshMenuToggleAndState covers the ISSUE-1 contract from ticket 51:
// view.autoRefresh is a real, enabled toggle whose check mark follows the live
// state (default on), toggling it raises no Unavailable/not-implemented alert,
// and turning it off stops the watcher while turning it back on resumes it.
func TestAutoRefreshMenuToggleAndState(t *testing.T) {
	src := t.TempDir()
	writeFile(t, src, "a.txt", "a\n")
	h := newHarness(t, []string{src}, productionGates(), true, nil)
	h.waitText("a.txt")
	ctl := h.ctrl
	p := ctl.activePane()

	var mu sync.Mutex
	var installed []menuEntry
	ctl.onMenuInstall = func(entries []menuEntry) {
		mu.Lock()
		installed = append([]menuEntry(nil), entries...)
		mu.Unlock()
	}
	installedEntry := func() (menuEntry, bool) {
		mu.Lock()
		defer mu.Unlock()
		return arMenuByID(installed, string(command.IDViewAutoRefresh))
	}

	e, ok := arMenuByID(flattenMenu("", ctl.menuSpec()), string(command.IDViewAutoRefresh))
	if !ok {
		t.Fatal("view.autoRefresh is missing from the View menu")
	}
	if !e.Enabled || !e.Checked {
		t.Fatalf("default view.autoRefresh = %+v, want enabled and checked", e)
	}
	if !ctl.autoRefresh.Peek() {
		t.Fatal("Auto Refresh must default to on")
	}
	inv, err := ctl.resolve(p, command.IDViewAutoRefresh, command.Params{}, ctl.baseOptions())
	if err != nil || !inv.Present || !inv.Availability.Available {
		t.Fatalf("resolve view.autoRefresh = %+v err=%v, want present+available", inv, err)
	}

	// Toggle off through the shared command path: the check follows the
	// state, no alert appears, and the timer/context are stopped.
	ctl.perform(command.IDViewAutoRefresh, command.Params{})
	h.waitFor("auto refresh off", func() bool {
		return !ctl.autoRefresh.Peek() && !ctl.autoStarted && ctl.autoTimer == nil && ctl.autoCtx == nil
	})
	h.tt.Frame()
	h.tt.Frame()
	if a := ctl.alert.Peek(); a.Key != "" {
		t.Fatalf("toggling Auto Refresh raised an alert: %+v", a)
	}
	if e, ok := arMenuByID(flattenMenu("", ctl.menuSpec()), string(command.IDViewAutoRefresh)); !ok || !e.Enabled || e.Checked {
		t.Fatalf("after off view.autoRefresh = %+v ok=%v, want enabled+unchecked", e, ok)
	}
	h.waitFor("menu watch rebuilt unchecked", func() bool {
		e, ok := installedEntry()
		return ok && e.Enabled && !e.Checked
	})

	// Toggle back on: state and check return, and a poll timer is armed again.
	ctl.perform(command.IDViewAutoRefresh, command.Params{})
	h.waitFor("auto refresh on", func() bool {
		return ctl.autoRefresh.Peek() && ctl.autoStarted && ctl.autoCtx != nil
	})
	arWaitTimer(h)
	h.tt.Frame()
	if a := ctl.alert.Peek(); a.Key != "" {
		t.Fatalf("re-enabling Auto Refresh raised an alert: %+v", a)
	}
	if e, ok := arMenuByID(flattenMenu("", ctl.menuSpec()), string(command.IDViewAutoRefresh)); !ok || !e.Enabled || !e.Checked {
		t.Fatalf("after on view.autoRefresh = %+v ok=%v, want enabled+checked", e, ok)
	}
	h.waitFor("menu watch rebuilt checked", func() bool {
		e, ok := installedEntry()
		return ok && e.Enabled && e.Checked
	})
	h.assertUIOK()
}

// TestAutoRefreshFSExternalChangesPreserveState adds and modifies files behind
// the UI's back and checks the active folder refreshes silently while keeping
// the location, selection, focus, sort order and history position.
func TestAutoRefreshFSExternalChangesPreserveState(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	writeFile(t, sub, "c.txt", "c\n")
	writeFile(t, root, "other.txt", "other\n")
	h := newHarness(t, []string{sub}, productionGates(), true, nil)
	h.waitText("c.txt")
	ctl := h.ctrl
	p := ctl.activePane()

	h.click("Up")
	h.waitFor("navigated to parent", func() bool { return p.snapPeek().Loc.fsPath == root && !p.snapPeek().Loading })
	h.waitText("other.txt")
	h.click("other.txt")
	selKey := "f:" + filepath.Join(root, "other.txt")
	h.waitFor("other selected", func() bool { return p.sel.PeekHas(selKey) })
	ctl.perform(command.IDViewSort, command.Params{SortField: "name", SortDirection: "desc"})
	h.waitFor("sort set", func() bool {
		s := p.sort.Peek()
		return s.Column == "name" && s.Descending
	})
	histLen, histIdx := len(p.history), p.histIdx
	focus := p.focusKey.Peek()
	if histLen < 2 {
		t.Fatalf("history has %d entries, want at least 2", histLen)
	}

	// External add: a new file appears after one controlled poll.
	writeFile(t, root, "added.txt", "added\n")
	arPoll(h)
	h.waitFor("added row appears", func() bool {
		_, ok := arEntry(p, "added.txt")
		return ok && h.tt.HasText("added.txt")
	})
	if got := p.snapPeek().Loc.fsPath; got != root {
		t.Errorf("auto refresh changed the location to %q, want %q", got, root)
	}
	if len(p.history) != histLen || p.histIdx != histIdx {
		t.Errorf("auto refresh changed history: len=%d idx=%d, want len=%d idx=%d", len(p.history), p.histIdx, histLen, histIdx)
	}
	if s := p.sort.Peek(); s.Column != "name" || !s.Descending {
		t.Errorf("auto refresh changed the sort order: %+v", s)
	}
	if !p.sel.PeekHas(selKey) || p.sel.PeekLen() != 1 {
		t.Errorf("auto refresh lost the selection: len=%d keys=%v, want only %q", p.sel.PeekLen(), p.sel.PeekKeys(), selKey)
	}
	if got := p.focusKey.Peek(); got != focus {
		t.Errorf("auto refresh changed focus from %q to %q", focus, got)
	}

	// External modify: the size in the row follows the file on disk.
	newBody := "other changed content\n"
	writeFile(t, root, "other.txt", newBody)
	arPoll(h)
	h.waitFor("modified row updates", func() bool {
		it, ok := arEntry(p, "other.txt")
		return ok && it.Size == int64(len(newBody))
	})
	if !p.sel.PeekHas(selKey) || p.focusKey.Peek() != focus {
		t.Errorf("modify refresh lost selection/focus: sel=%v focus=%q", p.sel.PeekKeys(), p.focusKey.Peek())
	}

	// External delete: the row leaves; the selection and focus let go of it.
	if err := os.Remove(filepath.Join(root, "other.txt")); err != nil {
		t.Fatal(err)
	}
	arPoll(h)
	h.waitFor("deleted row disappears", func() bool {
		_, ok := arEntry(p, "other.txt")
		return !ok
	})
	if p.sel.PeekLen() != 0 {
		t.Errorf("selection kept a deleted row: %v", p.sel.PeekKeys())
	}
	if got := p.focusKey.Peek(); got != "" {
		t.Errorf("focus kept a deleted row: %q", got)
	}
	if got := p.snapPeek().Loc.fsPath; got != root {
		t.Errorf("delete refresh changed the location to %q", got)
	}
	if len(p.history) != histLen || p.histIdx != histIdx {
		t.Errorf("delete refresh changed history: len=%d idx=%d", len(p.history), p.histIdx)
	}
	if a := ctl.alert.Peek(); a.Key != "" {
		t.Errorf("auto refresh raised an unexpected alert: %+v", a)
	}
	h.assertUIOK()
}

// TestAutoRefreshOffStopsManualAlwaysWorksAndOnResumes covers the switch: while
// off nothing refreshes automatically, View > Refresh still works and keeps the
// selection, and turning it on picks up changes made while it was off.
func TestAutoRefreshOffStopsManualAlwaysWorksAndOnResumes(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.txt", "a\n")
	h := newHarness(t, []string{root}, productionGates(), true, nil)
	h.waitText("a.txt")
	ctl := h.ctrl
	p := ctl.activePane()

	ctl.perform(command.IDViewAutoRefresh, command.Params{})
	h.waitFor("auto refresh off", func() bool {
		return !ctl.autoRefresh.Peek() && !ctl.autoStarted && ctl.autoTimer == nil
	})

	writeFile(t, root, "b.txt", "b\n")
	for i := 0; i < 4; i++ {
		h.tt.Advance(autoRefreshInterval)
		h.tt.Frame()
	}
	if _, ok := arEntry(p, "b.txt"); ok || h.tt.HasText("b.txt") {
		t.Fatal("off: external b.txt was refreshed automatically")
	}

	// Manual Refresh always works, even while Auto Refresh is off, and keeps
	// what is selected.
	ctl.perform(command.IDViewRefresh, command.Params{})
	h.waitFor("manual refresh shows b.txt", func() bool {
		_, ok := arEntry(p, "b.txt")
		return ok && !p.snapPeek().Loading
	})
	h.click("b.txt")
	selKey := "f:" + filepath.Join(root, "b.txt")
	h.waitFor("b selected", func() bool { return p.sel.PeekHas(selKey) })
	ctl.perform(command.IDViewRefresh, command.Params{})
	h.waitFor("manual refresh kept selection", func() bool {
		return !p.snapPeek().Loading && p.sel.PeekHas(selKey) && p.sel.PeekLen() == 1
	})

	// A change made while off is picked up when Auto Refresh is turned on
	// (the enable kick probes at once), and then periodic polling resumes.
	writeFile(t, root, "c.txt", "c\n")
	ctl.perform(command.IDViewAutoRefresh, command.Params{})
	h.waitFor("on catches c.txt", func() bool {
		_, ok := arEntry(p, "c.txt")
		return ok
	})
	arWaitTimer(h)
	writeFile(t, root, "d.txt", "d\n")
	arPoll(h)
	h.waitFor("poll catches d.txt", func() bool {
		_, ok := arEntry(p, "d.txt")
		return ok
	})
	if a := ctl.alert.Peek(); a.Key != "" {
		t.Errorf("unexpected alert: %+v", a)
	}
	h.assertUIOK()
}

// TestAutoRefreshTaskTerminalStatesKickProbe checks every terminal task state
// kicks an immediate probe (while a non-terminal state does not), with a
// one-hour poll period so no periodic tick can be responsible for the refresh.
func TestAutoRefreshTaskTerminalStatesKickProbe(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.txt", "a\n")
	h := newHarness(t, []string{root}, productionGates(), true, nil)
	h.waitText("a.txt")
	ctl := h.ctrl
	p := ctl.activePane()
	arUseLongInterval(t, h)

	writeFile(t, root, "running.txt", "r\n")
	ctl.handleTaskEvent(app.TaskEvent{TaskID: "synthetic-running", State: task.Running})
	h.tt.Frame()
	h.tt.Frame()
	h.tt.Frame()
	if _, ok := arEntry(p, "running.txt"); ok {
		t.Fatal("a non-terminal task event refreshed the folder")
	}

	for i, st := range []task.TaskState{task.Completed, task.CompletedWithFailures, task.Failed, task.Cancelled} {
		name := fmt.Sprintf("t%d.txt", i)
		writeFile(t, root, name, "x\n")
		ctl.handleTaskEvent(app.TaskEvent{TaskID: "synthetic-" + string(st), State: st})
		h.waitFor("terminal state "+string(st)+" refresh", func() bool {
			_, ok := arEntry(p, name)
			return ok
		})
	}
	if a := ctl.alert.Peek(); a.Key != "" {
		t.Errorf("unexpected alert: %+v", a)
	}
	h.assertUIOK()
}

// TestAutoRefreshRealCreateRefreshesFS creates 7z, ZIP and TAR archives through
// the real UI/Plan/Submit/worker chain and checks the new archive row appears
// when the task completes, without any manual refresh and before any poll.
func TestAutoRefreshRealCreateRefreshesFS(t *testing.T) {
	zz := findSevenZip(t)
	cases := []struct {
		name   string
		format archive.Format
		cmd    command.ID
		open   bool // TAR has no direct preset: go through the Add dialog
	}{
		{"7z", archive.Format7z, command.IDArchiveCreate7z, false},
		{"zip", archive.FormatZip, command.IDArchiveCreateZip, false},
		{"tar", archive.FormatTar, command.IDArchiveCreate, true},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			_ = zz
			src := t.TempDir()
			writeFile(t, src, "source.txt", "payload for "+tc.name+"\n")
			h := newHarness(t, []string{src}, productionGates(), true, nil)
			h.waitText("source.txt")
			ctl := h.ctrl
			p := ctl.activePane()
			arUseLongInterval(t, h)

			h.click("source.txt")
			h.waitFor("source selected", func() bool {
				return p.sel.PeekHas("f:" + filepath.Join(src, "source.txt"))
			})
			target := filepath.Join(src, "source."+tc.name)
			if tc.open {
				h.openAddDialog()
				h.waitText("Add to archive")
				form := ctl.create
				if form == nil {
					t.Fatal("no create form after opening Add to archive")
				}
				form.format.Set(string(tc.format))
				ctl.createFormatChanged(form)
				h.tt.Frame()
				if got := form.archivePath.Peek(); got != target {
					t.Fatalf("tar target = %q, want %q", got, target)
				}
				h.click("Add")
			} else {
				ctl.perform(tc.cmd, command.Params{})
			}
			h.waitFor("archive file on disk", func() bool {
				info, err := os.Stat(target)
				return err == nil && info.Size() > 0
			})
			v := h.waitTaskTerminal(1)
			if v.State != task.Completed {
				t.Fatalf("create task = %+v, want Completed", v)
			}
			h.waitFor("task event handled", func() bool { return ctl.autoSeen[v.ID] })
			h.waitFor("created archive row appears", func() bool {
				_, ok := arEntry(p, "source."+tc.name)
				return ok && h.tt.HasText("source."+tc.name)
			})
			if a := ctl.alert.Peek(); a.Key != "" {
				t.Errorf("unexpected alert after create: %+v", a)
			}
			if p.snapPeek().Loc.fsPath != src {
				t.Errorf("create refresh moved the pane to %q", p.snapPeek().Loc.fsPath)
			}
			// The real oracle can read the archive the UI itself produced.
			run7z(t, zz, src, "t", target)
			h.assertUIOK()
		})
	}
}

// TestAutoRefreshRealExtractRefreshesFS drives the direct Extract Here, Smart
// and To commands against real 7z, ZIP and TAR archives built with the 7zz
// oracle. Every layout reaches the real Core worker through the shared command
// path (this also guards the extractRun pane wiring that used to panic for
// direct commands), and the extracted row must appear in the folder as soon as
// the task completes, without a manual refresh and before any poll.
func TestAutoRefreshRealExtractRefreshesFS(t *testing.T) {
	zz := findSevenZip(t)
	formats := []struct {
		name string
		flag string // 7zz format flag; empty means 7z
	}{
		{"7z", ""},
		{"zip", "-tzip"},
		{"tar", "-ttar"},
	}
	layouts := []struct {
		name      string
		cmd       command.ID
		topFiles  []string // archive top-level regular files
		row       string   // new row the folder must show after the extract
		outFile   string   // extracted file relative to arcDir
		container bool     // Smart (multi top level) and To create "plain/"
	}{
		{"here", command.IDArchiveExtractHere, []string{"extracted.txt"}, "extracted.txt", "extracted.txt", false},
		{"smart", command.IDArchiveExtractSmart, []string{"one.txt", "two.txt"}, "plain", "plain/one.txt", true},
		{"to", command.IDArchiveExtractTo, []string{"one.txt"}, "plain", "plain/one.txt", true},
	}
	for _, fm := range formats {
		for _, ly := range layouts {
			fm, ly := fm, ly
			t.Run(ly.name+"-"+fm.name, func(t *testing.T) {
				arcDir := t.TempDir()
				stage := t.TempDir()
				for _, name := range ly.topFiles {
					writeFile(t, stage, name, "extracted "+name+" from "+fm.name+"\n")
				}
				archiveName := "plain." + fm.name
				archivePath := filepath.Join(arcDir, archiveName)
				args := []string{"a"}
				if fm.flag != "" {
					args = append(args, fm.flag)
				}
				args = append(args, archivePath)
				args = append(args, ly.topFiles...)
				run7z(t, zz, stage, args...)
				outPath := filepath.Join(arcDir, filepath.FromSlash(ly.outFile))
				if _, err := os.Stat(outPath); err == nil {
					t.Fatal("fixture already contains the extracted file")
				}
				h := newHarness(t, []string{arcDir}, productionGates(), true, nil)
				h.waitText(archiveName)
				ctl := h.ctrl
				p := ctl.activePane()
				arUseLongInterval(t, h)

				h.click(archiveName)
				h.waitFor("archive selected", func() bool {
					return p.sel.PeekHas("f:" + archivePath)
				})
				ctl.perform(ly.cmd, command.Params{})
				h.waitFor("extracted file on disk", func() bool {
					info, err := os.Stat(outPath)
					return err == nil && info.Size() > 0
				})
				v := h.waitTaskTerminal(1)
				if v.State != task.Completed || v.CommandID != ly.cmd {
					t.Fatalf("extract task = %+v, want Completed %s", v, ly.cmd)
				}
				h.waitFor("task event handled", func() bool { return ctl.autoSeen[v.ID] })
				h.waitFor("extracted row appears", func() bool {
					_, ok := arEntry(p, ly.row)
					return ok && h.tt.HasText(ly.row)
				})
				got, err := os.ReadFile(outPath)
				if err != nil || string(got) != "extracted "+ly.topFiles[0]+" from "+fm.name+"\n" {
					t.Errorf("extracted content = %q, %v", got, err)
				}
				if a := ctl.alert.Peek(); a.Key != "" {
					t.Errorf("unexpected alert after extract: %+v", a)
				}
				if p.snapPeek().Loc.fsPath != arcDir {
					t.Errorf("extract refresh moved the pane to %q, want %q", p.snapPeek().Loc.fsPath, arcDir)
				}
				if !p.sel.PeekHas("f:" + archivePath) {
					t.Errorf("extract refresh lost the selected archive; sel=%v", p.sel.PeekKeys())
				}
				if ly.container {
					if it, ok := arEntry(p, "plain"); !ok || !it.IsDir {
						t.Errorf("container row plain = %+v ok=%v, want a directory", it, ok)
					}
				}
				h.assertUIOK()
			})
		}
	}
}

// TestAutoRefreshArchiveExternalChange covers the active archive changing on
// disk: an unencrypted archive is silently re-inspected (idle ticks only read
// metadata), while a changed header-encrypted archive is never inspected with
// a remembered password: it keeps its last good listing, shows a persistent
// stale mark with a Refresh action, raises no password dialog and no alert
// loop, and only an explicit Refresh asks for the password again and clears the
// stale mark on success.
func TestAutoRefreshArchiveExternalChange(t *testing.T) {
	zz := findSevenZip(t)

	t.Run("unencrypted re-inspects on change only", func(t *testing.T) {
		_, zipPath, _, _ := makeArchiveFixtures(t)
		h := newHarness(t, []string{zipPath}, productionGates(), true, nil)
		h.waitText("alpha.txt")
		ctl := h.ctrl
		p := ctl.activePane()
		h.click("alpha.txt")
		alphaKey := "a:alpha.txt"
		h.waitFor("alpha selected", func() bool { return p.sel.PeekHas(alphaKey) })
		arWaitTimer(h)

		var inspectCalls int32
		realInspect := ctl.inspect
		ctl.inspect = func(ctx context.Context, ref archive.ArchiveRef, opts archive.InspectOptions, creds ...*app.BatchCredential) (archive.ArchiveListing, error) {
			atomic.AddInt32(&inspectCalls, 1)
			return realInspect(ctx, ref, opts, creds...)
		}

		// Idle ticks are metadata-only: no Inspect call and no stale mark.
		arPoll(h)
		arPoll(h)
		if got := atomic.LoadInt32(&inspectCalls); got != 0 {
			t.Fatalf("idle auto refresh inspected the archive %d times, want 0", got)
		}
		if p.stale.Peek().Key != "" {
			t.Fatalf("idle auto refresh marked the archive stale: %+v", p.stale.Peek())
		}

		// Replace the archive with a valid one containing an extra entry.
		stage2 := t.TempDir()
		writeFile(t, stage2, "alpha.txt", "hello alpha\n")
		writeFile(t, stage2, "gamma.txt", "gamma\n")
		newZip := filepath.Join(t.TempDir(), "new.zip")
		run7z(t, zz, stage2, "a", "-tzip", newZip, "alpha.txt", "gamma.txt")
		if err := os.Rename(newZip, zipPath); err != nil {
			t.Fatal(err)
		}
		arPoll(h)
		h.waitFor("changed archive re-inspected", func() bool {
			_, ok := arEntry(p, "gamma.txt")
			return ok
		})
		if got := atomic.LoadInt32(&inspectCalls); got != 1 {
			t.Errorf("Inspect calls after one external change = %d, want 1", got)
		}
		if p.stale.Peek().Key != "" {
			t.Errorf("unencrypted archive marked stale: %+v", p.stale.Peek())
		}
		if a := ctl.alert.Peek(); a.Key != "" {
			t.Errorf("unexpected alert: %+v", a)
		}
		if !p.sel.PeekHas(alphaKey) {
			t.Errorf("archive auto refresh lost the selection; sel=%v", p.sel.PeekKeys())
		}
		if cached := ctl.archives[zipPath]; cached == nil || cached.fp != archiveWatchFingerprint(zipPath) {
			t.Errorf("archive cache was not refreshed with the new metadata: %+v", cached)
		}
		h.tt.Frame()
		if !h.tt.HasText("gamma.txt") {
			t.Errorf("new archive entry is not shown; texts=%q", h.tt.Texts())
		}
		h.assertUIOK()
	})

	t.Run("encrypted change is stale until explicit refresh", func(t *testing.T) {
		_, _, encPath, _ := makeArchiveFixtures(t)
		h := newHarness(t, []string{encPath}, productionGates(), true, nil)
		h.waitText("Password needed")
		h.tt.Type("OpenSesame9")
		h.click("OK")
		h.waitFor("encrypted listing", func() bool {
			return h.tt.HasText("alpha.txt") && !h.ctrl.passwordOpen.Peek()
		})
		ctl := h.ctrl
		p := ctl.activePane()
		arWaitTimer(h)

		// No password is remembered anywhere for the open archive.
		ctl.batchPwMu.Lock()
		remembered := len(ctl.batchPw)
		ctl.batchPwMu.Unlock()
		if remembered != 0 {
			t.Fatalf("batch passwords remembered without a batch: %d", remembered)
		}

		// Replace the archive externally with another header-encrypted one.
		stage2 := t.TempDir()
		writeFile(t, stage2, "gamma.txt", "gamma\n")
		newArc := filepath.Join(t.TempDir(), "new.7z")
		run7z(t, zz, stage2, "a", "-pOpenSesame9", "-mhe=on", newArc, "gamma.txt")
		if err := os.Rename(newArc, encPath); err != nil {
			t.Fatal(err)
		}
		arPoll(h)
		h.waitFor("encrypted change marked stale", func() bool {
			return p.stale.Peek().Key == staleArchivePassword
		})
		h.waitText("needs a password to reload")
		if ctl.passwordOpen.Peek() {
			t.Fatal("auto refresh opened a password dialog by itself")
		}
		if a := ctl.alert.Peek(); a.Key != "" {
			t.Fatalf("auto refresh raised an alert loop: %+v", a)
		}
		if _, ok := arEntry(p, "gamma.txt"); ok {
			t.Fatal("gamma.txt was listed without a password")
		}
		if _, ok := arEntry(p, "alpha.txt"); !ok {
			t.Fatal("the last good listing disappeared")
		}
		if cached := ctl.archives[encPath]; cached != nil {
			t.Errorf("stale archive cache entry was kept: %+v", cached)
		}
		if p.watchFP != archiveWatchFingerprint(encPath) {
			t.Errorf("watch baseline was not advanced to the changed archive")
		}

		// Further idle polls keep the stale mark without re-prompting or alerting.
		arPoll(h)
		arPoll(h)
		if ctl.passwordOpen.Peek() {
			t.Fatal("an idle poll opened a password dialog")
		}
		if a := ctl.alert.Peek(); a.Key != "" {
			t.Fatalf("an idle poll raised an alert: %+v", a)
		}
		if p.stale.Peek().Key != staleArchivePassword {
			t.Fatalf("stale mark changed on idle polls: %+v", p.stale.Peek())
		}

		// Manual Refresh is explicit: it asks for the password and keeps the
		// stale mark if the user cancels.
		ctl.perform(command.IDViewRefresh, command.Params{})
		h.waitFor("manual refresh asks for password", func() bool { return ctl.passwordOpen.Peek() })
		h.waitText("Password needed")
		h.click("Cancel")
		h.waitFor("password cancelled", func() bool { return !ctl.passwordOpen.Peek() })
		h.waitFor("stale kept after cancel", func() bool { return p.stale.Peek().Key == staleArchivePassword && !p.snapPeek().Loading })
		h.tt.Frame()
		if !h.tt.HasText("needs a password to reload") {
			t.Errorf("stale banner disappeared after cancelling the password dialog; texts=%q", h.tt.Texts())
		}
		if _, ok := arEntry(p, "gamma.txt"); ok {
			t.Fatal("gamma.txt appeared after cancelling the password dialog")
		}

		// Explicit Refresh with the password reloads and clears stale.
		ctl.perform(command.IDViewRefresh, command.Params{})
		h.waitFor("second manual refresh asks for password", func() bool { return ctl.passwordOpen.Peek() })
		h.tt.Type("OpenSesame9")
		h.click("OK")
		h.waitFor("gamma listed after explicit password", func() bool {
			_, ok := arEntry(p, "gamma.txt")
			return ok && p.stale.Peek().Key == ""
		})
		h.waitFor("stale banner gone", func() bool { return !h.tt.HasText("needs a password to reload") })
		if ctl.passwordOpen.Peek() {
			t.Fatal("password dialog stayed open after success")
		}
		if a := ctl.alert.Peek(); a.Key != "" {
			t.Errorf("unexpected alert: %+v", a)
		}
		h.assertUIOK()
	})
}

// TestAutoRefreshDualPaneAndActivePreserved changes both directories of a
// dual-pane layout and checks both listing refresh while the active pane, each
// pane's location, selection and history stay exactly as they were.
func TestAutoRefreshDualPaneAndActivePreserved(t *testing.T) {
	rootA := t.TempDir()
	rootB := t.TempDir()
	writeFile(t, rootA, "a.txt", "a\n")
	writeFile(t, rootB, "b.txt", "b\n")
	h := newHarness(t, []string{rootA}, productionGates(), true, nil)
	h.waitText("a.txt")
	ctl := h.ctrl
	p0, p1 := ctl.panes[0], ctl.panes[1]

	ctl.perform(command.IDViewDualPane, command.Params{})
	h.waitFor("dual pane on", func() bool { return ctl.dual.Peek() && ctl.active.Peek() == 1 })
	ctl.navigateFS(p1, rootB)
	h.waitFor("pane B at rootB", func() bool {
		return p1.snapPeek().Loc.fsPath == rootB && p1.snapPeek().Loaded && !p1.snapPeek().Loading
	})
	h.waitText("b.txt")
	ctl.setActive(0)
	h.waitFor("active pane 0", func() bool { return ctl.active.Peek() == 0 })
	h.click("a.txt")
	aKey := "f:" + filepath.Join(rootA, "a.txt")
	h.waitFor("a selected", func() bool { return p0.sel.PeekHas(aKey) })
	ctl.setActive(1)
	h.waitFor("active pane 1", func() bool { return ctl.active.Peek() == 1 })
	h.click("b.txt")
	bKey := "f:" + filepath.Join(rootB, "b.txt")
	h.waitFor("b selected", func() bool { return p1.sel.PeekHas(bKey) })
	ctl.setActive(0)
	h.waitFor("active pane 0 again", func() bool { return ctl.active.Peek() == 0 })
	hist0, hist1 := len(p0.history), len(p1.history)

	writeFile(t, rootA, "a2.txt", "a2\n")
	writeFile(t, rootB, "b2.txt", "b2\n")
	arPoll(h)
	h.waitFor("both panes refreshed", func() bool {
		_, okA := arEntry(p0, "a2.txt")
		_, okB := arEntry(p1, "b2.txt")
		return okA && okB
	})
	h.waitFor("both rows visible", func() bool { return h.tt.HasText("a2.txt") && h.tt.HasText("b2.txt") })
	if !ctl.dual.Peek() || ctl.active.Peek() != 0 {
		t.Errorf("dual/active changed: dual=%v active=%d, want true/0", ctl.dual.Peek(), ctl.active.Peek())
	}
	if p0.snapPeek().Loc.fsPath != rootA || p1.snapPeek().Loc.fsPath != rootB {
		t.Errorf("pane locations changed: A=%q B=%q", p0.snapPeek().Loc.fsPath, p1.snapPeek().Loc.fsPath)
	}
	if !p0.sel.PeekHas(aKey) || !p1.sel.PeekHas(bKey) {
		t.Errorf("selections lost: A=%v B=%v", p0.sel.PeekKeys(), p1.sel.PeekKeys())
	}
	if len(p0.history) != hist0 || len(p1.history) != hist1 {
		t.Errorf("history changed: A=%d/%d B=%d/%d", len(p0.history), hist0, len(p1.history), hist1)
	}
	if a := ctl.alert.Peek(); a.Key != "" {
		t.Errorf("unexpected alert: %+v", a)
	}
	h.assertUIOK()
}

// TestAutoRefreshDisableCancelsInFlightAutoLoad turns Auto Refresh off while an
// automatic reload of a changed archive is blocked inside Inspect: the reload
// context is cancelled, its late result installs no stale mark and no listing,
// and re-enabling resumes polling.
func TestAutoRefreshDisableCancelsInFlightAutoLoad(t *testing.T) {
	zz := findSevenZip(t)
	_, zipPath, _, _ := makeArchiveFixtures(t)
	h := newHarness(t, []string{zipPath}, productionGates(), true, nil)
	h.waitText("alpha.txt")
	ctl := h.ctrl
	p := ctl.activePane()
	arWaitTimer(h)

	started := make(chan struct{}, 1)
	canceled := make(chan struct{}, 1)
	realInspect := ctl.inspect
	ctl.inspect = func(ctx context.Context, ref archive.ArchiveRef, opts archive.InspectOptions, creds ...*app.BatchCredential) (archive.ArchiveListing, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		select {
		case canceled <- struct{}{}:
		default:
		}
		return archive.ArchiveListing{}, ctx.Err()
	}

	stage2 := t.TempDir()
	writeFile(t, stage2, "gamma.txt", "gamma\n")
	newZip := filepath.Join(t.TempDir(), "new.zip")
	run7z(t, zz, stage2, "a", "-tzip", newZip, "gamma.txt")
	if err := os.Rename(newZip, zipPath); err != nil {
		t.Fatal(err)
	}
	arPoll(h)
	h.waitFor("blocked auto inspect started", func() bool {
		select {
		case <-started:
			return true
		default:
			return false
		}
	})

	ctl.perform(command.IDViewAutoRefresh, command.Params{})
	h.waitFor("auto refresh off", func() bool { return !ctl.autoRefresh.Peek() && !ctl.autoStarted })
	h.waitFor("in-flight auto inspect cancelled", func() bool {
		select {
		case <-canceled:
			return true
		default:
			return false
		}
	})
	for i := 0; i < 4; i++ {
		h.tt.Frame()
	}
	if p.stale.Peek().Key != "" {
		t.Errorf("cancelled auto load still marked the archive stale: %+v", p.stale.Peek())
	}
	if _, ok := arEntry(p, "gamma.txt"); ok {
		t.Error("cancelled auto load installed the new listing")
	}
	if a := ctl.alert.Peek(); a.Key != "" {
		t.Errorf("cancelled auto load raised an alert: %+v", a)
	}

	// Re-enabling (with the real inspect restored) detects the still-changed
	// unencrypted archive again and loads it, even though the earlier attempt
	// was cancelled before it could advance the baseline.
	ctl.inspect = realInspect
	ctl.perform(command.IDViewAutoRefresh, command.Params{})
	h.waitFor("re-enabled watcher notices the change", func() bool {
		_, ok := arEntry(p, "gamma.txt")
		return ok && p.stale.Peek().Key == ""
	})
	if a := ctl.alert.Peek(); a.Key != "" {
		t.Errorf("unexpected alert after re-enable: %+v", a)
	}
	arWaitTimer(h)
	h.assertUIOK()
}

// TestAutoRefreshCloseStopsWatcher closes the controller while an automatic
// reload is blocked in Inspect: the load context is cancelled, Close returns
// with the poll context gone and no timer left, and later filesystem changes
// cannot reach the closed controller.
func TestAutoRefreshCloseStopsWatcher(t *testing.T) {
	zz := findSevenZip(t)
	_, zipPath, _, _ := makeArchiveFixtures(t)
	h := newHarness(t, []string{zipPath}, productionGates(), true, nil)
	h.waitText("alpha.txt")
	ctl := h.ctrl
	arWaitTimer(h)

	started := make(chan struct{}, 1)
	canceled := make(chan struct{}, 1)
	var calls int32
	ctl.inspect = func(ctx context.Context, ref archive.ArchiveRef, opts archive.InspectOptions, creds ...*app.BatchCredential) (archive.ArchiveListing, error) {
		atomic.AddInt32(&calls, 1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		select {
		case canceled <- struct{}{}:
		default:
		}
		return archive.ArchiveListing{}, ctx.Err()
	}

	stage2 := t.TempDir()
	writeFile(t, stage2, "gamma.txt", "gamma\n")
	newZip := filepath.Join(t.TempDir(), "new.zip")
	run7z(t, zz, stage2, "a", "-tzip", newZip, "gamma.txt")
	if err := os.Rename(newZip, zipPath); err != nil {
		t.Fatal(err)
	}
	arPoll(h)
	h.waitFor("blocked auto inspect started", func() bool {
		select {
		case <-started:
			return true
		default:
			return false
		}
	})

	ctl.Close()
	h.waitFor("in-flight inspect cancelled on close", func() bool {
		select {
		case <-canceled:
			return true
		default:
			return false
		}
	})
	ctl.autoWG.Wait()
	if ctl.autoStarted || ctl.autoTimer != nil || ctl.autoCtx != nil || ctl.autoCancel != nil {
		t.Errorf("watcher state not cleared on close: started=%v timer=%v ctx=%v", ctl.autoStarted, ctl.autoTimer != nil, ctl.autoCtx != nil)
	}
	if ctl.autoBusy {
		t.Error("probe still marked busy after Close")
	}

	// A later external change cannot reach the closed controller: no inspect
	// call is made even if the test clock is advanced.
	writeFile(t, stage2, "delta.txt", "delta\n")
	run7z(t, zz, stage2, "a", "-tzip", newZip, "delta.txt")
	if err := os.Rename(newZip, zipPath); err != nil {
		t.Fatal(err)
	}
	before := atomic.LoadInt32(&calls)
	h.tt.Advance(autoRefreshInterval)
	h.tt.Frame()
	if got := atomic.LoadInt32(&calls); got != before {
		t.Errorf("closed controller inspected the changed archive again: %d -> %d", before, got)
	}
}
