package enginehost

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/safefs"
)

func snapCleanHasWarning(res archive.RunResult, code string) bool {
	for _, w := range res.Warnings {
		if w.Code == code {
			return true
		}
	}
	return false
}

func snapCleanHooks(t *testing.T) {
	t.Helper()
	oldRemove := removeSnapshotDirHook
	oldClose := snapshotCloseHook
	t.Cleanup(func() {
		removeSnapshotDirHook = oldRemove
		snapshotCloseHook = oldClose
	})
	removeSnapshotDirHook = nil
	snapshotCloseHook = nil
}

func snapCleanStage(t *testing.T, size int) (*safefs.Stage, safefs.RelativePath) {
	t.Helper()
	_, _, stage := newWriteStageOnly(t)
	rel := writeRel(t, "archive.bin")
	if _, err := stage.Write(context.Background(), rel, bytes.NewReader(bytes.Repeat([]byte("x"), size))); err != nil {
		t.Fatal(err)
	}
	return stage, rel
}

func snapCleanVerifyDirs(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "mygozip-verify-") {
			out = append(out, e.Name())
		}
	}
	return out
}

func snapCleanCancelPlan() archive.OperationPlan {
	return archive.OperationPlan{Operation: archive.OperationExtract}
}

func TestSnapshotCleanupCancelFailurePreservesContextAndFlags(t *testing.T) {
	t.Run("cancel with cleanup failure returns canceled identity, helper true and cancel warning", func(t *testing.T) {
		snapCleanHooks(t)
		stage, rel := snapCleanStage(t, 4096)
		tmpRoot := t.TempDir()
		t.Setenv("TMPDIR", tmpRoot)
		removeSnapshotDirHook = func(string) error { return errors.New("injected snapshot remove failure") }
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, _, _, err := snapshotStagedArchive(ctx, stage, rel, 1<<20)
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("snapshot cancel error = %v, want context.Canceled identity", err)
		}
		if !CleanupIncomplete(archive.RunResult{}, err) {
			t.Fatalf("cancel + cleanup failure was not marked CleanupIncomplete: %v", err)
		}
		if !strings.Contains(err.Error(), "snapshot cleanup failed") {
			t.Fatalf("cancel + cleanup failure message lacks cleanup suffix: %v", err)
		}
		if dirs := snapCleanVerifyDirs(t, tmpRoot); len(dirs) == 0 {
			t.Fatalf("expected the private residual dir to remain under test TMPDIR")
		}
		res, werr := writeInterrupted(context.Background(), snapCleanCancelPlan(), err)
		if werr != nil || res.Status != archive.RunCancelled {
			t.Fatalf("writeInterrupted cancel + cleanup = %+v, %v", res, werr)
		}
		if !snapCleanHasWarning(res, warnCleanupFailed) || !CleanupIncomplete(res, werr) {
			t.Fatalf("cancel result lacks helper-driven cleanupFailed warning: %+v", res)
		}
	})

	t.Run("deadline with cleanup failure preserves deadline identity and timeout flag", func(t *testing.T) {
		snapCleanHooks(t)
		stage, rel := snapCleanStage(t, 4096)
		tmpRoot := t.TempDir()
		t.Setenv("TMPDIR", tmpRoot)
		removeSnapshotDirHook = func(string) error { return errors.New("injected snapshot remove failure") }
		deadline := time.Now().Add(-time.Second)
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		defer cancel()
		_, _, _, err := snapshotStagedArchive(ctx, stage, rel, 1<<20)
		if err == nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("snapshot deadline error = %v, want context.DeadlineExceeded identity", err)
		}
		if !CleanupIncomplete(archive.RunResult{}, err) {
			t.Fatalf("deadline + cleanup failure was not marked CleanupIncomplete: %v", err)
		}
		if dirs := snapCleanVerifyDirs(t, tmpRoot); len(dirs) == 0 {
			t.Fatalf("expected the private residual dir to remain under test TMPDIR")
		}
		res, werr := writeInterrupted(context.Background(), snapCleanCancelPlan(), err)
		ee, ok := werr.(*Error)
		if !ok || ee.Code != CodeTimeout || !ee.CleanupIncomplete || res.Status != "" || !CleanupIncomplete(res, werr) {
			t.Fatalf("deadline + cleanup writeInterrupted = %+v, %#v", res, werr)
		}
	})

	t.Run("cancel normal cleanup does not over-report", func(t *testing.T) {
		snapCleanHooks(t)
		stage, rel := snapCleanStage(t, 4096)
		tmpRoot := t.TempDir()
		t.Setenv("TMPDIR", tmpRoot)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, _, _, err := snapshotStagedArchive(ctx, stage, rel, 1<<20)
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("snapshot cancel error = %v, want context.Canceled", err)
		}
		if CleanupIncomplete(archive.RunResult{}, err) {
			t.Fatalf("cancel with successful cleanup was marked CleanupIncomplete: %v", err)
		}
		if dirs := snapCleanVerifyDirs(t, tmpRoot); len(dirs) != 0 {
			t.Fatalf("cancel with successful cleanup left temp dirs: %v", dirs)
		}
		res, werr := writeInterrupted(context.Background(), snapCleanCancelPlan(), err)
		if werr != nil || res.Status != archive.RunCancelled || snapCleanHasWarning(res, warnCleanupFailed) || CleanupIncomplete(res, werr) {
			t.Fatalf("normal cancel over-reported cleanup failure: %+v, %v", res, werr)
		}
	})
}

func TestSnapshotCleanupCloseFailureIsStructured(t *testing.T) {
	t.Run("cancel with Close failure keeps canceled identity and marks cleanup incomplete", func(t *testing.T) {
		snapCleanHooks(t)
		stage, rel := snapCleanStage(t, 4096)
		tmpRoot := t.TempDir()
		t.Setenv("TMPDIR", tmpRoot)
		snapshotCloseHook = func(f *os.File) error {
			if cerr := f.Close(); cerr != nil {
				return cerr
			}
			return errors.New("injected snapshot close failure")
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, _, _, err := snapshotStagedArchive(ctx, stage, rel, 1<<20)
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel + Close failure error = %v, want context.Canceled identity", err)
		}
		if !CleanupIncomplete(archive.RunResult{}, err) {
			t.Fatalf("cancel + Close failure was not marked CleanupIncomplete: %v", err)
		}
		if !strings.Contains(err.Error(), "snapshot close failed") {
			t.Fatalf("cancel + Close failure message lacks close suffix: %v", err)
		}
		if dirs := snapCleanVerifyDirs(t, tmpRoot); len(dirs) != 0 {
			t.Fatalf("cancel + Close failure with successful removal left temp dirs: %v", dirs)
		}
		res, werr := writeInterrupted(context.Background(), snapCleanCancelPlan(), err)
		if werr != nil || res.Status != archive.RunCancelled || !snapCleanHasWarning(res, warnCleanupFailed) || !CleanupIncomplete(res, werr) {
			t.Fatalf("cancel + Close failure result = %+v, %v", res, werr)
		}
	})

	t.Run("deadline with Close failure keeps deadline identity and timeout flag", func(t *testing.T) {
		snapCleanHooks(t)
		stage, rel := snapCleanStage(t, 4096)
		tmpRoot := t.TempDir()
		t.Setenv("TMPDIR", tmpRoot)
		snapshotCloseHook = func(f *os.File) error {
			if cerr := f.Close(); cerr != nil {
				return cerr
			}
			return errors.New("injected snapshot close failure")
		}
		deadline := time.Now().Add(-time.Second)
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		defer cancel()
		_, _, _, err := snapshotStagedArchive(ctx, stage, rel, 1<<20)
		if err == nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("deadline + Close failure error = %v, want context.DeadlineExceeded", err)
		}
		if !CleanupIncomplete(archive.RunResult{}, err) {
			t.Fatalf("deadline + Close failure not marked CleanupIncomplete: %v", err)
		}
		res, werr := writeInterrupted(context.Background(), snapCleanCancelPlan(), err)
		ee, ok := werr.(*Error)
		if !ok || ee.Code != CodeTimeout || !ee.CleanupIncomplete || res.Status != "" || !CleanupIncomplete(res, werr) {
			t.Fatalf("deadline + Close failure writeInterrupted = %+v, %#v", res, werr)
		}
	})

	t.Run("cancel with Close and cleanup failure marks both suffixes and keeps identity", func(t *testing.T) {
		snapCleanHooks(t)
		stage, rel := snapCleanStage(t, 4096)
		tmpRoot := t.TempDir()
		t.Setenv("TMPDIR", tmpRoot)
		snapshotCloseHook = func(f *os.File) error {
			if cerr := f.Close(); cerr != nil {
				return cerr
			}
			return errors.New("injected snapshot close failure")
		}
		removeSnapshotDirHook = func(string) error { return errors.New("injected snapshot remove failure") }
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, _, _, err := snapshotStagedArchive(ctx, stage, rel, 1<<20)
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel + Close + cleanup error = %v, want context.Canceled", err)
		}
		if !CleanupIncomplete(archive.RunResult{}, err) {
			t.Fatalf("cancel + Close + cleanup failure not marked: %v", err)
		}
		if !strings.Contains(err.Error(), "snapshot cleanup failed") || !strings.Contains(err.Error(), "snapshot close failed") {
			t.Fatalf("combined failure message = %v", err)
		}
		if dirs := snapCleanVerifyDirs(t, tmpRoot); len(dirs) == 0 {
			t.Fatalf("expected residual dir after failed removal")
		}
	})

	t.Run("normal Close failure is IO with cleanup flag and no residual on successful removal", func(t *testing.T) {
		snapCleanHooks(t)
		stage, rel := snapCleanStage(t, 4096)
		tmpRoot := t.TempDir()
		t.Setenv("TMPDIR", tmpRoot)
		snapshotCloseHook = func(f *os.File) error {
			if cerr := f.Close(); cerr != nil {
				return cerr
			}
			return errors.New("injected snapshot close failure")
		}
		_, _, _, err := snapshotStagedArchive(context.Background(), stage, rel, 1<<20)
		if err == nil {
			t.Fatalf("Close failure was accepted")
		}
		if code, ok := ErrorCodeOf(err); !ok || code != CodeIO {
			t.Fatalf("Close failure error = %v (code=%q ok=%v), want IO", err, code, ok)
		}
		if !CleanupIncomplete(archive.RunResult{}, err) {
			t.Fatalf("Close failure was reported as cleanup proven: %v", err)
		}
		if !strings.Contains(err.Error(), "close") {
			t.Fatalf("Close failure message = %v", err)
		}
		if dirs := snapCleanVerifyDirs(t, tmpRoot); len(dirs) != 0 {
			t.Fatalf("Close failure with successful removal left temp dirs: %v", dirs)
		}
	})

	t.Run("normal Close and cleanup failure keeps IO code and both flags", func(t *testing.T) {
		snapCleanHooks(t)
		stage, rel := snapCleanStage(t, 4096)
		tmpRoot := t.TempDir()
		t.Setenv("TMPDIR", tmpRoot)
		snapshotCloseHook = func(f *os.File) error {
			if cerr := f.Close(); cerr != nil {
				return cerr
			}
			return errors.New("injected snapshot close failure")
		}
		removeSnapshotDirHook = func(string) error { return errors.New("injected snapshot remove failure") }
		_, _, _, err := snapshotStagedArchive(context.Background(), stage, rel, 1<<20)
		if err == nil {
			t.Fatalf("Close + cleanup failure was accepted")
		}
		if code, ok := ErrorCodeOf(err); !ok || code != CodeIO {
			t.Fatalf("Close + cleanup failure error = %v (code=%q ok=%v), want IO", err, code, ok)
		}
		if !CleanupIncomplete(archive.RunResult{}, err) {
			t.Fatalf("Close + cleanup failure was reported as cleanup proven: %v", err)
		}
		if !strings.Contains(err.Error(), "snapshot cleanup failed") {
			t.Fatalf("Close + cleanup failure message lacks cleanup suffix: %v", err)
		}
		if dirs := snapCleanVerifyDirs(t, tmpRoot); len(dirs) == 0 {
			t.Fatalf("expected residual dir after failed removal")
		}
	})

	t.Run("normal success and cleanup remain helper false", func(t *testing.T) {
		snapCleanHooks(t)
		stage, rel := snapCleanStage(t, 4096)
		tmpRoot := t.TempDir()
		t.Setenv("TMPDIR", tmpRoot)
		path, cleanup, digest, err := snapshotStagedArchive(context.Background(), stage, rel, 1<<20)
		if err != nil {
			t.Fatalf("normal snapshot: %v", err)
		}
		if path == "" || digest.Size != 4096 || CleanupIncomplete(archive.RunResult{}, err) {
			t.Fatalf("normal snapshot path/digest/helper = %q/%+v/%v", path, digest, CleanupIncomplete(archive.RunResult{}, err))
		}
		if dirs := snapCleanVerifyDirs(t, tmpRoot); len(dirs) != 1 {
			t.Fatalf("expected one snapshot dir before cleanup, got %v", dirs)
		}
		if cerr := cleanup(); cerr != nil {
			t.Fatalf("normal cleanup: %v", cerr)
		}
		if dirs := snapCleanVerifyDirs(t, tmpRoot); len(dirs) != 0 {
			t.Fatalf("normal cleanup left temp dirs: %v", dirs)
		}
		if CleanupIncomplete(archive.RunResult{}, nil) {
			t.Fatalf("nil error reported cleanup incomplete")
		}
	})
}
