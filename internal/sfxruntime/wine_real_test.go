//go:build windows

package sfxruntime

// Real-engine Wine extraction test for the SFX host.
//
// It is env-gated and only runs when all four variables are set to private
// Windows paths:
//   MYGOZIP_SFX_REAL_TEMPLATE  full-manifest host template PE built by native/sfx/build-sfx-host.sh
//   MYGOZIP_SFX_REAL_MODULE    module dir matching the template (worker/Core/licenses/engine-build.json)
//   MYGOZIP_SFX_REAL_FIXTURES  fixture dir from native/sfx/make-sfx-fixtures.sh
//   MYGOZIP_SFX_REAL_WORK      private writable work dir
//
// Wine x64 simulation only: ARM64 is never executed and no real Windows
// machine is used. The protected-DACL gate is INCONCLUSIVE under Wine (see
// windows_test.go); this test installs the documented test-only seam so the
// rest of the state machine can run against the real engine.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"mygozip/internal/archive"
	"mygozip/internal/enginehost"
	"mygozip/internal/sfxformat"
)

const realSFXPassword = "Sfx-Real-Pass-42!"

type realSFXEnv struct {
	template string
	module   string
	fixtures string
	work     string
}

func realSFXEnvOrSkip(t *testing.T) realSFXEnv {
	t.Helper()
	e := realSFXEnv{
		template: os.Getenv("MYGOZIP_SFX_REAL_TEMPLATE"),
		module:   os.Getenv("MYGOZIP_SFX_REAL_MODULE"),
		fixtures: os.Getenv("MYGOZIP_SFX_REAL_FIXTURES"),
		work:     os.Getenv("MYGOZIP_SFX_REAL_WORK"),
	}
	if e.template == "" || e.module == "" || e.fixtures == "" || e.work == "" {
		t.Skip("set MYGOZIP_SFX_REAL_TEMPLATE, MYGOZIP_SFX_REAL_MODULE, MYGOZIP_SFX_REAL_FIXTURES and MYGOZIP_SFX_REAL_WORK to run the real-engine SFX extraction test")
	}
	for name, p := range map[string]string{"template": e.template, "module": e.module, "fixtures": e.fixtures, "work": e.work} {
		if !filepath.IsAbs(p) {
			t.Fatalf("MYGOZIP_SFX_REAL_%s must be an absolute Windows path: %q", strings.ToUpper(name), p)
		}
	}
	if st, err := os.Stat(e.template); err != nil || st.IsDir() {
		t.Fatalf("real template unavailable: %s: %v", e.template, err)
	}
	if st, err := os.Stat(e.module); err != nil || !st.IsDir() {
		t.Fatalf("real module dir unavailable: %s: %v", e.module, err)
	}
	if st, err := os.Stat(e.fixtures); err != nil || !st.IsDir() {
		t.Fatalf("real fixture dir unavailable: %s: %v", e.fixtures, err)
	}
	if err := os.MkdirAll(e.work, 0o700); err != nil {
		t.Fatalf("work dir: %v", err)
	}
	return e
}

func realSFXArch() sfxformat.Arch {
	if runtime.GOARCH == "arm64" {
		return sfxformat.ArchARM64
	}
	return sfxformat.ArchAMD64
}

func realSFXFile(t *testing.T, path string) (uint64, string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		t.Fatal(err)
	}
	return uint64(n), hex.EncodeToString(h.Sum(nil))
}

// realSFXResources mirrors native/sfx/assemble-sfx: worker, core, support
// DLLs and licenses (engine-build.json is not a manifest resource).
func realSFXResources(t *testing.T, module string) []sfxformat.Resource {
	t.Helper()
	add := func(role sfxformat.ResourceRole, name string) sfxformat.Resource {
		size, sum := realSFXFile(t, filepath.Join(module, filepath.FromSlash(name)))
		return sfxformat.Resource{Role: role, Name: name, Size: size, SHA256: sum}
	}
	out := []sfxformat.Resource{
		add(sfxformat.RoleWorker, "engine-worker.exe"),
		add(sfxformat.RoleCore, "NanaZip.Core.dll"),
	}
	entries, err := os.ReadDir(module)
	if err != nil {
		t.Fatal(err)
	}
	var supports []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.EqualFold(name, "NanaZip.Core.dll") || !strings.HasSuffix(strings.ToLower(name), ".dll") {
			continue
		}
		supports = append(supports, name)
	}
	sort.Strings(supports)
	for _, name := range supports {
		out = append(out, add(sfxformat.RoleSupport, name))
	}
	var licenses []string
	err = filepath.WalkDir(filepath.Join(module, "licenses"), func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(module, p)
		if rerr != nil {
			return rerr
		}
		licenses = append(licenses, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatalf("licenses: %v", err)
	}
	sort.Strings(licenses)
	for _, name := range licenses {
		out = append(out, add(sfxformat.RoleLicense, name))
	}
	return out
}

// assembleRealSFX builds one unsigned SFX from the real template, module and
// payload, then re-opens it with the A1 parser.
func assembleRealSFX(t *testing.T, env realSFXEnv, payloadPath, sfxPath string) {
	t.Helper()
	resources := realSFXResources(t, env.module)
	eb, err := os.ReadFile(filepath.Join(env.module, EngineBuildFileName))
	if err != nil {
		t.Fatal(err)
	}
	engineBuildID := RuntimeBuildID(resources, eb)
	tmpl, err := os.Open(env.template)
	if err != nil {
		t.Fatal(err)
	}
	defer tmpl.Close()
	st, err := tmpl.Stat()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := os.Open(payloadPath)
	if err != nil {
		t.Fatal(err)
	}
	defer payload.Close()
	_ = os.Remove(sfxPath)
	out, err := os.OpenFile(sfxPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, werr := sfxformat.WriteContainer(out, tmpl, st.Size(), payload, sfxformat.Metadata{
		TargetArch: realSFXArch(), TemplateBuildID: TemplateBuildID,
		AppVersion: "0.1.0-dev", EngineBuildID: engineBuildID, Resources: resources,
	})
	cerr := out.Close()
	if werr != nil || cerr != nil {
		t.Fatalf("WriteContainer: %v / close: %v", werr, cerr)
	}
	check, err := os.Open(sfxPath)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	cst, err := check.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if _, oerr := sfxformat.OpenContainer(check, cst.Size()); oerr != nil {
		t.Fatalf("assembled SFX does not re-open: %v", oerr)
	}
}

// countingEngine wraps the real SFX engine to record Inspect methods and
// Plan/Run calls without changing behavior.
type countingEngine struct {
	inner   Engine
	plans   int
	runs    int
	closed  bool
	methods []string
}

func (c *countingEngine) Capabilities(ctx context.Context) (archive.Capabilities, error) {
	return c.inner.Capabilities(ctx)
}

func (c *countingEngine) Inspect(ctx context.Context, src archive.ArchiveRef, opts archive.InspectOptions) (archive.ArchiveListing, error) {
	l, err := c.inner.Inspect(ctx, src, opts)
	if err == nil {
		for _, e := range l.Entries {
			if e.Method != "" {
				c.methods = append(c.methods, string(e.Method))
			}
		}
	}
	return l, err
}

func (c *countingEngine) Plan(ctx context.Context, req archive.Request) (archive.OperationPlan, error) {
	c.plans++
	return c.inner.Plan(ctx, req)
}

func (c *countingEngine) Run(ctx context.Context, plan archive.OperationPlan, opts archive.RunOptions) (archive.RunResult, error) {
	c.runs++
	return c.inner.Run(ctx, plan, opts)
}

func (c *countingEngine) Close() error {
	c.closed = true
	return c.inner.Close()
}

type realRunFacts struct {
	target     string
	tempRoot   string
	sourcePath string
	sourceHash string
	engine     *countingEngine
	workerPath string
	moduleDir  string
}

// realRun assembles a fresh SFX for payloadName, runs the real state machine
// with the real engine and returns the result plus the facts needed to check
// cleanup and source preservation. configure runs after the target directory
// exists and before Run (e.g. to pre-create a conflicting file or set targets).
func realRun(t *testing.T, env realSFXEnv, payloadName string, ui *fakeUI, configure func(target string)) (Result, error, realRunFacts) {
	t.Helper()
	if ui == nil {
		ui = &fakeUI{}
	}
	base := filepath.Join(env.work, t.Name())
	_ = os.RemoveAll(base)
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	stem := strings.TrimSuffix(payloadName, ".7z")
	sourcePath := filepath.Join(base, stem+".exe")
	assembleRealSFX(t, env, filepath.Join(env.fixtures, payloadName), sourcePath)
	_, before := realSFXFile(t, sourcePath)
	target := filepath.Join(base, "out")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if configure != nil {
		configure(target)
	}
	if len(ui.targets) == 0 {
		ui.targets = []string{target}
	}
	tempRoot := filepath.Join(base, "tmp")
	if err := os.MkdirAll(tempRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	facts := realRunFacts{target: target, tempRoot: tempRoot, sourcePath: sourcePath, sourceHash: before}
	ctx, cancel := context.WithTimeout(context.Background(), 4*60*1000000000)
	defer cancel()
	res, err := Run(ctx, Options{
		SelfPath: sourcePath,
		Embedded: os.DirFS(env.module),
		UI:       ui,
		TempRoot: tempRoot,
		Language: "en",
		OpenEngine: func(ctx context.Context, workerPath, moduleDir string) (Engine, error) {
			facts.workerPath = workerPath
			facts.moduleDir = moduleDir
			e, oerr := enginehost.OpenSfxEngine(ctx, enginehost.SfxEngineOptions{WorkerPath: workerPath, ModuleDir: moduleDir})
			if oerr != nil {
				return nil, oerr
			}
			facts.engine = &countingEngine{inner: e}
			return facts.engine, nil
		},
	})
	_, after := realSFXFile(t, sourcePath)
	if after != before {
		t.Fatalf("source SFX changed: %s -> %s", before, after)
	}
	if entries, rerr := os.ReadDir(tempRoot); rerr != nil {
		t.Fatalf("read temp root: %v", rerr)
	} else if len(entries) != 0 {
		t.Fatalf("temp root not empty after run: %v", entries)
	}
	return res, err, facts
}

func realTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		out[filepath.ToSlash(rel)] = string(data)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}

func realWantTree(t *testing.T, got map[string]string, want map[string]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("tree = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("tree[%q] = %q, want %q (full tree %v)", k, got[k], v, got)
		}
	}
}

func realAssertEngineClosed(t *testing.T, facts realRunFacts) {
	t.Helper()
	if facts.engine == nil {
		t.Fatal("real engine was never opened")
	}
	if !facts.engine.closed {
		t.Fatal("real engine was not closed")
	}
	if filepath.Base(facts.moduleDir) != RuntimeDirName {
		t.Fatalf("module dir = %q, want a %q child", facts.moduleDir, RuntimeDirName)
	}
	if filepath.Dir(facts.workerPath) != facts.moduleDir {
		t.Fatalf("worker path %q is not inside module dir %q", facts.workerPath, facts.moduleDir)
	}
}

func TestRealWineSFXSingleAndCleanup(t *testing.T) {
	env := realSFXEnvOrSkip(t)
	installTestPrivateSecurity(t)
	t.Log("DACL_GATE=INCONCLUSIVE: Wine does not persist SE_DACL_PROTECTED; production fails closed (covered by TestWindowsPrivateDACLVerifier and TestWindowsPrivateDirStrictGate)")
	ui := &fakeUI{}
	res, err, facts := realRun(t, env, "single.7z", ui, nil)
	if err != nil || res.Status != StatusCompleted {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if _, ok := ui.lastResult(); !ok {
		t.Fatal("no result shown")
	}
	if _, ok := ui.lastError(); ok {
		t.Fatal("error shown on success")
	}
	realWantTree(t, realTree(t, facts.target), map[string]string{"hello.txt": "hello sfx\n"})
	realAssertEngineClosed(t, facts)
	if len(res.CleanupWarnings) != 0 {
		t.Fatalf("cleanup warnings: %v", res.CleanupWarnings)
	}
}

func TestRealWineSFXDirectoryAndUnicode(t *testing.T) {
	env := realSFXEnvOrSkip(t)
	installTestPrivateSecurity(t)
	res, err, facts := realRun(t, env, "dir.7z", nil, nil)
	if err != nil || res.Status != StatusCompleted {
		t.Fatalf("dir: res=%+v err=%v", res, err)
	}
	realWantTree(t, realTree(t, facts.target), map[string]string{"tree/a.txt": "tree a\n", "tree/sub/b.txt": "tree b\n"})
	realAssertEngineClosed(t, facts)

	res, err, facts = realRun(t, env, "unicode.7z", nil, nil)
	if err != nil || res.Status != StatusCompleted {
		t.Fatalf("unicode: res=%+v err=%v", res, err)
	}
	realWantTree(t, realTree(t, facts.target), map[string]string{"中文/说明.txt": "unicode content\n"})
}

func TestRealWineSFXMultiTopLevelUsesStemContainer(t *testing.T) {
	env := realSFXEnvOrSkip(t)
	installTestPrivateSecurity(t)
	res, err, facts := realRun(t, env, "multi.7z", nil, nil)
	if err != nil || res.Status != StatusCompleted {
		t.Fatalf("multi: res=%+v err=%v", res, err)
	}
	// Smart extraction: multiple top-level items go into a container named
	// after the SFX stem (multi.exe -> multi/).
	realWantTree(t, realTree(t, facts.target), map[string]string{"multi/top1.txt": "top one\n", "multi/top2.txt": "top two\n"})
}

func TestRealWineSFXEmptyArchive(t *testing.T) {
	env := realSFXEnvOrSkip(t)
	installTestPrivateSecurity(t)
	ui := &fakeUI{}
	res, err, facts := realRun(t, env, "empty.7z", ui, nil)
	if err != nil || res.Status != StatusCompleted {
		t.Fatalf("empty: res=%+v err=%v", res, err)
	}
	if got := realTree(t, facts.target); len(got) != 0 {
		t.Fatalf("empty archive wrote files: %v", got)
	}
	realAssertEngineClosed(t, facts)
}

func TestRealWineSFXMethodsCopyLZMALZMA2PPMd(t *testing.T) {
	env := realSFXEnvOrSkip(t)
	installTestPrivateSecurity(t)
	for _, tc := range []struct {
		fixture string
		method  string
	}{
		{"copy.7z", "Copy"},
		{"lzma.7z", "LZMA"},
		{"lzma2.7z", "LZMA2"},
		{"ppmd.7z", "PPMd"},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			res, err, facts := realRun(t, env, tc.fixture, nil, nil)
			if err != nil || res.Status != StatusCompleted {
				t.Fatalf("res=%+v err=%v", res, err)
			}
			realWantTree(t, realTree(t, facts.target), map[string]string{"data.txt": "method data 0123456789\n"})
			realAssertEngineClosed(t, facts)
			if facts.engine.plans < 1 || facts.engine.runs != 1 {
				t.Fatalf("plans=%d runs=%d, want >=1 and 1", facts.engine.plans, facts.engine.runs)
			}
			if len(facts.engine.methods) == 0 {
				t.Fatal("Inspect reported no method")
			}
			for _, m := range facts.engine.methods {
				if !strings.HasPrefix(m, tc.method) {
					t.Fatalf("Inspect method = %q, want prefix %q (all: %v)", m, tc.method, facts.engine.methods)
				}
			}
		})
	}
}

func TestRealWineSFXEncryptedWrongPasswordRetry(t *testing.T) {
	env := realSFXEnvOrSkip(t)
	installTestPrivateSecurity(t)
	ui := &fakeUI{passwords: []fakePasswordAnswer{
		{secret: NewSecret([]byte("definitely-wrong"))},
		{secret: NewSecret([]byte(realSFXPassword))},
	}}
	res, err, facts := realRun(t, env, "encrypted.7z", ui, nil)
	if err != nil || res.Status != StatusCompleted {
		t.Fatalf("encrypted: res=%+v err=%v", res, err)
	}
	if len(ui.passwordPrompts) < 2 {
		t.Fatalf("password prompts = %d, want at least 2 (retry)", len(ui.passwordPrompts))
	}
	if ui.passwordPrompts[0].Retry || !ui.passwordPrompts[1].Retry {
		t.Fatalf("password retry flags = %v, want [false true ...]", ui.passwordPrompts)
	}
	realWantTree(t, realTree(t, facts.target), map[string]string{"secret/inside.txt": "secret inside\n"})
	realAssertEngineClosed(t, facts)
	// No password anywhere under the private work tree.
	password := []byte(realSFXPassword)
	_ = filepath.WalkDir(filepath.Join(env.work, t.Name()), func(p string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return nil
		}
		data, rerr := os.ReadFile(p)
		if rerr == nil && strings.Contains(string(data), string(password)) {
			t.Fatalf("password leaked into %s", p)
		}
		return nil
	})
}

func TestRealWineSFXEncryptedCancel(t *testing.T) {
	env := realSFXEnvOrSkip(t)
	installTestPrivateSecurity(t)
	ui := &fakeUI{passwords: []fakePasswordAnswer{{err: ErrCancelled}}}
	res, err, facts := realRun(t, env, "encrypted.7z", ui, nil)
	if err != nil {
		t.Fatalf("cancel returned error: %v", err)
	}
	if res.Status != StatusCancelled {
		t.Fatalf("status = %q, want cancelled", res.Status)
	}
	if _, ok := ui.lastError(); ok {
		t.Fatal("cancellation showed an error dialog")
	}
	if got := realTree(t, facts.target); len(got) != 0 {
		t.Fatalf("cancelled extraction wrote files: %v", got)
	}
	realAssertEngineClosed(t, facts)
}

func TestRealWineSFXConflictReplace(t *testing.T) {
	env := realSFXEnvOrSkip(t)
	installTestPrivateSecurity(t)
	ui := &fakeUI{conflicts: []ConflictChoice{ConflictReplace}}
	res, err, facts := realRun(t, env, "single.7z", ui, func(target string) {
		if werr := os.WriteFile(filepath.Join(target, "hello.txt"), []byte("old content\n"), 0o600); werr != nil {
			t.Fatal(werr)
		}
	})
	if err != nil || res.Status != StatusCompleted {
		t.Fatalf("replace: res=%+v err=%v", res, err)
	}
	if len(ui.conflictInfos) == 0 {
		t.Fatal("no conflict prompt")
	}
	realWantTree(t, realTree(t, facts.target), map[string]string{"hello.txt": "hello sfx\n"})
}

func TestRealWineSFXConflictChooseAnother(t *testing.T) {
	env := realSFXEnvOrSkip(t)
	installTestPrivateSecurity(t)
	ui := &fakeUI{conflicts: []ConflictChoice{ConflictChooseAnotherFolder}}
	var second string
	res, err, facts := realRun(t, env, "single.7z", ui, func(target string) {
		if werr := os.WriteFile(filepath.Join(target, "hello.txt"), []byte("old content\n"), 0o600); werr != nil {
			t.Fatal(werr)
		}
		second = target + "-alt"
		if werr := os.MkdirAll(second, 0o700); werr != nil {
			t.Fatal(werr)
		}
		ui.targets = []string{target, second}
	})
	if err != nil || res.Status != StatusCompleted {
		t.Fatalf("choose another: res=%+v err=%v", res, err)
	}
	if len(ui.conflictInfos) == 0 || len(ui.targetRequests) < 2 {
		t.Fatalf("conflicts=%d targets=%d, want a conflict prompt and a second target prompt", len(ui.conflictInfos), len(ui.targetRequests))
	}
	if got, _ := os.ReadFile(filepath.Join(facts.target, "hello.txt")); string(got) != "old content\n" {
		t.Fatalf("first target was modified: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(second, "hello.txt")); string(got) != "hello sfx\n" {
		t.Fatalf("second target hello.txt = %q", got)
	}
}

func TestRealWineSFXConflictCancel(t *testing.T) {
	env := realSFXEnvOrSkip(t)
	installTestPrivateSecurity(t)
	ui := &fakeUI{conflicts: []ConflictChoice{ConflictCancel}}
	res, err, facts := realRun(t, env, "single.7z", ui, func(target string) {
		if werr := os.WriteFile(filepath.Join(target, "hello.txt"), []byte("old content\n"), 0o600); werr != nil {
			t.Fatal(werr)
		}
	})
	if err != nil {
		t.Fatalf("cancel conflict returned error: %v", err)
	}
	if res.Status != StatusCancelled {
		t.Fatalf("status = %q, want cancelled", res.Status)
	}
	if got, _ := os.ReadFile(filepath.Join(facts.target, "hello.txt")); string(got) != "old content\n" {
		t.Fatalf("conflict cancel modified the target: %q", got)
	}
}

func TestRealWineSFXRejectsUnsafeEntryAndMethodBeforePlan(t *testing.T) {
	env := realSFXEnvOrSkip(t)
	installTestPrivateSecurity(t)
	for _, tc := range []struct {
		fixture string
		code    string
	}{
		{"unsafe-name.7z", CodeUnsafeName},
		{"bzip2.7z", CodeUnsupportedPayload},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			ui := &fakeUI{}
			res, err, facts := realRun(t, env, tc.fixture, ui, nil)
			if !isErrCode(err, tc.code) {
				t.Fatalf("err = %v, want %s (res=%+v)", err, tc.code, res)
			}
			if facts.engine != nil && facts.engine.plans != 0 {
				t.Fatalf("Plan ran for rejected payload: %d", facts.engine.plans)
			}
			if got := realTree(t, facts.target); len(got) != 0 {
				t.Fatalf("rejected payload wrote files: %v", got)
			}
		})
	}
}

func TestRealWineSFXCorruptPayloadError(t *testing.T) {
	env := realSFXEnvOrSkip(t)
	installTestPrivateSecurity(t)
	ui := &fakeUI{}
	res, err, facts := realRun(t, env, "corrupt.7z", ui, nil)
	if err == nil {
		t.Fatalf("corrupt payload succeeded: %+v", res)
	}
	if got := realTree(t, facts.target); len(got) != 0 {
		t.Fatalf("corrupt payload wrote files: %v", got)
	}
	if facts.engine != nil && !facts.engine.closed {
		t.Fatal("engine not closed after error")
	}
}

var _ = errors.Is
