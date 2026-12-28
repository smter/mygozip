package fileops_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"mygozip/internal/fileops"
	"mygozip/internal/safefs"
)

func TestCopyUnsafeLinksRefused(t *testing.T) {
	base := t.TempDir()
	outside := filepath.Join(base, "outside")
	outsideFile := filepath.Join(outside, "secret.txt")
	writeText(t, outsideFile, "SECRET")
	outsideDir := filepath.Join(base, "outside-dir")
	writeText(t, filepath.Join(outsideDir, "inside.txt"), "OUTSIDE-DIR")
	svc := newService(nil)

	cases := []struct {
		name  string
		build func(t *testing.T, tree string)
	}{
		{"escaping relative link", func(t *testing.T, tree string) {
			mustSymlink(t, "../../outside/secret.txt", filepath.Join(tree, "esc"))
		}},
		{"escaping relative dir link", func(t *testing.T, tree string) {
			mustSymlink(t, "../../outside-dir", filepath.Join(tree, "dirlink"))
		}},
		{"absolute link", func(t *testing.T, tree string) {
			mustSymlink(t, outsideFile, filepath.Join(tree, "abs"))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "target")
			if err := os.MkdirAll(target, 0o755); err != nil {
				t.Fatal(err)
			}
			tree := filepath.Join(base, "src-"+tc.name, "payload")
			writeText(t, filepath.Join(tree, "data.txt"), "data")
			tc.build(t, tree)
			for _, op := range []fileops.Op{fileops.OpCopy, fileops.OpMove} {
				err := planErr(t, svc, fileops.Request{Op: op, Sources: []string{tree}, TargetDir: target})
				if !errors.Is(err, fileops.ErrUnsafeLink) {
					t.Fatalf("%s %s: err = %v, want ErrUnsafeLink", op, tc.name, err)
				}
				mustNotExist(t, filepath.Join(target, "payload"))
				assertNoStaging(t, target)
				mustExist(t, filepath.Join(tree, "data.txt"))
				mustFile(t, outsideFile, "SECRET")
				mustFile(t, filepath.Join(outsideDir, "inside.txt"), "OUTSIDE-DIR")
			}
		})
	}

	// A top-level safe relative link copies as a link, without following.
	target := filepath.Join(t.TempDir(), "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	srcLink := filepath.Join(base, "srclinks", "link")
	if err := os.MkdirAll(filepath.Dir(srcLink), 0o755); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, "data.txt", srcLink)
	p := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{srcLink}, TargetDir: target})
	c := confirmOK(t, p)
	if runtime.GOOS == "windows" {
		// safefs does not create symbolic links on Windows; the run must report
		// an explicit unsupported error and leave source/target untouched.
		res, rerr := svc.Run(context.Background(), p, c, fileops.RunOptions{})
		if !errors.Is(rerr, fileops.ErrUnsupported) {
			t.Fatalf("Windows safe link copy err = %v, want ErrUnsupported", rerr)
		}
		expectStatus(t, res, 0, fileops.StatusFailed)
		mustNotExist(t, filepath.Join(target, "link"))
		assertNoStaging(t, target)
	} else {
		res := runOK(t, svc, p, c, fileops.RunOptions{})
		expectStatus(t, res, 0, fileops.StatusDone)
		if res.Items[0].Published.Links != 1 || res.Items[0].Published.Files != 0 {
			t.Fatalf("safe top-level link published = %+v", res.Items[0].Published)
		}
		got, err := os.Readlink(filepath.Join(target, "link"))
		if err != nil || got != "data.txt" {
			t.Fatalf("copied link target = %q, err=%v, want data.txt", got, err)
		}
	}
	if info, err := os.Lstat(srcLink); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("source link changed: info=%v err=%v", info, err)
	}

	// Top-level escaping relative link is refused.
	escLink := filepath.Join(base, "srclinks2", "esc")
	if err := os.MkdirAll(filepath.Dir(escLink), 0o755); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, "../outside/secret.txt", escLink)
	err := planErr(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{escLink}, TargetDir: target})
	if !errors.Is(err, fileops.ErrUnsafeLink) {
		t.Fatalf("top-level escaping link err = %v, want ErrUnsafeLink", err)
	}
	mustNotExist(t, filepath.Join(target, "esc"))
	mustFile(t, outsideFile, "SECRET")

	// Renaming a safe relative link works; renaming an absolute link is refused.
	dir := filepath.Join(base, "rename-links")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeText(t, filepath.Join(dir, "data.txt"), "link-data")
	safeLink := filepath.Join(dir, "link")
	mustSymlink(t, "data.txt", safeLink)
	p = planOK(t, svc, fileops.Request{Op: fileops.OpRename, Sources: []string{safeLink}, Name: "link2"})
	if runtime.GOOS == "windows" {
		res, rerr := svc.Run(context.Background(), p, confirmOK(t, p), fileops.RunOptions{})
		if !errors.Is(rerr, fileops.ErrUnsupported) {
			t.Fatalf("Windows link rename err = %v, want ErrUnsupported", rerr)
		}
		expectStatus(t, res, 0, fileops.StatusFailed)
		mustExist(t, safeLink)
		mustNotExist(t, filepath.Join(dir, "link2"))
	} else {
		res := runOK(t, svc, p, confirmOK(t, p), fileops.RunOptions{})
		expectStatus(t, res, 0, fileops.StatusDone)
		got, rerr := os.Readlink(filepath.Join(dir, "link2"))
		if rerr != nil || got != "data.txt" {
			t.Fatalf("renamed link target = %q, err=%v", got, rerr)
		}
		mustNotExist(t, safeLink)
	}
	mustFile(t, filepath.Join(dir, "data.txt"), "link-data")

	absLink := filepath.Join(dir, "abs-link")
	mustSymlink(t, outsideFile, absLink)
	err = planErr(t, svc, fileops.Request{Op: fileops.OpRename, Sources: []string{absLink}, Name: "abs-link2"})
	if !errors.Is(err, fileops.ErrUnsafeLink) {
		t.Fatalf("rename absolute link err = %v, want ErrUnsafeLink", err)
	}
	mustExist(t, absLink)
	mustNotExist(t, filepath.Join(dir, "abs-link2"))
	mustFile(t, outsideFile, "SECRET")
}

func TestDeleteAndTrashSymlinkNeverFollow(t *testing.T) {
	base := t.TempDir()
	outside := filepath.Join(base, "outside")
	outsideFile := filepath.Join(outside, "secret.txt")
	writeText(t, outsideFile, "SECRET")
	outsideDir := filepath.Join(base, "outside-dir")
	writeText(t, filepath.Join(outsideDir, "inside.txt"), "OUTSIDE-DIR")
	svc := newService(nil)

	t.Run("permanent delete link only", func(t *testing.T) {
		dir := filepath.Join(base, "del1")
		_ = os.MkdirAll(dir, 0o755)
		link := filepath.Join(dir, "link")
		mustSymlink(t, outsideFile, link)
		p := planOK(t, svc, fileops.Request{Op: fileops.OpDeletePermanent, Sources: []string{link}})
		items := p.Items()
		if len(items) != 1 || items[0].Kind != safefs.OutputSymlink || items[0].Entries != 1 {
			t.Fatalf("delete link plan = %+v", items)
		}
		res := runOK(t, svc, p, confirmOK(t, p), fileops.RunOptions{})
		expectStatus(t, res, 0, fileops.StatusDone)
		if res.Items[0].Removed.Links != 1 || res.Items[0].Removed.Files != 0 {
			t.Fatalf("delete link removed = %+v", res.Items[0].Removed)
		}
		mustNotExist(t, link)
		mustDir(t, dir)
		mustFile(t, outsideFile, "SECRET")
		assertNoStaging(t, dir)
	})

	t.Run("permanent delete tree with external links", func(t *testing.T) {
		dir := filepath.Join(base, "del2")
		tree := filepath.Join(dir, "tree")
		writeText(t, filepath.Join(tree, "a.txt"), "a")
		_ = os.MkdirAll(filepath.Join(tree, "sub"), 0o755)
		mustSymlink(t, outsideFile, filepath.Join(tree, "filelink"))
		mustSymlink(t, outsideDir, filepath.Join(tree, "dirlink"))
		p := planOK(t, svc, fileops.Request{Op: fileops.OpDeletePermanent, Sources: []string{tree}})
		res := runOK(t, svc, p, confirmOK(t, p), fileops.RunOptions{})
		expectStatus(t, res, 0, fileops.StatusDone)
		got := res.Items[0].Removed
		if got.Files != 1 || got.Links != 2 || got.Dirs != 2 {
			t.Fatalf("delete tree removed = %+v, want files=1 links=2 dirs=2", got)
		}
		mustNotExist(t, tree)
		mustFile(t, outsideFile, "SECRET")
		mustFile(t, filepath.Join(outsideDir, "inside.txt"), "OUTSIDE-DIR")
		if entries, err := os.ReadDir(outsideDir); err != nil || len(entries) != 1 {
			t.Fatalf("outside dir changed: entries=%v err=%v", entries, err)
		}
		assertNoStaging(t, dir)
	})

	t.Run("trash link only", func(t *testing.T) {
		dir := filepath.Join(base, "trash1")
		_ = os.MkdirAll(dir, 0o755)
		link := filepath.Join(dir, "link")
		mustSymlink(t, outsideFile, link)
		trash := newFakeTrash(t)
		fsvc := newService(trash)
		p := planOK(t, fsvc, fileops.Request{Op: fileops.OpTrash, Sources: []string{link}})
		res := runOK(t, fsvc, p, confirmOK(t, p), fileops.RunOptions{})
		expectStatus(t, res, 0, fileops.StatusDone)
		mustNotExist(t, link)
		moved := trash.movedTo(link)
		if moved == "" {
			t.Fatalf("fake trash did not move link; calls=%v", trash.callList())
		}
		got, err := os.Readlink(moved)
		if err != nil || got != outsideFile {
			t.Fatalf("moved link target = %q err=%v, want %q", got, err, outsideFile)
		}
		mustFile(t, outsideFile, "SECRET")
		mustDir(t, dir)
	})
}

func TestTargetAndSourceLinksDoNotEscape(t *testing.T) {
	base := t.TempDir()
	svc := newService(nil)

	t.Run("target directory symlink rejected", func(t *testing.T) {
		real := filepath.Join(base, "real-target")
		_ = os.MkdirAll(real, 0o755)
		link := filepath.Join(base, "target-link")
		mustSymlink(t, real, link)
		defer os.Remove(link)
		src := filepath.Join(base, "src-t", "f.txt")
		writeText(t, src, "x")
		err := planErr(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: link})
		if err == nil {
			t.Fatal("symlink target dir accepted")
		}
		if entries, _ := os.ReadDir(real); len(entries) != 0 {
			t.Fatalf("write through symlink target dir: %v", entries)
		}
		mustFile(t, src, "x")
	})

	t.Run("target directory swapped to symlink after plan", func(t *testing.T) {
		root := filepath.Join(base, "swap1")
		target := filepath.Join(root, "target")
		_ = os.MkdirAll(target, 0o755)
		src := filepath.Join(root, "src", "f.txt")
		writeText(t, src, "x")
		p := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: target})
		c := confirmOK(t, p)
		old := filepath.Join(root, "old-target")
		if err := os.Rename(target, old); err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(root, "outside")
		_ = os.MkdirAll(outside, 0o755)
		mustSymlink(t, outside, target)
		defer os.Remove(target)
		res, err := svc.Run(context.Background(), p, c, fileops.RunOptions{})
		if !errors.Is(err, fileops.ErrPlanStale) {
			t.Fatalf("target swapped to symlink err = %v, want ErrPlanStale", err)
		}
		if len(res.Items) != 0 {
			t.Fatalf("swapped target returned items: %+v", res.Items)
		}
		if entries, _ := os.ReadDir(outside); len(entries) != 0 {
			t.Fatalf("wrote into symlink target outside: %v", entries)
		}
		if entries, _ := os.ReadDir(old); len(entries) != 0 {
			t.Fatalf("wrote into old target: %v", entries)
		}
	})

	t.Run("source parent swapped to symlink keeps outside intact", func(t *testing.T) {
		root := filepath.Join(base, "swap2")
		work := filepath.Join(root, "work")
		_ = os.MkdirAll(work, 0o755)
		victim := filepath.Join(work, "victim.txt")
		writeText(t, victim, "ORIGINAL")
		outside := filepath.Join(root, "outside")
		outsideVictim := filepath.Join(outside, "victim.txt")
		writeText(t, outsideVictim, "OUTSIDE")
		target := filepath.Join(root, "target")
		_ = os.MkdirAll(target, 0o755)

		for _, req := range []fileops.Request{
			{Op: fileops.OpDeletePermanent, Sources: []string{victim}},
			{Op: fileops.OpCopy, Sources: []string{victim}, TargetDir: target},
			{Op: fileops.OpTrash, Sources: []string{victim}},
		} {
			trash := newFakeTrash(t)
			svc2 := newService(trash)
			p := planOK(t, svc2, req)
			c := confirmOK(t, p)
			oldWork := filepath.Join(root, "old-work-"+req.Op.String())
			if err := os.Rename(work, oldWork); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(outside, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, work); err != nil {
				t.Fatal(err)
			}
			res, err := svc2.Run(context.Background(), p, c, fileops.RunOptions{})
			if !errors.Is(err, fileops.ErrPlanStale) {
				t.Fatalf("%s with symlinked parent err = %v, want ErrPlanStale", req.Op, err)
			}
			if len(res.Items) != 0 {
				t.Fatalf("%s with symlinked parent returned items: %+v", req.Op, res.Items)
			}
			mustFile(t, outsideVictim, "OUTSIDE")
			mustFile(t, filepath.Join(oldWork, "victim.txt"), "ORIGINAL")
			if calls := trash.callList(); len(calls) != 0 {
				t.Fatalf("%s reached trash adapter: %v", req.Op, calls)
			}
			mustNotExist(t, filepath.Join(target, "victim.txt"))
			if err := os.Remove(work); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(oldWork, work); err != nil {
				t.Fatal(err)
			}
		}
		assertNoStaging(t, target)
	})

	t.Run("source entry replaced by symlink is not followed", func(t *testing.T) {
		root := filepath.Join(base, "swap3")
		work := filepath.Join(root, "work")
		outsideDir := filepath.Join(root, "outside-dir")
		writeText(t, filepath.Join(outsideDir, "inside.txt"), "OUTSIDE")
		writeText(t, filepath.Join(work, "tree", "a.txt"), "a")
		writeText(t, filepath.Join(work, "file.txt"), "file")
		target := filepath.Join(root, "target")
		_ = os.MkdirAll(target, 0o755)

		// A directory source replaced by a symlink to an outside directory.
		tree := filepath.Join(work, "tree")
		p := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{tree}, TargetDir: target})
		c := confirmOK(t, p)
		oldTree := filepath.Join(root, "old-tree")
		if err := os.Rename(tree, oldTree); err != nil {
			t.Fatal(err)
		}
		mustSymlink(t, outsideDir, tree)
		_, err := svc.Run(context.Background(), p, c, fileops.RunOptions{})
		if !errors.Is(err, fileops.ErrSourceChanged) {
			t.Fatalf("symlinked source dir err = %v, want ErrSourceChanged", err)
		}
		mustNotExist(t, filepath.Join(target, "tree"))
		mustFile(t, filepath.Join(outsideDir, "inside.txt"), "OUTSIDE")
		mustFile(t, filepath.Join(oldTree, "a.txt"), "a")
		if err := os.Remove(tree); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(oldTree, tree); err != nil {
			t.Fatal(err)
		}

		// A file source replaced by a symlink to an outside file.
		outsideFile := filepath.Join(root, "outside-file.txt")
		writeText(t, outsideFile, "OUTSIDE-FILE")
		file := filepath.Join(work, "file.txt")
		p = planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{file}, TargetDir: target})
		c = confirmOK(t, p)
		oldFile := filepath.Join(root, "old-file.txt")
		if err := os.Rename(file, oldFile); err != nil {
			t.Fatal(err)
		}
		mustSymlink(t, outsideFile, file)
		_, err = svc.Run(context.Background(), p, c, fileops.RunOptions{})
		if !errors.Is(err, fileops.ErrSourceChanged) {
			t.Fatalf("symlinked source file err = %v, want ErrSourceChanged", err)
		}
		mustNotExist(t, filepath.Join(target, "file.txt"))
		mustFile(t, outsideFile, "OUTSIDE-FILE")
		mustFile(t, oldFile, "file")
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(oldFile, file); err != nil {
			t.Fatal(err)
		}

		// A permanent delete must not follow a swapped-in symlink.
		p = planOK(t, svc, fileops.Request{Op: fileops.OpDeletePermanent, Sources: []string{file}})
		c = confirmOK(t, p)
		if err := os.Rename(file, oldFile); err != nil {
			t.Fatal(err)
		}
		mustSymlink(t, outsideFile, file)
		_, err = svc.Run(context.Background(), p, c, fileops.RunOptions{})
		if !errors.Is(err, fileops.ErrSourceChanged) {
			t.Fatalf("delete with swapped symlink err = %v, want ErrSourceChanged", err)
		}
		mustFile(t, outsideFile, "OUTSIDE-FILE")
		mustExist(t, file)
		info, lerr := os.Lstat(file)
		if lerr != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("swapped symlink was removed/replaced: info=%v err=%v", info, lerr)
		}
		mustFile(t, oldFile, "file")
		assertNoStaging(t, target)
	})
}
