//go:build windows

package enginehost

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"mygozip/internal/archive"
	"mygozip/internal/resourcebudget"
	"mygozip/internal/safefs"
)

const (
	sfxPlain7zB64     = "N3q8ryccAATCVICGrwAAAAAAAAAiAAAAAAAAAL8U7gIBABNoZWxsbwpuZXN0ZWQK5Lit5paHCgAAAIEzB64Pz4CuDA/r6py/Nj3+cG8h8glc5fKLTG3zZO2n4K6686tDffRwm+q8NIbPeIeXcraO5SCJfc8svDNqSSS1wUDOcGIh2yYtf8SgwB/ZPLP2opwdj9H4Ma6l5MpTgq4VbibPg8AXbZt/5ArazwDFvnBASR7di0Dg5NS8MkrNtoZuLTVM4xJzLWY5MP2fbKsaIAAAFwYYAQmAlwAHCwEAASMDAQEFXQAQAAAMgNoKARqFQiYAAA=="
	sfxEncrypted7zB64 = "N3q8ryccAATb08xpoAAAAAAAAAAvAAAAAAAAABF+FM26OfBTboW9z7oeIkgTKuPhKxqQw0SvcRWQi4uRqn52wx5LFy+Dq6wSXjFnXIpXa9V0dq6TmgIPReRoRxVb8/uzS9j4ptRcskdbvkrPWLRX1CxLQtgfLIK+JNSWyebN6nowR9QZ6NsrCbtpRdjyKoUZ7PrOpRow7sp1lmS7LbwJO8qO51JP51LbKeivVY6E8SsVg6s+6YBtT9FBiaOlCKTIFwYgAQmAgAAHCwEAASQG8QcBElMPsGdXzZcZXra7GIHWtWXTGwxyCgFNLE9DAAA="
	sfxTestPassword   = "SfxTest-Pass-123"
)

type sfxTestPrompter struct {
	mu       sync.Mutex
	password string
	calls    int
}

func (p *sfxTestPrompter) Password(ctx context.Context, prompt Prompt) (Secret, error) {
	p.mu.Lock()
	p.calls++
	pw := p.password
	p.mu.Unlock()
	if pw == "" {
		return Secret{}, errors.New("no password supplied")
	}
	return NewSecret([]byte(pw)), nil
}

func sfxWindowsWorker(t *testing.T) (string, string) {
	t.Helper()
	bin := os.Getenv("MYGOZIP_SFX_WORKER_BIN")
	dir := os.Getenv("MYGOZIP_SFX_MODULE_DIR")
	if bin == "" || dir == "" {
		t.Skip("set MYGOZIP_SFX_WORKER_BIN and MYGOZIP_SFX_MODULE_DIR to a clean private Windows worker runtime")
	}
	if !filepath.IsAbs(bin) || !filepath.IsAbs(dir) {
		t.Fatalf("SFX worker paths must be absolute Windows paths: bin=%q dir=%q", bin, dir)
	}
	if st, err := os.Stat(bin); err != nil || st.IsDir() {
		t.Fatalf("SFX worker binary is unavailable: %s: %v", bin, err)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		t.Fatalf("SFX module directory is unavailable: %s: %v", dir, err)
	}
	return bin, dir
}

func sfxWriteFixture(t *testing.T, dir, name, b64 string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func sfxOpenEngine(t *testing.T, opts SfxEngineOptions) *Engine {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	e, err := OpenSfxEngine(ctx, opts)
	if err != nil {
		t.Fatalf("OpenSfxEngine: %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

func sfxRunExtract(t *testing.T, e *Engine, payload, target string, overwrite archive.OverwritePolicy) (archive.OperationPlan, archive.RunResult, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ref, err := archive.NewArchiveRef(payload)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := e.Plan(ctx, archive.Request{
		Operation: archive.OperationExtract, Archive: &ref, TargetDir: target,
		Layout: archive.ExtractSmart, Overwrite: overwrite,
	})
	if err != nil {
		return archive.OperationPlan{}, archive.RunResult{}, err
	}
	res, err := e.Run(ctx, plan, archive.RunOptions{})
	return plan, res, err
}

func sfxErrCode(t *testing.T, err error) ErrorCode {
	t.Helper()
	var ee *Error
	if !errors.As(err, &ee) {
		t.Fatalf("error %v (%T) is not an enginehost *Error", err, err)
	}
	return ee.Code
}

func sfxReadFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

func sfxAssertNoStaging(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".mygozip-staging-") {
			t.Fatalf("staging directory left behind: %s", e.Name())
		}
	}
}

func TestSfxWindowsRealExtractSmartAndDefaultGates(t *testing.T) {
	bin, moduleDir := sfxWindowsWorker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// The default Windows host must keep its verified write gates closed.
	def, err := OpenEngine(ctx, EngineOptions{WorkerPath: bin, ModuleDir: moduleDir, Gates: archive.StageGates{
		archive.GateRead: true, archive.GateExtractSafe: true, archive.GateCreate: true,
		archive.GateModify: true, archive.GateHash: true, archive.GateNativeExtension: true,
	}})
	if err != nil {
		t.Fatalf("OpenEngine(default): %v", err)
	}
	if def.gates.Verified(archive.GateExtractSafe) || def.gates.Verified(archive.GateCreate) || def.gates.Verified(archive.GateNativeExtension) {
		t.Fatalf("default Windows host gates = %v; want write/extract gates denied", def.gates)
	}
	_ = def.Close()

	e := sfxOpenEngine(t, SfxEngineOptions{WorkerPath: bin, ModuleDir: moduleDir})
	if e.mode != engineModeSFX {
		t.Fatalf("engine mode = %v; want SFX", e.mode)
	}
	if !e.gates.Verified(archive.GateRead) || !e.gates.Verified(archive.GateExtractSafe) || len(e.gates) != 2 {
		t.Fatalf("SFX gates = %v; want exactly read+extractSafe", e.gates)
	}
	if !e.stageLimits {
		t.Fatal("SFX engine must require the real stageLimits handshake")
	}
	caps, err := e.Capabilities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !caps.SupportsSafeExtract || !sfxCapabilitiesUsable(caps) {
		t.Fatalf("SFX capabilities = %+v; want 7z read and safe extract", caps)
	}
	for _, fc := range caps.Formats {
		if fc.Write {
			t.Fatalf("SFX capabilities advertise write format %q", fc.Format)
		}
	}

	src := t.TempDir()
	target := t.TempDir()
	payload := sfxWriteFixture(t, src, "report.7z", sfxPlain7zB64)
	ref, err := archive.NewArchiveRef(payload)
	if err != nil {
		t.Fatal(err)
	}
	listing, err := e.Inspect(ctx, ref, archive.InspectOptions{})
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if listing.Format != archive.Format7z || len(listing.Entries) != 5 {
		t.Fatalf("listing = format %q entries %d; want 7z with 5 entries", listing.Format, len(listing.Entries))
	}
	plan, res, err := sfxRunExtract(t, e, payload, target, archive.OverwriteAsk)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if plan.Target.Name != "report" {
		t.Fatalf("plan container = %q; want report", plan.Target.Name)
	}
	if res.Status != archive.RunCompleted || res.Files != 3 || res.Directories != 3 || len(res.Artifacts) != 3 {
		t.Fatalf("result = %+v; want completed 3 files / 3 dirs / 3 artifacts", res)
	}
	if got := sfxReadFile(t, filepath.Join(target, "report", "hello.txt")); got != "hello\n" {
		t.Fatalf("hello.txt = %q", got)
	}
	if got := sfxReadFile(t, filepath.Join(target, "report", "sub", "nested.txt")); got != "nested\n" {
		t.Fatalf("nested.txt = %q", got)
	}
	if got := sfxReadFile(t, filepath.Join(target, "report", "目录", "中文.txt")); got != "中文\n" {
		t.Fatalf("中文.txt = %q", got)
	}
	entries, err := os.ReadDir(target)
	if err != nil || len(entries) != 1 || entries[0].Name() != "report" {
		t.Fatalf("target entries = %v, err %v; want only report", entries, err)
	}
	sfxAssertNoStaging(t, target)

	// Non-read/extract operations are rejected on the SFX engine.
	for _, op := range []archive.Operation{archive.OperationCreate, archive.OperationModify, archive.OperationHash} {
		if _, err := e.Plan(ctx, archive.Request{Operation: op}); err == nil || sfxErrCode(t, err) != CodeUnsupported {
			t.Fatalf("Plan(%s) = %v; want Unsupported", op, err)
		}
		if _, err := e.Run(ctx, archive.OperationPlan{Operation: op}, archive.RunOptions{}); err == nil || sfxErrCode(t, err) != CodeUnsupported {
			t.Fatalf("Run(%s) = %v; want Unsupported", op, err)
		}
	}

	// A real SFX stage writer admits only extractApproved; create/update/hash are rejected before any write.
	root, err := safefs.OpenRoot(target, safefs.RootOptions{})
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer root.Close()
	stage, err := root.Stage()
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	writer, werr := e.startStageWriter(ctx, stage)
	if werr != nil {
		t.Fatalf("startStageWriter: %v", werr)
	}
	if _, err := writer.CreateToStage(ctx, CreateToStageInput{StageIdentifier: stage.Identity(), OutputName: "x.7z", Format: archive.Format7z, InputPaths: []string{payload}}, nil); err == nil || sfxErrCode(t, err) != CodeUnsupported {
		t.Fatalf("SFX CreateToStage = %v; want Unsupported", err)
	}
	if _, err := writer.UpdateToStage(ctx, UpdateToStageInput{StageIdentifier: stage.Identity(), Archive: "x.7z"}, nil); err == nil || sfxErrCode(t, err) != CodeUnsupported {
		t.Fatalf("SFX UpdateToStage = %v; want Unsupported", err)
	}
	if _, err := writer.Hash(ctx, HashRequest{Inputs: []string{payload}, Algorithms: []string{"CRC32"}}, nil); err == nil || sfxErrCode(t, err) != CodeUnsupported {
		t.Fatalf("SFX Hash = %v; want Unsupported", err)
	}
	_ = writer.Close()
	if cleanup, err := root.Cleanup(stage); err != nil {
		t.Fatalf("Cleanup: %v", err)
	} else if cleanup.Files != 0 || cleanup.Links != 0 || cleanup.Dirs > 1 {
		// Cleanup counts the stage directory itself as one directory; no
		// rejected operation may have created files, links or extra dirs.
		t.Fatalf("SFX rejected writes left staged entries: %+v", cleanup)
	}
}

func TestSfxWindowsConflictAskAndReplace(t *testing.T) {
	bin, moduleDir := sfxWindowsWorker(t)
	e := sfxOpenEngine(t, SfxEngineOptions{WorkerPath: bin, ModuleDir: moduleDir})
	src := t.TempDir()
	payload := sfxWriteFixture(t, src, "report.7z", sfxPlain7zB64)

	// Ask refuses an existing top-level output node and leaves it untouched.
	target := t.TempDir()
	if err := os.MkdirAll(filepath.Join(target, "report"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(target, "report", "hello.txt")
	if err := os.WriteFile(old, []byte("old-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sfxRunExtract(t, e, payload, target, archive.OverwriteAsk); err == nil || sfxErrCode(t, err) != CodeConflict {
		t.Fatalf("Ask extract = %v; want Conflict", err)
	}
	if got := sfxReadFile(t, old); got != "old-content" {
		t.Fatalf("old content changed by Ask: %q", got)
	}
	if _, err := os.Stat(filepath.Join(target, "report", "sub")); !os.IsNotExist(err) {
		t.Fatalf("Ask extraction created other entries: %v", err)
	}
	sfxAssertNoStaging(t, target)

	// Replace re-plans and replaces only the regular file, preserving identity checks.
	if _, res, err := sfxRunExtract(t, e, payload, target, archive.OverwriteReplace); err != nil {
		t.Fatalf("Replace extract: %v", err)
	} else if res.Status != archive.RunCompleted {
		t.Fatalf("Replace result = %+v", res)
	}
	if got := sfxReadFile(t, old); got != "hello\n" {
		t.Fatalf("hello.txt after Replace = %q", got)
	}
	if got := sfxReadFile(t, filepath.Join(target, "report", "sub", "nested.txt")); got != "nested\n" {
		t.Fatalf("nested.txt after Replace = %q", got)
	}
	sfxAssertNoStaging(t, target)

	// A directory where a file should be published is a type conflict, never replaced.
	typeTarget := t.TempDir()
	if err := os.MkdirAll(filepath.Join(typeTarget, "report", "hello.txt"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sfxRunExtract(t, e, payload, typeTarget, archive.OverwriteReplace); err == nil || sfxErrCode(t, err) != CodeConflict {
		t.Fatalf("type-conflict Replace = %v; want Conflict", err)
	}
	if info, err := os.Stat(filepath.Join(typeTarget, "report", "hello.txt")); err != nil || !info.IsDir() {
		t.Fatalf("type conflict changed the directory: %v %v", info, err)
	}
	sfxAssertNoStaging(t, typeTarget)
}

func TestSfxWindowsEncryptedPassword(t *testing.T) {
	bin, moduleDir := sfxWindowsWorker(t)
	e := sfxOpenEngine(t, SfxEngineOptions{WorkerPath: bin, ModuleDir: moduleDir})
	src := t.TempDir()
	target := t.TempDir()
	payload := sfxWriteFixture(t, src, "secret.7z", sfxEncrypted7zB64)
	ref, err := archive.NewArchiveRef(payload)
	if err != nil {
		t.Fatal(err)
	}

	wrong := &sfxTestPrompter{password: "wrong-password"}
	wrongCtx := WithPrompter(context.Background(), wrong)
	if _, err := e.Inspect(wrongCtx, ref, archive.InspectOptions{}); err == nil {
		t.Fatal("Inspect with wrong password succeeded")
	} else if code := sfxErrCode(t, err); code != CodeWrongPassword && code != CodeWrongPasswordUnknown {
		t.Fatalf("wrong-password code = %s; want WrongPassword/WrongPasswordUnknown", code)
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
		t.Fatalf("wrong password wrote target entries: %v %v", entries, err)
	}

	good := &sfxTestPrompter{password: sfxTestPassword}
	ctx := WithPrompter(context.Background(), good)
	listing, err := e.Inspect(ctx, ref, archive.InspectOptions{})
	if err != nil {
		t.Fatalf("Inspect with correct password: %v", err)
	}
	if len(listing.Entries) != 1 || listing.Entries[0].Path != "secret.txt" {
		t.Fatalf("encrypted listing = %+v", listing.Entries)
	}
	plan, err := e.Plan(ctx, archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: target, Layout: archive.ExtractSmart, Overwrite: archive.OverwriteAsk})
	if err != nil {
		t.Fatalf("Plan encrypted: %v", err)
	}
	res, err := e.Run(ctx, plan, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run encrypted: %v", err)
	}
	if res.Status != archive.RunCompleted || res.Files != 1 {
		t.Fatalf("encrypted result = %+v", res)
	}
	if got := sfxReadFile(t, filepath.Join(target, "secret.txt")); got != "secret-content\n" {
		t.Fatalf("secret.txt = %q", got)
	}
	if good.calls == 0 {
		t.Fatal("prompter was never called for an encrypted archive")
	}
	sfxAssertNoStaging(t, target)
}

func TestSfxWindowsQuotaAndCancelCleanup(t *testing.T) {
	bin, moduleDir := sfxWindowsWorker(t)
	src := t.TempDir()
	payload := sfxWriteFixture(t, src, "report.7z", sfxPlain7zB64)

	// A real per-file logical limit smaller than hello.txt must refuse before publish.
	small := resourcebudget.DefaultPolicy()
	small.MaxRunBytes = 1 << 20
	small.SharedBytes = 2 << 20
	small.PerFileBytes = 1
	qe := sfxOpenEngine(t, SfxEngineOptions{WorkerPath: bin, ModuleDir: moduleDir, RunPolicy: &small})
	if qe.RunPolicy() != small {
		t.Fatalf("SFX RunPolicy = %+v; want copied small policy", qe.RunPolicy())
	}
	qTarget := t.TempDir()
	if _, _, err := sfxRunExtract(t, qe, payload, qTarget, archive.OverwriteAsk); err == nil || sfxErrCode(t, err) != CodeQuotaExceeded {
		t.Fatalf("quota extract = %v; want QuotaExceeded", err)
	}
	if entries, err := os.ReadDir(qTarget); err != nil || len(entries) != 0 {
		t.Fatalf("quota wrote target entries: %v %v", entries, err)
	}
	sfxAssertNoStaging(t, qTarget)

	// Cancellation before Run is a normal RunCancelled terminal result with no target writes.
	ce := sfxOpenEngine(t, SfxEngineOptions{WorkerPath: bin, ModuleDir: moduleDir})
	cTarget := t.TempDir()
	ref, err := archive.NewArchiveRef(payload)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := ce.Plan(context.Background(), archive.Request{Operation: archive.OperationExtract, Archive: &ref, TargetDir: cTarget, Layout: archive.ExtractSmart, Overwrite: archive.OverwriteAsk})
	if err != nil {
		t.Fatalf("Plan cancel: %v", err)
	}
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := ce.Run(cancelCtx, plan, archive.RunOptions{})
	if err != nil {
		t.Fatalf("Run canceled: %v", err)
	}
	if res.Status != archive.RunCancelled {
		t.Fatalf("canceled Run status = %s; want cancelled", res.Status)
	}
	if entries, err := os.ReadDir(cTarget); err != nil || len(entries) != 0 {
		t.Fatalf("canceled Run wrote target entries: %v %v", entries, err)
	}
	sfxAssertNoStaging(t, cTarget)
}

func TestSfxWindowsStageInheritIdentityAndPrivateDACL(t *testing.T) {
	rootDir := t.TempDir()
	root, err := safefs.OpenRoot(rootDir, safefs.RootOptions{Create: true})
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer root.Close()
	stage, err := root.Stage()
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	defer func() { _, _ = root.Cleanup(stage) }()
	inherit, err := newStageInherit(stage)
	if err != nil {
		t.Fatalf("newStageInherit: %v", err)
	}
	defer inherit.close()
	if inherit.identity != stage.Identity() || inherit.identity == (safefs.FileIdentity{}) {
		t.Fatalf("stage inherit identity = %+v; want %+v", inherit.identity, stage.Identity())
	}
	dup, err := dupInheritedFile(inherit.file)
	if err != nil {
		t.Fatalf("dupInheritedFile: %v", err)
	}
	if dup.Fd() == inherit.file.Fd() {
		t.Fatal("dupInheritedFile returned the original handle")
	}
	if err := dup.Close(); err != nil {
		t.Fatalf("close dup: %v", err)
	}
	if _, err := inherit.file.Stat(); err != nil {
		t.Fatalf("closing the duplicate closed the original handle: %v", err)
	}

	cmd := &exec.Cmd{}
	if fd, aerr := attachInheritedStage(cmd, inherit.file); aerr != nil || fd != int(syscall.Handle(inherit.file.Fd())) {
		t.Fatalf("attachInheritedStage = %d, %v", fd, aerr)
	}
	if cmd.SysProcAttr == nil || len(cmd.SysProcAttr.AdditionalInheritedHandles) != 1 {
		t.Fatalf("AdditionalInheritedHandles = %+v", cmd.SysProcAttr)
	}
	if _, aerr := attachInheritedStage(&exec.Cmd{}, nil); aerr == nil {
		t.Fatal("attachInheritedStage(nil) succeeded")
	}

	// The stage directory must carry a private DACL: owner current user or SYSTEM,
	// and every allow ACE limited to those two SIDs. Wine cannot preserve the
	// protected flag, so only the real Windows run checks SE_DACL_PROTECTED.
	stageEntries, err := os.ReadDir(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	stagePath := ""
	for _, entry := range stageEntries {
		if strings.HasPrefix(entry.Name(), ".mygozip-staging-") {
			stagePath = filepath.Join(rootDir, entry.Name())
			break
		}
	}
	if stagePath == "" {
		t.Fatal("stage directory was not found in the target root")
	}
	sd, err := windows.GetNamedSecurityInfo(stagePath, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo(stage): %v", err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		t.Fatalf("stage owner: %v", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("stage DACL: %v", err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	systemSID, err := windows.StringToSid("S-1-5-18")
	if err != nil {
		t.Fatal(err)
	}
	if !owner.Equals(user.User.Sid) && !owner.Equals(systemSID) {
		t.Fatalf("stage owner is neither current user nor SYSTEM: %v", owner)
	}
	if dacl.AceCount < 2 {
		t.Fatalf("stage DACL AceCount = %d; want current user and SYSTEM", dacl.AceCount)
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatalf("GetAce(%d): %v", i, err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			t.Fatalf("stage DACL ACE %d type = %d; want allow", i, ace.Header.AceType)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !sid.Equals(user.User.Sid) && !sid.Equals(systemSID) {
			t.Fatalf("stage DACL ACE %d grants an unexpected SID", i)
		}
	}
	if runtime.GOOS == "windows" && windows.NewLazySystemDLL("ntdll.dll").NewProc("wine_get_version").Find() != nil {
		if dacl.AceCount != 2 {
			t.Fatalf("stage DACL AceCount = %d; want exactly current user and SYSTEM", dacl.AceCount)
		}
		control, _, cerr := sd.Control()
		if cerr != nil {
			t.Fatalf("stage security descriptor control: %v", cerr)
		}
		if control&windows.SE_DACL_PROTECTED == 0 {
			t.Fatal("stage DACL is not protected (SE_DACL_PROTECTED missing)")
		}
	}

	// A reparse-point target must be refused by SafeFS; Wine may not permit
	// creating a symlink without privileges, so skip only that setup failure.
	realDir := filepath.Join(t.TempDir(), "real")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("cannot create a directory symlink in this environment: %v", err)
	}
	if r, err := safefs.OpenRoot(link, safefs.RootOptions{}); err == nil {
		_ = r.Close()
		t.Fatal("safefs.OpenRoot accepted a reparse-point target")
	}
}

func TestSfxWindowsResidentReaderHashRejected(t *testing.T) {
	bin, moduleDir := sfxWindowsWorker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	sfx := sfxOpenEngine(t, SfxEngineOptions{WorkerPath: bin, ModuleDir: moduleDir})
	if sfx.client == nil {
		t.Fatal("SFX engine has no resident reader client")
	}
	if sfx.client.stageInherited {
		t.Fatal("SFX resident reader inherited a stage")
	}
	input := filepath.Join(t.TempDir(), "reader-hash.txt")
	if err := os.WriteFile(input, []byte("reader-mode\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// The SFX resident reader must reject package-internal hashing before any
	// request is sent; a missing mode would make this real worker compute it.
	before := sfxClientNextSeq(sfx.client)
	res, err := sfx.client.Hash(ctx, HashRequest{Inputs: []string{input}, Algorithms: []string{"CRC32"}}, nil)
	if err == nil {
		t.Fatalf("SFX resident reader hash succeeded: %+v; want Unsupported", res)
	}
	if sfxErrCode(t, err) != CodeUnsupported {
		t.Fatalf("SFX resident reader hash = %v; want Unsupported", err)
	}
	if after := sfxClientNextSeq(sfx.client); after != before {
		t.Fatalf("SFX resident reader hash sent a request: nextSeq %d -> %d", before, after)
	}
	if len(res.Files) != 0 || len(res.Failures) != 0 {
		t.Fatalf("SFX resident reader hash returned data: %+v", res)
	}
	if sfx.client.mode != engineModeSFX {
		t.Fatalf("SFX resident reader mode = %v; want SFX", sfx.client.mode)
	}

	// The default engine keeps the normal reader mode and can hash the same
	// input through the same package-internal entry point.
	def, err := OpenEngine(ctx, EngineOptions{WorkerPath: bin, ModuleDir: moduleDir})
	if err != nil {
		t.Fatalf("OpenEngine(default): %v", err)
	}
	defer def.Close()
	if def.client.mode != engineModeNormal {
		t.Fatalf("default resident reader mode = %v; want normal", def.client.mode)
	}
	defRes, derr := def.client.Hash(ctx, HashRequest{Inputs: []string{input}, Algorithms: []string{"CRC32"}}, nil)
	if derr != nil {
		t.Fatalf("default resident reader hash: %v", derr)
	}
	if len(defRes.Files) != 1 || defRes.Files[0].Path != input || len(defRes.Files[0].Digests) == 0 ||
		defRes.Files[0].Digests[0].Algorithm != "CRC32" || defRes.Files[0].Digests[0].Hex == "" {
		t.Fatalf("default resident reader hash result = %+v", defRes)
	}
}

func TestSfxWindowsReaderModePerInstance(t *testing.T) {
	bin, moduleDir := sfxWindowsWorker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	sfxA := sfxOpenEngine(t, SfxEngineOptions{WorkerPath: bin, ModuleDir: moduleDir})
	sfxB := sfxOpenEngine(t, SfxEngineOptions{WorkerPath: bin, ModuleDir: moduleDir})
	normal, err := OpenEngine(ctx, EngineOptions{WorkerPath: bin, ModuleDir: moduleDir})
	if err != nil {
		t.Fatalf("OpenEngine(default): %v", err)
	}
	defer normal.Close()

	input := filepath.Join(t.TempDir(), "per-instance.txt")
	if err := os.WriteFile(input, []byte("per-instance\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clients := []*Client{sfxA.client, sfxB.client, normal.client}
	before := make([]uint64, len(clients))
	for i, c := range clients {
		before[i] = sfxClientNextSeq(c)
	}
	type outcome struct {
		res HashResult
		err error
		seq uint64
	}
	outcomes := make([]outcome, len(clients))
	var wg sync.WaitGroup
	for i, c := range clients {
		wg.Add(1)
		go func(i int, c *Client) {
			defer wg.Done()
			outcomes[i].res, outcomes[i].err = c.Hash(ctx, HashRequest{Inputs: []string{input}, Algorithms: []string{"CRC32"}}, nil)
			outcomes[i].seq = sfxClientNextSeq(c)
		}(i, c)
	}
	wg.Wait()

	for i := 0; i < 2; i++ {
		if outcomes[i].err == nil {
			t.Fatalf("SFX instance %d hash succeeded: %+v; want Unsupported", i, outcomes[i].res)
		}
		if sfxErrCode(t, outcomes[i].err) != CodeUnsupported {
			t.Fatalf("SFX instance %d hash = %v; want Unsupported", i, outcomes[i].err)
		}
		if outcomes[i].seq != before[i] {
			t.Fatalf("SFX instance %d hash sent a request: nextSeq %d -> %d", i, before[i], outcomes[i].seq)
		}
		if len(outcomes[i].res.Files) != 0 || len(outcomes[i].res.Failures) != 0 {
			t.Fatalf("SFX instance %d hash returned data: %+v", i, outcomes[i].res)
		}
	}
	if outcomes[2].err != nil {
		t.Fatalf("default instance hash: %v", outcomes[2].err)
	}
	if len(outcomes[2].res.Files) != 1 || len(outcomes[2].res.Files[0].Digests) == 0 {
		t.Fatalf("default instance hash result = %+v", outcomes[2].res)
	}
	if sfxA.client.mode != engineModeSFX || sfxB.client.mode != engineModeSFX || normal.client.mode != engineModeNormal {
		t.Fatalf("reader modes leaked: sfxA=%v sfxB=%v normal=%v", sfxA.client.mode, sfxB.client.mode, normal.client.mode)
	}
}

func TestSfxWindowsOldWorkerReadsButCannotSfx(t *testing.T) {
	oldBin := os.Getenv("MYGOZIP_SFX_OLD_WORKER_BIN")
	oldDir := os.Getenv("MYGOZIP_SFX_OLD_MODULE_DIR")
	if oldBin == "" || oldDir == "" {
		t.Skip("set MYGOZIP_SFX_OLD_WORKER_BIN/MYGOZIP_SFX_OLD_MODULE_DIR to a worker without stageLimits")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if e, err := OpenSfxEngine(ctx, SfxEngineOptions{WorkerPath: oldBin, ModuleDir: oldDir}); err == nil {
		_ = e.Close()
		t.Fatal("OpenSfxEngine accepted a worker without stageLimits")
	} else if sfxErrCode(t, err) != CodeUnsupported {
		t.Fatalf("OpenSfxEngine(old worker) = %v; want Unsupported", err)
	}
	e, err := OpenEngine(ctx, EngineOptions{WorkerPath: oldBin, ModuleDir: oldDir, Gates: archive.StageGates{archive.GateRead: true}})
	if err != nil {
		t.Fatalf("old worker read compatibility: %v", err)
	}
	defer e.Close()
	caps, err := e.Capabilities(ctx)
	if err != nil || len(caps.Formats) == 0 {
		t.Fatalf("old worker capabilities = %d formats, %v", len(caps.Formats), err)
	}
}
