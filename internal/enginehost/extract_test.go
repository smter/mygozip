package enginehost

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"mygozip/internal/archive"
)

func publishWantArchiveTree(t *testing.T, srcInDir, topName string) map[string]writeTreeEntry {
	t.Helper()
	want := writeSnapshot(t, srcInDir)
	out := make(map[string]writeTreeEntry, len(want))
	for rel, entry := range want {
		out[topName+"/"+rel] = entry
	}
	return out
}

func publishExpectedFromSnapshot(t *testing.T, want map[string]writeTreeEntry, prefix string, root string) (files, dirs int, bytes int64, artifacts []string) {
	t.Helper()
	for rel, entry := range want {
		fullRel := rel
		if prefix != "" {
			fullRel = prefix + "/" + rel
		}
		final := filepath.Join(root, filepath.FromSlash(fullRel))
		switch entry.Kind {
		case "dir":
			dirs++
		case "file":
			files++
			info, err := os.Stat(final)
			if err != nil {
				t.Fatalf("stat expected %s: %v", final, err)
			}
			bytes += info.Size()
			artifacts = append(artifacts, final)
		case "symlink":
			files++
			artifacts = append(artifacts, final)
		}
	}
	if prefix != "" {
		dirs++
	}
	sort.Strings(artifacts)
	return files, dirs, bytes, artifacts
}

func TestRunExtractSmartLayoutsRealCore(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged extraction is only implemented on macOS")
	}
	fx := newPublishFixtures(t)
	emptyZip := filepath.Join(fx.archives, "empty.zip")
	writePlannerZip(t, emptyZip, nil)
	emptyTar := filepath.Join(fx.archives, "empty.tar")
	writePlannerTar(t, emptyTar, nil)
	e := openPublishEngine(t, publishWriteGates())
	cases := []struct {
		name      string
		archive   string
		layout    archive.ExtractLayout
		outName   string
		container string
		oracleSub string
		empty     bool
		wantFiles int
		wantDirs  int
	}{
		{name: "smart-single-7z", archive: fx.single7z, layout: archive.ExtractSmart},
		{name: "smart-onedir-7z", archive: fx.onedir7z, layout: archive.ExtractSmart},
		{name: "smart-multi-7z", archive: fx.multi7z, layout: archive.ExtractSmart, container: "multi"},
		{name: "smart-single-zip", archive: fx.singleZip, layout: archive.ExtractSmart},
		{name: "smart-onedir-zip", archive: fx.multiTar, layout: archive.ExtractSmart, container: "multi"},
		{name: "here-multi-tar", archive: fx.multiTar, layout: archive.ExtractHere},
		{name: "to-onedir-7z-spe", archive: fx.onedir7z, layout: archive.ExtractTo, outName: "pkg", container: "pkg", oracleSub: "in"},
		{name: "to-multi-7z", archive: fx.multi7z, layout: archive.ExtractTo, outName: "pkg", container: "pkg"},
		{name: "to-single-7z", archive: fx.single7z, layout: archive.ExtractTo, outName: "pkg", container: "pkg"},
		{name: "smart-leading-tar", archive: fx.leadingTar, layout: archive.ExtractSmart, container: "leading"},
		{name: "smart-empty-zip", archive: emptyZip, layout: archive.ExtractSmart, empty: true},
		{name: "here-empty-tar", archive: emptyTar, layout: archive.ExtractHere, empty: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := shortCtx(t)
			target := t.TempDir()
			ref := publishRef(t, tc.archive)
			plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: tc.layout, OutputName: tc.outName})
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			if tc.empty && !plannerHasWarning(plan.Warnings, warnEmptyArchive) {
				t.Fatalf("empty archive plan has no emptyArchive warning: %+v", plan.Warnings)
			}
			res, err := e.Run(ctx, plan, archive.RunOptions{})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if res.Status != archive.RunCompleted {
				t.Fatalf("status = %s, want completed", res.Status)
			}
			publishAssertNoStaging(t, target)
			if tc.empty {
				if res.Files != 0 || res.Directories != 0 || res.Bytes != 0 || len(res.Artifacts) != 0 {
					t.Fatalf("empty extract result = %+v", res)
				}
				if !plannerHasWarning(res.Warnings, warnEmptyArchive) {
					t.Fatalf("empty result lost the archive warning: %+v", res.Warnings)
				}
				if entries, _ := os.ReadDir(target); len(entries) != 0 {
					t.Fatalf("empty extract wrote entries: %v", entries)
				}
				return
			}
			oracle := publishOracleTree(t, tc.archive, "")
			wantRoot := oracle
			if tc.oracleSub != "" {
				wantRoot = filepath.Join(oracle, tc.oracleSub)
			}
			want := writeSnapshot(t, wantRoot)
			gotRoot := target
			if tc.container != "" {
				gotRoot = filepath.Join(target, tc.container)
			}
			got := writeSnapshot(t, gotRoot)
			writeAssertTrees(t, tc.name, want, got)
			// The target itself holds only the expected container (if any).
			targetSnap := writeSnapshot(t, target)
			if tc.container != "" {
				if len(targetSnap) == 0 {
					t.Fatalf("target is empty, want container %s", tc.container)
				}
				for rel := range targetSnap {
					if !strings.HasPrefix(rel+"/", tc.container+"/") && rel != tc.container {
						t.Fatalf("target contains an unexpected entry %q outside container %q", rel, tc.container)
					}
				}
			}
			expFiles, expDirs, expBytes, expArtifacts := publishExpectedFromSnapshot(t, want, tc.container, target)
			if res.Files != expFiles || res.Directories != expDirs || res.Bytes != expBytes {
				t.Fatalf("result counts = files %d dirs %d bytes %d, want %d/%d/%d", res.Files, res.Directories, res.Bytes, expFiles, expDirs, expBytes)
			}
			publishSameStrings(t, "artifacts", res.Artifacts, expArtifacts)
			if len(res.Failures) != 0 {
				t.Fatalf("unexpected failures: %+v", res.Failures)
			}
		})
	}
}

func TestRunExtractEncryptedPromptOnce(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged extraction is only implemented on macOS")
	}
	fx := newPublishFixtures(t)
	e := openPublishEngine(t, publishWriteGates())
	cases := []struct {
		name   string
		path   string
		marker string
	}{
		{"7z-header-aes", fx.enc7z, "Encrypted = +"},
		{"zip-aes256", fx.encZip, "AES-256"},
		{"zip-zipcrypto", fx.encZipCrypto, "ZipCrypto"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := shortCtx(t)
			target := t.TempDir()
			ref := publishRef(t, tc.path)
			planCtx := ctx
			if tc.marker == "Encrypted = +" {
				planCtx = WithPrompter(ctx, promptFunc(func(_ context.Context, _ Prompt) (Secret, error) {
					return NewSecret([]byte(publishPassword)), nil
				}))
			}
			plan, err := e.Plan(planCtx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			if raw := plannerPlanJSON(t, plan); strings.Contains(raw, publishPassword) || strings.Contains(strings.ToLower(raw), "password") {
				t.Fatalf("plan JSON mentions a password: %s", raw)
			}
			var prompts atomic.Int32
			pctx := WithPrompter(ctx, promptFunc(func(_ context.Context, _ Prompt) (Secret, error) {
				prompts.Add(1)
				return NewSecret([]byte(publishPassword)), nil
			}))
			res, err := e.Run(pctx, plan, archive.RunOptions{})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if res.Status != archive.RunCompleted || res.Files != 1 || res.Directories != 0 {
				t.Fatalf("result = %+v", res)
			}
			if prompts.Load() != 1 {
				t.Fatalf("prompts = %d, want 1", prompts.Load())
			}
			if strings.Contains(res.Artifacts[0], publishPassword) {
				t.Fatalf("artifact path leaked a password")
			}
			publishAssertNoStaging(t, target)
			final := filepath.Join(target, "hello.txt")
			if data, rerr := os.ReadFile(final); rerr != nil || string(data) != "hello mygozip" {
				t.Fatalf("extracted content = %q err=%v", data, rerr)
			}
			oracle := publishOracleTree(t, tc.path, publishPassword)
			writeAssertTrees(t, tc.name, writeSnapshot(t, oracle), writeSnapshot(t, target))
			// The oracle must need the password on the source archive.
			if _, err := writeOracleTry(t, "", "t", tc.path); err == nil {
				t.Fatalf("oracle tested encrypted source without a password")
			}
			if _, err := writeOracleTry(t, "", "t", "-p"+publishPassword, tc.path); err != nil {
				t.Fatalf("oracle test with password: %v", err)
			}
			if listing := writeOracleListing(t, tc.path, publishPassword); !strings.Contains(listing, tc.marker) {
				t.Fatalf("oracle listing lacks %q", tc.marker)
			}
		})
	}

	t.Run("wrong password fails without publishing", func(t *testing.T) {
		ctx := shortCtx(t)
		target := t.TempDir()
		ref := publishRef(t, fx.encZip)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		var prompts atomic.Int32
		pctx := WithPrompter(ctx, promptFunc(func(_ context.Context, _ Prompt) (Secret, error) {
			prompts.Add(1)
			return NewSecret([]byte("wrong-password")), nil
		}))
		res, err := e.Run(pctx, plan, archive.RunOptions{})
		if err == nil {
			t.Fatalf("wrong password extraction succeeded: %+v", res)
		}
		code, _ := ErrorCodeOf(err)
		if code != CodeWrongPassword && code != CodeWrongPasswordUnknown {
			t.Fatalf("wrong password code = %s (%v)", code, err)
		}
		if prompts.Load() != 1 {
			t.Fatalf("prompts = %d, want 1 (no automatic retry)", prompts.Load())
		}
		if strings.Contains(err.Error(), publishPassword) || strings.Contains(err.Error(), "wrong-password") {
			t.Fatalf("wrong password error leaked a secret: %v", err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("wrong password published entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("no prompter is PasswordRequired and clean", func(t *testing.T) {
		ctx := shortCtx(t)
		target := t.TempDir()
		ref := publishRef(t, fx.encZip)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("encrypted extraction succeeded without a prompter")
		} else if code, _ := ErrorCodeOf(err); code != CodePasswordRequired {
			t.Fatalf("code = %s, want PasswordRequired (%v)", code, err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("password failure published entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})
}

func TestRunExtractConflictAskReplaceAndPolicies(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged extraction is only implemented on macOS")
	}
	fx := newPublishFixtures(t)
	e := openPublishEngine(t, publishWriteGates())
	ctx := shortCtx(t)

	t.Run("ask refuses existing file", func(t *testing.T) {
		target := t.TempDir()
		existing := filepath.Join(target, "hello.txt")
		if err := os.WriteFile(existing, []byte("keep-me"), 0o644); err != nil {
			t.Fatal(err)
		}
		ref := publishRef(t, fx.single7z)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if !plannerHasWarning(plan.Warnings, warnTargetExists) {
			t.Fatalf("plan has no targetExists warning: %+v", plan.Warnings)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err == nil {
			t.Fatalf("Ask extraction overwrote: %+v", res)
		}
		if code, _ := ErrorCodeOf(err); code != CodeConflict {
			t.Fatalf("Ask conflict code = %s, want Conflict (%v)", code, err)
		}
		if data, _ := os.ReadFile(existing); string(data) != "keep-me" {
			t.Fatalf("Ask extraction changed the target: %q", data)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("replace swaps confirmed regular file", func(t *testing.T) {
		target := t.TempDir()
		existing := filepath.Join(target, "hello.txt")
		if err := os.WriteFile(existing, []byte("old-content"), 0o644); err != nil {
			t.Fatal(err)
		}
		ref := publishRef(t, fx.single7z)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart, Overwrite: archive.OverwriteReplace})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err != nil {
			t.Fatalf("Replace Run: %v", err)
		}
		if res.Status != archive.RunCompleted {
			t.Fatalf("result = %+v", res)
		}
		if data, _ := os.ReadFile(existing); string(data) != "hello mygozip" {
			t.Fatalf("Replace content = %q", data)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("ask refuses existing container", func(t *testing.T) {
		target := t.TempDir()
		if err := os.MkdirAll(filepath.Join(target, "multi"), 0o755); err != nil {
			t.Fatal(err)
		}
		keep := filepath.Join(target, "multi", "keep.txt")
		if err := os.WriteFile(keep, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
		ref := publishRef(t, fx.multi7z)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("Ask extraction merged into existing container")
		} else if code, _ := ErrorCodeOf(err); code != CodeConflict {
			t.Fatalf("code = %s, want Conflict (%v)", code, err)
		}
		if data, _ := os.ReadFile(keep); string(data) != "keep" {
			t.Fatalf("conflict changed existing container: %q", data)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("replace reuses container without deleting unrelated entries", func(t *testing.T) {
		target := t.TempDir()
		if err := os.MkdirAll(filepath.Join(target, "multi"), 0o755); err != nil {
			t.Fatal(err)
		}
		keep := filepath.Join(target, "multi", "keep.txt")
		if err := os.WriteFile(keep, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
		ref := publishRef(t, fx.multi7z)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart, Overwrite: archive.OverwriteReplace})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err != nil {
			t.Fatalf("Replace Run: %v", err)
		}
		if res.Status != archive.RunCompleted {
			t.Fatalf("result = %+v", res)
		}
		if data, _ := os.ReadFile(keep); string(data) != "keep" {
			t.Fatalf("Replace removed/changed unrelated entry: %q", data)
		}
		oracle := publishOracleTree(t, fx.multi7z, "")
		want := writeSnapshot(t, oracle)
		got := writeSnapshot(t, filepath.Join(target, "multi"))
		delete(got, "keep.txt")
		writeAssertTrees(t, "replace-multi", want, got)
		publishAssertNoStaging(t, target)
	})

	t.Run("replace refuses non-file target", func(t *testing.T) {
		target := t.TempDir()
		existing := filepath.Join(target, "hello.txt")
		if err := os.Mkdir(existing, 0o755); err != nil {
			t.Fatal(err)
		}
		ref := publishRef(t, fx.single7z)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart, Overwrite: archive.OverwriteReplace})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("Replace extracted over a directory")
		} else if code, _ := ErrorCodeOf(err); code != CodeConflict {
			t.Fatalf("code = %s, want Conflict (%v)", code, err)
		}
		if info, err := os.Lstat(existing); err != nil || !info.IsDir() {
			t.Fatalf("existing directory changed: %v", err)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("unsupported overwrite policy", func(t *testing.T) {
		target := t.TempDir()
		ref := publishRef(t, fx.single7z)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart, Overwrite: archive.OverwriteSkip})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("Skip policy Run succeeded")
		} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("code = %s, want Unsupported (%v)", code, err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("unsupported policy wrote entries: %v", entries)
		}
	})
}

func TestRunExtractSourceAndTargetChanges(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged extraction is only implemented on macOS")
	}
	fx := newPublishFixtures(t)
	e := openPublishEngine(t, publishWriteGates())
	ctx := shortCtx(t)

	t.Run("source append is stale", func(t *testing.T) {
		sample := filepath.Join(t.TempDir(), "sample.7z")
		publishCopy(t, fx.single7z, sample)
		target := t.TempDir()
		ref := publishRef(t, sample)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		f, err := os.OpenFile(sample, os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte("mutated")); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("Run accepted a mutated source")
		} else if code, _ := ErrorCodeOf(err); code != CodePlanStale {
			t.Fatalf("code = %s, want PlanStale (%v)", code, err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("stale source wrote entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("source truncation is stale", func(t *testing.T) {
		sample := filepath.Join(t.TempDir(), "sample.7z")
		publishCopy(t, fx.onedir7z, sample)
		info, err := os.Stat(sample)
		if err != nil {
			t.Fatal(err)
		}
		target := t.TempDir()
		ref := publishRef(t, sample)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if err := os.Truncate(sample, info.Size()/2); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("Run accepted a truncated source")
		} else if code, _ := ErrorCodeOf(err); code != CodePlanStale {
			t.Fatalf("code = %s, want PlanStale (%v)", code, err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("stale source wrote entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("target root replacement is stale", func(t *testing.T) {
		target := t.TempDir()
		ref := publishRef(t, fx.single7z)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if err := os.RemoveAll(target); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("Run accepted a replaced target root")
		} else if code, _ := ErrorCodeOf(err); code != CodePlanStale {
			t.Fatalf("code = %s, want PlanStale (%v)", code, err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("stale target wrote entries: %v", entries)
		}
	})

	t.Run("absent target root is created and used", func(t *testing.T) {
		parent := t.TempDir()
		target := filepath.Join(parent, "new-target")
		ref := publishRef(t, fx.single7z)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan absent target: %v", err)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err != nil {
			t.Fatalf("Run absent target: %v", err)
		}
		if res.Status != archive.RunCompleted || res.Files != 1 {
			t.Fatalf("result = %+v", res)
		}
		if data, err := os.ReadFile(filepath.Join(target, "hello.txt")); err != nil || string(data) != "hello mygozip" {
			t.Fatalf("extracted content = %q err=%v", data, err)
		}
		publishAssertNoStaging(t, target)
	})
}

func TestRunExtractPartialPublishIsReported(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged extraction is only implemented on macOS")
	}
	fx := newPublishFixtures(t)
	ctx := shortCtx(t)
	e := openPublishEngine(t, publishWriteGates())
	target := t.TempDir()
	ref := publishRef(t, fx.pairsTar)
	plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractHere})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	var once sync.Once
	blocker := filepath.Join(target, "b.txt")
	res, err := e.Run(ctx, plan, archive.RunOptions{OnEvent: func(ev archive.Event) {
		if ev.Kind != archive.EventProgress {
			return
		}
		once.Do(func() {
			if werr := os.WriteFile(blocker, []byte("blocker"), 0o644); werr != nil {
				t.Errorf("write blocker: %v", werr)
			}
		})
	}})
	if err != nil {
		t.Fatalf("partial commit returned an error instead of a truthful result: %v", err)
	}
	if res.Status != archive.RunCompletedWithFailures {
		t.Fatalf("status = %s, want completedWithFailures (%+v)", res.Status, res)
	}
	if res.Files != 1 || res.Directories != 0 || res.Bytes != int64(len("aaa")) {
		t.Fatalf("partial counts = %+v", res)
	}
	first := filepath.Join(target, "a.txt")
	publishSameStrings(t, "partial artifacts", res.Artifacts, []string{first})
	if len(res.Failures) != 1 || res.Failures[0].Path != blocker || res.Failures[0].Code != string(CodeConflict) {
		t.Fatalf("partial failures = %+v", res.Failures)
	}
	if data, err := os.ReadFile(first); err != nil || string(data) != "aaa" {
		t.Fatalf("published file = %q err=%v", data, err)
	}
	if data, err := os.ReadFile(blocker); err != nil || string(data) != "blocker" {
		t.Fatalf("blocker file changed: %q err=%v", data, err)
	}
	publishAssertNoStaging(t, target)
}

func TestRunExtractCorruptAndTamperedStaging(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged extraction is only implemented on macOS")
	}
	fx := newPublishFixtures(t)
	ctx := shortCtx(t)

	t.Run("stored 7z with bad data CRC does not publish", func(t *testing.T) {
		e := openPublishEngine(t, publishWriteGates())
		target := t.TempDir()
		ref := publishRef(t, fx.badCRC7z)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan should inspect the intact header: %v", err)
		}
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("extraction of a CRC-corrupt archive succeeded")
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("CRC-corrupt extraction published entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("truncated archive is rejected at plan", func(t *testing.T) {
		e := openPublishEngine(t, publishWriteGates())
		trunc := filepath.Join(t.TempDir(), "trunc.7z")
		publishCopy(t, fx.onedir7z, trunc)
		info, err := os.Stat(trunc)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(trunc, info.Size()/2); err != nil {
			t.Fatal(err)
		}
		ref := publishRef(t, trunc)
		if _, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: t.TempDir(), Layout: archive.ExtractSmart}); err == nil {
			t.Fatalf("Plan accepted a truncated archive")
		}
	})

	t.Run("tampered staged output is rejected before commit", func(t *testing.T) {
		target := t.TempDir()
		worker, moduleDir := publishTamperWorker(t, target, "extract")
		e := openPublishEngineAt(t, worker, moduleDir, publishWriteGates())
		ref := publishRef(t, fx.onedir7z)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		_, err = e.Run(ctx, plan, archive.RunOptions{})
		if err == nil {
			t.Fatalf("host accepted a tampered staged file")
		}
		if code, _ := ErrorCodeOf(err); code != CodeVerification {
			t.Fatalf("tampered staging code = %s, want VerificationFailed (%v)", code, err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("tampered staging published entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})
}

func TestRunExtractCancelAndKillCleanup(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged extraction is only implemented on macOS")
	}
	ctx := shortCtx(t)
	fxDir := t.TempDir()
	bigArchive, _ := publishBigArchive(t, fxDir)

	t.Run("cancel before commit cleans and reports cancelled", func(t *testing.T) {
		e := openPublishEngine(t, publishWriteGates())
		target := t.TempDir()
		ref := publishRef(t, bigArchive)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		var once sync.Once
		var progress atomic.Int32
		res, err := e.Run(runCtx, plan, archive.RunOptions{OnEvent: func(ev archive.Event) {
			if ev.Kind == archive.EventProgress {
				progress.Add(1)
				once.Do(cancel)
			}
		}})
		if err != nil {
			t.Fatalf("cancelled extraction returned error: %v", err)
		}
		if res.Status != archive.RunCancelled {
			t.Fatalf("status = %s, want cancelled (%+v)", res.Status, res)
		}
		if progress.Load() == 0 {
			t.Fatalf("no progress was observed before cancel")
		}
		if len(res.Artifacts) != 0 {
			t.Fatalf("cancelled extraction listed artifacts: %v", res.Artifacts)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("cancelled extraction published entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("worker SIGKILL cleans and reports crash", func(t *testing.T) {
		wrapper, moduleDir, pidFile := publishPIDWorker(t)
		e := openPublishEngineAt(t, wrapper, moduleDir, publishWriteGates())
		target := t.TempDir()
		ref := publishRef(t, bigArchive)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		var once sync.Once
		var killed atomic.Bool
		_, err = e.Run(ctx, plan, archive.RunOptions{OnEvent: func(ev archive.Event) {
			if ev.Kind != archive.EventProgress {
				return
			}
			once.Do(func() {
				pid, ok := readLastPID(t, pidFile)
				if ok && pid > 0 {
					killPID(pid)
					killed.Store(true)
				}
			})
		}})
		if err == nil {
			t.Fatalf("Run succeeded after its worker was killed")
		}
		if !killed.Load() {
			t.Skipf("worker PID was not observable before progress finished: %v", err)
		}
		if code, _ := ErrorCodeOf(err); code != CodeEngineCrashed {
			t.Fatalf("killed worker code = %s, want EngineCrashed (%v)", code, err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("killed extraction published entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})
}

var (
	_ = errors.New
	_ = context.Background
)

func TestRunExtractGZipSupportedAndGateClosed(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged extraction is only implemented on macOS")
	}
	fx := newPublishFixtures(t)
	ctx := shortCtx(t)

	t.Run("gzip smart extract publishes the decoded file", func(t *testing.T) {
		e := openPublishEngine(t, publishWriteGates())
		target := t.TempDir()
		ref := publishRef(t, fx.gzipPath)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan gzip: %v", err)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err != nil {
			t.Fatalf("Run gzip extract: %v", err)
		}
		if res.Status != archive.RunCompleted || res.Files != 1 || res.Directories != 0 || len(res.Artifacts) != 1 {
			t.Fatalf("gzip extract result = %+v", res)
		}
		want := filepath.Join(target, "hello.txt")
		if len(res.Artifacts) != 1 || res.Artifacts[0] != want {
			t.Fatalf("artifacts = %v, want [%s]", res.Artifacts, want)
		}
		got, err := os.ReadFile(want)
		if err != nil {
			t.Fatalf("read extracted gzip content: %v", err)
		}
		if string(got) != "hello mygozip" {
			t.Fatalf("extracted gzip content = %q", got)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("extract gate off stays unsupported with zero writes", func(t *testing.T) {
		e := openPublishEngine(t, archive.StageGates{archive.GateRead: true})
		target := t.TempDir()
		ref := publishRef(t, fx.gzipPath)
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
		if err != nil {
			t.Fatalf("Plan gzip under read-only gates: %v", err)
		}
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("gzip extract succeeded without the verified extract gate")
		} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("code = %s, want Unsupported (%v)", code, err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("closed extract gate wrote entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})
}

func TestRunExtractTarContentBindingRejectsSameSizeTamper(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged extraction is only implemented on macOS")
	}
	ctx := shortCtx(t)
	tarPath := filepath.Join(t.TempDir(), "leading-markers.tar")
	writePlannerTar(t, tarPath, []plannerTarEntry{
		{name: "./hello.txt", data: "leading hello VR-TAR-MARKER-LEAD"},
		{name: "./in/", dir: true},
		{name: "./in/sub/", dir: true},
		{name: "./in/sub/nested.txt", data: "nested VR-TAR-MARKER-NEST"},
	})
	cases := []struct{ name, needle, mode string }{
		{"publish-hello", "VR-TAR-MARKER-LEAD", "publish"},
		{"publish-nested", "VR-TAR-MARKER-NEST", "publish"},
		{"private-verify-hello", "VR-TAR-MARKER-LEAD", "verify"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := t.TempDir()
			verifyTmp := t.TempDir()
			worker, moduleDir := publishContentTamperWorker(t, target, verifyTmp, "extract", tc.mode, tc.needle)
			t.Setenv("TMPDIR", verifyTmp)
			e := openPublishEngineAt(t, worker, moduleDir, publishWriteGates())
			ref := publishRef(t, tarPath)
			plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			res, err := e.Run(ctx, plan, archive.RunOptions{})
			if err == nil {
				t.Fatalf("same-size tampered TAR was published: %+v", res)
			}
			if code, _ := ErrorCodeOf(err); code != CodeVerification {
				t.Fatalf("code = %s, want VerificationFailed (%v)", code, err)
			}
			if strings.Contains(err.Error(), verifyTmp) || strings.Contains(err.Error(), "mygozip-verify-") {
				t.Fatalf("error leaked the private verification path: %v", err)
			}
			if entries, _ := os.ReadDir(target); len(entries) != 0 {
				t.Fatalf("tampered extract published entries: %v", entries)
			}
			publishAssertNoStaging(t, target)
			publishAssertTempCleaned(t, verifyTmp)
		})
	}
}

func TestRunExtractTarBindsDirectoriesEmptyFilesAndLinks(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged extraction is only implemented on macOS")
	}
	ctx := shortCtx(t)
	tarPath := filepath.Join(t.TempDir(), "layout.tar")
	writePlannerTar(t, tarPath, []plannerTarEntry{
		{name: "./pkg", dir: true},
		{name: "./pkg/empty.txt"},
		{name: "./pkg/real.txt", data: "linked content VR-LINK"},
		{name: "./pkg/link.txt", link: "real.txt"},
	})
	target := t.TempDir()
	verifyTmp := t.TempDir()
	t.Setenv("TMPDIR", verifyTmp)
	e := openPublishEngine(t, publishWriteGates())
	ref := publishRef(t, tarPath)
	plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	res, err := e.Run(ctx, plan, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != archive.RunCompleted || res.Files != 3 || res.Directories != 1 || res.Bytes != int64(len("linked content VR-LINK")) {
		t.Fatalf("result = %+v", res)
	}
	if strings.Contains(strings.Join(res.Artifacts, ","), verifyTmp) || strings.Contains(strings.Join(res.Artifacts, ","), "mygozip-verify-") {
		t.Fatalf("artifacts leaked verification data: %v", res.Artifacts)
	}
	publishExpectExactEntries(t, target, "pkg")
	if info, serr := os.Lstat(filepath.Join(target, "pkg", "empty.txt")); serr != nil || !info.Mode().IsRegular() || info.Size() != 0 {
		t.Fatalf("empty.txt lstat = %v err=%v", info, serr)
	}
	if data, rerr := os.ReadFile(filepath.Join(target, "pkg", "real.txt")); rerr != nil || string(data) != "linked content VR-LINK" {
		t.Fatalf("real.txt = %q err=%v", data, rerr)
	}
	if link, lerr := os.Readlink(filepath.Join(target, "pkg", "link.txt")); lerr != nil || link != "real.txt" {
		t.Fatalf("link.txt = %q err=%v", link, lerr)
	}
	publishAssertNoStaging(t, target)
	publishAssertTempCleaned(t, verifyTmp)
}

// publishExpectExactEntries fails when dir contains entries other than want.
func publishExpectExactEntries(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	got := make([]string, 0, len(entries))
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	sort.Strings(got)
	sortedWant := append([]string(nil), want...)
	sort.Strings(sortedWant)
	if strings.Join(got, "|") != strings.Join(sortedWant, "|") {
		t.Fatalf("%s entries = %v, want %v", dir, got, sortedWant)
	}
}
