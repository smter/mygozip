package taskservice

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/fileops"
	"mygozip/internal/task"
)

func hashDigestOptions(recursive bool) *archive.HashOptions {
	return &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}, Recursive: recursive}
}

func hashChecksumFileOptions() *archive.HashOptions {
	return &archive.HashOptions{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA256"}}
}

func hashVerifyOptions() *archive.HashOptions {
	return &archive.HashOptions{Mode: archive.HashModeVerifyChecksum}
}

// hashLockPlan builds a typed, valid hash plan without touching the
// filesystem. archiveLocks must derive every lock from these typed fields
// alone; the paths may be synthetic or absent.
func hashLockPlan(t *testing.T, label string, h *archive.HashOptions, inputs []string, archivePath, targetRoot, targetName string) archive.OperationPlan {
	t.Helper()
	src := archive.Source{Fingerprint: "fp-" + label, Inputs: append([]string(nil), inputs...)}
	if archivePath != "" {
		src.Archive = &archive.ArchiveRef{Path: archivePath}
		src.Inputs = nil
	}
	plan := archive.OperationPlan{
		PlanID:     "plan-" + label,
		SnapshotID: "snap-test",
		Build:      testEngineCaps().Build,
		Operation:  archive.OperationHash,
		Source:     src,
		Target:     archive.Target{Root: targetRoot, Name: targetName},
		Hash:       h,
		Overwrite:  archive.OverwriteAsk,
	}
	if err := plan.Validate(); err != nil {
		t.Fatalf("hash plan %s: %v", label, err)
	}
	return plan
}

func locksOverlapPath(locks []task.TargetKey, other string) bool {
	return locksSetsOverlap(locks, []task.TargetKey{task.TargetKey(filepath.Clean(other))})
}

func locksContainExact(locks []task.TargetKey, want string) bool {
	for _, lock := range locks {
		if string(lock) == filepath.Clean(want) {
			return true
		}
	}
	return false
}

func mustHashLocks(t *testing.T, plan archive.OperationPlan) []task.TargetKey {
	t.Helper()
	locks, err := archiveLocks(plan)
	if err != nil {
		t.Fatalf("archiveLocks(%s): %v", plan.PlanID, err)
	}
	return locks
}

// TestHashLocksUseTypedPlanSourcesWithoutFilesystemAccess pins the lead's
// lock ruling: digest locks each input root itself (archive bytes lock the
// archive file path itself), verify locks the checksum parent, checksumFile
// covers its target root and sources, sibling inputs stay independent, and
// every other archive plan keeps its original target/archive-directory lock.
// Every path below is absent, proving no stat or write is involved.
func TestHashLocksUseTypedPlanSourcesWithoutFilesystemAccess(t *testing.T) {
	base := filepath.Join(t.TempDir(), "absent-root")
	dirA := filepath.Join(base, "dirA")
	dirB := filepath.Join(base, "dirB")
	fileA := filepath.Join(dirA, "a.txt")
	fileB := filepath.Join(dirB, "b.txt")

	multi := mustHashLocks(t, hashLockPlan(t, "multi", hashDigestOptions(false), []string{fileA, fileB}, "", "", ""))
	if len(multi) != 2 || !locksContainExact(multi, fileA) || !locksContainExact(multi, fileB) {
		t.Fatalf("multi-input digest locks = %v, want exactly the two input roots", multi)
	}
	if locksContainExact(multi, base) || locksContainExact(multi, dirA) || locksContainExact(multi, dirB) {
		t.Fatalf("multi-input digest locks = %v, must not fold inputs into a parent", multi)
	}

	// Sibling inputs are independent: two digest plans under the same parent
	// do not conflict, while an ancestor input serializes with a descendant.
	locksA := mustHashLocks(t, hashLockPlan(t, "a", hashDigestOptions(false), []string{fileA}, "", "", ""))
	locksB := mustHashLocks(t, hashLockPlan(t, "b", hashDigestOptions(false), []string{fileB}, "", "", ""))
	if locksConflict(locksA, [][]task.TargetKey{locksB}) {
		t.Fatalf("sibling digest locks conflict: %v vs %v", locksA, locksB)
	}
	dirLocks := mustHashLocks(t, hashLockPlan(t, "dirA", hashDigestOptions(true), []string{dirA}, "", "", ""))
	subLocks := mustHashLocks(t, hashLockPlan(t, "sub", hashDigestOptions(true), []string{filepath.Join(dirA, "sub")}, "", "", ""))
	if !locksConflict(dirLocks, [][]task.TargetKey{subLocks}) {
		t.Fatalf("ancestor digest lock %v does not conflict with descendant %v", dirLocks, subLocks)
	}
	if !locksConflict(multi, [][]task.TargetKey{locksB}) || !locksConflict(multi, [][]task.TargetKey{locksA}) {
		t.Fatalf("multi-input digest %v does not cover every input", multi)
	}

	// Hashing an archive's bytes locks the archive file path itself.
	archPath := filepath.Join(base, "archives", "sample.7z")
	archLocks := mustHashLocks(t, hashLockPlan(t, "arch", hashDigestOptions(false), nil, archPath, "", ""))
	if len(archLocks) != 1 || string(archLocks[0]) != archPath {
		t.Fatalf("archive-bytes locks = %v, want [%s]", archLocks, archPath)
	}
	if locksContainExact(archLocks, filepath.Dir(archPath)) {
		t.Fatalf("archive-bytes locks = %v, want the file path, not its parent as the lock", archLocks)
	}
	if !locksOverlapPath(archLocks, archPath) {
		t.Fatalf("archive-bytes locks %v do not cover the archive", archLocks)
	}

	// Checksum file generation locks the target root and covers its source;
	// a synthetic differing source directory is locked as well.
	checksumDir := filepath.Join(base, "out")
	checksumLocks := mustHashLocks(t, hashLockPlan(t, "sum", hashChecksumFileOptions(), []string{filepath.Join(checksumDir, "data.txt")}, "", checksumDir, "data.txt.sha256"))
	if len(checksumLocks) != 1 || string(checksumLocks[0]) != checksumDir {
		t.Fatalf("checksumFile locks = %v, want [%s]", checksumLocks, checksumDir)
	}
	for _, path := range []string{checksumDir, filepath.Join(checksumDir, "data.txt"), filepath.Join(checksumDir, "data.txt.sha256"), filepath.Join(checksumDir, "other.txt")} {
		if !locksOverlapPath(checksumLocks, path) {
			t.Fatalf("checksumFile locks %v do not cover %q", checksumLocks, path)
		}
	}
	differingLocks := mustHashLocks(t, hashLockPlan(t, "sum-diff", hashChecksumFileOptions(), []string{filepath.Join(base, "src2", "data.txt")}, "", checksumDir, "data.txt.sha256"))
	if !locksOverlapPath(differingLocks, checksumDir) || !locksOverlapPath(differingLocks, filepath.Join(base, "src2", "data.txt")) {
		t.Fatalf("checksumFile locks %v do not cover both target root and source", differingLocks)
	}

	// Checksum verification locks the checksum file's parent, covering every
	// strict relative entry in that subtree while leaving sibling parents free.
	sumsDir := filepath.Join(base, "sums", "nested")
	verifyInput := filepath.Join(sumsDir, "SUMS.sha256")
	verifyLocks := mustHashLocks(t, hashLockPlan(t, "verify", hashVerifyOptions(), []string{verifyInput}, "", "", ""))
	if len(verifyLocks) != 1 || string(verifyLocks[0]) != sumsDir {
		t.Fatalf("verify locks = %v, want checksum parent [%s]", verifyLocks, sumsDir)
	}
	for _, entry := range []string{"a.txt", "sub/deep/b.txt", "sub/c.bin"} {
		if !locksOverlapPath(verifyLocks, filepath.Join(sumsDir, filepath.FromSlash(entry))) {
			t.Fatalf("verify locks %v do not cover strict relative entry %q", verifyLocks, entry)
		}
	}
	if !locksOverlapPath(verifyLocks, filepath.Join(base, "SUMS", "NESTED")) {
		t.Fatalf("verify locks %v do not overlap folded checksum parent", verifyLocks)
	}
	if locksConflict(verifyLocks, [][]task.TargetKey{{task.TargetKey(filepath.Join(base, "sums2"))}}) {
		t.Fatalf("verify locks %v unexpectedly conflict with sibling parent", verifyLocks)
	}

	// Invalid typed shapes are rejected rather than guessed.
	if _, err := archiveLocks(archive.OperationPlan{Operation: archive.OperationHash, Hash: nil}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("hash without typed options error = %v, want ErrInvalidIntent", err)
	}
	if _, err := archiveLocks(hashLockPlan(t, "valid", hashDigestOptions(false), []string{fileA}, "", "", "")); err != nil {
		t.Fatalf("valid digest plan lock: %v", err)
	}
	bogus := hashLockPlan(t, "bogus-mode", hashDigestOptions(false), []string{fileA}, "", "", "")
	bogus.Hash = &archive.HashOptions{Mode: archive.HashMode("bogus")}
	if _, err := archiveLocks(bogus); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("unknown hash mode error = %v, want ErrInvalidIntent", err)
	}
	relative := hashLockPlan(t, "relative", hashDigestOptions(false), []string{fileA}, "", "", "")
	relative.Source.Inputs = []string{"relative/path"}
	if _, err := archiveLocks(relative); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("relative hash input error = %v, want ErrInvalidIntent", err)
	}

	// Non-hash archive plans keep the original lock rule unchanged.
	archiveRoot := filepath.Join(base, "out-root")
	createPlan := archive.OperationPlan{Operation: archive.OperationCreate, Target: archive.Target{Root: archiveRoot, Name: "x.7z"}}
	createLocks, err := archiveLocks(createPlan)
	if err != nil || len(createLocks) != 1 || string(createLocks[0]) != archiveRoot {
		t.Fatalf("create locks = %v err=%v, want [%s]", createLocks, err, archiveRoot)
	}
	testPlan := archive.OperationPlan{Operation: archive.OperationTest, Source: archive.Source{Archive: &archive.ArchiveRef{Path: archPath}}}
	testLocks, err := archiveLocks(testPlan)
	if err != nil || len(testLocks) != 1 || string(testLocks[0]) != filepath.Dir(archPath) {
		t.Fatalf("test locks = %v err=%v, want archive dir [%s]", testLocks, err, filepath.Dir(archPath))
	}
	// A legacy bare hash plan (no typed options) keeps the original archive
	// branch instead of acquiring a hash lock; Run still reports it Unsupported.
	legacyHash := archive.OperationPlan{Operation: archive.OperationHash, Source: archive.Source{Archive: &archive.ArchiveRef{Path: archPath}}}
	legacyLocks, err := archiveLocks(legacyHash)
	if err != nil || len(legacyLocks) != 1 || string(legacyLocks[0]) != filepath.Dir(archPath) {
		t.Fatalf("legacy bare hash locks = %v err=%v, want archive dir [%s]", legacyLocks, err, filepath.Dir(archPath))
	}
	if _, err := archiveLocks(archive.OperationPlan{}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("empty archive plan error = %v, want ErrInvalidIntent", err)
	}
}

// TestHashLocksOverlapFileOpsAncestorAndNFC checks the shared lock boundary:
// hash locks are path roots, while FileOps locks sources and their parent
// directories; the ancestor rule and lockFold (NFC + case) still serialize any
// overlapping mutation, including a checksum file's relative entry subtree.
func TestHashLocksOverlapFileOpsAncestorAndNFC(t *testing.T) {
	base := t.TempDir()
	dirA := filepath.Join(base, "dirA")
	dirB := filepath.Join(base, "dirB")
	victim := filepath.Join(dirA, "victim.txt")
	keep := filepath.Join(dirA, "keep.txt")
	mustMkdir(t, filepath.Join(dirA, "sub"))
	mustWrite(t, victim, "victim")
	mustWrite(t, keep, "keep")
	mustMkdir(t, dirB)
	mustWrite(t, filepath.Join(dirB, "b.txt"), "B")

	files := fileops.New(fileops.Config{Trash: fileops.TrashFunc(func(string) error { return nil })})
	planFile := func(req fileops.Request) *fileops.Plan {
		t.Helper()
		p, err := files.Plan(context.Background(), req)
		if err != nil {
			t.Fatalf("fileops.Plan(%+v): %v", req, err)
		}
		return p
	}
	fileLocksFor := func(req fileops.Request) []task.TargetKey {
		t.Helper()
		locks, err := fileLocks(planFile(req))
		if err != nil {
			t.Fatalf("fileLocks(%+v): %v", req, err)
		}
		return locks
	}

	trashLocks := fileLocksFor(fileops.Request{Op: fileops.OpTrash, Sources: []string{victim}})
	if len(trashLocks) != 1 || string(trashLocks[0]) != dirA {
		t.Fatalf("trash locks = %v, want [%s]", trashLocks, dirA)
	}
	hashKeep := mustHashLocks(t, hashLockPlan(t, "keep", hashDigestOptions(false), []string{keep}, "", "", ""))
	hashDirA := mustHashLocks(t, hashLockPlan(t, "dirA", hashDigestOptions(true), []string{dirA}, "", "", ""))
	hashDirB := mustHashLocks(t, hashLockPlan(t, "dirB", hashDigestOptions(true), []string{dirB}, "", "", ""))
	for name, locks := range map[string][]task.TargetKey{"file keep": hashKeep, "dir tree": hashDirA} {
		if !locksConflict(locks, [][]task.TargetKey{trashLocks}) {
			t.Fatalf("%s locks %v do not conflict with trash of a sibling under %s", name, locks, dirA)
		}
	}
	if locksConflict(hashDirB, [][]task.TargetKey{trashLocks}) {
		t.Fatalf("disjoint dirB hash locks %v conflict with trash under dirA", hashDirB)
	}

	createLocks := fileLocksFor(fileops.Request{Op: fileops.OpCreateFile, TargetDir: dirA, Name: "new.txt"})
	if !locksConflict(hashKeep, [][]task.TargetKey{createLocks}) {
		t.Fatalf("hash %v does not conflict with create in its parent: %v", hashKeep, createLocks)
	}
	renameLocks := fileLocksFor(fileops.Request{Op: fileops.OpRename, Sources: []string{keep}, Name: "renamed.txt"})
	if !locksConflict(hashKeep, [][]task.TargetKey{renameLocks}) {
		t.Fatalf("hash %v does not conflict with rename of the same source: %v", hashKeep, renameLocks)
	}

	// Verify's checksumParent lock covers FileOps work on a nested relative entry.
	sumsDir := filepath.Join(base, "sums")
	entryDir := filepath.Join(sumsDir, "sub")
	mustMkdir(t, entryDir)
	entry := filepath.Join(entryDir, "entry.txt")
	mustWrite(t, entry, "entry")
	entryTrash := fileLocksFor(fileops.Request{Op: fileops.OpTrash, Sources: []string{entry}})
	verifyLocks := mustHashLocks(t, hashLockPlan(t, "verify", hashVerifyOptions(), []string{filepath.Join(sumsDir, "SUMS.sha256")}, "", "", ""))
	if !locksConflict(verifyLocks, [][]task.TargetKey{entryTrash}) {
		t.Fatalf("verify locks %v do not conflict with FileOps on nested entry: %v", verifyLocks, entryTrash)
	}

	// NFC and case folding share one boundary: a decomposed FileOps path and a
	// composed hash path (or a different case) still conflict.
	decomposed := filepath.Join(base, "cafe\u0301")
	composed := filepath.Join(base, "caf\u00e9")
	mustMkdir(t, decomposed)
	mustWrite(t, filepath.Join(decomposed, "victim.txt"), "NFC")
	mustWrite(t, filepath.Join(decomposed, "data.txt"), "DATA")
	nfcFileLocks := fileLocksFor(fileops.Request{Op: fileops.OpTrash, Sources: []string{filepath.Join(decomposed, "victim.txt")}})
	nfcHashLocks := mustHashLocks(t, hashLockPlan(t, "nfc", hashDigestOptions(false), []string{filepath.Join(composed, "data.txt")}, "", "", ""))
	if !locksConflict(nfcHashLocks, [][]task.TargetKey{nfcFileLocks}) {
		t.Fatalf("NFC hash locks %v do not conflict with FileOps locks %v", nfcHashLocks, nfcFileLocks)
	}

	caseDir := filepath.Join(base, "CaseDir")
	mustMkdir(t, caseDir)
	mustWrite(t, filepath.Join(caseDir, "victim.txt"), "CASE")
	caseFileLocks := fileLocksFor(fileops.Request{Op: fileops.OpTrash, Sources: []string{filepath.Join(caseDir, "victim.txt")}})
	caseHashLocks := mustHashLocks(t, hashLockPlan(t, "case", hashDigestOptions(false), []string{filepath.Join(base, "casedir", "other.txt")}, "", "", ""))
	if !locksConflict(caseHashLocks, [][]task.TargetKey{caseFileLocks}) {
		t.Fatalf("case-folded hash locks %v do not conflict with FileOps locks %v", caseHashLocks, caseFileLocks)
	}
	nfcVerifyLocks := mustHashLocks(t, hashLockPlan(t, "nfc-verify", hashVerifyOptions(), []string{filepath.Join(composed, "SUMS.sha256")}, "", "", ""))
	if !locksConflict(nfcVerifyLocks, [][]task.TargetKey{nfcFileLocks}) {
		t.Fatalf("NFC verify parent locks %v do not conflict with nested FileOps locks %v", nfcVerifyLocks, nfcFileLocks)
	}
}

// TestHashQueueLocksAllInputRootsAndSiblingParallelism drives the real task
// queue with a scripted engine gated per plan: same and ancestor roots wait,
// sibling directories run in parallel, and a multi-input hash waits for every
// input root rather than just the first. Real hash execution is covered in
// internal/app/hash_tasks_test.go; this test pins queue lock behavior.
func TestHashQueueLocksAllInputRootsAndSiblingParallelism(t *testing.T) {
	base := t.TempDir()
	dirA := filepath.Join(base, "dirA")
	dirB := filepath.Join(base, "dirB")
	dirC := filepath.Join(base, "dirC")
	subA := filepath.Join(dirA, "sub")
	for _, d := range []string{subA, dirB, dirC} {
		mustMkdir(t, d)
	}
	fileA := filepath.Join(dirA, "a.txt")
	fileB := filepath.Join(dirB, "b.txt")
	fileC := filepath.Join(dirC, "c.txt")
	for _, f := range []string{fileA, fileB, fileC} {
		mustWrite(t, f, "x")
	}

	gates := map[string]chan struct{}{"plan-holdA": make(chan struct{}), "plan-holdC": make(chan struct{})}
	var mu sync.Mutex
	var starts []string
	engine := &fakeEngine{run: func(ctx context.Context, plan archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
		mu.Lock()
		starts = append(starts, plan.PlanID)
		mu.Unlock()
		if gate, held := gates[plan.PlanID]; held {
			select {
			case <-gate:
			case <-ctx.Done():
				return archive.RunResult{Status: archive.RunCancelled}, nil
			}
		}
		return archive.RunResult{Status: archive.RunCompleted, Files: 1}, nil
	}}
	svc := newTestService(t, engine, nil)
	submit := func(plan archive.OperationPlan, batch string) TaskView {
		t.Helper()
		view, err := svc.Submit(JobIntent{BatchID: task.BatchID(batch), CommandID: command.IDArchiveHashSHA256, Plan: plan}, SubmitOptions{})
		if err != nil {
			t.Fatalf("Submit(%s): %v", plan.PlanID, err)
		}
		return view
	}
	waitStart := func(label string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			mu.Lock()
			found := false
			for _, got := range starts {
				if got == label {
					found = true
					break
				}
			}
			mu.Unlock()
			if found {
				return
			}
			if time.Now().After(deadline) {
				mu.Lock()
				seen := append([]string(nil), starts...)
				mu.Unlock()
				t.Fatalf("task %s did not start; starts=%v", label, seen)
			}
			time.Sleep(time.Millisecond)
		}
	}
	state := func(id string) task.TaskState {
		t.Helper()
		view := findView(svc, id)
		if view == nil {
			t.Fatalf("task %s missing", id)
		}
		return view.State
	}

	holdA := submit(hashLockPlan(t, "holdA", hashDigestOptions(true), []string{dirA}, "", "", ""), "hash-lock-a")
	waitStart("plan-holdA")
	if got := state(holdA.ID); got != task.Running {
		t.Fatalf("holdA state = %s, want running", got)
	}
	// Descendant input waits for the ancestor directory's lock.
	subPlan := hashLockPlan(t, "subA", hashDigestOptions(true), []string{subA}, "", "", "")
	subView := submit(subPlan, "hash-lock-a")
	awaitView(t, svc, subView.ID, func(v TaskView) bool { return v.State == task.Queued })
	// A single file inside the held directory also waits.
	fileView := submit(hashLockPlan(t, "fileA", hashDigestOptions(false), []string{fileA}, "", "", ""), "hash-lock-a")
	awaitView(t, svc, fileView.ID, func(v TaskView) bool { return v.State == task.Queued })
	// Sibling directory dirB is independent and finishes while dirA is held.
	dirBView := submit(hashLockPlan(t, "dirB", hashDigestOptions(true), []string{dirB}, "", "", ""), "hash-lock-b")
	waitStart("plan-dirB")
	awaitTerminal(t, svc, dirBView.ID)
	if got := state(subView.ID); got != task.Queued {
		t.Fatalf("descendant hash state while ancestor held = %s, want queued", got)
	}
	if got := state(fileView.ID); got != task.Queued {
		t.Fatalf("file-in-dir hash state while dir held = %s, want queued", got)
	}

	close(gates["plan-holdA"])
	awaitTerminal(t, svc, holdA.ID)
	awaitTerminal(t, svc, subView.ID)
	awaitTerminal(t, svc, fileView.ID)
	mu.Lock()
	firstStarts := append([]string(nil), starts...)
	mu.Unlock()
	if len(firstStarts) < 2 || firstStarts[0] != "plan-holdA" || firstStarts[1] != "plan-dirB" {
		t.Fatalf("starts = %v, want holdA and dirB before any dirA-dependent task", firstStarts)
	}
	for _, label := range firstStarts[2:] {
		if label != "plan-subA" && label != "plan-fileA" {
			t.Fatalf("unexpected task started before dirA was released: %s", label)
		}
	}

	// Now hold dirC: the multi-input plan lists a free dirB first and the held
	// dirC second. It must wait for dirC (all roots are locked), while a plain
	// dirB task still runs in parallel.
	holdC := submit(hashLockPlan(t, "holdC", hashDigestOptions(true), []string{dirC}, "", "", ""), "hash-lock-c")
	waitStart("plan-holdC")
	multi := submit(hashLockPlan(t, "multi", hashDigestOptions(false), []string{fileB, fileC}, "", "", ""), "hash-lock-multi")
	awaitView(t, svc, multi.ID, func(v TaskView) bool { return v.State == task.Queued })
	otherB := submit(hashLockPlan(t, "otherB", hashDigestOptions(false), []string{filepath.Join(dirB, "other.txt")}, "", "", ""), "hash-lock-b2")
	waitStart("plan-otherB")
	awaitTerminal(t, svc, otherB.ID)
	if got := state(multi.ID); got != task.Queued {
		t.Fatalf("multi-input hash state while its second root is held = %s, want queued", got)
	}
	close(gates["plan-holdC"])
	awaitTerminal(t, svc, holdC.ID)
	awaitTerminal(t, svc, multi.ID)
}

// TestHashSubmitInvalidIsAtomic proves a rejected hash batch leaves no task
// registered and never starts the engine.
func TestHashSubmitInvalidIsAtomic(t *testing.T) {
	base := t.TempDir()
	ran := false
	engine := &fakeEngine{run: func(context.Context, archive.OperationPlan, archive.RunOptions) (archive.RunResult, error) {
		ran = true
		return archive.RunResult{Status: archive.RunCompleted}, nil
	}}
	svc := newTestService(t, engine, nil)
	good := hashLockPlan(t, "good", hashDigestOptions(false), []string{filepath.Join(base, "a.txt")}, "", "", "")
	bad := hashLockPlan(t, "bad", hashDigestOptions(false), []string{filepath.Join(base, "b.txt")}, "", "", "")
	bad.SnapshotID = "another-snapshot"
	views, err := svc.SubmitBatch([]JobIntent{
		{BatchID: "hash-atomic", CommandID: command.IDArchiveHashSHA256, Plan: good},
		{BatchID: "hash-atomic", CommandID: command.IDArchiveHashSHA256, Plan: bad},
	}, SubmitOptions{})
	if !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("SubmitBatch mixed valid/invalid error = %v, want ErrInvalidIntent", err)
	}
	if len(views) != 0 || len(svc.Tasks()) != 0 {
		t.Fatalf("rejected hash batch registered tasks: views=%v tasks=%v", views, svc.Tasks())
	}
	if ran {
		t.Fatal("engine ran a task from a rejected hash batch")
	}
}
