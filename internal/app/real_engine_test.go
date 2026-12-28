package app

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/platform"
	"mygozip/internal/task"
)

func realRepoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func openRealEngine(t *testing.T) *enginehost.Engine {
	t.Helper()
	bin := os.Getenv("MYGOZIP_WORKER_BIN")
	if bin == "" {
		bin = filepath.Join(realRepoRoot(t), "tmp", "native-engine-worker", "build", "darwin-arm64", "bin", "engine-worker")
	}
	abs, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Skipf("real engine-worker not built at %s; run native/scripts/build-macos.sh or set MYGOZIP_WORKER_BIN", abs)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	engine, err := enginehost.OpenEngine(ctx, enginehost.EngineOptions{WorkerPath: abs, ModuleDir: filepath.Dir(abs)})
	if err != nil {
		t.Fatalf("OpenEngine: %v", err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	return engine
}

func realOracle7zz(t *testing.T) string {
	t.Helper()
	path := os.Getenv("MYGOZIP_ORACLE_7ZZ")
	if path == "" {
		path = "/opt/homebrew/bin/7zz"
	}
	if _, err := os.Stat(path); err != nil {
		t.Skipf("oracle 7zz not found at %s; set MYGOZIP_ORACLE_7ZZ", path)
	}
	return path
}

func writeTestZip(t *testing.T, path string, entries int) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for i := 0; i < entries; i++ {
		w, werr := zw.Create(fmt.Sprintf("dir%03d/file%05d.txt", i%50, i))
		if werr != nil {
			t.Fatalf("zip entry %d: %v", i, werr)
		}
		if _, werr := io.WriteString(w, fmt.Sprintf("entry-%05d-payload-payload-payload", i)); werr != nil {
			t.Fatalf("zip write %d: %v", i, werr)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func realPlanTest(t *testing.T, engine *enginehost.Engine, archivePath string) archive.OperationPlan {
	t.Helper()
	ref, err := archive.NewArchiveRef(archivePath)
	if err != nil {
		t.Fatalf("NewArchiveRef: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	plan, err := engine.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &ref})
	if err != nil {
		t.Fatalf("Plan(test %s): %v", archivePath, err)
	}
	return plan
}

func writeEncrypted7z(t *testing.T, dir, password string) string {
	t.Helper()
	oracle := realOracle7zz(t)
	src := filepath.Join(dir, "enc-source")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "secret.txt"), []byte("header-encrypted mygozip"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "encrypted.7z")
	cmd := exec.Command(oracle, "a", "-m0=LZMA2", "-mx=7", "-p"+password, "-mhe=on", out, "secret.txt")
	cmd.Dir = src
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("oracle create encrypted 7z: %v: %s", err, combined)
	}
	return out
}

func awaitAppEvent(t *testing.T, sub *Subscription, timeout time.Duration, what string, pred func(TaskEvent) bool) []TaskEvent {
	t.Helper()
	deadline := time.After(timeout)
	var seen []TaskEvent
	for {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				t.Fatalf("subscription closed while waiting for %s; seen=%v", what, seen)
			}
			seen = append(seen, ev)
			if pred(ev) {
				return seen
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s; seen=%v", what, seen)
		}
	}
}

func awaitAppTerminal(t *testing.T, svc *Service, id string) TaskView {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if view := findTask(svc, id); view != nil && view.State.IsTerminal() {
			return *view
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s did not finish; view=%+v", id, findTask(svc, id))
		}
		time.Sleep(time.Millisecond)
	}
}

func awaitAppFollowUp(t *testing.T, svc *Service, id string) TaskView {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if view := findTask(svc, id); view != nil && view.FollowUp != nil {
			return *view
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s follow-up not recorded; view=%+v", id, findTask(svc, id))
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRealCoreTaskPlanSubmitListDirShareAndPathActions(t *testing.T) {
	engine := openRealEngine(t)
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "sample.zip")
	writeTestZip(t, archivePath, 5)
	subDir := filepath.Join(dir, "sub")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	note := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(note, []byte("note"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "note-link.txt")
	hasLink := os.Symlink(note, link) == nil
	before, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	plat := &fakePlatform{}
	svc := newService(t, engine, plat, nil)
	if caps := svc.Capabilities(); len(caps.Formats) == 0 {
		t.Fatalf("real capabilities have no readable format: %+v", caps)
	}
	// Real os.ReadDir listing: sorted, real types, read-only.
	listing, err := svc.ListDir(dir)
	if err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if listing.Path != dir || listing.Parent != filepath.Dir(dir) {
		t.Fatalf("ListDir path/parent = %q/%q", listing.Path, listing.Parent)
	}
	names := map[string]DirEntry{}
	for _, entry := range listing.Entries {
		names[entry.Name] = entry
		if entry.Path != filepath.Join(dir, entry.Name) {
			t.Fatalf("entry path = %q", entry.Path)
		}
	}
	if e, ok := names["sample.zip"]; !ok || e.IsDir || e.IsSymlink || e.Size <= 0 || e.Modified.IsZero() {
		t.Fatalf("sample.zip entry = %+v", e)
	}
	if e, ok := names["sub"]; !ok || !e.IsDir {
		t.Fatalf("sub entry = %+v", e)
	}
	if hasLink {
		if e, ok := names["note-link.txt"]; !ok || !e.IsSymlink || e.IsDir {
			t.Fatalf("symlink entry = %+v", e)
		}
	}
	after, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != len(after) {
		t.Fatalf("ListDir changed the directory: before=%d after=%d", len(before), len(after))
	}
	if _, err := svc.ListDir(filepath.Join(dir, "missing")); !errors.Is(err, ErrMissing) {
		t.Fatalf("ListDir(missing) error = %v, want ErrMissing", err)
	}
	if _, err := svc.ListDir(note); err == nil {
		t.Fatalf("ListDir(file) accepted a regular file")
	}
	if _, err := svc.ListDir("relative"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("ListDir(relative) error = %v, want ErrInvalidPath", err)
	}

	// Plan and Submit through the real Core; the task completes on the worker.
	plan := realPlanTest(t, engine, archivePath)
	sub := svc.Subscribe()
	defer sub.Close()
	view, err := svc.Submit(JobIntent{BatchID: "app-real", CommandID: command.IDArchiveTest, Plan: plan})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	events := awaitAppEvent(t, sub, 30*time.Second, "terminal task", func(ev TaskEvent) bool {
		return ev.TaskID == view.ID && ev.State.IsTerminal() && ev.Result != nil
	})
	terminal := awaitAppTerminal(t, svc, view.ID)
	if terminal.State != task.Completed || terminal.Result == nil || terminal.Result.Status != archive.RunCompleted || terminal.Result.Files != 5 {
		t.Fatalf("real core task = %s %+v", terminal.State, terminal.Result)
	}
	if last := events[len(events)-1]; last.Seq == 0 || last.State != task.Completed {
		t.Fatalf("last event = %+v", last)
	}

	// Explicit Share: validated artifacts reach the platform adapter once, in
	// order; a nil error means the sheet was shown and never removes anything.
	artifactA := filepath.Join(dir, "a.7z")
	artifactB := filepath.Join(dir, "b.7z")
	for _, path := range []string{artifactA, artifactB} {
		if err := os.WriteFile(path, []byte("artifact"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.Share([]string{artifactA, artifactB}, "MyGoZip"); err != nil {
		t.Fatalf("Share: %v", err)
	}
	plat.mu.Lock()
	if len(plat.shareCalls) != 1 || len(plat.shareCalls[0]) != 2 || plat.shareCalls[0][0] != artifactA || plat.shareCalls[0][1] != artifactB {
		t.Fatalf("share calls = %v, want one call with both artifacts", plat.shareCalls)
	}
	if plat.shareTitles[0] != "MyGoZip" {
		t.Fatalf("share title = %q", plat.shareTitles[0])
	}
	shareCount := len(plat.shareCalls)
	plat.mu.Unlock()
	if _, err := os.Stat(artifactA); err != nil {
		t.Fatalf("Share removed artifact A: %v", err)
	}
	if _, err := os.Stat(artifactB); err != nil {
		t.Fatalf("Share removed artifact B: %v", err)
	}
	if err := svc.Share(nil, ""); !errors.Is(err, platform.ErrNoFiles) {
		t.Fatalf("Share(empty) error = %v, want ErrNoFiles", err)
	}
	if err := svc.Share([]string{artifactA, "relative.7z"}, ""); !errors.Is(err, platform.ErrInvalidPath) {
		t.Fatalf("Share(relative) error = %v, want ErrInvalidPath", err)
	}
	missing := filepath.Join(dir, "missing.7z")
	if err := svc.Share([]string{missing}, ""); !errors.Is(err, platform.ErrMissing) {
		t.Fatalf("Share(missing) error = %v, want ErrMissing", err)
	}
	plat.mu.Lock()
	if len(plat.shareCalls) != shareCount {
		t.Fatalf("invalid share lists reached the platform adapter: %v", plat.shareCalls)
	}
	plat.shareErr = errors.New("share sheet failed")
	plat.mu.Unlock()
	if err := svc.Share([]string{artifactA}, ""); err == nil {
		t.Fatalf("platform share failure was swallowed")
	}
	if _, err := os.Stat(artifactA); err != nil {
		t.Fatalf("share failure removed artifact A: %v", err)
	}
	plat.mu.Lock()
	plat.shareErr = nil
	plat.mu.Unlock()

	// Explicit path actions delegate validated absolute paths once each.
	if err := svc.Reveal(artifactA); err != nil {
		t.Fatalf("Reveal: %v", err)
	}
	if err := svc.Trash(artifactB); err != nil {
		t.Fatalf("Trash: %v", err)
	}
	if err := svc.OpenExternal(note); err != nil {
		t.Fatalf("OpenExternal: %v", err)
	}
	if _, reveal, trash, open := plat.counts(); reveal != 1 || trash != 1 || open != 1 {
		t.Fatalf("path action counts reveal=%d trash=%d open=%d, want 1/1/1", reveal, trash, open)
	}
}

func TestRealCorePlatformShareFollowUpOnlyCompleted(t *testing.T) {
	engine := openRealEngine(t)
	dir := t.TempDir()
	smallDir := filepath.Join(dir, "small")
	bigDir := filepath.Join(dir, "big")
	for _, d := range []string{smallDir, bigDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	smallZip := filepath.Join(smallDir, "small.zip")
	writeTestZip(t, smallZip, 3)
	bigZip := filepath.Join(bigDir, "big.zip")
	writeTestZip(t, bigZip, 3000)
	okArtifact := filepath.Join(dir, "ok.7z")
	cancelArtifact := filepath.Join(dir, "cancelled.7z")
	multiA := filepath.Join(dir, "multi-a.7z")
	multiB := filepath.Join(dir, "multi-b.7z")
	input := filepath.Join(dir, "input.txt")
	for _, path := range []string{okArtifact, cancelArtifact, multiA, multiB, input} {
		if err := os.WriteFile(path, []byte("artifact"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ref, err := archive.NewArchiveRef(smallZip)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	extractPlan, err := engine.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: filepath.Join(dir, "extract-out"), Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatalf("Plan(extract): %v", err)
	}
	createPlan, err := engine.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: dir, OutputName: "created.7z", Format: archive.Format7z})
	if err != nil {
		t.Fatalf("Plan(create): %v", err)
	}
	plat := &fakePlatform{}
	svc := newService(t, engine, plat, nil)
	sub := svc.Subscribe()
	defer sub.Close()
	shareAll := []command.FollowUp{{Kind: command.FollowUpSharePresent, AllArtifactsOnFullSuccess: true}}
	shareExplicit := func(file string) []command.FollowUp {
		return []command.FollowUp{{Kind: command.FollowUpSharePresent, Files: []string{file}}}
	}
	// ok: a real, fully completed Test task with an explicit share follow-up.
	ok, err := svc.Submit(JobIntent{BatchID: "b-ok", CommandID: command.IDArchiveTest, Plan: realPlanTest(t, engine, smallZip), FollowUps: shareExplicit(okArtifact)})
	if err != nil {
		t.Fatal(err)
	}
	// empty: a completed Test task that produced no artifacts; share.present
	// must not invent files and must not call the share sheet.
	empty, err := svc.Submit(JobIntent{BatchID: "b-empty", CommandID: command.IDArchiveTest, Plan: realPlanTest(t, engine, smallZip), FollowUps: shareAll})
	if err != nil {
		t.Fatal(err)
	}
	// fail: writes are not wired; the engine fails with Unsupported and no share.
	fail, err := svc.Submit(JobIntent{BatchID: "b-fail", CommandID: command.IDArchiveCreate7zAndShare, Plan: createPlan, FollowUps: shareAll})
	if err != nil {
		t.Fatal(err)
	}
	// block + cancel race: one atomic batch submits both jobs before either can
	// run; the second writes to the same target root and stays queued, so
	// cancelling it while queued must never share its file.
	batchViews, err := svc.SubmitBatch([]JobIntent{
		{BatchID: "b-cancel", CommandID: command.IDArchiveTest, Plan: realPlanTest(t, engine, bigZip)},
		{BatchID: "b-cancel", CommandID: command.IDArchiveTest, Plan: realPlanTest(t, engine, bigZip), FollowUps: shareExplicit(cancelArtifact)},
	})
	if err != nil {
		t.Fatalf("SubmitBatch: %v", err)
	}
	block, queued := batchViews[0], batchViews[1]
	if err := svc.Cancel(queued.ID); err != nil {
		t.Fatalf("Cancel(queued): %v", err)
	}
	// extract without a write bridge must fail, not fake an extraction.
	extract, err := svc.Submit(JobIntent{BatchID: "b-extract", CommandID: command.IDArchiveExtractSmart, Plan: extractPlan})
	if err != nil {
		t.Fatal(err)
	}
	// multi: one atomic batch of two real completed Test tasks, each requesting
	// the batch share follow-up, must produce one batch-wide share call with
	// both explicit artifact files in order.
	multiViews, err := svc.SubmitBatch([]JobIntent{
		{BatchID: "b-multi", CommandID: command.IDArchiveTest, Plan: realPlanTest(t, engine, smallZip), FollowUps: shareExplicit(multiA)},
		{BatchID: "b-multi", CommandID: command.IDArchiveTest, Plan: realPlanTest(t, engine, smallZip), FollowUps: shareExplicit(multiB)},
	})
	if err != nil {
		t.Fatalf("SubmitBatch(multi): %v", err)
	}
	var extractFinished bool
	for _, target := range []string{ok.ID, empty.ID, fail.ID, block.ID, queued.ID, extract.ID, multiViews[0].ID, multiViews[1].ID} {
		view := awaitAppTerminal(t, svc, target)
		switch target {
		case ok.ID, empty.ID, block.ID, multiViews[0].ID, multiViews[1].ID:
			if view.State != task.Completed || view.Result == nil || view.Result.Status != archive.RunCompleted {
				t.Fatalf("completed task = %s %+v", view.State, view.Result)
			}
		case queued.ID:
			if view.State != task.Cancelled || view.Result != nil {
				t.Fatalf("queued-cancel task = %s %+v", view.State, view.Result)
			}
		default:
			if view.State != task.Failed || view.Result != nil || view.Error == nil || view.Error.Code != enginehost.CodeUnsupported {
				t.Fatalf("unsupported write task = %s result=%+v error=%+v, want failed Unsupported", view.State, view.Result, view.Error)
			}
			if target == extract.ID {
				extractFinished = true
			}
		}
	}
	if !extractFinished {
		t.Fatalf("extract task was not observed")
	}
	if entries, err := os.ReadDir(filepath.Join(dir, "extract-out")); err == nil && len(entries) != 0 {
		t.Fatalf("unsupported extract wrote files: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(dir, "created.7z")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unsupported create left output: %v", err)
	}

	// Follow-up outcomes: ok shows the sheet; empty records an honest failure;
	// failed/cancelled tasks never get a share outcome because they never share.
	okView := awaitAppFollowUp(t, svc, ok.ID)
	if okView.FollowUp == nil || !okView.FollowUp.SheetShown || okView.FollowUp.Error != "" || okView.FollowUp.Kind != command.FollowUpSharePresent {
		t.Fatalf("ok follow-up = %+v, want sheet shown", okView.FollowUp)
	}
	emptyView := awaitAppFollowUp(t, svc, empty.ID)
	if emptyView.FollowUp == nil || emptyView.FollowUp.SheetShown || emptyView.FollowUp.Error == "" {
		t.Fatalf("empty follow-up = %+v, want honest no-output error", emptyView.FollowUp)
	}
	for _, id := range []string{fail.ID, queued.ID, extract.ID} {
		if v := findTask(svc, id); v == nil || v.FollowUp != nil {
			t.Fatalf("failed/cancelled task %s has a follow-up outcome: %+v", id, v)
		}
	}
	for _, view := range multiViews {
		multiView := awaitAppFollowUp(t, svc, view.ID)
		if multiView.FollowUp == nil || !multiView.FollowUp.SheetShown || multiView.FollowUp.Error != "" {
			t.Fatalf("multi follow-up = %+v, want sheet shown", multiView.FollowUp)
		}
	}

	plat.mu.Lock()
	calls := make([][]string, len(plat.shareCalls))
	for i, call := range plat.shareCalls {
		calls[i] = append([]string(nil), call...)
	}
	titles := append([]string(nil), plat.shareTitles...)
	plat.mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("platform share calls = %v, want exactly two (one per completed batch): %v", calls, calls)
	}
	okIndex, multiIndex := -1, -1
	for i, call := range calls {
		switch {
		case sameAppStrings(call, []string{okArtifact}):
			okIndex = i
		case sameAppStrings(call, []string{multiA, multiB}):
			multiIndex = i
		}
	}
	if okIndex < 0 || multiIndex < 0 {
		t.Fatalf("platform share calls = %v, want one call [%s] and one batch-wide call [%s %s]", calls, okArtifact, multiA, multiB)
	}
	if titles[okIndex] != "" || titles[multiIndex] != "" {
		t.Fatalf("follow-up share titles = %q/%q, want empty default", titles[okIndex], titles[multiIndex])
	}
	for _, path := range []string{okArtifact, cancelArtifact, multiA, multiB} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("share follow-up removed %s: %v", path, err)
		}
	}

	// A real task's event stream carries the completed outcome; late subscribers
	// can still recover terminal tasks through Tasks().
	_ = awaitAppEvent(t, sub, 5*time.Second, "block terminal", func(ev TaskEvent) bool {
		return ev.TaskID == block.ID && ev.State.IsTerminal()
	})
}

func TestRealCorePlanEncryptedHeaderWithCredential(t *testing.T) {
	engine := openRealEngine(t)
	dir := t.TempDir()
	const password = "HeaderSecret-84"
	encrypted := writeEncrypted7z(t, dir, password)
	ref, err := archive.NewArchiveRef(encrypted)
	if err != nil {
		t.Fatal(err)
	}
	plat := &fakePlatform{}
	svc := newService(t, engine, plat, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req := archive.Request{Operation: archive.OperationTest, Archive: &ref}
	// Without a credential the encrypted header fails with the stable engine
	// code and never guesses an empty password or leaks one.
	if _, err := svc.Plan(ctx, req); err == nil {
		t.Fatalf("Plan(encrypted header) succeeded without a credential")
	} else {
		var ee *enginehost.Error
		if !errors.As(err, &ee) || ee.Code != enginehost.CodePasswordRequired {
			t.Fatalf("Plan(encrypted header) error = %v, want CodePasswordRequired", err)
		}
		if strings.Contains(err.Error(), password) {
			t.Fatalf("Plan error leaked the password: %v", err)
		}
	}
	cred := NewBatchCredential([]byte(password))
	plan, err := svc.Plan(ctx, req, cred)
	if err != nil {
		t.Fatalf("Plan(encrypted header) with credential: %v", err)
	}
	planJSON, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(planJSON), password) || strings.Contains(string(planJSON), "password") {
		t.Fatalf("plan JSON contains password material: %s", planJSON)
	}
	sub := svc.Subscribe()
	defer sub.Close()
	view, err := svc.Submit(JobIntent{BatchID: "b-enc", CommandID: command.IDArchiveTest, Plan: plan}, SubmitOptions{Credential: cred})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	terminal := awaitAppTerminal(t, svc, view.ID)
	if terminal.State != task.Completed || terminal.Result == nil || terminal.Result.Files != 1 {
		t.Fatalf("encrypted header task = %s %+v", terminal.State, terminal.Result)
	}
	// The explicit batch credential answers the engine prompt without an
	// interactive step and is destroyed when the batch ends.
	for _, ev := range awaitAppDrain(t, sub) {
		if ev.TaskID == view.ID && ev.Prompt != nil {
			t.Fatalf("batch credential task still prompted interactively: %+v", ev.Prompt)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for !cred.IsDestroyed() {
		if time.Now().After(deadline) {
			t.Fatalf("batch credential not destroyed after the batch finished")
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := svc.Plan(ctx, req, cred); !errors.Is(err, ErrCredentialDestroyed) {
		t.Fatalf("Plan with destroyed credential error = %v, want ErrCredentialDestroyed", err)
	}
	if encoded, err := json.Marshal(svc.Tasks()); err != nil || strings.Contains(string(encoded), password) {
		t.Fatalf("task JSON contains password (%v): %s", err, encoded)
	}
}

func awaitAppDrain(t *testing.T, sub *Subscription) []TaskEvent {
	t.Helper()
	var events []TaskEvent
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				return events
			}
			events = append(events, ev)
			if ev.TaskID != "" && ev.State.IsTerminal() && ev.Result != nil {
				return events
			}
		case <-deadline:
			return events
		}
	}
}

func sameAppStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
