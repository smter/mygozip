package integrationwin

import (
	"context"
	"errors"
	"strings"
	"testing"

	"mygozip/internal/integration"
)

func mustOpenWithItem(t *testing.T, cfg *config, ext, key, name string) integration.Item {
	t.Helper()
	for _, item := range openWithTargetItems(cfg, ext) {
		if item.ID == integration.ItemID(regItemID(key, name)) {
			return item
		}
	}
	t.Fatalf("no OpenWith target for %s|%s", key, name)
	return integration.Item{}
}

func expectAbsent() integration.Precondition { return integration.Precondition{} }
func expectValue(item integration.Item) integration.Precondition {
	return integration.Precondition{Present: true, Value: item.Value}
}

func TestMutateCASAndIndexLifecycle(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z", "zip"), 19045, ArchAMD64)
	cmdKey, cmdName := progIDCommandKey("7z"), ""
	cmd := mustOpenWithItem(t, env.a.cfg, "7z", cmdKey, cmdName)

	// Create with an absent precondition writes discovery metadata first: one
	// marker per manifest extension, then the discovery index, then the single
	// value.
	if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: cmd, Expect: expectAbsent()}); err != nil {
		t.Fatalf("create: %v", err)
	}
	ops := env.reg.opsSnapshot()
	if len(ops) != 4 ||
		ops[0].op != "set" || ops[0].key != markerValuesKey || ops[0].name != "7z" ||
		ops[1].op != "set" || ops[1].key != markerValuesKey || ops[1].name != "zip" ||
		ops[2].op != "set" || ops[2].key != integrationKeyPath || ops[2].name != indexExtensionsID ||
		ops[3].op != "set" || ops[3].key != cmdKey || ops[3].name != cmdName {
		t.Fatalf("create op order = %+v, want markers, index, then value", ops)
	}
	idx, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID)
	if !ok {
		t.Fatal("index missing after create")
	}
	exts, err := parseIndexValue(idx)
	if err != nil {
		t.Fatalf("parse index: %v", err)
	}
	if strings.Join(exts, ",") != "7z,zip" {
		t.Fatalf("index = %v, want manifest extensions 7z,zip", exts)
	}
	if got, ok := env.reg.getRaw(cmdKey, cmdName); !ok || encodeRegValue(got) != cmd.Value {
		t.Fatalf("command value not written: %+v ok=%v", got, ok)
	}

	// Repeating create must fail the precondition without writing.
	before := len(env.reg.opsSnapshot())
	if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: cmd, Expect: expectAbsent()}); !errors.Is(err, integration.ErrPrecondition) {
		t.Fatalf("repeat create error = %v, want ErrPrecondition", err)
	}
	if len(env.reg.opsSnapshot()) != before {
		t.Fatal("precondition failure wrote to the registry")
	}

	// A third-party value at an own path is never overwritten by create.
	iconKey, iconName := progIDIconKey("7z"), ""
	icon := mustOpenWithItem(t, env.a.cfg, "7z", iconKey, iconName)
	third := szValue(`C:\ThirdParty\icon.exe,0`)
	env.reg.putRaw(iconKey, iconName, third)
	if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: icon, Expect: expectAbsent()}); !errors.Is(err, integration.ErrPrecondition) {
		t.Fatalf("third-party create error = %v, want ErrPrecondition", err)
	}
	if got, _ := env.reg.getRaw(iconKey, iconName); encodeRegValue(got) != encodeRegValue(third) {
		t.Fatal("third-party value was overwritten")
	}

	// Update requires the exact old precondition and writes only the target.
	oldCmd := szValue(`"C:\Old\MyGoZip.exe" "%1"`)
	env.reg.putRaw(cmdKey, cmdName, oldCmd)
	if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationUpdate, Item: cmd, Expect: expectValue(integration.Item{Value: encodeRegValue(oldCmd)})}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if got, _ := env.reg.getRaw(cmdKey, cmdName); encodeRegValue(got) != cmd.Value {
		t.Fatal("update did not write target")
	}
	if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationUpdate, Item: cmd, Expect: expectValue(integration.Item{Value: encodeRegValue(szValue(`wrong`))})}); !errors.Is(err, integration.ErrPrecondition) {
		t.Fatalf("wrong-expect update error = %v, want ErrPrecondition", err)
	}

	// Delete requires Expect.Value == Item.Value and the exact live value.
	if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: cmd, Expect: expectValue(integration.Item{Value: cmd.Value + "x"})}); !errors.Is(err, ErrInvalidItem) {
		t.Fatalf("mismatched delete expectation error = %v, want ErrInvalidItem", err)
	}
	env.reg.deleteRaw(iconKey, iconName) // remove the third-party test value from the own path
	if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: cmd, Expect: expectValue(cmd)}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	// There are no other own OpenWith values, so deleting the last live value
	// removes the discovery index after the value delete; shared keys stay.
	ops = env.reg.opsSnapshot()
	valueDelete, indexDelete := -1, -1
	markerDelete := map[string]int{}
	for i, op := range ops {
		if op.op == "delete" && op.key == cmdKey && op.name == cmdName {
			valueDelete = i
		}
		if op.op == "delete" && op.key == integrationKeyPath && op.name == indexExtensionsID {
			indexDelete = i
		}
		if op.op == "delete" && op.key == markerValuesKey {
			markerDelete[op.name] = i
		}
	}
	if valueDelete < 0 || indexDelete < 0 || indexDelete < valueDelete {
		t.Fatalf("ops = %+v, want value delete before index delete", ops)
	}
	if len(markerDelete) != 2 {
		t.Fatalf("marker deletes = %v, want 7z and zip", markerDelete)
	}
	for ext, at := range markerDelete {
		if at < valueDelete || at > indexDelete {
			t.Fatalf("marker %s delete at %d, want after value delete %d and before index delete %d", ext, at, valueDelete, indexDelete)
		}
	}
	for _, op := range ops[indexDelete+1:] {
		if op.op != "prune" {
			t.Fatalf("unexpected op after index delete: %+v", op)
		}
	}
	if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
		t.Fatal("index still present after last OpenWith value delete")
	}
	for _, ext := range []string{"7z", "zip"} {
		if _, ok := env.reg.getRaw(markerValuesKey, ext); ok {
			t.Fatalf("marker %s still present after last OpenWith value delete", ext)
		}
	}
}

func TestMutateIndexStaysWhileValuesRemain(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
	cmd := mustOpenWithItem(t, env.a.cfg, "7z", progIDCommandKey("7z"), "")
	cand := mustOpenWithItem(t, env.a.cfg, "7z", openWithProgIDsKey("7z"), progIDForExtension("7z"))
	for _, item := range []integration.Item{cmd, cand} {
		if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: item, Expect: expectAbsent()}); err != nil {
			t.Fatalf("create %s: %v", item.ID, err)
		}
	}
	// Index was written once on the first value (the second sees it present).
	indexSets := 0
	for _, op := range env.reg.opsSnapshot() {
		if op.op == "set" && op.key == integrationKeyPath && op.name == indexExtensionsID {
			indexSets++
		}
	}
	if indexSets != 1 {
		t.Fatalf("index set count = %d, want 1", indexSets)
	}
	if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: cmd, Expect: expectValue(cmd)}); err != nil {
		t.Fatalf("delete cmd: %v", err)
	}
	if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); !ok {
		t.Fatal("index removed while another OpenWith value is still live")
	}
	if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: cand, Expect: expectValue(cand)}); err != nil {
		t.Fatalf("delete cand: %v", err)
	}
	if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
		t.Fatal("index not removed after the last OpenWith value")
	}
}

func TestMutateDeletePreservesSharedParentsAndForeignValues(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
	// Foreign data sharing parent keys and unknown values in own keys.
	env.reg.putRaw(`Software\Classes\.7z`, "", szValue(`Foreign Default`))
	env.reg.putRaw(`Software\Classes\.7z\OpenWithProgids`, "Foreign.ProgID", RegistryValue{Type: RegistryNone})
	env.reg.putRaw(`Software\Classes\*\shellex\ContextMenuHandlers\Foreign`, "", szValue("{foreign}"))
	env.reg.putRaw(env.a.cfg.handlerFileKey(), "UnknownValue", szValue("keep"))
	env.reg.putRaw(progIDKey("7z"), "ForeignValue", szValue("keep"))
	env.reg.putRaw(integrationKeyPath, "ForeignValue", szValue("keep"))
	// Create all OpenWith + legacy + policy values.
	items, err := env.a.Compile(ctx, integration.Desired{OpenWith: true, ContextMenu: true})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	for _, item := range items {
		if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: item, Expect: expectAbsent()}); err != nil {
			t.Fatalf("create %s: %v", item.ID, err)
		}
	}
	// Delete every item in reverse (simulating cleanup).
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: item, Expect: expectValue(item)}); err != nil {
			t.Fatalf("delete %s: %v", item.ID, err)
		}
	}
	// Shared parents and foreign values must remain.
	if got, ok := env.reg.getRaw(`Software\Classes\.7z`, ""); !ok || encodeRegValue(got) != encodeRegValue(szValue(`Foreign Default`)) {
		t.Fatal(".ext default was deleted or changed")
	}
	if _, ok := env.reg.getRaw(`Software\Classes\.7z\OpenWithProgids`, "Foreign.ProgID"); !ok {
		t.Fatal("foreign OpenWithProgids value was deleted")
	}
	if _, ok := env.reg.getRaw(`Software\Classes\*\shellex\ContextMenuHandlers\Foreign`, ""); !ok {
		t.Fatal("foreign context-menu handler was deleted")
	}
	if _, ok := env.reg.getRaw(env.a.cfg.handlerFileKey(), "UnknownValue"); !ok {
		t.Fatal("unknown value in own handler key was deleted")
	}
	if _, ok := env.reg.getRaw(progIDKey("7z"), "ForeignValue"); !ok {
		t.Fatal("foreign value in own ProgID key was deleted")
	}
	if _, ok := env.reg.getRaw(integrationKeyPath, "ForeignValue"); !ok {
		t.Fatal("foreign value in integration key was deleted")
	}
	// Own values must be gone.
	for _, item := range items {
		if strings.HasPrefix(string(item.ID), msixItemPrefix) {
			continue
		}
		key, name, _ := parseRegItemID(string(item.ID))
		if _, ok := env.reg.getRaw(key, name); ok {
			t.Fatalf("owned value %s still present after delete", item.ID)
		}
	}
	if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
		t.Fatal("index still present")
	}
	// No prune operation may target a shared parent key.
	for _, op := range env.reg.opsSnapshot() {
		if op.op != "prune" {
			continue
		}
		if strings.HasSuffix(op.key, `\.7z`) || strings.HasSuffix(op.key, "OpenWithProgids") || strings.HasSuffix(op.key, `ContextMenuHandlers`) ||
			strings.HasSuffix(op.key, `Software\Classes\*`) || strings.HasSuffix(op.key, `Software\Classes\Directory`) {
			t.Fatalf("prune targeted shared parent %q", op.key)
		}
	}
}

func TestMutatePartialResidualAttestation(t *testing.T) {
	ctx := context.Background()
	errBoom := errors.New("boom")
	cmdKey, cmdName := progIDCommandKey("7z"), ""

	t.Run("write then error attests exact observed self item", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
		cmd := mustOpenWithItem(t, env.a.cfg, "7z", cmdKey, cmdName)
		env.reg.beforeSet = func(_ context.Context, r *fakeRegistry, key, name string, v RegistryValue) error {
			if key == cmdKey && name == cmdName {
				r.putRaw(key, name, v)
				return errBoom
			}
			return nil
		}
		err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: cmd, Expect: expectAbsent()})
		if err == nil {
			t.Fatal("expected error from failed write")
		}
		var pe *integration.PartialMutationError
		if !errors.As(err, &pe) {
			t.Fatalf("error %v is not a PartialMutationError", err)
		}
		if !errors.Is(err, errBoom) {
			t.Fatalf("error does not wrap boom: %v", err)
		}
		if !pe.MutationResidual() {
			t.Fatal("MutationResidual must be true")
		}
		snap, ok := pe.MutationResidualSnapshot()
		if !ok || snap != cmd {
			t.Fatalf("residual snapshot = %+v ok=%v, want exact target %+v", snap, ok, cmd)
		}
	})
	t.Run("plain error without change has no attestation", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
		cmd := mustOpenWithItem(t, env.a.cfg, "7z", cmdKey, cmdName)
		env.reg.beforeSet = func(_ context.Context, r *fakeRegistry, key, name string, v RegistryValue) error {
			if key == cmdKey && name == cmdName {
				return errBoom
			}
			return nil
		}
		err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: cmd, Expect: expectAbsent()})
		if !errors.Is(err, errBoom) {
			t.Fatalf("error = %v, want boom", err)
		}
		var pe *integration.PartialMutationError
		if errors.As(err, &pe) {
			t.Fatal("failed write without observed change must not attest")
		}
		if _, ok := env.reg.getRaw(cmdKey, cmdName); ok {
			t.Fatal("value exists despite failed write")
		}
		if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
			t.Fatal("index rollback failed after failed write")
		}
	})
	t.Run("third-party value after error is preserved and not attested", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
		cmd := mustOpenWithItem(t, env.a.cfg, "7z", cmdKey, cmdName)
		third := szValue(`C:\ThirdParty\cmd`)
		env.reg.beforeSet = func(_ context.Context, r *fakeRegistry, key, name string, v RegistryValue) error {
			if key == cmdKey && name == cmdName {
				r.putRaw(key, name, third)
				return errBoom
			}
			return nil
		}
		err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: cmd, Expect: expectAbsent()})
		if !errors.Is(err, errBoom) {
			t.Fatalf("error = %v, want boom", err)
		}
		var pe *integration.PartialMutationError
		if errors.As(err, &pe) {
			t.Fatal("unknown third-party value must not be attested")
		}
		if got, _ := env.reg.getRaw(cmdKey, cmdName); encodeRegValue(got) != encodeRegValue(third) {
			t.Fatal("third-party value was overwritten")
		}
	})
	t.Run("delete failure never bool-attests", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
		cmd := mustOpenWithItem(t, env.a.cfg, "7z", cmdKey, cmdName)
		if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: cmd, Expect: expectAbsent()}); err != nil {
			t.Fatalf("setup create: %v", err)
		}
		env.reg.beforeDelete = func(_ context.Context, r *fakeRegistry, key, name string) error {
			if key == cmdKey && name == cmdName {
				return errBoom
			}
			return nil
		}
		err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: cmd, Expect: expectValue(cmd)})
		if !errors.Is(err, errBoom) {
			t.Fatalf("delete error = %v", err)
		}
		var pe *integration.PartialMutationError
		if errors.As(err, &pe) {
			t.Fatal("delete failure must not return a bool attestation")
		}
		if _, ok := env.reg.getRaw(cmdKey, cmdName); !ok {
			t.Fatal("failed delete removed the value")
		}
	})
}

func TestMutatePackageLifecycleAndBlockers(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z"), 22631, ArchARM64)
	compilePkg := func(e *testEnv, version string, pkgCfg PackageConfig) integration.Item {
		t.Helper()
		opts := baseOptions()
		opts.Manifest = testManifest("7z")
		opts.Package = pkgCfg
		opts.Package.Version = version
		opts.Deps = Deps{Registry: e.reg, Processes: e.proc, Files: e.files, System: e.sys}
		a, err := New(opts)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		items, err := a.Compile(ctx, integration.Desired{ContextMenu: true})
		if err != nil {
			t.Fatalf("Compile: %v", err)
		}
		for _, item := range items {
			if strings.HasPrefix(string(item.ID), msixItemPrefix) {
				return item
			}
		}
		t.Fatal("no package target")
		return integration.Item{}
	}
	oldItem := compilePkg(env, testPackageVersion, testPackageConfig())
	if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: oldItem, Expect: expectAbsent()}); err != nil {
		t.Fatalf("create package: %v", err)
	}
	rows := env.proc.rowsSnapshot()
	if len(rows) != 1 || rows[0].Version != testPackageVersion || !windowsPathsEqual(rows[0].InstallLocation, testInstallDir) {
		t.Fatalf("rows after create = %+v", rows)
	}
	// Repeat create is a precondition failure, not another Add-AppxPackage.
	countAdd := func(cmds []Command) int {
		n := 0
		for _, cmd := range cmds {
			if len(cmd.Args) == 5 {
				if script, err := decodePowerShellForTest(cmd.Args[4]); err == nil && script == powerShellAddPackage {
					n++
				}
			}
		}
		return n
	}
	before := countAdd(env.proc.commands())
	if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: oldItem, Expect: expectAbsent()}); !errors.Is(err, integration.ErrPrecondition) {
		t.Fatalf("repeat package create error = %v", err)
	}
	if countAdd(env.proc.commands()) != before {
		t.Fatal("repeat create launched the deployment script")
	}
	// Upgrade through a new adapter/config: update expects the old milestone.
	newItem := compilePkg(env, "1.2.4.0", testPackageConfig())
	if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationUpdate, Item: newItem, Expect: expectValue(oldItem)}); !errors.Is(err, ErrInvalidItem) {
		t.Fatalf("update with item not matching this adapter target error = %v, want ErrInvalidItem", err)
	}
	opts := baseOptions()
	opts.Package = testPackageConfig()
	opts.Package.Version = "1.2.4.0"
	opts.Deps = Deps{Registry: env.reg, Processes: env.proc, Files: env.files, System: env.sys}
	newAdapter, err := New(opts)
	if err != nil {
		t.Fatalf("New newer adapter: %v", err)
	}
	wrongExpect := oldItem
	wrongExpect.Value = encodeRegValue(szValue("wrong precondition"))
	if err := newAdapter.Mutate(ctx, integration.Mutation{Op: integration.MutationUpdate, Item: newItem, Expect: expectValue(wrongExpect)}); !errors.Is(err, integration.ErrPrecondition) {
		t.Fatalf("update precondition must compare against installed item: %v", err)
	}
	if len(env.proc.rowsSnapshot()) != 1 || env.proc.rowsSnapshot()[0].Version != testPackageVersion {
		t.Fatalf("wrong-expect update changed the installed package: %+v", env.proc.rowsSnapshot())
	}
	// The installed package item value from the old adapter is the live value.
	liveItem := func() integration.Item {
		snap, err := env.a.Inspect(ctx)
		if err != nil {
			t.Fatalf("Inspect: %v", err)
		}
		for _, item := range snap.Items {
			if strings.HasPrefix(string(item.ID), msixItemPrefix) {
				return item
			}
		}
		t.Fatal("package item missing from Inspect")
		return integration.Item{}
	}()
	if err := newAdapter.Mutate(ctx, integration.Mutation{Op: integration.MutationUpdate, Item: newItem, Expect: expectValue(liveItem)}); err != nil {
		t.Fatalf("package update: %v", err)
	}
	rows = env.proc.rowsSnapshot()
	if len(rows) != 1 || rows[0].Version != "1.2.4.0" {
		t.Fatalf("rows after update = %+v", rows)
	}
	// Delete removes only the exact installed version/publisher/location.
	liveNew := packageItemFromInspect(t, env.a)
	if liveNew.ID == "" {
		t.Fatal("package item missing from Inspect")
	}
	if err := newAdapter.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: liveNew, Expect: expectValue(liveNew)}); err != nil {
		t.Fatalf("package delete: %v", err)
	}
	if len(env.proc.rowsSnapshot()) != 0 {
		t.Fatalf("package rows remain after delete: %+v", env.proc.rowsSnapshot())
	}

	// Win10 must reject modern package creation; unsigned Win11 must reject too.
	win10 := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
	w10pkg := testPackageItem(t)
	win10Items, err := win10.a.Compile(ctx, integration.Desired{ContextMenu: true})
	if err != nil {
		t.Fatalf("Win10 Compile: %v", err)
	}
	for _, item := range win10Items {
		if item.ID == w10pkg.ID {
			t.Fatal("Win10 Compile emitted a package item")
		}
	}
	if err := win10.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: w10pkg, Expect: expectAbsent()}); err == nil {
		t.Fatal("Win10 package create must fail")
	}
	if len(win10.proc.commands()) != 0 {
		t.Fatal("Win10 package create launched scripts")
	}
	unsigned := newTestEnv(t, testManifest("7z"), 22631, ArchAMD64)
	unsigned.proc.sig.Status = "NotTrusted"
	unsignedPkg := testPackageItem(t)
	if err := unsigned.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: unsignedPkg, Expect: expectAbsent()}); err == nil {
		t.Fatal("untrusted Win11 package create must fail")
	}
	if len(unsigned.proc.rowsSnapshot()) != 0 {
		t.Fatal("untrusted package was registered")
	}
	// Cleanup delete is still possible while the signature is no longer
	// trusted, and does not require the signature check to pass.
	unsigned.proc.setRows(matchingRow(testPackageName, testPublisher, testPackageVersion, testInstallDir))
	unsigned.proc.sig.Status = "NotTrusted"
	snap, err := unsigned.a.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect untrusted installed: %v", err)
	}
	var installed integration.Item
	for _, item := range snap.Items {
		if strings.HasPrefix(string(item.ID), msixItemPrefix) {
			installed = item
		}
	}
	if installed.ID == "" {
		t.Fatal("installed package not reported by Inspect")
	}
	if err := unsigned.a.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: installed, Expect: expectValue(installed)}); err != nil {
		t.Fatalf("cleanup delete while untrusted: %v", err)
	}
	if len(unsigned.proc.rowsSnapshot()) != 0 {
		t.Fatal("package not removed while untrusted")
	}
}

func TestMutatePackagePartialFailureAttestation(t *testing.T) {
	ctx := context.Background()
	targetItem := func(t *testing.T, env *testEnv) integration.Item {
		items, err := env.a.Compile(ctx, integration.Desired{ContextMenu: true})
		if err != nil {
			t.Fatalf("Compile: %v", err)
		}
		for _, item := range items {
			if strings.HasPrefix(string(item.ID), msixItemPrefix) {
				return item
			}
		}
		t.Fatal("package item missing")
		return integration.Item{}
	}
	t.Run("exact observed target is attested", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 22631, ArchAMD64)
		item := targetItem(t, env)
		env.proc.flags.addFail = true
		env.proc.addHook = func(req addPackageRequest) {
			env.proc.setRows(matchingRow(req.Name, req.Publisher, req.Version, req.ExternalLocation))
		}
		err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: item, Expect: expectAbsent()})
		if err == nil {
			t.Fatal("expected deployment error")
		}
		var pe *integration.PartialMutationError
		if !errors.As(err, &pe) {
			t.Fatalf("error %v is not PartialMutationError", err)
		}
		snap, ok := pe.MutationResidualSnapshot()
		if !ok || snap != item {
			t.Fatalf("residual = %+v ok=%v, want exact package item", snap, ok)
		}
	})
	t.Run("third-party package difference is not attested", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 22631, ArchAMD64)
		item := targetItem(t, env)
		env.proc.flags.addFail = true
		env.proc.addHook = func(req addPackageRequest) {
			env.proc.setRows(matchingRow(req.Name, req.Publisher, "9.9.9.9", req.ExternalLocation))
		}
		err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: item, Expect: expectAbsent()})
		if err == nil {
			t.Fatal("expected deployment error")
		}
		var pe *integration.PartialMutationError
		if errors.As(err, &pe) {
			t.Fatal("third-party package difference must not be attested")
		}
	})
	t.Run("plain failure leaves no package", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 22631, ArchAMD64)
		item := targetItem(t, env)
		env.proc.flags.addFail = true
		err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: item, Expect: expectAbsent()})
		if err == nil {
			t.Fatal("expected deployment error")
		}
		var pe *integration.PartialMutationError
		if errors.As(err, &pe) {
			t.Fatal("no-change failure must not be attested")
		}
		if len(env.proc.rowsSnapshot()) != 0 {
			t.Fatal("failed deployment left a package")
		}
	})
}

func TestMutateIndexCorruptMissingIncomplete(t *testing.T) {
	ctx := context.Background()
	t.Run("corrupt index is preserved while markers stay authoritative", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
		cmd := mustOpenWithItem(t, env.a.cfg, "7z", progIDCommandKey("7z"), "")
		env.reg.putRaw(integrationKeyPath, indexExtensionsID, szValue("not-json"))
		if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: cmd, Expect: expectAbsent()}); err != nil {
			t.Fatalf("create with corrupt index: %v", err)
		}
		if _, ok := env.reg.getRaw(progIDCommandKey("7z"), ""); !ok {
			t.Fatal("value not written")
		}
		if _, ok := env.reg.getRaw(markerValuesKey, "7z"); !ok {
			t.Fatal("marker for 7z not written")
		}
		if got, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); !ok || string(got.Data) != string(szValue("not-json").Data) {
			t.Fatal("corrupt index was overwritten")
		}
		info, err := env.a.Info(ctx)
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.OpenWith.Blocked != nil {
			t.Fatalf("corrupt index must not block while markers are authoritative: %+v", info.OpenWith.Blocked)
		}
		foundNote := false
		for _, note := range info.OpenWith.Notes {
			if note.Code == ReasonOpenWithIndexCorruptPreserved {
				foundNote = true
			}
		}
		if !foundNote {
			t.Fatalf("missing corrupt-index preservation note: %+v", info.OpenWith.Notes)
		}
		items, err := env.a.Compile(ctx, integration.Desired{OpenWith: true})
		if err != nil || len(items) != 4 {
			t.Fatalf("Compile with corrupt index = %d items, err=%v; want 4", len(items), err)
		}
		live := cmd
		if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: live, Expect: expectValue(live)}); err != nil {
			t.Fatalf("delete with corrupt index: %v", err)
		}
		if _, ok := env.reg.getRaw(progIDCommandKey("7z"), ""); ok {
			t.Fatal("value not deleted")
		}
		if _, ok := env.reg.getRaw(markerValuesKey, "7z"); ok {
			t.Fatal("valid marker should be removed after the last value is gone")
		}
		if got, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); !ok || string(got.Data) != string(szValue("not-json").Data) {
			t.Fatal("corrupt index was deleted or overwritten on delete")
		}
	})
	t.Run("missing marker metadata with live own value fails closed", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
		oldValue := szValue("old command")
		env.reg.putRaw(progIDCommandKey("7z"), "", oldValue)
		if _, err := env.a.Inspect(ctx); !errors.Is(err, ErrObservation) {
			t.Fatalf("Inspect without markers = %v, want ErrObservation", err)
		}
		info, err := env.a.Info(ctx)
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.OpenWith.Blocked == nil || info.OpenWith.Blocked.Code != ReasonOpenWithMetadataIncomplete {
			t.Fatalf("OpenWith blocker = %+v, want %s", info.OpenWith.Blocked, ReasonOpenWithMetadataIncomplete)
		}
		items, err := env.a.Compile(ctx, integration.Desired{OpenWith: true})
		if err != nil {
			t.Fatalf("Compile: %v", err)
		}
		if len(items) != 0 {
			t.Fatalf("blocked OpenWith compile emitted %d items", len(items))
		}
		other := mustOpenWithItem(t, env.a.cfg, "7z", progIDIconKey("7z"), "")
		before := len(env.reg.opsSnapshot())
		if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: other, Expect: expectAbsent()}); !errors.Is(err, ErrObservation) {
			t.Fatalf("create with lost metadata = %v, want ErrObservation", err)
		}
		if len(env.reg.opsSnapshot()) != before {
			t.Fatalf("failed-closed mutation wrote to the registry: %+v", env.reg.opsSnapshot()[before:])
		}
		if got, _ := env.reg.getRaw(progIDCommandKey("7z"), ""); encodeRegValue(got) != encodeRegValue(oldValue) {
			t.Fatal("live value changed during failed-closed mutation")
		}
	})
	t.Run("marker with missing index is observable and next write repairs index", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z", "zip"), 19045, ArchAMD64)
		oldValue := szValue("old command")
		env.reg.putRaw(progIDCommandKey("7z"), "", oldValue)
		env.reg.putRaw(markerValuesKey, "7z", markerValue())
		info, err := env.a.Info(ctx)
		if err != nil {
			t.Fatalf("Info missing index: %v", err)
		}
		if info.OpenWith.Blocked != nil {
			t.Fatalf("missing index with marker should not block: %+v", info.OpenWith.Blocked)
		}
		snap, err := env.a.Inspect(ctx)
		if err != nil {
			t.Fatalf("Inspect missing index: %v", err)
		}
		found := false
		for _, item := range snap.Items {
			if item.ID == integration.ItemID(regItemID(progIDCommandKey("7z"), "")) {
				found = true
			}
		}
		if !found {
			t.Fatal("marker-discovered obsolete value missing from Inspect")
		}
		createItem := mustOpenWithItem(t, env.a.cfg, "7z", progIDIconKey("7z"), "")
		if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: createItem, Expect: expectAbsent()}); err != nil {
			t.Fatalf("create with missing index: %v", err)
		}
		repaired, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID)
		if !ok {
			t.Fatal("index not created after write")
		}
		repairedExts, err := parseIndexValue(repaired)
		if err != nil || strings.Join(repairedExts, ",") != "7z,zip" {
			t.Fatalf("created index = %v err=%v", repairedExts, err)
		}
	})
	t.Run("partial index with markers is merged on next write", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z", "zip"), 19045, ArchAMD64)
		oldValue := szValue("old command")
		env.reg.putRaw(progIDCommandKey("7z"), "", oldValue)
		env.reg.putRaw(markerValuesKey, "7z", markerValue())
		idx, _ := encodeIndexValue([]string{"zip"})
		env.reg.putRaw(integrationKeyPath, indexExtensionsID, idx)
		info, err := env.a.Info(ctx)
		if err != nil {
			t.Fatalf("Info partial index: %v", err)
		}
		if info.OpenWith.Blocked != nil {
			t.Fatalf("partial index with marker should not block: %+v", info.OpenWith.Blocked)
		}
		createItem := mustOpenWithItem(t, env.a.cfg, "7z", progIDIconKey("7z"), "")
		if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: createItem, Expect: expectAbsent()}); err != nil {
			t.Fatalf("create with partial index: %v", err)
		}
		repaired, _ := env.reg.getRaw(integrationKeyPath, indexExtensionsID)
		repairedExts, err := parseIndexValue(repaired)
		if err != nil || strings.Join(repairedExts, ",") != "7z,zip" {
			t.Fatalf("repaired index = %v err=%v", repairedExts, err)
		}
	})
}

func TestMutateRejectsCraftedPathsAndValues(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
	otherCLSID := "b943b142-32e7-4894-b9d9-e9845d0f31d8"
	badItems := []integration.Item{
		{Component: integration.ComponentOpenWith, ID: `reg:Software\Classes\.7z|@`, Value: encodeRegValue(szValue("x"))},
		{Component: integration.ComponentOpenWith, ID: `reg:Software\Microsoft\Windows\CurrentVersion\Explorer\FileExts\.7z\UserChoice|ProgId`, Value: encodeRegValue(szValue("x"))},
		{Component: integration.ComponentOpenWith, ID: `reg:Software\Classes\.7z\OpenWithProgids|Foreign.ProgID`, Value: encodeRegValue(szValue("x"))},
		{Component: integration.ComponentOpenWith, ID: `reg:Software\Classes\com.mygozip.app.7z\DefaultIcon|Other`, Value: encodeRegValue(szValue("x"))},
		{Component: integration.ComponentOpenWith, ID: `reg:Software\Classes\com.mygozip.app.7z\shell\open\command\extra|@`, Value: encodeRegValue(szValue("x"))},
		{Component: integration.ComponentContextMenu, ID: integration.ItemID(`reg:Software\Classes\CLSID\{` + otherCLSID + `}\InprocServer32|@`), Value: encodeRegValue(szValue("x"))},
		{Component: integration.ComponentContextMenu, ID: `reg:Software\Run|Evil`, Value: encodeRegValue(szValue("x"))},
		{Component: integration.ComponentOpenWith, ID: `reg:Software\MyGoZip\Integration|OpenWithIndex`, Value: encodeRegValue(szValue(`["7z"]`))},
		{Component: integration.ComponentOpenWith, ID: `reg:Software\MyGoZip\Integration|OpenWithIndex`, Value: encodeRegValue(szValue(`["7z","zip"]`))},
		{Component: integration.ComponentOpenWith, ID: `reg:Software\Classes\com.mygozip.app.7z|@`, Value: encodeRegValue(szValue("x"))},
		{Component: integration.ComponentOpenWith, ID: `msix:Other.Package`, Value: `msixv1;{"name":"Other.Package","publisher":"CN=X","version":"1.0.0.0","externalLocation":"c:\\\\x"}`},
		{Component: integration.ComponentOpenWith, ID: `reg:Software\Classes\com.mygozip.app.7z\DefaultIcon|@`, Value: `bogus`},
	}
	for _, item := range badItems {
		err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: item, Expect: expectAbsent()})
		if !errors.Is(err, ErrInvalidItem) {
			t.Fatalf("item %q error = %v, want ErrInvalidItem", item.ID, err)
		}
	}
	if len(env.reg.opsSnapshot()) != 0 {
		t.Fatal("crafted items wrote to the registry")
	}
	// A well-formed self path with a target value that differs from the
	// trusted install configuration must be rejected.
	goodID := integration.ItemID(regItemID(progIDCommandKey("7z"), ""))
	crafted := integration.Item{Component: integration.ComponentOpenWith, ID: goodID, Value: encodeRegValue(szValue(`"C:\Evil\MyGoZip.exe" "%1"`))}
	if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: crafted, Expect: expectAbsent()}); !errors.Is(err, ErrInvalidItem) {
		t.Fatalf("crafted target error = %v, want ErrInvalidItem", err)
	}
	// A crafted policy (non-canonical, wrong manifest version, wrong component)
	// must be rejected.
	policyID := integration.ItemID(regItemID(integrationKeyPath, policyValueName))
	badPolicies := []string{
		`{"v":1,"manifestVersion":"` + testManifest().ManifestVersion + `","language":"en","legacyExtras":false,"commandIDs":["archive.open"]} `,
		`{"v":1,"manifestVersion":"sha256:` + strings.Repeat("0", 64) + `","language":"en","legacyExtras":false,"commandIDs":["archive.open"]}`,
		`{"v":1,"manifestVersion":"` + testManifest().ManifestVersion + `","language":"en","legacyExtras":false,"commandIDs":["archive.open"],"extra":1}`,
		`not-json`,
	}
	for _, text := range badPolicies {
		item := integration.Item{Component: integration.ComponentContextMenu, ID: policyID, Value: encodeRegValue(szValue(text))}
		if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: item, Expect: expectAbsent()}); !errors.Is(err, ErrInvalidItem) {
			t.Fatalf("crafted policy %q error = %v, want ErrInvalidItem", text, err)
		}
	}
	// OpenWithProgids target must be zero-length REG_NONE.
	candID := integration.ItemID(regItemID(openWithProgIDsKey("7z"), progIDForExtension("7z")))
	for _, rv := range []RegistryValue{{Type: RegistryNone, Data: []byte{1}}, {Type: RegistrySZ, Data: szValue("x").Data}} {
		item := integration.Item{Component: integration.ComponentOpenWith, ID: candID, Value: encodeRegValue(rv)}
		if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: item, Expect: expectAbsent()}); !errors.Is(err, ErrInvalidItem) {
			t.Fatalf("crafted candidate error = %v, want ErrInvalidItem", err)
		}
	}
	if len(env.reg.opsSnapshot()) != 0 {
		t.Fatal("crafted items wrote to the registry")
	}
}

func TestMutateCancelNoWrite(t *testing.T) {
	env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
	cmd := mustOpenWithItem(t, env.a.cfg, "7z", progIDCommandKey("7z"), "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: cmd, Expect: expectAbsent()}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled mutate error = %v, want context.Canceled", err)
	}
	if len(env.reg.opsSnapshot()) != 0 {
		t.Fatal("canceled mutate wrote to the registry")
	}
	// Cancellation reported by the dependency before any write also prevents writes.
	ctx2, cancel2 := context.WithCancel(context.Background())
	env.reg.beforeSet = func(_ context.Context, r *fakeRegistry, key, name string, v RegistryValue) error {
		cancel2()
		return context.Canceled
	}
	if err := env.a.Mutate(ctx2, integration.Mutation{Op: integration.MutationCreate, Item: cmd, Expect: expectAbsent()}); !errors.Is(err, context.Canceled) {
		t.Fatalf("dependency cancel error = %v", err)
	}
	if _, ok := env.reg.getRaw(progIDCommandKey("7z"), ""); ok {
		t.Fatal("value written after canceled dependency")
	}
}

func TestSyscallPackageConfigPaths(t *testing.T) {
	// ExternalLocation and MSIXPath are accepted only as the exact trusted
	// install-root derivations.
	opts := baseOptions()
	opts.Package.ExternalLocation = testInstallDir
	opts.Package.MSIXPath = testMSIXPath()
	opts.Deps = Deps{Registry: newFakeRegistry(), Processes: newFakeProcesses(), Files: newFakeFiles(), System: &fakeSystem{build: 19045, arch: ArchAMD64}}
	if _, err := New(opts); err != nil {
		t.Fatalf("valid explicit package paths rejected: %v", err)
	}
}

func packageItemFromInspect(t *testing.T, a *Adapter) integration.Item {
	t.Helper()
	snap, err := a.Inspect(context.Background())
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	for _, item := range snap.Items {
		if strings.HasPrefix(string(item.ID), msixItemPrefix) {
			return item
		}
	}
	return integration.Item{}
}

func testPackageItem(t *testing.T) integration.Item {
	t.Helper()
	spec := packageSpec{
		Name:             testPackageName,
		Publisher:        testPublisher,
		Version:          testPackageVersion,
		ExternalLocation: canonicalWindowsPath(testInstallDir),
	}
	value, err := encodePackageItem(spec)
	if err != nil {
		t.Fatalf("encode package item: %v", err)
	}
	return integration.Item{Component: integration.ComponentContextMenu, ID: integration.ItemID(msixItemPrefix + spec.Name), Value: value}
}

func TestMutatePackageOldVersionAndForeignOwnership(t *testing.T) {
	ctx := context.Background()
	t.Run("delete old owned version with newer adapter", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 22631, ArchAMD64)
		env.proc.setRows(matchingRow(testPackageName, testPublisher, "1.2.3.4", testInstallDir))
		pkg := testPackageConfig()
		pkg.Version = "1.2.5.0"
		adapter := newAdapterWith(t, env, testManifest("7z"), pkg)
		snap, err := adapter.Inspect(ctx)
		if err != nil {
			t.Fatalf("Inspect old package: %v", err)
		}
		var live integration.Item
		for _, item := range snap.Items {
			if strings.HasPrefix(string(item.ID), msixItemPrefix) {
				live = item
			}
		}
		if live.ID == "" {
			t.Fatal("old installed package not reported")
		}
		if err := adapter.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: live, Expect: expectValue(live)}); err != nil {
			t.Fatalf("delete old owned package: %v", err)
		}
		if len(env.proc.rowsSnapshot()) != 0 {
			t.Fatalf("old package not removed: %+v", env.proc.rowsSnapshot())
		}
	})
	t.Run("foreign publisher package is not deleted", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 22631, ArchAMD64)
		env.proc.setRows(matchingRow(testPackageName, "CN=Foreign Publisher", testPackageVersion, testInstallDir))
		snap, err := env.a.Inspect(ctx)
		if err != nil {
			t.Fatalf("Inspect foreign package: %v", err)
		}
		var live integration.Item
		for _, item := range snap.Items {
			if strings.HasPrefix(string(item.ID), msixItemPrefix) {
				live = item
			}
		}
		if live.ID == "" {
			t.Fatal("foreign package not reported by Inspect")
		}
		err = env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: live, Expect: expectValue(live)})
		if !errors.Is(err, ErrInvalidItem) {
			t.Fatalf("delete foreign publisher package error = %v, want ErrInvalidItem", err)
		}
		if rows := env.proc.rowsSnapshot(); len(rows) != 1 || rows[0].Publisher != "CN=Foreign Publisher" {
			t.Fatalf("foreign package was removed or changed: %+v", rows)
		}
		for _, cmd := range env.proc.commands() {
			if len(cmd.Args) == 5 {
				if script, err := decodePowerShellForTest(cmd.Args[4]); err == nil && (script == powerShellRemovePackage || script == powerShellAddPackage) {
					t.Fatal("foreign package delete launched a deployment/removal script")
				}
			}
		}
	})
	t.Run("external location mismatch is updated only with exact precondition", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 22631, ArchAMD64)
		env.proc.setRows(matchingRow(testPackageName, testPublisher, testPackageVersion, `C:\Other Location`))
		items, err := env.a.Compile(ctx, integration.Desired{ContextMenu: true})
		if err != nil {
			t.Fatalf("Compile: %v", err)
		}
		var target integration.Item
		for _, item := range items {
			if strings.HasPrefix(string(item.ID), msixItemPrefix) {
				target = item
			}
		}
		if target.ID == "" {
			t.Fatal("package target missing")
		}
		live := packageItemFromInspect(t, env.a)
		if live.ID == "" {
			t.Fatal("existing package not reported")
		}
		if live.Value == target.Value {
			t.Fatal("external location mismatch was not represented in the live item value")
		}
		if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationUpdate, Item: target, Expect: expectValue(live)}); err != nil {
			t.Fatalf("update external location: %v", err)
		}
		rows := env.proc.rowsSnapshot()
		if len(rows) != 1 || !windowsPathsEqual(rows[0].InstallLocation, testInstallDir) {
			t.Fatalf("package external location not updated: %+v", rows)
		}
	})
}

// TestMutateDiscoveryMetadataFailureRollback drives real fault traces through
// the injected registry: a failure after metadata was written must not leave
// the value live, must roll back metadata only when no own value is live, and
// any leftover metadata must stay observable and cleanable (never a silent
// write-then-nil).
func TestMutateDiscoveryMetadataFailureRollback(t *testing.T) {
	ctx := context.Background()
	create := func(t *testing.T, env *testEnv, item integration.Item) error {
		t.Helper()
		return env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: item, Expect: expectAbsent()})
	}
	t.Run("marker write failure rolls back earlier markers", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z", "zip"), 19045, ArchAMD64)
		cmd := mustOpenWithItem(t, env.a.cfg, "zip", progIDCommandKey("zip"), "")
		env.reg.beforeSet = func(_ context.Context, _ *fakeRegistry, key, name string, _ RegistryValue) error {
			if key == markerValuesKey && name == "zip" {
				return errors.New("marker zip write failed")
			}
			return nil
		}
		if err := create(t, env, cmd); err == nil {
			t.Fatal("marker write failure must fail the mutation")
		}
		for _, name := range []string{"7z", "zip"} {
			if _, ok := env.reg.getRaw(markerValuesKey, name); ok {
				t.Fatalf("marker %s remains after rollback", name)
			}
		}
		if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
			t.Fatal("index written despite marker failure")
		}
		if _, ok := env.reg.getRaw(progIDCommandKey("zip"), ""); ok {
			t.Fatal("value written despite marker failure")
		}
	})
	t.Run("index write failure rolls back markers", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z", "zip"), 19045, ArchAMD64)
		cmd := mustOpenWithItem(t, env.a.cfg, "7z", progIDCommandKey("7z"), "")
		env.reg.beforeSet = func(_ context.Context, _ *fakeRegistry, key, name string, _ RegistryValue) error {
			if key == integrationKeyPath && name == indexExtensionsID {
				return errors.New("index write failed")
			}
			return nil
		}
		if err := create(t, env, cmd); err == nil {
			t.Fatal("index write failure must fail the mutation")
		}
		for _, name := range []string{"7z", "zip"} {
			if _, ok := env.reg.getRaw(markerValuesKey, name); ok {
				t.Fatalf("marker %s remains after index failure rollback", name)
			}
		}
		if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
			t.Fatal("index exists despite failed index write")
		}
		if _, ok := env.reg.getRaw(progIDCommandKey("7z"), ""); ok {
			t.Fatal("value written despite index failure")
		}
	})
	t.Run("value failure rolls back metadata when nothing is live", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
		cmd := mustOpenWithItem(t, env.a.cfg, "7z", progIDCommandKey("7z"), "")
		env.reg.beforeSet = func(_ context.Context, _ *fakeRegistry, key, name string, _ RegistryValue) error {
			if key == progIDCommandKey("7z") && name == "" {
				return errors.New("value write failed")
			}
			return nil
		}
		if err := create(t, env, cmd); err == nil {
			t.Fatal("value write failure must fail the mutation")
		}
		if _, ok := env.reg.getRaw(markerValuesKey, "7z"); ok {
			t.Fatal("marker remains after value failure rollback")
		}
		if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
			t.Fatal("index remains after value failure rollback")
		}
		if _, ok := env.reg.getRaw(progIDCommandKey("7z"), ""); ok {
			t.Fatal("value exists despite failed write")
		}
	})
	t.Run("value failure keeps metadata while another value is live", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z", "zip"), 19045, ArchAMD64)
		live := mustOpenWithItem(t, env.a.cfg, "7z", progIDCommandKey("7z"), "")
		if err := create(t, env, live); err != nil {
			t.Fatalf("create live value: %v", err)
		}
		failing := mustOpenWithItem(t, env.a.cfg, "zip", progIDCommandKey("zip"), "")
		env.reg.beforeSet = func(_ context.Context, _ *fakeRegistry, key, name string, _ RegistryValue) error {
			if key == progIDCommandKey("zip") && name == "" {
				return errors.New("value write failed")
			}
			return nil
		}
		if err := create(t, env, failing); err == nil {
			t.Fatal("value write failure must fail the mutation")
		}
		for _, name := range []string{"7z", "zip"} {
			if _, ok := env.reg.getRaw(markerValuesKey, name); !ok {
				t.Fatalf("metadata marker %s was dropped while a value is live", name)
			}
		}
		if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); !ok {
			t.Fatal("index was dropped while a value is live")
		}
		env.reg.beforeSet = nil
		if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: live, Expect: expectValue(live)}); err != nil {
			t.Fatalf("delete live value: %v", err)
		}
		for _, name := range []string{"7z", "zip"} {
			if _, ok := env.reg.getRaw(markerValuesKey, name); ok {
				t.Fatalf("marker %s remains after last live value is gone", name)
			}
		}
		if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
			t.Fatal("index remains after last live value is gone")
		}
	})
	t.Run("rollback failure leaves discoverable marker residue", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
		cmd := mustOpenWithItem(t, env.a.cfg, "7z", progIDCommandKey("7z"), "")
		env.reg.beforeSet = func(_ context.Context, _ *fakeRegistry, key, name string, _ RegistryValue) error {
			if key == progIDCommandKey("7z") && name == "" {
				return errors.New("value write failed")
			}
			return nil
		}
		failedDelete := false
		env.reg.beforeDelete = func(_ context.Context, _ *fakeRegistry, key, name string) error {
			if key == markerValuesKey && name == "7z" && !failedDelete {
				failedDelete = true
				return errors.New("rollback marker delete failed")
			}
			return nil
		}
		if err := create(t, env, cmd); err == nil {
			t.Fatal("value write failure must fail the mutation")
		}
		if !failedDelete {
			t.Fatal("real fault trace did not exercise rollback failure")
		}
		if _, ok := env.reg.getRaw(markerValuesKey, "7z"); !ok {
			t.Fatal("marker residue expected after failed rollback")
		}
		if _, ok := env.reg.getRaw(progIDCommandKey("7z"), ""); ok {
			t.Fatal("value must not be live after failed write")
		}
		snap, err := env.a.Inspect(ctx)
		if err != nil || len(snap.Items) != 0 {
			t.Fatalf("Inspect with marker residue = %d items, err=%v", len(snap.Items), err)
		}
		info, err := env.a.Info(ctx)
		if err != nil {
			t.Fatalf("Info with marker residue: %v", err)
		}
		if info.OpenWith.Blocked != nil {
			t.Fatalf("orphan metadata must not block: %+v", info.OpenWith.Blocked)
		}
		found := false
		for _, note := range info.OpenWith.Notes {
			if note.Code == ReasonOpenWithOrphanMetadata {
				found = true
			}
		}
		if !found {
			t.Fatalf("orphan metadata note missing: %+v", info.OpenWith.Notes)
		}
		env.reg.beforeSet = nil
		env.reg.beforeDelete = nil
		if err := create(t, env, cmd); err != nil {
			t.Fatalf("re-apply after residue: %v", err)
		}
		if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: cmd, Expect: expectValue(cmd)}); err != nil {
			t.Fatalf("cleanup after re-apply: %v", err)
		}
		if _, ok := env.reg.getRaw(markerValuesKey, "7z"); ok {
			t.Fatal("marker residue not cleaned by later cycle")
		}
		if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
			t.Fatal("index residue not cleaned by later cycle")
		}
	})
	t.Run("rollback failure leaves discoverable index residue", func(t *testing.T) {
		env := newTestEnv(t, testManifest("7z"), 19045, ArchAMD64)
		cmd := mustOpenWithItem(t, env.a.cfg, "7z", progIDCommandKey("7z"), "")
		env.reg.beforeSet = func(_ context.Context, _ *fakeRegistry, key, name string, _ RegistryValue) error {
			if key == progIDCommandKey("7z") && name == "" {
				return errors.New("value write failed")
			}
			return nil
		}
		failedDelete := false
		env.reg.beforeDelete = func(_ context.Context, _ *fakeRegistry, key, name string) error {
			if key == integrationKeyPath && name == indexExtensionsID && !failedDelete {
				failedDelete = true
				return errors.New("rollback index delete failed")
			}
			return nil
		}
		if err := create(t, env, cmd); err == nil {
			t.Fatal("value write failure must fail the mutation")
		}
		if !failedDelete {
			t.Fatal("real fault trace did not exercise index rollback failure")
		}
		if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); !ok {
			t.Fatal("index residue expected after failed rollback")
		}
		if _, ok := env.reg.getRaw(markerValuesKey, "7z"); ok {
			t.Fatal("markers should have been rolled back before index rollback")
		}
		info, err := env.a.Info(ctx)
		if err != nil {
			t.Fatalf("Info with index residue: %v", err)
		}
		found := false
		for _, note := range info.OpenWith.Notes {
			if note.Code == ReasonOpenWithOrphanMetadata {
				found = true
			}
		}
		if !found {
			t.Fatalf("index residue note missing: %+v", info.OpenWith.Notes)
		}
		if _, err := env.a.Inspect(ctx); err != nil {
			t.Fatalf("Inspect with index residue: %v", err)
		}
		env.reg.beforeSet = nil
		env.reg.beforeDelete = nil
		if err := create(t, env, cmd); err != nil {
			t.Fatalf("re-apply after index residue: %v", err)
		}
		if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: cmd, Expect: expectValue(cmd)}); err != nil {
			t.Fatalf("cleanup after re-apply: %v", err)
		}
		if _, ok := env.reg.getRaw(integrationKeyPath, indexExtensionsID); ok {
			t.Fatal("index residue not cleaned by later cycle")
		}
	})
}
