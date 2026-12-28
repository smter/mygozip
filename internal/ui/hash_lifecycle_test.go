package appui

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mygozip/internal/command"
	"mygozip/internal/task"
)

// TestHashStateClearedOnClose covers the hash dialog lifecycle: all hash UI
// state belongs to one Controller on the UI thread and Close drops its forms,
// dialog signals and task reference. A closed controller must not hand back a
// stale state or lazily create a new one, so no closed window keeps disposed
// signals reachable.
func TestHashStateClearedOnClose(t *testing.T) {
	hashPrivateEnv(t)
	root := t.TempDir()
	writeFile(t, root, "data.txt", "hello")
	sum := sha256.Sum256([]byte("hello"))
	writeFile(t, root, "data.txt.sha256", hex.EncodeToString(sum[:])+"  data.txt\n")
	h := newHashHarness(t, []string{root})
	h.waitText("data.txt")
	selectActiveRows(t, h, "data.txt")
	// Trigger the real Ask dialog so the state holds a live overwrite form.
	h.ctrl.perform(command.IDArchiveHashSHA256ToFile, command.Params{})
	h.waitText("Checksum file already exists")
	st := h.ctrl.hashState()
	if st == nil || st.overwriteForm == nil {
		t.Fatalf("hash state/form missing before close: st=%p form=%v", st, st != nil && st.overwriteForm != nil)
	}
	// Also put a results task reference in play (only UI state, no task needed).
	h.ctrl.openHashResults("task-lifecycle")
	h.tt.Frame()
	if st.resultsTask != "task-lifecycle" || st.resultsOpen == nil || !st.resultsOpen.Peek() {
		t.Fatalf("results dialog state was not recorded: task=%q open=%v", st.resultsTask, st.resultsOpen != nil && st.resultsOpen.Peek())
	}
	ctrl := h.ctrl
	ctrl.Close()
	if got := ctrl.hashState(); got != nil {
		t.Errorf("closed controller still returns hash state %p", got)
	}
	if st.overwriteForm != nil {
		t.Errorf("closed hash state still retains the overwrite form")
	}
	if st.resultsTask != "" {
		t.Errorf("closed hash state still retains results task %q", st.resultsTask)
	}
	if st.overwriteOpen != nil || st.resultsOpen != nil {
		t.Errorf("closed hash state still retains dialog signals: overwrite=%v results=%v", st.overwriteOpen != nil, st.resultsOpen != nil)
	}
	// A closed controller never recreates state or reopens a results dialog.
	ctrl.openHashResults("after-close")
	if got := ctrl.hashState(); got != nil {
		t.Errorf("closed controller lazily recreated hash state %p", got)
	}
	if st.resultsTask != "" || st.overwriteForm != nil {
		t.Errorf("closed hash state was mutated after close: task=%q form=%v", st.resultsTask, st.overwriteForm != nil)
	}
}

// TestHashCopyIncludesAggregatedFailuresAndKeepsDetails covers the copy summary:
// Copy results and Copy all carry the aggregate "Failures N" count in addition
// to the per-status counts, every entry, every individual failure detail and
// the weak-checksum note. The same aggregate applies to recursive digest
// failures without dropping any detailed line.
func TestHashCopyIncludesAggregatedFailuresAndKeepsDetails(t *testing.T) {
	hashPrivateEnv(t)
	root := t.TempDir()
	writeFile(t, root, "alpha.txt", "abc")
	writeFile(t, root, "beta.txt", "bad")
	writeFile(t, root, "tree/a.txt", "A")
	secretDir := t.TempDir()
	secret := writeFile(t, secretDir, "secret.txt", "SECRET")
	if err := os.Symlink(secret, filepath.Join(root, "tree", "link.txt")); err != nil {
		t.Fatal(err)
	}
	okSum := sha1.Sum([]byte("abc"))
	okHex := hex.EncodeToString(okSum[:])
	mixed := okHex + "  alpha.txt\n" + strings.Repeat("0", 40) + "  beta.txt\n" + strings.Repeat("1", 40) + "  missing.txt\n"
	writeFile(t, root, "mixed.sha1", mixed)
	h := newHashHarness(t, []string{root})
	h.waitText("mixed.sha1")
	selectActiveRows(t, h, "mixed.sha1")
	h.ctrl.perform(command.IDArchiveTestChecksum, command.Params{})
	list := waitHashTerminal(t, h, 1)
	v := list[0]
	if v.State != task.CompletedWithFailures || v.Result == nil || v.Result.Checksum == nil {
		t.Fatalf("mixed verify task = %+v", v)
	}
	if v.Result.Checksum.OK != 1 || v.Result.Checksum.Mismatch != 1 || v.Result.Checksum.Missing != 1 || len(v.Result.Failures) != 2 {
		t.Fatalf("mixed verify counts = %+v failures=%+v", v.Result.Checksum, v.Result.Failures)
	}
	text := h.ctrl.hashTaskText(v)
	aggregate := "OK 1 · Mismatch 1 · Missing 1 · Failures 2"
	wantParts := []string{
		aggregate,
		"[OK] alpha.txt",
		"[Mismatch] beta.txt",
		"[Missing] missing.txt",
		"checksumMismatch",
		"checksumMissing",
		"Weak checksums (SHA1)",
		okHex,
	}
	for _, want := range wantParts {
		if !strings.Contains(text, want) {
			t.Errorf("hashTaskText lacks %q:\n%s", want, text)
		}
	}
	// The terminal row shows the aggregate and weak note; Copy results must
	// carry the same summary plus every detail.
	h.waitText("Weak checksums")
	h.waitText("Failures 2")
	h.click("Copy results")
	clip := h.tt.Clipboard()
	for _, want := range wantParts {
		if !strings.Contains(clip, want) {
			t.Errorf("Copy results clipboard lacks %q:\n%s", want, clip)
		}
	}
	if !strings.Contains(clip, "OK 1 · Mismatch 1 · Missing 1 · Failures 2") {
		t.Errorf("Copy results clipboard lacks the aggregate counts line:\n%s", clip)
	}
	// The results dialog Copy all uses the same full text.
	h.click("View results")
	h.waitText("Hash and checksum results")
	h.click("Copy all")
	clip = h.tt.Clipboard()
	for _, want := range wantParts {
		if !strings.Contains(clip, want) {
			t.Errorf("Copy all clipboard lacks %q:\n%s", want, clip)
		}
	}
	h.click("Close")
	h.waitFor("results dialog closed", func() bool { return !h.ctrl.hashState().resultsOpen.Peek() })

	// Recursive digest with a symlink failure: aggregate "Failures 1" plus the
	// existing per-failure path/code line.
	selectActiveRows(t, h, "tree")
	h.ctrl.perform(command.IDArchiveHashSHA256, command.Params{})
	list = waitHashTerminal(t, h, 2)
	v = list[len(list)-1]
	if v.State != task.CompletedWithFailures || v.Result == nil || len(v.Result.Failures) != 1 {
		t.Fatalf("recursive digest task = %+v", v)
	}
	digestText := h.ctrl.hashTaskText(v)
	for _, want := range []string{"Failures 1", "link.txt", "unsafePath"} {
		if !strings.Contains(digestText, want) {
			t.Errorf("digest copy text lacks %q:\n%s", want, digestText)
		}
	}
	h.ctrl.copyHashTaskByID(v.ID)
	if dclip := h.tt.Clipboard(); !strings.Contains(dclip, "Failures 1") || !strings.Contains(dclip, "link.txt") || !strings.Contains(dclip, "unsafePath") {
		t.Errorf("digest Copy results clipboard = %q", dclip)
	}
	h.assertUIOK()
}
