//go:build darwin || linux || windows

package safefs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenRootVariants(t *testing.T) {
	parent := t.TempDir()
	missing := filepath.Join(parent, "missing")
	if _, err := OpenRoot(missing, RootOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("OpenRoot missing = %v, want ErrNotFound", err)
	}
	root, err := OpenRoot(missing, RootOptions{Create: true})
	if err != nil {
		t.Fatalf("OpenRoot create: %v", err)
	}
	if err := root.Close(); err != nil {
		t.Fatalf("close created root: %v", err)
	}
	info, err := os.Stat(missing)
	if err != nil || !info.IsDir() {
		t.Fatalf("created root stat = %v, %v", info, err)
	}
	if _, err := OpenRoot("", RootOptions{}); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("OpenRoot empty = %v, want ErrInvalidPath", err)
	}
	regular := filepath.Join(parent, "regular.txt")
	if err := os.WriteFile(regular, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRoot(regular, RootOptions{}); !errors.Is(err, ErrPathChanged) {
		t.Fatalf("OpenRoot regular file = %v, want ErrPathChanged", err)
	}
	target := t.TempDir()
	link := filepath.Join(parent, "rootlink")
	if err := platformSymlink(target, link, true); err == nil {
		if _, err := OpenRoot(link, RootOptions{}); !errors.Is(err, ErrPathChanged) {
			t.Fatalf("OpenRoot symlink root = %v, want ErrPathChanged", err)
		}
		if _, err := OpenRoot(link, RootOptions{Create: true}); !errors.Is(err, ErrPathChanged) {
			t.Fatalf("OpenRoot create on symlink root = %v, want ErrPathChanged", err)
		}
	} else {
		t.Logf("host cannot create directory link; symlink-root case not exercised: %v", err)
	}
}

func TestDirectoryTargetSemantics(t *testing.T) {
	t.Run("real existing directory is accepted", func(t *testing.T) {
		root, dir := newRoot(t)
		if err := os.Mkdir(filepath.Join(dir, "existing"), 0o755); err != nil {
			t.Fatal(err)
		}
		stage := newStage(t, root)
		if err := stage.Mkdir(mustParsePath(t, "existing")); err != nil {
			t.Fatal(err)
		}
		res, err := root.Commit(stage, []OutputMappingFile{mapDir(t, "existing")})
		if err != nil {
			t.Fatalf("Commit existing dir: %v", err)
		}
		if res.Dirs != 0 || res.Files != 0 || res.Links != 0 {
			t.Fatalf("result = %+v, want no created dirs", res)
		}
		if info, err := os.Stat(filepath.Join(dir, "existing")); err != nil || !info.IsDir() {
			t.Fatalf("existing dir = %v, %v", info, err)
		}
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("missing directory is created", func(t *testing.T) {
		root, dir := newRoot(t)
		stage := newStage(t, root)
		if err := stage.Mkdir(mustParsePath(t, "newdir")); err != nil {
			t.Fatal(err)
		}
		res, err := root.Commit(stage, []OutputMappingFile{mapDir(t, "newdir")})
		if err != nil {
			t.Fatalf("Commit new dir: %v", err)
		}
		if res.Dirs != 1 {
			t.Fatalf("result = %+v, want 1 created dir", res)
		}
		if info, err := os.Stat(filepath.Join(dir, "newdir")); err != nil || !info.IsDir() {
			t.Fatalf("new dir = %v, %v", info, err)
		}
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("existing file blocks directory mapping", func(t *testing.T) {
		root, dir := newRoot(t)
		if err := os.WriteFile(filepath.Join(dir, "blocked"), []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
		stage := newStage(t, root)
		if err := stage.Mkdir(mustParsePath(t, "blocked")); err != nil {
			t.Fatal(err)
		}
		_, err := root.Commit(stage, []OutputMappingFile{mapDir(t, "blocked")})
		if !errors.Is(err, ErrPathChanged) {
			t.Fatalf("Commit dir over file = %v, want ErrPathChanged", err)
		}
		if got := readHost(t, filepath.Join(dir, "blocked")); got != "keep" {
			t.Fatalf("blocked file = %q", got)
		}
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatal(err)
		}
	})
}

func TestStageExactCaseMismatchRejected(t *testing.T) {
	root, dir := newRoot(t)
	stage := newStage(t, root)
	writeStaged(t, stage, "A/file.txt", "x")
	_, err := root.Commit(stage, []OutputMappingFile{mapFile(t, "a/file.txt")})
	if !errors.Is(err, ErrStageMismatch) && !errors.Is(err, ErrNotStaged) {
		t.Fatalf("Commit case-mismatched stage = %v, want ErrStageMismatch or ErrNotStaged", err)
	}
	assertTargets(t, dir)
	if _, err := root.Cleanup(stage); err != nil {
		t.Fatal(err)
	}
}

func TestSymlinkTargetThroughExistingLinkRejected(t *testing.T) {
	if symlinkUnsupported() {
		t.Skip("symlink creation unsupported on Windows")
	}
	root, dir := newRoot(t)
	outside := t.TempDir()
	makeLinkOrSkip(t, outside, filepath.Join(dir, "preexist"), true)
	stage := newStage(t, root)
	if err := stage.Symlink(mustParsePath(t, "l"), "preexist/pwn"); err != nil {
		t.Fatalf("stage Symlink: %v", err)
	}
	files := []OutputMappingFile{{Path: mustParsePath(t, "l"), Kind: OutputSymlink, LinkTarget: "preexist/pwn"}}
	if _, err := root.Commit(stage, files); !errors.Is(err, ErrPathChanged) {
		t.Fatalf("Commit link through existing link = %v, want ErrPathChanged", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "l")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("link l was created: %v", err)
	}
	assertHostAbsent(t, filepath.Join(outside, "pwn"))
	if _, err := root.Cleanup(stage); err != nil {
		t.Fatal(err)
	}

	root2, dir2 := newRoot(t)
	if err := os.WriteFile(filepath.Join(outside, "victim"), []byte("victim"), 0o644); err != nil {
		t.Fatal(err)
	}
	makeLinkOrSkip(t, filepath.Join(outside, "victim"), filepath.Join(dir2, "flink"), false)
	stage2 := newStage(t, root2)
	if err := stage2.Symlink(mustParsePath(t, "l"), "flink"); err != nil {
		t.Fatal(err)
	}
	files2 := []OutputMappingFile{{Path: mustParsePath(t, "l"), Kind: OutputSymlink, LinkTarget: "flink"}}
	if _, err := root2.Commit(stage2, files2); !errors.Is(err, ErrPathChanged) {
		t.Fatalf("Commit link to existing link = %v, want ErrPathChanged", err)
	}
	if _, err := os.Lstat(filepath.Join(dir2, "l")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("link l was created: %v", err)
	}
	if _, err := root2.Cleanup(stage2); err != nil {
		t.Fatal(err)
	}
}
