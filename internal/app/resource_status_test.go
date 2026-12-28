package app

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/resourcebudget"
	"mygozip/internal/settings"
	"mygozip/internal/task"
)

type resourcePolicyEngine struct {
	*fakeEngine
	policy resourcebudget.Policy
}

func (e *resourcePolicyEngine) RunPolicy() resourcebudget.Policy { return e.policy }

type appRunGate struct {
	release chan struct{}
	once    sync.Once
}

func newAppRunGate(t *testing.T) *appRunGate {
	t.Helper()
	g := &appRunGate{release: make(chan struct{})}
	t.Cleanup(g.open)
	return g
}

func (g *appRunGate) open() { g.once.Do(func() { close(g.release) }) }

func (g *appRunGate) run(ctx context.Context, _ archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
	select {
	case <-g.release:
		return archive.RunResult{Status: archive.RunCompleted}, nil
	case <-ctx.Done():
		return archive.RunResult{Status: archive.RunCancelled}, nil
	}
}

func appResourcePolicy(t *testing.T, runBytes, sharedBytes int64, slots, entries int, listing int64) resourcebudget.Policy {
	t.Helper()
	p := resourcebudget.Policy{
		MaxRunBytes: runBytes, SharedBytes: sharedBytes, MaxConcurrentRuns: slots,
		MaxEntries: entries, MaxListingBytes: listing,
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("bad resource policy: %v", err)
	}
	return p
}

func appResourcesFromPolicy(t *testing.T, p resourcebudget.Policy) settings.Resources {
	t.Helper()
	r := settings.Resources{
		Mode: settings.ResourceModeCustom, MaxRunBytes: p.MaxRunBytes, SharedBytes: p.SharedBytes,
		MaxConcurrentRuns: p.MaxConcurrentRuns, MaxEntries: p.MaxEntries,
		MaxListingBytes: p.MaxListingBytes, PerFileBytes: p.PerFileBytes,
	}
	if err := r.Validate(); err != nil {
		t.Fatalf("settings resources from policy: %v", err)
	}
	return r
}

func submitAppCreate(t *testing.T, svc *Service, label, root string) TaskView {
	t.Helper()
	plan := appTestPlan(t, label, root, "out-"+label+".7z")
	view, err := svc.Submit(JobIntent{BatchID: task.BatchID("app-res-" + label), CommandID: command.IDArchiveCreate7z, Plan: plan})
	if err != nil {
		t.Fatalf("Submit(create %s): %v", label, err)
	}
	return view
}

func awaitAppTaskState(t *testing.T, svc *Service, id string, want task.TaskState) TaskView {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if view := findTask(svc, id); view != nil && view.State == want {
			return *view
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s did not reach %s; view=%+v", id, want, findTask(svc, id))
		}
		time.Sleep(time.Millisecond)
	}
}

func TestAppResourceDefaultBudgetIsNonNilAndSharedWithTasks(t *testing.T) {
	gate := newAppRunGate(t)
	engine := &fakeEngine{caps: readableZipCaps(t), run: gate.run}
	svc := newService(t, engine, &fakePlatform{}, nil)
	status := svc.ResourceStatus()
	defaults := resourcebudget.DefaultPolicy()
	if status.Effective != defaults || status.Usage.Policy != defaults {
		t.Fatalf("default effective/usage policy = %+v / %+v, want Auto defaults", status.Effective, status.Usage.Policy)
	}
	if status.Configured != settings.DefaultResources() || status.ConfiguredPolicy != defaults || status.ConfiguredInvalid || status.RestartRequired {
		t.Fatalf("initial resource status = %+v", status)
	}
	a := submitAppCreate(t, svc, "a", t.TempDir())
	b := submitAppCreate(t, svc, "b", t.TempDir())
	c := submitAppCreate(t, svc, "c", t.TempDir())
	for _, v := range []struct {
		id   string
		want task.TaskState
	}{{a.ID, task.Running}, {b.ID, task.Running}, {c.ID, task.Queued}} {
		if got := findTask(svc, v.id); got == nil || got.State != v.want {
			t.Fatalf("task %s = %+v, want %s under the Auto budget", v.id, got, v.want)
		}
	}
	usage := svc.ResourceStatus().Usage
	if usage.ActiveSlots != 2 || usage.ActiveBytes != 2*resourcebudget.DefaultMaxRunBytes || usage.UsedBytes != 2*resourcebudget.DefaultMaxRunBytes || usage.ActiveLeases != 2 {
		t.Fatalf("usage after three staging submits = %+v", usage)
	}
	gate.open()
	for _, id := range []string{a.ID, b.ID, c.ID} {
		awaitAppTerminal(t, svc, id)
	}
	if usage := svc.ResourceStatus().Usage; usage.UsedBytes != 0 || usage.ActiveSlots != 0 || usage.ActiveLeases != 0 {
		t.Fatalf("usage after completion = %+v", usage)
	}
}

func TestAppResourceExplicitBudgetAndPolicyConsistency(t *testing.T) {
	policy := appResourcePolicy(t, 1<<20, 2<<20, 2, 100, 1<<20)
	other := appResourcePolicy(t, 1<<20, 4<<20, 4, 200, 2<<20)
	budget, err := resourcebudget.NewBudget(policy)
	if err != nil {
		t.Fatal(err)
	}
	// Matching explicit budget and engine fixed policy.
	gate := newAppRunGate(t)
	engine := &resourcePolicyEngine{fakeEngine: &fakeEngine{caps: readableZipCaps(t), run: gate.run}, policy: policy}
	svc := newService(t, engine, &fakePlatform{}, func(o *Options) { o.Budget = budget })
	status := svc.ResourceStatus()
	if status.Effective != policy || status.Usage.Policy != policy {
		t.Fatalf("explicit budget status = %+v, want effective %+v", status, policy)
	}
	if status.ConfiguredPolicy != resourcebudget.DefaultPolicy() || !status.RestartRequired {
		t.Fatalf("Auto configured vs custom effective status = %+v, want RestartRequired", status)
	}

	// Mismatched explicit budget and engine policy is refused before any service is built.
	badEngine := &resourcePolicyEngine{fakeEngine: &fakeEngine{caps: readableZipCaps(t)}, policy: other}
	if svcBad, err := New(context.Background(), Options{
		Engine: badEngine, Platform: &fakePlatform{}, PlatformName: archive.PlatformMacOS, Budget: budget,
	}); err == nil || svcBad != nil {
		t.Fatalf("mismatched engine/budget New = %v, %v; want error and nil service", svcBad, err)
	}

	// Nil budget with a policy-providing engine adopts the engine's fixed policy.
	gate2 := newAppRunGate(t)
	engine2 := &resourcePolicyEngine{
		fakeEngine: &fakeEngine{caps: readableZipCaps(t), run: gate2.run},
		policy:     appResourcePolicy(t, 1<<20, 1<<20, 1, 100, 1<<20),
	}
	svc2 := newService(t, engine2, &fakePlatform{}, nil)
	status2 := svc2.ResourceStatus()
	if status2.Effective != engine2.policy || status2.Usage.Policy != engine2.policy {
		t.Fatalf("provider-adopted status = %+v, want %+v", status2, engine2.policy)
	}
	first := submitAppCreate(t, svc2, "first", t.TempDir())
	second := submitAppCreate(t, svc2, "second", t.TempDir())
	if got := findTask(svc2, first.ID); got == nil || got.State != task.Running {
		t.Fatalf("first task = %+v, want Running", got)
	}
	if got := findTask(svc2, second.ID); got == nil || got.State != task.Queued {
		t.Fatalf("second task = %+v, want Queued under the adopted one-slot/one-MiB policy", got)
	}
	gate2.open()
	awaitAppTerminal(t, svc2, first.ID)
	awaitAppTerminal(t, svc2, second.ID)

	// A zero/uninitialised budget is invalid and refused rather than silently unlimited.
	if svcBad, err := New(context.Background(), Options{
		Engine: &fakeEngine{caps: readableZipCaps(t)}, Platform: &fakePlatform{}, PlatformName: archive.PlatformMacOS, Budget: &resourcebudget.Budget{},
	}); err == nil || svcBad != nil {
		t.Fatalf("zero Budget New = %v, %v; want error and nil service", svcBad, err)
	}
	// A policy-providing engine returning an invalid policy is refused.
	badProvider := &resourcePolicyEngine{fakeEngine: &fakeEngine{caps: readableZipCaps(t)}, policy: resourcebudget.Policy{}}
	if svcBad, err := New(context.Background(), Options{
		Engine: badProvider, Platform: &fakePlatform{}, PlatformName: archive.PlatformMacOS,
	}); err == nil || svcBad != nil {
		t.Fatalf("invalid provider policy New = %v, %v; want error and nil service", svcBad, err)
	}
}

func TestAppResourceStatusSavedPolicyRequiresRestart(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "config", "settings.json")
	store, err := settings.Open(storePath)
	if err != nil {
		t.Fatalf("settings.Open: %v", err)
	}
	p := appResourcePolicy(t, 1<<20, 1<<20, 1, 100, 1<<20)
	q := appResourcePolicy(t, 1<<20, 2<<20, 2, 200, 2<<20)
	initial := settings.Default()
	initial.Resources = appResourcesFromPolicy(t, p)
	if err := store.Set(initial); err != nil {
		t.Fatalf("store.Set(initial): %v", err)
	}
	gate := newAppRunGate(t)
	engine := &resourcePolicyEngine{
		fakeEngine: &fakeEngine{caps: readableZipCaps(t), run: gate.run},
		policy:     p,
	}
	budget, err := resourcebudget.NewBudget(p)
	if err != nil {
		t.Fatal(err)
	}
	svc := newService(t, engine, &fakePlatform{}, func(o *Options) {
		o.Settings = store
		o.Budget = budget
	})
	status := svc.ResourceStatus()
	if status.Configured != initial.Resources || status.ConfiguredPolicy != p || status.Effective != p || status.ConfiguredInvalid || status.RestartRequired {
		t.Fatalf("initial configured/effective status = %+v", status)
	}
	// Save a valid new configuration: it persists, but the running process keeps p.
	next := svc.Settings()
	next.Resources = appResourcesFromPolicy(t, q)
	if err := svc.SaveSettings(next); err != nil {
		t.Fatalf("SaveSettings(new resources): %v", err)
	}
	status = svc.ResourceStatus()
	if status.Configured != next.Resources || status.ConfiguredPolicy != q || status.Effective != p || status.RestartRequired != true {
		t.Fatalf("status after save = %+v, want saved q, effective p, RestartRequired", status)
	}
	if budget.Policy() != p || status.Usage.Policy != p {
		t.Fatalf("SaveSettings changed the live budget policy: budget %+v usage %+v", budget.Policy(), status.Usage.Policy)
	}
	reopened, err := settings.Open(storePath)
	if err != nil {
		t.Fatalf("settings.Open(reopen): %v", err)
	}
	if got := reopened.Get().Resources; got != next.Resources {
		t.Fatalf("persisted resources = %+v, want %+v", got, next.Resources)
	}
	// The newly saved configuration is not applied to admission: p has one slot,
	// so two distinct-root staging tasks still run one at a time despite q
	// allowing two.
	first := submitAppCreate(t, svc, "first", t.TempDir())
	second := submitAppCreate(t, svc, "second", t.TempDir())
	if got := findTask(svc, first.ID); got == nil || got.State != task.Running {
		t.Fatalf("first task after save = %+v, want Running", got)
	}
	if got := findTask(svc, second.ID); got == nil || got.State != task.Queued {
		t.Fatalf("second task after save = %+v, want Queued under effective policy p", got)
	}
	if usage := svc.ResourceStatus().Usage; usage.ActiveSlots != 1 || usage.UsedBytes != 1<<20 || usage.Policy != p {
		t.Fatalf("usage after save = %+v, want one slot and one MiB under p", usage)
	}
	gate.open()
	awaitAppTerminal(t, svc, first.ID)
	awaitAppTerminal(t, svc, second.ID)

	// An invalid resource save is rejected and leaves the saved configuration and status unchanged.
	bad := svc.Settings()
	bad.Resources = settings.Resources{Mode: settings.ResourceModeCustom, MaxRunBytes: 1 << 20}
	if err := svc.SaveSettings(bad); err == nil {
		t.Fatalf("SaveSettings(invalid resources) succeeded")
	}
	afterBad := svc.ResourceStatus()
	if afterBad.Configured != next.Resources || afterBad.ConfiguredPolicy != q || afterBad.Effective != p || !afterBad.RestartRequired {
		t.Fatalf("status after rejected save = %+v", afterBad)
	}
	if got := store.Get().Resources; got != next.Resources {
		t.Fatalf("rejected save changed store resources: %+v", got)
	}
	// Saving back the effective policy clears RestartRequired.
	back := svc.Settings()
	back.Resources = appResourcesFromPolicy(t, p)
	if err := svc.SaveSettings(back); err != nil {
		t.Fatalf("SaveSettings(back to effective): %v", err)
	}
	status = svc.ResourceStatus()
	if status.ConfiguredPolicy != p || status.Effective != p || status.RestartRequired {
		t.Fatalf("status after saving effective policy = %+v, want RestartRequired false", status)
	}
	// Auto against a custom effective policy also requires a restart.
	auto := svc.Settings()
	auto.Resources = settings.DefaultResources()
	if err := svc.SaveSettings(auto); err != nil {
		t.Fatalf("SaveSettings(auto): %v", err)
	}
	status = svc.ResourceStatus()
	if status.Configured != settings.DefaultResources() || status.ConfiguredPolicy != resourcebudget.DefaultPolicy() || status.Effective != p || !status.RestartRequired {
		t.Fatalf("status after saving Auto = %+v, want RestartRequired against custom effective", status)
	}
}

func TestAppResourceStatusDefensiveInvalidConfiguration(t *testing.T) {
	engine := &fakeEngine{caps: readableZipCaps(t)}
	svc := newService(t, engine, &fakePlatform{}, nil)
	svc.memMu.Lock()
	svc.memSettings.Resources = settings.Resources{Mode: settings.ResourceModeCustom}
	svc.memMu.Unlock()
	status := svc.ResourceStatus()
	if !status.ConfiguredInvalid || status.RestartRequired || status.ConfiguredPolicy != (resourcebudget.Policy{}) {
		t.Fatalf("invalid stored configuration status = %+v, want ConfiguredInvalid without RestartRequired", status)
	}
	if status.Effective != resourcebudget.DefaultPolicy() || status.Usage.Policy != resourcebudget.DefaultPolicy() {
		t.Fatalf("invalid stored configuration changed effective/usage: %+v", status)
	}
}
