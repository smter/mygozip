package taskservice

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"mygozip/internal/archive"
	"mygozip/internal/fileops"
	"mygozip/internal/task"
)

func lockKey(t *testing.T, path string) task.TargetKey {
	t.Helper()
	key, err := task.NewTargetKey(path)
	if err != nil {
		t.Fatalf("NewTargetKey(%q): %v", path, err)
	}
	return key
}

func TestLockPathsOverlapUsesPathBoundariesAndConservativeFolding(t *testing.T) {
	base := filepath.Clean(t.TempDir())
	root := filepath.VolumeName(base) + string(filepath.Separator)
	lower := strings.ToLower(base)
	overlaps := []struct {
		name string
		a, b string
		want bool
	}{
		{"same", filepath.Join(base, "a"), filepath.Join(base, "a"), true},
		{"descendant", filepath.Join(base, "a"), filepath.Join(base, "a", "b"), true},
		{"ancestor", filepath.Join(base, "a", "b"), filepath.Join(base, "a"), true},
		{"prefix is not a component", filepath.Join(base, "a"), filepath.Join(base, "ab"), false},
		{"prefix with hyphen", filepath.Join(base, "a"), filepath.Join(base, "a-b"), false},
		{"sibling", filepath.Join(base, "a", "x"), filepath.Join(base, "a", "y"), false},
		{"sibling dirs", filepath.Join(base, "a1"), filepath.Join(base, "a2"), false},
		{"root contains all", root, filepath.Join(base, "a"), true},
		{"case folded same", filepath.Join(base, "A", "B"), filepath.Join(lower, "a", "b"), true},
		{"case folded ancestor", filepath.Join(base, "A"), filepath.Join(lower, "a", "b"), true},
		{"NFC same", filepath.Join(base, "caf\u00e9"), filepath.Join(base, "cafe\u0301"), true},
		{"NFC case folded", filepath.Join(base, "CAF\u00c9"), filepath.Join(lower, "cafe\u0301"), true},
	}
	for _, tc := range overlaps {
		if got := lockPathsOverlap(lockKey(t, tc.a), lockKey(t, tc.b)); got != tc.want {
			t.Fatalf("%s: overlap(%q,%q) = %v, want %v", tc.name, tc.a, tc.b, got, tc.want)
		}
	}
}

func TestFileAndArchiveLocksCoverPathsAndAncestors(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "dst")
	srcDir := filepath.Join(base, "src")
	mustMkdir(t, target)
	mustWrite(t, filepath.Join(srcDir, "f.txt"), "payload")
	files := fileops.New(fileops.Config{Trash: fileops.TrashFunc(func(string) error { return nil })})
	plan := func(req fileops.Request) *fileops.Plan {
		t.Helper()
		p, err := files.Plan(context.Background(), req)
		if err != nil {
			t.Fatalf("Plan(%+v): %v", req, err)
		}
		return p
	}
	overlaps := func(locks []task.TargetKey, other string) bool {
		return locksSetsOverlap(locks, []task.TargetKey{lockKey(t, other)})
	}

	copyPlan := plan(fileops.Request{Op: fileops.OpCopy, Sources: []string{filepath.Join(srcDir, "f.txt")}, TargetDir: target})
	copyLocks, err := fileLocks(copyPlan)
	if err != nil {
		t.Fatalf("fileLocks(copy): %v", err)
	}
	for _, path := range []string{target, filepath.Join(target, "f.txt"), filepath.Join(srcDir, "f.txt"), srcDir} {
		if !overlaps(copyLocks, path) {
			t.Fatalf("copy locks %v do not overlap %q", copyLocks, path)
		}
	}
	for _, path := range []string{target + "2", filepath.Join(base, "dst-other"), filepath.Join(srcDir, "f.txt2"), filepath.Join(base, "src2")} {
		if overlaps(copyLocks, path) {
			t.Fatalf("copy locks %v unexpectedly overlap disjoint %q", copyLocks, path)
		}
	}

	renameSrc := filepath.Join(base, "ren", "old.txt")
	mustWrite(t, renameSrc, "REN")
	renamePlan := plan(fileops.Request{Op: fileops.OpRename, Sources: []string{renameSrc}, Name: "new.txt"})
	renameLocks, err := fileLocks(renamePlan)
	if err != nil {
		t.Fatalf("fileLocks(rename): %v", err)
	}
	for _, path := range []string{filepath.Join(base, "ren"), renameSrc, filepath.Join(base, "ren", "new.txt")} {
		if !overlaps(renameLocks, path) {
			t.Fatalf("rename locks %v do not overlap %q", renameLocks, path)
		}
	}
	if overlaps(renameLocks, filepath.Join(base, "ren2")) {
		t.Fatalf("rename locks %v unexpectedly overlap sibling dir", renameLocks)
	}

	trashSrc := filepath.Join(base, "trash", "a.txt")
	mustWrite(t, trashSrc, "A")
	trashPlan := plan(fileops.Request{Op: fileops.OpTrash, Sources: []string{trashSrc}})
	trashLocks, err := fileLocks(trashPlan)
	if err != nil {
		t.Fatalf("fileLocks(trash): %v", err)
	}
	for _, path := range []string{filepath.Join(base, "trash"), trashSrc} {
		if !overlaps(trashLocks, path) {
			t.Fatalf("trash locks %v do not overlap %q", trashLocks, path)
		}
	}
	if overlaps(trashLocks, filepath.Join(base, "trash2")) {
		t.Fatalf("trash locks %v unexpectedly overlap sibling dir", trashLocks)
	}

	createPlan := plan(fileops.Request{Op: fileops.OpCreateDir, TargetDir: target, Name: "newdir"})
	createLocks, err := fileLocks(createPlan)
	if err != nil {
		t.Fatalf("fileLocks(create): %v", err)
	}
	for _, path := range []string{target, filepath.Join(target, "newdir")} {
		if !overlaps(createLocks, path) {
			t.Fatalf("create locks %v do not overlap %q", createLocks, path)
		}
	}

	// Archive plans lock their target root (or source archive directory); a
	// file task nested under that root must conflict with the archive task.
	archivePlan := archive.OperationPlan{Target: archive.Target{Root: target}}
	archiveLocksOut, err := archiveLocks(archivePlan)
	if err != nil {
		t.Fatalf("archiveLocks: %v", err)
	}
	if !locksConflict(copyLocks, [][]task.TargetKey{archiveLocksOut}) {
		t.Fatalf("file locks %v do not conflict with archive root %v", copyLocks, archiveLocksOut)
	}
	if locksConflict([]task.TargetKey{lockKey(t, filepath.Join(base, "disjoint"))}, [][]task.TargetKey{archiveLocksOut}) {
		t.Fatalf("disjoint file lock conflicts with archive root %v", archiveLocksOut)
	}
	if _, err := archiveLocks(archive.OperationPlan{}); err == nil {
		t.Fatal("archiveLocks accepted a plan with no target root or source archive")
	}
}
