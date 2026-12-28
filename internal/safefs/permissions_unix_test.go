//go:build darwin || linux

package safefs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestPermissionDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root user bypasses directory permission checks")
	}
	t.Run("read-only root blocks staging", func(t *testing.T) {
		root, dir := newRoot(t)
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(dir, 0o755)
		if _, err := root.Stage(); !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("Stage on read-only root = %v, want permission error", err)
		}
	})
	t.Run("read-only target subdirectory blocks commit", func(t *testing.T) {
		root, dir := newRoot(t)
		ro := filepath.Join(dir, "ro")
		if err := os.Mkdir(ro, 0o755); err != nil {
			t.Fatal(err)
		}
		stage := newStage(t, root)
		writeStaged(t, stage, "ro/file.txt", "payload")
		if err := os.Chmod(ro, 0o555); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(ro, 0o755)
		files := []OutputMappingFile{mapFile(t, "ro/file.txt")}
		if _, err := root.Commit(stage, files); !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("Commit into read-only directory = %v, want permission error", err)
		}
		assertHostAbsent(t, filepath.Join(ro, "file.txt"))
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatalf("Cleanup after permission failure: %v", err)
		}
		assertTargets(t, dir, "ro")
	})
}
