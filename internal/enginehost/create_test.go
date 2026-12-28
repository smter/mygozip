package enginehost

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"mygozip/internal/archive"
)

func publishCurrentInSnapshot(t *testing.T, inDir string) map[string]writeTreeEntry {
	t.Helper()
	want := publishWantArchiveTree(t, inDir, "in")
	want["in"] = writeTreeEntry{Kind: "dir"}
	return want
}

func TestRunCreateFormatsRealCore(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	fx := newPublishFixtures(t)
	e := openPublishEngine(t, publishWriteGates())
	ctx := shortCtx(t)
	cases := []struct {
		name   string
		format archive.Format
		level  archive.LevelSelection
		ext    string
		marker string
		wantX  string
	}{
		{name: "7z-maximum-x7", format: archive.Format7z, level: plannerMax(t), ext: ".7z", marker: "LZMA2", wantX: "7"},
		{name: "7z-ultra-x9", format: archive.Format7z, level: plannerLevel(t, archive.LevelUltra), ext: ".7z", marker: "LZMA2", wantX: "9"},
		{name: "zip-x5", format: archive.FormatZip, level: plannerLevel(t, 5), ext: ".zip", marker: "Deflate", wantX: "5"},
		{name: "tar-plain", format: archive.FormatTar, level: archive.AutoLevel(), ext: ".tar"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := t.TempDir()
			plan, err := e.Plan(ctx, archive.Request{
				Operation: archive.OperationCreate, Inputs: []string{fx.inDir}, TargetDir: target,
				Format: tc.format, Level: tc.level,
			})
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			if final := filepath.Join(target, "in"+tc.ext); plan.Target.Name != "in"+tc.ext {
				t.Fatalf("plan target = %+v, want %s", plan.Target, final)
			}
			if tc.wantX != "" {
				props, _ := resolvedProperties(t, plan)
				if props["x"] != tc.wantX {
					t.Fatalf("resolved level x = %q, want %q (props %v)", props["x"], tc.wantX, props)
				}
			}
			if raw := plannerPlanJSON(t, plan); strings.Contains(strings.ToLower(raw), "password") {
				t.Fatalf("plan JSON mentions password: %s", raw)
			}
			res, err := e.Run(ctx, plan, archive.RunOptions{})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			final := filepath.Join(target, "in"+tc.ext)
			info, serr := os.Stat(final)
			if serr != nil {
				t.Fatalf("published archive missing: %v", serr)
			}
			if res.Status != archive.RunCompleted || res.Files != 3 || res.Directories != 3 || res.Bytes != info.Size() {
				t.Fatalf("result = %+v (archive size %d)", res, info.Size())
			}
			publishSameStrings(t, "artifacts", res.Artifacts, []string{final})
			if len(res.Failures) != 0 {
				t.Fatalf("unexpected failures: %+v", res.Failures)
			}
			entries, rerr := os.ReadDir(target)
			if rerr != nil || len(entries) != 1 || entries[0].Name() != "in"+tc.ext {
				t.Fatalf("target entries = %v err=%v", entries, rerr)
			}
			publishAssertNoStaging(t, target)
			runOracle(t, "", "t", final)
			if tc.marker != "" {
				if listing := writeOracleListing(t, final, ""); !strings.Contains(listing, tc.marker) {
					t.Fatalf("oracle listing lacks method %q:\n%s", tc.marker, listing)
				}
			}
			oracle := publishOracleTree(t, final, "")
			want := publishCurrentInSnapshot(t, fx.inDir)
			writeAssertTrees(t, tc.name, want, writeSnapshot(t, oracle))
		})
	}
}

func TestRunCreateEncryptedPromptOnce(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	fx := newPublishFixtures(t)
	e := openPublishEngine(t, publishWriteGates())
	ctx := shortCtx(t)
	cases := []struct {
		name   string
		enc    archive.Encryption
		level  archive.LevelSelection
		ext    string
		marker string
		header bool
	}{
		{name: "7z-header-aes-x7", enc: archive.Encryption{Mode: archive.EncryptionAES256, EncryptHeaders: true}, level: plannerMax(t), ext: ".7z", marker: "Encrypted = +", header: true},
		{name: "zip-aes256-x5", enc: archive.Encryption{Mode: archive.EncryptionAES256}, level: plannerLevel(t, 5), ext: ".zip", marker: "AES-256"},
		{name: "zip-zipcrypto-x5", enc: archive.Encryption{Mode: archive.EncryptionZipCrypto}, level: plannerLevel(t, 5), ext: ".zip", marker: "ZipCrypto"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := t.TempDir()
			plan, err := e.Plan(ctx, archive.Request{
				Operation: archive.OperationCreate, Inputs: []string{fx.inDir}, TargetDir: target,
				Format: archive.Format7z, Level: tc.level, Encryption: tc.enc,
			})
			if tc.ext == ".zip" {
				plan, err = e.Plan(ctx, archive.Request{
					Operation: archive.OperationCreate, Inputs: []string{fx.inDir}, TargetDir: target,
					Format: archive.FormatZip, Level: tc.level, Encryption: tc.enc,
				})
			}
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			if raw := plannerPlanJSON(t, plan); strings.Contains(raw, publishPassword) || strings.Contains(strings.ToLower(raw), "password") {
				t.Fatalf("plan JSON mentions a secret: %s", raw)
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
			final := filepath.Join(target, "in"+tc.ext)
			if res.Status != archive.RunCompleted || res.Files != 3 || res.Directories != 3 || len(res.Artifacts) != 1 || res.Artifacts[0] != final {
				t.Fatalf("result = %+v", res)
			}
			// One user prompt per Run batch: create plus the verification
			// inspect/test reuse the same private password.
			if prompts.Load() != 1 {
				t.Fatalf("prompts = %d, want 1 per Run batch", prompts.Load())
			}
			if strings.Contains(strings.Join(res.Artifacts, ","), publishPassword) {
				t.Fatalf("artifact path leaked the password")
			}
			entries, _ := os.ReadDir(target)
			if len(entries) != 1 || entries[0].Name() != "in"+tc.ext {
				t.Fatalf("target entries = %v", entries)
			}
			publishAssertNoStaging(t, target)
			if _, err := writeOracleTry(t, "", "t", final); err == nil {
				t.Fatalf("oracle tested an encrypted archive without a password")
			}
			if _, err := writeOracleTry(t, "", "t", "-p"+publishPassword, final); err != nil {
				t.Fatalf("oracle test with password: %v", err)
			}
			if listing := writeOracleListing(t, final, publishPassword); !strings.Contains(listing, tc.marker) {
				t.Fatalf("oracle listing lacks %q:\n%s", tc.marker, listing)
			}
			if tc.header {
				if _, err := writeOracleTry(t, "", "l", final); err == nil {
					t.Fatalf("oracle listed a header-encrypted archive without a password")
				}
			}
			oracle := publishOracleTree(t, final, publishPassword)
			writeAssertTrees(t, tc.name, publishCurrentInSnapshot(t, fx.inDir), writeSnapshot(t, oracle))
		})
	}
}

func TestRunCreateConflictReplaceAndIdentity(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	fx := newPublishFixtures(t)
	e := openPublishEngine(t, publishWriteGates())
	ctx := shortCtx(t)
	max := plannerMax(t)
	newPlan := func(t *testing.T, target string, overwrite archive.OverwritePolicy) (archive.OperationPlan, error) {
		t.Helper()
		req := archive.Request{Operation: archive.OperationCreate, Inputs: []string{fx.inDir}, TargetDir: target, Format: archive.Format7z, Level: max}
		req.Overwrite = overwrite
		return e.Plan(ctx, req)
	}

	t.Run("ask refuses existing archive", func(t *testing.T) {
		target := t.TempDir()
		existing := filepath.Join(target, "in.7z")
		if err := os.WriteFile(existing, []byte("old-archive"), 0o644); err != nil {
			t.Fatal(err)
		}
		plan, err := newPlan(t, target, "")
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if !plannerHasWarning(plan.Warnings, warnTargetExists) {
			t.Fatalf("plan has no targetExists warning: %+v", plan.Warnings)
		}
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("Ask create overwrote the target")
		} else if code, _ := ErrorCodeOf(err); code != CodeConflict {
			t.Fatalf("code = %s, want Conflict (%v)", code, err)
		}
		if data, _ := os.ReadFile(existing); string(data) != "old-archive" {
			t.Fatalf("Ask create changed the target: %q", data)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("replace swaps confirmed archive", func(t *testing.T) {
		target := t.TempDir()
		existing := filepath.Join(target, "in.7z")
		if err := os.WriteFile(existing, []byte("old-archive"), 0o644); err != nil {
			t.Fatal(err)
		}
		plan, err := newPlan(t, target, archive.OverwriteReplace)
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err != nil {
			t.Fatalf("Replace Run: %v", err)
		}
		if res.Status != archive.RunCompleted || len(res.Artifacts) != 1 {
			t.Fatalf("result = %+v", res)
		}
		runOracle(t, "", "t", existing)
		if data, _ := os.ReadFile(existing); string(data) == "old-archive" || len(data) == 0 {
			t.Fatalf("Replace did not publish the new archive")
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("replace refuses identity change during run", func(t *testing.T) {
		target := t.TempDir()
		existing := filepath.Join(target, "in.7z")
		if err := os.WriteFile(existing, []byte("old-archive"), 0o644); err != nil {
			t.Fatal(err)
		}
		plan, err := newPlan(t, target, archive.OverwriteReplace)
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		var once sync.Once
		_, err = e.Run(ctx, plan, archive.RunOptions{OnEvent: func(ev archive.Event) {
			if ev.Kind != archive.EventProgress {
				return
			}
			once.Do(func() {
				_ = os.Remove(existing)
				_ = os.WriteFile(existing, []byte("newer-content"), 0o644)
			})
		}})
		if err == nil {
			t.Fatalf("Replace overwrote a target whose identity changed")
		}
		if code, _ := ErrorCodeOf(err); code != CodeConflict {
			t.Fatalf("identity-change code = %s, want Conflict (%v)", code, err)
		}
		if data, _ := os.ReadFile(existing); string(data) != "newer-content" {
			t.Fatalf("changed target was overwritten: %q", data)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("concurrent creation is never overwritten", func(t *testing.T) {
		target := t.TempDir()
		existing := filepath.Join(target, "in.7z")
		plan, err := newPlan(t, target, "")
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		var once sync.Once
		_, err = e.Run(ctx, plan, archive.RunOptions{OnEvent: func(ev archive.Event) {
			if ev.Kind != archive.EventProgress {
				return
			}
			once.Do(func() { _ = os.WriteFile(existing, []byte("appeared"), 0o644) })
		}})
		if err == nil {
			t.Fatalf("Ask create overwrote a concurrently created target")
		}
		if code, _ := ErrorCodeOf(err); code != CodeConflict {
			t.Fatalf("concurrent target code = %s, want Conflict (%v)", code, err)
		}
		if data, _ := os.ReadFile(existing); string(data) != "appeared" {
			t.Fatalf("concurrent target changed: %q", data)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("replace refuses non-file target", func(t *testing.T) {
		target := t.TempDir()
		existing := filepath.Join(target, "in.7z")
		if err := os.Mkdir(existing, 0o755); err != nil {
			t.Fatal(err)
		}
		plan, err := newPlan(t, target, archive.OverwriteReplace)
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("Replace created over a directory")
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
		plan, err := newPlan(t, target, archive.OverwriteRenameExisting)
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("unsupported policy Run succeeded")
		} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("code = %s, want Unsupported (%v)", code, err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("unsupported policy wrote entries: %v", entries)
		}
	})
}

func TestRunCreateChangedInputsAndTarget(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	fx := newPublishFixtures(t)
	e := openPublishEngine(t, publishWriteGates())
	ctx := shortCtx(t)
	max := plannerMax(t)

	t.Run("changed file input is stale", func(t *testing.T) {
		dir := t.TempDir()
		input := filepath.Join(dir, "hello.txt")
		publishCopy(t, filepath.Join(fx.src, "hello.txt"), input)
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: target, Format: archive.Format7z, Level: max})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		f, err := os.OpenFile(input, os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte("changed"))
		_ = f.Close()
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("Run accepted a changed file input")
		} else if code, _ := ErrorCodeOf(err); code != CodePlanStale {
			t.Fatalf("code = %s, want PlanStale (%v)", code, err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("stale input wrote entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("removed input is stale", func(t *testing.T) {
		dir := t.TempDir()
		input := filepath.Join(dir, "hello.txt")
		publishCopy(t, filepath.Join(fx.src, "hello.txt"), input)
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: target, Format: archive.Format7z, Level: max})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if err := os.Remove(input); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("Run accepted a removed input")
		} else if code, _ := ErrorCodeOf(err); code != CodePlanStale {
			t.Fatalf("code = %s, want PlanStale (%v)", code, err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("removed input wrote entries: %v", entries)
		}
	})

	t.Run("ordinary directory content change is archived and verified", func(t *testing.T) {
		inDir := filepath.Join(t.TempDir(), "in")
		if err := os.MkdirAll(inDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(inDir, "a.txt"), []byte("a"), 0o644); err != nil {
			t.Fatal(err)
		}
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: target, Format: archive.Format7z, Level: max})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if err := os.WriteFile(filepath.Join(inDir, "added.txt"), []byte("added later"), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err != nil {
			t.Fatalf("Run with changed directory content: %v", err)
		}
		if res.Files != 2 || res.Directories != 1 || len(res.Artifacts) != 1 {
			t.Fatalf("result = %+v", res)
		}
		final := res.Artifacts[0]
		runOracle(t, "", "t", final)
		oracle := publishOracleTree(t, final, "")
		want := writeSnapshot(t, inDir)
		prefixed := make(map[string]writeTreeEntry, len(want))
		for rel, entry := range want {
			prefixed["in/"+rel] = entry
		}
		prefixed["in"] = writeTreeEntry{Kind: "dir"}
		writeAssertTrees(t, "changed-dir", prefixed, writeSnapshot(t, oracle))
		publishAssertNoStaging(t, target)
	})

	t.Run("symlink input is unsupported and writes nothing", func(t *testing.T) {
		dir := t.TempDir()
		inDir := filepath.Join(dir, "in")
		if err := os.MkdirAll(inDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(inDir, "a.txt"), []byte("a"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("a.txt", filepath.Join(inDir, "link.txt")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: target, Format: archive.Format7z, Level: max})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("symlink input create succeeded")
		} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("code = %s, want Unsupported (%v)", code, err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("symlink input wrote entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("replaced target root is stale", func(t *testing.T) {
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{fx.inDir}, TargetDir: target, Format: archive.Format7z, Level: max})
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

	t.Run("absent target root is created", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "new-out")
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{fx.inDir}, TargetDir: target, Format: archive.Format7z, Level: max})
		if err != nil {
			t.Fatalf("Plan absent target: %v", err)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err != nil {
			t.Fatalf("Run absent target: %v", err)
		}
		final := filepath.Join(target, "in.7z")
		if res.Status != archive.RunCompleted || len(res.Artifacts) != 1 || res.Artifacts[0] != final {
			t.Fatalf("result = %+v", res)
		}
		runOracle(t, "", "t", final)
		publishAssertNoStaging(t, target)
	})
}

func TestRunCreateExtensionGateStaysClosed(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	fx := newPublishFixtures(t)
	e := openPublishEngine(t, publishWriteGates())
	ctx := shortCtx(t)
	target := t.TempDir()
	plan, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationCreate, Inputs: []string{fx.inDir}, TargetDir: target,
		Format: archive.FormatZstd,
	})
	if err != nil {
		if code, _ := ErrorCodeOf(err); code == CodeUnsupported {
			t.Logf("native Zstd handler is not compiled into this runtime: %v", err)
			return
		}
		t.Fatalf("Plan Zstd: %v", err)
	}
	if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
		t.Fatalf("native extension create succeeded without the verified extension gate")
	} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
		t.Fatalf("code = %s, want Unsupported (%v)", code, err)
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Fatalf("extension create wrote entries: %v", entries)
	}
}

func TestRunCreateCancelAndKillCleanup(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	ctx := shortCtx(t)
	store := plannerLevel(t, archive.LevelStore)
	bigIn := publishBigInput(t, t.TempDir())

	t.Run("cancel before commit cleans and reports cancelled", func(t *testing.T) {
		e := openPublishEngine(t, publishWriteGates())
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{bigIn}, TargetDir: target, Format: archive.Format7z, Level: store})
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
			t.Fatalf("cancelled creation returned error: %v", err)
		}
		if res.Status != archive.RunCancelled {
			t.Fatalf("status = %s, want cancelled (%+v)", res.Status, res)
		}
		if progress.Load() == 0 {
			t.Fatalf("no progress observed before cancel")
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("cancelled creation published entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("worker SIGKILL cleans and reports crash", func(t *testing.T) {
		wrapper, moduleDir, pidFile := publishPIDWorker(t)
		e := openPublishEngineAt(t, wrapper, moduleDir, publishWriteGates())
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{bigIn}, TargetDir: target, Format: archive.Format7z, Level: store})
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
			t.Fatalf("killed creation published entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})
}

func TestRunCreateTamperedStagingIsRejected(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	fx := newPublishFixtures(t)
	ctx := shortCtx(t)
	target := t.TempDir()
	worker, moduleDir := publishTamperWorker(t, target, "create")
	e := openPublishEngineAt(t, worker, moduleDir, publishWriteGates())
	plan, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationCreate, Inputs: []string{fx.inDir}, TargetDir: target,
		Format: archive.Format7z, Level: plannerMax(t),
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	_, err = e.Run(ctx, plan, archive.RunOptions{})
	if err == nil {
		t.Fatalf("host accepted a corrupted produced archive")
	}
	code, _ := ErrorCodeOf(err)
	switch code {
	case CodeCorrupt, CodeVerification, CodeNotAnArchive, CodeEngineProtocol:
	default:
		t.Fatalf("corrupted archive code = %s (%v)", code, err)
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Fatalf("corrupted archive was published: %v", entries)
	}
	publishAssertNoStaging(t, target)
}

func TestRunCreateUnverifiedFormatIsExplicitUnsupported(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	fx := newPublishFixtures(t)
	e := openPublishEngine(t, publishWriteGates())
	ctx := shortCtx(t)
	target := t.TempDir()
	plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{fx.inDir}, TargetDir: target, Format: archive.FormatGZip, Level: plannerLevel(t, 5)})
	if err != nil {
		if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("Plan gzip code = %s, want Unsupported (%v)", code, err)
		}
	} else if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
		t.Fatalf("unverified GZip create succeeded")
	} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
		t.Fatalf("code = %s, want Unsupported (%v)", code, err)
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Fatalf("unverified format wrote entries: %v", entries)
	}
	publishAssertNoStaging(t, target)
}
