//go:build darwin || linux || windows

package safefs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func stageReadAll(t *testing.T, stage *Stage, raw string) []byte {
	t.Helper()
	p := mustParsePath(t, raw)
	f, err := stage.OpenRead(p)
	if err != nil {
		t.Fatalf("OpenRead(%q): %v", raw, err)
	}
	data, rerr := io.ReadAll(f)
	if rerr != nil {
		_ = f.Close()
		t.Fatalf("ReadAll(%q): %v", raw, rerr)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close(%q): %v", raw, err)
	}
	if int64(len(data)) != f.Size() {
		t.Fatalf("ReadAll(%q) got %d bytes, Size = %d", raw, len(data), f.Size())
	}
	return data
}

func stagePaths(entries []StageEntry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Path.String()
	}
	return out
}

func findStageEntry(t *testing.T, entries []StageEntry, raw string) StageEntry {
	t.Helper()
	for _, e := range entries {
		if e.Path.String() == raw {
			return e
		}
	}
	t.Fatalf("Entries has no %q; got %v", raw, stagePaths(entries))
	return StageEntry{}
}

func openReadWithin(t *testing.T, stage *Stage, p RelativePath, timeout time.Duration) (*StageReadFile, error) {
	t.Helper()
	type result struct {
		f   *StageReadFile
		err error
	}
	ch := make(chan result, 1)
	go func() {
		f, err := stage.OpenRead(p)
		ch <- result{f: f, err: err}
	}()
	select {
	case r := <-ch:
		return r.f, r.err
	case <-time.After(timeout):
		t.Fatalf("OpenRead(%q) blocked for %s", p.String(), timeout)
		return nil, nil
	}
}

func TestStageReadInspectAndOpen(t *testing.T) {
	root, dir := newRoot(t)
	stage := newStage(t, root)
	big := make([]byte, 300)
	for i := range big {
		big[i] = byte(i)
	}
	writeStaged(t, stage, "a.txt", "hello world")
	f, err := stage.OpenWrite(mustParsePath(t, "dir/b.bin"))
	if err != nil {
		t.Fatalf("OpenWrite dir/b.bin: %v", err)
	}
	if _, err := f.Write(big); err != nil {
		t.Fatalf("write dir/b.bin: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close dir/b.bin: %v", err)
	}
	writeStaged(t, stage, "dir/sub/c.txt", "deep")
	if err := stage.Mkdir(mustParsePath(t, "empty")); err != nil {
		t.Fatalf("Mkdir empty: %v", err)
	}
	linkName := "link.txt"
	hasLink := !symlinkUnsupported()
	if hasLink {
		if err := stage.Symlink(mustParsePath(t, linkName), "a.txt"); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
	}

	info, err := stage.Inspect(mustParsePath(t, "a.txt"))
	if err != nil {
		t.Fatalf("Inspect a.txt: %v", err)
	}
	if info.Path.String() != "a.txt" || info.Kind != OutputFile || info.Size != 11 || info.LinkTarget != "" || info.Identity.isZero() {
		t.Fatalf("Inspect a.txt = %+v, want file size 11 with identity", info)
	}
	rf, err := stage.OpenRead(mustParsePath(t, "a.txt"))
	if err != nil {
		t.Fatalf("OpenRead a.txt: %v", err)
	}
	if rf.Size() != 11 || rf.Identity() != info.Identity {
		t.Fatalf("OpenRead a.txt Size/Identity = %d/%v, want 11/%v", rf.Size(), rf.Identity(), info.Identity)
	}
	buf := make([]byte, 5)
	if n, rerr := rf.Read(buf); rerr != nil || n != 5 || string(buf) != "hello" {
		t.Fatalf("Read first 5 = %q, %d, %v", buf[:n], n, rerr)
	}
	if pos, serr := rf.Seek(6, io.SeekStart); serr != nil || pos != 6 {
		t.Fatalf("Seek(6, start) = %d, %v", pos, serr)
	}
	if rest, rerr := io.ReadAll(rf); rerr != nil || string(rest) != "world" {
		t.Fatalf("Read from 6 = %q, %v", rest, rerr)
	}
	if pos, serr := rf.Seek(-5, io.SeekEnd); serr != nil || pos != 6 {
		t.Fatalf("Seek(-5, end) = %d, %v", pos, serr)
	}
	if pos, serr := rf.Seek(0, io.SeekCurrent); serr != nil || pos != 6 {
		t.Fatalf("Seek(0, current) = %d, %v", pos, serr)
	}
	if pos, serr := rf.Seek(100, io.SeekStart); serr != nil || pos != 100 {
		t.Fatalf("Seek(100, start) = %d, %v", pos, serr)
	}
	if n, rerr := rf.Read(buf); rerr != io.EOF || n != 0 {
		t.Fatalf("Read past end = %d, %v; want 0, EOF", n, rerr)
	}
	if _, serr := rf.Seek(-1, io.SeekStart); serr == nil {
		t.Fatalf("Seek(-1, start) succeeded")
	}
	if err := rf.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := rf.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, rerr := rf.Read(buf); !errors.Is(rerr, ErrClosed) {
		t.Fatalf("Read after Close = %v, want ErrClosed", rerr)
	}
	if _, serr := rf.Seek(0, io.SeekStart); !errors.Is(serr, ErrClosed) {
		t.Fatalf("Seek after Close = %v, want ErrClosed", serr)
	}
	if rf.Size() != 11 || rf.Identity() != info.Identity {
		t.Fatalf("Size/Identity after Close = %d/%v, want 11/%v", rf.Size(), rf.Identity(), info.Identity)
	}

	got := stageReadAll(t, stage, "a.txt")
	if string(got) != "hello world" {
		t.Fatalf("ReadAll a.txt = %q", got)
	}
	bin := stageReadAll(t, stage, "dir/b.bin")
	if !bytes.Equal(bin, big) {
		t.Fatalf("ReadAll dir/b.bin differs: %d bytes", len(bin))
	}
	deep := stageReadAll(t, stage, "dir/sub/c.txt")
	if string(deep) != "deep" {
		t.Fatalf("ReadAll dir/sub/c.txt = %q", deep)
	}

	dirInfo, err := stage.Inspect(mustParsePath(t, "dir"))
	if err != nil || dirInfo.Kind != OutputDir || dirInfo.Size != 0 || dirInfo.LinkTarget != "" {
		t.Fatalf("Inspect dir = %+v, %v", dirInfo, err)
	}
	if hasLink {
		linkInfo, lerr := stage.Inspect(mustParsePath(t, linkName))
		if lerr != nil || linkInfo.Kind != OutputSymlink || linkInfo.LinkTarget != "a.txt" || linkInfo.Size != 0 {
			t.Fatalf("Inspect link = %+v, %v", linkInfo, lerr)
		}
	}

	for _, tc := range []struct {
		name string
		op   func() error
		want error
	}{
		{"OpenRead missing", func() error { _, e := stage.OpenRead(mustParsePath(t, "missing")); return e }, ErrNotFound},
		{"OpenRead missing parent", func() error { _, e := stage.OpenRead(mustParsePath(t, "missing/a")); return e }, ErrNotFound},
		{"OpenRead missing child", func() error { _, e := stage.OpenRead(mustParsePath(t, "dir/missing")); return e }, ErrNotFound},
		{"OpenRead directory", func() error { _, e := stage.OpenRead(mustParsePath(t, "dir")); return e }, ErrPathChanged},
		{"OpenRead file parent", func() error { _, e := stage.OpenRead(mustParsePath(t, "a.txt/x")); return e }, ErrPathChanged},
		{"OpenRead zero path", func() error { _, e := stage.OpenRead(RelativePath{}); return e }, ErrInvalidPath},
		{"OpenRead noncanonical path", func() error { _, e := stage.OpenRead(RelativePath{raw: "a/../a.txt"}); return e }, ErrInvalidPath},
		{"Inspect missing", func() error { _, e := stage.Inspect(mustParsePath(t, "missing")); return e }, ErrNotFound},
		{"Inspect missing parent", func() error { _, e := stage.Inspect(mustParsePath(t, "missing/a")); return e }, ErrNotFound},
		{"Inspect missing child", func() error { _, e := stage.Inspect(mustParsePath(t, "dir/missing")); return e }, ErrNotFound},
		{"Inspect file parent", func() error { _, e := stage.Inspect(mustParsePath(t, "a.txt/x")); return e }, ErrPathChanged},
		{"Inspect zero path", func() error { _, e := stage.Inspect(RelativePath{}); return e }, ErrInvalidPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.op(); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}

	entries, err := stage.Entries(context.Background())
	if err != nil {
		t.Fatalf("Entries: %v", err)
	}
	wantPaths := []string{"a.txt", "dir", "dir/b.bin", "dir/sub", "dir/sub/c.txt", "empty"}
	if hasLink {
		wantPaths = append(wantPaths, linkName)
	}
	if gotPaths := stagePaths(entries); !slicesEqual(gotPaths, wantPaths) {
		t.Fatalf("Entries paths = %v, want %v", gotPaths, wantPaths)
	}
	for _, raw := range wantPaths {
		e := findStageEntry(t, entries, raw)
		i, ierr := stage.Inspect(mustParsePath(t, raw))
		if ierr != nil {
			t.Fatalf("Inspect(%q): %v", raw, ierr)
		}
		if e.Kind != i.Kind || e.Size != i.Size || e.Identity != i.Identity || e.LinkTarget != i.LinkTarget {
			t.Fatalf("Entries %q = %+v, Inspect = %+v", raw, e, i)
		}
	}
	if e := findStageEntry(t, entries, "dir/b.bin"); e.Size != 300 {
		t.Fatalf("Entries dir/b.bin Size = %d, want 300", e.Size)
	}
	if e := findStageEntry(t, entries, "dir/sub"); e.Size != 0 || e.Kind != OutputDir {
		t.Fatalf("Entries dir/sub = %+v", e)
	}
	if hasLink {
		if e := findStageEntry(t, entries, linkName); e.Kind != OutputSymlink || e.LinkTarget != "a.txt" || e.Size != 0 {
			t.Fatalf("Entries link = %+v", e)
		}
	}
	again, err := stage.Entries(nil)
	if err != nil {
		t.Fatalf("Entries(nil): %v", err)
	}
	if !slicesEqual(stagePaths(again), wantPaths) {
		t.Fatalf("Entries(nil) paths = %v, want %v", stagePaths(again), wantPaths)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, cerr := stage.Entries(cancelled); !errors.Is(cerr, context.Canceled) {
		t.Fatalf("Entries(cancelled) = %v, want context.Canceled", cerr)
	}
	_ = dir
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestStageReadRejectsLinksAndSpecialEntries(t *testing.T) {
	root, dir := newRoot(t)
	stage := newStage(t, root)
	writeStaged(t, stage, "inside/f.txt", "INSIDE")
	writeStaged(t, stage, "a.txt", "A")

	if !symlinkUnsupported() {
		if err := stage.Symlink(mustParsePath(t, "lnk"), "inside/f.txt"); err != nil {
			t.Fatalf("Symlink lnk: %v", err)
		}
		if err := stage.Symlink(mustParsePath(t, "p"), "inside"); err != nil {
			t.Fatalf("Symlink p: %v", err)
		}
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("SECRET-OUTSIDE"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Stage.Symlink refuses an absolute outside target; place the link the
		// way an external writer could instead.
		if err := os.Symlink(outside, stageFilePath(dir, stage, "out")); err != nil {
			t.Fatalf("external symlink out: %v", err)
		}
		if err := stage.Symlink(mustParsePath(t, "dirlink"), "inside"); err != nil {
			t.Fatalf("Symlink dirlink: %v", err)
		}

		for _, raw := range []string{"lnk", "p/f.txt", "out/secret.txt", "dirlink"} {
			if _, err := stage.OpenRead(mustParsePath(t, raw)); !errors.Is(err, ErrPathChanged) {
				t.Fatalf("OpenRead(%q) = %v, want ErrPathChanged", raw, err)
			}
			if _, err := stage.OpenRead(mustParsePath(t, raw)); errors.Is(err, nil) {
				t.Fatalf("OpenRead(%q) succeeded", raw)
			}
		}
		for _, raw := range []string{"p/f.txt", "out/secret.txt"} {
			if _, err := stage.Inspect(mustParsePath(t, raw)); !errors.Is(err, ErrPathChanged) {
				t.Fatalf("Inspect(%q) = %v, want ErrPathChanged", raw, err)
			}
		}
		if info, err := stage.Inspect(mustParsePath(t, "lnk")); err != nil || info.Kind != OutputSymlink || info.LinkTarget != "inside/f.txt" {
			t.Fatalf("Inspect lnk = %+v, %v", info, err)
		}
		entries, err := stage.Entries(context.Background())
		if err != nil {
			t.Fatalf("Entries: %v", err)
		}
		for _, raw := range []string{"lnk", "p", "out", "dirlink"} {
			if e := findStageEntry(t, entries, raw); e.Kind != OutputSymlink {
				t.Fatalf("Entries %q = %+v, want symlink", raw, e)
			}
		}
		if e := findStageEntry(t, entries, "out"); e.LinkTarget != outside {
			t.Fatalf("Entries out LinkTarget = %q, want the stored absolute target %q", e.LinkTarget, outside)
		}
		for _, raw := range []string{"p/f.txt", "out/secret.txt", "dirlink/f.txt"} {
			for _, e := range entries {
				if e.Path.String() == raw {
					t.Fatalf("Entries descended a link: %q", raw)
				}
			}
		}
	}

	if symlinkUnsupported() {
		// Windows: try to place a reparse point the way an external writer
		// could, and skip only when this environment cannot create one.
		if err := os.Symlink("a.txt", stageFilePath(dir, stage, "winlink")); err != nil {
			t.Logf("Windows symlink creation unavailable, skipping reparse checks: %v", err)
		} else {
			if info, ierr := stage.Inspect(mustParsePath(t, "winlink")); ierr != nil || info.Kind != OutputOther || info.Size != 0 {
				t.Fatalf("Inspect winlink = %+v, %v; want OutputOther", info, ierr)
			}
			if _, oerr := stage.OpenRead(mustParsePath(t, "winlink")); !errors.Is(oerr, ErrPathChanged) {
				t.Fatalf("OpenRead winlink = %v, want ErrPathChanged", oerr)
			}
			if err := os.Symlink("inside", stageFilePath(dir, stage, "winplink")); err != nil {
				t.Logf("Windows directory symlink creation unavailable: %v", err)
			} else {
				if _, oerr := stage.OpenRead(mustParsePath(t, "winplink/f.txt")); !errors.Is(oerr, ErrPathChanged) {
					t.Fatalf("OpenRead winplink/f.txt = %v, want ErrPathChanged", oerr)
				}
				if _, ierr := stage.Inspect(mustParsePath(t, "winplink/f.txt")); !errors.Is(ierr, ErrPathChanged) {
					t.Fatalf("Inspect winplink/f.txt = %v, want ErrPathChanged", ierr)
				}
				entries, err := stage.Entries(context.Background())
				if err != nil {
					t.Fatalf("Entries: %v", err)
				}
				if e := findStageEntry(t, entries, "winplink"); e.Kind != OutputOther {
					t.Fatalf("Entries winplink = %+v, want OutputOther", e)
				}
				for _, e := range entries {
					if e.Path.String() == "winplink/f.txt" {
						t.Fatalf("Entries descended the Windows reparse point: %+v", e)
					}
				}
			}
		}
		// Wine's RemoveAll does not delete these reparse entries, so remove them
		// through the stage cleanup path before TempDir cleanup.
		if _, cerr := root.Cleanup(stage); cerr != nil {
			t.Logf("stage cleanup with reparse entries: %v", cerr)
		}
	}

	if runtime.GOOS != "windows" {
		fifo := stageFilePath(dir, stage, "fifo")
		if err := exec.Command("mkfifo", fifo).Run(); err != nil {
			t.Logf("mkfifo unavailable, skipping FIFO checks: %v", err)
		} else {
			info, ierr := stage.Inspect(mustParsePath(t, "fifo"))
			if ierr != nil || info.Kind != OutputOther || info.Size != 0 {
				t.Fatalf("Inspect fifo = %+v, %v", info, ierr)
			}
			_, oerr := openReadWithin(t, stage, mustParsePath(t, "fifo"), 3*time.Second)
			if !errors.Is(oerr, ErrPathChanged) {
				t.Fatalf("OpenRead fifo = %v, want ErrPathChanged", oerr)
			}
			if _, perr := openReadWithin(t, stage, mustParsePath(t, "fifo/x"), 3*time.Second); !errors.Is(perr, ErrPathChanged) {
				t.Fatalf("OpenRead fifo/x = %v, want ErrPathChanged", perr)
			}
			entries, err := stage.Entries(context.Background())
			if err != nil {
				t.Fatalf("Entries: %v", err)
			}
			if e := findStageEntry(t, entries, "fifo"); e.Kind != OutputOther || e.Size != 0 {
				t.Fatalf("Entries fifo = %+v", e)
			}
		}
	}
}

func TestStageReadSeekTruncate(t *testing.T) {
	root, dir := newRoot(t)
	stage := newStage(t, root)
	w := mustWriteStagedFile(t, stage, "rw.bin")
	if _, err := w.Write([]byte("abcdefghij")); err != nil {
		t.Fatalf("Write rw.bin: %v", err)
	}
	if pos, err := w.Seek(0, io.SeekStart); err != nil || pos != 0 {
		t.Fatalf("Seek rw.bin = %d, %v", pos, err)
	}
	if err := w.Truncate(4); err != nil {
		t.Fatalf("Truncate rw.bin: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close rw.bin: %v", err)
	}
	info, err := stage.Inspect(mustParsePath(t, "rw.bin"))
	if err != nil || info.Size != 4 {
		t.Fatalf("Inspect rw.bin = %+v, %v; want size 4", info, err)
	}
	if got := stageReadAll(t, stage, "rw.bin"); string(got) != "abcd" {
		t.Fatalf("ReadAll rw.bin = %q, want abcd", got)
	}

	f1, err := stage.OpenRead(mustParsePath(t, "rw.bin"))
	if err != nil {
		t.Fatalf("OpenRead rw.bin: %v", err)
	}
	if pos, serr := f1.Seek(2, io.SeekStart); serr != nil || pos != 2 {
		t.Fatalf("Seek rw.bin = %d, %v", pos, serr)
	}
	rest, rerr := io.ReadAll(f1)
	if rerr != nil || string(rest) != "cd" {
		t.Fatalf("Read after Seek(2) = %q, %v", rest, rerr)
	}
	if err := os.Truncate(stageFilePath(dir, stage, "rw.bin"), 2); err != nil {
		t.Fatalf("external truncate: %v", err)
	}
	if pos, serr := f1.Seek(0, io.SeekStart); serr != nil || pos != 0 {
		t.Fatalf("Seek(0) after truncate = %d, %v", pos, serr)
	}
	short, rerr := io.ReadAll(f1)
	if rerr != nil || string(short) != "ab" {
		t.Fatalf("Read after external truncate = %q, %v; want ab", short, rerr)
	}
	if f1.Size() != 4 {
		t.Fatalf("f1.Size() after external truncate = %d, want opened size 4", f1.Size())
	}
	if _, serr := f1.Seek(0, 42); serr == nil {
		t.Fatalf("Seek with invalid whence succeeded")
	}
	if err := f1.Close(); err != nil {
		t.Fatalf("Close f1: %v", err)
	}
	f2, err := stage.OpenRead(mustParsePath(t, "rw.bin"))
	if err != nil {
		t.Fatalf("OpenRead rw.bin again: %v", err)
	}
	if f2.Size() != 2 {
		t.Fatalf("f2.Size() = %d, want 2", f2.Size())
	}
	if err := f2.Close(); err != nil {
		t.Fatalf("Close f2: %v", err)
	}

	writeStaged(t, stage, "empty.txt", "")
	f3, err := stage.OpenRead(mustParsePath(t, "empty.txt"))
	if err != nil || f3.Size() != 0 {
		t.Fatalf("OpenRead empty.txt = %v, Size = %d", err, f3.Size())
	}
	if n, e := f3.Read(make([]byte, 4)); n != 0 || e != io.EOF {
		t.Fatalf("Read empty.txt = %d, %v; want 0, EOF", n, e)
	}
	if err := f3.Close(); err != nil {
		t.Fatalf("Close empty.txt: %v", err)
	}

	large := bytes.Repeat([]byte("0123456789abcdef"), 16*1024)
	wl := mustWriteStagedFile(t, stage, "large.bin")
	if _, err := wl.Write(large); err != nil {
		t.Fatalf("Write large.bin: %v", err)
	}
	if err := wl.Close(); err != nil {
		t.Fatalf("Close large.bin: %v", err)
	}
	if got := stageReadAll(t, stage, "large.bin"); !bytes.Equal(got, large) {
		t.Fatalf("ReadAll large.bin read %d bytes, want %d", len(got), len(large))
	}
}

func mustWriteStagedFile(t *testing.T, stage *Stage, raw string) *StageFile {
	t.Helper()
	f, err := stage.OpenWrite(mustParsePath(t, raw))
	if err != nil {
		t.Fatalf("OpenWrite(%q): %v", raw, err)
	}
	return f
}

func TestStageReadHandleSurvivesReplacement(t *testing.T) {
	root, dir := newRoot(t)
	stage := newStage(t, root)
	writeStaged(t, stage, "target.txt", "ORIGINAL-CONTENT")
	writeStaged(t, stage, "replacement.txt", "REPLACED-CONTENT")
	orig, err := stage.Inspect(mustParsePath(t, "target.txt"))
	if err != nil {
		t.Fatalf("Inspect target.txt: %v", err)
	}
	open, err := stage.OpenRead(mustParsePath(t, "target.txt"))
	if err != nil {
		t.Fatalf("OpenRead target.txt: %v", err)
	}
	// Rename the opened file aside instead of deleting it, so the replacement
	// does not depend on delete-pending rename behavior on Windows.
	if err := os.Rename(stageFilePath(dir, stage, "target.txt"), stageFilePath(dir, stage, "target-old.txt")); err != nil {
		t.Fatalf("move target aside: %v", err)
	}
	if err := os.Rename(stageFilePath(dir, stage, "replacement.txt"), stageFilePath(dir, stage, "target.txt")); err != nil {
		t.Fatalf("replace target: %v", err)
	}
	got, rerr := io.ReadAll(open)
	if rerr != nil || string(got) != "ORIGINAL-CONTENT" {
		t.Fatalf("opened handle after replacement = %q, %v; want original", got, rerr)
	}
	if err := open.Close(); err != nil {
		t.Fatalf("Close open: %v", err)
	}
	now, err := stage.Inspect(mustParsePath(t, "target.txt"))
	if err != nil {
		t.Fatalf("Inspect replaced target.txt: %v", err)
	}
	if now.Identity == orig.Identity || now.Size != int64(len("REPLACED-CONTENT")) {
		t.Fatalf("Inspect replaced target = %+v, want size %d and changed identity", now, len("REPLACED-CONTENT"))
	}
	if got := stageReadAll(t, stage, "target.txt"); string(got) != "REPLACED-CONTENT" {
		t.Fatalf("ReadAll replaced target = %q", got)
	}

	if !symlinkUnsupported() {
		writeStaged(t, stage, "victim.txt", "VICTIM")
		vopen, err := stage.OpenRead(mustParsePath(t, "victim.txt"))
		if err != nil {
			t.Fatalf("OpenRead victim.txt: %v", err)
		}
		if err := os.Remove(stageFilePath(dir, stage, "victim.txt")); err != nil {
			t.Fatalf("remove victim: %v", err)
		}
		if err := os.Symlink("target.txt", stageFilePath(dir, stage, "victim.txt")); err != nil {
			t.Fatalf("symlink victim: %v", err)
		}
		vgot, verr := io.ReadAll(vopen)
		if verr != nil || string(vgot) != "VICTIM" {
			t.Fatalf("opened victim handle after symlink replacement = %q, %v", vgot, verr)
		}
		if err := vopen.Close(); err != nil {
			t.Fatalf("Close vopen: %v", err)
		}
		if _, err := stage.OpenRead(mustParsePath(t, "victim.txt")); !errors.Is(err, ErrPathChanged) {
			t.Fatalf("OpenRead victim symlink = %v, want ErrPathChanged", err)
		}
		if info, err := stage.Inspect(mustParsePath(t, "victim.txt")); err != nil || info.Kind != OutputSymlink {
			t.Fatalf("Inspect victim symlink = %+v, %v", info, err)
		}

		writeStaged(t, stage, "pd/f.txt", "PARENT-ORIGINAL")
		popen, err := stage.OpenRead(mustParsePath(t, "pd/f.txt"))
		if err != nil {
			t.Fatalf("OpenRead pd/f.txt: %v", err)
		}
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "f.txt"), []byte("FOREIGN"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(stageFilePath(dir, stage, "pd"), stageFilePath(dir, stage, "pd-old")); err != nil {
			t.Fatalf("rename pd: %v", err)
		}
		if err := os.Symlink(outside, stageFilePath(dir, stage, "pd")); err != nil {
			t.Fatalf("symlink pd: %v", err)
		}
		pgot, perr := io.ReadAll(popen)
		if perr != nil || string(pgot) != "PARENT-ORIGINAL" {
			t.Fatalf("opened pd/f.txt handle after parent swap = %q, %v", pgot, perr)
		}
		if err := popen.Close(); err != nil {
			t.Fatalf("Close popen: %v", err)
		}
		if _, err := stage.OpenRead(mustParsePath(t, "pd/f.txt")); !errors.Is(err, ErrPathChanged) {
			t.Fatalf("OpenRead pd/f.txt after parent symlink = %v, want ErrPathChanged", err)
		}
		entries, err := stage.Entries(context.Background())
		if err != nil {
			t.Fatalf("Entries: %v", err)
		}
		if e := findStageEntry(t, entries, "pd"); e.Kind != OutputSymlink {
			t.Fatalf("Entries pd = %+v, want symlink", e)
		}
		if e := findStageEntry(t, entries, "pd-old/f.txt"); e.Kind != OutputFile || e.Size != int64(len("PARENT-ORIGINAL")) {
			t.Fatalf("Entries pd-old/f.txt = %+v", e)
		}
		for _, e := range entries {
			if e.Path.String() == "pd/f.txt" {
				t.Fatalf("Entries descended the swapped parent link: %+v", e)
			}
		}
	}
}

func TestStageReadFixedHandleWhenStageNameReplaced(t *testing.T) {
	root, dir := newRoot(t)
	stage := newStage(t, root)
	writeStaged(t, stage, "keep.txt", "KEEP")
	before, err := stage.Inspect(mustParsePath(t, "keep.txt"))
	if err != nil {
		t.Fatalf("Inspect keep.txt: %v", err)
	}
	stageDir := filepath.Join(dir, stage.name)
	movedDir := filepath.Join(dir, stage.name+"-moved")
	if err := os.Rename(stageDir, movedDir); err != nil {
		t.Logf("staging name replacement is not possible on this platform, skipping: %v", err)
		return
	}
	if err := os.Mkdir(stageDir, 0o700); err != nil {
		t.Fatalf("mkdir replacement stage: %v", err)
	}
	defer os.RemoveAll(movedDir)
	if err := os.WriteFile(filepath.Join(stageDir, "keep.txt"), []byte("FOREIGN"), 0o600); err != nil {
		t.Fatalf("write foreign keep.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stageDir, "only-new.txt"), []byte("NEW"), 0o600); err != nil {
		t.Fatalf("write foreign only-new.txt: %v", err)
	}
	if got := stageReadAll(t, stage, "keep.txt"); string(got) != "KEEP" {
		t.Fatalf("Read keep.txt through fixed stage handle = %q, want KEEP", got)
	}
	after, err := stage.Inspect(mustParsePath(t, "keep.txt"))
	if err != nil || after.Size != 4 || after.Identity != before.Identity {
		t.Fatalf("Inspect keep.txt after name swap = %+v, %v; want original identity %v", after, err, before.Identity)
	}
	if _, err := stage.OpenRead(mustParsePath(t, "only-new.txt")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("OpenRead only-new.txt through fixed handle = %v, want ErrNotFound", err)
	}
	entries, err := stage.Entries(context.Background())
	if err != nil {
		t.Fatalf("Entries: %v", err)
	}
	if got := stagePaths(entries); !slicesEqual(got, []string{"keep.txt"}) {
		t.Fatalf("Entries after name swap = %v, want [keep.txt]", got)
	}
	if _, err := root.Cleanup(stage); !errors.Is(err, ErrPathChanged) {
		t.Fatalf("Cleanup after stage name swap = %v, want ErrPathChanged", err)
	}
	if _, err := os.Stat(filepath.Join(stageDir, "keep.txt")); err != nil {
		t.Fatalf("foreign replacement stage was modified: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(stageDir, "keep.txt")); err != nil || string(data) != "FOREIGN" {
		t.Fatalf("foreign keep.txt = %q, %v; want FOREIGN", data, err)
	}
	if _, err := stage.OpenRead(mustParsePath(t, "keep.txt")); !errors.Is(err, ErrClosed) {
		t.Fatalf("OpenRead after failed Cleanup = %v, want ErrClosed", err)
	}
}

func TestStageReadAfterCommitCloseAndCleanup(t *testing.T) {
	root, _ := newRoot(t)
	stage := newStage(t, root)
	writeStaged(t, stage, "moved.txt", "MOVE")
	writeStaged(t, stage, "kept.txt", "KEEP")
	writeStaged(t, stage, "sub/f.txt", "SUB")
	mapping := []OutputMappingFile{
		mapFile(t, "moved.txt"),
		mapFile(t, "kept.txt"),
		mapFile(t, "sub/f.txt"),
	}
	if _, err := root.Commit(stage, mapping); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	for _, raw := range []string{"moved.txt", "kept.txt", "sub/f.txt"} {
		if _, err := stage.OpenRead(mustParsePath(t, raw)); !errors.Is(err, ErrNotFound) {
			t.Fatalf("OpenRead(%q) after Commit = %v, want ErrNotFound", raw, err)
		}
		if _, err := stage.Inspect(mustParsePath(t, raw)); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Inspect(%q) after Commit = %v, want ErrNotFound", raw, err)
		}
	}
	entries, err := stage.Entries(context.Background())
	if err != nil {
		t.Fatalf("Entries after Commit: %v", err)
	}
	if got := stagePaths(entries); !slicesEqual(got, []string{"sub"}) {
		t.Fatalf("Entries after Commit = %v, want the remaining staged directory [sub]", got)
	}
	if e := findStageEntry(t, entries, "sub"); e.Kind != OutputDir {
		t.Fatalf("Entries sub after Commit = %+v, want dir", e)
	}
	if _, err := root.Cleanup(stage); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := stage.OpenRead(mustParsePath(t, "moved.txt")); !errors.Is(err, ErrClosed) {
		t.Fatalf("OpenRead after Cleanup = %v, want ErrClosed", err)
	}
	if _, err := stage.Inspect(mustParsePath(t, "moved.txt")); !errors.Is(err, ErrClosed) {
		t.Fatalf("Inspect after Cleanup = %v, want ErrClosed", err)
	}
	if _, err := stage.Entries(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("Entries after Cleanup = %v, want ErrClosed", err)
	}

	root2, _ := newRoot(t)
	stage2 := newStage(t, root2)
	writeStaged(t, stage2, "x.txt", "X")
	if err := stage2.Close(); err != nil {
		t.Fatalf("Stage.Close: %v", err)
	}
	if err := stage2.Close(); err != nil {
		t.Fatalf("second Stage.Close: %v", err)
	}
	if _, err := stage2.OpenRead(mustParsePath(t, "x.txt")); !errors.Is(err, ErrClosed) {
		t.Fatalf("OpenRead after Stage.Close = %v, want ErrClosed", err)
	}
	if _, err := stage2.Inspect(mustParsePath(t, "x.txt")); !errors.Is(err, ErrClosed) {
		t.Fatalf("Inspect after Stage.Close = %v, want ErrClosed", err)
	}
	if _, err := stage2.Entries(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("Entries after Stage.Close = %v, want ErrClosed", err)
	}
}

func TestStageReadInheritedStage(t *testing.T) {
	root, _ := newRoot(t)
	stage := newStage(t, root)
	writeStaged(t, stage, "host.txt", "HOST")
	writeStaged(t, stage, "dir/x.txt", "X")
	file, err := stage.InheritHandle()
	if err != nil {
		t.Fatalf("InheritHandle: %v", err)
	}
	child, err := StageFromInheritedHandle(file.Fd(), stage.Identity())
	if cerr := file.Close(); cerr != nil {
		t.Fatalf("close inherited file wrapper: %v", cerr)
	}
	if err != nil {
		t.Fatalf("StageFromInheritedHandle: %v", err)
	}
	if got := stageReadAll(t, child, "host.txt"); string(got) != "HOST" {
		t.Fatalf("child Read host.txt = %q", got)
	}
	entries, err := child.Entries(context.Background())
	if err != nil {
		t.Fatalf("child Entries: %v", err)
	}
	if got := stagePaths(entries); !slicesEqual(got, []string{"dir", "dir/x.txt", "host.txt"}) {
		t.Fatalf("child Entries = %v", got)
	}
	cw := mustWriteStagedFile(t, child, "child.txt")
	if _, err := cw.Write([]byte("CHILD")); err != nil {
		t.Fatalf("child Write: %v", err)
	}
	if err := cw.Close(); err != nil {
		t.Fatalf("child Close: %v", err)
	}
	if err := child.Close(); err != nil {
		t.Fatalf("child Stage.Close: %v", err)
	}
	if got := stageReadAll(t, stage, "child.txt"); string(got) != "CHILD" {
		t.Fatalf("original Read child.txt = %q", got)
	}
	if got := stageReadAll(t, stage, "host.txt"); string(got) != "HOST" {
		t.Fatalf("original Read host.txt = %q", got)
	}
	rf, err := stage.OpenRead(mustParsePath(t, "host.txt"))
	if err != nil {
		t.Fatalf("OpenRead host.txt: %v", err)
	}
	if err := rf.Close(); err != nil {
		t.Fatalf("Close StageReadFile: %v", err)
	}
	if err := stage.Mkdir(mustParsePath(t, "after")); err != nil {
		t.Fatalf("Stage.Mkdir after closing a read handle: %v", err)
	}
}

func TestStageReadFilenameCase(t *testing.T) {
	root, _ := newRoot(t)
	stage := newStage(t, root)
	writeStaged(t, stage, "CaseName.txt", "case")
	writeStaged(t, stage, "Dir/Inner.txt", "inner")
	entries, err := stage.Entries(context.Background())
	if err != nil {
		t.Fatalf("Entries: %v", err)
	}
	if got := stagePaths(entries); !slicesEqual(got, []string{"CaseName.txt", "Dir", "Dir/Inner.txt"}) {
		t.Fatalf("Entries = %v, want exact staged names", got)
	}
	exact, err := stage.Inspect(mustParsePath(t, "CaseName.txt"))
	if err != nil {
		t.Fatalf("Inspect exact: %v", err)
	}
	lower, lerr := stage.Inspect(mustParsePath(t, "casename.txt"))
	if lerr == nil {
		if lower.Identity != exact.Identity || lower.Path.String() != "casename.txt" {
			t.Fatalf("case-insensitive Inspect = %+v, exact identity %v", lower, exact.Identity)
		}
		if got := stageReadAll(t, stage, "casename.txt"); string(got) != "case" {
			t.Fatalf("Read casename.txt = %q", got)
		}
		if got := stageReadAll(t, stage, "dir/inner.txt"); string(got) != "inner" {
			t.Fatalf("Read dir/inner.txt = %q", got)
		}
		if _, err := stage.OpenRead(mustParsePath(t, "DIR/inner.txt")); err != nil {
			t.Fatalf("OpenRead DIR/inner.txt on case-insensitive FS: %v", err)
		}
	} else {
		if !errors.Is(lerr, ErrNotFound) {
			t.Fatalf("Inspect casename.txt = %v, want ErrNotFound on a case-sensitive FS", lerr)
		}
		if _, err := stage.OpenRead(mustParsePath(t, "casename.txt")); !errors.Is(err, ErrNotFound) {
			t.Fatalf("OpenRead casename.txt = %v, want ErrNotFound", err)
		}
	}
	if got := stageReadAll(t, stage, "CaseName.txt"); string(got) != "case" {
		t.Fatalf("Read CaseName.txt = %q", got)
	}
}

func TestStageReadEntriesRejectsInvalidNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a colon is not a legal Windows file name")
	}
	root, dir := newRoot(t)
	stage := newStage(t, root)
	writeStaged(t, stage, "ok.txt", "OK")
	if err := os.WriteFile(filepath.Join(dir, stage.name, "bad:name.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write invalid staged name: %v", err)
	}
	if _, err := stage.Entries(context.Background()); !errors.Is(err, ErrStageMismatch) {
		t.Fatalf("Entries with invalid staged name = %v, want ErrStageMismatch", err)
	}
	if err := os.Remove(filepath.Join(dir, stage.name, "bad:name.txt")); err != nil {
		t.Fatalf("remove invalid name: %v", err)
	}
	if _, err := stage.Entries(context.Background()); err != nil {
		t.Fatalf("Entries after removing invalid name: %v", err)
	}
}
