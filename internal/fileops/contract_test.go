package fileops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"mygozip/internal/safefs"
)

// contractTrash is a deterministic fake trash adapter: it records each call
// and moves the entry into a private bucket inside the test temp directory.
type contractTrash struct {
	mu     sync.Mutex
	bucket string
	calls  []string
	moved  map[string]string
}

func (c *contractTrash) Trash(path string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, path)
	if err := os.MkdirAll(c.bucket, 0o755); err != nil {
		return err
	}
	dst := filepath.Join(c.bucket, fmt.Sprintf("%03d-%s", len(c.calls), filepath.Base(path)))
	if err := os.Rename(path, dst); err != nil {
		return err
	}
	if c.moved == nil {
		c.moved = make(map[string]string)
	}
	c.moved[path] = dst
	return nil
}

func (c *contractTrash) callList() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...)
}

func (c *contractTrash) movedTo(path string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.moved[path]
}

func contractWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func contractRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func contractNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s to be absent, Lstat err = %v", path, err)
	}
}

func contractPlanOK(t *testing.T, svc *Service, req Request) *Plan {
	t.Helper()
	p, err := svc.Plan(context.Background(), req)
	if err != nil {
		t.Fatalf("Plan(%+v): %v", req, err)
	}
	return p
}

func contractConfirmOK(t *testing.T, p *Plan, repl ...Replacement) Confirmation {
	t.Helper()
	c, err := p.Confirm(repl...)
	if err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	if !c.ok {
		t.Fatal("Confirm returned no usable token")
	}
	return c
}

// contractForge builds a token matching a plan digest. Only in-package tests
// can do this; public callers can only obtain tokens from Plan.Confirm.
func contractForge(p *Plan) Confirmation {
	return Confirmation{plan: p.id, ok: true}
}

func TestContractZeroAndInvalidPlansAreRejected(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	srcDir := filepath.Join(base, "src")
	src := filepath.Join(srcDir, "f.txt")
	contractWrite(t, src, "payload")
	contractWrite(t, filepath.Join(target, "f.txt"), "old")
	trash := &contractTrash{bucket: filepath.Join(base, "bucket")}
	svc := New(Config{Trash: trash})

	validCopy := contractPlanOK(t, svc, Request{Op: OpCopy, Sources: []string{src}, TargetDir: target})
	validCreate := contractPlanOK(t, svc, Request{Op: OpCreateDir, TargetDir: target, Name: "newdir"})
	validTrash := contractPlanOK(t, svc, Request{Op: OpTrash, Sources: []string{src}})
	clone := func(p *Plan) *Plan {
		q := *p
		q.items = append([]planItem(nil), p.items...)
		q.conflicts = append([]Conflict(nil), p.conflicts...)
		return &q
	}

	assertRejected := func(t *testing.T, p *Plan, name string) {
		t.Helper()
		if _, err := p.Confirm(); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("%s Confirm err = %v, want ErrInvalidRequest", name, err)
		}
		res, err := svc.Run(context.Background(), p, contractForge(p), RunOptions{})
		if !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("%s Run with matching token err = %v, want ErrInvalidRequest", name, err)
		}
		if len(res.Items) != 0 || res.Canceled {
			t.Fatalf("%s Run returned items/canceled: %+v", name, res)
		}
	}

	// A zero Plan is the only invalid plan constructible through the public API.
	zero := &Plan{}
	c, err := zero.Confirm()
	if !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("zero Plan.Confirm err = %v, want ErrInvalidRequest", err)
	}
	if c.ok || c.plan != ([32]byte{}) {
		t.Fatalf("zero Plan.Confirm issued a token: %+v", c)
	}
	res, err := svc.Run(context.Background(), zero, c, RunOptions{})
	if !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("zero Plan Run with failed-confirm token err = %v, want ErrConfirmationRequired", err)
	}
	if len(res.Items) != 0 || res.Op != 0 {
		t.Fatalf("zero Plan Run result = %+v", res)
	}
	// A token from a real plan does not authorize a zero Plan.
	realConfirm := contractConfirmOK(t, validTrash)
	res, err = svc.Run(context.Background(), zero, realConfirm, RunOptions{})
	if !errors.Is(err, ErrConfirmationMismatch) {
		t.Fatalf("zero Plan with real token err = %v, want ErrConfirmationMismatch", err)
	}
	if len(res.Items) != 0 {
		t.Fatalf("zero Plan with real token returned items: %+v", res.Items)
	}
	// A matching zero-digest token is still not an authorization.
	res, err = svc.Run(context.Background(), zero, contractForge(zero), RunOptions{})
	if !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("zero Plan with matching zero-id token err = %v, want ErrInvalidRequest", err)
	}
	if len(res.Items) != 0 {
		t.Fatalf("zero Plan with forged token returned items: %+v", res.Items)
	}
	var nilPlan *Plan
	if _, err := nilPlan.Confirm(); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("nil Plan.Confirm err = %v, want ErrInvalidRequest", err)
	}
	if _, err := svc.Run(context.Background(), nilPlan, realConfirm, RunOptions{}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("nil Plan Run err = %v, want ErrInvalidRequest", err)
	}

	cases := []struct {
		name string
		plan *Plan
	}{
		{"unknown operation", func() *Plan {
			p := &Plan{req: Request{Op: Op(99)}}
			p.id = p.digest()
			return p
		}()},
		{"empty items", func() *Plan {
			p := &Plan{req: Request{Op: OpCreateDir, TargetDir: target, Name: "emptydir"}}
			p.id = p.digest()
			return p
		}()},
		{"create without target root", func() *Plan {
			q := clone(validCreate)
			q.rootDir = ""
			q.id = q.digest()
			return q
		}()},
		{"copy without root identity", func() *Plan {
			q := clone(validCopy)
			q.rootID = safefs.FileIdentity{}
			q.id = q.digest()
			return q
		}()},
		{"copy without root dir", func() *Plan {
			q := clone(validCopy)
			q.rootDir = ""
			q.id = q.digest()
			return q
		}()},
		{"copy without source snapshot", func() *Plan {
			q := clone(validCopy)
			q.items[0].snap = nil
			q.id = q.digest()
			return q
		}()},
		{"wrong item count", func() *Plan {
			q := clone(validCopy)
			q.items = append(q.items, q.items[0])
			q.id = q.digest()
			return q
		}()},
		{"digest does not bind contents", func() *Plan {
			q := clone(validCopy)
			q.id = [32]byte{0x01}
			return q
		}()},
		{"trash with unexpected root", func() *Plan {
			q := clone(validTrash)
			q.rootDir = target
			q.rootID = validCopy.rootID
			q.id = q.digest()
			return q
		}()},
		{"conflict target not planned", func() *Plan {
			q := clone(validCopy)
			q.conflicts[0].Target = filepath.Join(target, "other.txt")
			q.id = q.digest()
			return q
		}()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { assertRejected(t, tc.plan, tc.name) })
	}

	mustNotExistOrUnchanged := func() {
		t.Helper()
		if got := contractRead(t, src); got != "payload" {
			t.Fatalf("source changed to %q", got)
		}
		if got := contractRead(t, filepath.Join(target, "f.txt")); got != "old" {
			t.Fatalf("existing target changed to %q", got)
		}
		entries, err := os.ReadDir(target)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "f.txt" {
			t.Fatalf("invalid plan wrote target entries: %v", entries)
		}
		contractNotExist(t, filepath.Join(target, "newdir"))
		contractNotExist(t, filepath.Join(base, "bucket"))
		if calls := trash.callList(); len(calls) != 0 {
			t.Fatalf("invalid plan called trash adapter: %v", calls)
		}
	}
	mustNotExistOrUnchanged()
}

func TestContractValidSkipPlanRemainsSuccessfulNoop(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	src := filepath.Join(base, "src", "a.txt")
	contractWrite(t, src, "new")
	contractWrite(t, filepath.Join(target, "a.txt"), "old")
	trash := &contractTrash{bucket: filepath.Join(base, "bucket")}
	svc := New(Config{Trash: trash})

	p := contractPlanOK(t, svc, Request{Op: OpCopy, Sources: []string{src}, TargetDir: target, Conflict: ConflictSkip})
	if conflicts := p.Conflicts(); len(conflicts) != 1 || conflicts[0].Target != filepath.Join(target, "a.txt") {
		t.Fatalf("skip plan conflicts = %+v", conflicts)
	}
	if _, err := svc.Run(context.Background(), p, Confirmation{}, RunOptions{}); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("skip plan with zero token err = %v, want ErrConfirmationRequired", err)
	}
	c := contractConfirmOK(t, p)
	res, err := svc.Run(context.Background(), p, c, RunOptions{})
	if err != nil {
		t.Fatalf("skip plan Run err = %v", err)
	}
	if res.Op != OpCopy || len(res.Items) != 1 {
		t.Fatalf("skip plan result = %+v", res)
	}
	item := res.Items[0]
	if item.Status != StatusSkipped || item.Published != (Published{}) || item.Removed != (Removed{}) || item.Err != nil {
		t.Fatalf("skip item = %+v, want skipped no-op", item)
	}
	if got := contractRead(t, filepath.Join(target, "a.txt")); got != "old" {
		t.Fatalf("skip overwrote target with %q", got)
	}
	if got := contractRead(t, src); got != "new" {
		t.Fatalf("skip changed source to %q", got)
	}
	entries, err := os.ReadDir(target)
	if err != nil || len(entries) != 1 {
		t.Fatalf("skip target entries = %v err = %v", entries, err)
	}
	contractNotExist(t, filepath.Join(target, ".mygozip-staging"))
	if calls := trash.callList(); len(calls) != 0 {
		t.Fatalf("skip called trash adapter: %v", calls)
	}
}

func TestContractTrashRevalidatesSnapshotAfterPhaseTrash(t *testing.T) {
	base := t.TempDir()

	t.Run("new child added after PhaseTrash", func(t *testing.T) {
		trash := &contractTrash{bucket: filepath.Join(base, "late", "bucket")}
		svc := New(Config{Trash: trash})
		tree := filepath.Join(base, "late", "tree")
		contractWrite(t, filepath.Join(tree, "a.txt"), "A")
		rootInfo, err := os.Stat(tree)
		if err != nil {
			t.Fatal(err)
		}
		p := contractPlanOK(t, svc, Request{Op: OpTrash, Sources: []string{tree}})
		c := contractConfirmOK(t, p)
		late := filepath.Join(tree, "late.txt")
		fired := false
		res, err := svc.Run(context.Background(), p, c, RunOptions{Progress: func(pr Progress) {
			if pr.Phase != PhaseTrash || fired {
				return
			}
			fired = true
			if werr := os.WriteFile(late, []byte("LATE"), 0o644); werr != nil {
				t.Errorf("write late child: %v", werr)
			}
			// Restore the directory mtime so only a full listing+metadata check can see the new child.
			if cerr := os.Chtimes(tree, rootInfo.ModTime(), rootInfo.ModTime()); cerr != nil {
				t.Logf("restore directory mtime: %v", cerr)
			}
		}})
		if !fired {
			t.Fatal("PhaseTrash progress never fired")
		}
		if !errors.Is(err, ErrSourceChanged) {
			t.Fatalf("err = %v, want ErrSourceChanged (res=%+v)", err, res)
		}
		if len(res.Items) != 1 {
			t.Fatalf("items = %+v", res.Items)
		}
		item := res.Items[0]
		if item.Status != StatusFailed || item.Removed != (Removed{}) || item.Published != (Published{}) || !errors.Is(item.Err, ErrSourceChanged) {
			t.Fatalf("item = %+v, want failed with zero counts and ErrSourceChanged", item)
		}
		if calls := trash.callList(); len(calls) != 0 {
			t.Fatalf("trash adapter called after source changed: %v", calls)
		}
		contractRead(t, filepath.Join(tree, "a.txt"))
		if got := contractRead(t, late); got != "LATE" {
			t.Fatalf("late child = %q", got)
		}
		contractNotExist(t, trash.bucket)
	})

	t.Run("planned child content changed after PhaseTrash", func(t *testing.T) {
		trash := &contractTrash{bucket: filepath.Join(base, "mod", "bucket")}
		svc := New(Config{Trash: trash})
		tree := filepath.Join(base, "mod", "tree")
		file := filepath.Join(tree, "a.txt")
		contractWrite(t, file, "A")
		p := contractPlanOK(t, svc, Request{Op: OpTrash, Sources: []string{tree}})
		c := contractConfirmOK(t, p)
		fired := false
		res, err := svc.Run(context.Background(), p, c, RunOptions{Progress: func(pr Progress) {
			if pr.Phase != PhaseTrash || fired {
				return
			}
			fired = true
			if werr := os.WriteFile(file, []byte("B"), 0o644); werr != nil {
				t.Errorf("rewrite planned child: %v", werr)
			}
			future := time.Now().Add(3 * time.Second)
			if cerr := os.Chtimes(file, future, future); cerr != nil {
				t.Errorf("bump mtime: %v", cerr)
			}
		}})
		if !fired {
			t.Fatal("PhaseTrash progress never fired")
		}
		if !errors.Is(err, ErrSourceChanged) {
			t.Fatalf("err = %v, want ErrSourceChanged (res=%+v)", err, res)
		}
		if res.Items[0].Status != StatusFailed || res.Items[0].Removed != (Removed{}) {
			t.Fatalf("item = %+v, want failed with zero removed", res.Items[0])
		}
		if calls := trash.callList(); len(calls) != 0 {
			t.Fatalf("trash adapter called after content changed: %v", calls)
		}
		if got := contractRead(t, file); got != "B" {
			t.Fatalf("changed source = %q, want B preserved", got)
		}
		contractNotExist(t, trash.bucket)
	})

	t.Run("nested child added after PhaseTrash", func(t *testing.T) {
		trash := &contractTrash{bucket: filepath.Join(base, "nested", "bucket")}
		svc := New(Config{Trash: trash})
		tree := filepath.Join(base, "nested", "tree")
		contractWrite(t, filepath.Join(tree, "sub", "b.txt"), "B")
		p := contractPlanOK(t, svc, Request{Op: OpTrash, Sources: []string{tree}})
		c := contractConfirmOK(t, p)
		late := filepath.Join(tree, "sub", "late.txt")
		fired := false
		res, err := svc.Run(context.Background(), p, c, RunOptions{Progress: func(pr Progress) {
			if pr.Phase != PhaseTrash || fired {
				return
			}
			fired = true
			if werr := os.WriteFile(late, []byte("LATE"), 0o644); werr != nil {
				t.Errorf("write nested late child: %v", werr)
			}
		}})
		if !fired {
			t.Fatal("PhaseTrash progress never fired")
		}
		if !errors.Is(err, ErrSourceChanged) {
			t.Fatalf("err = %v, want ErrSourceChanged (res=%+v)", err, res)
		}
		if res.Items[0].Status != StatusFailed || res.Items[0].Removed != (Removed{}) {
			t.Fatalf("item = %+v", res.Items[0])
		}
		if calls := trash.callList(); len(calls) != 0 {
			t.Fatalf("trash adapter called after nested child added: %v", calls)
		}
		if got := contractRead(t, late); got != "LATE" {
			t.Fatalf("nested late child = %q", got)
		}
		contractRead(t, filepath.Join(tree, "sub", "b.txt"))
	})

	t.Run("single file changed after PhaseTrash", func(t *testing.T) {
		trash := &contractTrash{bucket: filepath.Join(base, "file", "bucket")}
		svc := New(Config{Trash: trash})
		src := filepath.Join(base, "file", "a.txt")
		contractWrite(t, src, "A")
		p := contractPlanOK(t, svc, Request{Op: OpTrash, Sources: []string{src}})
		c := contractConfirmOK(t, p)
		fired := false
		res, err := svc.Run(context.Background(), p, c, RunOptions{Progress: func(pr Progress) {
			if pr.Phase != PhaseTrash || fired {
				return
			}
			fired = true
			if werr := os.WriteFile(src, []byte("A-CHANGED"), 0o644); werr != nil {
				t.Errorf("rewrite file source: %v", werr)
			}
		}})
		if !fired {
			t.Fatal("PhaseTrash progress never fired")
		}
		if !errors.Is(err, ErrSourceChanged) {
			t.Fatalf("err = %v, want ErrSourceChanged (res=%+v)", err, res)
		}
		if res.Items[0].Status != StatusFailed || res.Items[0].Removed != (Removed{}) {
			t.Fatalf("item = %+v", res.Items[0])
		}
		if calls := trash.callList(); len(calls) != 0 {
			t.Fatalf("trash adapter called after file changed: %v", calls)
		}
		if got := contractRead(t, src); got != "A-CHANGED" {
			t.Fatalf("source = %q, want changed content preserved", got)
		}
		contractNotExist(t, trash.bucket)
	})

	t.Run("symlink target changed after PhaseTrash", func(t *testing.T) {
		trash := &contractTrash{bucket: filepath.Join(base, "link", "bucket")}
		svc := New(Config{Trash: trash})
		tree := filepath.Join(base, "link", "tree")
		contractWrite(t, filepath.Join(tree, "a.txt"), "A")
		contractWrite(t, filepath.Join(tree, "b.txt"), "B")
		link := filepath.Join(tree, "link")
		if err := os.Symlink("a.txt", link); err != nil {
			t.Skipf("symlink unsupported on this platform: %v", err)
		}
		p := contractPlanOK(t, svc, Request{Op: OpTrash, Sources: []string{tree}})
		c := contractConfirmOK(t, p)
		fired := false
		res, err := svc.Run(context.Background(), p, c, RunOptions{Progress: func(pr Progress) {
			if pr.Phase != PhaseTrash || fired {
				return
			}
			fired = true
			if rerr := os.Remove(link); rerr != nil {
				t.Errorf("remove link: %v", rerr)
			}
			if serr := os.Symlink("b.txt", link); serr != nil {
				t.Errorf("retarget link: %v", serr)
			}
		}})
		if !fired {
			t.Fatal("PhaseTrash progress never fired")
		}
		if !errors.Is(err, ErrSourceChanged) {
			t.Fatalf("err = %v, want ErrSourceChanged (res=%+v)", err, res)
		}
		if res.Items[0].Status != StatusFailed || res.Items[0].Removed != (Removed{}) {
			t.Fatalf("item = %+v", res.Items[0])
		}
		if calls := trash.callList(); len(calls) != 0 {
			t.Fatalf("trash adapter called after symlink retarget: %v", calls)
		}
		target, lerr := os.Readlink(link)
		if lerr != nil || target != "b.txt" {
			t.Fatalf("link target = %q err = %v, want b.txt preserved", target, lerr)
		}
		contractNotExist(t, trash.bucket)
	})

	t.Run("cancel in PhaseTrash still stops before adapter", func(t *testing.T) {
		trash := &contractTrash{bucket: filepath.Join(base, "cancel", "bucket")}
		svc := New(Config{Trash: trash})
		src := filepath.Join(base, "cancel", "a.txt")
		contractWrite(t, src, "A")
		p := contractPlanOK(t, svc, Request{Op: OpTrash, Sources: []string{src}})
		c := contractConfirmOK(t, p)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fired := false
		res, err := svc.Run(ctx, p, c, RunOptions{Progress: func(pr Progress) {
			if pr.Phase == PhaseTrash && !fired {
				fired = true
				cancel()
			}
		}})
		if !fired {
			t.Fatal("PhaseTrash progress never fired")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled (res=%+v)", err, res)
		}
		if !res.Canceled || len(res.Items) != 1 || res.Items[0].Status != StatusCanceled || res.Items[0].Removed != (Removed{}) {
			t.Fatalf("canceled trash result = %+v", res)
		}
		if calls := trash.callList(); len(calls) != 0 {
			t.Fatalf("canceled trash called adapter: %v", calls)
		}
		if got := contractRead(t, src); got != "A" {
			t.Fatalf("canceled source = %q", got)
		}
	})

	t.Run("changed item fails while next item still trashes", func(t *testing.T) {
		trash := &contractTrash{bucket: filepath.Join(base, "multi", "bucket")}
		svc := New(Config{Trash: trash})
		a := filepath.Join(base, "multi", "src", "a.txt")
		b := filepath.Join(base, "multi", "src", "b.txt")
		contractWrite(t, a, "A")
		contractWrite(t, b, "B")
		p := contractPlanOK(t, svc, Request{Op: OpTrash, Sources: []string{a, b}})
		c := contractConfirmOK(t, p)
		changed := false
		res, err := svc.Run(context.Background(), p, c, RunOptions{Progress: func(pr Progress) {
			if pr.ItemIndex == 0 && pr.Phase == PhaseTrash && !changed {
				changed = true
				if werr := os.WriteFile(a, []byte("A2"), 0o644); werr != nil {
					t.Errorf("rewrite first source: %v", werr)
				}
			}
		}})
		if !changed {
			t.Fatal("PhaseTrash progress never fired for first item")
		}
		if !errors.Is(err, ErrSourceChanged) {
			t.Fatalf("err = %v, want ErrSourceChanged (res=%+v)", err, res)
		}
		if len(res.Items) != 2 {
			t.Fatalf("items = %+v", res.Items)
		}
		if res.Items[0].Status != StatusFailed || res.Items[0].Removed != (Removed{}) || !errors.Is(res.Items[0].Err, ErrSourceChanged) {
			t.Fatalf("first item = %+v", res.Items[0])
		}
		if res.Items[1].Status != StatusDone || res.Items[1].Removed.Files != 1 {
			t.Fatalf("second item = %+v", res.Items[1])
		}
		if calls := trash.callList(); len(calls) != 1 || calls[0] != b {
			t.Fatalf("trash calls = %v, want only %s", calls, b)
		}
		if got := contractRead(t, a); got != "A2" {
			t.Fatalf("changed source = %q, want A2 preserved", got)
		}
		contractNotExist(t, b)
		if moved := trash.movedTo(b); moved == "" {
			t.Fatal("second item was not moved to the fake bucket")
		} else if got := contractRead(t, moved); got != "B" {
			t.Fatalf("moved second item = %q", got)
		}
	})
}
