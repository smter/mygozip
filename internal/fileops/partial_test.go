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

// TestTreePartialPublishIsHonest proves a tree publish is not presented as a
// transaction: when one entry conflicts after preflight, earlier entries stay
// published, safefs counts them, the conflict is reported, and a move keeps its
// entire source (it never deletes source after a partial publish).
func TestTreePartialPublishIsHonest(t *testing.T) {
	base := t.TempDir()
	svc := newService(nil)
	for _, op := range []fileops.Op{fileops.OpCopy, fileops.OpMove} {
		t.Run(op.String(), func(t *testing.T) {
			root := filepath.Join(base, op.String())
			srcParent := filepath.Join(root, "src")
			target := filepath.Join(root, "target")
			if err := os.MkdirAll(srcParent, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(target, 0o755); err != nil {
				t.Fatal(err)
			}
			tree := filepath.Join(srcParent, "tree")
			writeText(t, filepath.Join(tree, "a.txt"), "A")
			writeText(t, filepath.Join(tree, "b.txt"), "B")
			p := planOK(t, svc, fileops.Request{Op: op, Sources: []string{tree}, TargetDir: target})
			c := confirmOK(t, p)
			raced := false
			res, err := svc.Run(context.Background(), p, c, fileops.RunOptions{Progress: func(pr fileops.Progress) {
				if pr.Phase == fileops.PhasePublish && !raced {
					raced = true
					_ = os.MkdirAll(filepath.Join(target, "tree"), 0o755)
					_ = os.WriteFile(filepath.Join(target, "tree", "b.txt"), []byte("PLANTED"), 0o644)
				}
			}})
			if !raced {
				t.Fatal("publish progress never fired")
			}
			if !errors.Is(err, fileops.ErrConflict) && !errors.Is(err, safefs.ErrExists) {
				t.Fatalf("err = %v, want ErrConflict or safefs.ErrExists", err)
			}
			expectStatus(t, res, 0, fileops.StatusPartial)
			item := res.Items[0]
			if item.Published.Files != 1 || item.Published.Dirs != 0 || item.Published.Links != 0 {
				t.Fatalf("partial published = %+v, want exactly 1 file (a.txt)", item.Published)
			}
			// a.txt was published before the conflicting b.txt.
			mustFile(t, filepath.Join(target, "tree", "a.txt"), "A")
			mustFile(t, filepath.Join(target, "tree", "b.txt"), "PLANTED")
			// The whole source stays intact, including the file whose publish failed.
			mustFile(t, filepath.Join(tree, "a.txt"), "A")
			mustFile(t, filepath.Join(tree, "b.txt"), "B")
			if item.Removed != (fileops.Removed{}) {
				t.Fatalf("partial %s removed source entries: %+v", op, item.Removed)
			}
			assertNoStaging(t, target)
			assertNoStaging(t, srcParent)
		})
	}
}
