package enginehost

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"mygozip/internal/archive"
)

func writeFingerprintFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func fingerprintForTest(t *testing.T, op archive.Operation, ref *archive.ArchiveRef, inputs []string, targetRoot string) *fingerprintData {
	t.Helper()
	targetID := ""
	if targetRoot != "" {
		id, handle, err := targetRootState(targetRoot, true)
		if err != nil {
			t.Fatalf("targetRootState: %v", err)
		}
		if handle != nil {
			_ = handle.Close()
		}
		targetID = id
	}
	fp, err := buildFingerprint(op, ref, inputs, targetRoot, targetID, false)
	if err != nil {
		t.Fatalf("buildFingerprint: %v", err)
	}
	return fp
}

func TestFingerprintArchiveAndVolumes(t *testing.T) {
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "sample.7z")
	writeFingerprintFile(t, archivePath, []byte("first-header-bytes-and-payload"))
	ref, err := archive.NewArchiveRef(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	base := fingerprintForTest(t, archive.OperationTest, &ref, nil, "")
	if base.Version != fingerprintVersion || len(base.Entries) != 1 || base.Entries[0].Kind != "archive" || base.Entries[0].ID == "" || base.Entries[0].Header == "" {
		t.Fatalf("fingerprint = %+v", base)
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		if base.Entries[0].ID == "unknown" || !strings.Contains(base.Entries[0].ID, ":") {
			t.Fatalf("unix fileID = %q, want dev:ino", base.Entries[0].ID)
		}
	}
	again := fingerprintForTest(t, archive.OperationTest, &ref, nil, "")
	if again.digest() != base.digest() {
		t.Fatalf("repeated fingerprint differs: %s vs %s", base.digest(), again.digest())
	}
	// Same size and restored mtime: the header hash still catches the change.
	info, err := os.Stat(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	writeFingerprintFile(t, archivePath, []byte("second-header-bytes-and-payloa"))
	if err := os.Chtimes(archivePath, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	changed := fingerprintForTest(t, archive.OperationTest, &ref, nil, "")
	if changed.digest() == base.digest() {
		t.Fatalf("header change was not fingerprinted")
	}
	if changed.Entries[0].Header == base.Entries[0].Header {
		t.Fatalf("header hash did not change")
	}
	// Ordered volume set: adding a volume changes the fingerprint; a missing
	// volume fails the plan as SourceUnavailable.
	vol2 := filepath.Join(dir, "sample.7z.002")
	writeFingerprintFile(t, vol2, []byte("volume-two"))
	voltRef := archive.ArchiveRef{Path: archivePath, Volumes: []string{archivePath, vol2}}
	withVolumes := fingerprintForTest(t, archive.OperationTest, &voltRef, nil, "")
	if withVolumes.digest() == changed.digest() || len(withVolumes.Entries) != 2 || withVolumes.Entries[0].Kind != "volume" || withVolumes.Entries[1].Kind != "volume" {
		t.Fatalf("volume fingerprint = %+v", withVolumes)
	}
	writeFingerprintFile(t, archivePath, []byte("first-header-bytes-and-payload"))
	missingVol := archive.ArchiveRef{Path: archivePath, Volumes: []string{archivePath, filepath.Join(dir, "missing.7z.002")}}
	if _, ferr := buildFingerprint(archive.OperationTest, &missingVol, nil, "", "", false); ferr == nil || ferr.Code != CodeSourceUnavailable {
		t.Fatalf("missing volume error = %v, want SourceUnavailable", ferr)
	}
	if _, ferr := buildFingerprint(archive.OperationTest, &missingVol, nil, "", "", true); ferr == nil || ferr.Code != CodePlanStale {
		t.Fatalf("missing volume run error = %v, want PlanStale", ferr)
	}
}

func TestFingerprintCreateInputsAndTargetRoot(t *testing.T) {
	dir := t.TempDir()
	inDir := filepath.Join(dir, "in")
	if err := os.MkdirAll(filepath.Join(inDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFingerprintFile(t, filepath.Join(inDir, "a.txt"), []byte("a"))
	fileInput := filepath.Join(dir, "loose.txt")
	writeFingerprintFile(t, fileInput, []byte("loose"))
	target := filepath.Join(dir, "out")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	fp := fingerprintForTest(t, archive.OperationCreate, nil, []string{inDir, fileInput}, target)
	if len(fp.Entries) != 3 || fp.Entries[0].Kind != "input-dir" || fp.Entries[1].Kind != "input-file" || fp.Entries[2].Kind != "target-root" {
		t.Fatalf("create fingerprint = %+v", fp.Entries)
	}
	if fp.Entries[0].Size != 0 || fp.Entries[0].MTime != 0 {
		t.Fatalf("directory input pinned content metadata: %+v", fp.Entries[0])
	}
	// Adding content inside a directory input is an ordinary content change:
	// it must not make the plan stale.
	writeFingerprintFile(t, filepath.Join(inDir, "new.txt"), []byte("new"))
	if again := fingerprintForTest(t, archive.OperationCreate, nil, []string{inDir, fileInput}, target); again.digest() != fp.digest() {
		t.Fatalf("directory content change altered the fingerprint")
	}
	// A file input's metadata is pinned.
	time.Sleep(2 * time.Millisecond)
	writeFingerprintFile(t, fileInput, []byte("loose-changed"))
	if changed := fingerprintForTest(t, archive.OperationCreate, nil, []string{inDir, fileInput}, target); changed.digest() == fp.digest() {
		t.Fatalf("file input change was not fingerprinted")
	}
	// Replacing the target root identity changes the fingerprint.
	if err := os.RemoveAll(target); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	recreated := fingerprintForTest(t, archive.OperationCreate, nil, []string{inDir, fileInput}, target)
	if recreated.digest() == fp.digest() {
		t.Fatalf("recreated target root kept the same fingerprint")
	}
	if recreated.Entries[2].ID == "unknown" || recreated.Entries[2].ID == "absent" {
		t.Fatalf("target root identity = %q", recreated.Entries[2].ID)
	}
	// An absent target root is pinned as "absent" and changes when created.
	absentRoot := filepath.Join(dir, "new-target")
	absent := fingerprintForTest(t, archive.OperationCreate, nil, []string{inDir}, absentRoot)
	if len(absent.Entries) != 2 || absent.Entries[1].ID != "absent" {
		t.Fatalf("absent target fingerprint = %+v", absent.Entries)
	}
	if err := os.MkdirAll(absentRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	present := fingerprintForTest(t, archive.OperationCreate, nil, []string{inDir}, absentRoot)
	if present.digest() == absent.digest() || present.Entries[1].ID == "absent" {
		t.Fatalf("present target fingerprint = %+v", present.Entries)
	}
}

func TestTargetRootState(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "root")
	if err := os.Mkdir(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	id, handle, err := targetRootState(existing, true)
	if err != nil || handle == nil || id == "" || id == "absent" {
		t.Fatalf("existing root: id=%q handle=%v err=%v", id, handle != nil, err)
	}
	if handle.Identity().String() != id {
		t.Fatalf("root identity mismatch: %q vs %q", handle.Identity().String(), id)
	}
	_ = handle.Close()
	missing := filepath.Join(dir, "absent")
	if got, h, err := targetRootState(missing, true); err != nil || h != nil || got != "absent" {
		t.Fatalf("absent root = %q, handle=%v, err=%v", got, h != nil, err)
	}
	if got, _, err := targetRootState(missing, false); err != nil || got != "absent" {
		t.Fatalf("absent root at run = %q, err=%v", got, err)
	}
	if _, _, err := targetRootState(filepath.Join(dir, "no-parent", "child"), true); err == nil || err.Code != CodeUnsafeTarget {
		t.Fatalf("missing parent = %v, want UnsafeTarget", err)
	}
	filePath := filepath.Join(dir, "plain-file")
	writeFingerprintFile(t, filePath, []byte("x"))
	if _, _, err := targetRootState(filePath, true); err == nil || err.Code != CodeUnsafeTarget {
		t.Fatalf("file target = %v, want UnsafeTarget", err)
	}
	if _, _, err := targetRootState(filePath, false); err == nil || err.Code != CodePlanStale {
		t.Fatalf("file target at run = %v, want PlanStale", err)
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(dir, "link")
		if err := os.Symlink(existing, link); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		if _, _, err := targetRootState(link, true); err == nil || err.Code != CodeUnsafeTarget {
			t.Fatalf("symlink target = %v, want UnsafeTarget", err)
		}
	}
}

func TestVerifyPlanFingerprintStale(t *testing.T) {
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "sample.7z")
	writeFingerprintFile(t, archivePath, []byte("original archive header and payload"))
	targetRoot := filepath.Join(dir, "out")
	if err := os.MkdirAll(targetRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	ref, err := archive.NewArchiveRef(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	fp, ferr := buildFingerprint(archive.OperationExtract, &ref, nil, targetRoot, mustTargetID(t, targetRoot), false)
	if ferr != nil {
		t.Fatal(ferr)
	}
	plan := archive.OperationPlan{
		PlanID: "plan-test-1", Operation: archive.OperationExtract, Format: archive.Format7z,
		Source: archive.Source{Archive: &ref, Fingerprint: fp.digest()}, Target: archive.Target{Root: targetRoot},
	}
	engine := &Engine{plans: map[string]*planState{plan.PlanID: {fp: fp}}}
	if err := verifyPlanFingerprint(engine, plan); err != nil {
		t.Fatalf("matching fingerprint rejected: %v", err)
	}
	// Source mutation after planning is stale and names the changed source.
	writeFingerprintFile(t, archivePath, []byte("mutated archive header and payload!!"))
	if err := verifyPlanFingerprint(engine, plan); err == nil || err.Code != CodePlanStale {
		t.Fatalf("source mutation = %v, want PlanStale", err)
	} else if err.Path != archivePath || !strings.Contains(err.Error(), "SourceChanged") {
		t.Fatalf("source stale error path/message = %q / %q", err.Path, err.Message)
	}
	// A fresh plan against the current (mutated) source; then the target root
	// is removed and recreated. The new plan must go stale on the target
	// identity and name the target root.
	fresh, ferr := buildFingerprint(archive.OperationExtract, &ref, nil, targetRoot, mustTargetID(t, targetRoot), false)
	if ferr != nil {
		t.Fatal(ferr)
	}
	freshPlan := plan
	freshPlan.Source.Fingerprint = fresh.digest()
	engine = &Engine{plans: map[string]*planState{freshPlan.PlanID: {fp: fresh}}}
	if err := os.RemoveAll(targetRoot); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(targetRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := verifyPlanFingerprint(engine, freshPlan); err == nil || err.Code != CodePlanStale {
		t.Fatalf("target root replacement = %v, want PlanStale", err)
	} else if err.Path != targetRoot {
		t.Fatalf("target stale path = %q, want %q", err.Path, targetRoot)
	}
	// Removing the target root (present -> absent) is also stale.
	if err := os.RemoveAll(targetRoot); err != nil {
		t.Fatal(err)
	}
	if err := verifyPlanFingerprint(engine, freshPlan); err == nil || err.Code != CodePlanStale {
		t.Fatalf("removed target root = %v, want PlanStale", err)
	}
	// A tampered opaque fingerprint is rejected once the target root exists
	// again.
	if err := os.MkdirAll(targetRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	bad := freshPlan
	bad.Source.Fingerprint = "fp1:sha256:deadbeef"
	if err := verifyPlanFingerprint(engine, bad); err == nil || err.Code != CodePlanStale {
		t.Fatalf("tampered fingerprint = %v, want PlanStale", err)
	}
	// Without Engine state the recomputed digest still rejects and reports a
	// concrete source path.
	if err := verifyPlanFingerprint(&Engine{plans: map[string]*planState{}}, bad); err == nil || err.Code != CodePlanStale {
		t.Fatalf("stateless tampered fingerprint = %v, want PlanStale", err)
	} else if err.Path == "" {
		t.Fatalf("stateless stale error has no path")
	}
}

func mustTargetID(t *testing.T, root string) string {
	t.Helper()
	id, handle, err := targetRootState(root, true)
	if err != nil {
		t.Fatalf("targetRootState: %v", err)
	}
	if handle != nil {
		_ = handle.Close()
	}
	return id
}
