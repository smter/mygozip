package enginehost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"mygozip/internal/archive"
)

// nativeZSWorkerPaths locates a private runtime carrying the ZS native handlers.
// It never silently accepts a runtime without NanaZip.ZS.Codecs.so.
func nativeZSWorkerPaths(t *testing.T) (string, string) {
	t.Helper()
	type candidate struct{ label, path string }
	list := []candidate{
		{"MYGOZIP_ZS_WORKER_BIN", os.Getenv("MYGOZIP_ZS_WORKER_BIN")},
		{"MYGOZIP_WORKER_BIN", os.Getenv("MYGOZIP_WORKER_BIN")},
		{"private runtime", filepath.Join(repoRoot(t), "tmp", "native-safe-write-formats", "runtime-zs", "bin", "engine-worker")},
	}
	for _, c := range list {
		if c.path == "" {
			continue
		}
		abs, err := filepath.Abs(c.path)
		if err != nil {
			t.Fatalf("%s: %v", c.label, err)
		}
		if _, err := os.Stat(abs); err != nil {
			if c.label == "MYGOZIP_ZS_WORKER_BIN" {
				t.Fatalf("%s (%s) is unavailable: %v", c.label, abs, err)
			}
			continue
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(abs), "NanaZip.ZS.Codecs.so")); err != nil {
			if c.label == "MYGOZIP_ZS_WORKER_BIN" {
				t.Fatalf("%s (%s) has no NanaZip.ZS.Codecs.so: %v", c.label, abs, err)
			}
			continue
		}
		return abs, filepath.Dir(abs)
	}
	t.Skipf("native ZS runtime not available; set MYGOZIP_ZS_WORKER_BIN to a private runtime containing NanaZip.ZS.Codecs.so")
	return "", ""
}

func nativeOpenEngine(t *testing.T, gates archive.StageGates) *Engine {
	t.Helper()
	bin, moduleDir := nativeZSWorkerPaths(t)
	e, err := OpenEngine(shortCtx(t), EngineOptions{WorkerPath: bin, ModuleDir: moduleDir, Gates: gates})
	if err != nil {
		t.Fatalf("OpenEngine(%s): %v", bin, err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

func nativeWriteGates() archive.StageGates {
	return archive.StageGates{
		archive.GateRead: true, archive.GateExtractSafe: true, archive.GateCreate: true, archive.GateNativeExtension: true,
	}
}

func nativeTryOracle7zz(t *testing.T) string {
	t.Helper()
	p := os.Getenv("MYGOZIP_ORACLE_7ZZ")
	if p == "" {
		p = "/opt/homebrew/bin/7zz"
	}
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

func nativeOracleScratch(t *testing.T, label string) string {
	t.Helper()
	base := filepath.Join(repoRoot(t), "tmp", "native-safe-write-formats", "oracle-work")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(base, label+"-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// nativeZSOracleSetup resolves the explicit ZS oracle once. An ELF oracle is
// run inside the pinned Docker image; a native oracle runs directly. The
// oracle must be executable and report the ZS codecs, so an ordinary 7zz
// oracle is not accepted as a substitute.
var (
	nativeZSOracleOnce sync.Once
	nativeZSOracle     struct{ mode, oracle, docker, image string }
	nativeZSOracleErr  error
)

func nativeZSOracleSetup() (string, string, string, string, error) {
	nativeZSOracleOnce.Do(func() {
		path := os.Getenv("MYGOZIP_ORACLE_7ZZ_ZS")
		if path == "" {
			nativeZSOracleErr = errors.New("MYGOZIP_ORACLE_7ZZ_ZS is not set; set it to a real 7-Zip ZS executable (an ELF binary runs through Docker, a native binary runs directly)")
			return
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			nativeZSOracleErr = fmt.Errorf("MYGOZIP_ORACLE_7ZZ_ZS=%s: %w", path, err)
			return
		}
		st, err := os.Stat(abs)
		if err != nil {
			nativeZSOracleErr = fmt.Errorf("MYGOZIP_ORACLE_7ZZ_ZS=%s is unavailable: %w", abs, err)
			return
		}
		if st.IsDir() || st.Mode()&0o111 == 0 {
			nativeZSOracleErr = fmt.Errorf("MYGOZIP_ORACLE_7ZZ_ZS=%s is not an executable file", abs)
			return
		}
		mode := "native"
		f, err := os.Open(abs)
		if err != nil {
			nativeZSOracleErr = fmt.Errorf("MYGOZIP_ORACLE_7ZZ_ZS=%s: %w", abs, err)
			return
		}
		var magic [4]byte
		n, _ := f.Read(magic[:])
		_ = f.Close()
		if n == 4 && string(magic[:]) == "\x7fELF" {
			mode = "docker"
		}
		image := os.Getenv("MYGOZIP_DOCKER_IMAGE")
		if image == "" {
			image = "debian:stable-slim"
		}
		docker := ""
		if mode == "docker" {
			docker, err = exec.LookPath("docker")
			if err != nil {
				nativeZSOracleErr = fmt.Errorf("docker is required to run the ELF ZS oracle %s: %w", abs, err)
				return
			}
			if out, err := exec.Command(docker, "info").CombinedOutput(); err != nil {
				nativeZSOracleErr = fmt.Errorf("docker daemon is not available for the ZS oracle: %v\n%s", err, out)
				return
			}
		}
		info, err := nativeZSOracleOutput(mode, abs, docker, image, "", "i")
		if err != nil {
			nativeZSOracleErr = fmt.Errorf("cannot run ZS oracle %s: %w", abs, err)
			return
		}
		for _, codec := range []string{"brotli", "lz4", "lz5", "lizard", "zstd"} {
			if !nativeZSOracleHasCodec(info, codec) {
				nativeZSOracleErr = fmt.Errorf("MYGOZIP_ORACLE_7ZZ_ZS=%s is not a 7-Zip ZS oracle: codec %q missing from its i output; the ordinary 7zz oracle is not a substitute", abs, codec)
				return
			}
		}
		nativeZSOracle.mode, nativeZSOracle.oracle, nativeZSOracle.docker, nativeZSOracle.image = mode, abs, docker, image
	})
	return nativeZSOracle.mode, nativeZSOracle.oracle, nativeZSOracle.docker, nativeZSOracle.image, nativeZSOracleErr
}

func nativeZSOracleHasCodec(out, codec string) bool {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == codec {
			return true
		}
	}
	return false
}

func nativeZSOracleOutput(mode, oracle, docker, image, dir string, args ...string) (string, error) {
	var cmd *exec.Cmd
	if mode == "docker" {
		argv := []string{"run", "--rm", "-v", oracle + ":/oracle-7zz:ro"}
		if dir != "" {
			argv = append(argv, "-v", dir+":/data", "-w", "/data")
		}
		argv = append(argv, image, "/oracle-7zz")
		argv = append(argv, args...)
		cmd = exec.Command(docker, argv...)
	} else {
		cmd = exec.Command(oracle, args...)
		if dir != "" {
			cmd.Dir = dir
		}
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// nativeZSOracleRun runs the independent 7-Zip ZS oracle. It skips only
// oracle-specific tests when the oracle is not configured or unavailable;
// host/Core tests never depend on it.
func nativeZSOracleRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	mode, oracle, docker, image, err := nativeZSOracleSetup()
	if err != nil {
		t.Skipf("%v", err)
	}
	out, err := nativeZSOracleOutput(mode, oracle, docker, image, dir, args...)
	if err != nil {
		t.Fatalf("ZS oracle %v failed: %v\n%s", args, err, out)
	}
	return out
}

func nativeSHA256File(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func nativeCopyFile(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func nativeRun7zz(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	oracle := nativeTryOracle7zz(t)
	if oracle == "" {
		return "", errors.New("7zz oracle unavailable")
	}
	cmd := exec.Command(oracle, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func nativeCreateAndRun(t *testing.T, e *Engine, req archive.Request) (archive.OperationPlan, archive.RunResult, string) {
	t.Helper()
	ctx := shortCtx(t)
	plan, err := e.Plan(ctx, req)
	if err != nil {
		t.Fatalf("Plan(%s): %v", req.Format, err)
	}
	res, err := e.Run(ctx, plan, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run(%s): %v", req.Format, err)
	}
	return plan, res, filepath.Join(plan.Target.Root, plan.Target.Name)
}

func TestNativeWriteRawFormatsRealCore(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	e := nativeOpenEngine(t, nativeWriteGates())
	ctx := shortCtx(t)
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(srcDir, "payload.bin")
	payload := deterministicBytes("native-raw-write", 96<<10)
	if err := os.WriteFile(input, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	inputSHA := nativeSHA256File(t, input)
	max := plannerLevel(t, archive.LevelMaximum)
	ultra := plannerLevel(t, archive.LevelUltra)
	cases := []struct {
		name   string
		format archive.Format
		level  archive.LevelSelection
		ext    string
		entry  string
	}{
		{"gzip-maximum", archive.FormatGZip, max, ".gz", "payload.bin"},
		{"gzip-ultra", archive.FormatGZip, ultra, ".gz", "payload.bin"},
		{"bzip2-maximum", archive.FormatBZip2, max, ".bz2", "payload"},
		{"bzip2-ultra", archive.FormatBZip2, ultra, ".bz2", "payload"},
		{"xz-maximum", archive.FormatXZ, max, ".xz", "payload"},
		{"xz-ultra", archive.FormatXZ, ultra, ".xz", "payload"},
		{"zstd-maximum", archive.FormatZstd, max, ".zst", "payload"},
		{"zstd-ultra", archive.FormatZstd, ultra, ".zst", "payload"},
		{"brotli-native-11", archive.FormatBrotli, plannerLevel(t, 11), ".br", "payload"},
		{"lz4-native-12", archive.FormatLZ4, plannerLevel(t, 12), ".lz4", "payload"},
		{"lz5-native-15", archive.FormatLZ5, plannerLevel(t, 15), ".lz5", "payload"},
		{"lizard-native-49", archive.FormatLizard, plannerLevel(t, 49), ".liz", "payload"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := t.TempDir()
			plan, err := e.Plan(ctx, archive.Request{
				Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: target,
				Format: tc.format, Level: tc.level,
			})
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			wantName := "payload" + tc.ext
			if plan.Target.Name != wantName {
				t.Fatalf("default output name = %q, want %q", plan.Target.Name, wantName)
			}
			rawWarn := 0
			for _, w := range plan.Warnings {
				if w.Code == warnRawEntryNameDerived {
					rawWarn++
					if !strings.Contains(w.Message, fmt.Sprintf("%q", tc.entry)) {
						t.Fatalf("raw name warning %q does not name derived entry %q", w.Message, tc.entry)
					}
				}
			}
			wantWarn := tc.format != archive.FormatGZip
			if wantWarn != (rawWarn == 1) {
				t.Fatalf("raw name warnings = %d, want one=%v: %+v", rawWarn, wantWarn, plan.Warnings)
			}
			res, err := e.Run(ctx, plan, archive.RunOptions{})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			final := filepath.Join(target, wantName)
			if res.Status != archive.RunCompleted || res.Files != 1 || res.Directories != 0 || res.Bytes <= 0 || len(res.Artifacts) != 1 || res.Artifacts[0] != final {
				t.Fatalf("create result = %+v, want artifact %s", res, final)
			}
			listing, err := e.Inspect(ctx, archive.ArchiveRef{Path: final}, archive.InspectOptions{})
			if err != nil {
				t.Fatalf("Inspect: %v", err)
			}
			if listing.Format != tc.format || len(listing.Entries) != 1 || listing.Entries[0].Path != tc.entry || listing.Entries[0].Directory {
				t.Fatalf("created listing = %+v, want one file %q", listing, tc.entry)
			}
			ref := publishRef(t, final)
			tplan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationTest, Archive: &ref})
			if err != nil {
				t.Fatalf("Plan Test: %v", err)
			}
			tres, err := e.Run(ctx, tplan, archive.RunOptions{})
			if err != nil || tres.Status != archive.RunCompleted || tres.Files != 1 {
				t.Fatalf("Test Run = %+v, %v", tres, err)
			}
			if got := nativeSHA256File(t, final); got == "" || inputSHA == "" {
				t.Fatalf("missing digest for created archive")
			}
			publishAssertNoStaging(t, target)
		})
	}

	t.Run("gzip Auto sends the 80 percent memuse default and omits x", func(t *testing.T) {
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: target, Format: archive.FormatGZip})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		props, omitted := resolvedProperties(t, plan)
		if props["memuse"] != "80%" {
			t.Fatalf("gzip Auto props = %v, want memuse=80%%", props)
		}
		if _, ok := props["x"]; ok {
			t.Fatalf("gzip Auto sent x: %v", props)
		}
		if _, ok := omitted["x"]; !ok {
			t.Fatalf("gzip Auto did not omit x: %v", omitted)
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err != nil || res.Status != archive.RunCompleted || res.Files != 1 {
			t.Fatalf("gzip Auto Run = %+v, %v", res, err)
		}
	})

	t.Run("unsupported name-suppression parameter is rejected, not faked", func(t *testing.T) {
		for _, key := range []string{"name", "nm"} {
			target := t.TempDir()
			_, err := e.Plan(ctx, archive.Request{
				Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: target,
				Format: archive.FormatGZip, Level: plannerLevel(t, 5),
				CustomParameters: []archive.Property{{Key: key, Value: "off"}},
			})
			if err == nil {
				t.Fatalf("Plan accepted gzip name parameter %q", key)
			}
			if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
				t.Fatalf("gzip %q code = %s, want Unsupported (%v)", key, code, err)
			}
			if entries, _ := os.ReadDir(target); len(entries) != 0 {
				t.Fatalf("rejected gzip name parameter wrote entries: %v", entries)
			}
		}
	})
}

func TestNativeWriteSingleStreamPreflightAndNames(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	e := nativeOpenEngine(t, nativeWriteGates())
	ctx := shortCtx(t)
	root := t.TempDir()
	input := filepath.Join(root, "payload.bin")
	if err := os.WriteFile(input, deterministicBytes("native-preflight", 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(root, "second.bin")
	if err := os.WriteFile(second, deterministicBytes("native-preflight-2", 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	dirInput := filepath.Join(root, "adir")
	if err := os.MkdirAll(dirInput, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirInput, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	symlinkInput := filepath.Join(root, "link.bin")
	if err := os.Symlink(input, symlinkInput); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	raw := []archive.Format{
		archive.FormatGZip, archive.FormatBZip2, archive.FormatXZ, archive.FormatZstd,
		archive.FormatBrotli, archive.FormatLZ4, archive.FormatLZ5, archive.FormatLizard,
	}
	for _, f := range raw {
		t.Run(string(f)+"-input-shape", func(t *testing.T) {
			target := t.TempDir()
			level := plannerLevel(t, 5)
			if f == archive.FormatLizard {
				level = plannerLevel(t, 49)
			}
			checks := []struct {
				name   string
				inputs []string
				enc    archive.Encryption
			}{
				{"directory", []string{dirInput}, archive.Encryption{}},
				{"multiple inputs", []string{input, second}, archive.Encryption{}},
				{"symlink", []string{symlinkInput}, archive.Encryption{}},
				{"encryption", []string{input}, archive.Encryption{Mode: archive.EncryptionAES256}},
			}
			for _, c := range checks {
				_, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: c.inputs, TargetDir: target, Format: f, Level: level, Encryption: c.enc})
				if err == nil {
					t.Fatalf("%s: Plan accepted %s", f, c.name)
				}
				code, _ := ErrorCodeOf(err)
				if code != CodeUnsupported {
					t.Fatalf("%s %s code = %s, want Unsupported (%v)", f, c.name, code, err)
				}
				if c.name == "encryption" {
					if !strings.Contains(strings.ToLower(err.Error()), "encryption") {
						t.Fatalf("%s encryption rejection does not explain encryption: %v", f, err)
					}
				} else if !strings.Contains(err.Error(), "single-stream") {
					t.Fatalf("%s %s rejection does not explain single-stream input rule: %v", f, c.name, err)
				}
			}
			if entries, _ := os.ReadDir(target); len(entries) != 0 {
				t.Fatalf("%s rejected plans wrote entries: %v", f, entries)
			}
			publishAssertNoStaging(t, target)
		})
	}

	t.Run("Run revalidates the single-stream input rule", func(t *testing.T) {
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: target, Format: archive.FormatGZip, Level: plannerLevel(t, 5)})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		plan.Source.Inputs = []string{dirInput}
		plan.PlanID = planDigest(plan)
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("Run accepted a mutated directory input")
		} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported && code != CodePlanStale {
			t.Fatalf("Run mutated input code = %s, want Unsupported or PlanStale (%v)", code, err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("rejected Run wrote entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("brotli requires a live extension and never silently renames", func(t *testing.T) {
		target := t.TempDir()
		for _, name := range []string{"plain", "wrong.zzz"} {
			_, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: target, OutputName: name, Format: archive.FormatBrotli, Level: plannerLevel(t, 7)})
			if err == nil {
				t.Fatalf("Plan brotli accepted output name %q", name)
			}
			if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
				t.Fatalf("brotli %q code = %s, want Unsupported (%v)", name, code, err)
			}
			if !strings.Contains(strings.ToLower(err.Error()), "extension") {
				t.Fatalf("brotli %q rejection does not explain the extension requirement: %v", name, err)
			}
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("rejected brotli names wrote entries: %v", entries)
		}
		plan, res, final := nativeCreateAndRun(t, e, archive.Request{Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: t.TempDir(), OutputName: "custom.br", Format: archive.FormatBrotli, Level: plannerLevel(t, 11)})
		if final != filepath.Join(plan.Target.Root, "custom.br") || res.Status != archive.RunCompleted || res.Files != 1 {
			t.Fatalf("brotli custom.br result = %+v final=%s", res, final)
		}
		listing, err := e.Inspect(ctx, archive.ArchiveRef{Path: final}, archive.InspectOptions{})
		if err != nil || listing.Format != archive.FormatBrotli || len(listing.Entries) != 1 || listing.Entries[0].Path != "custom" {
			t.Fatalf("brotli custom.br listing = %+v err=%v", listing, err)
		}
		// The live runtime also recognises .brotli; Plan accepts it.
		if _, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: t.TempDir(), OutputName: "custom.brotli", Format: archive.FormatBrotli, Level: plannerLevel(t, 11)}); err != nil {
			t.Fatalf("Plan brotli custom.brotli: %v", err)
		}
		// Without live brotli extension metadata no guessed extension is used.
		bare := &Engine{catalog: archive.DefaultCatalog(), manifest: EngineManifest{Capabilities: RawCapabilities{Formats: []RawFormat{{Name: "brotli", CanExtract: true, CanUpdate: true}}}}}
		if err := bare.validateBrotliOutputName(archive.FormatBrotli, "custom.br", "plan"); err == nil {
			t.Fatalf("brotli extension check guessed an extension without live metadata")
		} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
			t.Fatalf("brotli missing live extension code = %s, want Unsupported (%v)", code, err)
		}
	})

	t.Run("magic raw formats allow custom names and derive the real entry name", func(t *testing.T) {
		planZstd, resZ, finalZ := nativeCreateAndRun(t, e, archive.Request{Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: t.TempDir(), OutputName: "plain", Format: archive.FormatZstd, Level: plannerLevel(t, 7)})
		if resZ.Status != archive.RunCompleted || resZ.Files != 1 {
			t.Fatalf("zstd plain result = %+v", resZ)
		}
		rawWarn := false
		for _, w := range planZstd.Warnings {
			if w.Code == warnRawEntryNameDerived && strings.Contains(w.Message, "plain~") {
				rawWarn = true
			}
		}
		if !rawWarn {
			t.Fatalf("zstd plain plan warnings lack derived name plain~: %+v", planZstd.Warnings)
		}
		listingZ, err := e.Inspect(ctx, archive.ArchiveRef{Path: finalZ}, archive.InspectOptions{})
		if err != nil || len(listingZ.Entries) != 1 || listingZ.Entries[0].Path != "plain~" {
			t.Fatalf("zstd plain listing = %+v err=%v, want entry plain~", listingZ, err)
		}
		_, resX, finalX := nativeCreateAndRun(t, e, archive.Request{Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: t.TempDir(), OutputName: "archive.zzz", Format: archive.FormatXZ, Level: plannerLevel(t, 7)})
		if resX.Status != archive.RunCompleted {
			t.Fatalf("xz archive.zzz result = %+v", resX)
		}
		listingX, err := e.Inspect(ctx, archive.ArchiveRef{Path: finalX}, archive.InspectOptions{})
		if err != nil || len(listingX.Entries) != 1 || listingX.Entries[0].Path != "archive" {
			t.Fatalf("xz archive.zzz listing = %+v err=%v, want entry archive", listingX, err)
		}
	})

	t.Run("wim stays a real container", func(t *testing.T) {
		src := filepath.Join(t.TempDir(), "wim-in")
		if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("wim-a\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, "sub", "b.txt"), []byte("wim-b\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{src}, TargetDir: target, Format: archive.FormatWim})
		if err != nil {
			t.Fatalf("Plan WIM: %v", err)
		}
		for _, w := range plan.Warnings {
			if w.Code == warnRawEntryNameDerived {
				t.Fatalf("WIM wrongly reported a raw-name warning: %+v", plan.Warnings)
			}
		}
		res, err := e.Run(ctx, plan, archive.RunOptions{})
		if err != nil {
			t.Fatalf("Run WIM: %v", err)
		}
		if res.Status != archive.RunCompleted || res.Files != 2 || res.Directories != 2 {
			t.Fatalf("WIM create result = %+v, want 2 files/2 dirs", res)
		}
		final := filepath.Join(target, plan.Target.Name)
		listing, err := e.Inspect(ctx, archive.ArchiveRef{Path: final}, archive.InspectOptions{})
		if err != nil || listing.Format != archive.FormatWim || len(listing.Entries) != 4 {
			t.Fatalf("WIM listing = %+v err=%v", listing, err)
		}
		if oracle := nativeTryOracle7zz(t); oracle != "" {
			if out, err := nativeRun7zz(t, "", "t", final); err != nil {
				t.Fatalf("7zz t WIM: %v\n%s", err, out)
			}
			outDir := t.TempDir()
			if out, err := nativeRun7zz(t, "", "x", "-y", "-o"+outDir, final); err != nil {
				t.Fatalf("7zz x WIM: %v\n%s", err, out)
			}
			writeAssertTrees(t, "wim oracle tree", writeSnapshot(t, src), writeSnapshot(t, filepath.Join(outDir, "wim-in")))
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("rar stays read-only for create", func(t *testing.T) {
		for _, f := range []archive.Format{archive.FormatRar, archive.FormatRar5} {
			target := t.TempDir()
			if _, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: target, Format: f}); err == nil {
				t.Fatalf("Plan create %s succeeded", f)
			} else if code, _ := ErrorCodeOf(err); code != CodeUnsupported {
				t.Fatalf("create %s code = %s, want Unsupported (%v)", f, code, err)
			}
			if entries, _ := os.ReadDir(target); len(entries) != 0 {
				t.Fatalf("rejected create %s wrote entries: %v", f, entries)
			}
		}
	})
}

func TestNativeWriteRawSourceTargetAndCancel(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	e := nativeOpenEngine(t, nativeWriteGates())
	ctx := shortCtx(t)

	t.Run("source changed after plan is stale", func(t *testing.T) {
		src := filepath.Join(t.TempDir(), "payload.bin")
		if err := os.WriteFile(src, deterministicBytes("raw-source-change", 8192), 0o644); err != nil {
			t.Fatal(err)
		}
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{src}, TargetDir: target, Format: archive.FormatGZip, Level: plannerLevel(t, 5)})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		f, err := os.OpenFile(src, os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte("changed")); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Run(ctx, plan, archive.RunOptions{}); err == nil {
			t.Fatalf("Run accepted a changed gzip source")
		} else {
			code, _ := ErrorCodeOf(err)
			if code != CodePlanStale && code != CodeSourceChanged {
				t.Fatalf("changed source code = %s, want PlanStale/SourceChanged (%v)", code, err)
			}
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("stale gzip create wrote entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("ask refuses and replace publishes a new raw archive", func(t *testing.T) {
		src := filepath.Join(t.TempDir(), "payload.bin")
		if err := os.WriteFile(src, deterministicBytes("raw-target-rules", 8192), 0o644); err != nil {
			t.Fatal(err)
		}
		target := t.TempDir()
		final := filepath.Join(target, "payload.gz")
		if err := os.WriteFile(final, []byte("old-target"), 0o644); err != nil {
			t.Fatal(err)
		}
		askPlan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{src}, TargetDir: target, Format: archive.FormatGZip, Level: plannerLevel(t, 5)})
		if err != nil {
			t.Fatalf("Plan ask: %v", err)
		}
		if !plannerHasWarning(askPlan.Warnings, warnTargetExists) {
			t.Fatalf("ask plan warnings = %+v, want targetExists", askPlan.Warnings)
		}
		if _, err := e.Run(ctx, askPlan, archive.RunOptions{}); err == nil {
			t.Fatalf("ask overwrote the existing target")
		} else if code, _ := ErrorCodeOf(err); code != CodeConflict {
			t.Fatalf("ask code = %s, want Conflict (%v)", code, err)
		}
		if b, err := os.ReadFile(final); err != nil || string(b) != "old-target" {
			t.Fatalf("ask changed target: %q err=%v", b, err)
		}
		replacePlan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{src}, TargetDir: target, Format: archive.FormatGZip, Level: plannerLevel(t, 5), Overwrite: archive.OverwriteReplace})
		if err != nil {
			t.Fatalf("Plan replace: %v", err)
		}
		if !plannerHasWarning(replacePlan.Warnings, warnTargetExists) {
			t.Fatalf("replace plan warnings = %+v, want targetExists", replacePlan.Warnings)
		}
		res, err := e.Run(ctx, replacePlan, archive.RunOptions{})
		if err != nil || res.Status != archive.RunCompleted || res.Files != 1 {
			t.Fatalf("replace Run = %+v, %v", res, err)
		}
		if got := nativeSHA256File(t, final); got == "" {
			t.Fatal("replacement gzip target is missing")
		}
		if b, _ := os.ReadFile(final); string(b) == "old-target" {
			t.Fatal("replace left the old target content")
		}
		publishAssertNoStaging(t, target)
	})

	t.Run("cancel cleans a raw single-stream create", func(t *testing.T) {
		src := filepath.Join(t.TempDir(), "big.bin")
		if err := os.WriteFile(src, deterministicBytes("raw-cancel", 32<<20), 0o644); err != nil {
			t.Fatal(err)
		}
		target := t.TempDir()
		plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationCreate, Inputs: []string{src}, TargetDir: target, Format: archive.FormatGZip, Level: plannerLevel(t, 5)})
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
			t.Fatalf("cancelled gzip create returned error: %v", err)
		}
		if res.Status != archive.RunCancelled {
			t.Fatalf("cancelled gzip status = %s, want cancelled (%+v)", res.Status, res)
		}
		if progress.Load() == 0 {
			t.Fatal("no progress observed before cancel")
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("cancelled gzip create published entries: %v", entries)
		}
		publishAssertNoStaging(t, target)
	})
}

func TestNativeWriteHostSevenZipOracle(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	if nativeTryOracle7zz(t) == "" {
		t.Skip("7zz oracle is unavailable")
	}
	e := nativeOpenEngine(t, nativeWriteGates())
	ctx := shortCtx(t)
	srcDir := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(srcDir, "payload.bin")
	payload := deterministicBytes("native-7zz-oracle", 64<<10)
	if err := os.WriteFile(input, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	inputSHA := nativeSHA256File(t, input)
	cases := []struct {
		format           archive.Format
		ext, flag, entry string
	}{
		{archive.FormatGZip, ".gz", "-tgzip", "payload.bin"},
		{archive.FormatBZip2, ".bz2", "-tbzip2", "payload"},
		{archive.FormatXZ, ".xz", "-txz", "payload"},
	}
	for _, tc := range cases {
		t.Run(string(tc.format), func(t *testing.T) {
			_, res, final := nativeCreateAndRun(t, e, archive.Request{Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: t.TempDir(), Format: tc.format, Level: plannerLevel(t, 7)})
			if res.Status != archive.RunCompleted || res.Files != 1 {
				t.Fatalf("create result = %+v", res)
			}
			// Worker create -> independent 7zz test/extract.
			if out, err := nativeRun7zz(t, "", "t", final); err != nil {
				t.Fatalf("7zz t: %v\n%s", err, out)
			}
			outDir := t.TempDir()
			if out, err := nativeRun7zz(t, "", "x", "-y", "-o"+outDir, final); err != nil {
				t.Fatalf("7zz x: %v\n%s", err, out)
			}
			writeAssertTrees(t, "7zz extracted tree", map[string]writeTreeEntry{tc.entry: {Kind: "file", SHA256: inputSHA}}, writeSnapshot(t, outDir))
			// Independent 7zz create -> worker Plan/Run extract.
			oracleDir := t.TempDir()
			nativeCopyFile(t, input, filepath.Join(oracleDir, "payload.bin"))
			archiveName := "oracle" + tc.ext
			if out, err := nativeRun7zz(t, oracleDir, "a", "-bso0", tc.flag, "-mx=7", archiveName, "payload.bin"); err != nil {
				t.Fatalf("7zz create: %v\n%s", err, out)
			}
			oracleArchive := filepath.Join(oracleDir, archiveName)
			target := t.TempDir()
			plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &archive.ArchiveRef{Path: oracleArchive}, TargetDir: target, Layout: archive.ExtractSmart})
			if err != nil {
				t.Fatalf("Plan extract oracle archive: %v", err)
			}
			extractRes, err := e.Run(ctx, plan, archive.RunOptions{})
			if err != nil || extractRes.Status != archive.RunCompleted {
				t.Fatalf("Run extract oracle archive = %+v, %v", extractRes, err)
			}
			oracleEntry := "oracle"
			if tc.format == archive.FormatGZip {
				oracleEntry = "payload.bin"
			}
			writeAssertTrees(t, "host extracted oracle tree", map[string]writeTreeEntry{oracleEntry: {Kind: "file", SHA256: inputSHA}}, writeSnapshot(t, target))
		})
	}
}

func TestNativeWriteZSExternalOracle(t *testing.T) {
	if !stagedWriteSupported() {
		t.Skip("staged creation is only implemented on macOS")
	}
	e := nativeOpenEngine(t, nativeWriteGates())
	ctx := shortCtx(t)
	srcDir := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(srcDir, "payload.bin")
	payload := deterministicBytes("native-zs-oracle", 64<<10)
	if err := os.WriteFile(input, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	inputSHA := nativeSHA256File(t, input)
	cases := []struct {
		name      string
		format    archive.Format
		level     archive.LevelSelection
		ext, flag string
	}{
		{"zstd", archive.FormatZstd, plannerLevel(t, 7), ".zst", "-tzstd"},
		{"brotli", archive.FormatBrotli, plannerLevel(t, 11), ".br", "-tbrotli"},
		{"lz4", archive.FormatLZ4, plannerLevel(t, 12), ".lz4", "-tlz4"},
		{"lz5", archive.FormatLZ5, plannerLevel(t, 15), ".lz5", "-tlz5"},
		{"lizard", archive.FormatLizard, plannerLevel(t, 49), ".liz", "-tlizard"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, res, final := nativeCreateAndRun(t, e, archive.Request{Operation: archive.OperationCreate, Inputs: []string{input}, TargetDir: t.TempDir(), Format: tc.format, Level: tc.level})
			if res.Status != archive.RunCompleted || res.Files != 1 {
				t.Fatalf("create result = %+v", res)
			}
			// Worker create -> ZS oracle test/extract; compare bytes.
			outDir := nativeOracleScratch(t, "zs-out")
			archiveName := "payload" + tc.ext
			nativeCopyFile(t, final, filepath.Join(outDir, archiveName))
			nativeZSOracleRun(t, outDir, "t", archiveName)
			nativeZSOracleRun(t, outDir, "x", "-y", "-oout", archiveName)
			writeAssertTrees(t, "ZS oracle extracted tree", map[string]writeTreeEntry{"payload": {Kind: "file", SHA256: inputSHA}}, writeSnapshot(t, filepath.Join(outDir, "out")))
			// ZS oracle create -> worker Plan/Run extract; compare bytes.
			inDir := nativeOracleScratch(t, "zs-in")
			nativeCopyFile(t, input, filepath.Join(inDir, "payload.bin"))
			oracleName := "oracle" + tc.ext
			nativeZSOracleRun(t, inDir, "a", tc.flag, "-y", oracleName, "payload.bin")
			oracleArchive := filepath.Join(inDir, oracleName)
			target := t.TempDir()
			plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &archive.ArchiveRef{Path: oracleArchive}, TargetDir: target, Layout: archive.ExtractSmart})
			if err != nil {
				t.Fatalf("Plan extract oracle archive: %v", err)
			}
			xres, err := e.Run(ctx, plan, archive.RunOptions{})
			if err != nil || xres.Status != archive.RunCompleted {
				t.Fatalf("Run extract oracle archive = %+v, %v", xres, err)
			}
			writeAssertTrees(t, "host extracted ZS oracle tree", map[string]writeTreeEntry{"oracle": {Kind: "file", SHA256: inputSHA}}, writeSnapshot(t, target))
		})
	}
}
