package integrationmac

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mygozip/internal/integration"
)

const emptyOwnershipLogTemplate = `{"schema":1,"platform":"darwin","appVersion":"1.0.0","manifestVersion":"%s","desired":{"openWith":false,"contextMenu":false},"entries":[]}` + "\n"

func writeOwnershipLog(t *testing.T, stateDir, content string) string {
	t.Helper()
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir state dir: %v", err)
	}
	path := filepath.Join(stateDir, "integration-state.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write ownership log: %v", err)
	}
	return path
}

func emptyOwnershipLog(t *testing.T, f *fixture) string {
	t.Helper()
	version, err := parseGeneratedManifest(f.manifest)
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	return strings.Replace(emptyOwnershipLogTemplate, "%s", version, 1)
}

func TestPlanRegistrationCleanupRequiresEvidenceAndIdentity(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	// No ownership log: never treat as owned.
	if _, err := f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f.stateDir}); !errors.Is(err, ErrRegistrationNotOwned) {
		t.Fatalf("missing log error = %v, want ErrRegistrationNotOwned", err)
	}
	logText := emptyOwnershipLog(t, f)
	logPath := writeOwnershipLog(t, f.stateDir, logText)
	sum := sha256.Sum256([]byte(logText))
	wantDigest := "sha256:" + hex.EncodeToString(sum[:])
	plan, err := f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f.stateDir})
	if err != nil {
		t.Fatalf("PlanRegistrationCleanup: %v", err)
	}
	if plan.Platform != Platform || plan.BundlePath != f.bundle || plan.AppexPath != f.appex || plan.ExtensionIdentifier != ExtensionBundleIdentifier || plan.TeamID != testTeamID {
		t.Fatalf("plan identity = %+v", plan)
	}
	if plan.OwnershipLogPath != logPath || plan.OwnershipLogDigest != wantDigest {
		t.Fatalf("plan ownership binding = %q %q", plan.OwnershipLogPath, plan.OwnershipLogDigest)
	}
	if plan.Election != string(electionIgnore) || len(plan.Matches) != 1 || plan.Matches[0].Path != f.appex || plan.Matches[0].Election != string(electionIgnore) {
		t.Fatalf("plan matches/election = %+v %q", plan.Matches, plan.Election)
	}
	if len(plan.Steps) != 2 || plan.Steps[0] != (RegistrationCleanupStep{Op: RegistrationCleanupStepPluginkitRemove, Target: f.appex}) || plan.Steps[1] != (RegistrationCleanupStep{Op: RegistrationCleanupStepLSRegisterUnregister, Target: f.bundle}) {
		t.Fatalf("plan steps = %+v", plan.Steps)
	}
	if !manifestVersionPattern.MatchString(plan.Digest) || len(plan.Warnings) == 0 {
		t.Fatalf("plan digest/warnings = %q %+v", plan.Digest, plan.Warnings)
	}
	// Deterministic recomputation.
	plan2, err := f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f.stateDir})
	if err != nil || plan2.Digest != plan.Digest {
		t.Fatalf("plan not deterministic: %v %q != %q", err, plan2.Digest, plan.Digest)
	}
	// Remaining ownership claims mean core Cleanup has not completed.
	version, _ := parseGeneratedManifest(f.manifest)
	claimed := `{"schema":1,"platform":"darwin","appVersion":"1.0.0","manifestVersion":"` + version + `","desired":{"openWith":false,"contextMenu":true},"entries":[{"component":"contextMenu","id":"election","fingerprint":"sha256:` + strings.Repeat("a", 64) + `"}]}` + "\n"
	writeOwnershipLog(t, f.stateDir, claimed)
	if _, err := f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f.stateDir}); !errors.Is(err, ErrRegistrationCleanupNotReady) {
		t.Fatalf("claimed log error = %v, want ErrRegistrationCleanupNotReady", err)
	}
	// Live election still in use also means core Cleanup has not run.
	writeOwnershipLog(t, f.stateDir, logText)
	f.sys.matches[0].Election = electionUse
	if _, err := f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f.stateDir}); !errors.Is(err, ErrRegistrationCleanupNotReady) {
		t.Fatalf("election in use error = %v, want ErrRegistrationCleanupNotReady", err)
	}
	f.sys.matches[0].Election = electionIgnore
	// Corrupt, foreign-platform, wrong-schema, linked, or incomplete logs are
	// never ownership evidence.
	badLogs := []string{
		"not json\n",
		`{"schema":1,"platform":"windows","appVersion":"1.0.0","manifestVersion":"m","desired":{"openWith":false,"contextMenu":false},"entries":[]}` + "\n",
		`{"schema":2,"platform":"darwin","appVersion":"1.0.0","manifestVersion":"m","desired":{"openWith":false,"contextMenu":false},"entries":[]}` + "\n",
		`{"schema":1,"platform":"darwin","appVersion":"1.0.0","desired":{"openWith":false,"contextMenu":false},"entries":[]}` + "\n",
		`{"schema":1,"platform":"darwin","appVersion":"1.0.0","manifestVersion":"","desired":{"openWith":false,"contextMenu":false},"entries":[]}` + "\n",
		`{"schema":1,"platform":"darwin","appVersion":"1.0.0","manifestVersion":"m","desired":{"contextMenu":false},"entries":[]}` + "\n",
		`{"schema":1,"platform":"darwin","appVersion":"1.0.0","manifestVersion":"sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","desired":{"openWith":false,"contextMenu":false},"entries":[]}` + "\n",
		logText + "trailing\n",
	}
	for i, bad := range badLogs {
		writeOwnershipLog(t, f.stateDir, bad)
		if _, err := f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f.stateDir}); !errors.Is(err, ErrRegistrationNotOwned) {
			t.Fatalf("bad log %d error = %v, want ErrRegistrationNotOwned", i, err)
		}
	}
	// Symlinked ownership log is rejected.
	if err := os.Remove(logPath); err != nil {
		t.Fatalf("remove log: %v", err)
	}
	real := filepath.Join(f.root, "real-log.json")
	if err := os.WriteFile(real, []byte(logText), 0o600); err != nil {
		t.Fatalf("write real log: %v", err)
	}
	if err := os.Symlink(real, logPath); err != nil {
		t.Fatalf("symlink log: %v", err)
	}
	if _, err := f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f.stateDir}); !errors.Is(err, ErrRegistrationNotOwned) {
		t.Fatalf("symlink log error = %v, want ErrRegistrationNotOwned", err)
	}
	os.Remove(logPath)
	writeOwnershipLog(t, f.stateDir, logText)
	// Foreign or duplicate registration paths, missing identity, and malformed
	// PlugInKit state refuse cleanup.
	f.sys.matches[0].Path = "/Applications/Other.app/Contents/PlugIns/MyGoZipFinder.appex"
	if _, err := f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f.stateDir}); !errors.Is(err, ErrSelfIdentity) {
		t.Fatalf("foreign path error = %v, want ErrSelfIdentity", err)
	}
	f.sys.matches[0].Path = f.appex
	f.sys.matches = append(f.sys.matches, f.sys.matches[0])
	if _, err := f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f.stateDir}); !errors.Is(err, ErrSelfIdentity) {
		t.Fatalf("duplicate path error = %v, want ErrSelfIdentity", err)
	}
	f.sys.matches = f.sys.matches[:1]
	f.sys.appexSig.AdHoc = true
	if _, err := f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f.stateDir}); !errors.Is(err, ErrSelfIdentity) {
		t.Fatalf("adhoc error = %v, want ErrSelfIdentity", err)
	}
	f.sys.appexSig.AdHoc = false
	raw := "garbage\n"
	f.sys.pluginkitRaw = &raw
	if _, err := f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f.stateDir}); !errors.Is(err, ErrObservation) {
		t.Fatalf("malformed pluginkit error = %v, want ErrObservation", err)
	}
	f.sys.pluginkitRaw = nil
	// No registered extension with valid ownership: only the LS step remains.
	f.sys.matches = nil
	noReg, err := f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f.stateDir})
	if err != nil {
		t.Fatalf("no-registration plan: %v", err)
	}
	if len(noReg.Steps) != 1 || noReg.Steps[0].Op != RegistrationCleanupStepLSRegisterUnregister || noReg.Election != "" {
		t.Fatalf("no-registration plan = %+v", noReg)
	}
	// A relative state directory is rejected.
	if _, err := f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: "relative/state"}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("relative state dir error = %v, want ErrInvalidConfig", err)
	}
}

func TestRemoveOwnedRegistrationBindingAndExecution(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	writeOwnershipLog(t, f.stateDir, emptyOwnershipLog(t, f))
	plan, err := f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f.stateDir})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	confirm := integration.Confirmation{Explicit: true, PlanDigest: plan.Digest}
	// Confirmation checks.
	f.resetCommands()
	if _, err := f.adapter.RemoveOwnedRegistration(ctx, plan, integration.Confirmation{Explicit: false, PlanDigest: plan.Digest}); !errors.Is(err, integration.ErrConfirmationRequired) {
		t.Fatalf("missing explicit error = %v", err)
	}
	if _, err := f.adapter.RemoveOwnedRegistration(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: "sha256:" + strings.Repeat("0", 64)}); !errors.Is(err, integration.ErrConfirmationMismatch) {
		t.Fatalf("wrong digest error = %v", err)
	}
	if len(f.commandsKindCount(CmdPluginkitRemove)) != 0 || len(f.commandsKindCount(CmdLSRegisterUnregister)) != 0 {
		t.Fatalf("confirmation failures ran cleanup commands: %v", f.commandKinds())
	}
	// Plan tampering and stale plans are rejected without executing commands.
	tampered := plan
	tampered.Steps = append([]RegistrationCleanupStep(nil), plan.Steps...)
	tampered.Steps[0].Target = "/Applications/Other.app/Contents/PlugIns/MyGoZipFinder.appex"
	if _, err := f.adapter.RemoveOwnedRegistration(ctx, tampered, confirm); !errors.Is(err, ErrInvalidPlan) {
		t.Fatalf("tampered steps error = %v, want ErrInvalidPlan", err)
	}
	wrongTarget := plan
	wrongTarget.BundlePath = "/Applications/Other.app"
	if _, err := f.adapter.RemoveOwnedRegistration(ctx, wrongTarget, confirm); !errors.Is(err, ErrInvalidPlan) {
		t.Fatalf("wrong adapter plan error = %v, want ErrInvalidPlan", err)
	}
	// Live state changed after planning (registration disappeared): stale.
	f.sys.matches = nil
	if _, err := f.adapter.RemoveOwnedRegistration(ctx, plan, confirm); !errors.Is(err, integration.ErrStalePlan) {
		t.Fatalf("stale plan error = %v, want ErrStalePlan", err)
	}
	if len(f.commandsKindCount(CmdPluginkitRemove)) != 0 || len(f.commandsKindCount(CmdLSRegisterUnregister)) != 0 {
		t.Fatalf("stale plan ran cleanup commands: %v", f.commandKinds())
	}
	// Fresh valid plan and a successful removal.
	f.sys.matches = []extensionInstance{{Identifier: ExtensionBundleIdentifier, Version: "0.1.0", Path: f.appex, Election: electionIgnore}}
	plan, err = f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f.stateDir})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	confirm = integration.Confirmation{Explicit: true, PlanDigest: plan.Digest}
	f.resetCommands()
	res, err := f.adapter.RemoveOwnedRegistration(ctx, plan, confirm)
	if err != nil || !res.Complete {
		t.Fatalf("remove: %v %+v", err, res)
	}
	if len(res.Steps) != 2 || !res.Steps[0].Executed || !res.Steps[1].Executed {
		t.Fatalf("outcomes = %+v", res.Steps)
	}
	if len(res.Warnings) == 0 {
		t.Fatalf("warnings should disclose LS/PlugInKit limits")
	}
	if len(f.sys.matches) != 0 {
		t.Fatalf("matches after removal = %+v", f.sys.matches)
	}
	var mutating []Command
	for _, cmd := range f.sys.commands {
		if cmd.Kind == CmdPluginkitRemove || cmd.Kind == CmdLSRegisterUnregister {
			mutating = append(mutating, cmd)
		}
	}
	if len(mutating) != 2 {
		t.Fatalf("mutating commands = %v, want exactly pluginkit -r and lsregister -u", f.commandKinds())
	}
	if mutating[0].Kind != CmdPluginkitRemove || mutating[0].Path != pluginkitBinary || strings.Join(mutating[0].Args, "|") != "-r|"+f.appex {
		t.Fatalf("first command = %+v", mutating[0])
	}
	if mutating[1].Kind != CmdLSRegisterUnregister || mutating[1].Path != lsregisterBinary || strings.Join(mutating[1].Args, "|") != "-u|"+f.bundle {
		t.Fatalf("second command = %+v", mutating[1])
	}
	// Reusing the old plan is stale.
	if _, err := f.adapter.RemoveOwnedRegistration(ctx, plan, confirm); !errors.Is(err, integration.ErrStalePlan) {
		t.Fatalf("reused plan error = %v, want ErrStalePlan", err)
	}
}

func TestRemoveOwnedRegistrationFailuresAndRetry(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	writeOwnershipLog(t, f.stateDir, emptyOwnershipLog(t, f))
	plan, err := f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f.stateDir})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	confirm := integration.Confirmation{Explicit: true, PlanDigest: plan.Digest}
	// pluginkit -r fails without changing the registry: LS still runs, post
	// observation sees the registration, result is incomplete.
	f.sys.skipState[CmdPluginkitRemove] = true
	f.sys.exitAfter[CmdPluginkitRemove] = 1
	f.resetCommands()
	res, err := f.adapter.RemoveOwnedRegistration(ctx, plan, confirm)
	if !errors.Is(err, ErrRegistrationCleanupIncomplete) {
		t.Fatalf("error = %v, want ErrRegistrationCleanupIncomplete", err)
	}
	if res.Complete {
		t.Fatalf("result reported complete")
	}
	if len(res.Steps) != 2 || res.Steps[0].Executed || res.Steps[0].Error == "" || !res.Steps[1].Executed {
		t.Fatalf("outcomes = %+v", res.Steps)
	}
	if len(f.sys.matches) != 1 {
		t.Fatalf("registration disappeared unexpectedly")
	}
	if len(f.commandsKindCount(CmdLSRegisterUnregister)) != 1 {
		t.Fatalf("lsregister step did not run after pluginkit failure")
	}
	delete(f.sys.skipState, CmdPluginkitRemove)
	delete(f.sys.exitAfter, CmdPluginkitRemove)
	// Fresh plan retry succeeds.
	plan, err = f.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f.stateDir})
	if err != nil {
		t.Fatalf("replan: %v", err)
	}
	confirm = integration.Confirmation{Explicit: true, PlanDigest: plan.Digest}
	res, err = f.adapter.RemoveOwnedRegistration(ctx, plan, confirm)
	if err != nil || !res.Complete {
		t.Fatalf("retry: %v %+v", err, res)
	}
	// lsregister -u failure is reported with per-step outcome.
	f2 := newFixture(t)
	writeOwnershipLog(t, f2.stateDir, emptyOwnershipLog(t, f2))
	f2.sys.exitAfter[CmdLSRegisterUnregister] = 3
	plan2, err := f2.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f2.stateDir})
	if err != nil {
		t.Fatalf("plan2: %v", err)
	}
	res, err = f2.adapter.RemoveOwnedRegistration(ctx, plan2, integration.Confirmation{Explicit: true, PlanDigest: plan2.Digest})
	if !errors.Is(err, ErrRegistrationCleanupIncomplete) || res.Complete {
		t.Fatalf("lsregister failure: %v %+v", err, res)
	}
	if len(res.Steps) != 2 || !res.Steps[0].Executed || res.Steps[1].Executed || res.Steps[1].Error == "" {
		t.Fatalf("lsregister outcomes = %+v", res.Steps)
	}
	// Post-observation failure after both commands is incomplete, never success.
	f3 := newFixture(t)
	writeOwnershipLog(t, f3.stateDir, emptyOwnershipLog(t, f3))
	plan3, err := f3.adapter.PlanRegistrationCleanup(ctx, RegistrationCleanupRequest{StateDir: f3.stateDir})
	if err != nil {
		t.Fatalf("plan3: %v", err)
	}
	f3.sys.afterState = func(s *fakeSystem, cmd Command) {
		if cmd.Kind == CmdLSRegisterUnregister {
			raw := "garbage\n"
			s.pluginkitRaw = &raw
		}
	}
	res, err = f3.adapter.RemoveOwnedRegistration(ctx, plan3, integration.Confirmation{Explicit: true, PlanDigest: plan3.Digest})
	if !errors.Is(err, ErrRegistrationCleanupIncomplete) || res.Complete {
		t.Fatalf("post-observation failure: %v %+v", err, res)
	}
	if !res.Steps[0].Executed || !res.Steps[1].Executed {
		t.Fatalf("both steps should have executed: %+v", res.Steps)
	}
}

func (f *fixture) commandsKindCount(kind CommandKind) []Command {
	var out []Command
	for _, cmd := range f.sys.commands {
		if cmd.Kind == kind {
			out = append(out, cmd)
		}
	}
	return out
}
