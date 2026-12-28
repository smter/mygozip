package appui

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/task"
)

// U1-U8 for ticket 124: the checksum overwrite dialog shows the Plan-observed
// target identity, refuses a changed/non-regular/vanished target without a new
// task, and requires a second explicit Replace click after a refresh.

func hashTargetIdentityForm(t *testing.T, h *testHarness) *hashOverwriteForm {
	t.Helper()
	h.waitFor("overwrite form with an identity pin", func() bool {
		st := h.ctrl.hashState()
		return st != nil && st.overwriteForm != nil && st.overwriteForm.targetIdentity.Peek() != ""
	})
	return h.ctrl.hashState().overwriteForm
}

func hashTargetIdentityChecksum(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:]) + "  data.txt\n"
}

func openHashDialogForTarget(t *testing.T, h *testHarness, source string) {
	t.Helper()
	selectActiveRows(t, h, source)
	h.ctrl.perform(command.IDArchiveHashSHA256ToFile, command.Params{})
	h.waitText("Checksum file already exists")
}

func TestHashTargetIdentityUIDisplayAndSwapReconfirm(t *testing.T) {
	root := t.TempDir()
	src := writeFile(t, root, "data.txt", "hello\n")
	target := writeFile(t, root, "data.txt.sha256", "USER DATA TO PROTECT\n")
	h := newHashHarness(t, []string{root})
	h.waitText("data.txt")
	openHashDialogForTarget(t, h, "data.txt")
	form := hashTargetIdentityForm(t, h)
	oldPin := form.targetIdentity.Peek()
	if !strings.HasPrefix(oldPin, "v1:") {
		t.Fatalf("target identity = %q, want a safefs v1 identity", oldPin)
	}
	h.waitText("Target file identity")
	h.waitFor("the dialog shows the pinned identity", func() bool { return h.tt.HasText(oldPin) })

	// Swap the target for a new inode while the dialog is open. The first
	// Replace must not queue a task or touch the new file; the dialog refreshes
	// the pin and requires the user to click Replace again.
	writeFile(t, root, "swap.tmp", "SECOND USER DATA TO PROTECT\n")
	if err := os.Rename(filepath.Join(root, "swap.tmp"), target); err != nil {
		t.Fatal(err)
	}
	h.click("Replace")
	h.waitFor("target pin refreshed after swap", func() bool {
		st := h.ctrl.hashState()
		return st != nil && st.overwriteForm == form && form.targetIdentity.Peek() != "" && form.targetIdentity.Peek() != oldPin
	})
	newPin := form.targetIdentity.Peek()
	if newPin == oldPin {
		t.Fatalf("pin did not refresh: %q", newPin)
	}
	if got := len(h.tasks()); got != 0 {
		t.Fatalf("first Replace queued a task after target swap: %d", got)
	}
	if got := readText(t, target); got != "SECOND USER DATA TO PROTECT\n" {
		t.Fatalf("first Replace overwrote the swapped target: %q", got)
	}
	if notice := form.notice.Get(); !strings.Contains(strings.ToLower(notice), "changed") {
		t.Fatalf("swap notice = %q, want changed message", notice)
	}
	if got := readText(t, src); got != "hello\n" {
		t.Fatalf("source changed before re-confirmation: %q", got)
	}

	// The second click is the explicit re-confirmation and replaces the new target.
	h.click("Replace")
	list := waitHashTerminal(t, h, 1)
	v := list[0]
	if v.CommandID != command.IDArchiveHashSHA256ToFile || v.State != task.Completed || v.Result == nil {
		t.Fatalf("reconfirmed replace task = %+v", v)
	}
	if got := readText(t, target); got != hashTargetIdentityChecksum("hello\n") {
		t.Fatalf("reconfirmed target = %q", got)
	}
	if got := readText(t, src); got != "hello\n" {
		t.Fatalf("source changed after reconfirm: %q", got)
	}
}

func TestHashTargetIdentityUISameInodeAndQueuedSwap(t *testing.T) {
	// Same-inode content changes keep the identity and are replaced by one click.
	root := t.TempDir()
	src := writeFile(t, root, "data.txt", "hello\n")
	target := writeFile(t, root, "data.txt.sha256", "OLD TARGET\n")
	h := newHashHarness(t, []string{root})
	h.waitText("data.txt")
	openHashDialogForTarget(t, h, "data.txt")
	form := hashTargetIdentityForm(t, h)
	pin := form.targetIdentity.Peek()
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("IN-PLACE CONTENT\n"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if form.targetIdentity.Peek() != pin {
		t.Fatalf("in-place write changed the displayed pin: %q -> %q", pin, form.targetIdentity.Peek())
	}
	h.click("Replace")
	list := waitHashTerminal(t, h, 1)
	v := list[0]
	if v.CommandID != command.IDArchiveHashSHA256ToFile || v.State != task.Completed || v.Result == nil {
		t.Fatalf("same-inode replace task = %+v", v)
	}
	if got := readText(t, target); got != hashTargetIdentityChecksum("hello\n") {
		t.Fatalf("same-inode target = %q", got)
	}
	if readText(t, src) != "hello\n" {
		t.Fatalf("source changed during same-inode replace")
	}

	// A queued Replace whose target is swapped before Run must fail instead of
	// re-authorizing the new inode. The directory lock is held by a controlled
	// platform trash (no real OS Trash); target B must remain untouched.
	qRoot := t.TempDir()
	locked := filepath.Join(qRoot, "locked")
	qSrc := writeFile(t, locked, "queued.txt", "queued source\n")
	qTarget := writeFile(t, locked, "queued.txt.sha256", "OLD QUEUED TARGET\n")
	writeFile(t, locked, "victim.txt", "victim\n")
	bucket := t.TempDir()
	plat := &holdTrashPlatform{bucket: bucket, release: make(chan struct{}), started: make(chan struct{})}
	gates := hashGates()
	gates[archive.GateFileOps] = true
	hq := newHashHarnessWithPlatform(t, []string{qRoot}, gates, plat)
	hq.waitText("locked")
	hq.ctrl.navigateFS(hq.ctrl.activePane(), locked)
	hq.waitText("victim.txt")
	hq.waitText("queued.txt")
	selectActiveRows(t, hq, "victim.txt")
	hq.ctrl.perform(command.IDFileDelete, command.Params{})
	hq.waitFor("delete confirmation", func() bool { return hq.ctrl.fileOpState().deleteOpen.Peek() })
	hq.click("Move to Trash")
	hq.waitFor("trash task started", func() bool {
		select {
		case <-plat.started:
			return true
		default:
			return false
		}
	})
	selectActiveRows(t, hq, "queued.txt")
	hq.ctrl.perform(command.IDArchiveHashSHA256ToFile, command.Params{})
	hq.waitText("Checksum file already exists")
	qForm := hashTargetIdentityForm(t, hq)
	qPin := qForm.targetIdentity.Peek()
	if qPin == "" {
		t.Fatal("queued target had no pin")
	}
	hq.click("Replace")
	var checksumID string
	hq.waitFor("checksum queued behind the directory lock", func() bool {
		for _, v := range hq.tasks() {
			if v.CommandID == command.IDArchiveHashSHA256ToFile && v.State == task.Queued {
				checksumID = v.ID
				return true
			}
		}
		return false
	})
	if qPin == "" {
		t.Fatal("queued target pin disappeared")
	}
	writeFile(t, locked, "swap-queued.tmp", "QUEUED TARGET SWAPPED\n")
	if err := os.Rename(filepath.Join(locked, "swap-queued.tmp"), qTarget); err != nil {
		t.Fatal(err)
	}
	close(plat.release)
	hq.waitFor("queued checksum failed", func() bool {
		v, ok := hashTaskByID(hq.tasks(), checksumID)
		return ok && v.State.IsTerminal()
	})
	v, _ = hashTaskByID(hq.tasks(), checksumID)
	if v.State != task.Failed || v.Error == nil || v.Error.Code != enginehost.CodeConflict {
		t.Fatalf("queued checksum after target swap = %+v", v)
	}
	if got := readText(t, qTarget); got != "QUEUED TARGET SWAPPED\n" {
		t.Fatalf("queued checksum overwrote the swapped target: %q", got)
	}
	if got := readText(t, qSrc); got != "queued source\n" {
		t.Fatalf("queued checksum changed source: %q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(locked, ".mygozip-staging-*")); len(left) != 0 {
		t.Fatalf("staging left behind: %v", left)
	}
}

func TestHashTargetIdentityUINonRegular(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, root string) (target, victim string)
	}{
		{"directory", func(t *testing.T, root string) (string, string) {
			target := filepath.Join(root, "plain.txt.sha256")
			if err := os.Mkdir(target, 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, target, "keep.bin", "keep\n")
			return target, ""
		}},
		{"symlink", func(t *testing.T, root string) (string, string) {
			victim := writeFile(t, root, "victim.bin", "victim\n")
			target := filepath.Join(root, "plain.txt.sha256")
			if err := os.Symlink(victim, target); err != nil {
				t.Fatal(err)
			}
			return target, victim
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, root, "plain.txt", "plain\n")
			target, victim := tc.setup(t, root)
			h := newHashHarness(t, []string{root})
			h.waitText("plain.txt")
			openHashDialogForTarget(t, h, "plain.txt")
			h.waitText("not a regular file")
			st := h.ctrl.hashState()
			if st == nil || st.overwriteForm == nil || st.overwriteForm.targetIdentity.Peek() != "" {
				t.Fatalf("non-regular target has a replaceable pin: st=%+v", st)
			}
			if info, ok := h.tt.AccessByRole(ui.RoleButton, "Replace"); !ok || !info.Disabled {
				t.Fatalf("Replace button for non-regular target = ok:%v disabled:%v, want disabled", ok, info.Disabled)
			}
			if got := len(h.tasks()); got != 0 {
				t.Fatalf("non-regular confirmation queued a task: %d", got)
			}
			if tc.name == "directory" {
				if got := readText(t, filepath.Join(target, "keep.bin")); got != "keep\n" {
					t.Fatalf("directory target changed: %q", got)
				}
			}
			if tc.name == "symlink" {
				if got := readText(t, victim); got != "victim\n" {
					t.Fatalf("symlink victim changed: %q", got)
				}
				if li, err := os.Lstat(target); err != nil || li.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("symlink target changed: li=%v err=%v", li, err)
				}
			}
			if got := readText(t, filepath.Join(root, "plain.txt")); got != "plain\n" {
				t.Fatalf("source changed: %q", got)
			}
			h.click("Cancel")
			h.waitFor("non-regular dialog cancelled", func() bool { return !h.ctrl.hashState().overwriteOpen.Peek() })
			if got := len(h.tasks()); got != 0 {
				t.Fatalf("cancelled non-regular dialog queued a task: %d", got)
			}
		})
	}
}

func TestHashTargetIdentityUIChangedAndGone(t *testing.T) {
	// A regular target that becomes a directory while the dialog is open: the
	// first Replace is refused, the pin is cleared and Replace is disabled.
	root := t.TempDir()
	writeFile(t, root, "data.txt", "hello\n")
	target := writeFile(t, root, "data.txt.sha256", "OLD TARGET\n")
	h := newHashHarness(t, []string{root})
	h.waitText("data.txt")
	openHashDialogForTarget(t, h, "data.txt")
	form := hashTargetIdentityForm(t, h)
	if form.targetIdentity.Peek() == "" {
		t.Fatal("regular target had no pin")
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, target, "keep.bin", "keep\n")
	h.click("Replace")
	h.waitFor("pin cleared after target became a directory", func() bool {
		st := h.ctrl.hashState()
		return st != nil && st.overwriteForm == form && form.targetIdentity.Peek() == "" && form.notice.Get() != ""
	})
	if got := len(h.tasks()); got != 0 {
		t.Fatalf("Replace queued a task after target became a directory: %d", got)
	}
	if got := readText(t, filepath.Join(target, "keep.bin")); got != "keep\n" {
		t.Fatalf("directory target changed: %q", got)
	}
	if info, ok := h.tt.AccessByRole(ui.RoleButton, "Replace"); !ok || !info.Disabled {
		t.Fatalf("Replace after directory refresh = ok:%v disabled:%v, want disabled", ok, info.Disabled)
	}
	h.click("Cancel")
	h.waitFor("changed-target dialog cancelled", func() bool { return !h.ctrl.hashState().overwriteOpen.Peek() })

	// A target that disappears while the dialog is open: no task and no new
	// checksum file is created; the dialog reports that the target is gone.
	gRoot := t.TempDir()
	writeFile(t, gRoot, "data.txt", "hello\n")
	gTarget := writeFile(t, gRoot, "data.txt.sha256", "OLD TARGET\n")
	gh := newHashHarness(t, []string{gRoot})
	gh.waitText("data.txt")
	openHashDialogForTarget(t, gh, "data.txt")
	gForm := hashTargetIdentityForm(t, gh)
	if err := os.Remove(gTarget); err != nil {
		t.Fatal(err)
	}
	gh.click("Replace")
	gh.waitFor("gone-target pin cleared", func() bool {
		st := gh.ctrl.hashState()
		return st != nil && st.overwriteForm == gForm && gForm.targetIdentity.Peek() == "" && gForm.notice.Get() != ""
	})
	if got := len(gh.tasks()); got != 0 {
		t.Fatalf("Replace queued a task after target vanished: %d", got)
	}
	if _, err := os.Lstat(gTarget); !os.IsNotExist(err) {
		t.Fatalf("vanished target was auto-created: %v", err)
	}
	if notice := strings.ToLower(gForm.notice.Get()); !strings.Contains(notice, "no longer exists") {
		t.Fatalf("gone target notice = %q, want no-longer-exists message", gForm.notice.Get())
	}
	if info, ok := gh.tt.AccessByRole(ui.RoleButton, "Replace"); !ok || !info.Disabled {
		t.Fatalf("Replace after vanished target = ok:%v disabled:%v, want disabled", ok, info.Disabled)
	}
	gh.click("Cancel")
	gh.waitFor("gone-target dialog cancelled", func() bool { return !gh.ctrl.hashState().overwriteOpen.Peek() })
}
