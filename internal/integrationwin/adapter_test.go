package integrationwin

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"mygozip/internal/integration"
)

func testDLLPath() string  { return testInstallDir + `\shell\MyGoZipShell.dll` }
func testMSIXPath() string { return testInstallDir + `\shell\MyGoZipShell.msix` }

type testEnv struct {
	a     *Adapter
	reg   *fakeRegistry
	proc  *fakeProcesses
	files *fakeFiles
	sys   *fakeSystem
}

func baseOptions() Options {
	return Options{
		InstallDir:    testInstallDir,
		AppVersion:    testAppVersion,
		PowerShellExe: testPowerShell,
		Manifest:      testManifest(),
		Package:       testPackageConfig(),
	}
}

func newTestEnv(t *testing.T, m GeneratedManifest, build int, arch Arch) *testEnv {
	t.Helper()
	env := &testEnv{
		reg:   newFakeRegistry(),
		proc:  newFakeProcesses(),
		files: newFakeFiles(),
		sys:   &fakeSystem{build: build, arch: arch},
	}
	machine, _ := machineForArch(arch)
	env.files.put(testDLLPath(), peDLL(machine))
	env.files.put(testMSIXPath(), []byte("signed-msix-fixture"))
	opts := baseOptions()
	opts.Manifest = m
	opts.Deps = Deps{Registry: env.reg, Processes: env.proc, Files: env.files, System: env.sys}
	a, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	env.a = a
	return env
}

func findItem(items []integration.Item, id string) (integration.Item, bool) {
	for _, item := range items {
		if string(item.ID) == id {
			return item, true
		}
	}
	return integration.Item{}, false
}

func decodeItemPolicy(t *testing.T, item integration.Item) (integration.Policy, string) {
	t.Helper()
	rv, err := decodeRegValue(item.Value)
	if err != nil {
		t.Fatalf("decode policy item value: %v", err)
	}
	if rv.Type != RegistrySZ {
		t.Fatalf("policy item type = %d, want REG_SZ", rv.Type)
	}
	text, err := decodeCanonicalSZ(rv.Data)
	if err != nil {
		t.Fatalf("decode policy REG_SZ: %v", err)
	}
	p, err := integration.ParsePolicy([]byte(text))
	if err != nil {
		t.Fatalf("ParsePolicy: %v", err)
	}
	canon, err := integration.MarshalPolicy(p)
	if err != nil || string(canon) != text {
		t.Fatalf("policy text is not canonical: %v", err)
	}
	return p, text
}

func TestInfoWin10Legacy(t *testing.T) {
	env := newTestEnv(t, testManifest(), 19045, ArchAMD64)
	info, err := env.a.Info(context.Background())
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.Platform != "windows" || info.ManifestVersion != testManifest().ManifestVersion {
		t.Fatalf("platform/manifest = %q/%q", info.Platform, info.ManifestVersion)
	}
	if !info.OpenWith.Supported || info.OpenWith.Blocked != nil || info.OpenWith.Mode != ModeOpenWith {
		t.Fatalf("OpenWith = %+v", info.OpenWith)
	}
	if !info.ContextMenu.Supported || info.ContextMenu.Blocked != nil || info.ContextMenu.Mode != ModeLegacyContextMenu {
		t.Fatalf("ContextMenu = %+v", info.ContextMenu)
	}
	if len(env.proc.commands()) != 0 {
		t.Fatalf("Win10 legacy Info must not run deployment scripts, got %d commands", len(env.proc.commands()))
	}
}

func TestInfoWin11SignedSparseMSIX(t *testing.T) {
	t.Run("trusted", func(t *testing.T) {
		env := newTestEnv(t, testManifest(), 22631, ArchARM64)
		info, err := env.a.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.ContextMenu.Mode != ModeSignedSparseMSIX || info.ContextMenu.Blocked != nil {
			t.Fatalf("ContextMenu = %+v", info.ContextMenu)
		}
		cmds := env.proc.commands()
		if len(cmds) != 1 {
			t.Fatalf("expected one read-only signature query, got %d", len(cmds))
		}
		if cmds[0].Exe != testPowerShell || len(cmds[0].Args) != 5 || cmds[0].Args[3] != "-EncodedCommand" {
			t.Fatalf("unexpected fixed invocation: %+v", cmds[0].Args)
		}
		if strings.Contains(strings.Join(cmds[0].Args, " "), "ExecutionPolicy") || strings.Contains(strings.Join(cmds[0].Args, " "), "Bypass") {
			t.Fatalf("command must not bypass policy: %v", cmds[0].Args)
		}
	})
	t.Run("not trusted", func(t *testing.T) {
		env := newTestEnv(t, testManifest(), 22631, ArchAMD64)
		env.proc.sig.Status = "NotTrusted"
		info, err := env.a.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.ContextMenu.Blocked == nil || info.ContextMenu.Blocked.Code != ReasonMSIXSignatureNotTrusted {
			t.Fatalf("ContextMenu blocker = %+v", info.ContextMenu.Blocked)
		}
		if info.ContextMenu.Mode != ModeSignedSparseMSIX {
			t.Fatalf("Win11 must not fall back to legacy, mode=%q", info.ContextMenu.Mode)
		}
	})
	t.Run("publisher mismatch", func(t *testing.T) {
		env := newTestEnv(t, testManifest(), 22631, ArchAMD64)
		env.proc.sig.Subject = "CN=Other Publisher"
		info, err := env.a.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.ContextMenu.Blocked == nil || info.ContextMenu.Blocked.Code != ReasonMSIXPublisherMismatch {
			t.Fatalf("ContextMenu blocker = %+v", info.ContextMenu.Blocked)
		}
	})
	t.Run("signature probe failure", func(t *testing.T) {
		env := newTestEnv(t, testManifest(), 22631, ArchAMD64)
		env.proc.flags.sigFail = true
		info, err := env.a.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.ContextMenu.Blocked == nil || info.ContextMenu.Blocked.Code != ReasonMSIXSignatureUnavailable {
			t.Fatalf("ContextMenu blocker = %+v", info.ContextMenu.Blocked)
		}
	})
	t.Run("missing artifact", func(t *testing.T) {
		env := newTestEnv(t, testManifest(), 22631, ArchAMD64)
		delete(env.files.files, testMSIXPath())
		info, err := env.a.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.ContextMenu.Blocked == nil || info.ContextMenu.Blocked.Code != ReasonMSIXMissing {
			t.Fatalf("ContextMenu blocker = %+v", info.ContextMenu.Blocked)
		}
		if len(env.proc.commands()) != 0 {
			t.Fatal("missing artifact must not launch the signature script")
		}
	})
	t.Run("empty artifact", func(t *testing.T) {
		env := newTestEnv(t, testManifest(), 22631, ArchAMD64)
		env.files.put(testMSIXPath(), nil)
		info, err := env.a.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.ContextMenu.Blocked == nil || info.ContextMenu.Blocked.Code != ReasonMSIXMissing {
			t.Fatalf("ContextMenu blocker = %+v", info.ContextMenu.Blocked)
		}
	})
	t.Run("package existence without trust is not trusted", func(t *testing.T) {
		env := newTestEnv(t, testManifest(), 22631, ArchAMD64)
		env.proc.sig.Status = "NotSigned"
		env.proc.setRows(matchingRow(testPackageName, testPublisher, testPackageVersion, testInstallDir))
		info, err := env.a.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.ContextMenu.Blocked == nil || info.ContextMenu.Blocked.Code != ReasonMSIXSignatureNotTrusted {
			t.Fatalf("existing package must not erase unsigned artifact blocker: %+v", info.ContextMenu.Blocked)
		}
	})
}

func TestInfoShellDLLArchitectureAndPE(t *testing.T) {
	t.Run("arm64 native rejects x64 DLL", func(t *testing.T) {
		env := newTestEnv(t, testManifest(), 22631, ArchARM64)
		env.files.put(testDLLPath(), peDLL(peMachineAMD64))
		info, err := env.a.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.ContextMenu.Blocked == nil || info.ContextMenu.Blocked.Code != ReasonShellDLLArchMismatch {
			t.Fatalf("blocker = %+v", info.ContextMenu.Blocked)
		}
		if !strings.Contains(info.ContextMenu.Blocked.Message, "x64") || !strings.Contains(info.ContextMenu.Blocked.Message, "arm64") {
			t.Fatalf("architecture message = %q", info.ContextMenu.Blocked.Message)
		}
	})
	t.Run("amd64 native rejects arm64 DLL", func(t *testing.T) {
		env := newTestEnv(t, testManifest(), 19045, ArchAMD64)
		env.files.put(testDLLPath(), peDLL(peMachineARM64))
		info, err := env.a.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.ContextMenu.Blocked == nil || info.ContextMenu.Blocked.Code != ReasonShellDLLArchMismatch {
			t.Fatalf("blocker = %+v", info.ContextMenu.Blocked)
		}
	})
	t.Run("missing DLL", func(t *testing.T) {
		env := newTestEnv(t, testManifest(), 19045, ArchAMD64)
		delete(env.files.files, testDLLPath())
		info, err := env.a.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.ContextMenu.Blocked == nil || info.ContextMenu.Blocked.Code != ReasonShellDLLMissing {
			t.Fatalf("blocker = %+v", info.ContextMenu.Blocked)
		}
	})
	t.Run("malformed PE", func(t *testing.T) {
		env := newTestEnv(t, testManifest(), 19045, ArchAMD64)
		env.files.put(testDLLPath(), []byte("this is not a PE file"))
		info, err := env.a.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.ContextMenu.Blocked == nil || info.ContextMenu.Blocked.Code != ReasonShellDLLInvalid {
			t.Fatalf("blocker = %+v", info.ContextMenu.Blocked)
		}
	})
	t.Run("DLL is a directory", func(t *testing.T) {
		env := newTestEnv(t, testManifest(), 19045, ArchAMD64)
		delete(env.files.files, testDLLPath())
		env.files.dirs[testDLLPath()] = true
		info, err := env.a.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.ContextMenu.Blocked == nil || info.ContextMenu.Blocked.Code != ReasonShellDLLInvalid {
			t.Fatalf("blocker = %+v", info.ContextMenu.Blocked)
		}
	})
	t.Run("OS build query failure", func(t *testing.T) {
		env := newTestEnv(t, testManifest(), 19045, ArchAMD64)
		env.sys.buildErr = errors.New("version unavailable")
		info, err := env.a.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.ContextMenu.Blocked == nil || info.ContextMenu.Blocked.Code != ReasonOSBuildUnavailable || info.ContextMenu.Mode != ModeUnavailable {
			t.Fatalf("ContextMenu = %+v", info.ContextMenu)
		}
	})
	t.Run("native arch query failure", func(t *testing.T) {
		env := newTestEnv(t, testManifest(), 19045, ArchAMD64)
		env.sys.archErr = errors.New("architecture unavailable")
		info, err := env.a.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.ContextMenu.Blocked == nil || info.ContextMenu.Blocked.Code != ReasonNativeArchUnavailable {
			t.Fatalf("blocker = %+v", info.ContextMenu.Blocked)
		}
	})
}

func TestCompilePerComponentAndPolicy(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z", "zip"), 19045, ArchAMD64)
	desired := integration.Desired{OpenWith: true, ContextMenu: true, LegacyExtras: true, Language: integration.LanguageChineseSimplified, CommandIDs: []string{"archive.open"}}

	items, err := env.a.Compile(ctx, desired)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if len(items) != 2*4+1+4 {
		t.Fatalf("item count = %d, want 13", len(items))
	}
	for _, item := range items {
		p, err := parseItem(item, env.a.cfg)
		if err != nil {
			t.Fatalf("compiled item %q is not self-scoped: %v", item.ID, err)
		}
		if err := env.a.cfg.validateTargetValue(p); err != nil {
			t.Fatalf("compiled item %q target validation: %v", item.ID, err)
		}
	}
	policyItem, ok := findItem(items, string(regItemID(integrationKeyPath, policyValueName)))
	if !ok {
		t.Fatal("policy item missing")
	}
	policy, text := decodeItemPolicy(t, policyItem)
	wantPolicy, err := integration.ResolvePolicy(desired, testManifest().ManifestVersion)
	if err != nil {
		t.Fatalf("ResolvePolicy: %v", err)
	}
	if policy.ManifestVersion != wantPolicy.ManifestVersion || policy.Language != wantPolicy.Language || policy.LegacyExtras != wantPolicy.LegacyExtras || strings.Join(policy.CommandIDs, ",") != strings.Join(wantPolicy.CommandIDs, ",") {
		t.Fatalf("policy = %+v, want %+v", policy, wantPolicy)
	}
	if len(text) > integration.MaxPolicyBytes {
		t.Fatalf("policy exceeds bound: %d", len(text))
	}
	// OpenWith candidate must be zero-length REG_NONE.
	cand, ok := findItem(items, string(regItemID(openWithProgIDsKey("7z"), progIDForExtension("7z"))))
	if !ok {
		t.Fatal("OpenWithProgids candidate missing")
	}
	rv, err := decodeRegValue(cand.Value)
	if err != nil || rv.Type != RegistryNone || len(rv.Data) != 0 {
		t.Fatalf("OpenWith candidate value = %+v err=%v, want zero-length REG_NONE", rv, err)
	}
	// No item may target a .ext default value or UserChoice.
	for _, item := range items {
		id := string(item.ID)
		if strings.Contains(id, "UserChoice") || strings.Contains(id, "Explorer\\FileExts") {
			t.Fatalf("forbidden item id %q", id)
		}
		if key, name, ok := parseRegItemID(id); ok && key == `Software\Classes\.7z` && name == "" {
			t.Fatalf("forbidden .ext default item %q", id)
		}
	}
	// OpenWith-only desired must not emit policy/legacy targets.
	items, err = env.a.Compile(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Compile OpenWith only: %v", err)
	}
	if len(items) != 8 {
		t.Fatalf("OpenWith-only item count = %d, want 8", len(items))
	}
	for _, item := range items {
		if item.Component != integration.ComponentOpenWith {
			t.Fatalf("unexpected component %q in OpenWith-only compile", item.Component)
		}
	}
	// ContextMenu-only must not emit OpenWith values.
	items, err = env.a.Compile(ctx, integration.Desired{ContextMenu: true})
	if err != nil {
		t.Fatalf("Compile ContextMenu only: %v", err)
	}
	if len(items) != 5 {
		t.Fatalf("ContextMenu-only item count = %d, want 5", len(items))
	}
	// Empty desired emits nothing (still validates desired).
	items, err = env.a.Compile(ctx, integration.Desired{})
	if err != nil {
		t.Fatalf("Compile empty: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("empty desired emitted %d items", len(items))
	}
	if _, err := env.a.Compile(ctx, integration.Desired{OpenWith: true, CommandIDs: []string{"not.a.command"}}); err == nil {
		t.Fatal("invalid desired command must fail Compile")
	}
}

func TestCompileWin11ModernTargetsAndBlockers(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z"), 22631, ArchARM64)
	desired := integration.Desired{OpenWith: true, ContextMenu: true}
	items, err := env.a.Compile(ctx, desired)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if len(items) != 4+1+1 {
		t.Fatalf("item count = %d, want 6 (4 openwith + policy + package)", len(items))
	}
	pkgItem, ok := findItem(items, msixItemPrefix+testPackageName)
	if !ok {
		t.Fatal("package item missing")
	}
	if pkgItem.Component != integration.ComponentContextMenu {
		t.Fatalf("package component = %q", pkgItem.Component)
	}
	spec, err := decodePackageItem(pkgItem.Value)
	if err != nil {
		t.Fatalf("decode package item: %v", err)
	}
	if spec.Name != testPackageName || spec.Publisher != testPublisher || spec.Version != testPackageVersion || spec.ExternalLocation != canonicalWindowsPath(testInstallDir) {
		t.Fatalf("package spec = %+v", spec)
	}
	for _, item := range items {
		if key, _, ok := parseRegItemID(string(item.ID)); ok && strings.HasPrefix(key, `Software\Classes\CLSID\`) {
			t.Fatalf("Win11 modern compile must not emit legacy COM item %q", item.ID)
		}
	}
	// Unsigned artifact blocks ContextMenu targets but not OpenWith.
	env.proc.sig.Status = "NotSigned"
	items, err = env.a.Compile(ctx, desired)
	if err != nil {
		t.Fatalf("Compile untrusted: %v", err)
	}
	if len(items) != 4 {
		t.Fatalf("untrusted Win11 item count = %d, want only 4 OpenWith items", len(items))
	}
	for _, item := range items {
		if item.Component != integration.ComponentOpenWith {
			t.Fatalf("blocked context component leaked item %q", item.ID)
		}
	}
	// A corrupt OpenWith index is preserved and reported as a note instead of
	// blocking: valid extension markers remain the authoritative discovery
	// source, so OpenWith targets are still compiled.
	env.proc.sig.Status = "Valid"
	env.reg.putRaw(integrationKeyPath, indexExtensionsID, szValue("not-json"))
	items, err = env.a.Compile(ctx, desired)
	if err != nil {
		t.Fatalf("Compile corrupt index: %v", err)
	}
	if len(items) != 6 {
		t.Fatalf("corrupt-index item count = %d, want 4 OpenWith + policy + package", len(items))
	}
	info, err := env.a.Info(ctx)
	if err != nil {
		t.Fatalf("Info corrupt index: %v", err)
	}
	if info.OpenWith.Blocked != nil {
		t.Fatalf("OpenWith blocker = %+v", info.OpenWith.Blocked)
	}
	foundCorruptNote := false
	for _, note := range info.OpenWith.Notes {
		if note.Code == ReasonOpenWithIndexCorruptPreserved {
			foundCorruptNote = true
		}
	}
	if !foundCorruptNote {
		t.Fatalf("missing corrupt-index preservation note: %+v", info.OpenWith.Notes)
	}
}

func TestCompileRealGeneratedManifest(t *testing.T) {
	m, err := ParseGeneratedManifest(realManifestBytes(t))
	if err != nil {
		t.Fatalf("parse real manifest: %v", err)
	}
	env := newTestEnv(t, m, 19045, ArchAMD64)
	items, err := env.a.Compile(context.Background(), integration.Desired{OpenWith: true, ContextMenu: true})
	if err != nil {
		t.Fatalf("Compile real manifest: %v", err)
	}
	// 158 extensions * 4 + policy + 4 legacy COM values.
	if len(items) != 158*4+1+4 {
		t.Fatalf("real-manifest item count = %d, want %d", len(items), 158*4+5)
	}
	ids := map[string]bool{}
	for _, item := range items {
		if ids[string(item.ID)] {
			t.Fatalf("duplicate item id %q", item.ID)
		}
		ids[string(item.ID)] = true
		if _, err := parseItem(item, env.a.cfg); err != nil {
			t.Fatalf("real-manifest item %q invalid: %v", item.ID, err)
		}
	}
	env11 := newTestEnv(t, m, 22631, ArchAMD64)
	items, err = env11.a.Compile(context.Background(), integration.Desired{OpenWith: true, ContextMenu: true})
	if err != nil {
		t.Fatalf("Compile real manifest Win11: %v", err)
	}
	if len(items) != 158*4+1+1 {
		t.Fatalf("real-manifest Win11 item count = %d, want %d", len(items), 158*4+2)
	}
}

func TestInspectScopeAndObsoleteItems(t *testing.T) {
	m := testManifest("7z")
	env := newTestEnv(t, m, 19045, ArchAMD64)
	// Foreign data that Inspect must never read or return.
	env.reg.putRaw(`Software\Classes\.7z`, "", szValue("Foreign.Default"))
	env.reg.putRaw(`Software\Classes\.7z\OpenWithProgids`, "Foreign.ProgID", RegistryValue{Type: RegistryNone})
	env.reg.putRaw(`Software\Microsoft\Windows\CurrentVersion\Explorer\FileExts\.7z\UserChoice`, "ProgId", szValue("Foreign.ProgID"))
	env.reg.putRaw(`Software\Classes\CLSID\{00000000-0000-4000-8000-000000000000}\InprocServer32`, "", szValue("C:\\foreign.dll"))
	env.reg.putRaw(`Software\Classes\*\shellex\ContextMenuHandlers\ForeignHandler`, "", szValue("{00000000-0000-4000-8000-000000000000}"))
	// Own OpenWith values for the current manifest extension and an obsolete
	// extension recorded only in the discovery index.
	for _, ext := range []string{"7z", "old"} {
		for _, item := range openWithTargetItems(env.a.cfg, ext) {
			rv, err := decodeRegValue(item.Value)
			if err != nil {
				t.Fatalf("decode target: %v", err)
			}
			key, name, _ := parseRegItemID(string(item.ID))
			env.reg.putRaw(key, name, rv)
		}
		// Discovery markers keep obsolete extensions discoverable even when
		// the index is missing, partial, or corrupt.
		env.reg.putRaw(markerValuesKey, ext, markerValue())
	}
	index, err := encodeIndexValue([]string{"7z", "old"})
	if err != nil {
		t.Fatalf("encode index: %v", err)
	}
	env.reg.putRaw(integrationKeyPath, indexExtensionsID, index)
	// Own context items + installed package.
	env.reg.putRaw(integrationKeyPath, policyValueName, szValue(`{"v":1,"manifestVersion":"`+m.ManifestVersion+`","language":"en","legacyExtras":false,"commandIDs":["archive.open"]}`))
	env.reg.putRaw(env.a.cfg.legacyInprocKey(), "", szValue(testInstallDir+`\shell\MyGoZipShell.dll`))
	env.proc.setRows(matchingRow(testPackageName, testPublisher, testPackageVersion, testInstallDir))

	snap, err := env.a.Inspect(context.Background())
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	counts := map[integration.Component]int{}
	for _, item := range snap.Items {
		counts[item.Component]++
		if strings.Contains(string(item.ID), indexExtensionsID) {
			t.Fatalf("discovery index must not be reported as an item: %q", item.ID)
		}
	}
	if counts[integration.ComponentOpenWith] != 8 {
		t.Fatalf("OpenWith items = %d, want 8 (7z + obsolete old)", counts[integration.ComponentOpenWith])
	}
	if counts[integration.ComponentContextMenu] != 3 {
		t.Fatalf("ContextMenu items = %d, want 3 (policy + inproc + package)", counts[integration.ComponentContextMenu])
	}
	// Every read must stay within self paths: no .ext default, no foreign
	// OpenWithProgids value, no UserChoice, no foreign CLSID/handler.
	for _, rd := range env.reg.readsSnapshot() {
		if rd.key == `Software\Classes\.7z` && rd.name == "" {
			t.Fatalf("Inspect read the forbidden .ext default: %+v", rd)
		}
		if rd.key == `Software\Classes\.7z\OpenWithProgids` && rd.name != progIDForExtension("7z") {
			t.Fatalf("Inspect read a foreign OpenWithProgids value: %+v", rd)
		}
		if strings.Contains(rd.key, "UserChoice") || strings.Contains(rd.key, "FileExts") {
			t.Fatalf("Inspect read UserChoice: %+v", rd)
		}
		if strings.Contains(rd.key, "Foreign") {
			t.Fatalf("Inspect read a foreign key: %+v", rd)
		}
	}
	// A corrupt index is preserved and not returned; markers remain
	// authoritative, so both manifest and obsolete extensions are discovered.
	env.reg.putRaw(integrationKeyPath, indexExtensionsID, szValue("corrupt"))
	snap, err = env.a.Inspect(context.Background())
	if err != nil {
		t.Fatalf("Inspect corrupt index: %v", err)
	}
	openCount := 0
	foundOld := false
	for _, item := range snap.Items {
		if item.Component == integration.ComponentOpenWith {
			openCount++
			if strings.Contains(string(item.ID), "old") {
				foundOld = true
			}
		}
	}
	if openCount != 8 || !foundOld {
		t.Fatalf("OpenWith items with corrupt index = %d, foundOld=%v; want 8 incl. obsolete old via markers", openCount, foundOld)
	}

	// Total metadata loss (corrupt index and no markers) with live own values
	// must fail closed instead of returning a partial snapshot.
	env.reg.deleteRaw(markerValuesKey, "7z")
	env.reg.deleteRaw(markerValuesKey, "old")
	if _, err := env.a.Inspect(context.Background()); !errors.Is(err, ErrObservation) {
		t.Fatalf("Inspect with lost markers = %v, want ErrObservation", err)
	}
}

func TestInspectPackageAmbiguityAndErrors(t *testing.T) {
	env := newTestEnv(t, testManifest(), 22631, ArchAMD64)
	// Two rows for the same identity are ambiguous and must fail closed.
	env.proc.setRows(
		matchingRow(testPackageName, testPublisher, testPackageVersion, testInstallDir),
		matchingRow(testPackageName, testPublisher, "1.2.3.5", testInstallDir),
	)
	if _, err := env.a.Inspect(context.Background()); err == nil || !errors.Is(err, ErrUnexpectedState) {
		t.Fatalf("ambiguous package Inspect error = %v", err)
	}
	// Query failure fails close.
	env.proc.setRows()
	env.proc.flags.queryFail = true
	if _, err := env.a.Inspect(context.Background()); err == nil {
		t.Fatal("failed package query must fail Inspect")
	}
	env.proc.flags.queryFail = false
	// Unexpected identity from the query is rejected.
	env.proc.runHook = func(ctx context.Context, cmd Command) (CommandResult, error) {
		return CommandResult{ExitCode: 0, Stdout: []byte(`[{"name":"Other.Package","publisher":"CN=Other","version":"1.0.0.0","architecture":"Neutral","installLocation":"C:\\\\Other","status":"Ok","signatureKind":"Developer","packageFullName":"Other_1.0.0.0_neutral__x"}]`)}, nil
	}
	if _, err := env.a.Inspect(context.Background()); err == nil {
		t.Fatal("unexpected package identity must fail Inspect")
	}
	// Malformed package row is rejected.
	env.proc.runHook = func(ctx context.Context, cmd Command) (CommandResult, error) {
		return CommandResult{ExitCode: 0, Stdout: []byte(`[{"name":"` + testPackageName + `","publisher":"` + testPublisher + `","version":"` + testPackageVersion + `","architecture":"Neutral","installLocation":"","status":"Ok","signatureKind":"Developer","packageFullName":"x"}]`)}, nil
	}
	if _, err := env.a.Inspect(context.Background()); err == nil {
		t.Fatal("malformed package row must fail Inspect")
	}
}

func TestNewValidation(t *testing.T) {
	valid := func() Options {
		o := baseOptions()
		o.Deps = Deps{Registry: newFakeRegistry(), Processes: newFakeProcesses(), Files: newFakeFiles(), System: &fakeSystem{build: 19045, arch: ArchAMD64}}
		return o
	}
	if _, err := New(valid()); err != nil {
		t.Fatalf("valid options rejected: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*Options)
	}{
		{"relative install dir", func(o *Options) { o.InstallDir = `MyGoZip` }},
		{"root install dir", func(o *Options) { o.InstallDir = `C:\` }},
		{"traversal install dir", func(o *Options) { o.InstallDir = `C:\Program Files\..\Evil` }},
		{"quote injection install dir", func(o *Options) { o.InstallDir = `C:\Evil" & calc` }},
		{"newline install dir", func(o *Options) { o.InstallDir = "C:\\Evil\nDir" }},
		{"reserved device install dir", func(o *Options) { o.InstallDir = `C:\CON` }},
		{"UNC install dir", func(o *Options) { o.InstallDir = `\\server\share\MyGoZip` }},
		{"trailing slash", func(o *Options) { o.InstallDir = `C:\Program Files\MyGoZip\` }},
		{"too long install dir", func(o *Options) { o.InstallDir = "C:\\" + strings.Repeat("a", 250) }},
		{"relative PowerShell", func(o *Options) { o.PowerShellExe = "powershell.exe" }},
		{"foreign PowerShell", func(o *Options) { o.PowerShellExe = `C:\Windows\System32\cmd.exe` }},
		{"PowerShell outside System32", func(o *Options) { o.PowerShellExe = `C:\Evil\System32\WindowsPowerShell\v1.0\powershell.exe` }},
		{"short app version", func(o *Options) { o.AppVersion = strings.Repeat("v", 129) }},
		{"nul app version", func(o *Options) { o.AppVersion = "1\x00" }},
		{"bad manifest version", func(o *Options) { o.Manifest.ManifestVersion = "sha256:abc" }},
		{"bad manifest clsid", func(o *Options) { o.Manifest.LegacyCLSID = "not-a-guid" }},
		{"duplicate extension", func(o *Options) { o.Manifest.ReadableExtensions = []string{"7z", "7z"} }},
		{"bad extension", func(o *Options) { o.Manifest.ReadableExtensions = []string{"../x"} }},
		{"empty extensions", func(o *Options) { o.Manifest.ReadableExtensions = nil }},
		{"bad package name", func(o *Options) { o.Package.IdentityName = "bad name" }},
		{"short package name", func(o *Options) { o.Package.IdentityName = "ab" }},
		{"bad publisher", func(o *Options) { o.Package.Publisher = "MyGoZip" }},
		{"publisher newline", func(o *Options) { o.Package.Publisher = "CN=Bad\nName" }},
		{"bad package version", func(o *Options) { o.Package.Version = "1.2.3" }},
		{"package version overflow", func(o *Options) { o.Package.Version = "65536.0.0.0" }},
		{"msix path outside install", func(o *Options) { o.Package.MSIXPath = `C:\Evil\MyGoZipShell.msix` }},
		{"external location mismatch", func(o *Options) { o.Package.ExternalLocation = `C:\Other` }},
		{"missing registry", func(o *Options) { o.Deps.Registry = nil }},
		{"missing processes", func(o *Options) { o.Deps.Processes = nil }},
		{"missing files", func(o *Options) { o.Deps.Files = nil }},
		{"missing system", func(o *Options) { o.Deps.System = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := valid()
			tc.mutate(&o)
			if _, err := New(o); err == nil || !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("New error = %v, want ErrInvalidConfig", err)
			}
		})
	}
	// Explicit fixed package path and matching external location are accepted.
	o := valid()
	o.Package.MSIXPath = testMSIXPath()
	o.Package.ExternalLocation = testInstallDir
	if _, err := New(o); err != nil {
		t.Fatalf("fixed package path config rejected: %v", err)
	}
	o.Package.Publisher = "CN=MyGoZip, O=MyGoZip Project, C=US"
	if _, err := New(o); err != nil {
		t.Fatalf("distinguished-name publisher rejected: %v", err)
	}
	_ = json.Valid
}
