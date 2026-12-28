package integrationwin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mygozip/internal/integration"
)

func newAdapterWith(t *testing.T, env *testEnv, manifest GeneratedManifest, pkg PackageConfig) *Adapter {
	t.Helper()
	opts := baseOptions()
	opts.Manifest = manifest
	opts.Package = pkg
	opts.Deps = Deps{Registry: env.reg, Processes: env.proc, Files: env.files, System: env.sys}
	a, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return a
}

func newManagerFor(t *testing.T, a integration.Adapter, stateDir string) *integration.Manager {
	t.Helper()
	m, err := integration.New(a, integration.Options{StateDir: stateDir, AppVersion: testAppVersion})
	if err != nil {
		t.Fatalf("integration.New: %v", err)
	}
	return m
}

func preloadForeign(env *testEnv) {
	env.reg.putRaw(`Software\Classes\.7z`, "", szValue("Foreign Default"))
	env.reg.putRaw(`Software\Classes\.7z\OpenWithProgids`, "Foreign.ProgID", RegistryValue{Type: RegistryNone})
	env.reg.putRaw(`Software\Microsoft\Windows\CurrentVersion\Explorer\FileExts\.7z\UserChoice`, "ProgId", szValue("Foreign.ProgID"))
	env.reg.putRaw(`Software\Classes\*\shellex\ContextMenuHandlers\Foreign`, "", szValue("{00000000-0000-4000-8000-000000000000}"))
	env.reg.putRaw(`Software\Classes\Directory\shellex\ContextMenuHandlers\ForeignDir`, "", szValue("{00000000-0000-4000-8000-000000000001}"))
	env.reg.putRaw(progIDKey("7z"), "ForeignValue", szValue("keep"))
	env.reg.putRaw(integrationKeyPath, "ForeignValue", szValue("keep"))
}

func checkForeignPreserved(t *testing.T, env *testEnv) {
	t.Helper()
	if got, ok := env.reg.getRaw(`Software\Classes\.7z`, ""); !ok || encodeRegValue(got) != encodeRegValue(szValue("Foreign Default")) {
		t.Fatal("foreign .ext default changed or deleted")
	}
	if _, ok := env.reg.getRaw(`Software\Classes\.7z\OpenWithProgids`, "Foreign.ProgID"); !ok {
		t.Fatal("foreign OpenWithProgids value deleted")
	}
	if got, ok := env.reg.getRaw(`Software\Microsoft\Windows\CurrentVersion\Explorer\FileExts\.7z\UserChoice`, "ProgId"); !ok || encodeRegValue(got) != encodeRegValue(szValue("Foreign.ProgID")) {
		t.Fatal("UserChoice changed or deleted")
	}
	if _, ok := env.reg.getRaw(`Software\Classes\*\shellex\ContextMenuHandlers\Foreign`, ""); !ok {
		t.Fatal("foreign file context handler deleted")
	}
	if _, ok := env.reg.getRaw(`Software\Classes\Directory\shellex\ContextMenuHandlers\ForeignDir`, ""); !ok {
		t.Fatal("foreign directory context handler deleted")
	}
	if _, ok := env.reg.getRaw(progIDKey("7z"), "ForeignValue"); !ok {
		t.Fatal("foreign value inside own ProgID key deleted")
	}
	if _, ok := env.reg.getRaw(integrationKeyPath, "ForeignValue"); !ok {
		t.Fatal("foreign value inside integration key deleted")
	}
}

func allowedMutationTarget(key, name string, cfg *config) bool {
	switch {
	case key == markerValuesKey:
		return validExtension(name)
	case key == integrationKeyPath:
		return name == policyValueName || name == indexExtensionsID
	case key == cfg.legacyInprocKey():
		return name == "" || name == "ThreadingModel"
	case key == cfg.handlerFileKey() || key == cfg.handlerDirKey():
		return name == ""
	case strings.HasPrefix(key, classesKeyPrefix+progIDPrefix):
		parts := strings.Split(strings.TrimPrefix(key, classesKeyPrefix+progIDPrefix), `\`)
		switch {
		case len(parts) == 1 && validExtension(parts[0]):
			return name == ""
		case len(parts) == 2 && validExtension(parts[0]) && parts[1] == "DefaultIcon":
			return name == ""
		case len(parts) == 4 && validExtension(parts[0]) && parts[1] == "shell" && parts[2] == "open" && parts[3] == "command":
			return name == ""
		}
		return false
	case strings.HasPrefix(key, classesKeyPrefix+"."):
		parts := strings.Split(strings.TrimPrefix(key, classesKeyPrefix+"."), `\`)
		return len(parts) == 2 && validExtension(parts[0]) && parts[1] == "OpenWithProgids" && name == progIDForExtension(parts[0])
	}
	return false
}

func allowedPruneKey(key string, cfg *config) bool {
	if key == integrationKeyPath || key == markerValuesKey || key == cfg.legacyCLSIDKey() || key == cfg.legacyInprocKey() || key == cfg.handlerFileKey() || key == cfg.handlerDirKey() {
		return true
	}
	if strings.HasPrefix(key, classesKeyPrefix+progIDPrefix) {
		rest := strings.TrimPrefix(key, classesKeyPrefix+progIDPrefix)
		parts := strings.Split(rest, `\`)
		if len(parts) == 1 && validExtension(parts[0]) {
			return true
		}
		if len(parts) == 2 && validExtension(parts[0]) && parts[1] == "DefaultIcon" {
			return true
		}
		if len(parts) == 2 && validExtension(parts[0]) && parts[1] == "shell" {
			return true
		}
		if len(parts) == 3 && validExtension(parts[0]) && parts[1] == "shell" && parts[2] == "open" {
			return true
		}
		if len(parts) == 4 && validExtension(parts[0]) && parts[1] == "shell" && parts[2] == "open" && parts[3] == "command" {
			return true
		}
	}
	return false
}

func checkAllMutationTargetsOwn(t *testing.T, env *testEnv) {
	t.Helper()
	for _, op := range env.reg.opsSnapshot() {
		switch op.op {
		case "set", "delete":
			if !allowedMutationTarget(op.key, op.name, env.a.cfg) {
				t.Fatalf("mutation targeted a non-self path: %+v", op)
			}
		case "prune":
			if !allowedPruneKey(op.key, env.a.cfg) {
				t.Fatalf("prune targeted a non-self or shared key: %+v", op)
			}
		}
	}
}

func TestManagerWin10ApplyNoopDisableCleanup(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z", "zip"), 19045, ArchAMD64)
	preloadForeign(env)
	stateDir := filepath.Join(t.TempDir(), "state")
	mgr := newManagerFor(t, env.a, stateDir)

	// Inspect and Plan are pure reads: no state dir, no registry writes.
	st, err := mgr.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if st.Platform != PlatformName || st.Enabled || st.Supported != true {
		t.Fatalf("initial state = %+v", st)
	}
	desired := integration.Desired{OpenWith: true, ContextMenu: true}
	plan, err := mgr.Plan(ctx, desired)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plan.Blockers) != 0 {
		t.Fatalf("unexpected blockers: %+v", plan.Blockers)
	}
	if len(plan.Steps) != 2*4+1+4 {
		t.Fatalf("plan steps = %d, want 13", len(plan.Steps))
	}
	if _, err := os.Stat(stateDir); !os.IsNotExist(err) {
		t.Fatalf("Inspect/Plan created state dir: %v", err)
	}
	if len(env.reg.opsSnapshot()) != 0 {
		t.Fatal("Inspect/Plan wrote to the registry")
	}

	res, err := mgr.Apply(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
	if err != nil || !res.Complete {
		t.Fatalf("Apply: complete=%v err=%v", res.Complete, err)
	}
	checkAllMutationTargetsOwn(t, env)
	checkForeignPreserved(t, env)
	st, err = mgr.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect after apply: %v", err)
	}
	if !st.Enabled || st.OpenWith.Status != integration.StatusApplied || st.ContextMenu.Status != integration.StatusApplied {
		t.Fatalf("state after apply = %+v", st)
	}
	// Policy value is canonical and matches the core resolver.
	prv, ok := env.reg.getRaw(integrationKeyPath, policyValueName)
	if !ok || prv.Type != RegistrySZ {
		t.Fatalf("policy value missing/type: %+v ok=%v", prv, ok)
	}
	policyText, err := decodeCanonicalSZ(prv.Data)
	if err != nil {
		t.Fatalf("policy decode: %v", err)
	}
	policy, err := integration.ParsePolicy([]byte(policyText))
	if err != nil {
		t.Fatalf("policy parse: %v", err)
	}
	wantPolicy, err := integration.ResolvePolicy(desired, testManifest().ManifestVersion)
	if err != nil || policy.ManifestVersion != wantPolicy.ManifestVersion || strings.Join(policy.CommandIDs, ",") != strings.Join(wantPolicy.CommandIDs, ",") {
		t.Fatalf("policy = %+v, want %+v (err=%v)", policy, wantPolicy, err)
	}
	// Legacy COM values.
	if got, ok := env.reg.getRaw(env.a.cfg.legacyInprocKey(), ""); !ok || !bytesEqualRV(got, szValue(env.a.cfg.shellDLLPath)) {
		t.Fatal("InprocServer32 default wrong")
	}
	if got, ok := env.reg.getRaw(env.a.cfg.legacyInprocKey(), "ThreadingModel"); !ok || !bytesEqualRV(got, szValue("Apartment")) {
		t.Fatal("ThreadingModel wrong")
	}
	if got, ok := env.reg.getRaw(env.a.cfg.handlerFileKey(), ""); !ok || !bytesEqualRV(got, szValue("{"+testLegacyCLSID+"}")) {
		t.Fatal("file handler default wrong")
	}
	if got, ok := env.reg.getRaw(env.a.cfg.handlerDirKey(), ""); !ok || !bytesEqualRV(got, szValue("{"+testLegacyCLSID+"}")) {
		t.Fatal("directory handler default wrong")
	}
	// Registry writes never touch .ext defaults or UserChoice.
	for _, op := range env.reg.opsSnapshot() {
		if op.op == "set" || op.op == "delete" {
			if strings.Contains(op.key, "UserChoice") || strings.Contains(op.key, "FileExts") {
				t.Fatalf("wrote a forbidden path: %+v", op)
			}
		}
	}
	// Second Plan is a no-op and second Apply writes nothing.
	beforeOps := len(env.reg.opsSnapshot())
	plan2, err := mgr.Plan(ctx, desired)
	if err != nil {
		t.Fatalf("Plan2: %v", err)
	}
	if len(plan2.Steps) != 0 {
		t.Fatalf("no-op plan has %d steps", len(plan2.Steps))
	}
	res2, err := mgr.Apply(ctx, plan2, integration.Confirmation{Explicit: true, PlanDigest: plan2.Digest})
	if err != nil || !res2.Complete {
		t.Fatalf("no-op Apply: complete=%v err=%v", res2.Complete, err)
	}
	if len(env.reg.opsSnapshot()) != beforeOps {
		t.Fatal("no-op apply wrote to the registry")
	}

	// Disable both components: only owned items are removed; shared parents,
	// foreign values, defaults and UserChoice are preserved.
	disable := integration.Desired{}
	plan3, err := mgr.Plan(ctx, disable)
	if err != nil {
		t.Fatalf("Plan disable: %v", err)
	}
	if len(plan3.Steps) != 13 {
		t.Fatalf("disable plan steps = %d, want 13", len(plan3.Steps))
	}
	res3, err := mgr.Apply(ctx, plan3, integration.Confirmation{Explicit: true, PlanDigest: plan3.Digest})
	if err != nil || !res3.Complete {
		t.Fatalf("disable Apply: complete=%v err=%v", res3.Complete, err)
	}
	checkForeignPreserved(t, env)
	checkAllMutationTargetsOwn(t, env)
	// Own values are gone and the index is gone.
	for _, item := range append(openWithTargetItems(env.a.cfg, "7z"), openWithTargetItems(env.a.cfg, "zip")...) {
		key, name, _ := parseRegItemID(string(item.ID))
		if _, ok := env.reg.getRaw(key, name); ok {
			t.Fatalf("owned OpenWith value remains: %s", item.ID)
		}
	}
	if _, ok := env.reg.getRaw(integrationKeyPath, policyValueName); ok {
		t.Fatal("policy remains after disable")
	}
	if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
		t.Fatal("index remains after disable")
	}
	for _, key := range []struct{ key, name string }{
		{env.a.cfg.legacyInprocKey(), ""}, {env.a.cfg.legacyInprocKey(), "ThreadingModel"},
		{env.a.cfg.handlerFileKey(), ""}, {env.a.cfg.handlerDirKey(), ""},
	} {
		if _, ok := env.reg.getRaw(key.key, key.name); ok {
			t.Fatalf("legacy value remains: %+v", key)
		}
	}
	// Index delete happens after all OpenWith deletes.
	ops := env.reg.opsSnapshot()
	indexDel, lastOpenWithDel := -1, -1
	for i, op := range ops {
		if op.op != "delete" {
			continue
		}
		if op.key == integrationKeyPath && op.name == indexExtensionsID {
			indexDel = i
		}
		if strings.HasPrefix(op.key, classesKeyPrefix+progIDPrefix) || strings.HasPrefix(op.key, classesKeyPrefix+".") {
			lastOpenWithDel = i
		}
	}
	if indexDel < 0 || lastOpenWithDel < 0 || indexDel < lastOpenWithDel {
		t.Fatalf("index delete order: index=%d lastValue=%d", indexDel, lastOpenWithDel)
	}
	st, err = mgr.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect after disable: %v", err)
	}
	if st.Enabled || st.OpenWith.Status != integration.StatusOff || st.ContextMenu.Status != integration.StatusOff {
		t.Fatalf("state after disable = %+v", st)
	}

	// Re-enable, then cleanup through PlanCleanup/Cleanup removes owned values.
	plan4, err := mgr.Plan(ctx, desired)
	if err != nil {
		t.Fatalf("Plan re-enable: %v", err)
	}
	if _, err := mgr.Apply(ctx, plan4, integration.Confirmation{Explicit: true, PlanDigest: plan4.Digest}); err != nil {
		t.Fatalf("Apply re-enable: %v", err)
	}
	cleanupPlan, err := mgr.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	if len(cleanupPlan.Steps) != 13 {
		t.Fatalf("cleanup steps = %d, want 13", len(cleanupPlan.Steps))
	}
	cleanRes, err := mgr.Cleanup(ctx, cleanupPlan, integration.Confirmation{Explicit: true, PlanDigest: cleanupPlan.Digest})
	if err != nil || !cleanRes.Complete {
		t.Fatalf("Cleanup: complete=%v err=%v", cleanRes.Complete, err)
	}
	checkForeignPreserved(t, env)
	if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
		t.Fatal("index remains after cleanup")
	}
	if _, ok := env.reg.getRaw(integrationKeyPath, policyValueName); ok {
		t.Fatal("policy remains after cleanup")
	}
}

func bytesEqualRV(a, b RegistryValue) bool {
	return a.Type == b.Type && string(a.Data) == string(b.Data)
}

func TestManagerWin11ModernApplyAndUntrustedBlock(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z", "zip"), 22631, ArchARM64)
	preloadForeign(env)
	stateDir := filepath.Join(t.TempDir(), "state")
	mgr := newManagerFor(t, env.a, stateDir)
	desired := integration.Desired{OpenWith: true, ContextMenu: true}
	plan, err := mgr.Plan(ctx, desired)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plan.Blockers) != 0 || len(plan.Steps) != 8+2 {
		t.Fatalf("Win11 plan: blockers=%+v steps=%d", plan.Blockers, len(plan.Steps))
	}
	res, err := mgr.Apply(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
	if err != nil || !res.Complete {
		t.Fatalf("Apply: complete=%v err=%v", res.Complete, err)
	}
	checkAllMutationTargetsOwn(t, env)
	if rows := env.proc.rowsSnapshot(); len(rows) != 1 || rows[0].Version != testPackageVersion || !strings.EqualFold(rows[0].Publisher, testPublisher) || !windowsPathsEqual(rows[0].InstallLocation, testInstallDir) {
		t.Fatalf("package rows = %+v", rows)
	}
	for _, key := range []string{env.a.cfg.legacyInprocKey(), env.a.cfg.handlerFileKey(), env.a.cfg.handlerDirKey()} {
		for _, name := range []string{"", "ThreadingModel"} {
			if v, ok := env.reg.getRaw(key, name); ok {
				t.Fatalf("Win11 modern wrote legacy COM value %s|%s = %+v", key, name, v)
			}
		}
	}
	// Signature becomes untrusted after apply: cleanup must still remove the
	// owned package/policy (blocked components remain cleanable). A fresh
	// Apply plan for ContextMenu must be blocked, not fall back to legacy.
	env.proc.sig.Status = "NotTrusted"
	blockedPlan, err := mgr.Plan(ctx, desired)
	if err != nil {
		t.Fatalf("Plan with untrusted signature: %v", err)
	}
	hasBlocked := false
	for _, b := range blockedPlan.Blockers {
		if b.Code == integration.CodeComponentBlocked && b.Component == integration.ComponentContextMenu {
			hasBlocked = true
		}
	}
	if !hasBlocked {
		t.Fatalf("expected componentBlocked blocker, got %+v", blockedPlan.Blockers)
	}
	for _, step := range blockedPlan.Steps {
		if step.Item.Component == integration.ComponentContextMenu {
			t.Fatalf("blocked ContextMenu produced a step: %+v", step)
		}
	}
	cleanupPlan, err := mgr.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup untrusted: %v", err)
	}
	if len(cleanupPlan.Steps) != 10 {
		t.Fatalf("cleanup steps under block = %d, want 10", len(cleanupPlan.Steps))
	}
	cleanRes, err := mgr.Cleanup(ctx, cleanupPlan, integration.Confirmation{Explicit: true, PlanDigest: cleanupPlan.Digest})
	if err != nil || !cleanRes.Complete {
		t.Fatalf("Cleanup untrusted: complete=%v err=%v", cleanRes.Complete, err)
	}
	if len(env.proc.rowsSnapshot()) != 0 {
		t.Fatalf("package not removed by cleanup: %+v", env.proc.rowsSnapshot())
	}
	checkForeignPreserved(t, env)
}

func TestManagerWin11UnsignedBlocksDeployThenTrustedCompletes(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z"), 22631, ArchAMD64)
	env.proc.sig.Status = "NotSigned"
	stateDir := filepath.Join(t.TempDir(), "state")
	mgr := newManagerFor(t, env.a, stateDir)
	desired := integration.Desired{OpenWith: true, ContextMenu: true}
	plan, err := mgr.Plan(ctx, desired)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plan.Steps) != 4 {
		t.Fatalf("untrusted plan steps = %d, want 4 OpenWith steps", len(plan.Steps))
	}
	blocked := false
	for _, b := range plan.Blockers {
		if b.Code == integration.CodeComponentBlocked && b.Component == integration.ComponentContextMenu {
			blocked = true
		}
	}
	if !blocked {
		t.Fatalf("missing contextMenu blocker: %+v", plan.Blockers)
	}
	res, err := mgr.Apply(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
	if err == nil || res.Complete {
		t.Fatalf("unsigned apply must be incomplete: complete=%v err=%v", res.Complete, err)
	}
	if len(env.proc.rowsSnapshot()) != 0 {
		t.Fatal("unsigned apply registered a package")
	}
	if _, ok := env.reg.getRaw(integrationKeyPath, policyValueName); ok {
		t.Fatal("unsigned apply wrote the policy")
	}
	// OpenWith still applied and owned.
	st, err := mgr.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if st.OpenWith.Status != integration.StatusApplied || st.ContextMenu.Status != integration.StatusBlocked || !st.Enabled {
		t.Fatalf("state = %+v", st)
	}
	// Once the artifact is trusted again, only the context items are created.
	env.proc.sig.Status = "Valid"
	plan2, err := mgr.Plan(ctx, desired)
	if err != nil {
		t.Fatalf("Plan trusted: %v", err)
	}
	if len(plan2.Steps) != 2 || len(plan2.Blockers) != 0 {
		t.Fatalf("trusted plan steps=%d blockers=%+v", len(plan2.Steps), plan2.Blockers)
	}
	res2, err := mgr.Apply(ctx, plan2, integration.Confirmation{Explicit: true, PlanDigest: plan2.Digest})
	if err != nil || !res2.Complete {
		t.Fatalf("trusted apply: complete=%v err=%v", res2.Complete, err)
	}
	if len(env.proc.rowsSnapshot()) != 1 {
		t.Fatalf("rows after trusted apply = %+v", env.proc.rowsSnapshot())
	}
}

func TestManagerObsoleteOwnedItemsNeedsReapplyAndCleanup(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z", "zip"), 19045, ArchAMD64)
	preloadForeign(env)
	stateDir := filepath.Join(t.TempDir(), "state")
	mgrA := newManagerFor(t, env.a, stateDir)
	desired := integration.Desired{OpenWith: true}
	planA, err := mgrA.Plan(ctx, desired)
	if err != nil {
		t.Fatalf("Plan A: %v", err)
	}
	if _, err := mgrA.Apply(ctx, planA, integration.Confirmation{Explicit: true, PlanDigest: planA.Digest}); err != nil {
		t.Fatalf("Apply A: %v", err)
	}
	idxBefore, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID)
	if !ok {
		t.Fatal("index missing after A")
	}

	// New manifest removes the "zip" extension; manifestVersion changes.
	manifestB := testManifest("7z")
	manifestB.ManifestVersion = "sha256:" + strings.Repeat("b2", 32)
	adapterB := newAdapterWith(t, env, manifestB, testPackageConfig())
	mgrB := newManagerFor(t, adapterB, stateDir)
	st, err := mgrB.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect B: %v", err)
	}
	if !st.OpenWith.NeedsReapply || st.OpenWith.Status != integration.StatusNeedsReapply {
		t.Fatalf("state B ahead of reapply = %+v", st.OpenWith)
	}
	hasManifestReason := false
	for _, r := range st.OpenWith.Reasons {
		if r.Code == integration.CodeManifestChanged {
			hasManifestReason = true
		}
	}
	if !hasManifestReason {
		t.Fatalf("missing manifestChanged reason: %+v", st.OpenWith.Reasons)
	}
	// Obsolete zip items are still discovered through the own index.
	snap, err := adapterB.Inspect(ctx)
	if err != nil {
		t.Fatalf("adapterB Inspect: %v", err)
	}
	zipItems := 0
	for _, item := range snap.Items {
		if strings.Contains(string(item.ID), "app.zip") || strings.Contains(string(item.ID), ".zip") {
			zipItems++
		}
	}
	if zipItems != 4 {
		t.Fatalf("obsolete zip items discovered = %d, want 4", zipItems)
	}
	// Re-apply B deletes obsolete owned zip values without dropping the index.
	planB, err := mgrB.Plan(ctx, desired)
	if err != nil {
		t.Fatalf("Plan B: %v", err)
	}
	if len(planB.Steps) != 4 {
		t.Fatalf("Plan B steps = %d, want 4 obsolete deletes", len(planB.Steps))
	}
	for _, step := range planB.Steps {
		if step.Op != integration.StepDelete {
			t.Fatalf("Plan B step = %+v, want delete", step)
		}
	}
	resB, err := mgrB.Apply(ctx, planB, integration.Confirmation{Explicit: true, PlanDigest: planB.Digest})
	if err != nil || !resB.Complete {
		t.Fatalf("Apply B: complete=%v err=%v", resB.Complete, err)
	}
	idxAfter, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID)
	if !ok {
		t.Fatal("index removed before cleanup while 7z values remain")
	}
	if !bytesEqualRV(idxBefore, idxAfter) {
		t.Fatal("index should remain append-only through re-apply")
	}
	snap, err = adapterB.Inspect(ctx)
	if err != nil {
		t.Fatalf("adapterB Inspect after apply: %v", err)
	}
	for _, item := range snap.Items {
		if strings.Contains(string(item.ID), "app.zip") || strings.Contains(string(item.ID), ".zip") {
			t.Fatalf("obsolete item still reported after re-apply: %q", item.ID)
		}
	}
	st, err = mgrB.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect after apply B: %v", err)
	}
	if st.OpenWith.Status != integration.StatusApplied || st.OpenWith.NeedsReapply {
		t.Fatalf("state after apply B = %+v", st.OpenWith)
	}
	// Cleanup removes 7z values and then the index.
	cleanupPlan, err := mgrB.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup B: %v", err)
	}
	cleanRes, err := mgrB.Cleanup(ctx, cleanupPlan, integration.Confirmation{Explicit: true, PlanDigest: cleanupPlan.Digest})
	if err != nil || !cleanRes.Complete {
		t.Fatalf("Cleanup B: complete=%v err=%v", cleanRes.Complete, err)
	}
	if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
		t.Fatal("index remains after cleanup B")
	}
	checkForeignPreserved(t, env)
}

func TestManagerObsoleteDeleteFailureRestartRetry(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z", "zip"), 19045, ArchAMD64)
	stateDir := filepath.Join(t.TempDir(), "state")
	mgrA := newManagerFor(t, env.a, stateDir)
	desired := integration.Desired{OpenWith: true}
	planA, _ := mgrA.Plan(ctx, desired)
	if _, err := mgrA.Apply(ctx, planA, integration.Confirmation{Explicit: true, PlanDigest: planA.Digest}); err != nil {
		t.Fatalf("Apply A: %v", err)
	}
	manifestB := testManifest("7z")
	manifestB.ManifestVersion = "sha256:" + strings.Repeat("b2", 32)
	adapterB := newAdapterWith(t, env, manifestB, testPackageConfig())
	mgrB := newManagerFor(t, adapterB, stateDir)
	// Fail the first obsolete delete (the delete path of a zip item).
	failed := false
	env.reg.beforeDelete = func(_ context.Context, r *fakeRegistry, key, name string) error {
		if !failed && strings.Contains(key, "app.zip") && name == "" {
			failed = true
			return errors.New("delete failed once")
		}
		return nil
	}
	planB, err := mgrB.Plan(ctx, desired)
	if err != nil {
		t.Fatalf("Plan B: %v", err)
	}
	res, err := mgrB.Apply(ctx, planB, integration.Confirmation{Explicit: true, PlanDigest: planB.Digest})
	if err == nil || res.Complete {
		t.Fatalf("partial obsolete delete must fail: complete=%v err=%v", res.Complete, err)
	}
	// Some zip values remain and must still be discovered through the index
	// even though the current manifest no longer contains zip.
	snap, err := adapterB.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect after partial delete: %v", err)
	}
	remaining := 0
	for _, item := range snap.Items {
		if strings.Contains(string(item.ID), "app.zip") || strings.Contains(string(item.ID), ".zip") {
			remaining++
		}
	}
	if remaining == 0 {
		t.Fatal("remaining obsolete zip items are no longer discoverable")
	}
	if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); !ok {
		t.Fatal("index dropped while obsolete zip values remain")
	}
	// Restart: new adapter/manager over the same state dir and registry.
	adapterB2 := newAdapterWith(t, env, manifestB, testPackageConfig())
	mgrRestart := newManagerFor(t, adapterB2, stateDir)
	env.reg.beforeDelete = nil
	planRetry, err := mgrRestart.Plan(ctx, desired)
	if err != nil {
		t.Fatalf("Plan retry: %v", err)
	}
	if len(planRetry.Steps) != remaining {
		t.Fatalf("retry steps = %d, want %d remaining obsolete items", len(planRetry.Steps), remaining)
	}
	resRetry, err := mgrRestart.Apply(ctx, planRetry, integration.Confirmation{Explicit: true, PlanDigest: planRetry.Digest})
	if err != nil || !resRetry.Complete {
		t.Fatalf("retry Apply: complete=%v err=%v", resRetry.Complete, err)
	}
}

func TestManagerMidApplyFailureRollsBack(t *testing.T) {
	ctx := context.Background()
	t.Run("openwith failure rollback", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z", "zip"), 19045, ArchAMD64)
		preloadForeign(env)
		stateDir := filepath.Join(t.TempDir(), "state")
		mgr := newManagerFor(t, env.a, stateDir)
		failed := false
		env.reg.beforeSet = func(_ context.Context, r *fakeRegistry, key, name string, v RegistryValue) error {
			if !failed && strings.HasPrefix(key, classesKeyPrefix+progIDPrefix) {
				failed = true
				return errors.New("injected write failure")
			}
			return nil
		}
		plan, err := mgr.Plan(ctx, integration.Desired{OpenWith: true, ContextMenu: true})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		res, err := mgr.Apply(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
		if err == nil || res.Complete {
			t.Fatalf("injected failure must fail apply: complete=%v err=%v", res.Complete, err)
		}
		checkForeignPreserved(t, env)
		// All created own values are rolled back and no index remains.
		for _, ext := range []string{"7z", "zip"} {
			for _, spec := range openWithSpecs(ext) {
				if _, ok := env.reg.getRaw(spec.key, spec.valueName); ok {
					t.Fatalf("rolled-back value remains: %s|%s", spec.key, spec.valueName)
				}
			}
		}
		if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
			t.Fatal("index remains after rollback")
		}
		if _, ok := env.reg.getRaw(integrationKeyPath, policyValueName); ok {
			t.Fatal("policy remains after rollback")
		}
		st, err := mgr.Inspect(ctx)
		if err != nil {
			t.Fatalf("Inspect after rollback: %v", err)
		}
		if st.Enabled {
			t.Fatalf("state enabled after failed apply: %+v", st)
		}
		// Retry succeeds.
		env.reg.beforeSet = nil
		plan2, err := mgr.Plan(ctx, integration.Desired{OpenWith: true, ContextMenu: true})
		if err != nil {
			t.Fatalf("Plan retry: %v", err)
		}
		res2, err := mgr.Apply(ctx, plan2, integration.Confirmation{Explicit: true, PlanDigest: plan2.Digest})
		if err != nil || !res2.Complete {
			t.Fatalf("retry apply: complete=%v err=%v", res2.Complete, err)
		}
	})
	t.Run("index write failure writes no values", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
		stateDir := filepath.Join(t.TempDir(), "state")
		mgr := newManagerFor(t, env.a, stateDir)
		env.reg.beforeSet = func(_ context.Context, r *fakeRegistry, key, name string, v RegistryValue) error {
			if key == integrationKeyPath && name == indexExtensionsID {
				return errors.New("index write failure")
			}
			return nil
		}
		plan, _ := mgr.Plan(ctx, integration.Desired{OpenWith: true})
		res, err := mgr.Apply(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
		if err == nil || res.Complete {
			t.Fatalf("index failure must fail apply: complete=%v err=%v", res.Complete, err)
		}
		for _, spec := range openWithSpecs("7z") {
			if _, ok := env.reg.getRaw(spec.key, spec.valueName); ok {
				t.Fatalf("value written despite index failure: %s|%s", spec.key, spec.valueName)
			}
		}
	})
	t.Run("package add failure rolls back earlier steps", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 22631, ArchAMD64)
		stateDir := filepath.Join(t.TempDir(), "state")
		mgr := newManagerFor(t, env.a, stateDir)
		env.proc.flags.addFail = true
		plan, _ := mgr.Plan(ctx, integration.Desired{OpenWith: true, ContextMenu: true})
		res, err := mgr.Apply(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
		if err == nil || res.Complete {
			t.Fatalf("package add failure must fail apply: complete=%v err=%v", res.Complete, err)
		}
		if len(env.proc.rowsSnapshot()) != 0 {
			t.Fatal("package registered despite failed add")
		}
		for _, spec := range openWithSpecs("7z") {
			if _, ok := env.reg.getRaw(spec.key, spec.valueName); ok {
				t.Fatalf("openwith value not rolled back after package failure: %s|%s", spec.key, spec.valueName)
			}
		}
		if _, ok := env.reg.getRaw(integrationKeyPath, policyValueName); ok {
			t.Fatal("policy not rolled back after package failure")
		}
		if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
			t.Fatal("index not rolled back after package failure")
		}
		env.proc.flags.addFail = false
		plan2, _ := mgr.Plan(ctx, integration.Desired{OpenWith: true, ContextMenu: true})
		res2, err := mgr.Apply(ctx, plan2, integration.Confirmation{Explicit: true, PlanDigest: plan2.Digest})
		if err != nil || !res2.Complete {
			t.Fatalf("retry after add failure: complete=%v err=%v", res2.Complete, err)
		}
	})
}

func TestManagerPartialMutationRecovery(t *testing.T) {
	ctx := context.Background()
	t.Run("write then error is compensated by core", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
		preloadForeign(env)
		stateDir := filepath.Join(t.TempDir(), "state")
		mgr := newManagerFor(t, env.a, stateDir)
		failed := false
		env.reg.beforeSet = func(_ context.Context, r *fakeRegistry, key, name string, v RegistryValue) error {
			if !failed && strings.HasPrefix(key, classesKeyPrefix+progIDPrefix) && name == "" && strings.HasSuffix(key, "shell\\open\\command") {
				failed = true
				r.putRaw(key, name, v)
				return errors.New("write reported failure after applying")
			}
			return nil
		}
		plan, _ := mgr.Plan(ctx, integration.Desired{OpenWith: true})
		res, err := mgr.Apply(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
		if err == nil || res.Complete {
			t.Fatalf("failed mutation must not complete: complete=%v err=%v", res.Complete, err)
		}
		// The adapter attested the exact observed self item; core compensated
		// it and rolled back earlier steps.
		for _, spec := range openWithSpecs("7z") {
			if _, ok := env.reg.getRaw(spec.key, spec.valueName); ok {
				t.Fatalf("residual value remains after compensation: %s|%s", spec.key, spec.valueName)
			}
		}
		if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
			t.Fatal("index remains after compensation")
		}
		checkForeignPreserved(t, env)
		st, err := mgr.Inspect(ctx)
		if err != nil {
			t.Fatalf("Inspect: %v", err)
		}
		if st.Enabled {
			t.Fatalf("state enabled after failed partial mutation: %+v", st)
		}
	})
	t.Run("third party left by failed mutation is preserved and not claimed", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
		preloadForeign(env)
		stateDir := filepath.Join(t.TempDir(), "state")
		mgr := newManagerFor(t, env.a, stateDir)
		third := szValue(`C:\ThirdParty\cmd.exe`)
		failed := false
		env.reg.beforeSet = func(_ context.Context, r *fakeRegistry, key, name string, v RegistryValue) error {
			if !failed && strings.HasSuffix(key, "shell\\open\\command") && name == "" {
				failed = true
				r.putRaw(key, name, third)
				return errors.New("write failed; unknown residual")
			}
			return nil
		}
		plan, _ := mgr.Plan(ctx, integration.Desired{OpenWith: true})
		res, err := mgr.Apply(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
		if err == nil || res.Complete {
			t.Fatalf("unknown residual must not complete: complete=%v err=%v", res.Complete, err)
		}
		if got, ok := env.reg.getRaw(progIDCommandKey("7z"), ""); !ok || !bytesEqualRV(got, third) {
			t.Fatal("third-party value was overwritten or deleted")
		}
		// No ownership claim for the third-party value: Plan cleanup must not
		// delete it and Inspect must not report it as owned/enabled.
		cleanPlan, err := mgr.PlanCleanup(ctx)
		if err != nil {
			t.Fatalf("PlanCleanup: %v", err)
		}
		for _, step := range cleanPlan.Steps {
			if step.Item.ID == integration.ItemID(regItemID(progIDCommandKey("7z"), "")) {
				t.Fatalf("cleanup planned to delete third-party value: %+v", step)
			}
		}
		st, err := mgr.Inspect(ctx)
		if err != nil {
			t.Fatalf("Inspect: %v", err)
		}
		if st.Enabled {
			t.Fatalf("third-party residual made OpenWith look enabled: %+v", st)
		}
		// A later apply sees the unowned value as a blocker and preserves it.
		plan2, err := mgr.Plan(ctx, integration.Desired{OpenWith: true})
		if err != nil {
			t.Fatalf("Plan2: %v", err)
		}
		unowned := false
		for _, b := range plan2.Blockers {
			if b.Code == integration.CodeUnownedItem {
				unowned = true
			}
		}
		if !unowned {
			t.Fatalf("expected unownedItem blocker for third-party value: %+v", plan2.Blockers)
		}
		res2, err := mgr.Apply(ctx, plan2, integration.Confirmation{Explicit: true, PlanDigest: plan2.Digest})
		if err == nil || res2.Complete {
			t.Fatalf("apply with unowned collision must be incomplete: complete=%v err=%v", res2.Complete, err)
		}
		if got, ok := env.reg.getRaw(progIDCommandKey("7z"), ""); !ok || !bytesEqualRV(got, third) {
			t.Fatal("third-party value was stolen by a later apply")
		}
	})
	t.Run("package add failure after registration is compensated", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 22631, ArchAMD64)
		stateDir := filepath.Join(t.TempDir(), "state")
		mgr := newManagerFor(t, env.a, stateDir)
		env.proc.flags.addFail = true
		env.proc.addHook = func(req addPackageRequest) {
			env.proc.setRows(matchingRow(req.Name, req.Publisher, req.Version, req.ExternalLocation))
		}
		plan, _ := mgr.Plan(ctx, integration.Desired{OpenWith: true, ContextMenu: true})
		res, err := mgr.Apply(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
		if err == nil || res.Complete {
			t.Fatalf("package add failure must fail apply: complete=%v err=%v", res.Complete, err)
		}
		if len(env.proc.rowsSnapshot()) != 0 {
			t.Fatalf("attested package residual was not compensated: %+v", env.proc.rowsSnapshot())
		}
		if _, ok := env.reg.getRaw(integrationKeyPath, policyValueName); ok {
			t.Fatal("policy remains after rollback")
		}
	})
}

func TestManagerCancelApplyRollsBack(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
	preloadForeign(env)
	stateDir := filepath.Join(t.TempDir(), "state")
	mgr := newManagerFor(t, env.a, stateDir)
	runCtx, cancel := context.WithCancel(ctx)
	env.reg.beforeSet = func(_ context.Context, r *fakeRegistry, key, name string, v RegistryValue) error {
		if strings.HasPrefix(key, classesKeyPrefix+progIDPrefix) {
			cancel()
		}
		return nil
	}
	plan, err := mgr.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	res, err := mgr.Apply(runCtx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
	if err == nil || !errors.Is(err, context.Canceled) || res.Complete {
		t.Fatalf("canceled apply: complete=%v err=%v", res.Complete, err)
	}
	// Applied values are rolled back with a non-canceled rollback context; the
	// index is removed after the last value.
	for _, spec := range openWithSpecs("7z") {
		if _, ok := env.reg.getRaw(spec.key, spec.valueName); ok {
			t.Fatalf("value remains after cancel rollback: %s|%s", spec.key, spec.valueName)
		}
	}
	if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
		t.Fatal("index remains after cancel rollback")
	}
	checkForeignPreserved(t, env)
	// Cancellation before the call writes nothing.
	env.reg.beforeSet = nil
	before := len(env.reg.opsSnapshot())
	canceledCtx, cancel2 := context.WithCancel(ctx)
	cancel2()
	if _, err := mgr.Apply(canceledCtx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest}); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled apply error = %v", err)
	}
	if len(env.reg.opsSnapshot()) != before {
		t.Fatal("pre-canceled apply wrote to the registry")
	}
}

func TestManagerCleanupPartialFailureAndRestart(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z", "zip"), 19045, ArchAMD64)
	preloadForeign(env)
	stateDir := filepath.Join(t.TempDir(), "state")
	mgr := newManagerFor(t, env.a, stateDir)
	desired := integration.Desired{OpenWith: true, ContextMenu: true}
	plan, _ := mgr.Plan(ctx, desired)
	if _, err := mgr.Apply(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	failed := false
	env.reg.beforeDelete = func(_ context.Context, r *fakeRegistry, key, name string) error {
		if !failed && strings.HasPrefix(key, classesKeyPrefix+progIDPrefix) {
			failed = true
			return errors.New("delete failed once")
		}
		return nil
	}
	cleanPlan, err := mgr.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	res, err := mgr.Cleanup(ctx, cleanPlan, integration.Confirmation{Explicit: true, PlanDigest: cleanPlan.Digest})
	if err == nil || res.Complete {
		t.Fatalf("partial cleanup must fail: complete=%v err=%v", res.Complete, err)
	}
	// Successful deletions are kept; the index still exists because values remain.
	env.reg.beforeDelete = nil
	snap, err := env.a.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect after partial cleanup: %v", err)
	}
	if len(snap.Items) == 0 {
		t.Fatal("partial cleanup left no items; retry would be empty")
	}
	// Restart with a fresh manager/adapter over the same state dir.
	adapter2 := newAdapterWith(t, env, testManifest("7z", "zip"), testPackageConfig())
	mgr2 := newManagerFor(t, adapter2, stateDir)
	retryPlan, err := mgr2.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup restart: %v", err)
	}
	if len(retryPlan.Steps) == 0 {
		t.Fatal("restart retry has no steps")
	}
	retryRes, err := mgr2.Cleanup(ctx, retryPlan, integration.Confirmation{Explicit: true, PlanDigest: retryPlan.Digest})
	if err != nil || !retryRes.Complete {
		t.Fatalf("restart cleanup: complete=%v err=%v", retryRes.Complete, err)
	}
	checkForeignPreserved(t, env)
	if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
		t.Fatal("index remains after restart cleanup")
	}
}

func TestManagerIndexDeleteFailureReportedThenRecovers(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
	preloadForeign(env)
	stateDir := filepath.Join(t.TempDir(), "state")
	mgr := newManagerFor(t, env.a, stateDir)
	desired := integration.Desired{OpenWith: true}
	plan, _ := mgr.Plan(ctx, desired)
	if _, err := mgr.Apply(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	failed := false
	env.reg.beforeDelete = func(_ context.Context, r *fakeRegistry, key, name string) error {
		if !failed && key == integrationKeyPath && name == indexExtensionsID {
			failed = true
			return errors.New("index delete failed once")
		}
		return nil
	}
	cleanPlan, _ := mgr.PlanCleanup(ctx)
	res, err := mgr.Cleanup(ctx, cleanPlan, integration.Confirmation{Explicit: true, PlanDigest: cleanPlan.Digest})
	if err == nil || res.Complete {
		t.Fatalf("index delete failure must be reported: complete=%v err=%v", res.Complete, err)
	}
	// All own OpenWith values are gone; only the inert discovery index is left.
	for _, spec := range openWithSpecs("7z") {
		if _, ok := env.reg.getRaw(spec.key, spec.valueName); ok {
			t.Fatalf("value remains after cleanup: %s|%s", spec.key, spec.valueName)
		}
	}
	if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); !ok {
		t.Fatal("expected preserved index after failed delete")
	}
	st, err := mgr.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if st.Enabled {
		t.Fatalf("index-only metadata must not report OpenWith enabled: %+v", st)
	}
	env.reg.beforeDelete = nil
	// Re-apply reuses the existing index; the next cleanup removes it.
	plan2, err := mgr.Plan(ctx, desired)
	if err != nil {
		t.Fatalf("Plan reapply: %v", err)
	}
	if _, err := mgr.Apply(ctx, plan2, integration.Confirmation{Explicit: true, PlanDigest: plan2.Digest}); err != nil {
		t.Fatalf("Apply reapply: %v", err)
	}
	cleanPlan2, _ := mgr.PlanCleanup(ctx)
	res2, err := mgr.Cleanup(ctx, cleanPlan2, integration.Confirmation{Explicit: true, PlanDigest: cleanPlan2.Digest})
	if err != nil || !res2.Complete {
		t.Fatalf("second cleanup: complete=%v err=%v", res2.Complete, err)
	}
	if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
		t.Fatal("index remains after successful second cleanup")
	}
}

func TestManagerThirdPartyValueNotClaimed(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
	// A third party already wrote our exact planned REG_NONE value at the
	// shared OpenWithProgids location. It must not be claimed or deleted.
	env.reg.putRaw(openWithProgIDsKey("7z"), progIDForExtension("7z"), RegistryValue{Type: RegistryNone})
	// Complete discovery metadata exists for the extension (marker + valid
	// index) so the snapshot is not incomplete; the live value is simply not
	// owned by the core.
	env.reg.putRaw(markerValuesKey, "7z", markerValue())
	idx, err := encodeIndexValue([]string{"7z"})
	if err != nil {
		t.Fatalf("encode index: %v", err)
	}
	env.reg.putRaw(integrationKeyPath, indexExtensionsID, idx)
	stateDir := filepath.Join(t.TempDir(), "state")
	mgr := newManagerFor(t, env.a, stateDir)
	plan, err := mgr.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	foundBlocker := false
	for _, b := range plan.Blockers {
		if b.Code == integration.CodeUnownedItem {
			foundBlocker = true
		}
	}
	if !foundBlocker {
		t.Fatalf("missing unowned blocker: %+v", plan.Blockers)
	}
	for _, step := range plan.Steps {
		if step.Item.ID == integration.ItemID(regItemID(openWithProgIDsKey("7z"), progIDForExtension("7z"))) {
			t.Fatalf("plan would touch a third-party value: %+v", step)
		}
	}
	res, err := mgr.Apply(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
	if err == nil || res.Complete {
		t.Fatalf("apply with third-party value must be incomplete: complete=%v err=%v", res.Complete, err)
	}
	if _, ok := env.reg.getRaw(openWithProgIDsKey("7z"), progIDForExtension("7z")); !ok {
		t.Fatal("third-party OpenWithProgids value was deleted")
	}
	cleanPlan, err := mgr.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	for _, step := range cleanPlan.Steps {
		if step.Item.ID == integration.ItemID(regItemID(openWithProgIDsKey("7z"), progIDForExtension("7z"))) {
			t.Fatalf("cleanup would delete a third-party value: %+v", step)
		}
	}
	if _, err := mgr.Cleanup(ctx, cleanPlan, integration.Confirmation{Explicit: true, PlanDigest: cleanPlan.Digest}); err != nil && !errors.Is(err, integration.ErrIncomplete) {
		t.Fatalf("cleanup error = %v", err)
	}
	if _, ok := env.reg.getRaw(openWithProgIDsKey("7z"), progIDForExtension("7z")); !ok {
		t.Fatal("third-party OpenWithProgids value was deleted by cleanup")
	}
	// State file keeps no ownership claim for the third-party id.
	data, readErr := os.ReadFile(filepath.Join(stateDir, "integration-state.json"))
	if readErr == nil {
		var st struct {
			Entries []struct {
				ID string `json:"id"`
			} `json:"entries"`
		}
		if err := json.Unmarshal(data, &st); err != nil {
			t.Fatalf("state JSON: %v", err)
		}
		for _, e := range st.Entries {
			if e.ID == string(regItemID(openWithProgIDsKey("7z"), progIDForExtension("7z"))) {
				t.Fatal("third-party value was claimed in ownership state")
			}
		}
	}
}

func TestManagerRealManifestOpenWithApplyCleanup(t *testing.T) {
	ctx := context.Background()
	m, err := ParseGeneratedManifest(realManifestBytes(t))
	if err != nil {
		t.Fatalf("parse real manifest: %v", err)
	}
	env := newTestEnv(t, m, 19045, ArchAMD64)
	stateDir := filepath.Join(t.TempDir(), "state")
	mgr := newManagerFor(t, env.a, stateDir)
	desired := integration.Desired{OpenWith: true}
	plan, err := mgr.Plan(ctx, desired)
	if err != nil {
		t.Fatalf("Plan real: %v", err)
	}
	if len(plan.Steps) != 158*4 || len(plan.Blockers) != 0 {
		t.Fatalf("real plan steps=%d blockers=%d", len(plan.Steps), len(plan.Blockers))
	}
	res, err := mgr.Apply(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
	if err != nil || !res.Complete {
		t.Fatalf("real apply: complete=%v err=%v", res.Complete, err)
	}
	vals := env.reg.snapshot()
	// 158 extensions x (4 own values + 1 marker) + the discovery index.
	if len(vals) != 158*5+1 {
		t.Fatalf("registry values after real apply = %d, want %d", len(vals), 158*5+1)
	}
	if fi, err := os.Stat(filepath.Join(stateDir, "integration-state.json")); err != nil || fi.Size() > integration.MaxStateBytes {
		t.Fatalf("state file size=%v err=%v", fi, err)
	}
	st, err := mgr.Inspect(ctx)
	if err != nil || st.OpenWith.Status != integration.StatusApplied {
		t.Fatalf("state after real apply = %+v err=%v", st, err)
	}
	cleanPlan, err := mgr.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup real: %v", err)
	}
	if len(cleanPlan.Steps) != 158*4 {
		t.Fatalf("real cleanup steps = %d, want %d", len(cleanPlan.Steps), 158*4)
	}
	cleanRes, err := mgr.Cleanup(ctx, cleanPlan, integration.Confirmation{Explicit: true, PlanDigest: cleanPlan.Digest})
	if err != nil || !cleanRes.Complete {
		t.Fatalf("real cleanup: complete=%v err=%v", cleanRes.Complete, err)
	}
	if remaining := env.reg.snapshot(); len(remaining) != 0 {
		t.Fatalf("registry values after real cleanup = %d, want 0", len(remaining))
	}
}

func ownedEntryIDs(t *testing.T, stateDir string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(stateDir, "integration-state.json"))
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}
	var st struct {
		Entries []struct {
			ID string `json:"id"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatalf("parse state file: %v", err)
	}
	out := make(map[string]bool, len(st.Entries))
	for _, e := range st.Entries {
		out[e.ID] = true
	}
	return out
}

func openWithItemIDs(ext string) []string {
	var out []string
	for _, spec := range openWithSpecs(ext) {
		out = append(out, regItemID(spec.key, spec.valueName))
	}
	return out
}

func assertOwnOpenWithGone(t *testing.T, env *testEnv, ext string) {
	t.Helper()
	for _, spec := range openWithSpecs(ext) {
		if _, ok := env.reg.getRaw(spec.key, spec.valueName); ok {
			t.Fatalf("own OpenWith value for %q remains: %s|%s", ext, spec.key, spec.valueName)
		}
	}
}

// TestManagerObsoleteExtensionWithTamperedIndexAfterRestart is the exact
// closed-state case: manifest A owns Foo, manifest B removes it, only the
// discovery index is missing/partial/corrupt, and a fresh adapter/manager pair
// is built over the same state directory. Condensed cleanup and re-apply must
// really delete Foo's owned registry values (never report complete while they
// remain), because the per-extension markers keep Foo discoverable.
func TestManagerObsoleteExtensionWithTamperedIndexAfterRestart(t *testing.T) {
	ctx := context.Background()
	desired := integration.Desired{OpenWith: true}
	setup := func(t *testing.T, tamper string) (*testEnv, string, *integration.Manager) {
		t.Helper()
		env := newTestEnv(t, testManifest("7z", "foo"), 19045, ArchAMD64)
		preloadForeign(env)
		stateDir := filepath.Join(t.TempDir(), "state")
		mgrA := newManagerFor(t, env.a, stateDir)
		planA, err := mgrA.Plan(ctx, desired)
		if err != nil {
			t.Fatalf("Plan A: %v", err)
		}
		resA, err := mgrA.Apply(ctx, planA, integration.Confirmation{Explicit: true, PlanDigest: planA.Digest})
		if err != nil || !resA.Complete {
			t.Fatalf("Apply A: complete=%v err=%v", resA.Complete, err)
		}
		claimed := ownedEntryIDs(t, stateDir)
		for _, id := range openWithItemIDs("foo") {
			if !claimed[id] {
				t.Fatalf("foo item %s is not claimed after Apply A", id)
			}
		}
		for _, spec := range openWithSpecs("foo") {
			if _, ok := env.reg.getRaw(spec.key, spec.valueName); !ok {
				t.Fatalf("foo value missing after Apply A: %s|%s", spec.key, spec.valueName)
			}
		}
		if _, ok := env.reg.getRaw(markerValuesKey, "foo"); !ok {
			t.Fatal("foo discovery marker missing after Apply A")
		}
		// Manifest B drops foo; the core still owns Foo's items in state.
		manifestB := testManifest("7z")
		manifestB.ManifestVersion = "sha256:" + strings.Repeat("b2", 32)
		adapterB := newAdapterWith(t, env, manifestB, testPackageConfig())
		switch tamper {
		case "missing":
			env.reg.deleteRaw(integrationKeyPath, indexExtensionsID)
		case "partial":
			idx, err := encodeIndexValue([]string{"7z"})
			if err != nil {
				t.Fatalf("encode partial index: %v", err)
			}
			env.reg.putRaw(integrationKeyPath, indexExtensionsID, idx)
		case "corrupt":
			env.reg.putRaw(integrationKeyPath, indexExtensionsID, szValue("not-json"))
		default:
			t.Fatalf("unknown tamper %q", tamper)
		}
		// Fresh manager over the same state dir and the tampered registry.
		mgrB := newManagerFor(t, adapterB, stateDir)
		return env, stateDir, mgrB
	}

	for _, tamper := range []string{"missing", "partial", "corrupt"} {
		t.Run(tamper+"/cleanup", func(t *testing.T) {
			env, stateDir, mgrB := setup(t, tamper)
			// The fresh manager must not lose the Foo claims: markers make Foo
			// discoverable even though manifest B and the index do not name it.
			claimedBefore := ownedEntryIDs(t, stateDir)
			for _, id := range openWithItemIDs("foo") {
				if !claimedBefore[id] {
					t.Fatalf("foo claim %s vanished before cleanup", id)
				}
			}
			cleanPlan, err := mgrB.PlanCleanup(ctx)
			if err != nil {
				t.Fatalf("PlanCleanup B: %v", err)
			}
			fooIDs := map[string]bool{}
			for _, id := range openWithItemIDs("foo") {
				fooIDs[id] = true
			}
			fooSteps := 0
			for _, step := range cleanPlan.Steps {
				if fooIDs[string(step.Item.ID)] {
					fooSteps++
				}
			}
			if fooSteps != 4 {
				t.Fatalf("cleanup steps for obsolete foo = %d, want 4", fooSteps)
			}
			cleanRes, err := mgrB.Cleanup(ctx, cleanPlan, integration.Confirmation{Explicit: true, PlanDigest: cleanPlan.Digest})
			if err != nil || !cleanRes.Complete {
				t.Fatalf("Cleanup B: complete=%v err=%v", cleanRes.Complete, err)
			}
			assertOwnOpenWithGone(t, env, "foo")
			assertOwnOpenWithGone(t, env, "7z")
			for _, ext := range []string{"7z", "foo"} {
				if _, ok := env.reg.getRaw(markerValuesKey, ext); ok {
					t.Fatalf("marker %s remains after cleanup", ext)
				}
			}
			switch tamper {
			case "missing", "partial":
				if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
					t.Fatal("index remains after full cleanup")
				}
			case "corrupt":
				if got, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); !ok || encodeRegValue(got) != encodeRegValue(szValue("not-json")) {
					t.Fatal("corrupt index must be preserved across cleanup")
				}
			}
			checkForeignPreserved(t, env)
			claimedAfter := ownedEntryIDs(t, stateDir)
			for id := range claimedAfter {
				if fooIDs[id] {
					t.Fatalf("foo claim %s remains after cleanup", id)
				}
			}
			st, err := mgrB.Inspect(ctx)
			if err != nil {
				t.Fatalf("Inspect after cleanup: %v", err)
			}
			if st.Enabled {
				t.Fatalf("state still enabled after full cleanup: %+v", st)
			}
		})
		t.Run(tamper+"/apply", func(t *testing.T) {
			env, stateDir, mgrB := setup(t, tamper)
			plan, err := mgrB.Plan(ctx, desired)
			if err != nil {
				t.Fatalf("Plan B: %v", err)
			}
			fooIDs := map[string]bool{}
			for _, id := range openWithItemIDs("foo") {
				fooIDs[id] = true
			}
			fooDeleteSteps := 0
			for _, step := range plan.Steps {
				if fooIDs[string(step.Item.ID)] && step.Op == integration.StepDelete {
					fooDeleteSteps++
				}
			}
			if fooDeleteSteps != 4 {
				t.Fatalf("apply plan foo delete steps = %d, want 4", fooDeleteSteps)
			}
			res, err := mgrB.Apply(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
			if err != nil || !res.Complete {
				t.Fatalf("Apply B: complete=%v err=%v", res.Complete, err)
			}
			assertOwnOpenWithGone(t, env, "foo")
			for _, spec := range openWithSpecs("7z") {
				if _, ok := env.reg.getRaw(spec.key, spec.valueName); !ok {
					t.Fatalf("7z value missing after Apply B: %s|%s", spec.key, spec.valueName)
				}
			}
			checkForeignPreserved(t, env)
			after := ownedEntryIDs(t, stateDir)
			for id := range after {
				if fooIDs[id] {
					t.Fatalf("foo claim %s remains after Apply B", id)
				}
			}
			// Final cleanup removes all values, markers and valid metadata.
			cleanPlan, err := mgrB.PlanCleanup(ctx)
			if err != nil {
				t.Fatalf("PlanCleanup after apply: %v", err)
			}
			cleanRes, err := mgrB.Cleanup(ctx, cleanPlan, integration.Confirmation{Explicit: true, PlanDigest: cleanPlan.Digest})
			if err != nil || !cleanRes.Complete {
				t.Fatalf("cleanup after apply: complete=%v err=%v", cleanRes.Complete, err)
			}
			for _, ext := range []string{"7z", "foo"} {
				if _, ok := env.reg.getRaw(markerValuesKey, ext); ok {
					t.Fatalf("marker %s remains after final cleanup", ext)
				}
				assertOwnOpenWithGone(t, env, ext)
			}
		})
	}
}

// TestManagerTotalMetadataLossFailsClosed deletes BOTH the index and all
// markers while core state still owns obsolete Foo. Without complete discovery
// metadata the adapter must fail closed (ErrObservation) so the core cannot
// release claims for keys it cannot see; with core-supplied claims
// (Options/KnownOwnedItems) every claimed own key is inspected directly.
func TestManagerTotalMetadataLossFailsClosed(t *testing.T) {
	ctx := context.Background()
	desired := integration.Desired{OpenWith: true}
	setup := func(t *testing.T, manifestA ...string) (*testEnv, string) {
		t.Helper()
		env := newTestEnv(t, testManifest(manifestA...), 19045, ArchAMD64)
		preloadForeign(env)
		stateDir := filepath.Join(t.TempDir(), "state")
		mgrA := newManagerFor(t, env.a, stateDir)
		planA, err := mgrA.Plan(ctx, desired)
		if err != nil {
			t.Fatalf("Plan A: %v", err)
		}
		if _, err := mgrA.Apply(ctx, planA, integration.Confirmation{Explicit: true, PlanDigest: planA.Digest}); err != nil {
			t.Fatalf("Apply A: %v", err)
		}
		// Total metadata loss: the index and every marker value disappear while
		// the core state still owns all OpenWith item IDs.
		env.reg.deleteRaw(integrationKeyPath, indexExtensionsID)
		env.reg.deleteRaw(markerValuesKey, "7z")
		env.reg.deleteRaw(markerValuesKey, "foo")
		return env, stateDir
	}

	t.Run("direct adapter without hints fails closed and preserves claims", func(t *testing.T) {
		env, stateDir := setup(t, "7z", "foo")
		manifestB := testManifest("7z")
		manifestB.ManifestVersion = "sha256:" + strings.Repeat("b2", 32)
		adapterB := newAdapterWith(t, env, manifestB, testPackageConfig())
		before := env.reg.opsSnapshot()
		if _, err := adapterB.Inspect(ctx); !errors.Is(err, ErrObservation) {
			t.Fatalf("direct Inspect with total metadata loss = %v, want ErrObservation", err)
		}
		if got := env.reg.opsSnapshot(); len(got) != len(before) {
			t.Fatalf("failed-closed Inspect wrote to the registry: %+v", got[len(before):])
		}
		for _, spec := range openWithSpecs("foo") {
			if _, ok := env.reg.getRaw(spec.key, spec.valueName); !ok {
				t.Fatalf("owned foo value disappeared despite failed observation: %s|%s", spec.key, spec.valueName)
			}
		}
		claimed := ownedEntryIDs(t, stateDir)
		for _, id := range openWithItemIDs("foo") {
			if !claimed[id] {
				t.Fatalf("foo claim %s was dropped", id)
			}
		}
		info, err := adapterB.Info(ctx)
		if err != nil {
			t.Fatalf("Info with total metadata loss: %v", err)
		}
		if info.OpenWith.Blocked == nil || info.OpenWith.Blocked.Code != ReasonOpenWithMetadataIncomplete {
			t.Fatalf("Info blocker = %+v, want %s", info.OpenWith.Blocked, ReasonOpenWithMetadataIncomplete)
		}
	})

	t.Run("core supplies loaded-state hints and cleans disjoint obsolete foo", func(t *testing.T) {
		env, stateDir := setup(t, "7z", "foo")
		// Manifest B is completely disjoint from Foo: only core-owned state IDs
		// can make Foo discoverable after total metadata loss.
		manifestB := testManifest("zip")
		manifestB.ManifestVersion = "sha256:" + strings.Repeat("b2", 32)
		adapterB := newAdapterWith(t, env, manifestB, testPackageConfig())
		mgrB := newManagerFor(t, adapterB, stateDir)
		// Plan is read-only: hints must not cause any registry write.
		before := len(env.reg.opsSnapshot())
		cleanPlan, err := mgrB.PlanCleanup(ctx)
		if err != nil {
			t.Fatalf("PlanCleanup with core hints: %v", err)
		}
		if got := len(env.reg.opsSnapshot()); got != before {
			t.Fatalf("hinted PlanCleanup wrote to the registry: %d ops", got)
		}
		fooIDs := map[string]bool{}
		for _, id := range openWithItemIDs("foo") {
			fooIDs[id] = true
		}
		fooSteps, s7zSteps := 0, 0
		for _, step := range cleanPlan.Steps {
			if fooIDs[string(step.Item.ID)] {
				fooSteps++
			}
			if strings.Contains(string(step.Item.ID), "com.mygozip.app.7z") || strings.Contains(string(step.Item.ID), ".7z") {
				s7zSteps++
			}
		}
		if fooSteps != 4 || s7zSteps != 4 {
			t.Fatalf("hinted cleanup steps: foo=%d 7z=%d, want 4 each", fooSteps, s7zSteps)
		}
		res, err := mgrB.Cleanup(ctx, cleanPlan, integration.Confirmation{Explicit: true, PlanDigest: cleanPlan.Digest})
		if err != nil || !res.Complete {
			t.Fatalf("hinted cleanup: complete=%v err=%v", res.Complete, err)
		}
		assertOwnOpenWithGone(t, env, "foo")
		assertOwnOpenWithGone(t, env, "7z")
		after := ownedEntryIDs(t, stateDir)
		for id := range after {
			if fooIDs[id] {
				t.Fatalf("foo claim %s remains after hinted cleanup", id)
			}
		}
		checkForeignPreserved(t, env)
	})

	t.Run("hints are copied read-only and foreign hints are not queried", func(t *testing.T) {
		env := newTestEnv(t, testManifest("zip"), 19045, ArchAMD64)
		// Live own foo values with no metadata: only a valid self hint may reveal
		// them; foreign or malformed hints must not expand the read scope.
		for _, item := range openWithTargetItems(env.a.cfg, "foo") {
			rv, err := decodeRegValue(item.Value)
			if err != nil {
				t.Fatalf("decode foo target: %v", err)
			}
			key, name, _ := parseRegItemID(string(item.ID))
			env.reg.putRaw(key, name, rv)
		}
		// Legacy and modern own paths are derived from the test manifest.
		legacy := &Adapter{cfg: &config{legacyCLSID: testLegacyCLSID}, deps: env.a.deps}
		_ = legacy
		foreign := []integration.ItemID{
			integration.ItemID(`reg:Software\Classes\.zip|@`),
			integration.ItemID(`reg:Software\Microsoft\Windows\CurrentVersion\Explorer\FileExts\.zip\UserChoice|ProgId`),
			integration.ItemID(`reg:Software\Classes\CLSID\{00000000-0000-4000-8000-000000000000}\InprocServer32|@`),
			integration.ItemID(`msix:Other.Package`),
			integration.ItemID(`reg:Software\Classes\.foo\OpenWithProgids|Foreign.ProgID`),
			integration.ItemID(`reg:Software\Classes\com.mygozip.app.foo\DefaultIcon|Other`),
		}
		beforeReads := len(env.reg.readsSnapshot())
		snap, err := env.a.InspectWithKnownOwned(ctx, foreign)
		if err != nil {
			t.Fatalf("InspectWithKnownOwned foreign hints: %v", err)
		}
		for _, item := range snap.Items {
			if strings.Contains(string(item.ID), "foo") {
				t.Fatalf("foreign hint discovered foo item: %s", item.ID)
			}
		}
		for _, rd := range env.reg.readsSnapshot()[beforeReads:] {
			if strings.Contains(rd.key, "UserChoice") || strings.Contains(rd.key, "FileExts") ||
				rd.key == `Software\Classes\.zip` || strings.Contains(rd.key, "Foreign") ||
				strings.Contains(rd.key, "00000000-0000-4000-8000-000000000000") {
				t.Fatalf("foreign hint caused a foreign read: %+v", rd)
			}
		}
		// Valid hints in unsorted order are copied; the caller slice is not
		// reordered or mutated, and Foo is discovered.
		hints := []integration.ItemID{
			integration.ItemID(regItemID(progIDCommandKey("foo"), "")),
			integration.ItemID(regItemID(progIDKey("foo"), "")),
			integration.ItemID(regItemID(progIDIconKey("foo"), "")),
			integration.ItemID(regItemID(openWithProgIDsKey("foo"), progIDForExtension("foo"))),
		}
		original := append([]integration.ItemID(nil), hints...)
		found, err := env.a.InspectWithKnownOwned(ctx, hints)
		if err != nil {
			t.Fatalf("InspectWithKnownOwned foo hints: %v", err)
		}
		count := 0
		for _, item := range found.Items {
			if strings.Contains(string(item.ID), "foo") {
				count++
			}
		}
		if count != 4 {
			t.Fatalf("hint-discovered foo items = %d, want 4", count)
		}
		for i := range hints {
			if hints[i] != original[i] {
				t.Fatalf("hint slice mutated at %d: %q != %q", i, hints[i], original[i])
			}
		}
		if _, ok := env.reg.getRaw(progIDCommandKey("foo"), ""); !ok {
			t.Fatal("hinted Inspect changed an own value")
		}
	})

	t.Run("concurrent managers sharing one adapter retain discovery", func(t *testing.T) {
		env, stateDirA := setup(t, "7z", "foo")
		manifestB := testManifest("zip")
		manifestB.ManifestVersion = "sha256:" + strings.Repeat("b2", 32)
		adapterB := newAdapterWith(t, env, manifestB, testPackageConfig())
		mgrOwned := newManagerFor(t, adapterB, stateDirA)
		mgrEmpty := newManagerFor(t, adapterB, filepath.Join(t.TempDir(), "empty-state"))
		fooIDs := map[string]bool{}
		for _, id := range openWithItemIDs("foo") {
			fooIDs[id] = true
		}
		errCh := make(chan error, 4)
		done := make(chan struct{})
		checkOwned := func() error {
			for i := 0; i < 25; i++ {
				plan, err := mgrOwned.PlanCleanup(ctx)
				if err != nil {
					return fmt.Errorf("owned PlanCleanup: %w", err)
				}
				fooSteps := 0
				for _, step := range plan.Steps {
					if fooIDs[string(step.Item.ID)] {
						fooSteps++
					}
				}
				if fooSteps != 4 {
					return fmt.Errorf("concurrent PlanCleanup foo steps = %d, want 4", fooSteps)
				}
			}
			return nil
		}
		checkEmpty := func() error {
			for i := 0; i < 25; i++ {
				if _, err := mgrEmpty.Inspect(ctx); err != nil {
					return fmt.Errorf("empty manager Inspect: %w", err)
				}
				if _, err := mgrEmpty.PlanCleanup(ctx); err != nil {
					return fmt.Errorf("empty manager PlanCleanup: %w", err)
				}
			}
			return nil
		}
		go func() { errCh <- checkOwned() }()
		go func() { errCh <- checkOwned() }()
		go func() { errCh <- checkEmpty() }()
		go func() { errCh <- checkEmpty() }()
		go func() { defer close(done) }()
		for i := 0; i < 4; i++ {
			if err := <-errCh; err != nil {
				t.Fatal(err)
			}
		}
		<-done
	})
}

func TestManagerOrphanDiscoveryMetadataReportedAndCleaned(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z", "zip"), 19045, ArchAMD64)
	for _, ext := range []string{"7z", "zip"} {
		env.reg.putRaw(markerValuesKey, ext, markerValue())
	}
	idx, err := encodeIndexValue([]string{"7z", "zip"})
	if err != nil {
		t.Fatalf("encode orphan index: %v", err)
	}
	env.reg.putRaw(integrationKeyPath, indexExtensionsID, idx)
	stateDir := filepath.Join(t.TempDir(), "state")
	mgr := newManagerFor(t, env.a, stateDir)
	info, err := env.a.Info(ctx)
	if err != nil {
		t.Fatalf("Info orphan metadata: %v", err)
	}
	if info.OpenWith.Blocked != nil {
		t.Fatalf("orphan metadata must not block: %+v", info.OpenWith.Blocked)
	}
	orphanNote := false
	for _, note := range info.OpenWith.Notes {
		if note.Code == ReasonOpenWithOrphanMetadata {
			orphanNote = true
		}
	}
	if !orphanNote {
		t.Fatalf("orphan metadata note missing: %+v", info.OpenWith.Notes)
	}
	st, err := mgr.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect orphan metadata: %v", err)
	}
	if st.Enabled {
		t.Fatalf("orphan metadata must not report enabled: %+v", st)
	}
	snap, err := env.a.Inspect(ctx)
	if err != nil || len(snap.Items) != 0 {
		t.Fatalf("orphan metadata Inspect = %d items, err=%v", len(snap.Items), err)
	}

	// Index-only residue (no markers) is also reported as orphan metadata.
	env2 := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
	idx2, _ := encodeIndexValue([]string{"7z"})
	env2.reg.putRaw(integrationKeyPath, indexExtensionsID, idx2)
	info2, err := env2.a.Info(ctx)
	if err != nil {
		t.Fatalf("Info index-only orphan: %v", err)
	}
	foundIndexOrphan := false
	for _, note := range info2.OpenWith.Notes {
		if note.Code == ReasonOpenWithOrphanMetadata {
			foundIndexOrphan = true
		}
	}
	if !foundIndexOrphan {
		t.Fatalf("index-only orphan note missing: %+v", info2.OpenWith.Notes)
	}

	// Apply then cleanup removes the values and the residual metadata.
	plan, err := mgr.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan over orphan metadata: %v", err)
	}
	if res, err := mgr.Apply(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest}); err != nil || !res.Complete {
		t.Fatalf("Apply over orphan metadata: complete=%v err=%v", res.Complete, err)
	}
	cleanPlan, err := mgr.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup over orphan metadata: %v", err)
	}
	cleanRes, err := mgr.Cleanup(ctx, cleanPlan, integration.Confirmation{Explicit: true, PlanDigest: cleanPlan.Digest})
	if err != nil || !cleanRes.Complete {
		t.Fatalf("Cleanup over orphan metadata: complete=%v err=%v", cleanRes.Complete, err)
	}
	if left := env.reg.snapshot(); len(left) != 0 {
		t.Fatalf("orphan metadata not fully cleaned: %d values left", len(left))
	}
	infoAfter, err := env.a.Info(ctx)
	if err != nil {
		t.Fatalf("Info after orphan cleanup: %v", err)
	}
	for _, note := range infoAfter.OpenWith.Notes {
		if note.Code == ReasonOpenWithOrphanMetadata {
			t.Fatalf("orphan note remains after cleanup: %+v", infoAfter.OpenWith.Notes)
		}
	}
}

func TestManagerMarkerDeleteFailureReportedThenRecovers(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
	stateDir := filepath.Join(t.TempDir(), "state")
	mgr := newManagerFor(t, env.a, stateDir)
	desired := integration.Desired{OpenWith: true}
	plan, err := mgr.Plan(ctx, desired)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if res, err := mgr.Apply(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest}); err != nil || !res.Complete {
		t.Fatalf("Apply: complete=%v err=%v", res.Complete, err)
	}
	failed := false
	env.reg.beforeDelete = func(_ context.Context, _ *fakeRegistry, key, name string) error {
		if !failed && key == markerValuesKey && name == "7z" {
			failed = true
			return errors.New("marker delete failed once")
		}
		return nil
	}
	cleanPlan, err := mgr.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	res, err := mgr.Cleanup(ctx, cleanPlan, integration.Confirmation{Explicit: true, PlanDigest: cleanPlan.Digest})
	if err == nil || res.Complete {
		t.Fatalf("marker delete failure must be reported: complete=%v err=%v", res.Complete, err)
	}
	if !failed {
		t.Fatal("marker delete failure hook was not exercised")
	}
	assertOwnOpenWithGone(t, env, "7z")
	if _, ok := env.reg.getRaw(markerValuesKey, "7z"); !ok {
		t.Fatal("marker should be preserved after its failed delete")
	}
	if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); !ok {
		t.Fatal("index should be preserved after the failed marker delete")
	}
	// Orphan metadata is visible and never reports enabled.
	info, err := env.a.Info(ctx)
	if err != nil {
		t.Fatalf("Info after marker delete failure: %v", err)
	}
	orphanNote := false
	for _, note := range info.OpenWith.Notes {
		if note.Code == ReasonOpenWithOrphanMetadata {
			orphanNote = true
		}
	}
	if !orphanNote {
		t.Fatalf("orphan note missing after marker delete failure: %+v", info.OpenWith.Notes)
	}
	env.reg.beforeDelete = nil
	// Re-apply reuses existing metadata; the next cleanup removes it all.
	plan2, err := mgr.Plan(ctx, desired)
	if err != nil {
		t.Fatalf("Plan reapply: %v", err)
	}
	if res2, err := mgr.Apply(ctx, plan2, integration.Confirmation{Explicit: true, PlanDigest: plan2.Digest}); err != nil || !res2.Complete {
		t.Fatalf("Apply reapply: complete=%v err=%v", res2.Complete, err)
	}
	cleanPlan2, err := mgr.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup retry: %v", err)
	}
	res2, err := mgr.Cleanup(ctx, cleanPlan2, integration.Confirmation{Explicit: true, PlanDigest: cleanPlan2.Digest})
	if err != nil || !res2.Complete {
		t.Fatalf("second cleanup: complete=%v err=%v", res2.Complete, err)
	}
	if left := env.reg.snapshot(); len(left) != 0 {
		t.Fatalf("registry values remain after second cleanup: %d", len(left))
	}
}
