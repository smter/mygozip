package fileops

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"mygozip/internal/safefs"
)

// TestValidateConfirmationRejectsInvalidPlansAndTokens proves the pure helper
// applies the same plan/token binding Run does: nil plan, zero token, foreign
// token and malformed plan with a matching token are all rejected without any
// filesystem change or trash adapter call.
func TestValidateConfirmationRejectsInvalidPlansAndTokens(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	srcDir := filepath.Join(base, "src")
	src := filepath.Join(srcDir, "f.txt")
	contractWrite(t, src, "payload")
	contractWrite(t, filepath.Join(target, "old.txt"), "old")
	trash := &contractTrash{bucket: filepath.Join(base, "bucket")}
	svc := New(Config{Trash: trash})

	validCopy := contractPlanOK(t, svc, Request{Op: OpCopy, Sources: []string{src}, TargetDir: target})
	validCreate := contractPlanOK(t, svc, Request{Op: OpCreateDir, TargetDir: target, Name: "newdir"})
	validTrash := contractPlanOK(t, svc, Request{Op: OpTrash, Sources: []string{src}})
	copyToken := contractConfirmOK(t, validCopy)
	createToken := contractConfirmOK(t, validCreate)
	trashToken := contractConfirmOK(t, validTrash)

	var nilPlan *Plan
	if err := ValidateConfirmation(nilPlan, Confirmation{}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("nil plan + zero token err = %v, want ErrInvalidRequest", err)
	}
	if err := ValidateConfirmation(nilPlan, copyToken); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("nil plan + real token err = %v, want ErrInvalidRequest", err)
	}

	zero := &Plan{}
	if err := ValidateConfirmation(zero, Confirmation{}); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("zero plan + zero token err = %v, want ErrConfirmationRequired", err)
	}
	if err := ValidateConfirmation(zero, copyToken); !errors.Is(err, ErrConfirmationMismatch) {
		t.Fatalf("zero plan + real token err = %v, want ErrConfirmationMismatch", err)
	}
	if err := ValidateConfirmation(zero, contractForge(zero)); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("zero plan + matching forged token err = %v, want ErrInvalidRequest", err)
	}

	malformed := &Plan{req: Request{Op: Op(99)}}
	malformed.id = malformed.digest()
	if err := ValidateConfirmation(malformed, contractForge(malformed)); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("malformed plan + matching token err = %v, want ErrInvalidRequest", err)
	}

	if err := ValidateConfirmation(validCopy, Confirmation{}); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("valid plan + zero token err = %v, want ErrConfirmationRequired", err)
	}
	if err := ValidateConfirmation(validCopy, createToken); !errors.Is(err, ErrConfirmationMismatch) {
		t.Fatalf("valid plan + foreign token err = %v, want ErrConfirmationMismatch", err)
	}
	if err := ValidateConfirmation(validCopy, copyToken); err != nil {
		t.Fatalf("valid plan + own token err = %v, want nil", err)
	}
	if err := ValidateConfirmation(validTrash, trashToken); err != nil {
		t.Fatalf("valid trash plan + own token err = %v, want nil", err)
	}

	// The pure check never writes, never stages and never calls the adapter.
	if got := contractRead(t, src); got != "payload" {
		t.Fatalf("source changed to %q", got)
	}
	if got := contractRead(t, filepath.Join(target, "old.txt")); got != "old" {
		t.Fatalf("target changed to %q", got)
	}
	contractNotExist(t, filepath.Join(target, "newdir"))
	contractNotExist(t, trash.bucket)
	if calls := trash.callList(); len(calls) != 0 {
		t.Fatalf("ValidateConfirmation called the trash adapter: %v", calls)
	}
}

// TestValidateConfirmationReplacementRules covers the Replace policy contract
// without writing: missing identity is ErrConfirmationRequired, wrong/extra/
// duplicate identities are ErrConfirmationMismatch, and the Complete token
// matches. It also keeps the existing Ask-with-conflict contract (Plan.Confirm
// refuses) and the valid Skip no-replacement contract.
func TestValidateConfirmationReplacementRules(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	srcDir := filepath.Join(base, "src")
	src := filepath.Join(srcDir, "note.txt")
	contractWrite(t, src, "NEW")
	contractWrite(t, filepath.Join(target, "note.txt"), "OLD")
	svc := New(Config{})

	askPlan := contractPlanOK(t, svc, Request{Op: OpCopy, Sources: []string{src}, TargetDir: target})
	askConflicts := askPlan.Conflicts()
	if len(askConflicts) != 1 || !askConflicts[0].Replaceable {
		t.Fatalf("ask conflicts = %+v", askConflicts)
	}
	if _, err := askPlan.Confirm(); !errors.Is(err, ErrConflict) {
		t.Fatalf("ask plan Confirm err = %v, want ErrConflict", err)
	}
	if err := ValidateConfirmation(askPlan, contractForge(askPlan)); !errors.Is(err, ErrConflict) {
		t.Fatalf("ask plan matching forged token err = %v, want ErrConflict", err)
	}

	repPlan := contractPlanOK(t, svc, Request{Op: OpCopy, Sources: []string{src}, TargetDir: target, Conflict: ConflictReplace})
	conflicts := repPlan.Conflicts()
	if len(conflicts) != 1 || !conflicts[0].Replaceable {
		t.Fatalf("replace conflicts = %+v", conflicts)
	}
	required := repPlan.RequiredReplacements()
	if len(required) != 1 || required[0].Target != conflicts[0].Target || required[0].Identity != conflicts[0].Identity {
		t.Fatalf("RequiredReplacements = %+v", required)
	}
	if _, err := repPlan.Confirm(); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("replace missing identity Confirm err = %v, want ErrConfirmationRequired", err)
	}
	if err := ValidateConfirmation(repPlan, contractForge(repPlan)); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("replace forged token without identity err = %v, want ErrConfirmationRequired", err)
	}
	wrong := safefs.FileIdentity{Volume: conflicts[0].Identity.Volume + 1, ID: conflicts[0].Identity.ID}
	badConfirm := Confirmation{plan: repPlan.id, ok: true, repl: []Replacement{{Target: conflicts[0].Target, Identity: wrong}}}
	if err := ValidateConfirmation(repPlan, badConfirm); !errors.Is(err, ErrConfirmationMismatch) {
		t.Fatalf("replace wrong identity err = %v, want ErrConfirmationMismatch", err)
	}
	extraConfirm := Confirmation{plan: repPlan.id, ok: true, repl: []Replacement{
		{Target: conflicts[0].Target, Identity: conflicts[0].Identity},
		{Target: filepath.Join(target, "elsewhere.txt"), Identity: conflicts[0].Identity},
	}}
	if err := ValidateConfirmation(repPlan, extraConfirm); !errors.Is(err, ErrConfirmationMismatch) {
		t.Fatalf("replace extra identity err = %v, want ErrConfirmationMismatch", err)
	}
	dupConfirm := Confirmation{plan: repPlan.id, ok: true, repl: []Replacement{
		{Target: conflicts[0].Target, Identity: conflicts[0].Identity},
		{Target: conflicts[0].Target, Identity: conflicts[0].Identity},
	}}
	if err := ValidateConfirmation(repPlan, dupConfirm); !errors.Is(err, ErrConfirmationMismatch) {
		t.Fatalf("replace duplicate identity err = %v, want ErrConfirmationMismatch", err)
	}
	good := contractConfirmOK(t, repPlan, required...)
	if err := ValidateConfirmation(repPlan, good); err != nil {
		t.Fatalf("replace complete token err = %v, want nil", err)
	}

	skipPlan := contractPlanOK(t, svc, Request{Op: OpCopy, Sources: []string{src}, TargetDir: target, Conflict: ConflictSkip})
	skipToken := contractConfirmOK(t, skipPlan)
	if err := ValidateConfirmation(skipPlan, skipToken); err != nil {
		t.Fatalf("skip own token err = %v, want nil", err)
	}
	if err := ValidateConfirmation(skipPlan, Confirmation{}); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("skip zero token err = %v, want ErrConfirmationRequired", err)
	}

	// Existing behavior: Run with a forged Replace token that lacks identities
	// still fails at preflight with the planned conflict and zero writes.
	res, err := svc.Run(context.Background(), repPlan, contractForge(repPlan), RunOptions{})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("replace forged token Run err = %v, want ErrConflict", err)
	}
	if len(res.Items) != 0 {
		t.Fatalf("replace forged token Run returned items: %+v", res.Items)
	}
	if got := contractRead(t, filepath.Join(target, "note.txt")); got != "OLD" {
		t.Fatalf("target changed to %q", got)
	}
	if got := contractRead(t, src); got != "NEW" {
		t.Fatalf("source changed to %q", got)
	}
}
