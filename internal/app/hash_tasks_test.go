package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/task"
)

// newHashApp opens the real engine worker with only GateHash verified, so hash
// planning, execution and publication run against the real runtime. Tests skip
// when the default worker has no live hash RPC; set MYGOZIP_WORKER_BIN to a
// hash-capable private worker to run them.
func newHashApp(t *testing.T, plat Platform) (*Service, *enginehost.Engine) {
	t.Helper()
	bin := os.Getenv("MYGOZIP_WORKER_BIN")
	explicit := bin != ""
	if bin == "" {
		bin = filepath.Join(realRepoRoot(t), "tmp", "native-engine-worker", "build", "darwin-arm64", "bin", "engine-worker")
	}
	abs, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Skipf("real engine-worker not built at %s; set MYGOZIP_WORKER_BIN to a hash-capable private worker", abs)
	}
	gates := archive.StageGates{archive.GateHash: true, archive.GateRead: true}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	eng, err := enginehost.OpenEngine(ctx, enginehost.EngineOptions{WorkerPath: abs, ModuleDir: filepath.Dir(abs), Gates: gates})
	if err != nil {
		t.Fatalf("OpenEngine: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	caps, err := eng.Capabilities(ctx)
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	if !caps.HasHasher("SHA256") {
		if explicit {
			t.Fatalf("engine-worker at %s has no live hash runtime (MYGOZIP_WORKER_BIN must point to a hash-capable private worker)", abs)
		}
		t.Skipf("engine-worker at %s has no hash RPC; set MYGOZIP_WORKER_BIN to a hash-capable private worker", abs)
	}
	svc := newService(t, eng, plat, func(o *Options) { o.Gates = gates })
	return svc, eng
}

func appSHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func hashDigestRequest(inputs []string, recursive bool) archive.Request {
	return archive.Request{
		Operation: archive.OperationHash,
		Inputs:    inputs,
		Hash:      &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}, Recursive: recursive},
	}
}

func hashVerifyRequest(checksumPath string) archive.Request {
	return archive.Request{
		Operation: archive.OperationHash,
		Inputs:    []string{checksumPath},
		Hash:      &archive.HashOptions{Mode: archive.HashModeVerifyChecksum},
	}
}

func hashChecksumFileRequest(src string, overwrite archive.OverwritePolicy) archive.Request {
	return archive.Request{
		Operation: archive.OperationHash,
		Inputs:    []string{src},
		Hash:      &archive.HashOptions{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA256"}},
		Overwrite: overwrite,
	}
}

func appHashPlan(t *testing.T, svc *Service, req archive.Request) archive.OperationPlan {
	t.Helper()
	plan, err := svc.Plan(context.Background(), req)
	if err != nil {
		t.Fatalf("Plan(%+v): %v", req, err)
	}
	return plan
}

func appQueueHash(t *testing.T, svc *Service, batch string, cmd command.ID, plan archive.OperationPlan) string {
	t.Helper()
	views, err := svc.SubmitBatch([]JobIntent{{BatchID: task.BatchID(batch), CommandID: cmd, Plan: plan}})
	if err != nil {
		t.Fatalf("SubmitBatch(%s): %v", batch, err)
	}
	if len(views) != 1 {
		t.Fatalf("SubmitBatch(%s) returned %d views, want 1", batch, len(views))
	}
	return views[0].ID
}

func appSubmitHash(t *testing.T, svc *Service, batch string, cmd command.ID, plan archive.OperationPlan) TaskView {
	t.Helper()
	id := appQueueHash(t, svc, batch, cmd, plan)
	return awaitAppTerminal(t, svc, id)
}

func awaitAppQueued(t *testing.T, svc *Service, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if v := findTask(svc, id); v != nil && v.State == task.Queued {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s did not stay queued; view=%+v", id, findTask(svc, id))
		}
		time.Sleep(time.Millisecond)
	}
}

func appHashByPath(res *archive.RunResult) map[string]archive.FileHash {
	out := map[string]archive.FileHash{}
	if res == nil {
		return out
	}
	for _, h := range res.Hashes {
		out[h.Path] = h
	}
	return out
}

func appAssertSHA256(t *testing.T, res *archive.RunResult, path, data string) {
	t.Helper()
	got, ok := appHashByPath(res)[path]
	if !ok {
		t.Fatalf("no hash result for %s; hashes=%+v", path, res.Hashes)
	}
	if got.Size != int64(len(data)) {
		t.Fatalf("hash size for %s = %d, want %d", path, got.Size, len(data))
	}
	if len(got.Digests) != 1 || got.Digests[0].Algorithm != "SHA256" || got.Digests[0].Hex != appSHA256Hex([]byte(data)) {
		t.Fatalf("digest for %s = %+v, want SHA256(%q)", path, got.Digests, data)
	}
}

// TestAppHashCore17RuntimeAndCommands pins the live runtime used by the queue
// tests: the Core 17 hashers are present and the three hash commands resolve
// against GateHash alone.
func TestAppHashCore17RuntimeAndCommands(t *testing.T) {
	svc, _ := newHashApp(t, &fakePlatform{})
	caps := svc.Capabilities()
	core17 := []string{
		"BLAKE2sp", "CRC32", "CRC64", "SHA1", "SHA256", "SHA3-224", "SHA3-256",
		"SHA3-384", "SHA3-512", "SHAKE128", "SHAKE128-256", "SHAKE256", "SHAKE256-512",
		"SHA384", "SHA512", "SHA512-224", "SHA512-256",
	}
	for _, name := range core17 {
		if !caps.HasHasher(name) {
			t.Fatalf("core hasher %s missing from live runtime: %+v", name, caps.Hashers)
		}
	}
	t.Logf("live runtime: %d hashers, %d formats", len(caps.Hashers), len(caps.Formats))
	if len(caps.Hashers) < len(core17) {
		t.Fatalf("live hasher count = %d, want at least the Core %d", len(caps.Hashers), len(core17))
	}
	ctx := command.Context{Selection: fsSelection(1, true, false)}
	for _, id := range []command.ID{command.IDArchiveHashSHA256, command.IDArchiveHashSHA256ToFile, command.IDArchiveTestChecksum} {
		inv, err := svc.ResolveCommand(id, ctx)
		if err != nil || !inv.Availability.Available {
			t.Fatalf("ResolveCommand(%s) = %+v err=%v, want available", id, inv.Availability, err)
		}
	}
}

// TestAppHashDigestFilesystemPlansSubmitThroughQueue drives a real filesystem
// digest through App.Plan and App.SubmitBatch. Before the task-lock fix the
// plan had only Source.Inputs, so SubmitBatch rejected it with ErrInvalidIntent.
func TestAppHashDigestFilesystemPlansSubmitThroughQueue(t *testing.T) {
	svc, _ := newHashApp(t, &fakePlatform{})
	base := t.TempDir()
	src := filepath.Join(base, "alpha.txt")
	appWrite(t, src, "alpha")

	plan := appHashPlan(t, svc, hashDigestRequest([]string{src}, false))
	sub := svc.Subscribe()
	defer sub.Close()
	views, err := svc.SubmitBatch([]JobIntent{{BatchID: "app-hash-digest", CommandID: command.IDArchiveHashSHA256, Plan: plan}})
	if err != nil {
		t.Fatalf("SubmitBatch(app-hash-digest): %v", err)
	}
	id := views[0].ID
	events := awaitAppEvent(t, sub, 10*time.Second, "digest terminal", func(ev TaskEvent) bool {
		return ev.TaskID == id && ev.State.IsTerminal()
	})
	var terminal *TaskEvent
	for i := range events {
		if events[i].TaskID == id && events[i].State.IsTerminal() {
			copyEv := events[i]
			terminal = &copyEv
		}
	}
	if terminal == nil || terminal.State != task.Completed || terminal.Result == nil || len(terminal.Result.Hashes) != 1 || terminal.FileResult != nil {
		t.Fatalf("terminal digest event = %+v", terminal)
	}
	appAssertSHA256(t, terminal.Result, src, "alpha")

	view := awaitAppTerminal(t, svc, id)
	if view.State != task.Completed {
		t.Fatalf("digest state = %s, want completed; error=%v result=%+v", view.State, view.Error, view.Result)
	}
	res := view.Result
	if res == nil || view.Error != nil || view.FileResult != nil {
		t.Fatalf("digest view = %+v", view)
	}
	if res.Status != archive.RunCompleted || res.Files != 1 || res.Bytes != 5 || len(res.Artifacts) != 0 {
		t.Fatalf("digest result = %+v", res)
	}
	appAssertSHA256(t, res, src, "alpha")

	// A late subscriber's snapshot still carries the complete terminal Hashes.
	late := svc.Subscribe()
	defer late.Close()
	lateEvents := awaitAppEvent(t, late, 5*time.Second, "late digest snapshot", func(ev TaskEvent) bool {
		return ev.TaskID == id && ev.State.IsTerminal()
	})
	last := lateEvents[len(lateEvents)-1]
	if last.Result == nil || last.State != task.Completed || len(last.Result.Hashes) != 1 {
		t.Fatalf("late digest snapshot = %+v", last)
	}
	appAssertSHA256(t, last.Result, src, "alpha")
}

// TestAppHashDigestRecursiveNoFollowAndMultiInputThroughQueue hashes a
// recursive directory plus a second directory input: symlinks are reported as
// failures and never hashed, and every input root contributes its files.
func TestAppHashDigestRecursiveNoFollowAndMultiInputThroughQueue(t *testing.T) {
	svc, _ := newHashApp(t, &fakePlatform{})
	base := t.TempDir()
	tree := filepath.Join(base, "tree")
	tree2 := filepath.Join(base, "tree2")
	outside := filepath.Join(base, "outside")
	appMkdir(t, filepath.Join(tree, "sub"))
	appMkdir(t, tree2)
	appMkdir(t, outside)
	appWrite(t, filepath.Join(tree, "a.txt"), "A")
	appWrite(t, filepath.Join(tree, "sub", "b.txt"), "B")
	appWrite(t, filepath.Join(outside, "secret.txt"), "SECRET")
	appWrite(t, filepath.Join(tree2, "c.txt"), "C")
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(tree, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(tree, "dir-link")); err != nil {
		t.Fatal(err)
	}

	plan := appHashPlan(t, svc, hashDigestRequest([]string{tree, tree2}, true))
	view := appSubmitHash(t, svc, "app-hash-recursive", command.IDArchiveHashSHA256, plan)
	if view.State != task.CompletedWithFailures {
		t.Fatalf("recursive state = %s, want completedWithFailures; error=%v result=%+v", view.State, view.Error, view.Result)
	}
	res := view.Result
	if res == nil || res.Status != archive.RunCompletedWithFailures || res.Files != 3 || res.Bytes != 3 || len(res.Artifacts) != 0 {
		t.Fatalf("recursive result = %+v", res)
	}
	if len(res.Hashes) != 3 || len(res.Failures) != 2 {
		t.Fatalf("recursive hashes/failures = %d/%d: %+v / %+v", len(res.Hashes), len(res.Failures), res.Hashes, res.Failures)
	}
	appAssertSHA256(t, res, filepath.Join(tree, "a.txt"), "A")
	appAssertSHA256(t, res, filepath.Join(tree, "sub", "b.txt"), "B")
	appAssertSHA256(t, res, filepath.Join(tree2, "c.txt"), "C")
	for _, h := range res.Hashes {
		if strings.Contains(h.Path, "secret") || strings.Contains(h.Path, "link") {
			t.Fatalf("symlink target was hashed: %s", h.Path)
		}
	}
	failed := map[string]string{}
	for _, f := range res.Failures {
		failed[f.Path] = f.Code
	}
	if failed[filepath.Join(tree, "link.txt")] != "unsafePath" || failed[filepath.Join(tree, "dir-link")] != "unsafePath" {
		t.Fatalf("symlink failures = %+v, want unsafePath for both links", failed)
	}
}

// TestAppHashDigestArchiveBytesThroughQueue hashes a real archive file's bytes
// (not its entries) through the queue. The archive-bytes digest locks the
// archive file path itself.
func TestAppHashDigestArchiveBytesThroughQueue(t *testing.T) {
	svc, _ := newHashApp(t, &fakePlatform{})
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "bundle.zip")
	writeTestZip(t, archivePath, 3)
	raw, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := archive.NewArchiveRef(archivePath)
	if err != nil {
		t.Fatalf("NewArchiveRef: %v", err)
	}
	plan := appHashPlan(t, svc, archive.Request{
		Operation: archive.OperationHash,
		Archive:   &ref,
		Hash:      &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}},
	})
	if plan.Source.Archive == nil || len(plan.Source.Inputs) != 0 {
		t.Fatalf("archive hash plan source = %+v", plan.Source)
	}
	view := appSubmitHash(t, svc, "app-hash-archive-bytes", command.IDArchiveHashSHA256, plan)
	if view.State != task.Completed || view.Result == nil || view.Error != nil {
		t.Fatalf("archive-bytes view = %+v", view)
	}
	res := view.Result
	if res.Status != archive.RunCompleted || res.Files != 1 || res.Bytes != int64(len(raw)) || len(res.Artifacts) != 0 {
		t.Fatalf("archive-bytes result = %+v", res)
	}
	if len(res.Hashes) != 1 || res.Hashes[0].Path != archivePath || res.Hashes[0].Size != int64(len(raw)) {
		t.Fatalf("archive-bytes hashes = %+v", res.Hashes)
	}
	if len(res.Hashes[0].Digests) != 1 || res.Hashes[0].Digests[0].Hex != appSHA256Hex(raw) {
		t.Fatalf("archive-bytes digest = %+v, want SHA256 of archive bytes", res.Hashes[0].Digests)
	}
}

// TestAppHashVerifyChecksumPlansSubmitThroughQueue drives checksum verification
// through the app queue. Before the task-lock fix a verify plan had only
// Source.Inputs and SubmitBatch rejected it before the task could be registered.
func TestAppHashVerifyChecksumPlansSubmitThroughQueue(t *testing.T) {
	svc, _ := newHashApp(t, &fakePlatform{})
	dir := t.TempDir()
	good := filepath.Join(dir, "good.txt")
	bad := filepath.Join(dir, "bad.txt")
	appWrite(t, good, "good\n")
	appWrite(t, bad, "bad\n")
	checksumPath := filepath.Join(dir, "SUMS.sha256")
	body := strings.Join([]string{
		appSHA256Hex([]byte("good\n")) + "  good.txt",
		strings.Repeat("0", 64) + "  bad.txt",
		appSHA256Hex([]byte("missing\n")) + "  missing.txt",
	}, "\n") + "\n"
	appWrite(t, checksumPath, body)

	plan := appHashPlan(t, svc, hashVerifyRequest(checksumPath))
	view := appSubmitHash(t, svc, "app-hash-verify", command.IDArchiveTestChecksum, plan)
	if view.State != task.CompletedWithFailures {
		t.Fatalf("verify state = %s, want completedWithFailures; error=%v result=%+v", view.State, view.Error, view.Result)
	}
	res := view.Result
	if res == nil || view.Error != nil || res.Status != archive.RunCompletedWithFailures {
		t.Fatalf("verify view = %+v", view)
	}
	report := res.Checksum
	if report == nil || report.File != checksumPath || report.OK != 1 || report.Mismatch != 1 || report.Missing != 1 || len(report.Entries) != 3 {
		t.Fatalf("verify report = %+v", report)
	}
	if res.Files != 1 || len(res.Failures) != 2 || len(res.Artifacts) != 0 {
		t.Fatalf("verify result = %+v", res)
	}
	codes := map[string]string{}
	for _, f := range res.Failures {
		codes[f.Path] = f.Code
	}
	if codes[bad] != "checksumMismatch" || codes[filepath.Join(dir, "missing.txt")] != "checksumMissing" {
		t.Fatalf("verify failure codes = %+v", codes)
	}
	if got := appRead(t, checksumPath); got != body {
		t.Fatalf("verification modified the checksum file")
	}
	if got := appRead(t, bad); got != "bad\n" {
		t.Fatalf("verification modified the target: %q", got)
	}
}

// TestAppHashChecksumFileAtomicConflictReplaceAndCancelThroughQueue generates
// a checksum file through the real queue: Ask refuses an existing target,
// Replace publishes atomically, Verify sees the update, and cancelling a queued
// generation leaves neither a target nor staging behind.
func TestAppHashChecksumFileAtomicConflictReplaceAndCancelThroughQueue(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "work")
	appMkdir(t, dir)
	src := filepath.Join(dir, "data.txt")
	first := "checksum payload\n"
	appWrite(t, src, first)
	victim := filepath.Join(dir, "victim.txt")
	appWrite(t, victim, "VICTIM")

	plat := &filePlatform{
		bucket:    filepath.Join(base, "bucket"),
		blockPath: victim,
		started:   make(chan string, 1),
		release:   make(chan struct{}),
	}
	svc, _ := newHashApp(t, plat)
	target := filepath.Join(dir, "data.txt.sha256")
	wantFirst := appSHA256Hex([]byte(first)) + "  data.txt\n"

	view := appSubmitHash(t, svc, "app-checksum-file", command.IDArchiveHashSHA256ToFile, appHashPlan(t, svc, hashChecksumFileRequest(src, archive.OverwriteAsk)))
	if view.State != task.Completed || view.Result == nil || view.Error != nil {
		t.Fatalf("checksumFile view = %+v", view)
	}
	res := view.Result
	if res.Status != archive.RunCompleted || res.Files != 1 || res.Bytes != int64(len(wantFirst)) || len(res.Artifacts) != 1 || res.Artifacts[0] != target {
		t.Fatalf("checksumFile result = %+v", res)
	}
	if got := appRead(t, target); got != wantFirst {
		t.Fatalf("checksum content = %q, want %q", got, wantFirst)
	}
	if got := appRead(t, src); got != first {
		t.Fatalf("source changed during checksum publication: %q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".mygozip-staging-*")); len(left) != 0 {
		t.Fatalf("staging left behind: %v", left)
	}
	appAssertSHA256(t, res, src, first)

	// Verification through the queue sees the generated checksum.
	verifyView := appSubmitHash(t, svc, "app-checksum-verify", command.IDArchiveTestChecksum, appHashPlan(t, svc, hashVerifyRequest(target)))
	if verifyView.State != task.Completed || verifyView.Result == nil || verifyView.Result.Checksum == nil {
		t.Fatalf("verify generated checksum view = %+v", verifyView)
	}
	if vr := verifyView.Result; vr.Checksum.OK != 1 || vr.Checksum.Mismatch != 0 || len(vr.Failures) != 0 || vr.Checksum.Entries[0].Path != "data.txt" {
		t.Fatalf("verify generated report = %+v", vr.Checksum)
	}

	// Ask over an existing target must fail as Conflict and leave it untouched.
	conflictView := appSubmitHash(t, svc, "app-checksum-conflict", command.IDArchiveHashSHA256ToFile, appHashPlan(t, svc, hashChecksumFileRequest(src, archive.OverwriteAsk)))
	if conflictView.State != task.Failed || conflictView.Error == nil || conflictView.Error.Code != enginehost.CodeConflict {
		t.Fatalf("ask conflict view = %+v", conflictView)
	}
	if got := appRead(t, target); got != wantFirst {
		t.Fatalf("conflicting generation changed the checksum file: %q", got)
	}

	// Replace publishes the updated checksum atomically after the source changes.
	second := "second version\n"
	appWrite(t, src, second)
	wantSecond := appSHA256Hex([]byte(second)) + "  data.txt\n"
	pinPlan := appHashPlan(t, svc, hashChecksumFileRequest(src, archive.OverwriteAsk))
	replaceReq := hashChecksumFileRequest(src, archive.OverwriteReplace)
	replaceReq.ExpectedTargetIdentity = pinPlan.Target.ExistingIdentity
	replaceView := appSubmitHash(t, svc, "app-checksum-replace", command.IDArchiveHashSHA256ToFile, appHashPlan(t, svc, replaceReq))
	if replaceView.State != task.Completed || replaceView.Result == nil || replaceView.Error != nil {
		t.Fatalf("replace view = %+v", replaceView)
	}
	if got := appRead(t, target); got != wantSecond {
		t.Fatalf("replaced checksum = %q, want %q", got, wantSecond)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".mygozip-staging-*")); len(left) != 0 {
		t.Fatalf("staging left behind after replace: %v", left)
	}
	appAssertSHA256(t, replaceView.Result, src, second)

	// Hold the directory, queue a checksum generation, cancel it before start:
	// no checksum target and no staging is created.
	p, err := svc.PlanFile(context.Background(), FileRequest{Op: OpTrash, Sources: []string{victim}})
	if err != nil {
		t.Fatalf("PlanFile(trash hold): %v", err)
	}
	c, err := svc.ConfirmFile(p)
	if err != nil {
		t.Fatalf("ConfirmFile: %v", err)
	}
	holdViews, err := svc.SubmitFileBatch([]FileIntent{{BatchID: "checksum-hold", CommandID: command.IDFileDelete, Plan: p, Confirmation: c}})
	if err != nil {
		t.Fatalf("SubmitFileBatch(hold): %v", err)
	}
	select {
	case <-plat.started:
	case <-time.After(5 * time.Second):
		t.Fatal("hold trash did not start")
	}
	cancelSrc := filepath.Join(dir, "cancel-src.txt")
	appWrite(t, cancelSrc, "cancel me\n")
	cancelTarget := filepath.Join(dir, "cancel-src.txt.sha256")
	genID := appQueueHash(t, svc, "app-checksum-cancel", command.IDArchiveHashSHA256ToFile, appHashPlan(t, svc, hashChecksumFileRequest(cancelSrc, archive.OverwriteAsk)))
	awaitAppQueued(t, svc, genID)
	if err := svc.Cancel(genID); err != nil {
		t.Fatalf("Cancel queued checksum generation: %v", err)
	}
	cancelled := awaitAppTerminal(t, svc, genID)
	if cancelled.State != task.Cancelled || cancelled.Result != nil || cancelled.Error != nil {
		t.Fatalf("cancelled checksum view = %+v", cancelled)
	}
	appAbsent(t, cancelTarget)
	if left, _ := filepath.Glob(filepath.Join(dir, ".mygozip-staging-*")); len(left) != 0 {
		t.Fatalf("cancelled generation left staging: %v", left)
	}
	if got := appRead(t, cancelSrc); got != "cancel me\n" {
		t.Fatalf("cancelled generation changed its source: %q", got)
	}
	close(plat.release)
	holdView := awaitAppTerminal(t, svc, holdViews[0].ID)
	if holdView.State != task.Completed || holdView.FileResult == nil || holdView.FileResult.Error != nil {
		t.Fatalf("hold trash view = %+v", holdView)
	}
}

// TestAppHashLocksRealBlockedParallelSerialAndMixedBatch keeps a real file
// task blocked on a directory with the test trash adapter (synchronization
// only; the trash moves into a private bucket, never the OS trash). Every hash
// task in the held directory stays queued while real hashes in disjoint
// directories complete through the real worker; multi-input hashing waits for
// every root; file/archive batch mixing stays rejected and keeps credentials.
func TestAppHashLocksRealBlockedParallelSerialAndMixedBatch(t *testing.T) {
	base := t.TempDir()
	dirA := filepath.Join(base, "dirA")
	dirB := filepath.Join(base, "dirB")
	subA := filepath.Join(dirA, "sub")
	hashDir := filepath.Join(dirA, "hashme")
	sumsDir := filepath.Join(base, "sums")
	caseDir := filepath.Join(base, "CaseDir")
	nfcDecomp := filepath.Join(base, "cafe\u0301")
	nfcComp := filepath.Join(base, "caf\u00e9")
	for _, d := range []string{subA, hashDir, dirB, sumsDir, filepath.Join(sumsDir, "sub"), caseDir, nfcDecomp} {
		appMkdir(t, d)
	}
	victim := filepath.Join(dirA, "victim.txt")
	appWrite(t, victim, "VICTIM")
	appWrite(t, filepath.Join(dirA, "a.txt"), "A")
	appWrite(t, filepath.Join(subA, "x.txt"), "X")
	appWrite(t, filepath.Join(hashDir, "deep.txt"), "DEEP")
	appWrite(t, filepath.Join(dirB, "b.txt"), "B")
	appWrite(t, filepath.Join(dirB, "data.txt"), "DATA-B")
	appWrite(t, filepath.Join(caseDir, "victim.txt"), "VICTIM-CASE")
	appWrite(t, filepath.Join(caseDir, "data.txt"), "CASE")
	appWrite(t, filepath.Join(nfcDecomp, "victim.txt"), "VICTIM-NFC")
	appWrite(t, filepath.Join(nfcDecomp, "data.txt"), "NFC")
	entry := filepath.Join(sumsDir, "sub", "entry.txt")
	appWrite(t, entry, "E")
	sumsHold := filepath.Join(sumsDir, "sub", "hold-victim.txt")
	appWrite(t, sumsHold, "HOLD-E")
	checksumPath := filepath.Join(sumsDir, "SUMS.sha256")
	appWrite(t, checksumPath, appSHA256Hex([]byte("E"))+"  sub/entry.txt\n")

	plat := &filePlatform{
		bucket:    filepath.Join(base, "bucket"),
		blockPath: victim,
		started:   make(chan string, 1),
		release:   make(chan struct{}),
	}
	svc, _ := newHashApp(t, plat)
	submitHold := func(batch string, sources []string) string {
		t.Helper()
		p, err := svc.PlanFile(context.Background(), FileRequest{Op: OpTrash, Sources: sources})
		if err != nil {
			t.Fatalf("PlanFile(trash %v): %v", sources, err)
		}
		c, err := svc.ConfirmFile(p)
		if err != nil {
			t.Fatalf("ConfirmFile: %v", err)
		}
		views, err := svc.SubmitFileBatch([]FileIntent{{BatchID: task.BatchID(batch), CommandID: command.IDFileDelete, Plan: p, Confirmation: c}})
		if err != nil {
			t.Fatalf("SubmitFileBatch(%s): %v", batch, err)
		}
		return views[0].ID
	}
	awaitHoldStart := func() {
		t.Helper()
		select {
		case <-plat.started:
		case <-time.After(5 * time.Second):
			t.Fatal("hold trash did not start")
		}
	}
	reconfigureHold := func(path string) {
		t.Helper()
		plat.mu.Lock()
		plat.blockPath = path
		plat.started = make(chan string, 1)
		plat.release = make(chan struct{})
		plat.mu.Unlock()
	}

	// Phase 1: hold dirA with a real file task in a file batch.
	holdID := submitHold("hash-hold-file", []string{victim})
	awaitHoldStart()

	// Same directory file, descendant directory and ancestor directory all wait.
	queuedA := appQueueHash(t, svc, "hash-lock-a", command.IDArchiveHashSHA256, appHashPlan(t, svc, hashDigestRequest([]string{filepath.Join(dirA, "a.txt")}, false)))
	awaitAppQueued(t, svc, queuedA)
	queuedDirA := appQueueHash(t, svc, "hash-lock-dir-a", command.IDArchiveHashSHA256, appHashPlan(t, svc, hashDigestRequest([]string{hashDir}, true)))
	awaitAppQueued(t, svc, queuedDirA)
	queuedSub := appQueueHash(t, svc, "hash-lock-sub", command.IDArchiveHashSHA256, appHashPlan(t, svc, hashDigestRequest([]string{subA}, true)))
	awaitAppQueued(t, svc, queuedSub)
	// A multi-input plan lists a free dirB root first and a held dirA root
	// second; it must wait for every root, not just the first.
	multiID := appQueueHash(t, svc, "hash-lock-multi", command.IDArchiveHashSHA256,
		appHashPlan(t, svc, hashDigestRequest([]string{filepath.Join(dirB, "b.txt"), filepath.Join(dirA, "a.txt")}, false)))
	awaitAppQueued(t, svc, multiID)

	// Mixing a hash (archive kind) intent into the live file batch is rejected
	// without destroying its credential or registering a task.
	cred := NewBatchCredential([]byte("mix-secret"))
	defer cred.Destroy()
	badIntent := JobIntent{BatchID: "hash-hold-file", CommandID: command.IDArchiveHashSHA256, Plan: appHashPlan(t, svc, hashDigestRequest([]string{filepath.Join(dirB, "b.txt")}, false))}
	if _, err := svc.Submit(badIntent, SubmitOptions{Credential: cred}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("hash submit into live file batch error = %v, want ErrInvalidIntent", err)
	}
	if cred.IsDestroyed() {
		t.Fatal("rejected mixed hash submit destroyed the credential")
	}
	if got := len(svc.Tasks()); got != 5 {
		t.Fatalf("tasks after rejected mixed hash submit = %d, want 5", got)
	}
	// Reverse: a file intent cannot join a live hash (archive) batch.
	filePlan, err := svc.PlanFile(context.Background(), FileRequest{Op: OpCreateDir, TargetDir: dirB, Name: "nope"})
	if err != nil {
		t.Fatalf("PlanFile(create): %v", err)
	}
	fileConfirm, err := svc.ConfirmFile(filePlan)
	if err != nil {
		t.Fatalf("ConfirmFile(create): %v", err)
	}
	if _, err := svc.SubmitFileBatch([]FileIntent{{BatchID: "hash-lock-a", CommandID: command.IDFileCreateFolder, Plan: filePlan, Confirmation: fileConfirm}}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("file submit into live hash batch error = %v, want ErrInvalidIntent", err)
	}
	appAbsent(t, filepath.Join(dirB, "nope"))

	// Disjoint real tasks complete through the real worker while dirA is held.
	viewB := appSubmitHash(t, svc, "hash-lock-b", command.IDArchiveHashSHA256, appHashPlan(t, svc, hashDigestRequest([]string{filepath.Join(dirB, "b.txt")}, false)))
	if viewB.State != task.Completed {
		t.Fatalf("dirB hash while dirA held = %+v", viewB)
	}
	appAssertSHA256(t, viewB.Result, filepath.Join(dirB, "b.txt"), "B")
	viewSums := appSubmitHash(t, svc, "hash-lock-sums", command.IDArchiveTestChecksum, appHashPlan(t, svc, hashVerifyRequest(checksumPath)))
	if viewSums.State != task.Completed || viewSums.Result == nil || viewSums.Result.Checksum == nil || viewSums.Result.Checksum.OK != 1 {
		t.Fatalf("verify in sumsDir while dirA held = %+v", viewSums)
	}
	viewGen := appSubmitHash(t, svc, "hash-lock-gen", command.IDArchiveHashSHA256ToFile, appHashPlan(t, svc, hashChecksumFileRequest(filepath.Join(dirB, "data.txt"), archive.OverwriteAsk)))
	if viewGen.State != task.Completed || viewGen.Result == nil || len(viewGen.Result.Artifacts) != 1 {
		t.Fatalf("checksumFile in dirB while dirA held = %+v", viewGen)
	}
	if got := appRead(t, filepath.Join(dirB, "data.txt.sha256")); got != appSHA256Hex([]byte("DATA-B"))+"  data.txt\n" {
		t.Fatalf("dirB generated checksum = %q", got)
	}
	for _, id := range []string{queuedA, queuedDirA, queuedSub, multiID} {
		if v := findTask(svc, id); v == nil || v.State != task.Queued {
			t.Fatalf("task %s state while dirA held = %+v, want queued", id, v)
		}
	}

	// Release the hold: the file task completes with a typed FileResult and
	// every queued real hash completes with its digests.
	plat.mu.Lock()
	release := plat.release
	plat.mu.Unlock()
	close(release)
	holdView := awaitAppTerminal(t, svc, holdID)
	if holdView.State != task.Completed || holdView.Result != nil || holdView.Error != nil {
		t.Fatalf("hold view = %+v", holdView)
	}
	fr := holdView.FileResult
	if fr == nil || fr.Error != nil || fr.Canceled || fr.Op != OpTrash || len(fr.Items) != 1 || fr.Items[0].Status != FileStatusDone || len(fr.Artifacts) != 0 {
		t.Fatalf("hold FileResult = %+v", fr)
	}
	appAbsent(t, victim)
	if got := appRead(t, filepath.Join(base, "bucket", "001-victim.txt")); got != "VICTIM" {
		t.Fatalf("trash bucket content = %q", got)
	}

	viewA := awaitAppTerminal(t, svc, queuedA)
	if viewA.State != task.Completed {
		t.Fatalf("queued same-dir hash = %+v", viewA)
	}
	appAssertSHA256(t, viewA.Result, filepath.Join(dirA, "a.txt"), "A")
	viewDirA := awaitAppTerminal(t, svc, queuedDirA)
	if viewDirA.State != task.Completed || viewDirA.Result == nil || len(viewDirA.Result.Hashes) != 1 {
		t.Fatalf("queued dirA recursive hash = %+v", viewDirA)
	}
	appAssertSHA256(t, viewDirA.Result, filepath.Join(hashDir, "deep.txt"), "DEEP")
	viewSub := awaitAppTerminal(t, svc, queuedSub)
	if viewSub.State != task.Completed {
		t.Fatalf("queued descendant hash = %+v", viewSub)
	}
	appAssertSHA256(t, viewSub.Result, filepath.Join(subA, "x.txt"), "X")
	viewMulti := awaitAppTerminal(t, svc, multiID)
	if viewMulti.State != task.Completed || viewMulti.Result == nil || len(viewMulti.Result.Hashes) != 2 {
		t.Fatalf("queued multi-input hash = %+v", viewMulti)
	}
	appAssertSHA256(t, viewMulti.Result, filepath.Join(dirA, "a.txt"), "A")
	appAssertSHA256(t, viewMulti.Result, filepath.Join(dirB, "b.txt"), "B")

	// Phase 2: verify locks the checksum parent, so a FileOps task nested under
	// that parent blocks the verification task while its checksum entries stay
	// intact after the hold releases.
	reconfigureHold(sumsHold)
	holdEntry := submitHold("hash-hold-entry", []string{sumsHold})
	awaitHoldStart()
	verifyQueued := appQueueHash(t, svc, "hash-verify-queued", command.IDArchiveTestChecksum, appHashPlan(t, svc, hashVerifyRequest(checksumPath)))
	awaitAppQueued(t, svc, verifyQueued)
	plat.mu.Lock()
	release = plat.release
	plat.mu.Unlock()
	close(release)
	awaitAppTerminal(t, svc, holdEntry)
	verifyDone := awaitAppTerminal(t, svc, verifyQueued)
	if verifyDone.State != task.Completed || verifyDone.Result == nil || verifyDone.Result.Checksum == nil || verifyDone.Result.Checksum.OK != 1 {
		t.Fatalf("queued verify result = %+v", verifyDone)
	}

	// Phase 3: lock folding is case-insensitive and NFC-normalized, so a
	// FileOps hold under CaseDir blocks a hash plan typed in lowercase, and a
	// hold under the decomposed café blocks a composed-path hash plan.
	reconfigureHold(filepath.Join(caseDir, "victim.txt"))
	holdCase := submitHold("hash-hold-case", []string{filepath.Join(caseDir, "victim.txt")})
	awaitHoldStart()
	lowerInput := filepath.Join(base, "casedir", "data.txt")
	if plan, perr := svc.Plan(context.Background(), hashDigestRequest([]string{lowerInput}, false)); perr == nil {
		caseID := appQueueHash(t, svc, "hash-case", command.IDArchiveHashSHA256, plan)
		awaitAppQueued(t, svc, caseID)
		plat.mu.Lock()
		release = plat.release
		plat.mu.Unlock()
		close(release)
		awaitAppTerminal(t, svc, holdCase)
		caseView := awaitAppTerminal(t, svc, caseID)
		if caseView.State != task.Completed || caseView.Result == nil || len(caseView.Result.Hashes) != 1 || caseView.Result.Hashes[0].Path != lowerInput {
			t.Fatalf("case-folded hash view = %+v", caseView)
		}
		if len(caseView.Result.Hashes[0].Digests) != 1 || caseView.Result.Hashes[0].Digests[0].Hex != appSHA256Hex([]byte("CASE")) {
			t.Fatalf("case-folded hash digest = %+v", caseView.Result.Hashes[0].Digests)
		}
	} else {
		t.Logf("case-insensitive filesystem check skipped: %v", perr)
		plat.mu.Lock()
		release = plat.release
		plat.mu.Unlock()
		close(release)
		awaitAppTerminal(t, svc, holdCase)
	}

	reconfigureHold(filepath.Join(nfcDecomp, "victim.txt"))
	holdNFC := submitHold("hash-hold-nfc", []string{filepath.Join(nfcDecomp, "victim.txt")})
	awaitHoldStart()
	nfcInput := filepath.Join(nfcComp, "data.txt")
	if plan, perr := svc.Plan(context.Background(), hashDigestRequest([]string{nfcInput}, false)); perr == nil {
		nfcID := appQueueHash(t, svc, "hash-nfc", command.IDArchiveHashSHA256, plan)
		awaitAppQueued(t, svc, nfcID)
		plat.mu.Lock()
		release = plat.release
		plat.mu.Unlock()
		close(release)
		awaitAppTerminal(t, svc, holdNFC)
		nfcView := awaitAppTerminal(t, svc, nfcID)
		if nfcView.State != task.Completed || nfcView.Result == nil || len(nfcView.Result.Hashes) != 1 || nfcView.Result.Hashes[0].Path != nfcInput {
			t.Fatalf("NFC-folded hash view = %+v", nfcView)
		}
		if len(nfcView.Result.Hashes[0].Digests) != 1 || nfcView.Result.Hashes[0].Digests[0].Hex != appSHA256Hex([]byte("NFC")) {
			t.Fatalf("NFC-folded hash digest = %+v", nfcView.Result.Hashes[0].Digests)
		}
	} else {
		t.Logf("normalization-insensitive filesystem check skipped: %v", perr)
		plat.mu.Lock()
		release = plat.release
		plat.mu.Unlock()
		close(release)
		awaitAppTerminal(t, svc, holdNFC)
	}
}

// TestAppHashSlowSubscriberAndCancelThroughQueue checks that a slow
// subscriber still receives the complete terminal Hashes for a real recursive
// digest, that cancelling a running hash is safe, and that cancelling a
// running checksum generation never publishes or leaves staging behind.
func TestAppHashSlowSubscriberAndCancelThroughQueue(t *testing.T) {
	svc, _ := newHashApp(t, &fakePlatform{})
	base := t.TempDir()
	dir := filepath.Join(base, "many")
	appMkdir(t, dir)
	const bigSize = 16 << 20
	big := filepath.Join(dir, "big.bin")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(bigSize); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	smallA := filepath.Join(dir, "a.txt")
	smallB := filepath.Join(dir, "b.txt")
	appWrite(t, smallA, "A")
	appWrite(t, smallB, "B")

	// Do not read the subscription until the task is already terminal.
	sub := svc.Subscribe()
	plan := appHashPlan(t, svc, hashDigestRequest([]string{dir}, true))
	views, err := svc.SubmitBatch([]JobIntent{{BatchID: "hash-slow", CommandID: command.IDArchiveHashSHA256, Plan: plan}})
	if err != nil {
		t.Fatalf("SubmitBatch(slow): %v", err)
	}
	id := views[0].ID
	terminal := awaitAppTerminal(t, svc, id)
	if terminal.State != task.Completed || terminal.Result == nil || len(terminal.Result.Hashes) != 3 {
		t.Fatalf("slow digest terminal = %+v", terminal)
	}
	var events []TaskEvent
	deadline := time.After(10 * time.Second)
	var terminalEvent *TaskEvent
	for terminalEvent == nil {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				t.Fatalf("subscription closed before terminal; events=%d", len(events))
			}
			events = append(events, ev)
			if ev.TaskID == id && ev.State.IsTerminal() {
				copyEv := ev
				terminalEvent = &copyEv
			}
		case <-deadline:
			t.Fatalf("timed out draining slow subscriber; events=%d", len(events))
		}
	}
	sub.Close()
	if terminalEvent.Result == nil || len(terminalEvent.Result.Hashes) != 3 || terminalEvent.State != task.Completed {
		t.Fatalf("slow terminal event = %+v", terminalEvent)
	}
	progressEvents := 0
	terminalEvents := 0
	for _, ev := range events {
		if ev.TaskID != id {
			continue
		}
		if ev.State.IsTerminal() {
			terminalEvents++
		}
		if ev.Progress != nil && ev.Event == nil && !ev.Cleared && !ev.State.IsTerminal() {
			progressEvents++
		}
	}
	if terminalEvents != 1 || progressEvents > 32 {
		t.Fatalf("slow subscriber terminal=%d progress=%d, want 1 terminal and coalesced progress", terminalEvents, progressEvents)
	}
	appAssertSHA256(t, terminal.Result, smallA, "A")
	appAssertSHA256(t, terminal.Result, smallB, "B")
	gotBig, ok := appHashByPath(terminal.Result)[big]
	if !ok || gotBig.Size != bigSize || len(gotBig.Digests) != 1 || len(gotBig.Digests[0].Hex) != 64 {
		t.Fatalf("big file hash = %+v", gotBig)
	}
	zeroDigest := appSHA256Hex(make([]byte, bigSize))
	if gotBig.Digests[0].Hex != zeroDigest {
		t.Fatalf("big zero file digest = %s, want %s", gotBig.Digests[0].Hex, zeroDigest)
	}

	// Late cancel after completion is an idempotent no-op: the terminal result
	// and its hashes stay intact.
	if err := svc.Cancel(id); err != nil {
		t.Fatalf("late Cancel: %v", err)
	}
	if err := svc.Cancel(id); err != nil {
		t.Fatalf("second late Cancel: %v", err)
	}
	afterCancel := awaitAppTerminal(t, svc, id)
	if afterCancel.State != task.Completed || afterCancel.Result == nil || len(afterCancel.Result.Hashes) != 3 {
		t.Fatalf("state after late cancel = %+v", afterCancel)
	}
	late := svc.Subscribe()
	defer late.Close()
	lateEvents := awaitAppEvent(t, late, 5*time.Second, "late snapshot after cancel", func(ev TaskEvent) bool {
		return ev.TaskID == id && ev.State.IsTerminal()
	})
	if got := lateEvents[len(lateEvents)-1]; got.Result == nil || len(got.Result.Hashes) != 3 {
		t.Fatalf("late snapshot after cancel = %+v", got)
	}

	// Cancel a running large digest immediately after submit. The contract
	// allows either a confirmed Cancelled outcome or a late full completion;
	// both must be internally consistent and never partial.
	raceFile := filepath.Join(base, "race.bin")
	rf, err := os.Create(raceFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := rf.Truncate(64 << 20); err != nil {
		rf.Close()
		t.Fatal(err)
	}
	if err := rf.Close(); err != nil {
		t.Fatal(err)
	}
	racePlan := appHashPlan(t, svc, hashDigestRequest([]string{raceFile}, false))
	raceViews, err := svc.SubmitBatch([]JobIntent{{BatchID: "hash-race", CommandID: command.IDArchiveHashSHA256, Plan: racePlan}})
	if err != nil {
		t.Fatalf("SubmitBatch(race): %v", err)
	}
	raceID := raceViews[0].ID
	if err := svc.Cancel(raceID); err != nil {
		t.Fatalf("Cancel running hash: %v", err)
	}
	raceView := awaitAppTerminal(t, svc, raceID)
	switch raceView.State {
	case task.Cancelled:
		if raceView.Result != nil && raceView.Result.Status != archive.RunCancelled {
			t.Fatalf("cancelled digest result = %+v", raceView.Result)
		}
	case task.Completed:
		if raceView.Result == nil || len(raceView.Result.Hashes) != 1 || raceView.Result.Hashes[0].Path != raceFile {
			t.Fatalf("late-completed digest = %+v", raceView)
		}
		if len(raceView.Result.Hashes[0].Digests) != 1 || len(raceView.Result.Hashes[0].Digests[0].Hex) != 64 {
			t.Fatalf("late-completed digest hashes = %+v", raceView.Result.Hashes)
		}
	default:
		t.Fatalf("race digest state = %s, want cancelled or completed; view=%+v", raceView.State, raceView)
	}
	if raceView.Error != nil {
		t.Fatalf("race digest error = %+v", raceView.Error)
	}

	// Cancel a running checksum generation: it never publishes a partial or
	// unconfirmed target and leaves no staging directory behind.
	genSrc := filepath.Join(base, "race-src.txt")
	gf, err := os.Create(genSrc)
	if err != nil {
		t.Fatal(err)
	}
	if err := gf.Truncate(32 << 20); err != nil {
		gf.Close()
		t.Fatal(err)
	}
	if err := gf.Close(); err != nil {
		t.Fatal(err)
	}
	genTarget := genSrc + ".sha256"
	genPlan := appHashPlan(t, svc, hashChecksumFileRequest(genSrc, archive.OverwriteAsk))
	genViews, err := svc.SubmitBatch([]JobIntent{{BatchID: "hash-gen-race", CommandID: command.IDArchiveHashSHA256ToFile, Plan: genPlan}})
	if err != nil {
		t.Fatalf("SubmitBatch(gen race): %v", err)
	}
	genID := genViews[0].ID
	if err := svc.Cancel(genID); err != nil {
		t.Fatalf("Cancel running checksum generation: %v", err)
	}
	genView := awaitAppTerminal(t, svc, genID)
	switch genView.State {
	case task.Cancelled:
		appAbsent(t, genTarget)
	case task.Completed:
		if genView.Result == nil || len(genView.Result.Artifacts) != 1 || genView.Result.Artifacts[0] != genTarget {
			t.Fatalf("late-completed checksum generation = %+v", genView)
		}
		if got := appRead(t, genTarget); got != appSHA256Hex(make([]byte, 32<<20))+"  race-src.txt\n" {
			t.Fatalf("late-completed checksum content is not the full checksum")
		}
	default:
		t.Fatalf("checksum generation race state = %s, want cancelled or completed; view=%+v", genView.State, genView)
	}
	if left, _ := filepath.Glob(filepath.Join(base, ".mygozip-staging-*")); len(left) != 0 {
		t.Fatalf("cancelled checksum generation left staging: %v", left)
	}
	if info, err := os.Stat(genSrc); err != nil || info.Size() != 32<<20 {
		t.Fatalf("cancelled checksum generation changed its source: %+v err=%v", info, err)
	}
}
