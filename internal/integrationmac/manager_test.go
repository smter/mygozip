package integrationmac

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mygozip/internal/integration"
)

func planApply(t *testing.T, m *integration.Manager, desired integration.Desired) (integration.Plan, integration.Result, error) {
	t.Helper()
	plan, err := m.Plan(context.Background(), desired)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	res, err := m.Apply(context.Background(), plan, confirmFor(t, plan))
	return plan, res, err
}

func cleanupAll(t *testing.T, m *integration.Manager) (integration.Plan, integration.Result, error) {
	t.Helper()
	plan, err := m.PlanCleanup(context.Background())
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	res, err := m.Cleanup(context.Background(), plan, confirmFor(t, plan))
	return plan, res, err
}

func TestManagerApplyEnableDisableAndCleanup(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	m := f.manager(t)
	state, err := m.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if state.ContextMenu.Status != integration.StatusOff {
		t.Fatalf("initial ContextMenu = %+v, want off", state.ContextMenu)
	}
	if state.OpenWith.Status != integration.StatusReadOnly || !state.OpenWith.Active || !state.OpenWith.ReadOnly {
		t.Fatalf("OpenWith = %+v, want active readOnly", state.OpenWith)
	}
	// Enable the context menu.
	f.resetCommands()
	desired := integration.Desired{ContextMenu: true}
	plan, res, err := planApply(t, m, desired)
	if err != nil {
		t.Fatalf("Apply enable: %v (result %+v)", err, res)
	}
	if !res.Complete || len(plan.Blockers) != 0 {
		t.Fatalf("enable result = %+v plan blockers = %+v", res, plan.Blockers)
	}
	if len(plan.Steps) != 2 {
		t.Fatalf("enable plan steps = %+v, want election+policy", plan.Steps)
	}
	if f.sys.matches[0].Election != electionUse {
		t.Fatalf("election = %q, want use", f.sys.matches[0].Election)
	}

	if !f.sys.policy.PolicyPresent || f.sys.policy.Marker != SelfMarkerValue || !f.sys.policy.MarkerPresent {
		t.Fatalf("policy state = %+v", f.sys.policy)
	}
	wantVersion, _ := parseGeneratedManifest(f.manifest)
	wantPolicy, _ := integration.ResolvePolicy(desired, wantVersion)
	wantBytes, _ := integration.MarshalPolicy(wantPolicy)
	if f.sys.policy.Policy != string(wantBytes) {
		t.Fatalf("stored policy is not canonical ResolvePolicy output")
	}
	kinds := f.commandKinds()
	if countKind(kinds, CmdPluginkitElectUse) != 1 {
		t.Fatalf("commands = %v, want one elect use", kinds)
	}
	if countKind(kinds, CmdPluginkitElectIgnore) != 0 || countKind(kinds, CmdPluginkitRemove) != 0 || countKind(kinds, CmdLSRegisterUnregister) != 0 {
		t.Fatalf("enable ran uninstall-ish commands: %v", kinds)
	}
	if countKind(kinds, CmdDefaultsWrite) != 0 || countKind(kinds, CmdDefaultsDelete) != 0 || countKind(kinds, CmdLSRegisterUnregister) != 0 {
		t.Fatalf("tests must not use real defaults/LS commands: %v", kinds)
	}
	state, err = m.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if state.ContextMenu.Status != integration.StatusApplied || !state.ContextMenu.Active || state.ContextMenu.NeedsReapply {
		t.Fatalf("applied ContextMenu = %+v", state.ContextMenu)
	}
	// Ownership log stores fingerprints, not the policy value.
	logBytes, rerr := os.ReadFile(filepath.Join(f.stateDir, "integration-state.json"))
	if rerr != nil {
		t.Fatalf("read ownership log: %v", rerr)
	}
	if strings.Contains(string(logBytes), `"language"`) || strings.Contains(string(logBytes), `"commandIDs"`) || strings.Contains(string(logBytes), string(wantBytes)) {
		t.Fatalf("ownership log leaked a policy value")
	}
	if !strings.Contains(string(logBytes), "\"fingerprint\":\"sha256:") {
		t.Fatalf("ownership log has no fingerprints: %s", logBytes)
	}
	// Idempotent apply: no steps and no new mutations.
	f.resetCommands()
	plan2, res2, err := planApply(t, m, desired)
	if err != nil || !res2.Complete {
		t.Fatalf("idempotent Apply: %v %+v", err, res2)
	}
	if len(plan2.Steps) != 0 || len(plan2.Blockers) != 0 {
		t.Fatalf("idempotent plan = %+v", plan2)
	}
	if countKind(f.commandKinds(), CmdPluginkitElectUse) != 0 || len(f.store.writes) != 1 {
		t.Fatalf("idempotent apply mutated: commands=%v store writes=%d", f.commandKinds(), len(f.store.writes))
	}
	// Disable through Apply(ContextMenu=false): ignore election and delete the
	// owned policy key only. It must NOT run pluginkit -r or lsregister -u.
	f.resetCommands()
	_, res, err = planApply(t, m, integration.Desired{ContextMenu: false})
	if err != nil || !res.Complete {
		t.Fatalf("Apply disable: %v %+v", err, res)
	}
	if f.sys.matches[0].Election != electionIgnore {
		t.Fatalf("election after disable = %q, want ignore", f.sys.matches[0].Election)
	}
	if f.sys.policy.PolicyPresent || f.store.deletes != 1 {
		t.Fatalf("policy after disable = %+v deletes=%d", f.sys.policy, f.store.deletes)
	}
	kinds = f.commandKinds()
	if countKind(kinds, CmdPluginkitElectIgnore) != 1 {
		t.Fatalf("commands after disable = %v, want one ignore", kinds)
	}
	if countKind(kinds, CmdPluginkitRemove) != 0 || countKind(kinds, CmdLSRegisterUnregister) != 0 {
		t.Fatalf("disable unregistered the app/extension (must not): %v", kinds)
	}
	if len(f.sys.matches) != 1 {
		t.Fatalf("disable removed the PlugInKit registration: %+v", f.sys.matches)
	}
	state, err = m.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if state.ContextMenu.Status != integration.StatusOff || state.ContextMenu.Active {
		t.Fatalf("disabled ContextMenu = %+v", state.ContextMenu)
	}
	if state.OpenWith.Status != integration.StatusReadOnly || !state.OpenWith.Active {
		t.Fatalf("OpenWith affected by disable: %+v", state.OpenWith)
	}
	// Enable again, then Cleanup: still only ignore + delete policy; the
	// uninstall registration commands are a separate explicit API.
	if _, _, err := planApply(t, m, desired); err != nil {
		t.Fatalf("re-enable: %v", err)
	}
	f.resetCommands()
	cleanupPlan, res, err := cleanupAll(t, m)
	if err != nil || !res.Complete {
		t.Fatalf("Cleanup: %v %+v", err, res)
	}
	if !hasFinding(cleanupPlan.Warnings, integration.CodeNotRemovedReadOnly, integration.ComponentOpenWith) {
		t.Fatalf("cleanup warnings missing notRemovedReadOnly: %+v", cleanupPlan.Warnings)
	}
	if f.sys.policy.PolicyPresent || f.sys.matches[0].Election != electionIgnore {
		t.Fatalf("cleanup state: policy=%+v election=%q", f.sys.policy, f.sys.matches[0].Election)
	}
	kinds = f.commandKinds()
	if countKind(kinds, CmdPluginkitRemove) != 0 || countKind(kinds, CmdLSRegisterUnregister) != 0 {
		t.Fatalf("core Cleanup must not run uninstall registration commands: %v", kinds)
	}
	if countKind(kinds, CmdPluginkitElectIgnore) != 1 {
		t.Fatalf("core Cleanup commands = %v, want one ignore", kinds)
	}
	// Registration cleanup is a separate explicit flow after core Cleanup.
	_, _ = m.Inspect(ctx)
	regPlan, err := f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f.stateDir})
	if err != nil {
		t.Fatalf("PlanRegistrationCleanup: %v", err)
	}
	if len(regPlan.Steps) != 2 || regPlan.Steps[0].Op != RegistrationCleanupStepPluginkitRemove || regPlan.Steps[1].Op != RegistrationCleanupStepLSRegisterUnregister {
		t.Fatalf("registration plan steps = %+v", regPlan.Steps)
	}
	if regPlan.Steps[0].Target != f.appex || regPlan.Steps[1].Target != f.bundle {
		t.Fatalf("registration plan targets = %+v", regPlan.Steps)
	}
	if regPlan.TeamID != testTeamID || regPlan.Election != string(electionIgnore) || len(regPlan.Matches) != 1 {
		t.Fatalf("registration plan identity = %+v", regPlan)
	}
	f.resetCommands()
	regRes, err := f.adapter.RemoveOwnedRegistration(ctx, regPlan, integration.Confirmation{Explicit: true, PlanDigest: regPlan.Digest})
	if err != nil || !regRes.Complete {
		t.Fatalf("RemoveOwnedRegistration: %v %+v", err, regRes)
	}
	if len(regRes.Steps) != 2 || !regRes.Steps[0].Executed || !regRes.Steps[1].Executed {
		t.Fatalf("registration outcomes = %+v", regRes.Steps)
	}
	if len(f.sys.matches) != 0 {
		t.Fatalf("registration still present after cleanup: %+v", f.sys.matches)
	}
	kinds = f.commandKinds()
	if countKind(kinds, CmdPluginkitRemove) != 1 || countKind(kinds, CmdLSRegisterUnregister) != 1 {
		t.Fatalf("registration cleanup commands = %v", kinds)
	}
	for _, cmd := range f.sys.commands {
		if cmd.Kind == CmdPluginkitRemove && cmd.Args[1] != f.appex {
			t.Fatalf("pluginkit -r target = %q, want self appex", cmd.Args[1])
		}
		if cmd.Kind == CmdLSRegisterUnregister && cmd.Args[1] != f.bundle {
			t.Fatalf("lsregister -u target = %q, want self app", cmd.Args[1])
		}
	}
	// The static Open With declaration is still present after all cleanup;
	// only removing the app removes it.
	state, _ = m.Inspect(ctx)
	if state.OpenWith.Status != integration.StatusReadOnly || !state.OpenWith.Active {
		t.Fatalf("OpenWith after cleanup = %+v", state.OpenWith)
	}
}

func hasFinding(findings []integration.Finding, code string, component integration.Component) bool {
	for _, finding := range findings {
		if finding.Code == code && finding.Component == component {
			return true
		}
	}
	return false
}

func TestManagerPreservesExternalChanges(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	m := f.manager(t)
	if _, _, err := planApply(t, m, integration.Desired{ContextMenu: true}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	// External election change (e.g. System Settings): the live election item
	// disappears; policy is still owned.
	f.sys.matches[0].Election = electionIgnore
	state, err := m.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if state.ContextMenu.Status != integration.StatusPartial || !state.ContextMenu.Active {
		t.Fatalf("state after external election change = %+v", state.ContextMenu)
	}
	f.resetCommands()
	plan, res, err := planApply(t, m, integration.Desired{ContextMenu: true})
	if err != nil || !res.Complete {
		t.Fatalf("re-apply after external election change: %v %+v", err, res)
	}
	if len(plan.Steps) != 1 || plan.Steps[0].Item.ID != integration.ItemID(ElectionItemID) {
		t.Fatalf("re-apply plan = %+v, want only election create", plan.Steps)
	}
	if f.sys.matches[0].Election != electionUse {
		t.Fatalf("election not restored: %q", f.sys.matches[0].Election)
	}
	// External policy value change with our marker: preserved, reported as drift.
	other := `{"v":1,"manifestVersion":"sha256:` + strings.Repeat("b", 64) + `","language":"en","legacyExtras":false,"commandIDs":["archive.open"]}`
	f.sys.policy.Policy = other
	reads := f.store.reads
	writes := len(f.store.writes)
	deletes := f.store.deletes
	plan, res, err = planApply(t, m, integration.Desired{ContextMenu: true})
	if err == nil || res.Complete {
		t.Fatalf("apply over drifted policy must be incomplete: err=%v res=%+v", err, res)
	}
	if !errors.Is(err, integration.ErrIncomplete) {
		t.Fatalf("error = %v, want ErrIncomplete", err)
	}
	if !hasFinding(plan.Blockers, integration.CodeOwnershipChanged, integration.ComponentContextMenu) {
		t.Fatalf("plan blockers = %+v", plan.Blockers)
	}
	if len(plan.Steps) != 0 {
		t.Fatalf("drifted policy produced steps: %+v", plan.Steps)
	}
	if f.sys.policy.Policy != other || len(f.store.writes) != writes || f.store.deletes != deletes {
		t.Fatalf("drifted policy was modified")
	}
	if f.store.reads == reads {
		t.Fatalf("expected observations during apply")
	}
	// The drifted policy claim was released by the apply reconciliation and the
	// external value was preserved. A later cleanup only removes the remaining
	// owned election claim and still never deletes the drifted policy.
	logBytes, rerr := os.ReadFile(filepath.Join(f.stateDir, "integration-state.json"))
	if rerr != nil {
		t.Fatalf("read ownership log: %v", rerr)
	}
	if strings.Contains(string(logBytes), `"id":"policy"`) {
		t.Fatalf("drifted policy claim was not released: %s", logBytes)
	}
	f.resetCommands()
	cleanupPlan, res, err := cleanupAll(t, m)
	if err != nil || !res.Complete {
		t.Fatalf("cleanup after drift released the claim: %v %+v", err, res)
	}
	if len(cleanupPlan.Blockers) != 0 {
		t.Fatalf("cleanup blockers = %+v", cleanupPlan.Blockers)
	}
	if f.sys.policy.Policy != other || f.store.deletes != deletes {
		t.Fatalf("cleanup deleted or changed an externally modified policy")
	}
	if f.sys.matches[0].Election != electionIgnore {
		t.Fatalf("owned election not ignored during cleanup")
	}
	if countKind(f.commandKinds(), CmdPluginkitRemove) != 0 || countKind(f.commandKinds(), CmdLSRegisterUnregister) != 0 {
		t.Fatalf("cleanup ran registration commands for a drifted item: %v", f.commandKinds())
	}
	// Unowned policy present from the start: preserved, blocker, no overwrite.
	f2 := newFixture(t)
	m2 := f2.manager(t)
	f2.sys.policy = PolicyState{Policy: other, PolicyPresent: true}
	plan, res, err = planApply(t, m2, integration.Desired{ContextMenu: true})
	if err == nil || res.Complete {
		t.Fatalf("unowned policy apply must be incomplete: %v %+v", err, res)
	}
	if !hasFinding(plan.Blockers, integration.CodeUnownedItem, integration.ComponentContextMenu) {
		t.Fatalf("unowned blockers = %+v", plan.Blockers)
	}
	if f2.sys.policy.Policy != other || len(f2.store.writes) != 0 {
		t.Fatalf("unowned policy was overwritten")
	}
	if f2.sys.matches[0].Election != electionUse {
		t.Fatalf("election create should still have happened: %q", f2.sys.matches[0].Election)
	}
	if _, res, err = cleanupAll(t, m2); err != nil || !res.Complete {
		t.Fatalf("cleanup of owned election with unowned policy: %v %+v", err, res)
	}
	if f2.sys.policy.Policy != other || f2.store.deletes != 0 {
		t.Fatalf("cleanup touched an unowned policy")
	}
}

func TestManagerForeignOrAmbiguousElectionNeverTouched(t *testing.T) {
	f := newFixture(t)
	m := f.manager(t)
	if _, _, err := planApply(t, m, integration.Desired{ContextMenu: true}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	// Another copy of the app becomes the registered instance.
	f.sys.matches[0].Path = "/Applications/Other.app/Contents/PlugIns/MyGoZipFinder.appex"
	f.sys.matches[0].Election = electionUse
	f.resetCommands()
	info, err := f.adapter.Info(context.Background())
	if err != nil || info.ContextMenu.Blocked == nil || info.ContextMenu.Blocked.Code != ReasonExtensionIdentityConflict {
		t.Fatalf("Info = %+v err=%v, want extensionIdentityConflict", info, err)
	}
	plan, res, err := planApply(t, m, integration.Desired{ContextMenu: true})
	if err == nil || res.Complete {
		t.Fatalf("apply with foreign election must be incomplete: %v %+v", err, res)
	}
	if !hasFinding(plan.Blockers, integration.CodeComponentBlocked, integration.ComponentContextMenu) {
		t.Fatalf("plan blockers = %+v", plan.Blockers)
	}
	if len(plan.Steps) != 0 {
		t.Fatalf("blocked apply planned steps: %+v", plan.Steps)
	}
	if countKind(f.commandKinds(), CmdPluginkitElectIgnore) != 0 || countKind(f.commandKinds(), CmdPluginkitElectUse) != 0 {
		t.Fatalf("blocked apply ran election commands: %v", f.commandKinds())
	}
	if f.sys.matches[0].Election != electionUse || f.sys.matches[0].Path != "/Applications/Other.app/Contents/PlugIns/MyGoZipFinder.appex" {
		t.Fatalf("foreign election was modified")
	}
	// Registration cleanup refuses while a foreign path is listed.
	if _, err := f.adapter.PlanRegistrationCleanup(context.Background(), RegistrationCleanupRequest{StateDir: f.stateDir}); !errors.Is(err, ErrSelfIdentity) {
		t.Fatalf("PlanRegistrationCleanup foreign error = %v, want ErrSelfIdentity", err)
	}
}

func TestManagerPartialMutationErrorsBindResidualOrUnknown(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	if _, _, err := planApply(t, f.manager(t), integration.Desired{ContextMenu: true}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	// Disable and capture the create path by resetting the election to ignore
	// while keeping ownership claims.
	f.sys.matches[0].Election = electionIgnore
	// Election create whose command changed the election and then returned a
	// runner error: the adapter must bind the observed residual snapshot.
	f.sys.errAfter[CmdPluginkitElectUse] = errors.New("elect boom")
	live, _, err := f.adapter.inspectWithObs(ctx)
	if err != nil {
		t.Fatalf("inspectWithObs: %v", err)
	}
	if _, ok := findItem(live, integration.ComponentContextMenu, integration.ItemID(ElectionItemID)); ok {
		t.Fatalf("precondition: election must be absent before create")
	}
	err = f.adapter.Mutate(ctx, integration.Mutation{
		Op:     integration.MutationCreate,
		Item:   integration.Item{Component: integration.ComponentContextMenu, ID: integration.ItemID(ElectionItemID), Value: ElectionUse},
		Expect: integration.Precondition{Present: false},
	})
	var partial *integration.PartialMutationError
	if !errors.As(err, &partial) {
		t.Fatalf("error = %v, want PartialMutationError", err)
	}
	snapshot, ok := partial.MutationResidualSnapshot()
	if !ok || snapshot.Component != integration.ComponentContextMenu || snapshot.ID != integration.ItemID(ElectionItemID) || snapshot.Value != ElectionUse {
		t.Fatalf("residual snapshot = %+v ok=%v", snapshot, ok)
	}
	if f.sys.matches[0].Election != electionUse {
		t.Fatalf("test precondition: election should be use after failed command")
	}
	delete(f.sys.errAfter, CmdPluginkitElectUse)
	// A failure with unobservable post-state returns a plain error (unknown),
	// never a bool-only attestation.
	f.sys.errAfter[CmdPluginkitElectIgnore] = errors.New("ignore boom")
	f.sys.afterState = func(s *fakeSystem, cmd Command) {
		if cmd.Kind == CmdPluginkitElectIgnore {
			raw := "garbage\n"
			s.pluginkitRaw = &raw
		}
	}
	err = f.adapter.Mutate(ctx, integration.Mutation{
		Op:     integration.MutationDelete,
		Item:   integration.Item{Component: integration.ComponentContextMenu, ID: integration.ItemID(ElectionItemID), Value: ElectionUse},
		Expect: integration.Precondition{Present: true, Value: ElectionUse},
	})
	if err == nil {
		t.Fatalf("delete with unobservable post-state returned nil")
	}
	if errors.As(err, &partial) {
		t.Fatalf("unknown post-state was attested as PartialMutationError: %v", err)
	}
	if errors.Is(err, integration.ErrPrecondition) {
		t.Fatalf("unknown post-state was classified as ErrPrecondition")
	}
	f.sys.afterState = nil
	f.sys.pluginkitRaw = nil
	delete(f.sys.errAfter, CmdPluginkitElectIgnore)
	// Restore election for the manager-level policy partial test.
	f.sys.matches[0].Election = electionIgnore

	// Policy create whose write applied but returned an error: adapter attests
	// the exact observed item; the manager rolls back and reports incomplete.
	f2 := newFixture(t)
	m2 := f2.manager(t)
	f2.store.writeErr = errors.New("write boom")
	f2.store.writeStill = true
	plan, res, err := planApply(t, m2, integration.Desired{ContextMenu: true})
	if err == nil || res.Complete {
		t.Fatalf("partial write apply: err=%v res=%+v", err, res)
	}
	if !strings.Contains(err.Error(), "write boom") {
		t.Fatalf("error = %v, want write boom", err)
	}
	if f2.sys.policy.PolicyPresent {
		t.Fatalf("partial policy write was not rolled back: %+v", f2.sys.policy)
	}
	if f2.sys.matches[0].Election != electionIgnore {
		t.Fatalf("earlier election step should have been rolled back to ignore, got %q", f2.sys.matches[0].Election)
	}
	if len(plan.Steps) != 2 {
		t.Fatalf("plan steps = %+v", plan.Steps)
	}
	// Policy create error with an unreadable post-state: plain unknown error.
	f3 := newFixture(t)
	f3.store.readFailAfter = 1
	f3.store.writeErr = errors.New("write boom")
	err = f3.adapter.Mutate(ctx, integration.Mutation{
		Op:     integration.MutationCreate,
		Item:   integration.Item{Component: integration.ComponentContextMenu, ID: integration.ItemID(PolicyItemID), Value: string(mustPolicyBytes(t, f3))},
		Expect: integration.Precondition{Present: false},
	})
	if err == nil || errors.As(err, &partial) || errors.Is(err, integration.ErrPrecondition) {
		t.Fatalf("unobservable policy write error = %v, want plain error", err)
	}
}

func mustPolicyBytes(t *testing.T, f *fixture) []byte {
	t.Helper()
	version, err := parseGeneratedManifest(f.manifest)
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	policy, err := integration.ResolvePolicy(integration.Desired{ContextMenu: true}, version)
	if err != nil {
		t.Fatalf("ResolvePolicy: %v", err)
	}
	data, err := integration.MarshalPolicy(policy)
	if err != nil {
		t.Fatalf("MarshalPolicy: %v", err)
	}
	return data
}

func TestMutatePreconditionsAndMarkerGuards(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	policy := string(mustPolicyBytes(t, f))
	policyItem := integration.Item{Component: integration.ComponentContextMenu, ID: integration.ItemID(PolicyItemID), Value: policy}
	electionItem := integration.Item{Component: integration.ComponentContextMenu, ID: integration.ItemID(ElectionItemID), Value: ElectionUse}
	// Create with live item present -> ErrPrecondition and no state change.
	f.sys.policy = PolicyState{Policy: "preexisting", PolicyPresent: true}
	err := f.adapter.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: policyItem, Expect: integration.Precondition{Present: false}})
	if !errors.Is(err, integration.ErrPrecondition) || f.sys.policy.Policy != "preexisting" || len(f.store.writes) != 0 {
		t.Fatalf("create-present err=%v policy=%+v writes=%d", err, f.sys.policy, len(f.store.writes))
	}
	// Delete/update with stale expected value -> ErrPrecondition.
	err = f.adapter.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: policyItem, Expect: integration.Precondition{Present: true, Value: "other"}})
	if !errors.Is(err, integration.ErrPrecondition) || f.sys.policy.Policy != "preexisting" {
		t.Fatalf("delete mismatch err=%v", err)
	}
	// A policy written by another writer (foreign self marker) is preserved.
	f.sys.policy = PolicyState{Policy: policy, PolicyPresent: true, Marker: "com.other.app", MarkerPresent: true}
	err = f.adapter.Mutate(ctx, integration.Mutation{Op: integration.MutationUpdate, Item: policyItem, Expect: integration.Precondition{Present: true, Value: policy}})
	if !errors.Is(err, integration.ErrPrecondition) || f.sys.policy.Marker != "com.other.app" || len(f.store.writes) != 0 {
		t.Fatalf("foreign marker update err=%v policy=%+v writes=%d", err, f.sys.policy, len(f.store.writes))
	}
	// Policy update without our marker is preserved.
	f.sys.policy = PolicyState{Policy: policy, PolicyPresent: true}
	err = f.adapter.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: policyItem, Expect: integration.Precondition{Present: true, Value: policy}})
	if !errors.Is(err, integration.ErrPrecondition) || !f.sys.policy.PolicyPresent || f.store.deletes != 0 {
		t.Fatalf("unmarked policy delete err=%v policy=%+v deletes=%d", err, f.sys.policy, f.store.deletes)
	}
	// Create on the clean path writes marker+policy.
	f.sys.policy = PolicyState{}
	if err := f.adapter.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: policyItem, Expect: integration.Precondition{Present: false}}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if !f.sys.policy.PolicyPresent || f.sys.policy.Marker != SelfMarkerValue || f.sys.policy.Policy != policy {
		t.Fatalf("created policy = %+v", f.sys.policy)
	}
	// Election updates need the self extension identity; a foreign registration
	// makes create fail without running any command.
	f.sys.matches[0].Path = "/Applications/Other.app/Contents/PlugIns/MyGoZipFinder.appex"
	f.resetCommands()
	err = f.adapter.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: electionItem, Expect: integration.Precondition{Present: false}})
	if err == nil || !errors.Is(err, ErrSelfIdentity) {
		t.Fatalf("foreign election create err=%v, want ErrSelfIdentity", err)
	}
	if countKind(f.commandKinds(), CmdPluginkitElectUse) != 0 {
		t.Fatalf("foreign election create ran commands: %v", f.commandKinds())
	}
	// Unknown item / wrong component are rejected before any command.
	f.resetCommands()
	err = f.adapter.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: integration.Item{Component: integration.ComponentOpenWith, ID: "policy", Value: policy}, Expect: integration.Precondition{Present: false}})
	if !errors.Is(err, ErrUnsupportedItem) {
		t.Fatalf("openWith item error = %v, want ErrUnsupportedItem", err)
	}
	err = f.adapter.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: integration.Item{Component: integration.ComponentContextMenu, ID: "other", Value: "x"}, Expect: integration.Precondition{Present: false}})
	if !errors.Is(err, ErrUnsupportedItem) {
		t.Fatalf("unknown item error = %v, want ErrUnsupportedItem", err)
	}
	// Non-canonical or oversized policy values are rejected.
	f.sys.matches[0].Path = f.appex
	err = f.adapter.Mutate(ctx, integration.Mutation{Op: integration.MutationUpdate, Item: integration.Item{Component: integration.ComponentContextMenu, ID: integration.ItemID(PolicyItemID), Value: " " + policy}, Expect: integration.Precondition{Present: true, Value: policy}})
	if !errors.Is(err, ErrPolicyState) {
		t.Fatalf("non-canonical policy error = %v, want ErrPolicyState", err)
	}
}

func TestMutateElectionNoopAndExitFailureAreNotSuccess(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	electionItem := integration.Item{Component: integration.ComponentContextMenu, ID: integration.ItemID(ElectionItemID), Value: ElectionUse}
	// Command exits 0 but does not change the election: the adapter must not
	// report success (postcondition observation fails).
	f.sys.skipState[CmdPluginkitElectUse] = true
	err := f.adapter.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: electionItem, Expect: integration.Precondition{Present: false}})
	if err == nil {
		t.Fatalf("no-op election command reported success")
	}
	if errors.Is(err, integration.ErrPrecondition) {
		t.Fatalf("no-op postcondition was classified as ErrPrecondition: %v", err)
	}
	delete(f.sys.skipState, CmdPluginkitElectUse)
	// Non-zero exit after the state changed: attested residual snapshot.
	f.sys.exitAfter[CmdPluginkitElectUse] = 2
	err = f.adapter.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: electionItem, Expect: integration.Precondition{Present: false}})
	var partial *integration.PartialMutationError
	if !errors.As(err, &partial) {
		t.Fatalf("exit-after-change error = %v, want PartialMutationError", err)
	}
	if snapshot, ok := partial.MutationResidualSnapshot(); !ok || snapshot != electionItem {
		t.Fatalf("residual snapshot = %+v ok=%v", snapshot, ok)
	}
	delete(f.sys.exitAfter, CmdPluginkitElectUse)
	// Delete whose ignore command changed state then failed: delete absence is
	// the strict intended result observed by the core; the adapter returns a
	// plain error (no bool attestation, no Item snapshot).
	f.sys.matches[0].Election = electionUse
	f.sys.errAfter[CmdPluginkitElectIgnore] = errors.New("ignore boom")
	err = f.adapter.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: electionItem, Expect: integration.Precondition{Present: true, Value: ElectionUse}})
	if err == nil || errors.As(err, &partial) || errors.Is(err, integration.ErrPrecondition) {
		t.Fatalf("delete-after-change error = %v, want plain error", err)
	}
	if f.sys.matches[0].Election != electionIgnore {
		t.Fatalf("election after failed ignore = %q", f.sys.matches[0].Election)
	}
}

func TestMutateElectionNarrowRaceDetectedByPostInspect(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	// External actor flips the election to ignore right after -e use runs.
	f.sys.afterState = func(s *fakeSystem, cmd Command) {
		if cmd.Kind == CmdPluginkitElectUse {
			s.matches[0].Election = electionIgnore
		}
	}
	err := f.adapter.Mutate(ctx, integration.Mutation{
		Op:     integration.MutationCreate,
		Item:   integration.Item{Component: integration.ComponentContextMenu, ID: integration.ItemID(ElectionItemID), Value: ElectionUse},
		Expect: integration.Precondition{Present: false},
	})
	if err == nil {
		t.Fatalf("post-inspect race was reported as success")
	}
	var partial *integration.PartialMutationError
	if errors.As(err, &partial) {
		t.Fatalf("race result must not attest the self residual: %v", err)
	}
}

func TestCleanupFailureKeepsClaimForRetry(t *testing.T) {
	f := newFixture(t)
	m := f.manager(t)
	if _, _, err := planApply(t, m, integration.Desired{ContextMenu: true}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	// Policy deletion fails without changing anything: the election is ignored,
	// the policy claim stays and a retry can finish.
	f.store.deleteErr = errors.New("delete boom")
	plan, res, err := cleanupAll(t, m)
	if err == nil || res.Complete {
		t.Fatalf("cleanup with failed policy delete: %v %+v", err, res)
	}
	if !f.sys.policy.PolicyPresent {
		t.Fatalf("policy should still be present after failed delete")
	}
	if f.sys.matches[0].Election != electionIgnore {
		t.Fatalf("election should have been ignored before the policy step")
	}
	logBytes, rerr := os.ReadFile(filepath.Join(f.stateDir, "integration-state.json"))
	if rerr != nil {
		t.Fatalf("read log: %v", rerr)
	}
	if !strings.Contains(string(logBytes), `"id":"policy"`) || strings.Contains(string(logBytes), `"id":"election"`) {
		t.Fatalf("ownership log after partial cleanup = %s", logBytes)
	}
	if len(plan.Blockers) != 0 {
		t.Fatalf("unexpected blockers: %+v", plan.Blockers)
	}
	f.store.deleteErr = nil
	plan2, res, err := cleanupAll(t, m)
	if err != nil || !res.Complete {
		t.Fatalf("cleanup retry: %v %+v", err, res)
	}
	if len(plan2.Steps) != 1 || plan2.Steps[0].Op != integration.StepDelete || plan2.Steps[0].Item.ID != integration.ItemID(PolicyItemID) {
		t.Fatalf("retry plan steps = %+v", plan2.Steps)
	}
	if f.sys.policy.PolicyPresent {
		t.Fatalf("policy still present after retry")
	}
}

func TestCleanupDeleteErrorAfterRemovalReleasesClaim(t *testing.T) {
	f := newFixture(t)
	m := f.manager(t)
	if _, _, err := planApply(t, m, integration.Desired{ContextMenu: true}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	// The policy delete removes the key but returns an error: the adapter
	// attests the deletion (no Item snapshot); the manager keeps the deletion,
	// releases the claim and reports the command failure.
	f.store.deleteErr = errors.New("delete boom")
	f.store.deleteStill = true
	_, res, err := cleanupAll(t, m)
	if err == nil || res.Complete {
		t.Fatalf("cleanup with deleted-but-failed policy: %v %+v", err, res)
	}
	if f.sys.policy.PolicyPresent {
		t.Fatalf("policy was not deleted")
	}
	if f.sys.matches[0].Election != electionIgnore {
		t.Fatalf("election = %q, want ignore", f.sys.matches[0].Election)
	}
	logBytes, rerr := os.ReadFile(filepath.Join(f.stateDir, "integration-state.json"))
	if rerr != nil {
		t.Fatalf("read log: %v", rerr)
	}
	if strings.Contains(string(logBytes), `"id":"policy"`) {
		t.Fatalf("claim for deleted policy was not released: %s", logBytes)
	}
	// Retry is a no-op with no owned items.
	plan, res, err := cleanupAll(t, m)
	if err != nil || !res.Complete || len(plan.Steps) != 0 {
		t.Fatalf("retry after release: %v %+v steps=%+v", err, res, plan.Steps)
	}
}

func TestManagerPolicyUpdateAndRollback(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	m := f.manager(t)
	desiredA := integration.Desired{ContextMenu: true, Language: integration.LanguageEnglish, CommandIDs: []string{"archive.open"}}
	if _, _, err := planApply(t, m, desiredA); err != nil {
		t.Fatalf("apply A: %v", err)
	}
	policyA := f.sys.policy.Policy
	desiredB := integration.Desired{ContextMenu: true, Language: integration.LanguageChineseSimplified, CommandIDs: []string{"archive.open", "archive.test"}}
	f.resetCommands()
	plan, res, err := planApply(t, m, desiredB)
	if err != nil || !res.Complete {
		t.Fatalf("update B: %v %+v", err, res)
	}
	if len(plan.Steps) != 1 || plan.Steps[0].Op != integration.StepUpdate || plan.Steps[0].Item.ID != integration.ItemID(PolicyItemID) {
		t.Fatalf("update plan steps = %+v, want one policy update", plan.Steps)
	}
	policyB := f.sys.policy.Policy
	if policyB == policyA {
		t.Fatalf("policy did not change on update")
	}
	parsed, perr := integration.ParsePolicy([]byte(policyB))
	if perr != nil || parsed.Language != integration.LanguageChineseSimplified || strings.Join(parsed.CommandIDs, ",") != "archive.open,archive.test" {
		t.Fatalf("updated policy = %+v %v", parsed, perr)
	}
	if countKind(f.commandKinds(), CmdPluginkitElectUse) != 0 || countKind(f.commandKinds(), CmdPluginkitElectIgnore) != 0 {
		t.Fatalf("policy update ran election commands: %v", f.commandKinds())
	}
	if len(f.store.writes) != 2 {
		t.Fatalf("store writes = %d, want 2", len(f.store.writes))
	}
	// Update whose write applies but errors: attested residual snapshot, then
	// per-item rollback restores the previous owned value.
	desiredC := integration.Desired{ContextMenu: true, Language: integration.LanguageEnglish, CommandIDs: []string{"archive.open", "archive.test", "archive.extract"}}
	f.store.writeErr = errors.New("update boom")
	f.store.writeStill = true
	f.store.writeErrAt = 1
	f.store.writes = f.store.writes[:0]
	_, res, err = planApply(t, m, desiredC)
	if err == nil || res.Complete {
		t.Fatalf("update with partial error: %v %+v", err, res)
	}
	if !strings.Contains(err.Error(), "update boom") {
		t.Fatalf("error = %v, want update boom", err)
	}
	if f.sys.policy.Policy != policyB {
		t.Fatalf("rollback did not restore previous policy")
	}
	if len(f.store.writes) != 2 {
		t.Fatalf("expected failed update write + rollback write, got %d", len(f.store.writes))
	}
	state, serr := m.Inspect(ctx)
	if serr != nil {
		t.Fatalf("Inspect: %v", serr)
	}
	if state.ContextMenu.Status != integration.StatusApplied {
		t.Fatalf("state after rollback = %+v, want applied", state.ContextMenu)
	}
	f.store.writeErr = nil
	f.store.writeErrAt = 0
	if _, _, err := planApply(t, m, desiredC); err != nil {
		t.Fatalf("retry update C: %v", err)
	}
	parsed, _ = integration.ParsePolicy([]byte(f.sys.policy.Policy))
	if strings.Join(parsed.CommandIDs, ",") != "archive.open,archive.test,archive.extract" {
		t.Fatalf("retry policy = %+v", parsed)
	}
}

func TestMutateUpdatePreconditionUsesExpectedLiveValue(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	version, err := parseGeneratedManifest(f.manifest)
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	oldPolicy, _ := integration.ResolvePolicy(integration.Desired{ContextMenu: true, CommandIDs: []string{"archive.open"}}, version)
	oldBytes, _ := integration.MarshalPolicy(oldPolicy)
	newPolicy, _ := integration.ResolvePolicy(integration.Desired{ContextMenu: true, CommandIDs: []string{"archive.open", "archive.test"}}, version)
	newBytes, _ := integration.MarshalPolicy(newPolicy)
	f.sys.policy = PolicyState{Policy: string(oldBytes), PolicyPresent: true, Marker: SelfMarkerValue, MarkerPresent: true}
	item := integration.Item{Component: integration.ComponentContextMenu, ID: integration.ItemID(PolicyItemID), Value: string(newBytes)}
	// Wrong expected value: precondition failure, no write.
	err = f.adapter.Mutate(ctx, integration.Mutation{Op: integration.MutationUpdate, Item: item, Expect: integration.Precondition{Present: true, Value: string(newBytes)}})
	if !errors.Is(err, integration.ErrPrecondition) || f.sys.policy.Policy != string(oldBytes) || len(f.store.writes) != 0 {
		t.Fatalf("mismatched update err=%v policy changed=%v writes=%d", err, f.sys.policy.Policy != string(oldBytes), len(f.store.writes))
	}
	// Correct expected live value and different target value: success.
	err = f.adapter.Mutate(ctx, integration.Mutation{Op: integration.MutationUpdate, Item: item, Expect: integration.Precondition{Present: true, Value: string(oldBytes)}})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if f.sys.policy.Policy != string(newBytes) || f.sys.policy.Marker != SelfMarkerValue {
		t.Fatalf("updated policy = %+v", f.sys.policy)
	}
	// Rollback-shaped update (target old, expected new) also succeeds.
	back := integration.Item{Component: integration.ComponentContextMenu, ID: integration.ItemID(PolicyItemID), Value: string(oldBytes)}
	if err := f.adapter.Mutate(ctx, integration.Mutation{Op: integration.MutationUpdate, Item: back, Expect: integration.Precondition{Present: true, Value: string(newBytes)}}); err != nil {
		t.Fatalf("rollback update: %v", err)
	}
	if f.sys.policy.Policy != string(oldBytes) {
		t.Fatalf("rollback update policy = %q", f.sys.policy.Policy)
	}
}
