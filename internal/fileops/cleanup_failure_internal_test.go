package fileops

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestMoveCleanupFailureKeepsSource proves the ordering required by the ticket:
// a successful publish followed by a staging-cleanup failure must return an
// error without deleting any source entry. The failure is deterministic: the
// test seam runs after Commit and before Cleanup and makes the target root
// non-writable, so removing the staging directory name fails while the source
// is still intact.
func TestMoveCleanupFailureKeepsSource(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission-based cleanup failure is not modeled on Windows; Wine allows removing from a 0555 directory")
	}
	if os.Geteuid() == 0 {
		t.Skip("root can remove directories from a non-writable parent; cleanup failure not reachable")
	}
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	srcDir := filepath.Join(base, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(srcDir, "f.txt")
	if err := os.WriteFile(src, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc := New(Config{})
	plan, err := svc.Plan(context.Background(), Request{Op: OpMove, Sources: []string{src}, TargetDir: target})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	confirm, err := plan.Confirm()
	if err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	hooked := false
	res, runErr := svc.Run(context.Background(), plan, confirm, RunOptions{afterPublish: func() {
		hooked = true
		if err := os.Chmod(target, 0o555); err != nil {
			t.Fatalf("chmod target: %v", err)
		}
	}})
	if err := os.Chmod(target, 0o755); err != nil {
		t.Fatalf("restore target mode: %v", err)
	}
	if !hooked {
		t.Fatal("afterPublish seam did not run")
	}
	if runErr == nil || !strings.Contains(runErr.Error(), "cleanup staging directory") {
		t.Fatalf("Run error = %v, want staging cleanup failure", runErr)
	}
	// The published target remains.
	gotTarget, err := os.ReadFile(filepath.Join(target, "f.txt"))
	if err != nil || string(gotTarget) != "payload" {
		t.Fatalf("published target = %q err=%v, want payload", gotTarget, err)
	}
	// The source was not removed by the failed cleanup.
	gotSrc, err := os.ReadFile(src)
	if err != nil || string(gotSrc) != "payload" {
		t.Fatalf("source after cleanup failure = %q err=%v, want payload", gotSrc, err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("items = %+v", res.Items)
	}
	item := res.Items[0]
	if item.Status != StatusPartial || item.Published.Files != 1 || item.Removed != (Removed{}) {
		t.Fatalf("item after cleanup failure = %+v, want partial with published file and no removed source", item)
	}
}
