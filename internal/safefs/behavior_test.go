//go:build darwin || linux || windows

package safefs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func newRoot(t *testing.T) (*Root, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := OpenRoot(dir, RootOptions{})
	if err != nil {
		t.Fatalf("OpenRoot(%q): %v", dir, err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root, dir
}

func newStage(t *testing.T, root *Root) *Stage {
	t.Helper()
	stage, err := root.Stage()
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	t.Cleanup(func() { _ = stage.Close() })
	return stage
}

func stageFilePath(rootDir string, stage *Stage, raw string) string {
	return filepath.Join(rootDir, stage.name, filepath.FromSlash(raw))
}

func writeStaged(t *testing.T, stage *Stage, raw, content string) RelativePath {
	t.Helper()
	p := mustParsePath(t, raw)
	n, err := stage.Write(context.Background(), p, strings.NewReader(content))
	if err != nil {
		t.Fatalf("Stage.Write(%q): %v", raw, err)
	}
	if n != int64(len(content)) {
		t.Fatalf("Stage.Write(%q) wrote %d bytes, want %d", raw, n, len(content))
	}
	return p
}

func mapFile(t *testing.T, raw string) OutputMappingFile {
	t.Helper()
	return OutputMappingFile{Path: mustParsePath(t, raw), Kind: OutputFile}
}

func mapDir(t *testing.T, raw string) OutputMappingFile {
	t.Helper()
	return OutputMappingFile{Path: mustParsePath(t, raw), Kind: OutputDir}
}

func readHost(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", path, err)
	}
	return string(data)
}

func assertHostAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected %q to be absent, Lstat error = %v", path, err)
	}
}

func targetNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%q): %v", dir, err)
	}
	var names []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".mygozip-staging-") {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	return names
}

func assertTargets(t *testing.T, dir string, want ...string) {
	t.Helper()
	slices.Sort(want)
	got := targetNames(t, dir)
	if !slices.Equal(got, want) {
		t.Fatalf("target entries = %v, want %v", got, want)
	}
}

func makeLinkOrSkip(t *testing.T, target, link string, dir bool) {
	t.Helper()
	if err := platformSymlink(target, link, dir); err != nil {
		t.Skipf("host cannot create %s link: %v", map[bool]string{true: "directory", false: "file"}[dir], err)
	}
}

func TestStageStreamCommitAndCleanup(t *testing.T) {
	root, dir := newRoot(t)
	stage := newStage(t, root)
	relA := writeStaged(t, stage, "a.txt", "alpha")
	relB := writeStaged(t, stage, "dir/b.txt", "beta")
	if err := stage.Mkdir(mustParsePath(t, "empty/inner")); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	files := []OutputMappingFile{
		mapDir(t, "empty/inner"),
		{Path: relA, Kind: OutputFile},
		{Path: relB, Kind: OutputFile},
	}
	res, err := root.Commit(stage, files)
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if res.Files != 2 || res.Links != 0 || res.Dirs != 3 {
		t.Fatalf("Commit result = %+v, want 2 files, 3 dirs, 0 links", res)
	}
	if got := readHost(t, filepath.Join(dir, "a.txt")); got != "alpha" {
		t.Fatalf("a.txt = %q", got)
	}
	if got := readHost(t, filepath.Join(dir, "dir", "b.txt")); got != "beta" {
		t.Fatalf("dir/b.txt = %q", got)
	}
	info, err := os.Stat(filepath.Join(dir, "empty", "inner"))
	if err != nil || !info.IsDir() {
		t.Fatalf("empty/inner stat = %v, %v", info, err)
	}
	if _, err := os.Stat(stageFilePath(dir, stage, "a.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("staged a.txt still exists after commit: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, stage.name)); err != nil {
		t.Fatalf("staging dir vanished before cleanup: %v", err)
	}
	cleaned, err := root.Cleanup(stage)
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if cleaned.Dirs != 4 || cleaned.Files != 0 || cleaned.Links != 0 {
		t.Fatalf("cleanup report = %+v, want 4 dirs (dir, empty, empty/inner, stage)", cleaned)
	}
	assertTargets(t, dir, "a.txt", "dir", "empty")
	assertHostAbsent(t, filepath.Join(dir, stage.name))
	again, err := root.Cleanup(stage)
	if err != nil || again != (Cleanup{}) {
		t.Fatalf("second Cleanup = %+v, %v; want zero, nil", again, err)
	}
}

type cancelAfterRead struct {
	cancel context.CancelFunc
	once   bool
}

func (r *cancelAfterRead) Read(p []byte) (int, error) {
	if !r.once {
		r.once = true
		r.cancel()
		return copy(p, "partial"), nil
	}
	return 0, io.EOF
}

type failAfterData struct {
	sent bool
}

func (r *failAfterData) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		return copy(p, "partial"), nil
	}
	return 0, errors.New("reader failed")
}

func TestOpenWriteSeekTruncateStreamingAndCancel(t *testing.T) {
	root, dir := newRoot(t)
	stage := newStage(t, root)

	f, err := stage.OpenWrite(mustParsePath(t, "seek.bin"))
	if err != nil {
		t.Fatalf("OpenWrite: %v", err)
	}
	if _, err := f.Write([]byte("hello world")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := f.Truncate(5); err != nil {
		t.Fatalf("Truncate: %v", err)
	}
	if pos, err := f.Seek(0, io.SeekEnd); err != nil || pos != 5 {
		t.Fatalf("Seek end = %d, %v; want 5", pos, err)
	}
	if _, err := f.Write([]byte("!")); err != nil {
		t.Fatalf("Write append: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := stage.OpenWrite(mustParsePath(t, "seek.bin")); !errors.Is(err, ErrExists) {
		t.Fatalf("OpenWrite existing error = %v, want ErrExists", err)
	}

	abort, err := stage.OpenWrite(mustParsePath(t, "abort.bin"))
	if err != nil {
		t.Fatalf("OpenWrite abort: %v", err)
	}
	if _, err := abort.Write([]byte("partial")); err != nil {
		t.Fatal(err)
	}
	if err := abort.Abort(); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	assertHostAbsent(t, stageFilePath(dir, stage, "abort.bin"))
	if err := abort.Abort(); err != nil {
		t.Fatalf("second Abort: %v", err)
	}
	if err := abort.Close(); err != nil {
		t.Fatalf("Close after abort = %v, want idempotent nil", err)
	}

	large := bytes.Repeat([]byte("0123456789abcdef"), 200_000)
	n, err := stage.Write(context.Background(), mustParsePath(t, "large.bin"), bytes.NewReader(large))
	if err != nil || n != int64(len(large)) {
		t.Fatalf("streaming Write = %d, %v; want %d", n, err, len(large))
	}

	ctx, cancel := context.WithCancel(context.Background())
	if n, err := stage.Write(ctx, mustParsePath(t, "cancel.bin"), &cancelAfterRead{cancel: cancel}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled Write = %d, %v; want context.Canceled", n, err)
	}
	assertHostAbsent(t, stageFilePath(dir, stage, "cancel.bin"))

	if _, err := stage.Write(context.Background(), mustParsePath(t, "fail.bin"), &failAfterData{}); err == nil {
		t.Fatal("failed reader Write returned nil error")
	}
	assertHostAbsent(t, stageFilePath(dir, stage, "fail.bin"))

	files := []OutputMappingFile{mapFile(t, "seek.bin"), mapFile(t, "large.bin")}
	if _, err := root.Commit(stage, files); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if got := readHost(t, filepath.Join(dir, "seek.bin")); got != "hello!" {
		t.Fatalf("seek.bin = %q, want hello!", got)
	}
	if got := readHost(t, filepath.Join(dir, "large.bin")); got != string(large) {
		t.Fatalf("large.bin mismatch: got %d bytes, want %d", len(got), len(large))
	}
	if _, err := root.Cleanup(stage); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
}

func TestParentSymlinkRejected(t *testing.T) {
	root, dir := newRoot(t)
	outside := t.TempDir()
	stage := newStage(t, root)
	writeStaged(t, stage, "out/secret.txt", "payload")
	makeLinkOrSkip(t, outside, filepath.Join(dir, "out"), true)
	if _, err := root.Commit(stage, []OutputMappingFile{mapFile(t, "out/secret.txt")}); !errors.Is(err, ErrPathChanged) {
		t.Fatalf("Commit through parent symlink = %v, want ErrPathChanged", err)
	}
	assertHostAbsent(t, filepath.Join(outside, "secret.txt"))
	if _, err := root.Cleanup(stage); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}

	stage2 := newStage(t, root)
	sp := stageFilePath(dir, stage2, "sp")
	makeLinkOrSkip(t, outside, sp, true)
	if _, err := stage2.OpenWrite(mustParsePath(t, "sp/evil.txt")); !errors.Is(err, ErrPathChanged) {
		t.Fatalf("OpenWrite through staging symlink = %v, want ErrPathChanged", err)
	}
	assertHostAbsent(t, filepath.Join(outside, "evil.txt"))

	victim := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(victim, []byte("victim"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkPath := stageFilePath(dir, stage2, "linkfile")
	makeLinkOrSkip(t, victim, linkPath, false)
	if _, err := stage2.OpenWrite(mustParsePath(t, "linkfile")); !errors.Is(err, ErrExists) {
		t.Fatalf("OpenWrite onto staged symlink = %v, want ErrExists", err)
	}
	if got := readHost(t, victim); got != "victim" {
		t.Fatalf("victim changed to %q", got)
	}
	if _, err := root.Cleanup(stage2); err != nil {
		t.Fatalf("Cleanup stage2: %v", err)
	}
	if got := readHost(t, victim); got != "victim" {
		t.Fatalf("victim changed after cleanup to %q", got)
	}
}

func TestTargetSymlinkPolicies(t *testing.T) {
	root, dir := newRoot(t)
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(victim, []byte("victim"), 0o644); err != nil {
		t.Fatal(err)
	}
	makeLinkOrSkip(t, victim, filepath.Join(dir, "file.txt"), false)

	stage := newStage(t, root)
	writeStaged(t, stage, "file.txt", "new")
	if _, err := root.Commit(stage, []OutputMappingFile{mapFile(t, "file.txt")}); !errors.Is(err, ErrExists) {
		t.Fatalf("NoOverwrite on symlink target = %v, want ErrExists", err)
	}
	if got := readHost(t, victim); got != "victim" {
		t.Fatalf("victim = %q", got)
	}
	if _, err := root.Cleanup(stage); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}

	stage2 := newStage(t, root)
	writeStaged(t, stage2, "file.txt", "new")
	overwrite := mapFile(t, "file.txt")
	overwrite.Overwrite = OverwriteConfirmed(FileIdentity{Volume: 1, ID: [16]byte{9}})
	if _, err := root.Commit(stage2, []OutputMappingFile{overwrite}); !errors.Is(err, ErrPathChanged) {
		t.Fatalf("Overwrite on symlink target = %v, want ErrPathChanged", err)
	}
	if got := readHost(t, victim); got != "victim" {
		t.Fatalf("victim after overwrite attempt = %q", got)
	}
	if _, err := root.Cleanup(stage2); err != nil {
		t.Fatalf("Cleanup stage2: %v", err)
	}
}

func TestOverwriteIdentityAndReplacement(t *testing.T) {
	prepare := func(t *testing.T) (root *Root, dir string, target string, id FileIdentity) {
		t.Helper()
		root, dir = newRoot(t)
		target = filepath.Join(dir, "target.txt")
		if err := os.WriteFile(target, []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
		info, err := root.Inspect(mustParsePath(t, "target.txt"))
		if err != nil {
			t.Fatalf("Inspect: %v", err)
		}
		if info.Kind != OutputFile {
			t.Fatalf("target kind = %v", info.Kind)
		}
		return root, dir, target, info.Identity
	}
	commitOne := func(t *testing.T, root *Root, raw, content string, intent OverwriteIntent) (CommitResult, error) {
		t.Helper()
		stage := newStage(t, root)
		writeStaged(t, stage, raw, content)
		m := mapFile(t, raw)
		m.Overwrite = intent
		res, err := root.Commit(stage, []OutputMappingFile{m})
		_ = stage.Close()
		return res, err
	}

	t.Run("no overwrite existing", func(t *testing.T) {
		root, _, target, _ := prepare(t)
		if _, err := commitOne(t, root, "target.txt", "new", NoOverwrite()); !errors.Is(err, ErrExists) {
			t.Fatalf("error = %v, want ErrExists", err)
		}
		if got := readHost(t, target); got != "old" {
			t.Fatalf("target = %q", got)
		}
	})
	t.Run("wrong identity", func(t *testing.T) {
		root, _, target, id := prepare(t)
		wrong := id
		wrong.ID[0] ^= 0xff
		if _, err := commitOne(t, root, "target.txt", "new", OverwriteConfirmed(wrong)); !errors.Is(err, ErrPathChanged) {
			t.Fatalf("error = %v, want ErrPathChanged", err)
		}
		if got := readHost(t, target); got != "old" {
			t.Fatalf("target = %q", got)
		}
	})
	t.Run("target missing", func(t *testing.T) {
		root, dir := newRoot(t)
		if _, err := commitOne(t, root, "target.txt", "new", OverwriteConfirmed(FileIdentity{Volume: 1, ID: [16]byte{3}})); !errors.Is(err, ErrPathChanged) {
			t.Fatalf("missing target with overwrite error = %v, want ErrPathChanged", err)
		}
		assertHostAbsent(t, filepath.Join(dir, "target.txt"))
	})
	t.Run("target removed after confirmation", func(t *testing.T) {
		root, dir, target, id := prepare(t)
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		if _, err := commitOne(t, root, "target.txt", "new", OverwriteConfirmed(id)); !errors.Is(err, ErrPathChanged) {
			t.Fatalf("error = %v, want ErrPathChanged", err)
		}
		assertHostAbsent(t, filepath.Join(dir, "target.txt"))
	})
	t.Run("target replaced by regular file", func(t *testing.T) {
		root, _, target, id := prepare(t)
		replacement := target + ".replacement"
		if err := os.WriteFile(replacement, []byte("replacement"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, target); err != nil {
			t.Fatal(err)
		}
		if _, err := commitOne(t, root, "target.txt", "new", OverwriteConfirmed(id)); !errors.Is(err, ErrPathChanged) {
			t.Fatalf("error = %v, want ErrPathChanged", err)
		}
		if got := readHost(t, target); got != "replacement" {
			t.Fatalf("target = %q", got)
		}
	})
	t.Run("target replaced by symlink", func(t *testing.T) {
		root, dir, target, id := prepare(t)
		outside := t.TempDir()
		victim := filepath.Join(outside, "victim.txt")
		if err := os.WriteFile(victim, []byte("victim"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		makeLinkOrSkip(t, victim, filepath.Join(dir, "target.txt"), false)
		if _, err := commitOne(t, root, "target.txt", "new", OverwriteConfirmed(id)); !errors.Is(err, ErrPathChanged) {
			t.Fatalf("error = %v, want ErrPathChanged", err)
		}
		if got := readHost(t, victim); got != "victim" {
			t.Fatalf("victim = %q", got)
		}
	})
	t.Run("target is directory", func(t *testing.T) {
		root, dir, _, _ := prepare(t)
		target := filepath.Join(dir, "target.txt")
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(target, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := commitOne(t, root, "target.txt", "new", OverwriteConfirmed(FileIdentity{Volume: 1, ID: [16]byte{1}})); !errors.Is(err, ErrPathChanged) {
			t.Fatalf("error = %v, want ErrPathChanged", err)
		}
		info, err := os.Stat(target)
		if err != nil || !info.IsDir() {
			t.Fatalf("directory target changed: %v, %v", info, err)
		}
	})
	t.Run("confirmed overwrite succeeds", func(t *testing.T) {
		root, _, target, id := prepare(t)
		res, err := commitOne(t, root, "target.txt", "new", OverwriteConfirmed(id))
		if err != nil {
			t.Fatalf("overwrite: %v", err)
		}
		if res.Files != 1 || res.Dirs != 0 || res.Links != 0 {
			t.Fatalf("result = %+v", res)
		}
		if got := readHost(t, target); got != "new" {
			t.Fatalf("target = %q", got)
		}
	})
}

func TestInspectVariants(t *testing.T) {
	root, dir := newRoot(t)
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("content"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	info, err := root.Inspect(mustParsePath(t, "f.txt"))
	if err != nil || info.Kind != OutputFile || info.Identity.isZero() {
		t.Fatalf("Inspect file = %+v, %v", info, err)
	}
	again, err := root.Inspect(mustParsePath(t, "f.txt"))
	if err != nil || again.Identity != info.Identity {
		t.Fatalf("Inspect stable identity = %+v, %v; want %v", again, err, info.Identity)
	}
	if info, err := root.Inspect(mustParsePath(t, "d")); err != nil || info.Kind != OutputDir {
		t.Fatalf("Inspect dir = %+v, %v", info, err)
	}
	if _, err := root.Inspect(mustParsePath(t, "missing")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Inspect missing error = %v, want ErrNotFound", err)
	}
	if _, err := root.Inspect(mustParsePath(t, "missing/child")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Inspect missing parent error = %v, want ErrNotFound", err)
	}
	if _, err := root.Inspect(RelativePath{}); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("Inspect zero path error = %v, want ErrInvalidPath", err)
	}
	if _, err := root.Inspect(RelativePath{raw: "../x"}); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("Inspect forged path error = %v, want ErrInvalidPath", err)
	}

	outside := t.TempDir()
	link := filepath.Join(dir, "l.txt")
	if err := platformSymlink(filepath.Join(dir, "f.txt"), link, false); err == nil {
		info, err := root.Inspect(mustParsePath(t, "l.txt"))
		wantKind := OutputSymlink
		if runtime.GOOS == "windows" {
			wantKind = OutputOther
		}
		if err != nil || info.Kind != wantKind {
			t.Fatalf("Inspect symlink = %+v, %v; want kind %v", info, err, wantKind)
		}
	}
	dirLink := filepath.Join(dir, "ld")
	if err := platformSymlink(outside, dirLink, true); err == nil {
		if _, err := root.Inspect(mustParsePath(t, "ld/child")); !errors.Is(err, ErrPathChanged) {
			t.Fatalf("Inspect through parent link error = %v, want ErrPathChanged", err)
		}
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Inspect(mustParsePath(t, "f.txt")); !errors.Is(err, ErrClosed) {
		t.Fatalf("Inspect on closed root = %v, want ErrClosed", err)
	}
}

func TestMappingValidationBlocksCommit(t *testing.T) {
	root, dir := newRoot(t)
	stage := newStage(t, root)
	cases := []struct {
		name  string
		files []OutputMappingFile
		want  error
	}{
		{
			name:  "case collision",
			files: []OutputMappingFile{mapFile(t, "A.txt"), mapFile(t, "a.txt")},
			want:  ErrPathCollision,
		},
		{
			name:  "file parent",
			files: []OutputMappingFile{mapFile(t, "a"), mapFile(t, "a/b")},
			want:  ErrPathCollision,
		},
		{
			name:  "forged path",
			files: []OutputMappingFile{{Path: RelativePath{raw: "../escape"}, Kind: OutputFile}},
			want:  ErrInvalidPath,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := root.Commit(stage, tc.files)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Commit error = %v, want %v", err, tc.want)
			}
			if res != (CommitResult{}) {
				t.Fatalf("Commit result = %+v, want zero", res)
			}
			assertTargets(t, dir)
		})
	}
	if _, err := root.Cleanup(stage); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
}

func TestStageVerificationMismatch(t *testing.T) {
	t.Run("unapproved extra entry", func(t *testing.T) {
		root, dir := newRoot(t)
		stage := newStage(t, root)
		writeStaged(t, stage, "approved.txt", "ok")
		writeStaged(t, stage, "extra.txt", "extra")
		res, err := root.Commit(stage, []OutputMappingFile{mapFile(t, "approved.txt")})
		if !errors.Is(err, ErrStageMismatch) {
			t.Fatalf("error = %v, want ErrStageMismatch", err)
		}
		if res != (CommitResult{}) {
			t.Fatalf("result = %+v, want zero", res)
		}
		assertTargets(t, dir)
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatalf("Cleanup: %v", err)
		}
	})
	t.Run("missing staged entry", func(t *testing.T) {
		root, dir := newRoot(t)
		stage := newStage(t, root)
		writeStaged(t, stage, "approved.txt", "ok")
		_, err := root.Commit(stage, []OutputMappingFile{mapFile(t, "approved.txt"), mapFile(t, "missing.txt")})
		if !errors.Is(err, ErrNotStaged) {
			t.Fatalf("error = %v, want ErrNotStaged", err)
		}
		assertTargets(t, dir)
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatalf("Cleanup: %v", err)
		}
	})
	t.Run("wrong staged kind", func(t *testing.T) {
		root, dir := newRoot(t)
		stage := newStage(t, root)
		writeStaged(t, stage, "a", "file")
		_, err := root.Commit(stage, []OutputMappingFile{mapDir(t, "a")})
		if !errors.Is(err, ErrStageMismatch) {
			t.Fatalf("error = %v, want ErrStageMismatch", err)
		}
		assertTargets(t, dir)
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatalf("Cleanup: %v", err)
		}
	})
	t.Run("staged file replaced by symlink", func(t *testing.T) {
		root, dir := newRoot(t)
		outside := t.TempDir()
		victim := filepath.Join(outside, "victim.txt")
		if err := os.WriteFile(victim, []byte("victim"), 0o644); err != nil {
			t.Fatal(err)
		}
		stage := newStage(t, root)
		writeStaged(t, stage, "file.txt", "ok")
		staged := stageFilePath(dir, stage, "file.txt")
		if err := os.Remove(staged); err != nil {
			t.Fatal(err)
		}
		makeLinkOrSkip(t, victim, staged, false)
		_, err := root.Commit(stage, []OutputMappingFile{mapFile(t, "file.txt")})
		if !errors.Is(err, ErrStageMismatch) {
			t.Fatalf("error = %v, want ErrStageMismatch", err)
		}
		assertTargets(t, dir)
		if got := readHost(t, victim); got != "victim" {
			t.Fatalf("victim = %q", got)
		}
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatalf("Cleanup: %v", err)
		}
		if got := readHost(t, victim); got != "victim" {
			t.Fatalf("victim after cleanup = %q", got)
		}
	})
	t.Run("staged parent replaced by symlink", func(t *testing.T) {
		root, dir := newRoot(t)
		outside := t.TempDir()
		stage := newStage(t, root)
		writeStaged(t, stage, "dir/file.txt", "ok")
		stagedDir := stageFilePath(dir, stage, "dir")
		if err := os.RemoveAll(stagedDir); err != nil {
			t.Fatal(err)
		}
		makeLinkOrSkip(t, outside, stagedDir, true)
		_, err := root.Commit(stage, []OutputMappingFile{mapFile(t, "dir/file.txt")})
		if !errors.Is(err, ErrStageMismatch) || !errors.Is(err, ErrPathChanged) {
			t.Fatalf("error = %v, want ErrStageMismatch wrapping ErrPathChanged", err)
		}
		assertTargets(t, dir)
		assertHostAbsent(t, filepath.Join(outside, "file.txt"))
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatalf("Cleanup: %v", err)
		}
		assertHostAbsent(t, filepath.Join(outside, "file.txt"))
	})
}

func TestNoOverwriteRaceNeverOverwrites(t *testing.T) {
	root, dir := newRoot(t)
	const iterations = 30
	for i := 0; i < iterations; i++ {
		name := fmt.Sprintf("race-%02d.txt", i)
		stagedContent := fmt.Sprintf("staged-%02d", i)
		stage := newStage(t, root)
		writeStaged(t, stage, name, stagedContent)
		target := filepath.Join(dir, name)
		start := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			<-start
			f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
			if err != nil {
				done <- err
				return
			}
			_, werr := f.WriteString("victim")
			cerr := f.Close()
			if werr != nil {
				done <- werr
				return
			}
			done <- cerr
		}()
		close(start)
		res, err := root.Commit(stage, []OutputMappingFile{mapFile(t, name)})
		<-done
		switch {
		case err == nil:
			if res.Files != 1 {
				t.Fatalf("%s: commit result = %+v", name, res)
			}
			if got := readHost(t, target); got != stagedContent {
				t.Fatalf("%s: commit succeeded but target = %q", name, got)
			}
		case errors.Is(err, ErrExists):
			if got := readHost(t, target); got != "victim" {
				t.Fatalf("%s: no-overwrite failed but target = %q", name, got)
			}
		default:
			t.Fatalf("%s: unexpected commit error: %v", name, err)
		}
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatalf("%s: Cleanup: %v", name, err)
		}
	}
	for _, e := range mustReadDir(t, dir) {
		if strings.HasPrefix(e.Name(), ".mygozip-staging-") {
			t.Fatalf("leftover staging directory %s", e.Name())
		}
	}
}

func mustReadDir(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestCleanupSemantics(t *testing.T) {
	t.Run("cleanup after close and idempotent", func(t *testing.T) {
		root, dir := newRoot(t)
		stage := newStage(t, root)
		writeStaged(t, stage, "a/b.txt", "x")
		if err := stage.Mkdir(mustParsePath(t, "empty")); err != nil {
			t.Fatal(err)
		}
		if err := stage.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := root.Commit(stage, nil); !errors.Is(err, ErrClosed) {
			t.Fatalf("Commit after Close = %v, want ErrClosed", err)
		}
		rep, err := root.Cleanup(stage)
		if err != nil {
			t.Fatalf("Cleanup after Close: %v", err)
		}
		if rep.Files != 1 || rep.Dirs != 3 || rep.Links != 0 {
			t.Fatalf("cleanup report = %+v, want 1 file, 3 dirs (a, empty, stage)", rep)
		}
		assertTargets(t, dir)
		again, err := root.Cleanup(stage)
		if err != nil || again != (Cleanup{}) {
			t.Fatalf("second Cleanup = %+v, %v", again, err)
		}
	})
	t.Run("staging name replaced by different real directory", func(t *testing.T) {
		root, dir := newRoot(t)
		stage := newStage(t, root)
		writeStaged(t, stage, "a.txt", "x")
		if err := stage.Close(); err != nil {
			t.Fatal(err)
		}
		staging := filepath.Join(dir, stage.name)
		if err := os.RemoveAll(staging); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(staging, 0o755); err != nil {
			t.Fatal(err)
		}
		userFile := filepath.Join(staging, "user.txt")
		if err := os.WriteFile(userFile, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := root.Cleanup(stage); !errors.Is(err, ErrPathChanged) {
			t.Fatalf("Cleanup on replaced directory = %v, want ErrPathChanged", err)
		}
		if got := readHost(t, userFile); got != "keep" {
			t.Fatalf("replacement entry changed to %q", got)
		}
		if err := os.RemoveAll(staging); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("staging name replaced by symlink", func(t *testing.T) {
		root, dir := newRoot(t)
		stage := newStage(t, root)
		writeStaged(t, stage, "a.txt", "x")
		if err := stage.Close(); err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		staging := filepath.Join(dir, stage.name)
		if err := os.RemoveAll(staging); err != nil {
			t.Fatal(err)
		}
		makeLinkOrSkip(t, outside, staging, true)
		if _, err := root.Cleanup(stage); !errors.Is(err, ErrPathChanged) {
			t.Fatalf("Cleanup on symlink staging name = %v, want ErrPathChanged", err)
		}
		assertHostAbsent(t, filepath.Join(outside, "a.txt"))
		if err := os.Remove(staging); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("staging name already gone", func(t *testing.T) {
		root, dir := newRoot(t)
		stage := newStage(t, root)
		writeStaged(t, stage, "a.txt", "x")
		if err := stage.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(dir, stage.name)); err != nil {
			t.Fatal(err)
		}
		rep, err := root.Cleanup(stage)
		if err != nil || rep != (Cleanup{}) {
			t.Fatalf("Cleanup of missing staging = %+v, %v; want zero, nil", rep, err)
		}
	})
}

func TestInheritedHandles(t *testing.T) {
	root, dir := newRoot(t)
	if err := os.WriteFile(filepath.Join(dir, "existing.txt"), []byte("E"), 0o644); err != nil {
		t.Fatal(err)
	}
	stage := newStage(t, root)
	writeStaged(t, stage, "host.txt", "H")
	rootFile, err := root.InheritHandle()
	if err != nil {
		t.Fatalf("Root.InheritHandle: %v", err)
	}
	stageFile, err := stage.InheritHandle()
	if err != nil {
		t.Fatalf("Stage.InheritHandle: %v", err)
	}

	childRoot, err := RootFromInheritedHandle(rootFile.Fd(), root.Identity())
	if err != nil {
		t.Fatalf("RootFromInheritedHandle: %v", err)
	}
	info, err := childRoot.Inspect(mustParsePath(t, "existing.txt"))
	if err != nil || info.Kind != OutputFile {
		t.Fatalf("child Inspect = %+v, %v", info, err)
	}
	wrong := root.Identity()
	wrong.ID[0] ^= 0xff
	if _, err := RootFromInheritedHandle(rootFile.Fd(), wrong); !errors.Is(err, ErrPathChanged) {
		t.Fatalf("RootFromInheritedHandle wrong identity = %v, want ErrPathChanged", err)
	}
	if _, err := RootFromInheritedHandle(rootFile.Fd(), FileIdentity{}); !errors.Is(err, ErrInvalidIdentity) {
		t.Fatalf("RootFromInheritedHandle zero identity = %v, want ErrInvalidIdentity", err)
	}

	childStage, err := StageFromInheritedHandle(stageFile.Fd(), stage.Identity())
	if err != nil {
		t.Fatalf("StageFromInheritedHandle: %v", err)
	}
	sw, err := childStage.OpenWrite(mustParsePath(t, "child.txt"))
	if err != nil {
		t.Fatalf("child OpenWrite: %v", err)
	}
	if _, err := sw.Write([]byte("C")); err != nil {
		t.Fatal(err)
	}
	if err := sw.Close(); err != nil {
		t.Fatal(err)
	}
	wrongStage := stage.Identity()
	wrongStage.ID[1] ^= 0xff
	if _, err := StageFromInheritedHandle(stageFile.Fd(), wrongStage); !errors.Is(err, ErrPathChanged) {
		t.Fatalf("StageFromInheritedHandle wrong identity = %v, want ErrPathChanged", err)
	}
	if _, err := StageFromInheritedHandle(stageFile.Fd(), FileIdentity{}); !errors.Is(err, ErrInvalidIdentity) {
		t.Fatalf("StageFromInheritedHandle zero identity = %v, want ErrInvalidIdentity", err)
	}

	// Close inherited duplicates and originals; the root and stage still work.
	if err := childStage.Close(); err != nil {
		t.Fatal(err)
	}
	if err := childRoot.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rootFile.Close(); err != nil {
		t.Fatal(err)
	}
	if err := stageFile.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := stage.OpenWrite(mustParsePath(t, "child.txt")); !errors.Is(err, ErrExists) {
		t.Fatalf("host OpenWrite sees child output error = %v, want ErrExists", err)
	}
	files := []OutputMappingFile{mapFile(t, "host.txt"), mapFile(t, "child.txt")}
	if _, err := root.Commit(stage, files); err != nil {
		t.Fatalf("Commit after inherited writes: %v", err)
	}
	if got := readHost(t, filepath.Join(dir, "child.txt")); got != "C" {
		t.Fatalf("child.txt = %q", got)
	}
	if _, err := root.Cleanup(stage); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}

	regular, err := os.CreateTemp(t.TempDir(), "regular-*")
	if err != nil {
		t.Fatal(err)
	}
	defer regular.Close()
	if _, err := RootFromInheritedHandle(regular.Fd(), FileIdentity{Volume: 1, ID: [16]byte{1}}); !errors.Is(err, ErrPathChanged) {
		t.Fatalf("RootFromInheritedHandle on regular file = %v, want ErrPathChanged", err)
	}
	if _, err := regular.Write([]byte("still-open")); err != nil {
		t.Fatalf("original file was closed by failed FromInheritedHandle: %v", err)
	}
}

func TestPartialCommitAndClosedLifecycle(t *testing.T) {
	root, dir := newRoot(t)
	if err := os.WriteFile(filepath.Join(dir, "exists.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	stage := newStage(t, root)
	writeStaged(t, stage, "first.txt", "first")
	writeStaged(t, stage, "exists.txt", "new")
	files := []OutputMappingFile{mapFile(t, "first.txt"), mapFile(t, "exists.txt")}
	res, err := root.Commit(stage, files)
	if !errors.Is(err, ErrExists) {
		t.Fatalf("Commit error = %v, want ErrExists", err)
	}
	if res.Files != 1 || res.Dirs != 0 || res.Links != 0 {
		t.Fatalf("partial result = %+v, want 1 file", res)
	}
	if got := readHost(t, filepath.Join(dir, "first.txt")); got != "first" {
		t.Fatalf("first.txt = %q", got)
	}
	if got := readHost(t, filepath.Join(dir, "exists.txt")); got != "keep" {
		t.Fatalf("exists.txt = %q", got)
	}
	if rep, err := root.Cleanup(stage); err != nil || rep.Files != 1 {
		t.Fatalf("Cleanup = %+v, %v; want 1 file", rep, err)
	}

	if _, err := root.Commit(nil, nil); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("Commit nil stage = %v, want ErrNotOwner", err)
	}
	if _, err := root.Cleanup(nil); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("Cleanup nil stage = %v, want ErrNotOwner", err)
	}
	stage2 := newStage(t, root)
	if _, err := root.Commit(stage2, nil); err != nil {
		t.Fatalf("empty Commit: %v", err)
	}
	if _, err := root.Cleanup(stage2); err != nil {
		t.Fatalf("cleanup empty stage: %v", err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := root.Stage(); !errors.Is(err, ErrClosed) {
		t.Fatalf("Stage after Close = %v, want ErrClosed", err)
	}
	if _, err := root.InheritHandle(); !errors.Is(err, ErrClosed) {
		t.Fatalf("InheritHandle after Close = %v, want ErrClosed", err)
	}
	if _, err := stage.InheritHandle(); !errors.Is(err, ErrClosed) {
		t.Fatalf("Stage.InheritHandle after Cleanup = %v, want ErrClosed", err)
	}
}

func TestSymlinkMapping(t *testing.T) {
	root, dir := newRoot(t)
	stage := newStage(t, root)
	if symlinkUnsupported() {
		if err := stage.Symlink(mustParsePath(t, "l"), "x"); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("Stage.Symlink on Windows = %v, want ErrUnsupported", err)
		}
		writeStaged(t, stage, "target", "T")
		files := []OutputMappingFile{
			mapFile(t, "target"),
			{Path: mustParsePath(t, "l"), Kind: OutputSymlink, LinkTarget: "target"},
		}
		if _, err := root.Commit(stage, files); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("Commit symlink on Windows = %v, want ErrUnsupported", err)
		}
		assertTargets(t, dir)
		if _, err := root.Cleanup(stage); err != nil {
			t.Fatalf("Cleanup: %v", err)
		}
		return
	}

	if err := stage.Symlink(mustParsePath(t, "l"), "/etc/passwd"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("absolute symlink = %v, want ErrInvalidPath", err)
	}
	if err := stage.Symlink(mustParsePath(t, "dir/link"), "../target"); err != nil {
		t.Fatalf("stage.Symlink: %v", err)
	}
	writeStaged(t, stage, "target", "T")
	files := []OutputMappingFile{
		mapFile(t, "target"),
		{Path: mustParsePath(t, "dir/link"), Kind: OutputSymlink, LinkTarget: "../target"},
	}
	res, err := root.Commit(stage, files)
	if err != nil {
		t.Fatalf("Commit symlink: %v", err)
	}
	if res.Files != 1 || res.Links != 1 || res.Dirs != 1 {
		t.Fatalf("result = %+v, want 1 file, 1 link, 1 dir", res)
	}
	link := filepath.Join(dir, "dir", "link")
	if got, err := os.Readlink(link); err != nil || got != "../target" {
		t.Fatalf("Readlink = %q, %v", got, err)
	}
	if got := readHost(t, filepath.Join(dir, "target")); got != "T" {
		t.Fatalf("target = %q", got)
	}
	if got := readHost(t, link); got != "T" {
		t.Fatalf("link resolves to %q", got)
	}
	if _, err := root.Cleanup(stage); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}

	existing := filepath.Join(dir, "existing-link")
	if err := os.WriteFile(existing, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	stage2 := newStage(t, root)
	if err := stage2.Symlink(mustParsePath(t, "existing-link"), "target"); err != nil {
		t.Fatal(err)
	}
	files2 := []OutputMappingFile{
		{Path: mustParsePath(t, "existing-link"), Kind: OutputSymlink, LinkTarget: "target"},
	}
	if _, err := root.Commit(stage2, files2); !errors.Is(err, ErrExists) {
		t.Fatalf("Commit symlink over existing target = %v, want ErrExists", err)
	}
	if got := readHost(t, existing); got != "keep" {
		t.Fatalf("existing target after symlink collision = %q", got)
	}
	if _, err := root.Cleanup(stage2); err != nil {
		t.Fatalf("Cleanup stage2: %v", err)
	}
}
