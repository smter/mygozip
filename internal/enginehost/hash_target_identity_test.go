package enginehost

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/safefs"
)

// E1-E10 for ticket 124: the checksum-file target identity pin, the explicit
// ExpectedTargetIdentity/ExpectedAbsent contract, and its runtime enforcement.
// These tests use the real worker and the SafeFS publication path.

func hashChecksumRequest(src string, overwrite archive.OverwritePolicy) archive.Request {
	return archive.Request{
		Operation: archive.OperationHash,
		Inputs:    []string{src},
		Hash:      &archive.HashOptions{Mode: archive.HashModeChecksumFile, Algorithms: []archive.HashName{"SHA256"}},
		Overwrite: overwrite,
	}
}

func hashTargetExisting(t *testing.T, path string) (safefs.Existing, bool) {
	t.Helper()
	root, err := safefs.OpenRoot(filepath.Dir(path), safefs.RootOptions{})
	if err != nil {
		t.Fatalf("open target root: %v", err)
	}
	defer root.Close()
	rel, err := safefs.ParseRelativePath(filepath.Base(path))
	if err != nil {
		t.Fatalf("parse target name: %v", err)
	}
	existing, ierr := root.Inspect(rel)
	if errors.Is(ierr, safefs.ErrNotFound) {
		return safefs.Existing{}, false
	}
	if ierr != nil {
		t.Fatalf("inspect target: %v", ierr)
	}
	return existing, true
}

func hashTargetIdentity(t *testing.T, path string) string {
	t.Helper()
	existing, ok := hashTargetExisting(t, path)
	if !ok || existing.Kind != safefs.OutputFile {
		t.Fatalf("target %q is not an existing regular file: ok=%v existing=%+v", path, ok, existing)
	}
	return existing.Identity.String()
}

func hashSwapTarget(t *testing.T, target string, content []byte) {
	t.Helper()
	swap := filepath.Join(filepath.Dir(target), ".swap-"+filepath.Base(target))
	hashWrite(t, swap, content)
	if err := os.Rename(swap, target); err != nil {
		t.Fatalf("swap target: %v", err)
	}
}

func hashWriteTargetInPlace(t *testing.T, target string, content []byte) {
	t.Helper()
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatalf("open target in place: %v", err)
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		t.Fatalf("write target in place: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close target: %v", err)
	}
}

// TestHashTargetIdentityPlanPinAndReplaceBinding covers E1/E2: Plan pins the
// observed regular target identity into PlanID, and Replace requires that exact
// pin (or an explicit absent confirmation) rather than authorizing a new inode.
func TestHashTargetIdentityPlanPinAndReplaceBinding(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("checksum file publication needs the SafeFS write bridge")
	}
	e := hashTestEngine(t)
	ctx := shortCtx(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "data.txt")
	target := filepath.Join(dir, "data.txt.sha256")
	hashWrite(t, src, []byte("hello\n"))
	hashWrite(t, target, []byte("USER DATA TO PROTECT\n"))
	pinA := hashTargetIdentity(t, target)

	planA, err := e.Plan(ctx, hashChecksumRequest(src, archive.OverwriteAsk))
	if err != nil {
		t.Fatalf("Plan ask: %v", err)
	}
	if planA.Target.ExistingIdentity != pinA {
		t.Fatalf("ask pin = %q, want %q", planA.Target.ExistingIdentity, pinA)
	}
	if len(planA.Warnings) != 1 || planA.Warnings[0].Code != warnTargetExists {
		t.Fatalf("ask warnings = %+v, want targetExists", planA.Warnings)
	}
	again, err := e.Plan(ctx, hashChecksumRequest(src, archive.OverwriteAsk))
	if err != nil || again.PlanID != planA.PlanID {
		t.Fatalf("repeat Ask plan id = %q err=%v, want %q", again.PlanID, err, planA.PlanID)
	}

	// Swapping in a new inode changes the pin and the PlanID for the same source.
	hashSwapTarget(t, target, []byte("SECOND USER DATA TO PROTECT\n"))
	pinB := hashTargetIdentity(t, target)
	if pinB == pinA {
		t.Fatalf("target swap kept the same identity %q", pinA)
	}
	planB, err := e.Plan(ctx, hashChecksumRequest(src, archive.OverwriteAsk))
	if err != nil {
		t.Fatalf("Plan ask after swap: %v", err)
	}
	if planB.Target.ExistingIdentity != pinB || planB.PlanID == planA.PlanID {
		t.Fatalf("pin/plan id after swap = %q/%q, want %q and a different plan id", planB.Target.ExistingIdentity, planB.PlanID, pinB)
	}

	// A stale pin, a missing expectation and a wrong expectation are all refused.
	stale := hashChecksumRequest(src, archive.OverwriteReplace)
	stale.ExpectedTargetIdentity = pinA
	if _, err := e.Plan(ctx, stale); err == nil {
		t.Fatal("Replace with the old pin succeeded")
	} else {
		hashErrorCode(t, err, CodeConflict)
	}
	if _, err := e.Plan(ctx, hashChecksumRequest(src, archive.OverwriteReplace)); err == nil {
		t.Fatal("Replace without ExpectedTargetIdentity succeeded")
	} else {
		hashErrorCode(t, err, CodeConflict)
	}
	wrong := hashChecksumRequest(src, archive.OverwriteReplace)
	wrong.ExpectedTargetIdentity = "v1:0000000000000001:ffffffffffffffffffffffffffffffff"
	if _, err := e.Plan(ctx, wrong); err == nil {
		t.Fatal("Replace with a wrong pin succeeded")
	} else {
		hashErrorCode(t, err, CodeConflict)
	}
	expectAbsent := hashChecksumRequest(src, archive.OverwriteReplace)
	expectAbsent.ExpectedAbsent = true
	if _, err := e.Plan(ctx, expectAbsent); err == nil {
		t.Fatal("Replace with ExpectedAbsent over an existing target succeeded")
	} else {
		hashErrorCode(t, err, CodeConflict)
	}

	// A matching pin is accepted; the source is rebound at the Replace plan.
	hashWrite(t, src, []byte("hello2\n"))
	replaceReq := hashChecksumRequest(src, archive.OverwriteReplace)
	replaceReq.ExpectedTargetIdentity = pinB
	planReplace, err := e.Plan(ctx, replaceReq)
	if err != nil {
		t.Fatalf("Plan replace with current pin: %v", err)
	}
	if planReplace.Target.ExistingIdentity != pinB {
		t.Fatalf("replace pin = %q, want %q", planReplace.Target.ExistingIdentity, pinB)
	}
	if !plannerHasWarning(planReplace.Warnings, warnTargetExists) {
		t.Fatalf("replace warnings = %+v, want targetExists", planReplace.Warnings)
	}
	res, err := e.Run(ctx, planReplace, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run replace: %v", err)
	}
	if res.Status != archive.RunCompleted || len(res.Artifacts) != 1 || res.Artifacts[0] != target {
		t.Fatalf("replace result = %+v", res)
	}
	want := []byte(hashSHA256Hex([]byte("hello2\n")) + "  data.txt\n")
	if got := hashRead(t, target); !bytes.Equal(got, want) {
		t.Fatalf("replaced target = %q, want %q", got, want)
	}
	if got := hashRead(t, src); !bytes.Equal(got, []byte("hello2\n")) {
		t.Fatalf("source changed during replace: %q", got)
	}

	// A target that appears or disappears around an absent-confirmed Replace is
	// never silently replaced or created.
	absentDir := t.TempDir()
	absentSrc := filepath.Join(absentDir, "absent.txt")
	absentTarget := filepath.Join(absentDir, "absent.txt.sha256")
	hashWrite(t, absentSrc, []byte("absent\n"))
	absentAsk, err := e.Plan(ctx, hashChecksumRequest(absentSrc, archive.OverwriteAsk))
	if err != nil {
		t.Fatalf("Plan ask absent: %v", err)
	}
	if absentAsk.Target.ExistingIdentity != "" || len(absentAsk.Warnings) != 0 {
		t.Fatalf("absent ask = pin %q warnings %+v, want empty", absentAsk.Target.ExistingIdentity, absentAsk.Warnings)
	}
	absentReq := hashChecksumRequest(absentSrc, archive.OverwriteReplace)
	absentReq.ExpectedAbsent = true
	absentPlan, err := e.Plan(ctx, absentReq)
	if err != nil {
		t.Fatalf("Plan replace absent: %v", err)
	}
	if absentPlan.Target.ExistingIdentity != "" {
		t.Fatalf("absent replace pin = %q, want empty", absentPlan.Target.ExistingIdentity)
	}
	hashWrite(t, absentTarget, []byte("APPEARED AFTER PLAN\n"))
	if _, err := e.Run(ctx, absentPlan, archive.RunOptions{}); err == nil {
		t.Fatal("absent-confirmed Replace ran after the target appeared")
	} else {
		hashErrorCode(t, err, CodeConflict)
	}
	if got := hashRead(t, absentTarget); !bytes.Equal(got, []byte("APPEARED AFTER PLAN\n")) {
		t.Fatalf("target that appeared was overwritten: %q", got)
	}
	if err := os.Remove(absentTarget); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Run(ctx, absentPlan, archive.RunOptions{}); err != nil {
		t.Fatalf("Run absent-confirmed create: %v", err)
	}
	if got := hashRead(t, absentTarget); !bytes.Equal(got, []byte(hashSHA256Hex([]byte("absent\n"))+"  absent.txt\n")) {
		t.Fatalf("absent-confirmed create target = %q", got)
	}
}

// TestHashTargetIdentityNonRegularAndMissing covers E4/E8: non-regular targets
// are refused at confirmation time, missing targets conflict, and a Replace
// plan whose target vanishes before Run is refused.
func TestHashTargetIdentityNonRegularAndMissing(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("checksum file publication needs the SafeFS write bridge")
	}
	e := hashTestEngine(t)
	ctx := shortCtx(t)

	dir := t.TempDir()
	src := filepath.Join(dir, "plain.txt")
	target := filepath.Join(dir, "plain.txt.sha256")
	hashWrite(t, src, []byte("plain\n"))
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	hashWrite(t, filepath.Join(target, "keep.bin"), []byte("keep\n"))
	askPlan, err := e.Plan(ctx, hashChecksumRequest(src, archive.OverwriteAsk))
	if err != nil {
		t.Fatalf("Plan ask over directory: %v", err)
	}
	if askPlan.Target.ExistingIdentity != "" || !plannerHasWarning(askPlan.Warnings, warnTargetExists) {
		t.Fatalf("directory ask = pin %q warnings %+v, want no pin and targetExists", askPlan.Target.ExistingIdentity, askPlan.Warnings)
	}
	if _, err := e.Plan(ctx, hashChecksumRequest(src, archive.OverwriteReplace)); err == nil {
		t.Fatal("Replace over a directory plan succeeded")
	} else {
		hashErrorCode(t, err, CodeConflict)
	}
	if got := hashRead(t, filepath.Join(target, "keep.bin")); !bytes.Equal(got, []byte("keep\n")) {
		t.Fatalf("directory target changed: %q", got)
	}

	// Symlink target: no pin, Replace refused, victim and link remain.
	symDir := t.TempDir()
	symSrc := filepath.Join(symDir, "sym.txt")
	symTarget := filepath.Join(symDir, "sym.txt.sha256")
	victim := filepath.Join(symDir, "victim.bin")
	hashWrite(t, symSrc, []byte("sym\n"))
	hashWrite(t, victim, []byte("victim\n"))
	if err := os.Symlink(victim, symTarget); err != nil {
		t.Fatal(err)
	}
	symAsk, err := e.Plan(ctx, hashChecksumRequest(symSrc, archive.OverwriteAsk))
	if err != nil {
		t.Fatalf("Plan ask over symlink: %v", err)
	}
	if symAsk.Target.ExistingIdentity != "" || !plannerHasWarning(symAsk.Warnings, warnTargetExists) {
		t.Fatalf("symlink ask = pin %q warnings %+v", symAsk.Target.ExistingIdentity, symAsk.Warnings)
	}
	if _, err := e.Plan(ctx, hashChecksumRequest(symSrc, archive.OverwriteReplace)); err == nil {
		t.Fatal("Replace over a symlink plan succeeded")
	} else {
		hashErrorCode(t, err, CodeConflict)
	}
	if got := hashRead(t, victim); !bytes.Equal(got, []byte("victim\n")) {
		t.Fatalf("symlink victim changed: %q", got)
	}
	if li, err := os.Lstat(symTarget); err != nil || li.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink target changed: li=%v err=%v", li, err)
	}

	// Existing regular target removed before Replace Plan or before Run.
	gDir := t.TempDir()
	gSrc := filepath.Join(gDir, "gone.txt")
	gTarget := filepath.Join(gDir, "gone.txt.sha256")
	hashWrite(t, gSrc, []byte("gone\n"))
	hashWrite(t, gTarget, []byte("OLD\n"))
	gAsk, err := e.Plan(ctx, hashChecksumRequest(gSrc, archive.OverwriteAsk))
	if err != nil {
		t.Fatalf("Plan ask gone: %v", err)
	}
	pin := gAsk.Target.ExistingIdentity
	if pin == "" {
		t.Fatal("regular target got no pin")
	}
	if err := os.Remove(gTarget); err != nil {
		t.Fatal(err)
	}
	rGone := hashChecksumRequest(gSrc, archive.OverwriteReplace)
	rGone.ExpectedTargetIdentity = pin
	if _, err := e.Plan(ctx, rGone); err == nil {
		t.Fatal("Replace plan succeeded after target vanished")
	} else {
		hashErrorCode(t, err, CodeConflict)
	}
	if _, ok := hashTargetExisting(t, gTarget); ok {
		t.Fatal("Replace plan recreated a vanished target")
	}

	// Plan first, then remove before Run.
	hashWrite(t, gTarget, []byte("OLD2\n"))
	gAsk, err = e.Plan(ctx, hashChecksumRequest(gSrc, archive.OverwriteAsk))
	if err != nil {
		t.Fatalf("Plan ask gone2: %v", err)
	}
	gRep := hashChecksumRequest(gSrc, archive.OverwriteReplace)
	gRep.ExpectedTargetIdentity = gAsk.Target.ExistingIdentity
	gPlan, err := e.Plan(ctx, gRep)
	if err != nil {
		t.Fatalf("Plan replace gone2: %v", err)
	}
	if err := os.Remove(gTarget); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Run(ctx, gPlan, archive.RunOptions{}); err == nil {
		t.Fatal("Run succeeded after confirmed target vanished")
	} else {
		hashErrorCode(t, err, CodeConflict)
	}
	if _, ok := hashTargetExisting(t, gTarget); ok {
		t.Fatal("Run recreated a vanished target")
	}
}

// TestHashTargetIdentitySameInodeAndSourceStale covers E5/E6: content changes
// on the same inode keep the pin and are replaced as the same object, while a
// source change after the Replace plan remains PlanStale.
func TestHashTargetIdentitySameInodeAndSourceStale(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("checksum file publication needs the SafeFS write bridge")
	}
	e := hashTestEngine(t)
	ctx := shortCtx(t)

	dir := t.TempDir()
	src := filepath.Join(dir, "same.txt")
	target := filepath.Join(dir, "same.txt.sha256")
	hashWrite(t, src, []byte("same source\n"))
	hashWrite(t, target, []byte("OLD TARGET\n"))
	pin := hashTargetIdentity(t, target)
	ask, err := e.Plan(ctx, hashChecksumRequest(src, archive.OverwriteAsk))
	if err != nil {
		t.Fatalf("Plan ask same: %v", err)
	}
	if ask.Target.ExistingIdentity != pin {
		t.Fatalf("ask pin = %q, want %q", ask.Target.ExistingIdentity, pin)
	}
	hashWriteTargetInPlace(t, target, []byte("IN-PLACE CONTENT\n"))
	if got := hashTargetIdentity(t, target); got != pin {
		t.Fatalf("in-place write changed identity: %q -> %q", pin, got)
	}
	replace := hashChecksumRequest(src, archive.OverwriteReplace)
	replace.ExpectedTargetIdentity = pin
	plan, err := e.Plan(ctx, replace)
	if err != nil {
		t.Fatalf("Plan replace after in-place write: %v", err)
	}
	if _, err := e.Run(ctx, plan, archive.RunOptions{}); err != nil {
		t.Fatalf("Run replace after in-place write: %v", err)
	}
	wantSame := []byte(hashSHA256Hex([]byte("same source\n")) + "  same.txt\n")
	if got := hashRead(t, target); !bytes.Equal(got, wantSame) {
		t.Fatalf("in-place target was not replaced: %q", got)
	}

	// Source changes after a Replace plan remain PlanStale and leave the target.
	staleDir := t.TempDir()
	staleSrc := filepath.Join(staleDir, "stale.txt")
	staleTarget := filepath.Join(staleDir, "stale.txt.sha256")
	hashWrite(t, staleSrc, []byte("one\n"))
	hashWrite(t, staleTarget, []byte("OLD STALE TARGET\n"))
	staleAsk, err := e.Plan(ctx, hashChecksumRequest(staleSrc, archive.OverwriteAsk))
	if err != nil {
		t.Fatalf("Plan ask stale: %v", err)
	}
	staleReq := hashChecksumRequest(staleSrc, archive.OverwriteReplace)
	staleReq.ExpectedTargetIdentity = staleAsk.Target.ExistingIdentity
	stalePlan, err := e.Plan(ctx, staleReq)
	if err != nil {
		t.Fatalf("Plan replace stale: %v", err)
	}
	hashWrite(t, staleSrc, []byte("changed before run\n"))
	if _, err := e.Run(ctx, stalePlan, archive.RunOptions{}); err == nil {
		t.Fatal("Run succeeded after source changed")
	} else {
		hashErrorCode(t, err, CodePlanStale)
	}
	if got := hashRead(t, staleTarget); !bytes.Equal(got, []byte("OLD STALE TARGET\n")) {
		t.Fatalf("stale source run changed target: %q", got)
	}

	// A target swapped after the Replace plan but before Run is refused before
	// publication; the new target remains untouched.
	swapDir := t.TempDir()
	swapSrc := filepath.Join(swapDir, "swap.txt")
	swapTarget := filepath.Join(swapDir, "swap.txt.sha256")
	hashWrite(t, swapSrc, []byte("swap source\n"))
	hashWrite(t, swapTarget, []byte("OLD SWAP TARGET\n"))
	swapAsk, err := e.Plan(ctx, hashChecksumRequest(swapSrc, archive.OverwriteAsk))
	if err != nil {
		t.Fatalf("Plan ask swap: %v", err)
	}
	swapReq := hashChecksumRequest(swapSrc, archive.OverwriteReplace)
	swapReq.ExpectedTargetIdentity = swapAsk.Target.ExistingIdentity
	swapPlan, err := e.Plan(ctx, swapReq)
	if err != nil {
		t.Fatalf("Plan replace swap: %v", err)
	}
	hashSwapTarget(t, swapTarget, []byte("SWAPPED BEFORE RUN\n"))
	if _, err := e.Run(ctx, swapPlan, archive.RunOptions{}); err == nil {
		t.Fatal("Run overwrote a target swapped after planning")
	} else {
		hashErrorCode(t, err, CodeConflict)
	}
	if got := hashRead(t, swapTarget); !bytes.Equal(got, []byte("SWAPPED BEFORE RUN\n")) {
		t.Fatalf("pre-run swapped target was overwritten: %q", got)
	}
}

// TestHashTargetIdentityCommitRejectsSwapDuringHashing covers E7: an inode
// swap after the Run preflight but before Commit must be refused by the pinned
// OverwriteConfirmed intent and must not overwrite the new target.
func TestHashTargetIdentityCommitRejectsSwapDuringHashing(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("checksum file publication needs the SafeFS write bridge")
	}
	e := hashTestEngine(t)
	ctx := shortCtx(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "large.bin")
	target := filepath.Join(dir, "large.bin.sha256")
	large := bytes.Repeat([]byte("0123456789abcdef"), (24<<20)/16)
	hashWrite(t, src, large)
	hashWrite(t, target, []byte("OLD COMMIT TARGET\n"))
	ask, err := e.Plan(ctx, hashChecksumRequest(src, archive.OverwriteAsk))
	if err != nil {
		t.Fatalf("Plan ask commit: %v", err)
	}
	req := hashChecksumRequest(src, archive.OverwriteReplace)
	req.ExpectedTargetIdentity = ask.Target.ExistingIdentity
	plan, err := e.Plan(ctx, req)
	if err != nil {
		t.Fatalf("Plan replace commit: %v", err)
	}
	swap := filepath.Join(dir, ".swap-large.bin.sha256")
	hashWrite(t, swap, []byte("SWAPPED DURING HASHING\n"))
	var once sync.Once
	swapDone := make(chan error, 1)
	opts := archive.RunOptions{OnEvent: func(ev archive.Event) {
		if ev.Kind != archive.EventProgress {
			return
		}
		once.Do(func() {
			if err := os.Rename(swap, target); err != nil {
				swapDone <- err
				return
			}
			swapDone <- nil
		})
	}}
	if _, err := e.Run(ctx, plan, opts); err == nil {
		t.Fatal("Run overwrote a target swapped during hashing")
	} else {
		hashErrorCode(t, err, CodeConflict)
	}
	select {
	case err := <-swapDone:
		if err != nil {
			t.Fatalf("progress swap failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no progress event triggered the target swap")
	}
	if got := hashRead(t, target); !bytes.Equal(got, []byte("SWAPPED DURING HASHING\n")) {
		t.Fatalf("commit-time swapped target was overwritten: %q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".mygozip-staging-*")); len(left) != 0 {
		t.Fatalf("staging left behind: %v", left)
	}
}

// TestHashTargetIdentityHashOnlyExpectations covers E9/E10: expectation fields
// are read only by hash checksum-file Replace; other hash modes reject them,
// non-hash planning keeps ignoring them, and absence/presence combinations are
// explicit.
func TestHashTargetIdentityHashOnlyExpectations(t *testing.T) {
	e := openPlannerEngine(t, archive.StageGates{archive.GateRead: true, archive.GateHash: true})
	ctx := shortCtx(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "digest.txt")
	hashWrite(t, src, []byte("abc"))
	digestHash := &archive.HashOptions{Mode: archive.HashModeDigest, Algorithms: []archive.HashName{"SHA256"}}
	for _, tc := range []struct {
		name string
		req  archive.Request
	}{
		{"digest expected identity", archive.Request{Operation: archive.OperationHash, Inputs: []string{src}, Hash: digestHash, ExpectedTargetIdentity: "v1:0000000000000001:0123456789abcdef0123456789abcdef"}},
		{"digest expected absent", archive.Request{Operation: archive.OperationHash, Inputs: []string{src}, Hash: digestHash, ExpectedAbsent: true}},
		{"ask expected identity", func() archive.Request {
			r := hashChecksumRequest(src, archive.OverwriteAsk)
			r.ExpectedTargetIdentity = "v1:0000000000000001:0123456789abcdef0123456789abcdef"
			return r
		}()},
		{"ask expected absent", func() archive.Request {
			r := hashChecksumRequest(src, archive.OverwriteAsk)
			r.ExpectedAbsent = true
			return r
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := e.Plan(ctx, tc.req); err == nil {
				t.Fatalf("Plan(%s) accepted expectation fields", tc.name)
			} else {
				hashErrorCode(t, err, CodeInvalidRequest)
			}
		})
	}

	checksumPath := filepath.Join(dir, "digest.txt.sha256")
	hashWrite(t, checksumPath, []byte(hashSHA256Hex([]byte("abc"))+"  digest.txt\n"))
	verifyReq := archive.Request{Operation: archive.OperationHash, Inputs: []string{checksumPath}, Hash: &archive.HashOptions{Mode: archive.HashModeVerifyChecksum}, ExpectedAbsent: true}
	if _, err := e.Plan(ctx, verifyReq); err == nil {
		t.Fatal("verify Plan accepted expectation fields")
	} else {
		hashErrorCode(t, err, CodeInvalidRequest)
	}

	// Non-hash planning does not read these fields and keeps its policy.
	tarPath := filepath.Join(dir, "sample.tar")
	writePlannerTar(t, tarPath, []plannerTarEntry{{name: "a.txt", data: "a"}})
	ref := archive.ArchiveRef{Path: tarPath}
	testPlan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &ref, Overwrite: archive.OverwriteReplace, ExpectedAbsent: true, ExpectedTargetIdentity: "v1:0000000000000001:0123456789abcdef0123456789abcdef"})
	if err != nil {
		t.Fatalf("non-hash Plan rejected ignored expectation fields: %v", err)
	}
	if testPlan.Operation != archive.OperationTest || testPlan.Target != (archive.Target{}) {
		t.Fatalf("non-hash plan = %+v", testPlan)
	}
}
