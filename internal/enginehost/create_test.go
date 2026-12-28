package enginehost

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
		Operation: archive.OperationCreate, Inputs: []string{filepath.Join(fx.src, "hello.txt")}, TargetDir: target,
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

func TestRunCreateGZipSingleStreamRulesAndGate(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	fx := newPublishFixtures(t)
	ctx := shortCtx(t)
	single := filepath.Join(fx.src, "hello.txt")

	t.Run("single regular file creates zip-named gzip with stored input name", func(t *testing.T) {
		e := openPublishEngine(t, publishWriteGates())
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{single}, TargetDir: target, Format: archive.FormatGZip, Level: plannerLevel(t, 5)})
		if err != nil {
			t.Fatalf("Plan gzip: %v", err)
		}
		if plan.Target.Name != "hello.gz" {
			t.Fatalf("default gzip output name = %q, want hello.gz", plan.Target.Name)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err != nil {
			t.Fatalf("Run gzip create: %v", err)
		}
		final := filepath.Join(target, "hello.gz")
		if res.Status != archive.RunCompleted || res.Files != 1 || res.Directories != 0 || len(res.Artifacts) != 1 || res.Artifacts[0] != final {
			t.Fatalf("gzip create result = %+v", res)
		}
		runOracle(t, "", "t", final)
		listing, err := e.Inspect(ctx, archive.ArchiveRef{Path: final}, archive.InspectOptions{})
		if err != nil {
			t.Fatalf("Inspect created gzip: %v", err)
		}
		if listing.Format != archive.FormatGZip || len(listing.Entries) != 1 || listing.Entries[0].Path != "hello.txt" || listing.Entries[0].Directory {
			t.Fatalf("created gzip listing = %+v", listing)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("directory input is unsupported before staging", func(t *testing.T) {
		e := openPublishEngine(t, publishWriteGates())
		target := t.TempDir()
		if _, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{fx.inDir}, TargetDir: target, Format: archive.FormatGZip, Level: plannerLevel(t, 5)}); err == nil {
			t.Fatalf("Plan gzip accepted a directory input")
		} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("directory code = %s, want Unsupported (%v)", code, err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("rejected gzip directory input wrote entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("multiple inputs and encryption are unsupported before staging", func(t *testing.T) {
		e := openPublishEngine(t, publishWriteGates())
		target := t.TempDir()
		second := filepath.Join(fx.src, "other", "other.txt")
		if _, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{single, second}, TargetDir: target, Format: archive.FormatGZip, Level: plannerLevel(t, 5)}); err == nil {
			t.Fatalf("Plan gzip accepted two inputs")
		} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("multiple inputs code = %s, want Unsupported (%v)", code, err)
		}
		if _, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{single}, TargetDir: target, Format: archive.FormatGZip, Level: plannerLevel(t, 5), Encryption: archive.Encryption{Mode: archive.EncryptionAES256}}); err == nil {
			t.Fatalf("Plan gzip accepted AES-256 encryption")
		} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("encryption code = %s, want Unsupported (%v)", code, err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("rejected gzip options wrote entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("create gate off stays unsupported with zero writes", func(t *testing.T) {
		e := openPublishEngine(t, archive.StageGates{archive.GateRead: true})
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{single}, TargetDir: target, Format: archive.FormatGZip, Level: plannerLevel(t, 5)})
		if err != nil {
			t.Fatalf("Plan gzip under read-only gates: %v", err)
		}
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("gzip create succeeded without the verified create gate")
		} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("code = %s, want Unsupported (%v)", code, err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("closed create gate wrote entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})
}

// publishAssertTempCleaned fails when private verification data was left in the
// isolated TMPDIR after a Run.
func publishAssertTempCleaned(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read verification temp dir: %v", err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("verification temp dir not cleaned: %v", names)
	}
}

// publishContentTamperWorker wraps the real worker with a Python proxy that
// flips one same-size data byte after a successful staged write. mode
// "publish" mutates the target staging tree; mode "verify" mutates only the
// private verification stage created under verifyTmp. op selects the staged
// operation and needle selects the byte to flip (empty flips the middle byte).
func publishContentTamperWorker(t *testing.T, target, verifyTmp, op, mode, needle string) (workerPath, moduleDir string) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required for the tamper proxy fixture")
	}
	code := strings.Join([]string{
		"import sys, os, json, struct, subprocess, glob, threading",
		"REAL = __REAL__",
		"TARGET = __TARGET__",
		"VERIFY_TMP = __VERIFY_TMP__",
		"OP = __OP__",
		"MODE = __MODE__",
		"NEEDLE = __NEEDLE__",
		"child = subprocess.Popen([REAL] + sys.argv[1:], stdin=subprocess.PIPE, stdout=subprocess.PIPE, pass_fds=(3,))",
		"last = {'type': ''}",
		"def read_frame(stream):",
		"    hdr = stream.read(4)",
		"    if len(hdr) < 4:",
		"        return None",
		"    n = struct.unpack('>I', hdr)[0]",
		"    data = stream.read(n)",
		"    if len(data) < n:",
		"        return None",
		"    return data",
		"def write_frame(stream, data):",
		"    stream.write(struct.pack('>I', len(data)) + data)",
		"    stream.flush()",
		"def pump_in():",
		"    while True:",
		"        data = read_frame(sys.stdin.buffer)",
		"        if data is None:",
		"            break",
		"        try:",
		"            last['type'] = json.loads(data.decode('utf-8')).get('type', '')",
		"        except Exception:",
		"            pass",
		"        write_frame(child.stdin, data)",
		"    try:",
		"        child.stdin.close()",
		"    except Exception:",
		"        pass",
		"threading.Thread(target=pump_in, daemon=True).start()",
		"def files_under(stages):",
		"    out = []",
		"    for stage in sorted(stages):",
		"        for root, _dirs, names in os.walk(stage):",
		"            for name in names:",
		"                p = os.path.join(root, name)",
		"                if os.path.isfile(p) and not os.path.islink(p):",
		"                    out.append(p)",
		"    return sorted(out)",
		"def flip(path):",
		"    with open(path, 'r+b') as f:",
		"        data = f.read()",
		"        if NEEDLE:",
		"            i = data.find(NEEDLE.encode('utf-8'))",
		"            if i < 0:",
		"                return False",
		"            pos = i",
		"        else:",
		"            if not data:",
		"                return False",
		"            pos = len(data) // 2",
		"        data = bytearray(data)",
		"        data[pos] ^= 0x20",
		"        f.seek(0)",
		"        f.write(data)",
		"        f.truncate()",
		"        return True",
		"def mutate_target():",
		"    for p in files_under(glob.glob(os.path.join(TARGET, '.mygozip-staging-*'))):",
		"        if flip(p):",
		"            return",
		"def mutate_verify():",
		"    for p in files_under(glob.glob(os.path.join(VERIFY_TMP, 'mygozip-verify-*', '.mygozip-staging-*'))):",
		"        if flip(p):",
		"            return",
		"want = 'extractApproved' if OP == 'extract' else 'createToStage'",
		"while True:",
		"    data = read_frame(child.stdout)",
		"    if data is None:",
		"        break",
		"    try:",
		"        msg = json.loads(data.decode('utf-8'))",
		"    except Exception:",
		"        msg = {}",
		"    if msg.get('type') == 'done' and msg.get('status') == 'ok':",
		"        if MODE == 'publish' and last['type'] == want:",
		"            mutate_target()",
		"        elif MODE == 'verify' and last['type'] == 'extractApproved' and glob.glob(os.path.join(VERIFY_TMP, 'mygozip-verify-*')):",
		"            mutate_verify()",
		"    write_frame(sys.stdout.buffer, data)",
		"rc = child.wait()",
		"sys.exit(rc)",
		"",
	}, "\n")
	code = strings.Replace(code, "__REAL__", strconv.Quote("REALPLACEHOLDER"), 1)
	code = strings.Replace(code, "__TARGET__", strconv.Quote(target), 1)
	code = strings.Replace(code, "__VERIFY_TMP__", strconv.Quote(verifyTmp), 1)
	code = strings.Replace(code, "__OP__", strconv.Quote(op), 1)
	code = strings.Replace(code, "__MODE__", strconv.Quote(mode), 1)
	code = strings.Replace(code, "__NEEDLE__", strconv.Quote(needle), 1)
	return publishCustomRuntime(t, func(realWorker string) string {
		return "#!" + python + "\n" + strings.Replace(code, strconv.Quote("REALPLACEHOLDER"), strconv.Quote(realWorker), 1)
	})
}

func TestRunCreateTarContentBindingRejectsSameSizeTamper(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	inDir := publishMarkerInputTree(t)
	ctx := shortCtx(t)
	cases := []struct{ name, needle string }{
		{"readme", "VR-TAR-MARKER-ALPHA"},
		{"large", "vr large compressible text line"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := t.TempDir()
			verifyTmp := t.TempDir()
			worker, moduleDir := publishContentTamperWorker(t, target, verifyTmp, "create", "publish", tc.needle)
			t.Setenv("TMPDIR", verifyTmp)
			e := openPublishEngineAt(t, worker, moduleDir, publishWriteGates())
			plan, err := e.Plan(ctx, archive.Request{
				Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: target, Format: archive.FormatTar,
			})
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
				t.Fatalf("tampered create published entries: %v", entries)
			}
			publishAssertNoStaging(t, target)
			publishAssertTempCleaned(t, verifyTmp)
		})
	}
}

func TestRunCreatePrivateVerificationStageTamperIsRejected(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	inDir := publishMarkerInputTree(t)
	ctx := shortCtx(t)
	target := t.TempDir()
	verifyTmp := t.TempDir()
	worker, moduleDir := publishContentTamperWorker(t, target, verifyTmp, "create", "verify", "VR-TAR-MARKER-ALPHA")
	t.Setenv("TMPDIR", verifyTmp)
	e := openPublishEngineAt(t, worker, moduleDir, publishWriteGates())
	plan, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationCreate, Inputs: []string{inDir}, TargetDir: target, Format: archive.FormatTar,
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	res, err := e.Run(ctx, plan, archive.RunOptions{})
	if err == nil {
		t.Fatalf("tampered private verification stage was published: %+v", res)
	}
	if code, _ := ErrorCodeOf(err); code != CodeVerification {
		t.Fatalf("code = %s, want VerificationFailed (%v)", code, err)
	}
	if strings.Contains(err.Error(), verifyTmp) || strings.Contains(err.Error(), "mygozip-verify-") {
		t.Fatalf("error leaked the private verification path: %v", err)
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Fatalf("tampered private verification published entries: %v", entries)
	}
	publishAssertNoStaging(t, target)
	publishAssertTempCleaned(t, verifyTmp)
}

func TestRunCreateVerificationTempsAreCleanedAndEncryptedPromptOnce(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	fx := newPublishFixtures(t)
	ctx := shortCtx(t)
	target := t.TempDir()
	verifyTmp := t.TempDir()
	t.Setenv("TMPDIR", verifyTmp)
	e := openPublishEngine(t, publishWriteGates())
	plan, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationCreate, Inputs: []string{fx.inDir}, TargetDir: target, Format: archive.Format7z,
		Level: plannerMax(t), Encryption: archive.Encryption{Mode: archive.EncryptionAES256, EncryptHeaders: true},
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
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
	if res.Status != archive.RunCompleted || prompts.Load() != 1 {
		t.Fatalf("result = %+v prompts = %d, want completed with one prompt", res, prompts.Load())
	}
	if strings.Contains(strings.Join(res.Artifacts, ","), verifyTmp) || strings.Contains(strings.Join(res.Artifacts, ","), "mygozip-verify-") {
		t.Fatalf("artifacts leaked verification data: %v", res.Artifacts)
	}
	entries, rerr := os.ReadDir(target)
	if rerr != nil || len(entries) != 1 || entries[0].Name() != "in.7z" {
		t.Fatalf("target entries = %v err=%v", entries, rerr)
	}
	publishAssertNoStaging(t, target)
	publishAssertTempCleaned(t, verifyTmp)
}

func TestRunCreateSingleFileSymlinkInputIsRejected(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	fx := newPublishFixtures(t)
	ctx := shortCtx(t)
	dir := t.TempDir()
	backup := filepath.Join(dir, "backup.txt")
	publishCopy(t, filepath.Join(fx.src, "hello.txt"), backup)
	input := filepath.Join(dir, "hello.txt")
	if err := os.Link(backup, input); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	target := t.TempDir()
	e := openPublishEngine(t, publishWriteGates())
	plan, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: target, Format: archive.Format7z, Level: plannerMax(t),
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if err := os.Remove(input); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("backup.txt", input); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
		t.Fatalf("single-file symlink input was accepted")
	} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported && code != CodePlanStale {
		t.Fatalf("code = %s, want Unsupported or PlanStale (%v)", code, err)
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Fatalf("symlink input wrote entries: %v", entries)
	}
	publishAssertNoStaging(t, target)
}

// publishMarkerInputTree builds a real input tree containing the same-size
// markers the content-binding tamper tests flip in the produced TAR.
func publishMarkerInputTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	inDir := filepath.Join(root, "in")
	files := map[string][]byte{
		"docs/readme.md": []byte("vr readme VR-TAR-MARKER-ALPHA content\n"),
		"docs/large.txt": bytes.Repeat([]byte("vr large compressible text line 0123456789\n"), 600),
		"solo.txt":       []byte("vr solo content 7731\n"),
	}
	for rel, data := range files {
		p := filepath.Join(inDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(inDir, "empty-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	return inDir
}
