package fileops_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mygozip/internal/fileops"
	"mygozip/internal/safefs"
)

func TestTrashAdapterSuccessAndConfirm(t *testing.T) {
	base := t.TempDir()
	trash := newFakeTrash(t)
	svc := newService(trash)

	// Explicit confirmation is required for trash and the adapter is not called.
	src := filepath.Join(base, "src", "f.txt")
	writeText(t, src, "trash-me")
	p := planOK(t, svc, fileops.Request{Op: fileops.OpTrash, Sources: []string{src}})
	items := p.Items()
	if len(items) != 1 || items[0].Kind != safefs.OutputFile || items[0].Entries != 1 || items[0].Bytes != 8 || items[0].Target != "" {
		t.Fatalf("trash plan = %+v", items)
	}
	res, err := svc.Run(context.Background(), p, fileops.Confirmation{}, fileops.RunOptions{})
	if !errors.Is(err, fileops.ErrConfirmationRequired) {
		t.Fatalf("trash zero confirmation err = %v, want ErrConfirmationRequired", err)
	}
	mustFile(t, src, "trash-me")
	if calls := trash.callList(); len(calls) != 0 {
		t.Fatalf("trash adapter called without confirmation: %v", calls)
	}

	res = runOK(t, svc, p, confirmOK(t, p), fileops.RunOptions{})
	expectStatus(t, res, 0, fileops.StatusDone)
	if res.Items[0].Removed.Files != 1 || res.Items[0].Published != (fileops.Published{}) || len(res.Items[0].Leftovers) != 0 {
		t.Fatalf("trash item = %+v", res.Items[0])
	}
	mustNotExist(t, src)
	if calls := trash.callList(); len(calls) != 1 || calls[0] != src {
		t.Fatalf("trash calls = %v, want [%s]", calls, src)
	}
	moved := trash.movedTo(src)
	if moved == "" {
		t.Fatalf("fake trash did not move file")
	}
	mustFile(t, moved, "trash-me")
	assertNoStaging(t, filepath.Dir(src))
	assertNoStaging(t, trash.bucket)

	// Trash a tree; counts describe the subtree and the moved bucket holds it.
	srcTree := filepath.Join(base, "src2", "tree")
	writeText(t, filepath.Join(srcTree, "a.txt"), "a")
	writeText(t, filepath.Join(srcTree, "sub", "b.bin"), string(bytesPattern(5000)))
	_ = os.MkdirAll(filepath.Join(srcTree, "empty"), 0o755)
	want := treeState(t, srcTree)
	wantF, wantD, wantL := countTree(want)
	wantBytes := treeBytes(t, srcTree)
	p = planOK(t, svc, fileops.Request{Op: fileops.OpTrash, Sources: []string{srcTree}})
	items = p.Items()
	if len(items) != 1 || items[0].Entries != 1+len(want) || items[0].Bytes != wantBytes {
		t.Fatalf("trash tree plan = %+v; want entries=%d bytes=%d", items, 1+len(want), wantBytes)
	}
	res = runOK(t, svc, p, confirmOK(t, p), fileops.RunOptions{})
	expectStatus(t, res, 0, fileops.StatusDone)
	gotR := res.Items[0].Removed
	if gotR.Files != wantF || gotR.Dirs != wantD+1 || gotR.Links != wantL {
		t.Fatalf("trash tree removed = %+v, want files=%d dirs=%d links=%d", gotR, wantF, wantD+1, wantL)
	}
	mustNotExist(t, srcTree)
	movedTree := trash.movedTo(srcTree)
	if movedTree == "" {
		t.Fatalf("fake trash did not move tree; calls=%v", trash.callList())
	}
	sameTree(t, treeState(t, movedTree), want, "trashed tree bucket")
	assertNoStaging(t, filepath.Dir(srcTree))
}

func TestTrashFailuresDoNotFallBackToPermanentDelete(t *testing.T) {
	base := t.TempDir()

	t.Run("adapter error keeps source", func(t *testing.T) {
		trash := newFakeTrash(t)
		trash.err = errors.New("recycle bin unavailable")
		svc := newService(trash)
		src := filepath.Join(base, "err", "keep.txt")
		writeText(t, src, "keep")
		p := planOK(t, svc, fileops.Request{Op: fileops.OpTrash, Sources: []string{src}})
		res, err := svc.Run(context.Background(), p, confirmOK(t, p), fileops.RunOptions{})
		if !errors.Is(err, fileops.ErrTrashFailed) {
			t.Fatalf("adapter error err = %v, want ErrTrashFailed", err)
		}
		expectStatus(t, res, 0, fileops.StatusFailed)
		mustFile(t, src, "keep")
		if entries, _ := os.ReadDir(filepath.Dir(src)); len(entries) != 1 {
			t.Fatalf("source parent changed after failed trash: %v", entries)
		}
		if calls := trash.callList(); len(calls) != 1 {
			t.Fatalf("trash calls = %v", calls)
		}
		assertNoStaging(t, filepath.Dir(src))
	})

	t.Run("adapter lies and source remains", func(t *testing.T) {
		trash := newFakeTrash(t)
		trash.lie = true
		svc := newService(trash)
		src := filepath.Join(base, "lie", "keep.txt")
		writeText(t, src, "keep")
		p := planOK(t, svc, fileops.Request{Op: fileops.OpTrash, Sources: []string{src}})
		res, err := svc.Run(context.Background(), p, confirmOK(t, p), fileops.RunOptions{})
		if !errors.Is(err, fileops.ErrTrashFailed) {
			t.Fatalf("lying adapter err = %v, want ErrTrashFailed", err)
		}
		expectStatus(t, res, 0, fileops.StatusFailed)
		mustFile(t, src, "keep")
		assertNoStaging(t, filepath.Dir(src))
	})

	t.Run("second item fails after first trashed", func(t *testing.T) {
		trash := newFakeTrash(t)
		svc := newService(trash)
		a := filepath.Join(base, "multi", "a.txt")
		b := filepath.Join(base, "multi", "b.txt")
		writeText(t, a, "a")
		writeText(t, b, "b")
		trash.errFor[b] = errors.New("volume has no recycle bin")
		p := planOK(t, svc, fileops.Request{Op: fileops.OpTrash, Sources: []string{a, b}})
		c := confirmOK(t, p)
		res, err := svc.Run(context.Background(), p, c, fileops.RunOptions{})
		if !errors.Is(err, fileops.ErrTrashFailed) {
			t.Fatalf("partial trash err = %v, want ErrTrashFailed", err)
		}
		if res.Canceled {
			t.Fatal("partial trash reported canceled")
		}
		if len(res.Items) != 2 {
			t.Fatalf("items = %+v", res.Items)
		}
		expectStatus(t, res, 0, fileops.StatusDone)
		expectStatus(t, res, 1, fileops.StatusFailed)
		mustNotExist(t, a)
		mustFile(t, b, "b")
		movedA := trash.movedTo(a)
		if movedA == "" {
			t.Fatal("first item was not moved")
		}
		mustFile(t, movedA, "a")
		if len(trash.callList()) != 2 {
			t.Fatalf("trash calls = %v", trash.callList())
		}
		assertNoStaging(t, filepath.Dir(a))
	})
}

func TestTrashCancelBetweenItems(t *testing.T) {
	base := t.TempDir()
	trash := newFakeTrash(t)
	svc := newService(trash)
	a := filepath.Join(base, "src", "a.txt")
	b := filepath.Join(base, "src", "b.txt")
	writeText(t, a, "a")
	writeText(t, b, "b")
	p := planOK(t, svc, fileops.Request{Op: fileops.OpTrash, Sources: []string{a, b}})
	c := confirmOK(t, p)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res, err := svc.Run(ctx, p, c, fileops.RunOptions{Progress: func(pr fileops.Progress) {
		if pr.ItemIndex == 0 && pr.Phase == fileops.PhaseDone {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled trash err = %v, want context.Canceled", err)
	}
	if !res.Canceled || len(res.Items) != 2 {
		t.Fatalf("canceled trash result = %+v", res)
	}
	expectStatus(t, res, 0, fileops.StatusDone)
	expectStatus(t, res, 1, fileops.StatusCanceled)
	mustNotExist(t, a)
	mustFile(t, b, "b")
	if calls := trash.callList(); len(calls) != 1 || calls[0] != a {
		t.Fatalf("trash calls = %v, want only %s", calls, a)
	}
}

func TestPermanentDeleteTreeAndSafety(t *testing.T) {
	base := t.TempDir()
	svc := newService(nil)

	t.Run("confirm required", func(t *testing.T) {
		src := filepath.Join(base, "confirm", "f.txt")
		writeText(t, src, "keep")
		p := planOK(t, svc, fileops.Request{Op: fileops.OpDeletePermanent, Sources: []string{src}})
		res, err := svc.Run(context.Background(), p, fileops.Confirmation{}, fileops.RunOptions{})
		if !errors.Is(err, fileops.ErrConfirmationRequired) {
			t.Fatalf("delete zero confirmation err = %v", err)
		}
		if len(res.Items) != 0 {
			t.Fatalf("zero confirmation returned items: %+v", res.Items)
		}
		mustFile(t, src, "keep")
	})

	t.Run("delete tree with nested dirs and file", func(t *testing.T) {
		root := filepath.Join(base, "del", "tree")
		writeText(t, filepath.Join(root, "a.txt"), "a")
		writeText(t, filepath.Join(root, "sub", "b.bin"), string(bytesPattern(9000)))
		_ = os.MkdirAll(filepath.Join(root, "empty"), 0o755)
		parent := filepath.Dir(root)
		p := planOK(t, svc, fileops.Request{Op: fileops.OpDeletePermanent, Sources: []string{root}})
		items := p.Items()
		if len(items) != 1 || items[0].Kind != safefs.OutputDir || items[0].Entries != 5 || items[0].Bytes != 9001 {
			t.Fatalf("delete tree plan = %+v", items)
		}
		res := runOK(t, svc, p, confirmOK(t, p), fileops.RunOptions{})
		expectStatus(t, res, 0, fileops.StatusDone)
		got := res.Items[0].Removed
		if got.Files != 2 || got.Dirs != 3 || got.Links != 0 || got.Other != 0 {
			t.Fatalf("delete tree removed = %+v, want files=2 dirs=3", got)
		}
		mustNotExist(t, root)
		mustDir(t, parent)
		assertNoStaging(t, parent)
	})

	t.Run("source change before run aborts delete", func(t *testing.T) {
		root := filepath.Join(base, "stale", "tree")
		writeText(t, filepath.Join(root, "a.txt"), "a")
		file := filepath.Join(root, "b.txt")
		writeText(t, file, "b")
		p := planOK(t, svc, fileops.Request{Op: fileops.OpDeletePermanent, Sources: []string{root}})
		c := confirmOK(t, p)
		writeText(t, file, "b-modified")
		res, err := svc.Run(context.Background(), p, c, fileops.RunOptions{})
		if !errors.Is(err, fileops.ErrSourceChanged) {
			t.Fatalf("modified source delete err = %v, want ErrSourceChanged", err)
		}
		if len(res.Items) != 0 {
			t.Fatalf("stale preflight returned items: %+v", res.Items)
		}
		mustFile(t, filepath.Join(root, "a.txt"), "a")
		mustFile(t, file, "b-modified")
		assertNoStaging(t, filepath.Dir(root))

		p2 := planOK(t, svc, fileops.Request{Op: fileops.OpDeletePermanent, Sources: []string{root}})
		c2 := confirmOK(t, p2)
		writeText(t, filepath.Join(root, "late.txt"), "late")
		res, err = svc.Run(context.Background(), p2, c2, fileops.RunOptions{})
		if !errors.Is(err, fileops.ErrSourceChanged) {
			t.Fatalf("added source delete err = %v, want ErrSourceChanged", err)
		}
		mustFile(t, filepath.Join(root, "late.txt"), "late")
		mustFile(t, filepath.Join(root, "a.txt"), "a")
	})

	t.Run("change during delete reports partial leftovers", func(t *testing.T) {
		root := filepath.Join(base, "mid", "tree")
		a := filepath.Join(root, "a.txt")
		b := filepath.Join(root, "b.txt")
		writeText(t, a, "a")
		writeText(t, b, "b")
		p := planOK(t, svc, fileops.Request{Op: fileops.OpDeletePermanent, Sources: []string{root}})
		c := confirmOK(t, p)
		changed := false
		res, err := svc.Run(context.Background(), p, c, fileops.RunOptions{Progress: func(pr fileops.Progress) {
			if pr.Phase == fileops.PhaseRemove && !changed {
				changed = true
				_ = os.WriteFile(a, []byte("a-changed"), 0o644)
			}
		}})
		if !changed {
			t.Fatal("remove progress never fired")
		}
		if !errors.Is(err, fileops.ErrSourceChanged) {
			t.Fatalf("mid-delete change err = %v, want ErrSourceChanged (result=%+v)", err, res)
		}
		expectStatus(t, res, 0, fileops.StatusPartial)
		// Snapshot order is a.txt then b.txt; reverse removal removes b first.
		if res.Items[0].Removed.Files != 1 {
			t.Fatalf("removed = %+v, want 1 file", res.Items[0].Removed)
		}
		mustFile(t, a, "a-changed")
		mustNotExist(t, b)
		mustDir(t, root)
		if len(res.Items[0].Leftovers) == 0 {
			t.Fatal("expected leftovers after partial delete")
		}
	})

	t.Run("cancel during delete reports partial leftovers", func(t *testing.T) {
		root := filepath.Join(base, "cancel", "tree")
		for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
			writeText(t, filepath.Join(root, name), name)
		}
		p := planOK(t, svc, fileops.Request{Op: fileops.OpDeletePermanent, Sources: []string{root}})
		c := confirmOK(t, p)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		res, err := svc.Run(ctx, p, c, fileops.RunOptions{Progress: func(pr fileops.Progress) {
			if pr.Phase == fileops.PhaseRemove && pr.EntriesDone >= 2 {
				cancel()
			}
		}})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled delete err = %v, want context.Canceled", err)
		}
		if !res.Canceled {
			t.Fatal("Result.Canceled = false")
		}
		expectStatus(t, res, 0, fileops.StatusCanceled)
		removed := res.Items[0].Removed.Files
		if removed != 2 {
			t.Fatalf("removed files = %d, want 2 (result=%+v)", removed, res.Items[0])
		}
		if len(res.Items[0].Leftovers) == 0 {
			t.Fatal("expected leftovers after canceled delete")
		}
		state := treeState(t, root)
		if len(state) != 2 {
			t.Fatalf("remaining tree entries = %d (%v), want 2 files", len(state), state)
		}
		for name := range state {
			if filepath.Ext(name) != ".txt" {
				t.Fatalf("unexpected remaining entry %q", name)
			}
		}
		mustDir(t, root)
	})
}
