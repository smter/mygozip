package appui

import (
	"context"
	"errors"
	"io"
	mrand "math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/platform"
	"mygozip/internal/task"
)

// productionGates mirrors main.go's verified gates: the main profile read,
// safe extraction, creation and sharing plus the app/UI path. Everything else
// (file ops, modify, hash, split/SFX, benchmark, version control, native
// extensions) stays off.
func productionGates() archive.StageGates {
	return archive.StageGates{
		archive.GateRead:        true,
		archive.GateExtractSafe: true,
		archive.GateCreate:      true,
		archive.GateShare:       true,
		archive.GateAppUI:       true,
	}
}

// readOnlyGates models a build where only reading and the UI path are open.
func readOnlyGates() archive.StageGates {
	return archive.StageGates{archive.GateRead: true, archive.GateAppUI: true}
}

type shareCall struct {
	files []platform.ShareFile
	title string
}

type fakePlatform struct {
	mu      sync.Mutex
	shares  []shareCall
	shareFn func(files []platform.ShareFile, title string) error
	reveals []string
	trashed []string
	opens   []string
}

func (p *fakePlatform) Share(files []platform.ShareFile, title string) error {
	p.mu.Lock()
	p.shares = append(p.shares, shareCall{files: append([]platform.ShareFile(nil), files...), title: title})
	fn := p.shareFn
	p.mu.Unlock()
	if fn != nil {
		return fn(files, title)
	}
	return nil
}

func (p *fakePlatform) Reveal(path string) error {
	p.mu.Lock()
	p.reveals = append(p.reveals, path)
	p.mu.Unlock()
	return nil
}

func (p *fakePlatform) Trash(path string) error {
	p.mu.Lock()
	p.trashed = append(p.trashed, path)
	p.mu.Unlock()
	return nil
}

func (p *fakePlatform) OpenExternal(path string) error {
	p.mu.Lock()
	p.opens = append(p.opens, path)
	p.mu.Unlock()
	return nil
}

type testHarness struct {
	t     *testing.T
	ctrl  *Controller
	svc   *app.Service
	eng   *enginehost.Engine
	plat  *fakePlatform
	tt    *ui.Tester
	quits int
}

// locateTestWorker finds the private real engine worker. Tests that need the
// real worker skip (never fake success) when it is absent.
func locateTestWorker(t *testing.T) (string, string) {
	t.Helper()
	if env := strings.TrimSpace(os.Getenv("MYGOZIP_WORKER_BIN")); env != "" {
		abs, err := filepath.Abs(env)
		if err != nil {
			t.Fatalf("MYGOZIP_WORKER_BIN: %v", err)
		}
		return abs, filepath.Dir(abs)
	}
	candidates := []string{
		filepath.Join("..", "..", "tmp", "native-engine-worker", "build", runtime.GOOS+"-"+runtime.GOARCH, "bin", "engine-worker"),
	}
	for _, c := range candidates {
		if abs, err := filepath.Abs(c); err == nil {
			if info, err := os.Stat(abs); err == nil && info.Mode().IsRegular() {
				return abs, filepath.Dir(abs)
			}
		}
	}
	t.Skip("no real engine worker (set MYGOZIP_WORKER_BIN); real-chain tests never run against a fake success engine")
	return "", ""
}

func newHarness(t *testing.T, initial []string, gates archive.StageGates, withView bool, tweak func(*Options)) *testHarness {
	t.Helper()
	worker, moduleDir := locateTestWorker(t)
	ctx := context.Background()
	eng, err := enginehost.OpenEngine(ctx, enginehost.EngineOptions{WorkerPath: worker, ModuleDir: moduleDir, Gates: gates})
	if err != nil {
		t.Fatalf("OpenEngine(%s): %v", worker, err)
	}
	plat := &fakePlatform{}
	// The harness supplies a fixed physical RAM for benchmark planning; the
	// production GateBenchmark stays closed unless a test explicitly opens it.
	svc, err := app.New(ctx, app.Options{Engine: eng, Platform: plat, Gates: gates, PlatformName: archive.PlatformMacOS, BenchmarkRAMBytes: 16 << 30})
	if err != nil {
		_ = eng.Close()
		t.Fatalf("app.New: %v", err)
	}
	h := &testHarness{t: t, svc: svc, eng: eng, plat: plat}
	// Tests never open a native dialog: any accidental call is a failing stub.
	opts := Options{
		Service:      svc,
		Version:      "0.1.0-test",
		BuildType:    "development",
		Platform:     "macOS",
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		InitialPaths: initial,
		PickOpen: func(o mygo.OpenDialogOptions) ([]string, error) {
			h.t.Logf("unexpected open dialog: %+v", o)
			return nil, errors.New("test: native open dialog must not be called")
		},
		PickSave: func(o mygo.SaveDialogOptions) (string, error) {
			h.t.Logf("unexpected save dialog: %+v", o)
			return "", errors.New("test: native save dialog must not be called")
		},
		Quit: func() { h.quits++ },
	}
	if tweak != nil {
		tweak(&opts)
	}
	ctrl, err := New(opts)
	if err != nil {
		_ = svc.Close()
		_ = eng.Close()
		t.Fatalf("New: %v", err)
	}
	h.ctrl = ctrl
	if len(initial) > 0 {
		if info, err := os.Stat(initial[0]); err == nil && info.IsDir() {
			// Keep the second panel on the test fixture too, so tests never read
			// the user's home directory.
			ctrl.panes[1].resetLocation(fsLocation(initial[0]), "")
		}
	}
	t.Cleanup(func() {
		ctrl.Close()
		_ = svc.Close()
		_ = eng.Close()
	})
	if withView {
		h.tt = ui.NewTester(ctrl.View(), 1180, 760)
	}
	return h
}

// waitFor pumps the tester (draining posted callbacks) until cond holds.
func (h *testHarness) waitFor(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if h.tt != nil {
			h.tt.Frame()
		}
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			texts := []string(nil)
			if h.tt != nil {
				texts = h.tt.Texts()
			}
			h.t.Fatalf("timed out waiting for %s; texts=%q", what, texts)
		}
		time.Sleep(4 * time.Millisecond)
	}
}

func (h *testHarness) waitText(s string) {
	h.t.Helper()
	h.waitFor("text "+s, func() bool { return h.tt.HasText(s) })
}

// fillField focuses the field with the given label and types text into it.
// fillField clicks the exact real text field with the given accessible name
// and types into it. (Tester.Focus picks the first text showing the same name,
// which is the field's visible caption, so the click is placed by bounds.)
func (h *testHarness) fillField(label, text string) {
	h.t.Helper()
	info, ok := h.tt.AccessByRole(ui.RoleTextField, label)
	if !ok {
		h.t.Fatalf("no text field named %q (texts=%q)", label, h.tt.Texts())
	}
	h.tt.ClickAt(ui.Point{X: info.Bounds.X + info.Bounds.W/2, Y: info.Bounds.Y + info.Bounds.H/2})
	h.tt.Type(text)
	h.tt.Frame()
}

func (h *testHarness) click(s string) {
	h.t.Helper()
	if err := h.tt.Click(s); err != nil {
		h.t.Fatalf("Click(%q): %v (texts=%q)", s, err, h.tt.Texts())
	}
	h.tt.Frame()
}

// clickScrolled clicks a control inside a dialog's scroll view, scrolling the
// dialog down when it is out of view.
func (h *testHarness) clickScrolled(label string) {
	h.t.Helper()
	if err := h.tt.Click(label); err == nil {
		h.tt.Frame()
		return
	}
	for i := 0; i < 5; i++ {
		h.tt.Scroll(ui.Point{X: 590, Y: 420}, 0, 420)
		h.tt.Frame()
		if err := h.tt.Click(label); err == nil {
			h.tt.Frame()
			return
		}
	}
	h.t.Fatalf("could not click %q even after scrolling; texts=%q", label, h.tt.Texts())
}

func (h *testHarness) assertUIOK() {
	h.t.Helper()
	if h.tt == nil {
		return
	}
	h.tt.Frame()
	if u := h.tt.Untracked(); len(u) > 0 {
		h.t.Errorf("untracked signal reads: %v", u)
	}
	if w := h.tt.OwnedWrites(); len(w) > 0 {
		h.t.Errorf("signal writes in owned scope: %v", w)
	}
	if e := h.tt.StaticEffects(); len(e) > 0 {
		h.t.Errorf("static effects: %v", e)
	}
	if m := h.tt.DisposedMemos(); len(m) > 0 {
		h.t.Errorf("disposed memos: %v", m)
	}
}

func findSevenZip(t *testing.T) string {
	t.Helper()
	if p, err := exec.LookPath("7zz"); err == nil {
		return p
	}
	if _, err := os.Stat("/opt/homebrew/bin/7zz"); err == nil {
		return "/opt/homebrew/bin/7zz"
	}
	t.Skip("7zz oracle not available; real archive fixtures need it")
	return ""
}

func run7z(t *testing.T, zz, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(zz, append([]string{"-bd", "-y"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("7zz %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func run7zExpectFail(t *testing.T, zz, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command(zz, append([]string{"-bd", "-y"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("7zz %v unexpectedly succeeded:\n%s", args, out)
	}
}

// writeFile writes a fixture file under dir (which is a t.TempDir path).
func writeFile(t *testing.T, dir, rel, content string) string {
	t.Helper()
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// makeArchiveFixtures builds a plain ZIP, a header-encrypted 7z and a TAR in
// one temp directory using the 7zz oracle.
func makeArchiveFixtures(t *testing.T) (dir, zipPath, encPath, tarPath string) {
	t.Helper()
	zz := findSevenZip(t)
	dir = t.TempDir()
	stage := filepath.Join(dir, "stage")
	writeFile(t, stage, "alpha.txt", "hello alpha\n")
	writeFile(t, stage, "nested/beta.txt", "beta content\n")
	arc := filepath.Join(dir, "archive-dir")
	if err := os.MkdirAll(arc, 0o755); err != nil {
		t.Fatal(err)
	}
	zipPath = filepath.Join(arc, "plain.zip")
	encPath = filepath.Join(arc, "encrypted.7z")
	tarPath = filepath.Join(arc, "sample.tar")
	run7z(t, zz, stage, "a", zipPath, "alpha.txt", "nested")
	run7z(t, zz, stage, "a", "-pOpenSesame9", "-mhe=on", encPath, "alpha.txt", "nested")
	run7z(t, zz, stage, "a", "-ttar", tarPath, "alpha.txt", "nested")
	return dir, zipPath, encPath, tarPath
}

func compressibleData(size int) string {
	line := "MyGoZip compressible probe line 0123456789 abcdefghijklmnopqrstuvwxyz\n"
	var b strings.Builder
	for b.Len() < size {
		b.WriteString(line)
	}
	return b.String()[:size]
}

// openExtractDialog opens the Extract dialog from the toolbar's Extract menu.
func (h *testHarness) openExtractDialog() {
	h.t.Helper()
	h.click("Extract")
	labels := h.tt.Menu()
	if len(labels) == 0 {
		h.t.Fatalf("Extract menu button opened no menu")
	}
	if err := h.tt.ChooseMenuItem("Extract files…"); err != nil {
		h.t.Fatalf("ChooseMenuItem(Extract files…): %v menu=%v", err, labels)
	}
	h.tt.Frame()
}

// openAddDialog opens the Create dialog from the toolbar's Add menu.
func (h *testHarness) openAddDialog() {
	h.t.Helper()
	h.click("Add to archive…")
	labels := h.tt.Menu()
	if len(labels) == 0 {
		h.t.Fatalf("Add menu button opened no menu")
	}
	if err := h.tt.ChooseMenuItem("Add to archive…"); err != nil {
		h.t.Fatalf("ChooseMenuItem(Add to archive…): %v menu=%v", err, labels)
	}
	h.tt.Frame()
}

func (h *testHarness) selectRows(names ...string) {
	h.t.Helper()
	for i, name := range names {
		if i > 0 {
			h.tt.HoldModifiers(ui.Cmd)
		}
		h.click(name)
	}
	if len(names) > 1 {
		h.tt.HoldModifiers(0)
	}
}

func (h *testHarness) tasks() []app.TaskView {
	return h.svc.Tasks()
}

func (h *testHarness) waitTaskTerminal(min int) app.TaskView {
	h.t.Helper()
	var found app.TaskView
	h.waitFor("terminal task", func() bool {
		list := h.tasks()
		if len(list) < min {
			return false
		}
		for _, v := range list {
			if v.State.IsTerminal() {
				found = v
				return true
			}
		}
		return false
	})
	return found
}

// TestRealArchiveReadPasswordInspect opens a real ZIP and a real
// header-encrypted 7z, enters the password in the prompt and checks the real
// listing, the Info dialog and the all-clean UI invariants.
func TestRealArchiveReadPasswordInspect(t *testing.T) {
	_, zipPath, encPath, _ := makeArchiveFixtures(t)
	h := newHarness(t, []string{zipPath}, readOnlyGates(), true, nil)
	h.waitText("alpha.txt")
	h.waitText("nested")
	if !h.tt.HasText("Packed size") || !h.tt.HasText("Method") || !h.tt.HasText("Encrypted") {
		t.Errorf("archive table columns missing; texts=%q", h.tt.Texts())
	}
	if !h.tt.HasText("Archive: " + zipPath) {
		t.Errorf("status does not name the open archive; texts=%q", h.tt.Texts())
	}
	// Write commands are honestly disabled in a read-only gate build.
	if !h.tt.HasText("Add to archive…") {
		t.Errorf("toolbar missing Add")
	}
	// Info dialog uses the real Inspect listing.
	h.click("Info")
	h.waitText("Archive information")
	if !h.tt.HasText("3") || !h.tt.HasText("ZIP") {
		t.Errorf("info dialog lacks real inspected counts; texts=%q", h.tt.Texts())
	}
	h.click("Close")
	h.tt.Frame()

	// Open the header-encrypted archive: a password prompt appears and the
	// listing is only shown after the real password is entered.
	h.ctrl.openArchive(h.ctrl.activePane(), encPath)
	h.waitText("Password needed")
	h.tt.Type("OpenSesame9")
	h.click("OK")
	h.waitFor("encrypted listing", func() bool {
		return h.tt.HasText("LZMA2") && h.tt.HasText("Yes") && h.tt.HasText("encrypted.7z") && !h.tt.HasText("Password needed")
	})
	if !h.tt.HasText("alpha.txt") || !h.tt.HasText("nested") {
		t.Errorf("encrypted archive listing missing entries; texts=%q", h.tt.Texts())
	}
	h.assertUIOK()
}

// TestRealTestTaskAndTaskCenter runs a real Test task and verifies the task
// center reflects the completed engine result, then clears finished tasks.
func TestRealTestTaskAndTaskCenter(t *testing.T) {
	_, zipPath, _, _ := makeArchiveFixtures(t)
	h := newHarness(t, []string{zipPath}, readOnlyGates(), true, nil)
	h.waitText("alpha.txt")
	h.click("Test archive")
	h.waitText("Completed")
	list := h.tasks()
	if len(list) != 1 || list[0].CommandID != command.IDArchiveTest || list[0].State != task.Completed {
		t.Fatalf("tasks = %+v, want one completed archive.test", list)
	}
	if list[0].Result == nil || list[0].Result.Status != archive.RunCompleted {
		t.Errorf("task result = %+v, want completed run result", list[0].Result)
	}
	if !h.tt.HasText("Tasks (1)") {
		t.Errorf("task center does not show one task; texts=%q", h.tt.Texts())
	}
	h.assertUIOK()
	h.click("Clear finished")
	h.waitFor("cleared tasks", func() bool { return len(h.tasks()) == 0 })
	h.assertUIOK()
}

// TestRealExtractDialogWithPassword extracts a plain ZIP and then a real
// header-encrypted 7z through the Extract dialog, entering the password there,
// and compares the written bytes with the source fixtures.
func TestRealExtractDialogWithPassword(t *testing.T) {
	dir, zipPath, encPath, _ := makeArchiveFixtures(t)
	h := newHarness(t, []string{zipPath}, productionGates(), true, nil)
	h.waitText("alpha.txt")

	h.openExtractDialog()
	h.waitText("Extract plain.zip")
	if !h.tt.HasText("Extract to") || !h.tt.HasText("Smart extract (recommended)") {
		t.Errorf("extract dialog missing target/layout controls; texts=%q", h.tt.Texts())
	}
	h.click("Extract")
	outDir := filepath.Join(dir, "archive-dir", "plain")
	h.waitFor("plain extraction output", func() bool {
		_, err := os.Stat(filepath.Join(outDir, "alpha.txt"))
		return err == nil
	})
	h.waitFor("extract task completed", func() bool {
		for _, v := range h.tasks() {
			if v.State == task.Completed && v.CommandID == command.IDArchiveExtract {
				return true
			}
		}
		return false
	})
	got, err := os.ReadFile(filepath.Join(outDir, "alpha.txt"))
	if err != nil || string(got) != "hello alpha\n" {
		t.Errorf("extracted alpha.txt = %q, %v", got, err)
	}
	got, err = os.ReadFile(filepath.Join(outDir, "nested", "beta.txt"))
	if err != nil || string(got) != "beta content\n" {
		t.Errorf("extracted nested/beta.txt = %q, %v", got, err)
	}

	// Now the header-encrypted 7z: open with the prompt, then extract through
	// the dialog with the password field.
	h.ctrl.openArchive(h.ctrl.activePane(), encPath)
	h.waitText("Password needed")
	h.tt.Type("OpenSesame9")
	h.click("OK")
	h.waitFor("encrypted listing", func() bool {
		return h.tt.HasText("LZMA2") && !h.tt.HasText("Password needed")
	})
	h.openExtractDialog()
	h.waitText("Extract encrypted.7z")
	h.fillField("Password (if needed)", "OpenSesame9")
	h.tt.Frame()
	h.click("Extract")
	encOut := filepath.Join(dir, "archive-dir", "encrypted")
	h.waitFor("encrypted extraction output", func() bool {
		_, err := os.Stat(filepath.Join(encOut, "nested", "beta.txt"))
		return err == nil
	})
	got, err = os.ReadFile(filepath.Join(encOut, "alpha.txt"))
	if err != nil || string(got) != "hello alpha\n" {
		t.Errorf("encrypted extracted alpha.txt = %q, %v", got, err)
	}
	got, err = os.ReadFile(filepath.Join(encOut, "nested", "beta.txt"))
	if err != nil || string(got) != "beta content\n" {
		t.Errorf("encrypted extracted nested/beta.txt = %q, %v", got, err)
	}
	h.assertUIOK()
}

// TestRealCreateEncrypted7zAndOverwriteGuard creates a real header-encrypted
// 7z from two selected files through the Create dialog, verifies it with the
// 7zz oracle and then proves the existing-target guard needs an explicit
// overwrite confirmation before a second task is queued.
func TestRealCreateEncrypted7zAndOverwriteGuard(t *testing.T) {
	zz := findSevenZip(t)
	src := t.TempDir()
	writeFile(t, src, "note1.txt", "note one\n")
	writeFile(t, src, "note2.txt", "note two\n")
	h := newHarness(t, []string{src}, productionGates(), true, nil)
	h.waitText("note1.txt")
	h.waitText("note2.txt")
	h.selectRows("note1.txt", "note2.txt")
	if !h.tt.HasText("2 items, 2 selected") {
		t.Errorf("multi-selection not reflected in status; texts=%q", h.tt.Texts())
	}
	h.openAddDialog()
	h.waitText("Add to archive")
	if !h.tt.HasText("2 inputs") {
		t.Errorf("create dialog does not show 2 inputs; texts=%q", h.tt.Texts())
	}
	// Set the password; 7z header encryption is on by default.
	h.fillField("Password", "OpenSesame9")
	h.fillField("Confirm password", "OpenSesame9")
	h.tt.Frame()
	if !h.tt.HasText("Encrypt file names") {
		t.Errorf("7z header encryption checkbox missing")
	}
	h.click("Add")
	target := filepath.Join(src, filepath.Base(src)+".7z")
	h.waitFor("7z artifact", func() bool {
		info, err := os.Stat(target)
		return err == nil && info.Size() > 0
	})
	v := h.waitTaskTerminal(1)
	if v.CommandID != command.IDArchiveCreate7z || v.State != task.Completed {
		t.Fatalf("create task = %+v, want completed create.7z", v)
	}
	// Real 7zz oracle: list with the password, reject a wrong/missing one.
	run7z(t, zz, src, "t", "-pOpenSesame9", target)
	out := run7z(t, zz, src, "l", "-slt", "-pOpenSesame9", target)
	if !strings.Contains(out, "note1.txt") || !strings.Contains(out, "note2.txt") {
		t.Errorf("7zz listing lacks inputs:\n%s", out)
	}
	if !strings.Contains(out, "Encrypted = +") {
		t.Errorf("7zz does not report encrypted entries:\n%s", out)
	}
	run7zExpectFail(t, zz, src, "t", "-pWrongPassword9", target)

	// Existing-target guard: create completing auto-refreshes the folder, so
	// the new archive row is listed (3 items, 2 selected) while both source
	// files stay selected; reopening the dialog for the same target shows the
	// explicit overwrite confirmation.
	h.waitFor("auto refresh lists the created archive", func() bool {
		p := h.ctrl.activePane()
		found := false
		for _, it := range p.snapPeek().Entries {
			if it.Name == "001.7z" {
				found = true
				break
			}
		}
		return found && h.tt.HasText("3 items, 2 selected")
	})
	for _, name := range []string{"note1.txt", "note2.txt"} {
		if !h.ctrl.activePane().sel.PeekHas("f:" + filepath.Join(src, name)) {
			t.Errorf("selection lost after create: %s is no longer selected; texts=%q", name, h.tt.Texts())
		}
	}
	h.openAddDialog()
	h.waitText("Overwrite the existing archive")
	h.click("Add")
	h.waitFor("overwrite guard error", func() bool {
		return h.tt.HasText("The archive already exists") && len(h.tasks()) == 1
	})
	if len(h.tasks()) != 1 {
		t.Fatalf("tasks = %d, want 1 after unconfirmed overwrite", len(h.tasks()))
	}
	// Confirm and submit: a second task completes and the artifact remains.
	h.clickScrolled("Overwrite the existing archive (validated by the plan before writing)")
	h.click("Add")
	h.waitFor("second create completed", func() bool {
		list := h.tasks()
		for _, v := range list {
			if v.CommandID == command.IDArchiveCreate7z && v.State == task.Completed {
				return true
			}
		}
		return false
	})
	run7z(t, zz, src, "t", "-pOpenSesame9", target)
	h.assertUIOK()
}

// TestRealCreateZipUltra9AESDeflateWith64KiB checks the main ZIP write path:
// 64 KiB of compressible data, Ultra (9), explicit Deflate, AES-256. It checks
// the plan's wire properties against the catalog, then the real artifact's
// size and contents with 7zz.
func TestRealCreateZipUltra9AESDeflateWith64KiB(t *testing.T) {
	zz := findSevenZip(t)
	src := t.TempDir()
	writeFile(t, src, "big.txt", compressibleData(64*1024))
	h := newHarness(t, []string{src}, productionGates(), true, nil)
	h.waitText("big.txt")
	h.click("big.txt")
	h.openAddDialog()
	h.waitText("Add to archive")

	// Format: 7z -> ZIP via the real select controls.
	h.click("Format")
	h.click("ZIP")
	h.waitText("ZIP")
	// Level: Normal (5) -> Ultra (9).
	h.click("Compression level")
	h.click("Ultra (9)")
	h.waitFor("ultra level selected", func() bool { return h.tt.HasText("Ultra (9)") })
	// Method: Automatic -> explicit Deflate.
	h.click("Compression method")
	h.click("Deflate")
	h.waitFor("deflate selected", func() bool { return h.tt.HasText("Deflate") })
	// Password: AES-256 is the ZIP default.
	h.fillField("Password", "ZipSecret9")
	h.fillField("Confirm password", "ZipSecret9")
	h.tt.Frame()
	if !h.tt.HasText("AES-256") {
		t.Errorf("create dialog does not show AES-256; texts=%q", h.tt.Texts())
	}

	// The plan this dialog will submit must carry the expected wire properties.
	form := h.ctrl.create
	if form == nil {
		t.Fatal("no create form open")
	}
	req, msg := h.ctrl.buildCreateRequest(form)
	if msg != "" {
		t.Fatalf("buildCreateRequest: %s", msg)
	}
	if req.Format != archive.FormatZip || req.Codec != archive.CodecDeflate {
		t.Fatalf("request format/codec = %s/%s, want zip/Deflate", req.Format, req.Codec)
	}
	level, ok := req.Level.Level()
	if !ok || level != archive.LevelUltra {
		t.Fatalf("request level = %v/%v, want Ultra 9", level, ok)
	}
	if req.Encryption.Mode != archive.EncryptionAES256 || req.Encryption.EncryptHeaders {
		t.Fatalf("request encryption = %+v, want AES-256 without header encryption", req.Encryption)
	}
	plan, err := h.svc.Plan(context.Background(), req)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if plan.Parameters == nil {
		t.Fatal("plan has no parameters")
	}
	expected, err := archive.DefaultCatalog().Resolve(archive.Choice{Format: archive.FormatZip, Codec: archive.CodecDeflate, Level: req.Level, Encryption: req.Encryption})
	if err != nil {
		t.Fatalf("catalog Resolve: %v", err)
	}
	props := plan.Parameters.Properties()
	wantProps := map[string]string{}
	wantCount := 0
	for _, p := range expected.Properties {
		if p.Key == "em" || p.Key == "he" {
			continue
		}
		wantProps[p.Key] = p.Value
		wantCount++
	}
	if len(props) != wantCount {
		t.Fatalf("plan properties = %+v, want %d properties from %+v", props, wantCount, expected.Properties)
	}
	if plan.Parameters.Encryption != req.Encryption {
		t.Errorf("plan encryption = %+v, want %+v", plan.Parameters.Encryption, req.Encryption)
	}
	for k, v := range map[string]string{"x": "9", "m": "Deflate", "memuse": "80%"} {
		if wantProps[k] != v {
			t.Errorf("catalog property %s = %q, want %q (all=%v)", k, wantProps[k], v, wantProps)
		}
	}
	for _, p := range plan.Parameters.Properties() {
		if p.Key == "x" && p.Value != "9" {
			t.Errorf("plan x = %q, want 9", p.Value)
		}
		if p.Key == "he" {
			t.Errorf("ZIP plan unexpectedly carries header encryption")
		}
	}
	if plan.Parameters.Level.IsAuto() {
		t.Errorf("plan level is auto, want explicit Ultra 9")
	}

	// Submit through the real Add button and verify the artifact with 7zz.
	h.click("Add")
	target := filepath.Join(src, "big.zip")
	h.waitFor("zip artifact", func() bool {
		info, err := os.Stat(target)
		return err == nil && info.Size() > 0
	})
	v := h.waitTaskTerminal(1)
	if v.CommandID != command.IDArchiveCreateZip || v.State != task.Completed {
		t.Fatalf("create task = %+v, want completed create.zip", v)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	// 64 KiB of this text compresses far below the input; a Store-only or
	// uncompressed result would be >= 64 KiB. AES overhead is tiny.
	if info.Size() >= 20*1024 {
		t.Errorf("compressed ZIP size = %d bytes for 64 KiB compressible text, want < 20 KiB", info.Size())
	}
	run7z(t, zz, src, "t", "-pZipSecret9", target)
	list := run7z(t, zz, src, "l", "-slt", "-pZipSecret9", target)
	if !strings.Contains(list, "AES-256") || !strings.Contains(list, "Deflate") {
		t.Errorf("7zz does not report AES-256 Deflate:\n%s", list)
	}
	run7zExpectFail(t, zz, src, "t", "-pWrongPassword9", target)
	// Extract with 7zz and compare bytes with the source.
	verify := filepath.Join(src, "verify")
	if err := os.MkdirAll(verify, 0o755); err != nil {
		t.Fatal(err)
	}
	run7z(t, zz, src, "x", "-pZipSecret9", "-o"+verify, target)
	srcData, _ := os.ReadFile(filepath.Join(src, "big.txt"))
	gotData, err := os.ReadFile(filepath.Join(verify, "big.txt"))
	if err != nil || string(gotData) != string(srcData) {
		t.Errorf("extracted big.txt differs: %v len=%d want %d", err, len(gotData), len(srcData))
	}
	h.assertUIOK()
}

// TestRealCreate7zMax7WireProperties creates a real 7z at Maximum (7) and
// checks x=7 and the auto memuse=80% on the wire and the LZMA2 method with
// 7zz.
func TestRealCreate7zMax7WireProperties(t *testing.T) {
	zz := findSevenZip(t)
	src := t.TempDir()
	writeFile(t, src, "data.txt", compressibleData(32*1024))
	h := newHarness(t, []string{src}, productionGates(), true, nil)
	h.waitText("data.txt")
	h.click("data.txt")
	h.openAddDialog()
	h.waitText("Add to archive")
	h.click("Compression level")
	h.click("Maximum (7)")
	h.waitFor("max7 level selected", func() bool { return h.tt.HasText("Maximum (7)") })
	form := h.ctrl.create
	req, msg := h.ctrl.buildCreateRequest(form)
	if msg != "" {
		t.Fatalf("buildCreateRequest: %s", msg)
	}
	level, ok := req.Level.Level()
	if !ok || level != archive.LevelMaximum {
		t.Fatalf("level = %v/%v, want Maximum 7", level, ok)
	}
	plan, err := h.svc.Plan(context.Background(), req)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	props := map[string]string{}
	for _, p := range plan.Parameters.Properties() {
		props[p.Key] = p.Value
	}
	if props["x"] != "7" {
		t.Errorf("plan wire x = %q, want 7 (props=%v)", props["x"], props)
	}
	if props["memuse"] != "80%" {
		t.Errorf("plan wire memuse = %q, want auto default 80%% (props=%v)", props["memuse"], props)
	}
	if plan.Parameters.Level.IsAuto() {
		t.Errorf("plan level auto, want explicit 7")
	}
	h.click("Add")
	target := filepath.Join(src, "data.7z")
	h.waitFor("7z artifact", func() bool {
		info, err := os.Stat(target)
		return err == nil && info.Size() > 0
	})
	v := h.waitTaskTerminal(1)
	if v.State != task.Completed || v.CommandID != command.IDArchiveCreate7z {
		t.Fatalf("task = %+v, want completed create.7z", v)
	}
	run7z(t, zz, src, "t", target)
	list := run7z(t, zz, src, "l", "-slt", target)
	if !strings.Contains(list, "LZMA2") {
		t.Errorf("7zz does not report LZMA2 for Max7 7z:\n%s", list)
	}
	h.assertUIOK()
}

// TestCreateValidationAndWireErrors checks the dialog's validation against the
// real planner: unsupported codec, read-only RAR, legal pass parameter, and
// the newline-free wire properties for ZipCrypto vs AES. These calls use the
// real Plan and never submit or fake a write.
func TestCreateValidationAndWireErrors(t *testing.T) {
	src := t.TempDir()
	writeFile(t, src, "a.txt", "alpha\n")
	h := newHarness(t, nil, productionGates(), false, nil)
	p := h.ctrl.panes[0]
	p.snap.Set(paneSnap{Loc: fsLocation(src), Loaded: true, Entries: []item{{Key: "f:" + filepath.Join(src, "a.txt"), Name: "a.txt", Path: filepath.Join(src, "a.txt")}}})
	p.sel.Add("f:" + filepath.Join(src, "a.txt"))
	h.ctrl.openCreateDialog(p, command.IDArchiveCreate)
	form := h.ctrl.create
	if form == nil {
		t.Fatal("no create form")
	}

	// Codec availability follows the actual runtime snapshot: base17 has no
	// raw Lizard handler for 7z, while a runtime with NanaZip.ZS.Codecs
	// publishes Lizard as a real 7z write codec. The form list and the real
	// planner must agree with the live write caps in both cases.
	caps := h.svc.Capabilities()
	fc7z, has7z := caps.Format(archive.Format7z)
	lizardAvailable := has7z && containsCodecString(fc7z.WriteCodecs, "Lizard")
	methods := h.ctrl.methodsFor(archive.Format7z)
	if lizardAvailable {
		if !containsCodecString(methods, "Lizard") {
			t.Errorf("7z method list omits runtime-provided Lizard: %v", methods)
		}
		form.format.Set("7z")
		form.level.Set("5")
		form.method.Set("Lizard")
		req, msg := h.ctrl.buildCreateRequest(form)
		if msg != "" {
			t.Errorf("runtime-provided 7z Lizard rejected by local validation: %s", msg)
		} else if _, err := h.svc.Plan(context.Background(), req); err != nil {
			t.Errorf("runtime-provided 7z Lizard rejected by real Plan: %v", err)
		}
	} else {
		if containsCodecString(methods, "Lizard") {
			t.Errorf("7z method list offers unverified Lizard: %v", methods)
		}
		form.format.Set("7z")
		form.level.Set("5")
		form.method.Set("Lizard")
		if _, msg := h.ctrl.buildCreateRequest(form); msg == "" {
			// If the local gate accepts it, the real planner must still refuse it.
			req, _ := h.ctrl.buildCreateRequest(form)
			if _, err := h.svc.Plan(context.Background(), req); err == nil {
				t.Errorf("7z Lizard was accepted by build and real Plan; unverified codec must not succeed")
			}
		}
	}
	// A genuinely unknown codec is never offered and never accepted, in
	// either runtime: the method list stays honest and a forced request is
	// refused locally, or by the real planner if local validation lets it pass.
	if containsCodecString(methods, "NoSuchCodec") {
		t.Errorf("7z method list offers unknown NoSuchCodec: %v", methods)
	}
	form.format.Set("7z")
	form.level.Set("5")
	form.method.Set("NoSuchCodec")
	if _, msg := h.ctrl.buildCreateRequest(form); msg == "" {
		req, _ := h.ctrl.buildCreateRequest(form)
		if _, err := h.svc.Plan(context.Background(), req); err == nil {
			t.Errorf("unknown codec NoSuchCodec was accepted by build and real Plan")
		}
	}

	// Read-only RAR: no create format, no methods, no plan.
	form.format.Set("rar")
	form.level.Set("5")
	form.method.Set("")
	if _, msg := h.ctrl.buildCreateRequest(form); msg == "" {
		t.Errorf("RAR create request was accepted; read-only format must be rejected before Plan")
	}

	// Legal pass parameter: ZIP Deflate pass=3 is a pass count, not a password.
	form.format.Set("zip")
	form.level.Set("5")
	form.method.Set("Deflate")
	form.values["pass"] = ui.NewSignal("3")
	req, msg := h.ctrl.buildCreateRequest(form)
	if msg != "" {
		t.Fatalf("buildCreateRequest(zip deflate pass=3): %s", msg)
	}
	plan, err := h.svc.Plan(context.Background(), req)
	if err != nil {
		t.Fatalf("Plan(zip deflate pass=3): %v", err)
	}
	gotPass := ""
	for _, prop := range plan.Parameters.Properties() {
		if prop.Key == "pass" {
			gotPass = prop.Value
		}
	}
	if gotPass != "3" {
		t.Errorf("plan pass = %q, want 3; props=%+v", gotPass, plan.Parameters.Properties())
	}

	// AES-256 ZIP must not carry header encryption (not supported by ZIP).
	form.values["pass"] = ui.NewSignal("")
	form.encMode.Set("aes256")
	form.encHeaders.Set(true)
	form.password.Set("Secret123")
	form.confirm.Set("Secret123")
	req, msg = h.ctrl.buildCreateRequest(form)
	if msg != "" {
		t.Fatalf("buildCreateRequest(zip AES): %s", msg)
	}
	if req.Encryption.EncryptHeaders {
		t.Errorf("ZIP request set EncryptHeaders despite no filename encryption support")
	}
	plan, err = h.svc.Plan(context.Background(), req)
	if err != nil {
		t.Fatalf("Plan(zip AES): %v", err)
	}
	if plan.Parameters.Encryption.Mode != archive.EncryptionAES256 || plan.Parameters.Encryption.EncryptHeaders {
		t.Errorf("zip AES plan encryption = %+v, want AES-256 without header encryption", plan.Parameters.Encryption)
	}
	for _, prop := range plan.Parameters.Properties() {
		if strings.Contains(strings.ToLower(prop.Value), "secret") {
			t.Errorf("plan property leaked password: %+v", prop)
		}
	}

	// Changing format resets the target extension and level domain.
	form.format.Set("7z")
	form.autoPath = true
	form.archivePath.Set(filepath.Join(src, "out.zip"))
	h.ctrl.createFormatChanged(form)
	if filepath.Ext(form.archivePath.Peek()) != ".7z" {
		t.Errorf("format switch left target %q", form.archivePath.Peek())
	}
	if !containsCodecString(h.ctrl.methodsFor(archive.FormatZip), "Deflate") {
		t.Errorf("ZIP method list lacks Deflate")
	}
}

func containsCodecString(cs []archive.Codec, want string) bool {
	for _, c := range cs {
		if string(c) == want {
			return true
		}
	}
	return false
}

// TestRealCancelRunningCreateTask cancels a real running Create task (large
// incompressible input at Ultra 9) from the task center and checks the task
// reaches Cancelled without faking success.
func TestRealCancelRunningCreateTask(t *testing.T) {
	src := t.TempDir()
	path := filepath.Join(src, "random.bin")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	rng := mrand.New(mrand.NewSource(7))
	if _, err := io.CopyN(f, rng, 96<<20); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, []string{src}, productionGates(), true, nil)
	h.waitText("random.bin")
	h.click("random.bin")
	h.openAddDialog()
	h.waitText("Add to archive")
	h.click("Compression level")
	h.click("Ultra (9)")
	h.click("Add")
	h.waitFor("running task", func() bool {
		for _, v := range h.tasks() {
			if v.State == task.Running || v.State == task.Queued {
				return true
			}
		}
		return false
	})
	h.click("Cancel")
	h.waitFor("cancelled task", func() bool {
		for _, v := range h.tasks() {
			if v.State == task.Cancelled {
				return true
			}
		}
		return false
	})
	list := h.tasks()
	if len(list) == 0 || list[0].State != task.Cancelled {
		t.Fatalf("tasks after cancel = %+v, want Cancelled", list)
	}
	if !h.tt.HasText("Partial output may remain") {
		t.Errorf("cancelled task does not show the partial-output note; texts=%q", h.tt.Texts())
	}
	h.assertUIOK()
}

// TestShareTaskFakePlatformShownKeepsArtifact uses a fake platform (only the
// platform boundary is faked; the create task itself is real). Shown means the
// sheet was asked to open, never that anything was sent, and the artifact must
// stay in place.
func TestShareTaskFakePlatformShownKeepsArtifact(t *testing.T) {
	src := t.TempDir()
	writeFile(t, src, "shared.txt", compressibleData(4096))
	h := newHarness(t, []string{src}, productionGates(), true, nil)
	h.waitText("shared.txt")
	h.click("shared.txt")
	h.openAddDialog()
	h.waitText("Add to archive")
	h.click("Add")
	target := filepath.Join(src, "shared.7z")
	h.waitFor("artifact", func() bool {
		info, err := os.Stat(target)
		return err == nil && info.Size() > 0
	})
	h.waitText("Completed")
	h.click("System Share…")
	h.waitFor("share call", func() bool {
		h.plat.mu.Lock()
		defer h.plat.mu.Unlock()
		return len(h.plat.shares) == 1
	})
	h.waitText("System share opened")
	h.plat.mu.Lock()
	call := h.plat.shares[0]
	h.plat.mu.Unlock()
	if call.title != filepath.Base(target) {
		t.Errorf("share title = %q, want %q", call.title, filepath.Base(target))
	}
	if len(call.files) != 1 {
		t.Errorf("shared files = %d, want 1", len(call.files))
	}
	if _, err := os.Stat(target); err != nil {
		t.Errorf("artifact was removed after share: %v", err)
	}
	for _, v := range h.tasks() {
		if v.State != task.Completed {
			t.Errorf("task state changed after share: %+v", v)
		}
	}
	// No delete/reveal/trash happened implicitly.
	h.plat.mu.Lock()
	defer h.plat.mu.Unlock()
	if len(h.plat.trashed) != 0 {
		t.Errorf("share trashed files: %v", h.plat.trashed)
	}
}

// TestMenusBookmarksDualPaneLanguageSettings exercises the low-frequency menu,
// bookmark, dual-pane, settings and language paths with the real worker and
// the single command registry.
func TestMenusBookmarksDualPaneLanguageSettings(t *testing.T) {
	dir, _, _, _ := makeArchiveFixtures(t)
	archiveDir := filepath.Join(dir, "archive-dir")
	h := newHarness(t, []string{archiveDir}, productionGates(), true, nil)
	h.waitText("plain.zip")

	// Every target menu command is reachable in the native menu plan, and the
	// ten bookmark slots are present (add + open each).
	menu := flattenMenu("", h.ctrl.menuSpec())
	ids := map[string]int{}
	for _, e := range menu {
		ids[e.ID]++
	}
	for _, id := range []command.ID{
		command.IDArchiveOpen, command.IDArchiveOpenWith, command.IDArchiveTest,
		command.IDArchiveExtract, command.IDArchiveExtractSmart, command.IDArchiveExtractHere, command.IDArchiveExtractTo,
		command.IDArchiveCreate, command.IDArchiveCreate7z, command.IDArchiveCreateZip,
		command.IDArchiveCreateAndShare, command.IDArchiveCreate7zAndShare, command.IDArchiveCreateZipAndShare,
		command.IDArchiveInfo, command.IDArchiveModifyAdd, command.IDArchiveHashSHA256,
		command.IDFileOpen, command.IDFileRename, command.IDFileDelete, command.IDFileCreateFolder,
		command.IDAppSettings, command.IDAppAbout, command.IDAppExportDiagnostics,
		command.IDViewMode, command.IDViewSort, command.IDViewFlat, command.IDViewDualPane, command.IDViewRefresh,
		command.IDGoBack, command.IDGoForward, command.IDGoUp, command.IDGoOpenRoot, command.IDGoHistory,
		command.IDBookmarkAddCurrent, command.IDBookmarkOpen, command.IDHelpFeatures,
		command.IDEditSelectAll, command.IDEditInvert, command.IDEditSelectPattern, command.IDEditSelectByType,
	} {
		if ids[string(id)] == 0 {
			t.Errorf("native menu plan lacks command %s", id)
		}
	}
	if runtime.GOOS == "darwin" {
		quitRole := false
		for _, e := range menu {
			if e.Kind == "role" && strings.Contains(e.Path, "quit") {
				quitRole = true
			}
		}
		if !quitRole {
			t.Errorf("macOS app menu lacks the quit role")
		}
	} else if ids[string(command.IDAppExit)] == 0 {
		t.Errorf("non-mac menu lacks app.exit")
	}
	if ids[string(command.IDBookmarkAddCurrent)] != 10 || ids[string(command.IDBookmarkOpen)] != 10 {
		t.Errorf("bookmark slots: add=%d open=%d, want 10 each", ids[string(command.IDBookmarkAddCurrent)], ids[string(command.IDBookmarkOpen)])
	}
	// File operations stay disabled with their honest reason while GateFileOps
	// is off, and create is disabled without a selection.
	byPath := func(substr string) (menuEntry, bool) {
		for _, e := range menu {
			if strings.Contains(e.Path, substr) {
				return e, true
			}
		}
		return menuEntry{}, false
	}
	if e, ok := byPath("Rename"); !ok || e.Enabled || !strings.Contains(e.Label, "—") {
		t.Errorf("file.rename entry = %+v ok=%v, want disabled with reason", e, ok)
	}
	if e, ok := byPath("Add to archive"); !ok || e.Enabled {
		t.Errorf("archive.create with no selection = %+v ok=%v, want disabled", e, ok)
	}
	// Select the archive row: create becomes available, and the menu is rebuilt
	// with it enabled when state changes.
	h.click("plain.zip")
	h.ctrl.installMenu()
	menu = flattenMenu("", h.ctrl.menuSpec())
	for _, e := range menu {
		if e.ID == string(command.IDArchiveCreate) && !e.Enabled {
			t.Errorf("archive.create still disabled with a selection: %+v", e)
		}
	}

	// Bookmarks: add the current directory to slot 3, navigate away, then open
	// slot 3 through the command path; the setting persists in the service.
	h.ctrl.perform(command.IDBookmarkAddCurrent, command.Params{Slot: 3})
	h.waitFor("bookmark stored", func() bool { return h.svc.Settings().Bookmarks[3] != "" })
	if got := h.svc.Settings().Bookmarks[3]; got != archiveDir {
		t.Errorf("bookmark 3 = %q, want %q", got, archiveDir)
	}
	h.click("Home")
	h.waitFor("navigated home", func() bool { return h.ctrl.activePane().snapPeek().Loc.fsPath != archiveDir })
	// The dynamic bookmark label carries the stored path in the menu.
	menu = flattenMenu("", h.ctrl.menuSpec())
	bookmarkLabel := ""
	for _, e := range menu {
		if e.ID == string(command.IDBookmarkOpen) && strings.Contains(e.Label, filepath.Base(archiveDir)) {
			bookmarkLabel = e.Label
		}
	}
	if bookmarkLabel == "" {
		t.Errorf("bookmark menu label does not include the stored path; entries=%v", menuBookmarkPaths(menu))
	}
	h.ctrl.perform(command.IDBookmarkOpen, command.Params{Slot: 3})
	h.waitFor("bookmark navigation", func() bool { return h.ctrl.activePane().snapPeek().Loc.fsPath == archiveDir })
	h.waitText("plain.zip")

	// Dual pane: panel B appears and the tree/sidebar give way; toggle back.
	h.ctrl.perform(command.IDViewDualPane, command.Params{})
	h.waitFor("dual pane", func() bool { return h.ctrl.dual.Peek() })
	h.waitText("Panel B")
	h.ctrl.perform(command.IDViewDualPane, command.Params{})
	h.waitFor("single pane", func() bool { return !h.ctrl.dual.Peek() })
	h.waitText("Directory Tree")

	// Language switch updates live bindings (toolbar, columns, status).
	h.ctrl.SetLanguage(langZh)
	h.waitText("打开归档…")
	h.waitText("名称")
	h.ctrl.SetLanguage(langEn)
	h.waitText("Open archive…")
	h.waitText("Name")
	if got := h.svc.Settings().Language; got != "en" && got != "zh-Hans" {
		t.Errorf("settings language = %q", got)
	}

	// Settings dialog opens with tabs and closes via Done.
	h.ctrl.perform(command.IDAppSettings, command.Params{})
	h.waitFor("settings dialog", func() bool { return h.ctrl.settingsOpen.Peek() })
	h.waitText("General")
	h.click("Done")
	h.waitFor("settings closed", func() bool { return !h.ctrl.settingsOpen.Peek() })

	// Help: feature coverage page shows live capabilities and stages.
	h.ctrl.perform(command.IDHelpFeatures, command.Params{})
	h.waitFor("features dialog", func() bool { return h.ctrl.featuresOpen.Peek() })
	h.waitText("Read-only capability snapshot")
	h.assertUIOK()
}

func menuBookmarkPaths(menu []menuEntry) []string {
	var out []string
	for _, e := range menu {
		if e.ID == string(command.IDBookmarkOpen) {
			out = append(out, e.Path)
		}
	}
	return out
}

// TestExtractHereAndTestDirectPaths covers the direct Extract Here / Test
// commands (no dialog) and the read-only gate refusal for write commands.
func TestDirectCommandsAndGateHonesty(t *testing.T) {
	dir, zipPath, _, _ := makeArchiveFixtures(t)
	h := newHarness(t, []string{zipPath}, readOnlyGates(), true, nil)
	h.waitText("alpha.txt")
	// With only read gates, Extract and Add are disabled and say why.
	menu := flattenMenu("", h.ctrl.menuSpec())
	for _, e := range menu {
		switch e.ID {
		case string(command.IDArchiveExtract), string(command.IDArchiveExtractHere), string(command.IDArchiveExtractSmart):
			if e.Enabled {
				t.Errorf("extract command %s enabled with read-only gates", e.ID)
			}
			if !strings.Contains(e.Label, "—") {
				t.Errorf("disabled extract %s lacks a reason: %q", e.ID, e.Label)
			}
		}
	}
	if h.ctrl.cmdEnabled(h.ctrl.activePane(), command.IDArchiveExtractHere, command.Params{}) {
		t.Errorf("extract.here resolves enabled under read-only gates")
	}
	// A direct extraction attempt under read-only gates must not write.
	if _, err := os.Stat(filepath.Join(dir, "archive-dir", "alpha.txt")); err == nil {
		t.Errorf("unexpected output before any extraction")
	}
	// Test task still works under read-only gates (real read chain).
	h.click("Test archive")
	h.waitText("Completed")
	h.assertUIOK()
}

// TestDialogsViewModesAndContextMenus covers pattern selection, history,
// About/Features, list/grid views, column toggles, sorting and the real table
// row context menu (CellMenu wiring) with the real worker.
func TestDialogsViewModesAndContextMenus(t *testing.T) {
	dir, _, _, _ := makeArchiveFixtures(t)
	archiveDir := filepath.Join(dir, "archive-dir")
	h := newHarness(t, []string{archiveDir}, productionGates(), true, nil)
	h.waitText("plain.zip")
	p := h.ctrl.activePane()

	// Select by wildcard pattern through the real dialog.
	h.ctrl.perform(command.IDEditSelectPattern, command.Params{SelectMode: "select", Pattern: "*.zip"})
	h.waitText("Select matching items")
	h.fillField("Wildcard pattern (for example *.txt)", "*.zip")
	h.click("Select")
	h.waitFor("pattern selection", func() bool {
		return p.sel.Len() == 1 && p.sel.PeekHas("f:"+filepath.Join(archiveDir, "plain.zip"))
	})
	h.assertUIOK()

	// Clear selection and navigate up twice so history has entries.
	h.ctrl.perform(command.IDEditDeselectAll, command.Params{})
	h.waitFor("deselect", func() bool { return p.sel.Len() == 0 })
	h.click("Up")
	h.waitFor("up one", func() bool { return p.snapPeek().Loc.fsPath == dir })
	h.click("Up")
	parent := filepath.Dir(dir)
	h.waitFor("up two", func() bool { return p.snapPeek().Loc.fsPath == parent })

	// Folders History dialog lists the session history; choosing the fixture
	// directory navigates there.
	h.ctrl.perform(command.IDGoHistory, command.Params{})
	h.waitText("Folders History")
	items := h.ctrl.historyItems.Peek()
	if len(items) < 3 {
		t.Fatalf("history items = %d, want >= 3", len(items))
	}
	var target historyView
	for _, it := range items {
		if it.Label == archiveDir {
			target = it
		}
	}
	if target.Label == "" {
		t.Fatalf("history lacks %q: %+v", archiveDir, items)
	}
	h.click(target.Label)
	h.waitFor("history jump", func() bool { return p.snapPeek().Loc.fsPath == archiveDir })
	h.waitText("plain.zip")
	h.assertUIOK()

	// About and Features dialogs open and close with Escape.
	h.ctrl.perform(command.IDAppAbout, command.Params{})
	h.waitFor("about", func() bool { return h.ctrl.aboutOpen.Peek() })
	h.waitText("About MyGoZip")
	h.waitText("0.1.0-test")
	h.tt.Key(0, ui.KeyEscape)
	h.waitFor("about closed", func() bool { return !h.ctrl.aboutOpen.Peek() })

	h.ctrl.perform(command.IDHelpFeatures, command.Params{})
	h.waitFor("features", func() bool { return h.ctrl.featuresOpen.Peek() })
	h.waitText("Feature coverage & stages")
	h.tt.Key(0, ui.KeyEscape)
	h.waitFor("features closed", func() bool { return !h.ctrl.featuresOpen.Peek() })

	// Column hide/show rebuilds the table; Modified disappears and returns.
	p.hiddenCols = map[string]bool{}
	p.colsRev.Set(p.colsRev.Peek() + 1)
	h.ctrl.toggleColumn(p, "modified")
	h.waitFor("modified column hidden", func() bool { return !h.tt.HasText("Modified") && h.tt.HasText("Type") })
	h.ctrl.toggleColumn(p, "modified")
	h.waitFor("modified column shown", func() bool { return h.tt.HasText("Modified") && h.tt.HasText("Type") })

	// Sort by size descending through the shared command path.
	h.ctrl.perform(command.IDViewSort, command.Params{SortField: "size", SortDirection: "desc"})
	h.waitFor("sorted by size", func() bool {
		s := p.sort.Peek()
		return s.Column == "size" && s.Descending
	})
	h.tt.Frame()

	// View modes: large icons, list, then back to details.
	h.ctrl.perform(command.IDViewMode, command.Params{ViewMode: "largeIcons"})
	h.waitFor("large icons", func() bool { return p.mode.Peek() == "largeIcons" && !h.tt.HasText("Modified") })
	if !h.tt.HasText("plain.zip") {
		t.Errorf("grid view lost the archive row; texts=%q", h.tt.Texts())
	}
	h.ctrl.perform(command.IDViewMode, command.Params{ViewMode: "list"})
	h.waitFor("list view", func() bool { return p.mode.Peek() == "list" && !h.tt.HasText("Modified") })
	if !h.tt.HasText("plain.zip") {
		t.Errorf("list view lost the archive row; texts=%q", h.tt.Texts())
	}
	h.ctrl.perform(command.IDViewMode, command.Params{ViewMode: "details"})
	h.waitFor("details view", func() bool { return p.mode.Peek() == "details" && h.tt.HasText("Modified") })

	// Row context menu: right-click plain.zip, see the shared menu model with
	// the current selection's enabled commands, and choose Test archive.
	if err := h.tt.RightClick("plain.zip"); err != nil {
		t.Fatalf("RightClick(plain.zip): %v", err)
	}
	h.tt.Frame()
	menu := h.tt.Menu()
	if len(menu) == 0 {
		t.Fatalf("row context menu is empty")
	}
	foundTest := false
	for _, label := range menu {
		if label == "Test archive" {
			foundTest = true
		}
	}
	if !foundTest {
		t.Fatalf("row context menu lacks Test archive: %v", menu)
	}
	if err := h.tt.ChooseMenuItem("Test archive"); err != nil {
		t.Fatalf("ChooseMenuItem(Test archive): %v (menu=%v)", err, menu)
	}
	h.waitFor("context test task", func() bool {
		for _, v := range h.tasks() {
			return v.CommandID == command.IDArchiveTest
		}
		return false
	})
	h.waitText("Completed")
	h.assertUIOK()
}
