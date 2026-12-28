//go:build darwin || linux

package safefs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func commitStagedSymlink(t *testing.T, root *Root, stage *Stage, raw, target string) (CommitResult, error) {
	t.Helper()
	if err := stage.Symlink(mustParsePath(t, raw), target); err != nil {
		t.Fatalf("Stage.Symlink(%q, %q): %v", raw, target, err)
	}
	return root.Commit(stage, []OutputMappingFile{{
		Path:       mustParsePath(t, raw),
		Kind:       OutputSymlink,
		LinkTarget: target,
	}})
}

func TestLinkTargetHiddenParentStepEscapeRejected(t *testing.T) {
	t.Run("link parent", func(t *testing.T) {
		root, dir := newRoot(t)
		outside := t.TempDir()
		if err := os.MkdirAll(filepath.Join(outside, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("OUTSIDE"), 0o644); err != nil {
			t.Fatal(err)
		}
		makeLinkOrSkip(t, filepath.Join(outside, "sub"), filepath.Join(dir, "a"), true)

		stage := newStage(t, root)
		res, err := commitStagedSymlink(t, root, stage, "escape-link", "a/../secret.txt")
		if !errors.Is(err, ErrPathChanged) {
			t.Fatalf("Commit link through hidden symlink parent = %v, want ErrPathChanged", err)
		}
		if res.Links != 0 {
			t.Fatalf("Commit result = %+v, want no published link", res)
		}
		assertHostAbsent(t, filepath.Join(dir, "escape-link"))
		if got := readHost(t, filepath.Join(outside, "secret.txt")); got != "OUTSIDE" {
			t.Fatalf("outside file changed to %q", got)
		}
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatalf("Cleanup: %v", err)
		}
		assertTargets(t, dir, "a")
	})

	t.Run("nested link parent with dot", func(t *testing.T) {
		root, dir := newRoot(t)
		outside := t.TempDir()
		if err := os.MkdirAll(filepath.Join(outside, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("OUTSIDE"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "d"), 0o755); err != nil {
			t.Fatal(err)
		}
		makeLinkOrSkip(t, filepath.Join(outside, "sub"), filepath.Join(dir, "d", "a"), true)

		stage := newStage(t, root)
		res, err := commitStagedSymlink(t, root, stage, "d/escape-link", "a/./../secret.txt")
		if !errors.Is(err, ErrPathChanged) {
			t.Fatalf("Commit nested link = %v, want ErrPathChanged", err)
		}
		if res.Links != 0 {
			t.Fatalf("Commit result = %+v, want no published link", res)
		}
		assertHostAbsent(t, filepath.Join(dir, "d", "escape-link"))
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatalf("Cleanup: %v", err)
		}
		assertTargets(t, dir, "d")
	})
}

func TestLinkTargetParentStepsThroughRealDirsAllowed(t *testing.T) {
	t.Run("parent step to sibling data", func(t *testing.T) {
		root, dir := newRoot(t)
		for _, d := range []string{"sub", "data"} {
			if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "data", "file.txt"), []byte("DATA"), 0o644); err != nil {
			t.Fatal(err)
		}
		stage := newStage(t, root)
		res, err := commitStagedSymlink(t, root, stage, "sub/link", "../data/file.txt")
		if err != nil {
			t.Fatalf("Commit ../ through real dirs: %v", err)
		}
		if res.Links != 1 {
			t.Fatalf("Commit result = %+v, want 1 link", res)
		}
		link := filepath.Join(dir, "sub", "link")
		if got, err := os.Readlink(link); err != nil || got != "../data/file.txt" {
			t.Fatalf("Readlink = %q, %v; want stored target unchanged", got, err)
		}
		if got := readHost(t, link); got != "DATA" {
			t.Fatalf("link resolves to %q, want DATA", got)
		}
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("inner parent step through real dir", func(t *testing.T) {
		root, dir := newRoot(t)
		if err := os.Mkdir(filepath.Join(dir, "a"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "data"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "data", "file.txt"), []byte("DATA"), 0o644); err != nil {
			t.Fatal(err)
		}
		stage := newStage(t, root)
		res, err := commitStagedSymlink(t, root, stage, "link", "a/../data/file.txt")
		if err != nil {
			t.Fatalf("Commit inner parent step = %v", err)
		}
		if res.Links != 1 {
			t.Fatalf("Commit result = %+v, want 1 link", res)
		}
		if got := readHost(t, filepath.Join(dir, "link")); got != "DATA" {
			t.Fatalf("link resolves to %q, want DATA", got)
		}
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("real dir hides outside secret with same name", func(t *testing.T) {
		root, dir := newRoot(t)
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("OUTSIDE"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "a"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("INSIDE"), 0o644); err != nil {
			t.Fatal(err)
		}
		stage := newStage(t, root)
		res, err := commitStagedSymlink(t, root, stage, "inside-link", "a/../secret.txt")
		if err != nil {
			t.Fatalf("Commit parent step through real dir = %v", err)
		}
		if res.Links != 1 {
			t.Fatalf("Commit result = %+v, want 1 link", res)
		}
		if got := readHost(t, filepath.Join(dir, "inside-link")); got != "INSIDE" {
			t.Fatalf("inside-link resolves to %q, want INSIDE", got)
		}
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("dangling downward target without parent steps", func(t *testing.T) {
		root, dir := newRoot(t)
		stage := newStage(t, root)
		res, err := commitStagedSymlink(t, root, stage, "dangling", "missing/child.txt")
		if err != nil {
			t.Fatalf("Commit dangling target = %v", err)
		}
		if res.Links != 1 {
			t.Fatalf("Commit result = %+v, want 1 link", res)
		}
		if got, err := os.Readlink(filepath.Join(dir, "dangling")); err != nil || got != "missing/child.txt" {
			t.Fatalf("Readlink = %q, %v; want stored target unchanged", got, err)
		}
		if _, err := os.Lstat(filepath.Join(dir, "dangling")); err != nil {
			t.Fatalf("dangling link missing: %v", err)
		}
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("missing link parent created by commit keeps parent step inside", func(t *testing.T) {
		root, dir := newRoot(t)
		if err := os.Mkdir(filepath.Join(dir, "data"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "data", "file.txt"), []byte("DATA"), 0o644); err != nil {
			t.Fatal(err)
		}
		stage := newStage(t, root)
		res, err := commitStagedSymlink(t, root, stage, "newdir/link", "../data/file.txt")
		if err != nil {
			t.Fatalf("Commit link under created parent = %v", err)
		}
		if res.Links != 1 || res.Dirs != 1 {
			t.Fatalf("Commit result = %+v, want 1 link and 1 created dir", res)
		}
		if got := readHost(t, filepath.Join(dir, "newdir", "link")); got != "DATA" {
			t.Fatalf("link resolves to %q, want DATA", got)
		}
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatal(err)
		}
	})
}

func TestLinkTargetMissingPrefixBeforeParentStepRejected(t *testing.T) {
	t.Run("missing first component", func(t *testing.T) {
		root, dir := newRoot(t)
		if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("INSIDE"), 0o644); err != nil {
			t.Fatal(err)
		}
		stage := newStage(t, root)
		res, err := commitStagedSymlink(t, root, stage, "escape-link", "missing/../secret.txt")
		if !errors.Is(err, ErrPathChanged) {
			t.Fatalf("Commit missing prefix before parent step = %v, want ErrPathChanged", err)
		}
		if res.Links != 0 {
			t.Fatalf("Commit result = %+v, want no published link", res)
		}
		assertHostAbsent(t, filepath.Join(dir, "escape-link"))
		if got := readHost(t, filepath.Join(dir, "secret.txt")); got != "INSIDE" {
			t.Fatalf("in-root secret changed to %q", got)
		}
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatal(err)
		}
		assertTargets(t, dir, "secret.txt")
	})

	t.Run("missing nested component", func(t *testing.T) {
		root, dir := newRoot(t)
		if err := os.Mkdir(filepath.Join(dir, "real"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("INSIDE"), 0o644); err != nil {
			t.Fatal(err)
		}
		stage := newStage(t, root)
		res, err := commitStagedSymlink(t, root, stage, "escape-link", "real/missing/../secret.txt")
		if !errors.Is(err, ErrPathChanged) {
			t.Fatalf("Commit nested missing prefix = %v, want ErrPathChanged", err)
		}
		if res.Links != 0 {
			t.Fatalf("Commit result = %+v, want no published link", res)
		}
		assertHostAbsent(t, filepath.Join(dir, "escape-link"))
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatal(err)
		}
		assertTargets(t, dir, "real", "secret.txt")
	})
}

func TestPlannedLinkChainCannotBypassTargetGuard(t *testing.T) {
	newParentRoot := func(t *testing.T) (*Root, string) {
		t.Helper()
		parent := t.TempDir()
		rootDir := filepath.Join(parent, "root")
		if err := os.Mkdir(rootDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(parent, "secret.txt"), []byte("OUTSIDE"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rootDir, "secret.txt"), []byte("INSIDE"), 0o644); err != nil {
			t.Fatal(err)
		}
		root, err := OpenRoot(rootDir, RootOptions{})
		if err != nil {
			t.Fatalf("OpenRoot: %v", err)
		}
		t.Cleanup(func() { _ = root.Close() })
		return root, rootDir
	}
	stageLinks := func(t *testing.T, stage *Stage) {
		t.Helper()
		if err := stage.Symlink(mustParsePath(t, "escape-link"), "planned/../secret.txt"); err != nil {
			t.Fatalf("Stage.Symlink escape-link: %v", err)
		}
		if err := stage.Symlink(mustParsePath(t, "planned"), "."); err != nil {
			t.Fatalf("Stage.Symlink planned: %v", err)
		}
	}
	escape := OutputMappingFile{Path: mustParsePath(t, "escape-link"), Kind: OutputSymlink, LinkTarget: "planned/../secret.txt"}
	planned := OutputMappingFile{Path: mustParsePath(t, "planned"), Kind: OutputSymlink, LinkTarget: "."}

	t.Run("escape link before planned link", func(t *testing.T) {
		root, dir := newParentRoot(t)
		stage := newStage(t, root)
		stageLinks(t, stage)
		res, err := root.Commit(stage, []OutputMappingFile{escape, planned})
		if !errors.Is(err, ErrPathChanged) {
			t.Fatalf("Commit = %v, want ErrPathChanged", err)
		}
		if res.Links != 0 {
			t.Fatalf("Commit result = %+v, want no published links", res)
		}
		assertHostAbsent(t, filepath.Join(dir, "escape-link"))
		assertHostAbsent(t, filepath.Join(dir, "planned"))
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatalf("Cleanup: %v", err)
		}
		assertTargets(t, dir, "secret.txt")
	})

	t.Run("planned link before escape link", func(t *testing.T) {
		root, dir := newParentRoot(t)
		stage := newStage(t, root)
		stageLinks(t, stage)
		res, err := root.Commit(stage, []OutputMappingFile{planned, escape})
		if !errors.Is(err, ErrPathChanged) {
			t.Fatalf("Commit = %v, want ErrPathChanged", err)
		}
		if res.Links != 1 {
			t.Fatalf("Commit result = %+v, want only the earlier planned link", res)
		}
		assertHostAbsent(t, filepath.Join(dir, "escape-link"))
		if got := readHost(t, filepath.Join(dir, "planned")+"/../secret.txt"); got != "OUTSIDE" {
			t.Fatalf("chain sanity: got %q, want OUTSIDE; planned->root plus .. must be the escape the guard blocks", got)
		}
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatalf("Cleanup: %v", err)
		}
		assertTargets(t, dir, "planned", "secret.txt")
	})
}
