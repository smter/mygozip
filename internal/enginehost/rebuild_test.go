package enginehost

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/resourcebudget"
)

// advancedPlan plans one advanced modify request with an optional prompter for
// the read prompts of Plan itself.
func advancedPlan(t *testing.T, e *Engine, arc, target string, u *archive.UpdateRequest, p Prompter) (archive.OperationPlan, error) {
	t.Helper()
	ref := publishRef(t, arc)
	ctx := shortCtx(t)
	if p != nil {
		ctx = WithPrompter(ctx, p)
	}
	return e.Plan(ctx, archive.Request{Operation: archive.OperationModify, Archive: &ref, TargetDir: target, Overwrite: archive.OverwriteReplace, Update: u})
}

func advancedPlanOK(t *testing.T, e *Engine, arc, target string, u *archive.UpdateRequest, p Prompter) archive.OperationPlan {
	t.Helper()
	plan, err := advancedPlan(t, e, arc, target, u, p)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	return plan
}

func advancedRun(t *testing.T, e *Engine, plan archive.OperationPlan, p Prompter) (archive.RunResult, error) {
	t.Helper()
	ctx := shortCtx(t)
	if p != nil {
		ctx = WithPrompter(ctx, p)
	}
	return e.Run(ctx, plan, archive.RunOptions{})
}

func advancedRunOK(t *testing.T, e *Engine, plan archive.OperationPlan, p Prompter) archive.RunResult {
	t.Helper()
	res, err := advancedRun(t, e, plan, p)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res
}

// oracleRunQuiet runs 7zz with an empty stdin so a password prompt ends at EOF
// instead of hanging; it returns the combined output and the exit error.
func oracleRunQuiet(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(oracle7zz(t), args...)
	cmd.Stdin = strings.NewReader("")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// oracleCanListWithoutPassword reports whether 7zz can list the archive with no
// password supplied.
func oracleCanListWithoutPassword(t *testing.T, arc string) bool {
	t.Helper()
	_, err := oracleRunQuiet(t, "l", "-slt", arc)
	return err == nil
}

// oracleCanTestWithoutPassword reports whether 7zz can test the archive with
// no password supplied.
func oracleCanTestWithoutPassword(t *testing.T, arc string) bool {
	t.Helper()
	_, err := oracleRunQuiet(t, "t", arc)
	return err == nil
}

func oracleMethodOf(t *testing.T, arc, password, path string) string {
	t.Helper()
	out := writeOracleListing(t, arc, password)
	method := ""
	cur := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Path = ") {
			cur = strings.TrimPrefix(line, "Path = ")
		}
		if cur == path && strings.HasPrefix(line, "Method = ") {
			method = strings.TrimPrefix(line, "Method = ")
		}
	}
	return method
}

func TestAdvancedUpdatePasswordSet(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	for _, format := range []archive.Format{archive.FormatZip, archive.Format7z} {
		t.Run(string(format), func(t *testing.T) {
			_, _, target, arc := updateFixture(t, format)
			before := updateFileSHA256(t, arc)
			u := &archive.UpdateRequest{PasswordMode: archive.UpdatePasswordSet}
			plan := advancedPlanOK(t, e, arc, target, u, nil)
			if plan.Update == nil || plan.Update.PasswordMode != archive.UpdatePasswordSet {
				t.Fatalf("plan update = %+v", plan.Update)
			}
			if plan.Update.Cipher != archive.EncryptionAES256 {
				t.Fatalf("plan cipher = %q, want aes256", plan.Update.Cipher)
			}
			if format == archive.Format7z && !plan.Update.EncryptHeaders {
				t.Fatal("7z set plan did not default to header encryption")
			}
			if format == archive.FormatZip && plan.Update.EncryptHeaders {
				t.Fatal("ZIP set plan unexpectedly asked for header encryption")
			}
			raw := plannerPlanJSON(t, plan)
			if strings.Contains(raw, "NewPass-2") || strings.Contains(raw, `"password":`) {
				t.Fatalf("plan JSON leaked a credential: %s", raw)
			}
			var kinds []string
			var mu sync.Mutex
			runP := func(_ context.Context, p Prompt) (Secret, error) {
				mu.Lock()
				kinds = append(kinds, p.Kind)
				mu.Unlock()
				return NewSecret([]byte("NewPass-2")), nil
			}
			res, rerr := advancedRun(t, e, plan, promptFunc(runP))
			if rerr != nil {
				t.Fatalf("Run: %v (prompt kinds=%v)", rerr, kinds)
			}
			updateAssertCompleted(t, res, 2, 1, arc, target)
			if len(kinds) != 1 || kinds[0] != updateNewPasswordPrompt {
				t.Fatalf("run prompts = %v, want one newPassword", kinds)
			}
			if updateFileSHA256(t, arc) == before {
				t.Fatal("the archive was not rewritten")
			}
			if got := updateExtractFile(t, arc, "NewPass-2", "a.txt"); got != "alpha original" {
				t.Fatalf("a.txt = %q", got)
			}
			if got := updateExtractFile(t, arc, "NewPass-2", "dir/b.txt"); got != "bravo original" {
				t.Fatalf("dir/b.txt = %q", got)
			}
			if format == archive.Format7z {
				if oracleCanListWithoutPassword(t, arc) {
					t.Fatal("7z set default archive lists without a password (headers not encrypted)")
				}
			} else {
				if !oracleCanListWithoutPassword(t, arc) {
					t.Fatal("ZIP set archive does not list without a password")
				}
				if oracleCanTestWithoutPassword(t, arc) {
					t.Fatal("ZIP set archive tests without a password")
				}
				if m := oracleMethodOf(t, arc, "NewPass-2", "a.txt"); !strings.Contains(m, "AES-256") {
					t.Fatalf("a.txt method = %q, want AES-256", m)
				}
			}
		})
	}
}

func TestAdvancedUpdate7zHeaderOptOut(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	_, _, target, arc := updateFixture(t, archive.Format7z)
	off := false
	plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{PasswordMode: archive.UpdatePasswordSet, EncryptHeaders: &off}, nil)
	if plan.Update == nil || plan.Update.EncryptHeaders {
		t.Fatalf("plan headers = %+v, want false", plan.Update)
	}
	var kinds []string
	advancedRunOK(t, e, plan, updatePasswordPrompter("NewPass-2", &kinds))
	if len(kinds) != 1 || kinds[0] != updateNewPasswordPrompt {
		t.Fatalf("run prompts = %v", kinds)
	}
	if !oracleCanListWithoutPassword(t, arc) {
		t.Fatal("7z he=off archive does not list without a password")
	}
	if oracleCanTestWithoutPassword(t, arc) {
		t.Fatal("7z he=off archive tests without a password")
	}
	if got := updateExtractFile(t, arc, "NewPass-2", "dir/b.txt"); got != "bravo original" {
		t.Fatalf("dir/b.txt = %q", got)
	}
}

func TestAdvancedUpdatePasswordNone(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	for _, format := range []archive.Format{archive.FormatZip, archive.Format7z} {
		t.Run(string(format), func(t *testing.T) {
			_, target, arc := updateEncryptedFixture(t, format, "OldPass-1")
			// Planning an encrypted archive asks the source role.
			var planKinds []string
			plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{PasswordMode: archive.UpdatePasswordNone}, updatePasswordPrompter("OldPass-1", &planKinds))
			for _, k := range planKinds {
				if k == updateNewPasswordPrompt {
					t.Fatalf("Plan asked the new role for an old archive: %v", planKinds)
				}
			}
			if plan.Update == nil || plan.Update.PasswordMode != archive.UpdatePasswordNone {
				t.Fatalf("plan update = %+v", plan.Update)
			}
			var runKinds []string
			res := advancedRunOK(t, e, plan, updatePasswordPrompter("OldPass-1", &runKinds))
			updateAssertCompleted(t, res, 2, 1, arc, target)
			for _, k := range runKinds {
				if k == updateNewPasswordPrompt {
					t.Fatalf("none run asked for a new password: %v", runKinds)
				}
			}
			if len(runKinds) == 0 {
				t.Fatal("none run did not ask for the old password")
			}
			if !oracleCanTestWithoutPassword(t, arc) {
				t.Fatal("decrypted archive still needs a password")
			}
			if got := updateExtractFile(t, arc, "", "a.txt"); got != "alpha original" {
				t.Fatalf("a.txt = %q", got)
			}
			if got := updateExtractFile(t, arc, "", "dir/b.txt"); got != "bravo original" {
				t.Fatalf("dir/b.txt = %q", got)
			}
			if format == archive.FormatZip {
				if m := oracleMethodOf(t, arc, "", "a.txt"); strings.Contains(m, "AES") {
					t.Fatalf("a.txt still encrypted: %q", m)
				}
			}
		})
	}
}

func TestAdvancedUpdateNoneOnPlainIsIdempotent(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	for _, format := range []archive.Format{archive.FormatZip, archive.Format7z} {
		t.Run(string(format), func(t *testing.T) {
			_, _, target, arc := updateFixture(t, format)
			var planKinds []string
			plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{PasswordMode: archive.UpdatePasswordNone}, updatePasswordPrompter("unused", &planKinds))
			if len(planKinds) != 0 {
				t.Fatalf("plain none plan asked for passwords: %v", planKinds)
			}
			var runKinds []string
			res := advancedRunOK(t, e, plan, updatePasswordPrompter("unused", &runKinds))
			updateAssertCompleted(t, res, 2, 1, arc, target)
			if len(runKinds) != 0 {
				t.Fatalf("plain none run asked for passwords: %v", runKinds)
			}
			if got := updateExtractFile(t, arc, "", "a.txt"); got != "alpha original" {
				t.Fatalf("a.txt = %q", got)
			}
		})
	}
}

// --- raw ZIP helpers (Go archive/zip keeps comment bytes verbatim) ---------

type zipRawItem struct {
	Name    string
	Comment []byte
	Data    string
}

// zipWriteRaw creates a ZIP with python3 so its metadata (host system, POSIX
// mode, DOS time) matches the archives the rest of the update tests use; Go's
// archive/zip writes different creator attributes that the SDK normalizes.
func zipWriteRaw(t *testing.T, path string, rootComment []byte, items []zipRawItem) {
	t.Helper()
	type pyItem struct {
		Name    string `json:"name"`
		Data    string `json:"data"`
		Comment string `json:"comment"`
	}
	payload := struct {
		Root  string   `json:"root"`
		Items []pyItem `json:"items"`
	}{Root: base64.StdEncoding.EncodeToString(rootComment)}
	for _, it := range items {
		payload.Items = append(payload.Items, pyItem{
			Name:    it.Name,
			Data:    base64.StdEncoding.EncodeToString([]byte(it.Data)),
			Comment: base64.StdEncoding.EncodeToString(it.Comment),
		})
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	script := `import sys, zipfile, base64, json
d = json.loads(sys.argv[2])
with zipfile.ZipFile(sys.argv[1], 'w') as z:
    for it in d['items']:
        zi = zipfile.ZipInfo(it['name'])
        zi.comment = base64.b64decode(it['comment'])
        z.writestr(zi, base64.b64decode(it['data']))
    z.comment = base64.b64decode(d['root'])
`
	cmd := exec.Command("python3", "-c", script, path, string(raw))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("python zip %s: %v\n%s", filepath.Base(path), err, out)
	}
}

func zipReadRaw(t *testing.T, path string) (root []byte, comments map[string][]byte) {
	t.Helper()
	r, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("open zip %s: %v", filepath.Base(path), err)
	}
	defer r.Close()
	root = []byte(r.Comment)
	comments = make(map[string][]byte, len(r.File))
	for _, f := range r.File {
		comments[f.Name] = []byte(f.Comment)
	}
	return root, comments
}

func advancedRawIndex(t *testing.T, e *Engine, archivePath, path, password string) uint32 {
	t.Helper()
	src, err := NewFileSource(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := shortCtx(t)
	if password != "" {
		ctx = WithPrompter(ctx, updatePasswordPrompter(password, new([]string)))
	}
	raw, eerr := e.client.inspectRawLimited(ctx, src, e.listingLimits())
	if eerr != nil {
		t.Fatalf("inspectRawLimited: %v", eerr)
	}
	for _, it := range raw.Items {
		if it.Path == path {
			return it.Index
		}
	}
	t.Fatalf("path %q not in raw listing of %s", path, filepath.Base(archivePath))
	return 0
}

func TestAdvancedUpdateCopies(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	for _, format := range []archive.Format{archive.FormatZip, archive.Format7z} {
		t.Run(string(format), func(t *testing.T) {
			_, _, target, arc := updateFixture(t, format)
			idxA := updateRawIndex(t, e, arc, "a.txt")
			idxDir := updateRawIndex(t, e, arc, "dir")
			plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{
				Copies: []archive.UpdateCopy{{SourceIndex: idxA, Path: "copy.txt"}, {SourceIndex: idxDir, Path: "dup"}},
			}, nil)
			res := advancedRunOK(t, e, plan, nil)
			updateAssertCompleted(t, res, 4, 2, arc, target)
			updateAssertPaths(t, arc, "", []string{"a.txt", "copy.txt", "dir", "dir/b.txt", "dup", "dup/b.txt"}, nil)
			if got := updateExtractFile(t, arc, "", "copy.txt"); got != "alpha original" {
				t.Fatalf("copy.txt = %q", got)
			}
			if got := updateExtractFile(t, arc, "", "dup/b.txt"); got != "bravo original" {
				t.Fatalf("dup/b.txt = %q", got)
			}
			if got := updateExtractFile(t, arc, "", "a.txt"); got != "alpha original" {
				t.Fatalf("a.txt = %q", got)
			}
		})
	}
}

func TestAdvancedUpdateCopyWithDeleteAndRename(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	t.Run("copy and delete source", func(t *testing.T) {
		_, _, target, arc := updateFixture(t, archive.FormatZip)
		idxA := updateRawIndex(t, e, arc, "a.txt")
		plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{
			DeleteIndices: []uint32{idxA},
			Copies:        []archive.UpdateCopy{{SourceIndex: idxA, Path: "copy.txt"}},
		}, nil)
		res := advancedRunOK(t, e, plan, nil)
		updateAssertCompleted(t, res, 2, 1, arc, target)
		updateAssertPaths(t, arc, "", []string{"copy.txt", "dir", "dir/b.txt"}, []string{"a.txt"})
		if got := updateExtractFile(t, arc, "", "copy.txt"); got != "alpha original" {
			t.Fatalf("copy.txt = %q", got)
		}
	})
	t.Run("copy and rename source", func(t *testing.T) {
		_, _, target, arc := updateFixture(t, archive.FormatZip)
		idxA := updateRawIndex(t, e, arc, "a.txt")
		plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{
			Renames: []archive.UpdateRename{{Index: idxA, Path: "renamed.txt"}},
			Copies:  []archive.UpdateCopy{{SourceIndex: idxA, Path: "copy.txt"}},
		}, nil)
		res := advancedRunOK(t, e, plan, nil)
		updateAssertCompleted(t, res, 3, 1, arc, target)
		updateAssertPaths(t, arc, "", []string{"renamed.txt", "copy.txt", "dir", "dir/b.txt"}, []string{"a.txt"})
		for _, name := range []string{"renamed.txt", "copy.txt"} {
			if got := updateExtractFile(t, arc, "", name); got != "alpha original" {
				t.Fatalf("%s = %q", name, got)
			}
		}
	})
}

func TestAdvancedUpdateMultiComments(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	_, _, target, arc := updateFixture(t, archive.FormatZip)
	idxA := updateRawIndex(t, e, arc, "a.txt")
	idxB := updateRawIndex(t, e, arc, "dir/b.txt")
	plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{
		Comments: []archive.UpdateComment{{Index: idxA, Comment: "first comment"}, {Index: idxB, Comment: "second comment"}},
	}, nil)
	res := advancedRunOK(t, e, plan, nil)
	updateAssertCompleted(t, res, 2, 1, arc, target)
	_, comments := zipReadRaw(t, arc)
	if string(comments["a.txt"]) != "first comment" {
		t.Fatalf("a.txt comment = %q", comments["a.txt"])
	}
	if string(comments["dir/b.txt"]) != "second comment" {
		t.Fatalf("dir/b.txt comment = %q", comments["dir/b.txt"])
	}
	if got := updateExtractFile(t, arc, "", "a.txt"); got != "alpha original" {
		t.Fatalf("a.txt = %q", got)
	}
	if got := updateExtractFile(t, arc, "", "dir/b.txt"); got != "bravo original" {
		t.Fatalf("dir/b.txt = %q", got)
	}
}

func TestAdvancedUpdateCommentWithDeleteAndRename(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	t.Run("comment plus delete other item", func(t *testing.T) {
		_, _, target, arc := updateFixture(t, archive.FormatZip)
		idxA := updateRawIndex(t, e, arc, "a.txt")
		idxB := updateRawIndex(t, e, arc, "dir/b.txt")
		plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{
			DeleteIndices: []uint32{idxB},
			Comments:      []archive.UpdateComment{{Index: idxA, Comment: "kept"}},
		}, nil)
		res := advancedRunOK(t, e, plan, nil)
		updateAssertCompleted(t, res, 1, 1, arc, target)
		_, comments := zipReadRaw(t, arc)
		if string(comments["a.txt"]) != "kept" {
			t.Fatalf("a.txt comment = %q", comments["a.txt"])
		}
		updateAssertPaths(t, arc, "", []string{"a.txt", "dir"}, []string{"dir/b.txt"})
	})
	t.Run("comment plus rename other item", func(t *testing.T) {
		_, _, target, arc := updateFixture(t, archive.FormatZip)
		idxA := updateRawIndex(t, e, arc, "a.txt")
		idxB := updateRawIndex(t, e, arc, "dir/b.txt")
		plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{
			Renames:  []archive.UpdateRename{{Index: idxB, Path: "dir/c.txt"}},
			Comments: []archive.UpdateComment{{Index: idxA, Comment: "kept"}},
		}, nil)
		res := advancedRunOK(t, e, plan, nil)
		updateAssertCompleted(t, res, 2, 1, arc, target)
		_, comments := zipReadRaw(t, arc)
		if string(comments["a.txt"]) != "kept" {
			t.Fatalf("a.txt comment = %q", comments["a.txt"])
		}
		updateAssertPaths(t, arc, "", []string{"a.txt", "dir", "dir/c.txt"}, []string{"dir/b.txt"})
	})
	t.Run("7z comments are rejected at plan", func(t *testing.T) {
		_, _, target, arc := updateFixture(t, archive.Format7z)
		idxA := updateRawIndex(t, e, arc, "a.txt")
		idxB := updateRawIndex(t, e, arc, "dir/b.txt")
		_, err := advancedPlan(t, e, arc, target, &archive.UpdateRequest{
			Comments: []archive.UpdateComment{{Index: idxA, Comment: "no 7z comments"}, {Index: idxB, Comment: "still no"}},
		}, nil)
		if err == nil {
			t.Fatal("7z item comment was accepted at plan")
		}
	})
	t.Run("comment on deleted item is rejected", func(t *testing.T) {
		_, _, target, arc := updateFixture(t, archive.FormatZip)
		idxA := updateRawIndex(t, e, arc, "a.txt")
		_, err := advancedPlan(t, e, arc, target, &archive.UpdateRequest{
			DeleteIndices: []uint32{idxA},
			Comments:      []archive.UpdateComment{{Index: idxA, Comment: "gone"}},
		}, nil)
		if err == nil {
			t.Fatal("comment on a deleted item was accepted")
		}
	})
}

func TestAdvancedUpdateInputsWithCommentAndPassword(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	root, _, target, arc := updateFixture(t, archive.FormatZip)
	idxA := updateRawIndex(t, e, arc, "a.txt")
	newC := updateNewInput(t, root, "c.txt", "charlie new", time.Now())
	plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{
		Mode:         archive.UpdateAddAndReplace,
		Inputs:       []archive.UpdateInput{{Source: newC, Path: "c.txt"}},
		Comments:     []archive.UpdateComment{{Index: idxA, Comment: "kept"}},
		PasswordMode: archive.UpdatePasswordSet,
	}, nil)
	var kinds []string
	res := advancedRunOK(t, e, plan, updatePasswordPrompter("NewPass-2", &kinds))
	updateAssertCompleted(t, res, 3, 1, arc, target)
	if len(kinds) != 1 || kinds[0] != updateNewPasswordPrompt {
		t.Fatalf("run prompts = %v, want one newPassword", kinds)
	}
	if got := updateExtractFile(t, arc, "NewPass-2", "c.txt"); got != "charlie new" {
		t.Fatalf("c.txt = %q", got)
	}
	if got := updateExtractFile(t, arc, "NewPass-2", "a.txt"); got != "alpha original" {
		t.Fatalf("a.txt = %q", got)
	}
	if got := updateExtractFile(t, arc, "NewPass-2", "dir/b.txt"); got != "bravo original" {
		t.Fatalf("dir/b.txt = %q", got)
	}
	if oracleCanTestWithoutPassword(t, arc) {
		t.Fatal("archive tests without the new password")
	}
}

func TestAdvancedUpdateEncryptedMultiCommentWrongPassword(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	_, target, arc := updateEncryptedFixture(t, archive.FormatZip, "OldPass-1")
	before := updateFileSHA256(t, arc)
	idxA := advancedRawIndex(t, e, arc, "a.txt", "OldPass-1")
	idxB := advancedRawIndex(t, e, arc, "dir/b.txt", "OldPass-1")
	var planKinds []string
	plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{
		Comments: []archive.UpdateComment{{Index: idxA, Comment: "one"}, {Index: idxB, Comment: "two"}},
	}, updatePasswordPrompter("OldPass-1", &planKinds))
	for _, k := range planKinds {
		if k == updateNewPasswordPrompt {
			t.Fatalf("Plan asked the new role: %v", planKinds)
		}
	}
	var runKinds []string
	if _, err := advancedRun(t, e, plan, updatePasswordPrompter("WrongPass", &runKinds)); err == nil {
		t.Fatal("wrong old password succeeded")
	}
	if updateFileSHA256(t, arc) != before {
		t.Fatal("a failed comment chain modified the source archive")
	}
	updateAssertOnlyArchive(t, target, filepath.Base(arc))
}

func TestAdvancedUpdateUnsafeOldPaths(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	newUnsafeArchive := func(t *testing.T) (target, arc string) {
		t.Helper()
		root := t.TempDir()
		target = filepath.Join(root, "target")
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		arc = filepath.Join(target, "unsafe.zip")
		zipWriteRaw(t, arc, nil, []zipRawItem{
			{Name: "../evil.txt", Data: "evil"},
			{Name: "safe.txt", Data: "safe"},
		})
		return target, arc
	}
	t.Run("delete repairs unsafe path", func(t *testing.T) {
		target, arc := newUnsafeArchive(t)
		idxEvil := advancedRawIndex(t, e, arc, "../evil.txt", "")
		plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{DeleteIndices: []uint32{idxEvil}}, nil)
		res := advancedRunOK(t, e, plan, nil)
		updateAssertCompleted(t, res, 1, 0, arc, target)
		updateAssertPaths(t, arc, "", []string{"safe.txt"}, []string{"../evil.txt"})
		if got := updateExtractFile(t, arc, "", "safe.txt"); got != "safe" {
			t.Fatalf("safe.txt = %q", got)
		}
	})
	t.Run("rename repairs unsafe path", func(t *testing.T) {
		target, arc := newUnsafeArchive(t)
		idxEvil := advancedRawIndex(t, e, arc, "../evil.txt", "")
		plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{
			Renames: []archive.UpdateRename{{Index: idxEvil, Path: "fixed.txt"}},
		}, nil)
		res := advancedRunOK(t, e, plan, nil)
		updateAssertCompleted(t, res, 2, 0, arc, target)
		updateAssertPaths(t, arc, "", []string{"fixed.txt", "safe.txt"}, []string{"../evil.txt"})
		if got := updateExtractFile(t, arc, "", "fixed.txt"); got != "evil" {
			t.Fatalf("fixed.txt = %q", got)
		}
	})
	t.Run("unrepaired unsafe path rejects inputs", func(t *testing.T) {
		root, target, arc := func() (string, string, string) {
			target, arc := newUnsafeArchive(t)
			return filepath.Dir(target), target, arc
		}()
		newC := updateNewInput(t, root, "c.txt", "charlie", time.Now())
		_, err := advancedPlan(t, e, arc, target, &archive.UpdateRequest{
			Mode:   archive.UpdateAddAndReplace,
			Inputs: []archive.UpdateInput{{Source: newC, Path: "c.txt"}},
		}, nil)
		if err == nil {
			t.Fatal("inputs on an unrepaired unsafe archive were accepted")
		}
	})
	t.Run("unrepaired unsafe path rejects comments", func(t *testing.T) {
		target, arc := newUnsafeArchive(t)
		idxSafe := advancedRawIndex(t, e, arc, "safe.txt", "")
		_, err := advancedPlan(t, e, arc, target, &archive.UpdateRequest{
			Comments: []archive.UpdateComment{{Index: idxSafe, Comment: "c"}},
		}, nil)
		if err == nil {
			t.Fatal("comments on an unrepaired unsafe archive were accepted")
		}
	})
	t.Run("unrepaired unsafe path rejects copy of unsafe item", func(t *testing.T) {
		target, arc := newUnsafeArchive(t)
		idxEvil := advancedRawIndex(t, e, arc, "../evil.txt", "")
		_, err := advancedPlan(t, e, arc, target, &archive.UpdateRequest{
			Copies: []archive.UpdateCopy{{SourceIndex: idxEvil, Path: "copy.txt"}},
		}, nil)
		if err == nil {
			t.Fatal("copy of an unsafe archive path was accepted")
		}
	})
}

func TestAdvancedUpdateZipRawCommentPreservation(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	newArchive := func(t *testing.T, rootComment []byte, items []zipRawItem) (root, target, arc string) {
		t.Helper()
		root = t.TempDir()
		target = filepath.Join(root, "target")
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		arc = filepath.Join(target, "comments.zip")
		zipCreate(t, arc, items)
		comments := make(map[string][]byte, len(items))
		for _, it := range items {
			comments[it.Name] = it.Comment
		}
		zipInjectComments(t, arc, rootComment, comments)
		return root, target, arc
	}
	rootComment := []byte("root-comment-NUL\x00tail")
	items := func() []zipRawItem {
		return []zipRawItem{
			{Name: "a.txt", Comment: []byte("item-comment-NUL\x00tail"), Data: "alpha"},
			{Name: "b.txt", Comment: []byte("plain-item-comment"), Data: "bravo"},
		}
	}
	t.Run("basic update step preserves raw NUL bytes", func(t *testing.T) {
		root, target, arc := newArchive(t, rootComment, items())
		newC := updateNewInput(t, root, "c.txt", "charlie", time.Now())
		res := updateRunRequest(t, e, arc, target, &archive.UpdateRequest{
			Mode:   archive.UpdateAddAndReplace,
			Inputs: []archive.UpdateInput{{Source: newC, Path: "c.txt"}},
		})
		updateAssertCompleted(t, res, 3, 0, arc, target)
		gotRoot, comments := zipReadRaw(t, arc)
		if !bytes.Equal(gotRoot, rootComment) {
			t.Fatalf("root comment = %q, want %q", gotRoot, rootComment)
		}
		if !bytes.Equal(comments["a.txt"], items()[0].Comment) {
			t.Fatalf("a.txt comment = %q, want %q", comments["a.txt"], items()[0].Comment)
		}
		if string(comments["b.txt"]) != "plain-item-comment" {
			t.Fatalf("b.txt comment = %q", comments["b.txt"])
		}
	})
	t.Run("set rebuild refuses an item with a NUL comment tail", func(t *testing.T) {
		_, target, arc := newArchive(t, rootComment, items())
		before := updateFileSHA256(t, arc)
		// The raw NUL tail is invisible in the metadata listing; Plan parses the
		// central directory and refuses before any write.
		_, err := advancedPlan(t, e, arc, target, &archive.UpdateRequest{PasswordMode: archive.UpdatePasswordSet}, nil)
		if err == nil {
			t.Fatal("set rebuild plan accepted an item NUL comment tail")
		}
		if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("error = %v (code %s), want Unsupported", err, code)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("refused rebuild modified the source archive")
		}
		updateAssertOnlyArchive(t, target, filepath.Base(arc))
	})
	t.Run("set rebuild of a copy of a NUL comment item is refused", func(t *testing.T) {
		_, target, arc := newArchive(t, rootComment, items())
		before := updateFileSHA256(t, arc)
		idxA := advancedRawIndex(t, e, arc, "a.txt", "")
		// Copies inherit the source comment, so a NUL tail is refused at Plan
		// exactly like a retained item; copies are not exempt.
		_, err := advancedPlan(t, e, arc, target, &archive.UpdateRequest{
			Copies:       []archive.UpdateCopy{{SourceIndex: idxA, Path: "copy.txt"}},
			PasswordMode: archive.UpdatePasswordSet,
		}, nil)
		if err == nil {
			t.Fatal("copy of a NUL comment item was accepted at plan")
		}
		if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("error = %v (code %s), want Unsupported", err, code)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("refused copy rebuild modified the source archive")
		}
	})
	t.Run("set rebuild with inputs refuses a retained NUL comment item", func(t *testing.T) {
		root, target, arc := newArchive(t, rootComment, items())
		newC := updateNewInput(t, root, "c.txt", "charlie", time.Now())
		_, err := advancedPlan(t, e, arc, target, &archive.UpdateRequest{
			Mode:         archive.UpdateAddAndReplace,
			Inputs:       []archive.UpdateInput{{Source: newC, Path: "c.txt"}},
			PasswordMode: archive.UpdatePasswordSet,
		}, nil)
		if err == nil {
			t.Fatal("inputs plus set rebuild with a retained NUL comment was accepted at plan")
		}
		if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("error = %v (code %s), want Unsupported", err, code)
		}
	})
	t.Run("copy of a NUL comment item is allowed once a new comment replaces the tail", func(t *testing.T) {
		_, target, arc := newArchive(t, rootComment, items())
		idxA := advancedRawIndex(t, e, arc, "a.txt", "")
		plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{
			Comments:     []archive.UpdateComment{{Index: idxA, Comment: "clean"}},
			Copies:       []archive.UpdateCopy{{SourceIndex: idxA, Path: "copy.txt"}},
			PasswordMode: archive.UpdatePasswordSet,
		}, nil)
		res := advancedRunOK(t, e, plan, updatePasswordPrompter("NewPass-2", new([]string)))
		updateAssertCompleted(t, res, 3, 0, arc, target)
		gotRoot, comments := zipReadRaw(t, arc)
		if !bytes.Equal(gotRoot, rootComment) {
			t.Fatalf("root comment = %q, want %q", gotRoot, rootComment)
		}
		if string(comments["a.txt"]) != "clean" || string(comments["copy.txt"]) != "clean" {
			t.Fatalf("comments = %q / %q", comments["a.txt"], comments["copy.txt"])
		}
		if string(comments["b.txt"]) != "plain-item-comment" {
			t.Fatalf("b.txt comment = %q", comments["b.txt"])
		}
	})
	t.Run("delete of the NUL item lets the rebuild keep the root raw comment", func(t *testing.T) {
		_, target, arc := newArchive(t, rootComment, items())
		idxA := advancedRawIndex(t, e, arc, "a.txt", "")
		plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{
			DeleteIndices: []uint32{idxA},
			PasswordMode:  archive.UpdatePasswordSet,
		}, nil)
		var kinds []string
		res := advancedRunOK(t, e, plan, updatePasswordPrompter("NewPass-2", &kinds))
		updateAssertCompleted(t, res, 1, 0, arc, target)
		gotRoot, comments := zipReadRaw(t, arc)
		if !bytes.Equal(gotRoot, rootComment) {
			t.Fatalf("root comment = %q, want %q", gotRoot, rootComment)
		}
		if string(comments["b.txt"]) != "plain-item-comment" {
			t.Fatalf("b.txt comment = %q", comments["b.txt"])
		}
		if _, ok := comments["a.txt"]; ok {
			t.Fatal("a.txt survived the delete")
		}
		if got := updateExtractFile(t, arc, "NewPass-2", "b.txt"); got != "bravo" {
			t.Fatalf("b.txt = %q", got)
		}
	})
	t.Run("multiple comments replace NUL tails and keep the root raw comment", func(t *testing.T) {
		_, target, arc := newArchive(t, rootComment, items())
		idxA := advancedRawIndex(t, e, arc, "a.txt", "")
		idxB := advancedRawIndex(t, e, arc, "b.txt", "")
		plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{
			Comments: []archive.UpdateComment{{Index: idxA, Comment: "clean one"}, {Index: idxB, Comment: "clean two"}},
		}, nil)
		res := advancedRunOK(t, e, plan, nil)
		updateAssertCompleted(t, res, 2, 0, arc, target)
		gotRoot, comments := zipReadRaw(t, arc)
		if !bytes.Equal(gotRoot, rootComment) {
			t.Fatalf("root comment = %q, want %q", gotRoot, rootComment)
		}
		if string(comments["a.txt"]) != "clean one" || string(comments["b.txt"]) != "clean two" {
			t.Fatalf("comments = %q / %q", comments["a.txt"], comments["b.txt"])
		}
	})
	t.Run("comment on NUL item plus delete of the other keeps the root raw comment", func(t *testing.T) {
		_, target, arc := newArchive(t, rootComment, items())
		idxA := advancedRawIndex(t, e, arc, "a.txt", "")
		idxB := advancedRawIndex(t, e, arc, "b.txt", "")
		plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{
			DeleteIndices: []uint32{idxB},
			Comments:      []archive.UpdateComment{{Index: idxA, Comment: "clean"}},
		}, nil)
		res := advancedRunOK(t, e, plan, nil)
		updateAssertCompleted(t, res, 1, 0, arc, target)
		gotRoot, comments := zipReadRaw(t, arc)
		if !bytes.Equal(gotRoot, rootComment) {
			t.Fatalf("root comment = %q, want %q", gotRoot, rootComment)
		}
		if string(comments["a.txt"]) != "clean" {
			t.Fatalf("a.txt comment = %q", comments["a.txt"])
		}
	})
	t.Run("rebuild of an archive with only a root NUL comment preserves it byte for byte", func(t *testing.T) {
		_, target, arc := newArchive(t, rootComment, []zipRawItem{
			{Name: "a.txt", Comment: []byte("plain-item-comment"), Data: "alpha"},
			{Name: "b.txt", Data: "bravo"},
		})
		plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{PasswordMode: archive.UpdatePasswordSet}, nil)
		res := advancedRunOK(t, e, plan, updatePasswordPrompter("NewPass-2", new([]string)))
		updateAssertCompleted(t, res, 2, 0, arc, target)
		gotRoot, comments := zipReadRaw(t, arc)
		if !bytes.Equal(gotRoot, rootComment) {
			t.Fatalf("root comment = %q, want %q", gotRoot, rootComment)
		}
		if string(comments["a.txt"]) != "plain-item-comment" {
			t.Fatalf("a.txt comment = %q", comments["a.txt"])
		}
		if got := updateExtractFile(t, arc, "NewPass-2", "b.txt"); got != "bravo" {
			t.Fatalf("b.txt = %q", got)
		}
	})
}

// zipCreate builds a canonical 7zz ZIP (NTFS times, POSIX modes) from items.
func zipCreate(t *testing.T, path string, items []zipRawItem) {
	t.Helper()
	src := t.TempDir()
	names := make([]string, 0, len(items))
	for _, it := range items {
		if err := os.WriteFile(filepath.Join(src, it.Name), []byte(it.Data), 0o644); err != nil {
			t.Fatal(err)
		}
		names = append(names, it.Name)
	}
	publishOracleArchive(t, filepath.Dir(path), src, filepath.Base(path), []string{"-tzip", "-mx=5"}, names...)
}

// zipInjectComments rewrites the central directory of an existing ZIP to set
// the root and per-item comments without touching local headers, data or
// metadata. Comments are raw bytes (including NUL tails).
func zipInjectComments(t *testing.T, path string, root []byte, comments map[string][]byte) {
	t.Helper()
	cm := make(map[string]string, len(comments))
	for name, c := range comments {
		cm[name] = base64.StdEncoding.EncodeToString(c)
	}
	cmJSON, err := json.Marshal(cm)
	if err != nil {
		t.Fatal(err)
	}
	script := `import sys, json, base64, struct
path, root_b64, comments_b64 = sys.argv[1], sys.argv[2], sys.argv[3]
data = bytearray(open(path, "rb").read())
i = data.rfind(b"PK\x05\x06")
assert i >= 0, "no EOCD"
cd_size, cd_off = struct.unpack_from("<II", data, i + 12)
comment_len = struct.unpack_from("<H", data, i + 20)[0]
assert i + 22 + comment_len == len(data), "trailing data"
assert cd_off != 0xFFFFFFFF, "zip64 is not supported by this helper"
entries = []
pos = cd_off
end = cd_off + cd_size
while pos < end:
    assert data[pos:pos+4] == b"PK\x01\x02", pos
    nlen, elen, clen = struct.unpack_from("<HHH", data, pos + 28)
    name = bytes(data[pos + 46:pos + 46 + nlen])
    entries.append((name, pos, nlen, elen))
    pos += 46 + nlen + elen + clen
assert pos == end
comments = {k.encode(): base64.b64decode(v) for k, v in json.loads(comments_b64).items()}
new_cd = bytearray()
for name, pos, nlen, elen in entries:
    fixed = bytearray(data[pos:pos + 46])
    extra = bytes(data[pos + 46 + nlen:pos + 46 + nlen + elen])
    c = comments.get(name, b"")
    struct.pack_into("<H", fixed, 32, len(c))
    new_cd += fixed + name + extra + c
root = base64.b64decode(root_b64)
new_eocd = bytearray(data[i:i + 22])
struct.pack_into("<II", new_eocd, 12, len(new_cd), cd_off)
struct.pack_into("<H", new_eocd, 20, len(root))
out = data[:cd_off] + new_cd + new_eocd + root
open(path, "wb").write(out)
`
	cmd := exec.Command("python3", "-c", script, path, base64.StdEncoding.EncodeToString(root), string(cmJSON))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("python inject comments %s: %v\n%s", filepath.Base(path), err, out)
	}
}

func TestProbeCommentOnDOSTimeZip(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	arc := filepath.Join(target, "dos.zip")
	zipWriteRaw(t, arc, nil, []zipRawItem{{Name: "a.txt", Data: "alpha"}, {Name: "b.txt", Data: "bravo"}})
	before := updateFileSHA256(t, arc)
	idxA := advancedRawIndex(t, e, arc, "a.txt", "")
	res, err := advancedRun(t, e, advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{Comments: []archive.UpdateComment{{Index: idxA, Comment: "hello"}}}, nil), nil)
	t.Logf("single comment on DOS-time zip: res=%+v err=%v sourceSame=%v", res.Status, err, updateFileSHA256(t, arc) == before)
	if err == nil {
		_, comments := zipReadRaw(t, arc)
		t.Logf("comment=%q", comments["a.txt"])
	}
}

func TestUpdateRebuildCeilings(t *testing.T) {
	budgetFor := func(r int64) runBudget {
		return runBudget{policy: resourcebudget.Policy{MaxRunBytes: r}}
	}
	type want struct {
		aout, newDecode, maxPeak int64
	}
	cases := []struct {
		name       string
		r, o, d, v int64
		want       want
	}{
		{"lead example 100/40/30/30", 100, 40, 30, 30, want{15, 30, 100}},
		{"odd window", 101, 40, 30, 30, want{15, 31, 100}},
		{"zero payload floor", 100, 40, 0, 0, want{29, 2, 98}},
		{"one byte payload", 100, 40, 0, 1, want{29, 2, 99}},
		{"decode smaller than payload", 100, 40, 10, 30, want{15, 30, 100}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := budgetFor(tc.r).UpdateRebuild(tc.o, tc.d, tc.v)
			if err != nil {
				t.Fatalf("UpdateRebuild: %v", err)
			}
			if got.SourceBytes != tc.o || got.DecodeBytes != tc.d || got.PayloadBytes != tc.v {
				t.Fatalf("echoed inputs = %+v", got)
			}
			if got.OutputCap != tc.want.aout || got.NewDecodeTotal != tc.want.newDecode || got.MaxPeakBytes != tc.want.maxPeak {
				t.Fatalf("ceilings = %+v, want %+v", got, tc.want)
			}
			if got.MaxPeakBytes > tc.r {
				t.Fatalf("max peak %d exceeds run limit %d", got.MaxPeakBytes, tc.r)
			}
		})
	}
	// Invalid and overflowing inputs are refused, never wrapped.
	bad := []struct {
		name       string
		r, o, d, v int64
		wantValue  int64
	}{
		{"zero old size", 100, 0, 0, 0, 0},
		{"negative decode", 100, 40, -1, 0, 0},
		{"decode above payload", 100, 40, 31, 30, 0},
		{"old size at limit", 100, 100, 0, 0, 100},
		{"old plus decode above limit", 100, 40, 61, 70, 101},
		{"old plus payload above limit", 100, 40, 0, 61, 101},
		{"window below two bytes", 42, 40, 0, 0, 43},
		{"overflow old plus decode", math.MaxInt64, math.MaxInt64 - 10, 20, 20, math.MaxInt64},
		{"overflow old plus payload", math.MaxInt64, 10, 0, math.MaxInt64 - 10, math.MaxInt64},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			_, err := budgetFor(tc.r).UpdateRebuild(tc.o, tc.d, tc.v)
			if err == nil {
				t.Fatalf("UpdateRebuild(%d,%d,%d,%d) succeeded", tc.r, tc.o, tc.d, tc.v)
			}
			var be *resourcebudget.BudgetError
			if tc.wantValue != 0 {
				if !errors.As(err, &be) {
					t.Fatalf("error = %v, want a budget error", err)
				}
				if be.Value != tc.wantValue {
					t.Fatalf("budget value = %d, want %d", be.Value, tc.wantValue)
				}
			}
		})
	}
}

func TestAdvancedUpdateRebuildSpoolLargerThanOutputCap(t *testing.T) {
	oracle7zz(t)
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	const payload = int64(1 << 20)
	if err := os.WriteFile(filepath.Join(src, "zero.bin"), make([]byte, payload), 0o644); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	arc := publishOracleArchive(t, target, src, "zero.7z", []string{"-m0=LZMA2", "-mx=1"}, "zero.bin")
	info, err := os.Stat(arc)
	if err != nil {
		t.Fatal(err)
	}
	const aout = int64(256 << 10)
	// R = O + V + 2*Aout + 1 gives Aout = floor((R-O-V)/2) = 256 KiB and
	// NewDecode = V + 1 = 1 MiB + 1. The native spool K is the full 1 MiB old
	// payload, so K > Aout; only the writer aggregate K+actualOutput <= W is
	// required, and actualOutput is a few KiB of compressed zeros <= Aout.
	runLimit := info.Size() + payload + 2*aout + 1
	if runLimit < 1<<20 {
		t.Fatalf("test run limit %d is below the policy minimum", runLimit)
	}
	policy := resourcebudget.Policy{
		MaxRunBytes: runLimit, SharedBytes: runLimit, MaxConcurrentRuns: 1,
		MaxEntries: 1000, MaxListingBytes: 1 << 20,
	}
	e := openUpdateEngine(t, &policy)
	plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{PasswordMode: archive.UpdatePasswordSet}, nil)
	res := advancedRunOK(t, e, plan, updatePasswordPrompter("NewPass-2", new([]string)))
	updateAssertCompleted(t, res, 1, 0, arc, target)
	if res.Bytes > aout {
		t.Fatalf("rebuilt archive %d bytes exceeds Aout %d", res.Bytes, aout)
	}
	if got := updateExtractFile(t, arc, "NewPass-2", "zero.bin"); int64(len(got)) != payload {
		t.Fatalf("zero.bin size = %d, want %d", len(got), payload)
	}
}

func TestAdvancedUpdateRebuildOutputExceedsOutputCap(t *testing.T) {
	oracle7zz(t)
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	const payload = int64(1 << 20)
	if err := os.WriteFile(filepath.Join(src, "random.bin"), deterministicBytes("rebuild-output-cap", int(payload)), 0o644); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	arc := publishOracleArchive(t, target, src, "random.7z", []string{"-m0=LZMA2", "-mx=1"}, "random.bin")
	info, err := os.Stat(arc)
	if err != nil {
		t.Fatal(err)
	}
	before := updateFileSHA256(t, arc)
	// R = O + 2*V + 64 KiB + 1: Aout ~= V/2 + 32 KiB, but the incompressible
	// output is about V bytes, so the host output check must refuse it. The
	// writer aggregate W = R-O still holds K + actualOutput (~2*V).
	runLimit := info.Size() + 2*payload + 64<<10 + 1
	policy := resourcebudget.Policy{
		MaxRunBytes: runLimit, SharedBytes: runLimit, MaxConcurrentRuns: 1,
		MaxEntries: 1000, MaxListingBytes: 1 << 20,
	}
	e := openUpdateEngine(t, &policy)
	plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{PasswordMode: archive.UpdatePasswordSet}, nil)
	_, rerr := advancedRun(t, e, plan, updatePasswordPrompter("NewPass-2", new([]string)))
	if rerr == nil {
		t.Fatal("rebuild output larger than Aout was accepted")
	}
	if code, _ := ErrorCodeOf(rerr); code != CodeQuotaExceeded {
		t.Fatalf("error = %v (code %s), want QuotaExceeded", rerr, code)
	}
	if updateFileSHA256(t, arc) != before {
		t.Fatal("refused rebuild modified the source archive")
	}
	updateAssertOnlyArchive(t, target, filepath.Base(arc))
}

func TestAdvancedUpdateSnapshotCleanupFailure(t *testing.T) {
	oracle7zz(t)
	t.Run("intermediate snapshot cleanup failure aborts before the next round", func(t *testing.T) {
		_, target, arc := updateEncryptedFixture(t, archive.FormatZip, "OldPass-1")
		before := updateFileSHA256(t, arc)
		e := openUpdateEngine(t, nil)
		idxA := advancedRawIndex(t, e, arc, "a.txt", "OldPass-1")
		idxB := advancedRawIndex(t, e, arc, "dir/b.txt", "OldPass-1")
		var planKinds []string
		plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{
			Comments: []archive.UpdateComment{{Index: idxA, Comment: "one"}, {Index: idxB, Comment: "two"}},
		}, updatePasswordPrompter("OldPass-1", &planKinds))
		var hookMu sync.Mutex
		failed := 0
		withSnapshotCleanupHook(t, func(dir string) bool {
			hookMu.Lock()
			defer hookMu.Unlock()
			if strings.HasPrefix(filepath.Base(dir), "mygozip-verify-") {
				failed++
				return failed == 1
			}
			return false
		})
		_, rerr := advancedRun(t, e, plan, updatePasswordPrompter("OldPass-1", new([]string)))
		if rerr == nil {
			t.Fatal("snapshot cleanup failure was ignored")
		}
		if code, _ := ErrorCodeOf(rerr); code != CodeIO {
			t.Fatalf("error = %v (code %s), want IO", rerr, code)
		}
		if !CleanupIncomplete(archive.RunResult{}, rerr) {
			t.Fatalf("error does not report incomplete cleanup: %v", rerr)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("failed chain modified the source archive")
		}
		updateAssertOnlyArchive(t, target, filepath.Base(arc))
	})
	t.Run("old snapshot cleanup failure aborts before publish", func(t *testing.T) {
		_, _, target, arc := updateFixture(t, archive.FormatZip)
		before := updateFileSHA256(t, arc)
		e := openUpdateEngine(t, nil)
		plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{PasswordMode: archive.UpdatePasswordSet}, nil)
		withSnapshotCleanupHook(t, func(dir string) bool {
			return strings.HasPrefix(filepath.Base(dir), "mygozip-update-old-")
		})
		_, rerr := advancedRun(t, e, plan, updatePasswordPrompter("NewPass-2", new([]string)))
		if rerr == nil {
			t.Fatal("old snapshot cleanup failure was ignored")
		}
		if !CleanupIncomplete(archive.RunResult{}, rerr) {
			t.Fatalf("error does not report incomplete cleanup: %v", rerr)
		}
		if updateFileSHA256(t, arc) != before {
			t.Fatal("failed run modified the source archive")
		}
		updateAssertOnlyArchive(t, target, filepath.Base(arc))
	})
}

func TestAdvancedUpdateCancelLeavesSource(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	_, _, target, arc := updateFixture(t, archive.FormatZip)
	before := updateFileSHA256(t, arc)
	plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{PasswordMode: archive.UpdatePasswordSet}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var once sync.Once
	p := promptFunc(func(_ context.Context, pr Prompt) (Secret, error) {
		once.Do(cancel)
		return NewSecret([]byte("NewPass-2")), nil
	})
	res, rerr := e.Run(WithPrompter(ctx, p), plan, archive.RunOptions{})
	if rerr != nil {
		t.Fatalf("cancelled run returned an error: %v", rerr)
	}
	if res.Status != archive.RunCancelled {
		t.Fatalf("status = %s, want cancelled", res.Status)
	}
	if updateFileSHA256(t, arc) != before {
		t.Fatal("cancelled run modified the source archive")
	}
	updateAssertOnlyArchive(t, target, filepath.Base(arc))
}

func TestAdvancedUpdateZipTimeRepresentationNormalization(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	type fixture struct {
		name string
		make func(t *testing.T, target string) string
	}
	dosFixture := func(t *testing.T, target string) string {
		arc := filepath.Join(target, "dos.zip")
		zipWriteRaw(t, arc, nil, []zipRawItem{{Name: "a.txt", Data: "alpha"}, {Name: "b.txt", Data: "bravo"}})
		return arc
	}
	unixFixture := func(t *testing.T, target string) string {
		src := t.TempDir()
		if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("alpha"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, "b.txt"), []byte("bravo"), 0o644); err != nil {
			t.Fatal(err)
		}
		arc := filepath.Join(target, "unix.zip")
		cmd := exec.Command("/usr/bin/zip", "-q", arc, "a.txt", "b.txt")
		cmd.Dir = src
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("zip fixture: %v\n%s", err, out)
		}
		return arc
	}
	fixtures := []fixture{{"dos", dosFixture}, {"unix", unixFixture}}
	oldMetaOf := func(t *testing.T, arc string) UpdateMetadata {
		t.Helper()
		src, err := NewFileSource(arc)
		if err != nil {
			t.Fatal(err)
		}
		meta, merr := e.client.ItemMetadata(shortCtx(t), src, e.listingLimits())
		if merr != nil {
			t.Fatalf("ItemMetadata: %v", merr)
		}
		return meta
	}
	assertNormalized := func(t *testing.T, oldMeta, newMeta UpdateMetadata) {
		t.Helper()
		oldItems := map[string]UpdateMetadataItem{}
		for _, it := range oldMeta.Items {
			oldItems[it.Path] = it
		}
		for _, it := range newMeta.Items {
			old, ok := oldItems[it.Path]
			if !ok {
				continue
			}
			if old.MTimeFiletime != it.MTimeFiletime || old.HasMTime != it.HasMTime || old.MTimeNs100 != 0 || it.MTimeNs100 != 0 {
				t.Fatalf("%s mtime value changed: old=%+v new=%+v", it.Path, old, it)
			}
			// Unchanged items are copied byte for byte and keep their tag; a
			// rewritten item must be the windows/23 normalization of the same
			// value, never another representation.
			if it.MTimePrec != old.MTimePrec || it.TimeType != old.TimeType || it.HasTimeType != old.HasTimeType {
				if it.MTimePrec != 23 || !it.HasTimeType || it.TimeType != archive.UpdateTimeTypeWindows {
					t.Fatalf("%s new representation = prec %d type %q/%v, want windows/23", it.Path, it.MTimePrec, it.TimeType, it.HasTimeType)
				}
			}
			t.Logf("%s old(prec=%d type=%q/%v mtime=%d ns100=%d) -> new(prec=%d type=%q/%v mtime=%d ns100=%d)",
				it.Path, old.MTimePrec, old.TimeType, old.HasTimeType, old.MTimeFiletime, old.MTimeNs100,
				it.MTimePrec, it.TimeType, it.HasTimeType, it.MTimeFiletime, it.MTimeNs100)
		}
	}
	for _, fx := range fixtures {
		t.Run(fx.name+" single comment", func(t *testing.T) {
			root := t.TempDir()
			target := filepath.Join(root, "target")
			if err := os.MkdirAll(target, 0o755); err != nil {
				t.Fatal(err)
			}
			arc := fx.make(t, target)
			oldMeta := oldMetaOf(t, arc)
			idxA := advancedRawIndex(t, e, arc, "a.txt", "")
			plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{Comments: []archive.UpdateComment{{Index: idxA, Comment: "hello"}}}, nil)
			res := advancedRunOK(t, e, plan, nil)
			updateAssertCompleted(t, res, 2, 0, arc, target)
			_, comments := zipReadRaw(t, arc)
			if string(comments["a.txt"]) != "hello" {
				t.Fatalf("a.txt comment = %q", comments["a.txt"])
			}
			assertNormalized(t, oldMeta, oldMetaOf(t, arc))
		})
		t.Run(fx.name+" rename", func(t *testing.T) {
			root := t.TempDir()
			target := filepath.Join(root, "target")
			if err := os.MkdirAll(target, 0o755); err != nil {
				t.Fatal(err)
			}
			arc := fx.make(t, target)
			oldMeta := oldMetaOf(t, arc)
			idxA := advancedRawIndex(t, e, arc, "a.txt", "")
			res := updateRunRequest(t, e, arc, target, &archive.UpdateRequest{Renames: []archive.UpdateRename{{Index: idxA, Path: "renamed.txt"}}})
			updateAssertCompleted(t, res, 2, 0, arc, target)
			assertNormalized(t, oldMeta, oldMetaOf(t, arc))
		})
	}
	t.Run("dos multi comment", func(t *testing.T) {
		root := t.TempDir()
		target := filepath.Join(root, "target")
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		arc := dosFixture(t, target)
		oldMeta := oldMetaOf(t, arc)
		idxA := advancedRawIndex(t, e, arc, "a.txt", "")
		idxB := advancedRawIndex(t, e, arc, "b.txt", "")
		plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{
			Comments: []archive.UpdateComment{{Index: idxA, Comment: "one"}, {Index: idxB, Comment: "two"}},
		}, nil)
		res := advancedRunOK(t, e, plan, nil)
		updateAssertCompleted(t, res, 2, 0, arc, target)
		_, comments := zipReadRaw(t, arc)
		if string(comments["a.txt"]) != "one" || string(comments["b.txt"]) != "two" {
			t.Fatalf("comments = %q / %q", comments["a.txt"], comments["b.txt"])
		}
		assertNormalized(t, oldMeta, oldMetaOf(t, arc))
	})
	for _, fx := range fixtures {
		t.Run(fx.name+" set rebuild", func(t *testing.T) {
			root := t.TempDir()
			target := filepath.Join(root, "target")
			if err := os.MkdirAll(target, 0o755); err != nil {
				t.Fatal(err)
			}
			arc := fx.make(t, target)
			oldMeta := oldMetaOf(t, arc)
			plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{PasswordMode: archive.UpdatePasswordSet}, nil)
			res := advancedRunOK(t, e, plan, updatePasswordPrompter("NewPass-2", new([]string)))
			updateAssertCompleted(t, res, 2, 0, arc, target)
			if got := updateExtractFile(t, arc, "NewPass-2", "a.txt"); got != "alpha" {
				t.Fatalf("a.txt = %q", got)
			}
			src, err := NewFileSource(arc)
			if err != nil {
				t.Fatal(err)
			}
			newMeta, merr := e.client.ItemMetadata(WithPrompter(shortCtx(t), updatePasswordPrompter("NewPass-2", new([]string))), src, e.listingLimits())
			if merr != nil {
				t.Fatalf("ItemMetadata: %v", merr)
			}
			assertNormalized(t, oldMeta, newMeta)
		})
	}
}

func TestUpdateTimeRepresentationNormalized(t *testing.T) {
	old := func(mtime uint64, prec uint32, ns100 uint32, typ string, hasType bool) UpdateMetadataItem {
		return UpdateMetadataItem{HasMTime: true, MTimeFiletime: mtime, MTimePrec: prec, MTimeNs100: ns100, HasTimeType: hasType, TimeType: typ}
	}
	newItem := func(mtime uint64, prec uint32, ns100 uint32, typ string, hasType bool) UpdateMetadataItem {
		return UpdateMetadataItem{HasMTime: true, MTimeFiletime: mtime, MTimePrec: prec, MTimeNs100: ns100, HasTimeType: hasType, TimeType: typ}
	}
	allowed := []struct {
		name string
		o, n UpdateMetadataItem
	}{
		{"zip dos to windows exact value", old(119599776000000000, 2, 0, archive.UpdateTimeTypeDOS, true), newItem(119599776000000000, 23, 0, archive.UpdateTimeTypeWindows, true)},
		{"zip unix to windows exact value", old(134429843700000000, 1, 0, archive.UpdateTimeTypeUnix, true), newItem(134429843700000000, 23, 0, archive.UpdateTimeTypeWindows, true)},
	}
	for _, tc := range allowed {
		if !updateTimeRepresentationNormalized(archive.FormatZip, tc.o, tc.n) {
			t.Fatalf("%s: normalization rejected", tc.name)
		}
	}
	rejected := []struct {
		name   string
		format archive.Format
		o, n   UpdateMetadataItem
	}{
		{"different filetime", archive.FormatZip, old(100, 2, 0, archive.UpdateTimeTypeDOS, true), newItem(101, 23, 0, archive.UpdateTimeTypeWindows, true)},
		{"two second drift", archive.FormatZip, old(100, 2, 0, archive.UpdateTimeTypeDOS, true), newItem(100+2*10_000_000, 23, 0, archive.UpdateTimeTypeWindows, true)},
		{"old ns100 nonzero", archive.FormatZip, old(100, 2, 3, archive.UpdateTimeTypeDOS, true), newItem(100, 23, 0, archive.UpdateTimeTypeWindows, true)},
		{"new ns100 nonzero", archive.FormatZip, old(100, 2, 0, archive.UpdateTimeTypeDOS, true), newItem(100, 23, 7, archive.UpdateTimeTypeWindows, true)},
		{"old prec not dos", archive.FormatZip, old(100, 23, 0, archive.UpdateTimeTypeDOS, true), newItem(100, 23, 0, archive.UpdateTimeTypeWindows, true)},
		{"old prec not unix", archive.FormatZip, old(100, 2, 0, archive.UpdateTimeTypeUnix, true), newItem(100, 23, 0, archive.UpdateTimeTypeWindows, true)},
		{"new type not windows", archive.FormatZip, old(100, 2, 0, archive.UpdateTimeTypeDOS, true), newItem(100, 23, 0, archive.UpdateTimeTypeDOS, true)},
		{"new prec not 23", archive.FormatZip, old(100, 2, 0, archive.UpdateTimeTypeDOS, true), newItem(100, 1, 0, archive.UpdateTimeTypeWindows, true)},
		{"old type windows", archive.FormatZip, old(100, 2, 0, archive.UpdateTimeTypeWindows, true), newItem(100, 23, 0, archive.UpdateTimeTypeWindows, true)},
		{"old has no type", archive.FormatZip, old(100, 2, 0, "", false), newItem(100, 23, 0, archive.UpdateTimeTypeWindows, true)},
		{"7z never normalizes", archive.Format7z, old(100, 2, 0, archive.UpdateTimeTypeDOS, true), newItem(100, 23, 0, archive.UpdateTimeTypeWindows, true)},
	}
	for _, tc := range rejected {
		if updateTimeRepresentationNormalized(tc.format, tc.o, tc.n) {
			t.Fatalf("%s: normalization accepted", tc.name)
		}
	}
}

// withSnapshotCleanupHook replaces the private snapshot cleanup for one test.
// The predicate decides which cleanup calls fail once; every other call removes
// the directory so no private temp directory leaks.
func withSnapshotCleanupHook(t *testing.T, fail func(dir string) bool) {
	t.Helper()
	prev := updateSnapshotCleanupHook
	var mu sync.Mutex
	failed := make(map[string]bool)
	updateSnapshotCleanupHook = func(dir string) error {
		mu.Lock()
		defer mu.Unlock()
		if fail(dir) && !failed[dir] {
			failed[dir] = true
			return errors.New("injected snapshot cleanup failure")
		}
		return os.RemoveAll(dir)
	}
	t.Cleanup(func() { updateSnapshotCleanupHook = prev })
}

func TestUpdateAttribPosixDerivationAndMatch(t *testing.T) {
	meta := UpdateMetadataItem{HasAttrib: true, Attrib: 0x81ed8000}
	if has, mode := updateItemPosix(archive.Format7z, meta); !has || mode != 0x81ed {
		t.Fatalf("7z derived mode = %v/%o, want true/0x81ed", has, mode)
	}
	if has, _ := updateItemPosix(archive.Format7z, UpdateMetadataItem{HasAttrib: true, Attrib: 0x20}); has {
		t.Fatal("7z attribute without the 0x8000 flag invented a POSIX mode")
	}
	if has, _ := updateItemPosix(archive.Format7z, UpdateMetadataItem{}); has {
		t.Fatal("7z unknown raw attribute invented a POSIX mode")
	}
	if has, mode := updateItemPosix(archive.FormatZip, UpdateMetadataItem{HasAttrib: true, Attrib: 0x81ed8000, HasPosixMode: true, PosixMode: 0o100644}); !has || mode != 0o100644 {
		t.Fatalf("ZIP derived mode = %v/%o, want metadata posix mode", has, mode)
	}
	if !updateItemAttribMatches(archive.Format7z, meta, meta) {
		t.Fatal("identical 7z attributes did not match")
	}
	if updateItemAttribMatches(archive.Format7z, meta, UpdateMetadataItem{HasAttrib: true, Attrib: 0x81ed8001}) {
		t.Fatal("changed 7z attribute matched")
	}
	if updateItemAttribMatches(archive.Format7z, meta, UpdateMetadataItem{}) {
		t.Fatal("lost 7z attribute presence matched")
	}
	if updateItemAttribMatches(archive.Format7z, UpdateMetadataItem{}, UpdateMetadataItem{}) == false {
		t.Fatal("both-absent attributes reported a mismatch")
	}
	if !updateItemAttribMatches(archive.FormatZip, meta, UpdateMetadataItem{}) {
		t.Fatal("ZIP ignored raw attributes reported a mismatch")
	}
}

func TestUpdateOldEntriesFrom7zAttrib(t *testing.T) {
	raw := rawListing{Items: []rawItem{
		{Index: 0, Path: "a.txt", Size: 3, HasSize: true},
		{Index: 1, Path: "b.txt", Size: 3, HasSize: true},
	}}
	summary := archive.UpdateMetadataSummary{Format: "7z", ItemCount: 2, ArchiveCommentState: archive.MetadataCommentAbsent}
	items := []UpdateMetadataItem{
		{Index: 0, Path: "a.txt", HasAttrib: true, Attrib: 0x81ed8000, CommentState: archive.MetadataCommentAbsent},
		{Index: 1, Path: "b.txt", CommentState: archive.MetadataCommentAbsent},
	}
	old, err := updateOldEntriesFrom(raw, summary, items)
	if err != nil {
		t.Fatalf("updateOldEntriesFrom: %v", err)
	}
	if len(old) != 2 || !old[0].HasAttrib || old[0].Attrib != 0x81ed8000 || !old[0].HasPosixMode || old[0].PosixMode != 0x81ed {
		t.Fatalf("7z old entry with raw attribute = %+v", old[0])
	}
	if old[1].HasAttrib || old[1].HasPosixMode || old[1].PosixMode != 0 {
		t.Fatalf("7z old entry without raw attribute invented metadata: %+v", old[1])
	}
}

func TestAdvancedUpdate7zAttribUnavailableWarns(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	if e.client.itemAttrib {
		t.Skip("worker advertises itemAttrib; the degraded path is not applicable")
	}
	_, _, target, arc := updateFixture(t, archive.Format7z)
	plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{PasswordMode: archive.UpdatePasswordSet}, nil)
	warned := false
	for _, w := range plan.Warnings {
		if w.Code == warnAttribUnverified {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("7z rebuild plan without itemAttrib has no %s warning: %+v", warnAttribUnverified, plan.Warnings)
	}
	res := advancedRunOK(t, e, plan, updatePasswordPrompter("NewPass-2", new([]string)))
	updateAssertCompleted(t, res, 2, 1, arc, target)
	warned = false
	for _, w := range res.Warnings {
		if w.Code == warnAttribUnverified {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("7z rebuild result without itemAttrib has no %s warning: %+v", warnAttribUnverified, res.Warnings)
	}
}

func TestAdvancedUpdate7zAttribVerification(t *testing.T) {
	oracle7zz(t)
	e := openUpdateEngine(t, nil)
	if !e.client.itemAttrib {
		t.Skip("worker does not advertise itemAttrib; covered by the getter task 243/244")
	}
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "tool.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(src, "tool.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	arc := publishOracleArchive(t, target, src, "modes.7z", []string{"-m0=LZMA2", "-mx=5"}, "a.txt", "tool.sh")
	metaOf := func(t *testing.T, path, password string) UpdateMetadata {
		t.Helper()
		s, err := NewFileSource(path)
		if err != nil {
			t.Fatal(err)
		}
		ctx := shortCtx(t)
		if password != "" {
			ctx = WithPrompter(ctx, updatePasswordPrompter(password, new([]string)))
		}
		m, merr := e.client.ItemMetadataWithAttrib(ctx, s, e.listingLimits())
		if merr != nil {
			t.Fatalf("ItemMetadataWithAttrib: %v", merr)
		}
		return m
	}
	checkModes := func(t *testing.T, m UpdateMetadata) {
		t.Helper()
		want := map[string]uint32{"a.txt": 0o100644, "tool.sh": 0o100755}
		for _, it := range m.Items {
			w, ok := want[it.Path]
			if !ok {
				continue
			}
			if !it.HasAttrib {
				t.Fatalf("%s has no raw attribute although itemAttrib is advertised", it.Path)
			}
			if it.Attrib&0x8000 == 0 {
				t.Fatalf("%s raw attribute %#x has no Unix mode flag", it.Path, it.Attrib)
			}
			if got := it.Attrib >> 16; got != w {
				t.Fatalf("%s raw attribute mode = %o, want %o (attrib=%#x)", it.Path, got, w, it.Attrib)
			}
		}
	}
	oldMeta := metaOf(t, arc, "")
	checkModes(t, oldMeta)
	// The old request (without includeAttrib) must not receive the fields.
	sPlain, err := NewFileSource(arc)
	if err != nil {
		t.Fatal(err)
	}
	plainMeta, perr := e.client.ItemMetadata(shortCtx(t), sPlain, e.listingLimits())
	if perr != nil {
		t.Fatalf("ItemMetadata (old request): %v", perr)
	}
	for _, it := range plainMeta.Items {
		if it.HasAttrib || it.Attrib != 0 {
			t.Fatalf("old itemMetadata request received attribute fields: %+v", it)
		}
	}
	// set rebuild on 7z: the plan must not carry the degraded warning and the
	// rebuilt archive must keep the exact raw attribute of every retained item.
	plan := advancedPlanOK(t, e, arc, target, &archive.UpdateRequest{PasswordMode: archive.UpdatePasswordSet}, nil)
	for _, w := range plan.Warnings {
		if w.Code == warnAttribUnverified {
			t.Fatalf("plan warned %s although itemAttrib is advertised", warnAttribUnverified)
		}
	}
	res := advancedRunOK(t, e, plan, updatePasswordPrompter("NewPass-2", new([]string)))
	updateAssertCompleted(t, res, 2, 0, arc, target)
	newMeta := metaOf(t, arc, "NewPass-2")
	checkModes(t, newMeta)
	oldByPath := map[string]UpdateMetadataItem{}
	for _, it := range oldMeta.Items {
		oldByPath[it.Path] = it
	}
	for _, it := range newMeta.Items {
		old, ok := oldByPath[it.Path]
		if !ok {
			continue
		}
		if old.HasAttrib != it.HasAttrib || (old.HasAttrib && old.Attrib != it.Attrib) {
			t.Fatalf("%s raw attribute changed: old %#x/%v new %#x/%v", it.Path, old.Attrib, old.HasAttrib, it.Attrib, it.HasAttrib)
		}
	}
}
