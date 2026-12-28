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

func TestCopyReplaceIdentityAndRaces(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	srcDir := filepath.Join(base, "src")
	src := filepath.Join(srcDir, "report.txt")
	writeText(t, src, "new-content")
	targetFile := filepath.Join(target, "report.txt")
	writeText(t, targetFile, "OLD")
	svc := newService(nil)

	// Ask reports identity and refuses to confirm.
	pAsk := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: target})
	conf := pAsk.Conflicts()
	if len(conf) != 1 {
		t.Fatalf("ask conflicts = %+v", conf)
	}
	if conf[0].Source != src || conf[0].Target != targetFile || conf[0].Kind != safefs.OutputFile || !conf[0].Replaceable {
		t.Fatalf("ask conflict = %+v", conf[0])
	}
	actual := safefsInspect(t, target, "report.txt")
	if conf[0].Identity != actual.Identity {
		t.Fatalf("conflict identity = %s, want safefs identity %s", conf[0].Identity, actual.Identity)
	}
	if _, err := pAsk.Confirm(); !errors.Is(err, fileops.ErrConflict) {
		t.Fatalf("ask Confirm err = %v, want ErrConflict", err)
	}
	var cerr *fileops.ConflictError
	if _, err := pAsk.Confirm(); !errors.As(err, &cerr) || len(cerr.Conflicts) != 1 || cerr.Conflicts[0] != conf[0] {
		t.Fatalf("ask Confirm error = %v / %+v", err, cerr)
	}
	mustFile(t, targetFile, "OLD")
	mustFile(t, src, "new-content")

	// Replace requires matching identity and then replaces only the confirmed file.
	pRep := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: target, Conflict: fileops.ConflictReplace})
	conf = pRep.Conflicts()
	if len(conf) != 1 || !conf[0].Replaceable {
		t.Fatalf("replace conflicts = %+v", conf)
	}
	if _, err := pRep.Confirm(); !errors.Is(err, fileops.ErrConfirmationRequired) {
		t.Fatalf("missing replacement err = %v, want ErrConfirmationRequired", err)
	}
	wrong := safefs.FileIdentity{Volume: conf[0].Identity.Volume ^ 0xff, ID: conf[0].Identity.ID}
	if _, err := pRep.Confirm(fileops.Replacement{Target: conf[0].Target, Identity: wrong}); !errors.Is(err, fileops.ErrConfirmationMismatch) {
		t.Fatalf("wrong identity err = %v, want ErrConfirmationMismatch", err)
	}
	repl := pRep.RequiredReplacements()
	if len(repl) != 1 || repl[0].Target != targetFile || repl[0].Identity != conf[0].Identity {
		t.Fatalf("RequiredReplacements = %+v", repl)
	}
	res := runOK(t, svc, pRep, confirmOK(t, pRep, repl...), fileops.RunOptions{})
	expectStatus(t, res, 0, fileops.StatusDone)
	mustFile(t, targetFile, "new-content")
	mustFile(t, src, "new-content")
	if res.Items[0].Published.Files != 1 || res.Items[0].Removed != (fileops.Removed{}) {
		t.Fatalf("replace copy item = %+v", res.Items[0])
	}
	assertNoStaging(t, target)

	// Target changed between plan and run: stale, old plan never overwrites.
	writeText(t, targetFile, "BEFORE-PLAN-2")
	pRep2 := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: target, Conflict: fileops.ConflictReplace})
	c2 := confirmOK(t, pRep2, pRep2.RequiredReplacements()...)
	if err := os.Remove(targetFile); err != nil {
		t.Fatal(err)
	}
	writeText(t, targetFile, "REPLACED-AFTER-PLAN")
	res, err := svc.Run(context.Background(), pRep2, c2, fileops.RunOptions{})
	if !errors.Is(err, fileops.ErrPlanStale) {
		t.Fatalf("stale target err = %v, want ErrPlanStale", err)
	}
	if len(res.Items) != 0 {
		t.Fatalf("stale preflight returned items: %+v", res.Items)
	}
	mustFile(t, targetFile, "REPLACED-AFTER-PLAN")
	mustFile(t, src, "new-content")

	// Target replaced during publish: safefs identity check rejects, source kept.
	pRep3 := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: target, Conflict: fileops.ConflictReplace})
	c3 := confirmOK(t, pRep3, pRep3.RequiredReplacements()...)
	res, err = svc.Run(context.Background(), pRep3, c3, fileops.RunOptions{Progress: func(pr fileops.Progress) {
		if pr.Phase == fileops.PhasePublish {
			_ = os.Remove(targetFile)
			_ = os.WriteFile(targetFile, []byte("RACED"), 0o644)
		}
	}})
	if !errors.Is(err, fileops.ErrPlanStale) {
		t.Fatalf("raced replace err = %v, want ErrPlanStale", err)
	}
	expectStatus(t, res, 0, fileops.StatusFailed)
	mustFile(t, targetFile, "RACED")
	mustFile(t, src, "new-content")
	assertNoStaging(t, target)
}

func TestCopyConflictAskSkipNoPartialWrites(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(base, "src", "a.txt")
	b := filepath.Join(base, "src", "b.txt")
	writeText(t, a, "A-new")
	writeText(t, b, "B-new")
	svc := newService(nil)

	// Ask: a conflict on the second item stops the whole run before writing a.
	writeText(t, filepath.Join(target, "b.txt"), "B-old")
	p := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{a, b}, TargetDir: target})
	if conf := p.Conflicts(); len(conf) != 1 || conf[0].Source != b || !conf[0].Replaceable {
		t.Fatalf("conflicts = %+v", conf)
	}
	if _, err := p.Confirm(); !errors.Is(err, fileops.ErrConflict) {
		t.Fatalf("ask Confirm err = %v", err)
	}
	mustNotExist(t, filepath.Join(target, "a.txt"))
	mustFile(t, filepath.Join(target, "b.txt"), "B-old")

	// Ask plan with no conflict at plan time, then a target appears before Run:
	// the preflight fails and no item is written.
	p2 := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{a}, TargetDir: target})
	c2 := confirmOK(t, p2)
	writeText(t, filepath.Join(target, "a.txt"), "A-appeared")
	res, err := svc.Run(context.Background(), p2, c2, fileops.RunOptions{})
	if !errors.Is(err, fileops.ErrConflict) {
		t.Fatalf("appeared target err = %v, want ErrConflict", err)
	}
	if len(res.Items) != 0 {
		t.Fatalf("ask preflight returned items: %+v", res.Items)
	}
	mustFile(t, filepath.Join(target, "a.txt"), "A-appeared")
	if err := os.Remove(filepath.Join(target, "a.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(target, "b.txt")); err != nil {
		t.Fatal(err)
	}

	// Ask: target appears during publish after preflight; commit refuses.
	p3 := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{a}, TargetDir: target})
	c3 := confirmOK(t, p3)
	res, err = svc.Run(context.Background(), p3, c3, fileops.RunOptions{Progress: func(pr fileops.Progress) {
		if pr.Phase == fileops.PhasePublish {
			_ = os.WriteFile(filepath.Join(target, "a.txt"), []byte("RACED-APPEARED"), 0o644)
		}
	}})
	if !errors.Is(err, fileops.ErrConflict) {
		t.Fatalf("publish-raced ask err = %v, want ErrConflict", err)
	}
	expectStatus(t, res, 0, fileops.StatusFailed)
	mustFile(t, filepath.Join(target, "a.txt"), "RACED-APPEARED")
	mustFile(t, a, "A-new")
	assertNoStaging(t, target)
	_ = os.Remove(filepath.Join(target, "a.txt"))

	// Skip: conflicting item untouched, non-conflicting item copied.
	writeText(t, filepath.Join(target, "a.txt"), "A-skip")
	pSkip := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{a, b}, TargetDir: target, Conflict: fileops.ConflictSkip})
	res = runOK(t, svc, pSkip, confirmOK(t, pSkip), fileops.RunOptions{})
	if len(res.Items) != 2 {
		t.Fatalf("skip items = %+v", res.Items)
	}
	expectStatus(t, res, 0, fileops.StatusSkipped)
	expectStatus(t, res, 1, fileops.StatusDone)
	mustFile(t, filepath.Join(target, "a.txt"), "A-skip")
	mustFile(t, filepath.Join(target, "b.txt"), "B-new")
	mustFile(t, a, "A-new")
	mustFile(t, b, "B-new")
	if res.Items[0].Published != (fileops.Published{}) {
		t.Fatalf("skipped item published = %+v", res.Items[0].Published)
	}
	assertNoStaging(t, target)
}

func TestCopyDirectoryConflictAndSymlinkTarget(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(base, "src", "tree")
	writeText(t, filepath.Join(src, "new.txt"), "new")
	writeText(t, filepath.Join(target, "tree", "existing.txt"), "existing")
	svc := newService(nil)

	for _, policy := range []fileops.ConflictPolicy{fileops.ConflictAsk, fileops.ConflictReplace} {
		p := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: target, Conflict: policy})
		conf := p.Conflicts()
		if len(conf) != 1 || conf[0].Kind != safefs.OutputDir || conf[0].Replaceable {
			t.Fatalf("policy %s conflicts = %+v", policy, conf)
		}
		if _, err := p.Confirm(); !errors.Is(err, fileops.ErrConflict) {
			t.Fatalf("policy %s Confirm err = %v, want ErrConflict", policy, err)
		}
	}
	pSkip := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{src}, TargetDir: target, Conflict: fileops.ConflictSkip})
	res := runOK(t, svc, pSkip, confirmOK(t, pSkip), fileops.RunOptions{})
	expectStatus(t, res, 0, fileops.StatusSkipped)
	mustFile(t, filepath.Join(target, "tree", "existing.txt"), "existing")
	mustNotExist(t, filepath.Join(target, "tree", "new.txt"))
	mustFile(t, filepath.Join(src, "new.txt"), "new")
	assertNoStaging(t, target)

	// A directory source never replaces an existing regular file.
	srcDir2 := filepath.Join(base, "src", "second-tree")
	writeText(t, filepath.Join(srcDir2, "x.txt"), "x")
	writeText(t, filepath.Join(target, "second-tree"), "existing-file")
	pFile := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{srcDir2}, TargetDir: target, Conflict: fileops.ConflictReplace})
	if conf := pFile.Conflicts(); len(conf) != 1 || conf[0].Kind != safefs.OutputFile || conf[0].Replaceable {
		t.Fatalf("dir-over-file conflicts = %+v", conf)
	}
	if _, err := pFile.Confirm(); !errors.Is(err, fileops.ErrConflict) {
		t.Fatalf("dir-over-file Confirm err = %v, want ErrConflict", err)
	}
	mustFile(t, filepath.Join(target, "second-tree"), "existing-file")

	// Existing target symbolic link is a non-replaceable conflict and is never followed.
	outside := filepath.Join(base, "outside")
	outsideFile := filepath.Join(outside, "secret.txt")
	writeText(t, outsideFile, "SECRET")
	linkTarget := filepath.Join(target, "secret.txt")
	mustSymlink(t, outsideFile, linkTarget)
	srcSecret := filepath.Join(base, "src", "secret.txt")
	writeText(t, srcSecret, "replacement")
	pAsk := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{srcSecret}, TargetDir: target})
	conf := pAsk.Conflicts()
	if len(conf) != 1 || (conf[0].Kind != safefs.OutputSymlink && conf[0].Kind != safefs.OutputOther) || conf[0].Replaceable {
		t.Fatalf("symlink target conflict = %+v", conf)
	}
	if _, err := pAsk.Confirm(); !errors.Is(err, fileops.ErrConflict) {
		t.Fatalf("symlink target Confirm err = %v, want ErrConflict", err)
	}
	pRep := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{srcSecret}, TargetDir: target, Conflict: fileops.ConflictReplace})
	if _, err := pRep.Confirm(); !errors.Is(err, fileops.ErrConflict) {
		t.Fatalf("symlink replace Confirm err = %v, want ErrConflict", err)
	}
	pSkip = planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{srcSecret}, TargetDir: target, Conflict: fileops.ConflictSkip})
	res = runOK(t, svc, pSkip, confirmOK(t, pSkip), fileops.RunOptions{})
	expectStatus(t, res, 0, fileops.StatusSkipped)
	gotTarget, err := os.Readlink(linkTarget)
	if err != nil {
		t.Fatalf("target symlink replaced: %v", err)
	}
	if gotTarget != outsideFile {
		t.Fatalf("target symlink target = %q, want %q", gotTarget, outsideFile)
	}
	mustFile(t, outsideFile, "SECRET")
	mustFile(t, srcSecret, "replacement")
	assertNoStaging(t, target)
}

func TestReplaceMultiConflictIdentityBinding(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(base, "src", "a.txt")
	b := filepath.Join(base, "src", "b.txt")
	writeText(t, a, "A-new")
	writeText(t, b, "B-new")
	writeText(t, filepath.Join(target, "a.txt"), "A-old")
	writeText(t, filepath.Join(target, "b.txt"), "B-old")
	svc := newService(nil)

	p := planOK(t, svc, fileops.Request{Op: fileops.OpCopy, Sources: []string{a, b}, TargetDir: target, Conflict: fileops.ConflictReplace})
	if conf := p.Conflicts(); len(conf) != 2 {
		t.Fatalf("conflicts = %+v", conf)
	}
	repl := p.RequiredReplacements()
	if len(repl) != 2 {
		t.Fatalf("replacements = %+v", repl)
	}
	if _, err := p.Confirm(repl[0]); !errors.Is(err, fileops.ErrConfirmationRequired) {
		t.Fatalf("partial replacements err = %v, want ErrConfirmationRequired", err)
	}
	swapped := []fileops.Replacement{{Target: repl[0].Target, Identity: repl[1].Identity}, {Target: repl[1].Target, Identity: repl[0].Identity}}
	if _, err := p.Confirm(swapped...); !errors.Is(err, fileops.ErrConfirmationMismatch) {
		t.Fatalf("swapped identities err = %v, want ErrConfirmationMismatch", err)
	}
	res := runOK(t, svc, p, confirmOK(t, p, repl...), fileops.RunOptions{})
	if len(res.Items) != 2 {
		t.Fatalf("items = %+v", res.Items)
	}
	expectStatus(t, res, 0, fileops.StatusDone)
	expectStatus(t, res, 1, fileops.StatusDone)
	mustFile(t, filepath.Join(target, "a.txt"), "A-new")
	mustFile(t, filepath.Join(target, "b.txt"), "B-new")
	mustFile(t, a, "A-new")
	mustFile(t, b, "B-new")
	assertNoStaging(t, target)
}
