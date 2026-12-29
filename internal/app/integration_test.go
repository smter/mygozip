package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"mygozip/internal/integration"
	"mygozip/internal/integrationmac"
)

// The tests in this file use only in-memory fake adapters and a private
// t.TempDir state directory. They never execute pluginkit, lsregister,
// defaults, PowerShell, registry or package operations, and they never call
// the real integrationwin/integrationmac adapters.

type integrationFakeKey struct {
	component integration.Component
	id        integration.ItemID
}

type integrationFakeCounts struct {
	info           int
	inspect        int
	compile        int
	mutateAttempts int
	applied        int
}

type integrationFakeAdapter struct {
	mu sync.Mutex

	info  integration.PlatformInfo
	items map[integrationFakeKey]integration.Item
	exts  []string

	hidden map[integration.ItemID]bool

	infoCalls    int
	inspectCalls int
	compileCalls int
	mutateCalls  int
	hintCalls    [][]integration.ItemID
	mutations    []integration.Mutation

	infoErr    error
	inspectErr error
	compileErr error

	compileOverride    []integration.Item
	compileOverrideSet bool

	failCreate map[integration.ItemID]error
	failUpdate map[integration.ItemID]error
	failDelete map[integration.ItemID]error

	beforeMutate func(ctx context.Context, m integration.Mutation) error
	afterMutate  func(ctx context.Context, m integration.Mutation) error
}

func newIntegrationFake(exts ...string) *integrationFakeAdapter {
	return &integrationFakeAdapter{
		info: integration.PlatformInfo{
			Platform:        "testos",
			ManifestVersion: "manifest-1",
			OpenWith:        integration.ComponentInfo{Supported: true, Mode: "fake-openwith"},
			ContextMenu:     integration.ComponentInfo{Supported: true, Mode: "fake-context-menu"},
		},
		items:      map[integrationFakeKey]integration.Item{},
		exts:       append([]string(nil), exts...),
		hidden:     map[integration.ItemID]bool{},
		failCreate: map[integration.ItemID]error{},
		failUpdate: map[integration.ItemID]error{},
		failDelete: map[integration.ItemID]error{},
	}
}

func integrationFakeCloneInfo(in integration.PlatformInfo) integration.PlatformInfo {
	out := in
	out.OpenWith = integrationFakeCloneComponentInfo(in.OpenWith)
	out.ContextMenu = integrationFakeCloneComponentInfo(in.ContextMenu)
	return out
}

func integrationFakeCloneComponentInfo(in integration.ComponentInfo) integration.ComponentInfo {
	out := in
	if in.Blocked != nil {
		blocked := *in.Blocked
		out.Blocked = &blocked
	}
	if in.Notes != nil {
		out.Notes = append([]integration.Reason{}, in.Notes...)
	}
	return out
}

func (a *integrationFakeAdapter) Info(ctx context.Context) (integration.PlatformInfo, error) {
	if err := ctx.Err(); err != nil {
		return integration.PlatformInfo{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.infoCalls++
	if a.infoErr != nil {
		return integration.PlatformInfo{}, a.infoErr
	}
	return integrationFakeCloneInfo(a.info), nil
}

func integrationFakeComponentRank(c integration.Component) int {
	switch c {
	case integration.ComponentOpenWith:
		return 0
	case integration.ComponentContextMenu:
		return 1
	default:
		return 2
	}
}

func (a *integrationFakeAdapter) visible(ctx context.Context, allowed map[integration.ItemID]bool) (integration.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return integration.Snapshot{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.inspectCalls++
	if a.inspectErr != nil {
		return integration.Snapshot{}, a.inspectErr
	}
	items := make([]integration.Item, 0, len(a.items))
	for _, item := range a.items {
		if a.hidden[item.ID] && !allowed[item.ID] {
			continue
		}
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Component != items[j].Component {
			return integrationFakeComponentRank(items[i].Component) < integrationFakeComponentRank(items[j].Component)
		}
		return items[i].ID < items[j].ID
	})
	return integration.Snapshot{Items: items}, nil
}

func (a *integrationFakeAdapter) Inspect(ctx context.Context) (integration.Snapshot, error) {
	return a.visible(ctx, nil)
}

// InspectWithKnownOwned models an adapter whose obsolete discovery metadata was
// lost: hidden live items are visible only when their IDs arrive as per-call
// hints. The received slice is deliberately mutated after recording so a
// shared hint slice would corrupt later calls.
func (a *integrationFakeAdapter) InspectWithKnownOwned(ctx context.Context, known []integration.ItemID) (integration.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return integration.Snapshot{}, err
	}
	record := append([]integration.ItemID(nil), known...)
	a.mu.Lock()
	a.hintCalls = append(a.hintCalls, record)
	a.mu.Unlock()
	for idx := range known {
		known[idx] = "mutated-by-adapter"
	}
	allowed := make(map[integration.ItemID]bool, len(record))
	for _, id := range record {
		allowed[id] = true
	}
	return a.visible(ctx, allowed)
}

func integrationFakeBoolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func (a *integrationFakeAdapter) Compile(ctx context.Context, desired integration.Desired) ([]integration.Item, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.compileCalls++
	if a.compileErr != nil {
		return nil, a.compileErr
	}
	if a.compileOverrideSet {
		return append([]integration.Item(nil), a.compileOverride...), nil
	}
	var out []integration.Item
	if desired.OpenWith && a.info.OpenWith.Supported && !a.info.OpenWith.ReadOnly && a.info.OpenWith.Blocked == nil {
		for _, ext := range a.exts {
			out = append(out,
				integration.Item{Component: integration.ComponentOpenWith, ID: integration.ItemID("openwith:progid:" + ext), Value: "progid=com.mygozip.app." + ext},
				integration.Item{Component: integration.ComponentOpenWith, ID: integration.ItemID("openwith:value:" + ext), Value: "REG_NONE"},
			)
		}
	}
	if desired.ContextMenu && a.info.ContextMenu.Supported && !a.info.ContextMenu.ReadOnly && a.info.ContextMenu.Blocked == nil {
		out = append(out,
			integration.Item{Component: integration.ComponentContextMenu, ID: "menu:policy", Value: "policy:commands=" + strings.Join(desired.CommandIDs, ",") + ";legacy=" + integrationFakeBoolText(desired.LegacyExtras) + ";lang=" + string(desired.Language)},
			integration.Item{Component: integration.ComponentContextMenu, ID: "menu:handler", Value: "handler:MyGoZip"},
		)
	}
	return out, nil
}

func (a *integrationFakeAdapter) Mutate(ctx context.Context, m integration.Mutation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	before := a.beforeMutate
	after := a.afterMutate
	a.mu.Unlock()
	if before != nil {
		if err := before(ctx, m); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	a.mutateCalls++
	key := integrationFakeKey{component: m.Item.Component, id: m.Item.ID}
	current, present := a.items[key]
	if m.Expect.Present {
		if !present {
			a.mu.Unlock()
			return fmt.Errorf("%w: item is absent", integration.ErrPrecondition)
		}
		if current.Value != m.Expect.Value {
			a.mu.Unlock()
			return fmt.Errorf("%w: item has a different value", integration.ErrPrecondition)
		}
	} else if present {
		a.mu.Unlock()
		return fmt.Errorf("%w: item unexpectedly exists", integration.ErrPrecondition)
	}
	var failErr error
	switch m.Op {
	case integration.MutationCreate:
		if m.Expect.Present {
			a.mu.Unlock()
			return fmt.Errorf("%w: create needs an absent expectation", integration.ErrPrecondition)
		}
		failErr = a.failCreate[m.Item.ID]
		if failErr == nil {
			a.items[key] = m.Item
		}
	case integration.MutationUpdate:
		if !m.Expect.Present {
			a.mu.Unlock()
			return fmt.Errorf("%w: update needs a present expectation", integration.ErrPrecondition)
		}
		failErr = a.failUpdate[m.Item.ID]
		if failErr == nil {
			a.items[key] = m.Item
		}
	case integration.MutationDelete:
		if !m.Expect.Present {
			a.mu.Unlock()
			return fmt.Errorf("%w: delete needs a present expectation", integration.ErrPrecondition)
		}
		failErr = a.failDelete[m.Item.ID]
		if failErr == nil {
			delete(a.items, key)
		}
	default:
		a.mu.Unlock()
		return fmt.Errorf("%w: unknown mutation op", integration.ErrPrecondition)
	}
	if failErr != nil {
		a.mu.Unlock()
		return failErr
	}
	a.mutations = append(a.mutations, m)
	a.mu.Unlock()
	if after != nil {
		if err := after(ctx, m); err != nil {
			return err
		}
	}
	return nil
}

func (a *integrationFakeAdapter) setItem(item integration.Item) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.items[integrationFakeKey{component: item.Component, id: item.ID}] = item
}

func (a *integrationFakeAdapter) removeItem(component integration.Component, id integration.ItemID) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.items, integrationFakeKey{component: component, id: id})
}

func (a *integrationFakeAdapter) liveItem(component integration.Component, id integration.ItemID) (integration.Item, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	item, ok := a.items[integrationFakeKey{component: component, id: id}]
	return item, ok
}

func (a *integrationFakeAdapter) snapshotItems() []integration.Item {
	a.mu.Lock()
	defer a.mu.Unlock()
	items := make([]integration.Item, 0, len(a.items))
	for _, item := range a.items {
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Component != items[j].Component {
			return integrationFakeComponentRank(items[i].Component) < integrationFakeComponentRank(items[j].Component)
		}
		return items[i].ID < items[j].ID
	})
	return items
}

func (a *integrationFakeAdapter) counts() integrationFakeCounts {
	a.mu.Lock()
	defer a.mu.Unlock()
	return integrationFakeCounts{
		info:           a.infoCalls,
		inspect:        a.inspectCalls,
		compile:        a.compileCalls,
		mutateAttempts: a.mutateCalls,
		applied:        len(a.mutations),
	}
}

func (a *integrationFakeAdapter) infoValue() integration.PlatformInfo {
	a.mu.Lock()
	defer a.mu.Unlock()
	return integrationFakeCloneInfo(a.info)
}

func (a *integrationFakeAdapter) setInfo(fn func(*integration.PlatformInfo)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	fn(&a.info)
}

func (a *integrationFakeAdapter) setExts(exts ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.exts = append([]string(nil), exts...)
}

func (a *integrationFakeAdapter) hide(items ...integration.Item) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, item := range items {
		a.hidden[item.ID] = true
	}
}

func (a *integrationFakeAdapter) setInspectErr(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.inspectErr = err
}

func (a *integrationFakeAdapter) setInfoErr(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.infoErr = err
}

func (a *integrationFakeAdapter) setFailCreate(id integration.ItemID, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err == nil {
		delete(a.failCreate, id)
		return
	}
	a.failCreate[id] = err
}

func (a *integrationFakeAdapter) setFailDelete(id integration.ItemID, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err == nil {
		delete(a.failDelete, id)
		return
	}
	a.failDelete[id] = err
}

func (a *integrationFakeAdapter) setBeforeMutate(fn func(ctx context.Context, m integration.Mutation) error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.beforeMutate = fn
}

func (a *integrationFakeAdapter) setAfterMutate(fn func(ctx context.Context, m integration.Mutation) error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.afterMutate = fn
}

func (a *integrationFakeAdapter) resetHints() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.hintCalls = nil
}

func (a *integrationFakeAdapter) hints() [][]integration.ItemID {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([][]integration.ItemID, len(a.hintCalls))
	for idx, call := range a.hintCalls {
		out[idx] = append([]integration.ItemID(nil), call...)
	}
	return out
}

type integrationFakeStateFile struct {
	Platform        string                      `json:"platform"`
	ManifestVersion string                      `json:"manifestVersion"`
	Entries         []integrationFakeStateEntry `json:"entries"`
}

type integrationFakeStateEntry struct {
	Component   string `json:"component"`
	ID          string `json:"id"`
	Fingerprint string `json:"fingerprint"`
}

func integrationFakeStatePath(stateDir string) string {
	return filepath.Join(stateDir, "integration-state.json")
}

func integrationFakeStateBytes(t *testing.T, stateDir string) ([]byte, bool) {
	t.Helper()
	data, err := os.ReadFile(integrationFakeStatePath(stateDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	return data, true
}

func integrationFakeState(t *testing.T, stateDir string) (integrationFakeStateFile, bool) {
	t.Helper()
	data, exists := integrationFakeStateBytes(t, stateDir)
	if !exists {
		return integrationFakeStateFile{}, false
	}
	var st integrationFakeStateFile
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatalf("parse state: %v", err)
	}
	return st, true
}

func integrationFakeClaimIDs(t *testing.T, stateDir string) []string {
	t.Helper()
	st, exists := integrationFakeState(t, stateDir)
	if !exists {
		return nil
	}
	ids := make([]string, 0, len(st.Entries))
	for _, entry := range st.Entries {
		ids = append(ids, entry.ID)
	}
	sort.Strings(ids)
	return ids
}

func integrationFakeRequireClaims(t *testing.T, stateDir string, want ...string) {
	t.Helper()
	got := integrationFakeClaimIDs(t, stateDir)
	want = append([]string(nil), want...)
	sort.Strings(want)
	if !slices.Equal(got, want) {
		t.Fatalf("state claims = %v, want %v", got, want)
	}
}

func integrationFakeRequireNoClaims(t *testing.T, stateDir string) {
	t.Helper()
	if ids := integrationFakeClaimIDs(t, stateDir); len(ids) != 0 {
		t.Fatalf("state claims = %v, want none", ids)
	}
}

func integrationFakeConfirm(plan integration.Plan) integration.Confirmation {
	return integration.Confirmation{Explicit: true, PlanDigest: plan.Digest}
}

func integrationFakeNewFacade(t *testing.T, adapter integration.Adapter, stateDir string) *Integration {
	t.Helper()
	it, err := NewIntegration(adapter, IntegrationOptions{StateDir: stateDir, AppVersion: "1.2.3"})
	if err != nil {
		t.Fatalf("NewIntegration: %v", err)
	}
	return it
}

func integrationFakeHasReason(reasons []integration.Reason, code string) bool {
	for _, reason := range reasons {
		if reason.Code == code {
			return true
		}
	}
	return false
}

func integrationFakeEqualIDs(a, b []integration.ItemID) bool {
	return slices.Equal(a, b)
}

type integrationCleanerFake struct {
	*integrationFakeAdapter
	mu sync.Mutex

	planCalls    int
	removeCalls  int
	lastRequest  RegistrationCleanupRequest
	plan         RegistrationCleanupPlan
	planErr      error
	removeResult RegistrationCleanupResult
	removeErr    error
	receivedPlan RegistrationCleanupPlan
	mutatePlan   bool
}

func newIntegrationCleanerFake(fake *integrationFakeAdapter) *integrationCleanerFake {
	return &integrationCleanerFake{integrationFakeAdapter: fake}
}

func (c *integrationCleanerFake) PlanRegistrationCleanup(ctx context.Context, req RegistrationCleanupRequest) (RegistrationCleanupPlan, error) {
	if err := ctx.Err(); err != nil {
		return RegistrationCleanupPlan{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.planCalls++
	c.lastRequest = req
	if c.planErr != nil {
		return RegistrationCleanupPlan{}, c.planErr
	}
	return c.plan, nil
}

func (c *integrationCleanerFake) RemoveOwnedRegistration(ctx context.Context, plan RegistrationCleanupPlan, confirm integration.Confirmation) (RegistrationCleanupResult, error) {
	if err := ctx.Err(); err != nil {
		return RegistrationCleanupResult{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removeCalls++
	c.receivedPlan = cloneRegistrationCleanupPlan(plan)
	if c.removeErr != nil {
		return RegistrationCleanupResult{}, c.removeErr
	}
	if c.mutatePlan {
		if len(plan.Matches) > 0 {
			plan.Matches[0].Version = "mutated-by-cleaner"
		}
		if len(plan.Steps) > 0 {
			plan.Steps[0].Target = "mutated-by-cleaner"
		}
		if len(plan.Warnings) > 0 {
			plan.Warnings[0] = "mutated-by-cleaner"
		}
	}
	return c.removeResult, nil
}

func (c *integrationCleanerFake) setPlan(plan RegistrationCleanupPlan) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.plan = plan
}

func (c *integrationCleanerFake) setPlanErr(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.planErr = err
}

func (c *integrationCleanerFake) setRemoveResult(result RegistrationCleanupResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removeResult = result
}

func (c *integrationCleanerFake) setRemoveErr(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removeErr = err
}

func (c *integrationCleanerFake) setMutatePlan(mutate bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mutatePlan = mutate
}

func (c *integrationCleanerFake) counts() (planCalls, removeCalls int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.planCalls, c.removeCalls
}

func (c *integrationCleanerFake) request() RegistrationCleanupRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastRequest
}

func (c *integrationCleanerFake) planValue() RegistrationCleanupPlan {
	c.mu.Lock()
	defer c.mu.Unlock()
	return cloneRegistrationCleanupPlan(c.plan)
}

func (c *integrationCleanerFake) receivedPlanValue() RegistrationCleanupPlan {
	c.mu.Lock()
	defer c.mu.Unlock()
	return cloneRegistrationCleanupPlan(c.receivedPlan)
}

func (c *integrationCleanerFake) removeResultValue() RegistrationCleanupResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	return cloneRegistrationCleanupResult(c.removeResult)
}

func integrationFakeRegistrationPlan(stateDir string) RegistrationCleanupPlan {
	return RegistrationCleanupPlan{
		Platform:            "darwin",
		BundlePath:          "/Applications/MyGoZip.app",
		AppexPath:           "/Applications/MyGoZip.app/Contents/PlugIns/MyGoZipFinder.appex",
		ExtensionIdentifier: "com.mygozip.app.finder",
		TeamID:              "TEAMID1234",
		Election:            "ignore",
		Matches: []RegisteredExtension{{
			Identifier: "com.mygozip.app.finder",
			Version:    "1.0",
			Path:       "/Applications/MyGoZip.app/Contents/PlugIns/MyGoZipFinder.appex",
			Election:   "ignore",
		}},
		OwnershipLogPath:   filepath.Join(stateDir, "integration-state.json"),
		OwnershipLogDigest: "sha256:logdigest",
		Steps: []RegistrationCleanupStep{
			{Op: "pluginkit.remove", Target: "/Applications/MyGoZip.app/Contents/PlugIns/MyGoZipFinder.appex"},
			{Op: "lsregister.unregister", Target: "/Applications/MyGoZip.app"},
		},
		Warnings: []string{"LaunchServices database state is not observable here."},
		Digest:   "sha256:registration-plan",
	}
}

func integrationFakeRegistrationResult() RegistrationCleanupResult {
	return RegistrationCleanupResult{
		Complete: true,
		Steps: []RegistrationCleanupStepOutcome{
			{Step: RegistrationCleanupStep{Op: "pluginkit.remove", Target: "/Applications/MyGoZip.app/Contents/PlugIns/MyGoZipFinder.appex"}, Executed: true},
			{Step: RegistrationCleanupStep{Op: "lsregister.unregister", Target: "/Applications/MyGoZip.app"}, Executed: true},
		},
		Warnings: []string{"LaunchServices database residual requires a real-machine check."},
	}
}

func TestIntegrationConstructorIsPureAndValidatesOptions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "xdg-data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg-config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "xdg-cache"))

	fake := newIntegrationFake("foo")
	stateDir := filepath.Join(t.TempDir(), "private-state")
	if _, err := NewIntegration(fake, IntegrationOptions{StateDir: stateDir, AppVersion: "1.2.3"}); err != nil {
		t.Fatalf("NewIntegration: %v", err)
	}
	if counts := fake.counts(); counts != (integrationFakeCounts{}) {
		t.Fatalf("constructor called the adapter: %+v", counts)
	}
	if _, err := os.Lstat(stateDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("constructor created the state directory: %v", err)
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatalf("read HOME: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("constructor touched HOME: %v", entries)
	}

	var typedNil *integrationFakeAdapter
	if _, err := NewIntegration(typedNil, IntegrationOptions{StateDir: stateDir, AppVersion: "1.2.3"}); !errors.Is(err, integration.ErrInvalidOptions) {
		t.Fatalf("typed-nil adapter error = %v, want ErrInvalidOptions", err)
	}
	if _, err := NewIntegration(nil, IntegrationOptions{StateDir: stateDir, AppVersion: "1.2.3"}); !errors.Is(err, integration.ErrInvalidOptions) {
		t.Fatalf("nil adapter error = %v, want ErrInvalidOptions", err)
	}

	invalid := []struct {
		name       string
		stateDir   string
		appVersion string
	}{
		{name: "empty-state-dir", stateDir: "", appVersion: "1.2.3"},
		{name: "relative-state-dir", stateDir: "relative/state", appVersion: "1.2.3"},
		{name: "root-state-dir", stateDir: string(filepath.Separator), appVersion: "1.2.3"},
		{name: "long-version", stateDir: stateDir, appVersion: strings.Repeat("v", 129)},
	}
	for _, tc := range invalid {
		_, err := NewIntegration(fake, IntegrationOptions{StateDir: tc.stateDir, AppVersion: tc.appVersion})
		if !errors.Is(err, integration.ErrInvalidOptions) {
			t.Fatalf("%s error = %v, want ErrInvalidOptions", tc.name, err)
		}
		if tc.stateDir != "" && strings.Contains(err.Error(), tc.stateDir) {
			t.Fatalf("%s error echoed the state directory: %v", tc.name, err)
		}
	}
	if counts := fake.counts(); counts != (integrationFakeCounts{}) {
		t.Fatalf("validation called the adapter: %+v", counts)
	}
	if _, err := os.Lstat(stateDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("validation created the state directory: %v", err)
	}
	entries, err = os.ReadDir(home)
	if err != nil {
		t.Fatalf("read HOME: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("validation touched HOME: %v", entries)
	}
}

func TestIntegrationApplyAndCleanupRequireExplicitDigest(t *testing.T) {
	ctx := context.Background()
	fake := newIntegrationFake("foo")
	stateDir := filepath.Join(t.TempDir(), "state")
	it := integrationFakeNewFacade(t, fake, stateDir)

	plan, err := it.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plan.Steps) != 2 {
		t.Fatalf("plan steps = %d, want 2", len(plan.Steps))
	}
	if counts := fake.counts(); counts.mutateAttempts != 0 || counts.applied != 0 {
		t.Fatalf("Plan mutated the adapter: %+v", counts)
	}
	if _, err := os.Lstat(stateDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Plan created the state directory: %v", err)
	}

	for _, tc := range []struct {
		name    string
		confirm integration.Confirmation
		want    error
	}{
		{name: "missing-explicit", confirm: integration.Confirmation{PlanDigest: plan.Digest}, want: integration.ErrConfirmationRequired},
		{name: "empty-confirmation", confirm: integration.Confirmation{}, want: integration.ErrConfirmationRequired},
		{name: "wrong-digest", confirm: integration.Confirmation{Explicit: true, PlanDigest: "sha256:" + strings.Repeat("0", 64)}, want: integration.ErrConfirmationMismatch},
	} {
		res, err := it.Apply(ctx, plan, tc.confirm)
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s Apply error = %v, want %v", tc.name, err, tc.want)
		}
		if res.Complete {
			t.Fatalf("%s Apply reported complete", tc.name)
		}
		if counts := fake.counts(); counts.mutateAttempts != 0 || counts.applied != 0 {
			t.Fatalf("%s Apply mutated the adapter: %+v", tc.name, counts)
		}
		if _, err := os.Lstat(stateDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s Apply created the state directory: %v", tc.name, err)
		}
		integrationFakeRequireNoClaims(t, stateDir)
	}

	res, err := it.Apply(ctx, plan, integrationFakeConfirm(plan))
	if err != nil || !res.Complete {
		t.Fatalf("Apply: complete=%v err=%v", res.Complete, err)
	}
	integrationFakeRequireClaims(t, stateDir, "openwith:progid:foo", "openwith:value:foo")
	state, err := it.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect after Apply: %v", err)
	}
	if !state.Enabled || state.OpenWith.Status != integration.StatusApplied {
		t.Fatalf("state after Apply = %+v", state)
	}

	cleanupPlan, err := it.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	if len(cleanupPlan.Steps) != 2 {
		t.Fatalf("cleanup steps = %d, want 2", len(cleanupPlan.Steps))
	}
	countsBefore := fake.counts()
	for _, tc := range []struct {
		name    string
		confirm integration.Confirmation
		want    error
	}{
		{name: "cleanup-missing-explicit", confirm: integration.Confirmation{PlanDigest: cleanupPlan.Digest}, want: integration.ErrConfirmationRequired},
		{name: "cleanup-wrong-digest", confirm: integration.Confirmation{Explicit: true, PlanDigest: "sha256:" + strings.Repeat("f", 64)}, want: integration.ErrConfirmationMismatch},
	} {
		res, err := it.Cleanup(ctx, cleanupPlan, tc.confirm)
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s error = %v, want %v", tc.name, err, tc.want)
		}
		if res.Complete {
			t.Fatalf("%s reported complete", tc.name)
		}
		if counts := fake.counts(); counts != countsBefore {
			t.Fatalf("%s mutated the adapter: before=%+v after=%+v", tc.name, countsBefore, counts)
		}
		integrationFakeRequireClaims(t, stateDir, "openwith:progid:foo", "openwith:value:foo")
	}

	res, err = it.Cleanup(ctx, cleanupPlan, integrationFakeConfirm(cleanupPlan))
	if err != nil || !res.Complete {
		t.Fatalf("Cleanup: complete=%v err=%v", res.Complete, err)
	}
	integrationFakeRequireNoClaims(t, stateDir)
	if items := fake.snapshotItems(); len(items) != 0 {
		t.Fatalf("items remain after Cleanup: %v", items)
	}
	state, err = it.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect after Cleanup: %v", err)
	}
	if state.Enabled || state.OpenWith.Status != integration.StatusOff {
		t.Fatalf("state after Cleanup = %+v", state)
	}
}

func TestIntegrationUnknownObservationPreservesClaims(t *testing.T) {
	ctx := context.Background()
	fake := newIntegrationFake("foo")
	stateDir := filepath.Join(t.TempDir(), "state")
	it := integrationFakeNewFacade(t, fake, stateDir)

	plan, err := it.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if _, err := it.Apply(ctx, plan, integrationFakeConfirm(plan)); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	beforeBytes, ok := integrationFakeStateBytes(t, stateDir)
	if !ok {
		t.Fatal("state file missing after Apply")
	}
	cleanupPlan, err := it.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	countsBefore := fake.counts()

	obsErr := errors.New("integration observation unavailable")
	fake.setInspectErr(obsErr)
	state, err := it.Inspect(ctx)
	if !errors.Is(err, obsErr) {
		t.Fatalf("Inspect error = %v, want observation error", err)
	}
	if state.Platform != "" || state.Enabled {
		t.Fatalf("unknown observation became a state: %+v", state)
	}
	if _, err := it.PlanCleanup(ctx); !errors.Is(err, obsErr) {
		t.Fatalf("PlanCleanup error = %v, want observation error", err)
	}
	res, err := it.Cleanup(ctx, cleanupPlan, integrationFakeConfirm(cleanupPlan))
	if !errors.Is(err, obsErr) {
		t.Fatalf("Cleanup error = %v, want observation error", err)
	}
	if res.Complete {
		t.Fatal("Cleanup reported complete with an unknown observation")
	}
	afterBytes, ok := integrationFakeStateBytes(t, stateDir)
	if !ok || !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatal("unknown observation changed the ownership state")
	}
	integrationFakeRequireClaims(t, stateDir, "openwith:progid:foo", "openwith:value:foo")
	if counts := fake.counts(); counts.mutateAttempts != countsBefore.mutateAttempts || counts.applied != countsBefore.applied {
		t.Fatalf("unknown observation mutated the adapter: before=%+v after=%+v", countsBefore, counts)
	}

	fake.setInspectErr(nil)
	infoErr := errors.New("adapter info unavailable")
	fake.setInfoErr(infoErr)
	if _, err := it.Inspect(ctx); !errors.Is(err, infoErr) {
		t.Fatalf("Inspect info error = %v, want info error", err)
	}
	if _, err := it.PlanCleanup(ctx); !errors.Is(err, infoErr) {
		t.Fatalf("PlanCleanup info error = %v, want info error", err)
	}
	if _, err := it.Cleanup(ctx, cleanupPlan, integrationFakeConfirm(cleanupPlan)); !errors.Is(err, infoErr) {
		t.Fatalf("Cleanup info error = %v, want info error", err)
	}
	integrationFakeRequireClaims(t, stateDir, "openwith:progid:foo", "openwith:value:foo")

	fake.setInfoErr(nil)
	if _, err := it.Cleanup(ctx, cleanupPlan, integrationFakeConfirm(cleanupPlan)); err != nil {
		t.Fatalf("Cleanup after observation recovery: %v", err)
	}
	integrationFakeRequireNoClaims(t, stateDir)
}

func TestIntegrationKnownOwnedHintsDiscoverLostMetadataAcrossDisjointManifest(t *testing.T) {
	ctx := context.Background()
	fake := newIntegrationFake("foo")
	stateDir := filepath.Join(t.TempDir(), "state")
	it := integrationFakeNewFacade(t, fake, stateDir)

	plan, err := it.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if _, err := it.Apply(ctx, plan, integrationFakeConfirm(plan)); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	fooItems := fake.snapshotItems()
	if len(fooItems) != 2 {
		t.Fatalf("foo items = %d, want 2", len(fooItems))
	}

	// New manifest has a disjoint extension set and all discovery metadata was
	// lost: plain Inspect can no longer see the obsolete foo keys.
	fake.setExts("zip")
	fake.setInfo(func(info *integration.PlatformInfo) {
		info.ManifestVersion = "manifest-2"
	})
	fake.hide(fooItems...)
	if snap, err := fake.Inspect(ctx); err != nil || len(snap.Items) != 0 {
		t.Fatalf("plain Inspect = %d items, err=%v; want foo hidden", len(snap.Items), err)
	}
	fake.resetHints()
	stateBefore, ok := integrationFakeStateBytes(t, stateDir)
	if !ok {
		t.Fatal("state file missing before PlanCleanup")
	}
	countsBefore := fake.counts()

	cleanupPlan, err := it.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	if len(cleanupPlan.Steps) != 2 {
		t.Fatalf("cleanup steps = %d, want 2 obsolete foo deletes", len(cleanupPlan.Steps))
	}
	for _, step := range cleanupPlan.Steps {
		if step.Op != integration.StepDelete || !strings.HasPrefix(string(step.Item.ID), "openwith:") {
			t.Fatalf("unexpected cleanup step: %+v", step)
		}
	}
	wantHints := []integration.ItemID{"openwith:progid:foo", "openwith:value:foo"}
	if calls := fake.hints(); len(calls) == 0 {
		t.Fatal("PlanCleanup did not use KnownOwnedInspector hints")
	} else {
		for _, got := range calls {
			if !integrationFakeEqualIDs(got, wantHints) {
				t.Fatalf("hint copy = %v, want %v", got, wantHints)
			}
		}
	}
	if counts := fake.counts(); counts.mutateAttempts != countsBefore.mutateAttempts || counts.applied != countsBefore.applied {
		t.Fatalf("PlanCleanup mutated the adapter: before=%+v after=%+v", countsBefore, counts)
	}
	stateAfterPlan, ok := integrationFakeStateBytes(t, stateDir)
	if !ok || !bytes.Equal(stateBefore, stateAfterPlan) {
		t.Fatal("PlanCleanup changed the ownership state")
	}

	res, err := it.Cleanup(ctx, cleanupPlan, integrationFakeConfirm(cleanupPlan))
	if err != nil || !res.Complete {
		t.Fatalf("Cleanup: complete=%v err=%v", res.Complete, err)
	}
	for _, item := range fooItems {
		if _, ok := fake.liveItem(item.Component, item.ID); ok {
			t.Fatalf("obsolete foo item %s still live after cleanup", item.ID)
		}
	}
	integrationFakeRequireNoClaims(t, stateDir)
	for _, got := range fake.hints() {
		if !integrationFakeEqualIDs(got, wantHints) {
			t.Fatalf("hint copy after adapter mutation = %v, want %v", got, wantHints)
		}
	}
}

func TestIntegrationThirdPartyChangeIsPreserved(t *testing.T) {
	ctx := context.Background()
	fake := newIntegrationFake("foo")
	stateDir := filepath.Join(t.TempDir(), "state")
	it := integrationFakeNewFacade(t, fake, stateDir)
	plan, err := it.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if _, err := it.Apply(ctx, plan, integrationFakeConfirm(plan)); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	changedID := integration.ItemID("openwith:progid:foo")
	fake.setItem(integration.Item{Component: integration.ComponentOpenWith, ID: changedID, Value: "third-party-value"})
	state, err := it.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if state.OpenWith.Status != integration.StatusPartial {
		t.Fatalf("OpenWith status = %s, want partial", state.OpenWith.Status)
	}
	if !integrationFakeHasReason(state.OpenWith.Reasons, integration.CodeOwnershipChanged) {
		t.Fatalf("reasons = %+v, want ownershipChanged", state.OpenWith.Reasons)
	}

	cleanupPlan, err := it.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	for _, step := range cleanupPlan.Steps {
		if step.Item.ID == changedID {
			t.Fatalf("cleanup would delete a third-party changed item: %+v", step)
		}
	}
	if len(cleanupPlan.Blockers) != 1 || cleanupPlan.Blockers[0].Code != integration.CodeOwnershipChanged {
		t.Fatalf("cleanup blockers = %+v, want ownershipChanged", cleanupPlan.Blockers)
	}
	res, err := it.Cleanup(ctx, cleanupPlan, integrationFakeConfirm(cleanupPlan))
	if !errors.Is(err, integration.ErrIncomplete) {
		t.Fatalf("Cleanup error = %v, want ErrIncomplete", err)
	}
	if res.Complete {
		t.Fatal("Cleanup reported complete while preserving third-party state")
	}
	item, ok := fake.liveItem(integration.ComponentOpenWith, changedID)
	if !ok || item.Value != "third-party-value" {
		t.Fatalf("third-party item = %+v present=%v, want preserved value", item, ok)
	}
	if _, ok := fake.liveItem(integration.ComponentOpenWith, "openwith:value:foo"); ok {
		t.Fatal("owned sibling item was not deleted")
	}
	integrationFakeRequireNoClaims(t, stateDir)
}

func TestIntegrationBlockedComponentPlanDoesNotApply(t *testing.T) {
	ctx := context.Background()
	fake := newIntegrationFake("foo")
	fake.setInfo(func(info *integration.PlatformInfo) {
		info.OpenWith.Blocked = &integration.Reason{Code: "trustedSigningMissing", Message: "signing identity missing"}
	})
	stateDir := filepath.Join(t.TempDir(), "state")
	it := integrationFakeNewFacade(t, fake, stateDir)

	state, err := it.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if state.OpenWith.Status != integration.StatusBlocked || state.Enabled {
		t.Fatalf("state = %+v, want blocked and not enabled", state)
	}
	plan, err := it.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plan.Steps) != 0 {
		t.Fatalf("blocked plan steps = %d, want 0", len(plan.Steps))
	}
	if len(plan.Blockers) == 0 || plan.Blockers[0].Code != integration.CodeComponentBlocked {
		t.Fatalf("blockers = %+v, want componentBlocked", plan.Blockers)
	}
	res, err := it.Apply(ctx, plan, integrationFakeConfirm(plan))
	if !errors.Is(err, integration.ErrIncomplete) {
		t.Fatalf("Apply error = %v, want ErrIncomplete", err)
	}
	if res.Complete {
		t.Fatal("blocked Apply reported complete")
	}
	if counts := fake.counts(); counts.applied != 0 {
		t.Fatalf("blocked Apply mutated the adapter: %+v", counts)
	}
	integrationFakeRequireNoClaims(t, stateDir)
	state, err = it.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect after blocked Apply: %v", err)
	}
	if state.OpenWith.Status != integration.StatusBlocked {
		t.Fatalf("state after blocked Apply = %+v", state)
	}
}

func TestIntegrationStalePlanIsRejectedWithoutMutation(t *testing.T) {
	ctx := context.Background()
	fake := newIntegrationFake("foo")
	stateDir := filepath.Join(t.TempDir(), "state")
	it := integrationFakeNewFacade(t, fake, stateDir)

	plan, err := it.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	foreign := integration.Item{Component: integration.ComponentOpenWith, ID: "openwith:progid:foo", Value: "third-party"}
	fake.setItem(foreign)
	res, err := it.Apply(ctx, plan, integrationFakeConfirm(plan))
	if !errors.Is(err, integration.ErrStalePlan) {
		t.Fatalf("Apply stale error = %v, want ErrStalePlan", err)
	}
	if res.Complete {
		t.Fatal("stale Apply reported complete")
	}
	if counts := fake.counts(); counts.applied != 0 {
		t.Fatalf("stale Apply mutated the adapter: %+v", counts)
	}
	integrationFakeRequireNoClaims(t, stateDir)
	if item, ok := fake.liveItem(integration.ComponentOpenWith, foreign.ID); !ok || item.Value != "third-party" {
		t.Fatalf("foreign item = %+v present=%v, want preserved", item, ok)
	}

	fake.removeItem(integration.ComponentOpenWith, foreign.ID)
	plan, err = it.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan after foreign removal: %v", err)
	}
	if _, err := it.Apply(ctx, plan, integrationFakeConfirm(plan)); err != nil {
		t.Fatalf("Apply after foreign removal: %v", err)
	}
	cleanupPlan, err := it.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	fake.removeItem(integration.ComponentOpenWith, "openwith:value:foo")
	stateBefore, ok := integrationFakeStateBytes(t, stateDir)
	if !ok {
		t.Fatal("state file missing before stale Cleanup")
	}
	countsBefore := fake.counts()
	res, err = it.Cleanup(ctx, cleanupPlan, integrationFakeConfirm(cleanupPlan))
	if !errors.Is(err, integration.ErrStalePlan) {
		t.Fatalf("Cleanup stale error = %v, want ErrStalePlan", err)
	}
	if res.Complete {
		t.Fatal("stale Cleanup reported complete")
	}
	if counts := fake.counts(); counts.mutateAttempts != countsBefore.mutateAttempts || counts.applied != countsBefore.applied {
		t.Fatalf("stale Cleanup mutated the adapter: before=%+v after=%+v", countsBefore, counts)
	}
	stateAfter, ok := integrationFakeStateBytes(t, stateDir)
	if !ok || !bytes.Equal(stateBefore, stateAfter) {
		t.Fatal("stale Cleanup changed the ownership state")
	}
	integrationFakeRequireClaims(t, stateDir, "openwith:progid:foo", "openwith:value:foo")
	if _, ok := fake.liveItem(integration.ComponentOpenWith, "openwith:progid:foo"); !ok {
		t.Fatal("stale Cleanup deleted the remaining owned item")
	}
}

func TestIntegrationContextCancellationPreservesStateAndRollsBack(t *testing.T) {
	fake := newIntegrationFake("foo")
	stateDir := filepath.Join(t.TempDir(), "state")
	it := integrationFakeNewFacade(t, fake, stateDir)
	background := context.Background()
	applyPlan, err := it.Plan(background, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	cleanupPlan, err := it.PlanCleanup(background)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	countsBefore := fake.counts()
	ctx, cancel := context.WithCancel(background)
	cancel()
	if _, err := it.Inspect(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Inspect canceled error = %v, want context.Canceled", err)
	}
	if _, err := it.Plan(ctx, integration.Desired{OpenWith: true}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Plan canceled error = %v, want context.Canceled", err)
	}
	if _, err := it.PlanCleanup(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("PlanCleanup canceled error = %v, want context.Canceled", err)
	}
	if _, err := it.Apply(ctx, applyPlan, integrationFakeConfirm(applyPlan)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Apply canceled error = %v, want context.Canceled", err)
	}
	if _, err := it.Cleanup(ctx, cleanupPlan, integrationFakeConfirm(cleanupPlan)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Cleanup canceled error = %v, want context.Canceled", err)
	}
	if counts := fake.counts(); counts != countsBefore {
		t.Fatalf("canceled calls mutated the adapter: before=%+v after=%+v", countsBefore, counts)
	}
	integrationFakeRequireNoClaims(t, stateDir)

	fake = newIntegrationFake("foo")
	stateDir = filepath.Join(t.TempDir(), "state")
	it = integrationFakeNewFacade(t, fake, stateDir)
	plan, err := it.Plan(background, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	ctx, cancel = context.WithCancel(background)
	defer cancel()
	fake.setAfterMutate(func(ctx context.Context, m integration.Mutation) error {
		if m.Op == integration.MutationCreate {
			cancel()
		}
		return nil
	})
	res, err := it.Apply(ctx, plan, integrationFakeConfirm(plan))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-apply cancel error = %v, want context.Canceled", err)
	}
	if res.Complete {
		t.Fatal("mid-apply cancel reported complete")
	}
	if items := fake.snapshotItems(); len(items) != 0 {
		t.Fatalf("items remain after canceled Apply rollback: %v", items)
	}
	integrationFakeRequireNoClaims(t, stateDir)
	if len(res.Steps) < 2 || res.Steps[0].Status != integration.StepRolledBack || res.Steps[1].Status != integration.StepNotRun {
		t.Fatalf("canceled Apply steps = %+v", res.Steps)
	}
}

func TestIntegrationCleanupRetryKeepsResidualClaimAndFinishes(t *testing.T) {
	ctx := context.Background()
	fake := newIntegrationFake("foo")
	stateDir := filepath.Join(t.TempDir(), "state")
	it := integrationFakeNewFacade(t, fake, stateDir)
	plan, err := it.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if _, err := it.Apply(ctx, plan, integrationFakeConfirm(plan)); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	failID := integration.ItemID("openwith:value:foo")
	delErr := errors.New("delete unavailable")
	fake.setFailDelete(failID, delErr)
	cleanupPlan, err := it.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	res, err := it.Cleanup(ctx, cleanupPlan, integrationFakeConfirm(cleanupPlan))
	if !errors.Is(err, delErr) {
		t.Fatalf("Cleanup error = %v, want delete error", err)
	}
	if res.Complete {
		t.Fatal("Cleanup reported complete despite failed delete")
	}
	if _, ok := fake.liveItem(integration.ComponentOpenWith, "openwith:progid:foo"); ok {
		t.Fatal("successful sibling deletion was not kept")
	}
	if item, ok := fake.liveItem(integration.ComponentOpenWith, failID); !ok || item.Value != "REG_NONE" {
		t.Fatalf("failed item = %+v present=%v, want still live", item, ok)
	}
	integrationFakeRequireClaims(t, stateDir, string(failID))

	fake.setFailDelete(failID, nil)
	retryPlan, err := it.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("retry PlanCleanup: %v", err)
	}
	if len(retryPlan.Steps) != 1 || retryPlan.Steps[0].Item.ID != failID {
		t.Fatalf("retry steps = %+v, want one delete of %s", retryPlan.Steps, failID)
	}
	res, err = it.Cleanup(ctx, retryPlan, integrationFakeConfirm(retryPlan))
	if err != nil || !res.Complete {
		t.Fatalf("retry Cleanup: complete=%v err=%v", res.Complete, err)
	}
	if _, ok := fake.liveItem(integration.ComponentOpenWith, failID); ok {
		t.Fatal("failed item remains after retry cleanup")
	}
	integrationFakeRequireNoClaims(t, stateDir)
}

func TestIntegrationApplyFailureRollsBackAndRetries(t *testing.T) {
	ctx := context.Background()
	fake := newIntegrationFake("foo")
	stateDir := filepath.Join(t.TempDir(), "state")
	it := integrationFakeNewFacade(t, fake, stateDir)
	failID := integration.ItemID("openwith:value:foo")
	failErr := errors.New("create unavailable")
	fake.setFailCreate(failID, failErr)
	plan, err := it.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	res, err := it.Apply(ctx, plan, integrationFakeConfirm(plan))
	if !errors.Is(err, failErr) {
		t.Fatalf("Apply error = %v, want create error", err)
	}
	if res.Complete {
		t.Fatal("Apply reported complete despite failed create")
	}
	if items := fake.snapshotItems(); len(items) != 0 {
		t.Fatalf("items remain after Apply rollback: %v", items)
	}
	integrationFakeRequireNoClaims(t, stateDir)

	fake.setFailCreate(failID, nil)
	plan, err = it.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("retry Plan: %v", err)
	}
	res, err = it.Apply(ctx, plan, integrationFakeConfirm(plan))
	if err != nil || !res.Complete {
		t.Fatalf("retry Apply: complete=%v err=%v", res.Complete, err)
	}
	integrationFakeRequireClaims(t, stateDir, "openwith:progid:foo", "openwith:value:foo")
}

func TestIntegrationApplyResidualIsCompensatedAndRetried(t *testing.T) {
	ctx := context.Background()
	fake := newIntegrationFake("bar")
	stateDir := filepath.Join(t.TempDir(), "state")
	it := integrationFakeNewFacade(t, fake, stateDir)
	residualErr := errors.New("store then fail")
	fake.setBeforeMutate(func(ctx context.Context, m integration.Mutation) error {
		if m.Op == integration.MutationCreate && m.Item.ID == "openwith:value:bar" {
			fake.setItem(m.Item)
			residual := m.Item
			return &integration.PartialMutationError{Err: residualErr, Residual: &residual}
		}
		return nil
	})
	plan, err := it.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	res, err := it.Apply(ctx, plan, integrationFakeConfirm(plan))
	if !errors.Is(err, residualErr) {
		t.Fatalf("Apply residual error = %v, want residual error", err)
	}
	if res.Complete {
		t.Fatal("Apply reported complete despite residual error")
	}
	if items := fake.snapshotItems(); len(items) != 0 {
		t.Fatalf("residual items remain after compensation: %v", items)
	}
	integrationFakeRequireNoClaims(t, stateDir)

	fake.setBeforeMutate(nil)
	plan, err = it.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("retry Plan: %v", err)
	}
	res, err = it.Apply(ctx, plan, integrationFakeConfirm(plan))
	if err != nil || !res.Complete {
		t.Fatalf("retry Apply: complete=%v err=%v", res.Complete, err)
	}
	integrationFakeRequireClaims(t, stateDir, "openwith:progid:bar", "openwith:value:bar")
}

func TestIntegrationRegistrationCleanupIsExplicitAndSeparate(t *testing.T) {
	ctx := context.Background()
	fake := newIntegrationFake("foo")
	cleaner := newIntegrationCleanerFake(fake)
	rawStateDir := filepath.Join(t.TempDir(), "state") + string(filepath.Separator)
	stateDir := filepath.Clean(rawStateDir)
	it := integrationFakeNewFacade(t, cleaner, rawStateDir)

	plan, err := it.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if _, err := it.Apply(ctx, plan, integrationFakeConfirm(plan)); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	disablePlan, err := it.Plan(ctx, integration.Desired{})
	if err != nil {
		t.Fatalf("disable Plan: %v", err)
	}
	if _, err := it.Apply(ctx, disablePlan, integrationFakeConfirm(disablePlan)); err != nil {
		t.Fatalf("disable Apply: %v", err)
	}
	plan, err = it.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("re-Apply Plan: %v", err)
	}
	if _, err := it.Apply(ctx, plan, integrationFakeConfirm(plan)); err != nil {
		t.Fatalf("re-Apply: %v", err)
	}
	cleanupPlan, err := it.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	if _, err := it.Cleanup(ctx, cleanupPlan, integrationFakeConfirm(cleanupPlan)); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if planCalls, removeCalls := cleaner.counts(); planCalls != 0 || removeCalls != 0 {
		t.Fatalf("ordinary disable/cleanup called registration cleaner: plan=%d remove=%d", planCalls, removeCalls)
	}

	regPlan := integrationFakeRegistrationPlan(stateDir)
	cleaner.setPlan(regPlan)
	gotPlan, err := it.PlanRegistrationCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanRegistrationCleanup: %v", err)
	}
	if planCalls, _ := cleaner.counts(); planCalls != 1 {
		t.Fatalf("PlanRegistrationCleanup calls = %d, want 1", planCalls)
	}
	if req := cleaner.request(); req.StateDir != stateDir {
		t.Fatalf("registration request StateDir = %q, want %q", req.StateDir, stateDir)
	}
	if gotPlan.Digest != regPlan.Digest || gotPlan.Platform != regPlan.Platform || gotPlan.TeamID != regPlan.TeamID {
		t.Fatalf("registration plan = %+v, want fixture", gotPlan)
	}
	gotPlan.Matches[0].Version = "mutated-by-caller"
	gotPlan.Steps[0].Target = "mutated-by-caller"
	gotPlan.Warnings[0] = "mutated-by-caller"
	if stored := cleaner.planValue(); stored.Matches[0].Version != regPlan.Matches[0].Version || stored.Steps[0].Target != regPlan.Steps[0].Target || stored.Warnings[0] != regPlan.Warnings[0] {
		t.Fatalf("returned registration plan aliases the adapter plan: %+v", stored)
	}

	for _, tc := range []struct {
		name    string
		confirm integration.Confirmation
		want    error
	}{
		{name: "missing-explicit", confirm: integration.Confirmation{PlanDigest: regPlan.Digest}, want: integration.ErrConfirmationRequired},
		{name: "wrong-digest", confirm: integration.Confirmation{Explicit: true, PlanDigest: "sha256:" + strings.Repeat("0", 64)}, want: integration.ErrConfirmationMismatch},
		{name: "empty-digest", confirm: integration.Confirmation{Explicit: true}, want: integration.ErrConfirmationMismatch},
	} {
		res, err := it.RemoveOwnedRegistration(ctx, regPlan, tc.confirm)
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s RemoveOwnedRegistration error = %v, want %v", tc.name, err, tc.want)
		}
		if res.Complete {
			t.Fatalf("%s RemoveOwnedRegistration reported complete", tc.name)
		}
		if _, removeCalls := cleaner.counts(); removeCalls != 0 {
			t.Fatalf("%s called the adapter cleaner", tc.name)
		}
	}

	removeResult := integrationFakeRegistrationResult()
	cleaner.setRemoveResult(removeResult)
	cleaner.setMutatePlan(true)
	callerPlan := cloneRegistrationCleanupPlan(regPlan)
	res, err := it.RemoveOwnedRegistration(ctx, callerPlan, integration.Confirmation{Explicit: true, PlanDigest: regPlan.Digest})
	if err != nil || !res.Complete {
		t.Fatalf("RemoveOwnedRegistration: complete=%v err=%v", res.Complete, err)
	}
	if _, removeCalls := cleaner.counts(); removeCalls != 1 {
		t.Fatalf("RemoveOwnedRegistration calls = %d, want 1", removeCalls)
	}
	if callerPlan.Matches[0].Version != regPlan.Matches[0].Version || callerPlan.Steps[0].Target != regPlan.Steps[0].Target || callerPlan.Warnings[0] != regPlan.Warnings[0] {
		t.Fatal("adapter mutated the caller registration plan")
	}
	if received := cleaner.receivedPlanValue(); received.Digest != regPlan.Digest || received.Matches[0].Version != regPlan.Matches[0].Version || received.Steps[0].Target != regPlan.Steps[0].Target {
		t.Fatalf("adapter received a changed registration plan: %+v", received)
	}
	res.Steps[0].Step.Target = "mutated-by-caller"
	res.Warnings[0] = "mutated-by-caller"
	if stored := cleaner.removeResultValue(); stored.Steps[0].Step.Target != removeResult.Steps[0].Step.Target || stored.Warnings[0] != removeResult.Warnings[0] {
		t.Fatalf("returned registration result aliases the adapter result: %+v", stored)
	}

	staleErr := integration.ErrStalePlan
	cleaner.setRemoveErr(staleErr)
	if _, err := it.RemoveOwnedRegistration(ctx, regPlan, integration.Confirmation{Explicit: true, PlanDigest: regPlan.Digest}); !errors.Is(err, staleErr) {
		t.Fatalf("RemoveOwnedRegistration stale error = %v, want ErrStalePlan", err)
	}
	cleaner.setRemoveErr(nil)
	planErr := errors.New("registration cleanup not ready")
	cleaner.setPlanErr(planErr)
	if _, err := it.PlanRegistrationCleanup(ctx); !errors.Is(err, planErr) {
		t.Fatalf("PlanRegistrationCleanup error = %v, want adapter error", err)
	}
	cleaner.setPlanErr(nil)

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	planCallsBefore, removeCallsBefore := cleaner.counts()
	if _, err := it.PlanRegistrationCleanup(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("PlanRegistrationCleanup canceled error = %v, want context.Canceled", err)
	}
	if _, err := it.RemoveOwnedRegistration(canceled, regPlan, integration.Confirmation{Explicit: true, PlanDigest: regPlan.Digest}); !errors.Is(err, context.Canceled) {
		t.Fatalf("RemoveOwnedRegistration canceled error = %v, want context.Canceled", err)
	}
	if planCalls, removeCalls := cleaner.counts(); planCalls != planCallsBefore || removeCalls != removeCallsBefore {
		t.Fatalf("canceled registration calls reached the cleaner: before=%d/%d after=%d/%d", planCallsBefore, removeCallsBefore, planCalls, removeCalls)
	}
}

func TestIntegrationRegistrationCleanupUnsupportedWithoutCleaner(t *testing.T) {
	ctx := context.Background()
	fake := newIntegrationFake("foo")
	fake.setInfo(func(info *integration.PlatformInfo) {
		info.Platform = "windows"
	})
	stateDir := filepath.Join(t.TempDir(), "secret-token-state")
	it := integrationFakeNewFacade(t, fake, stateDir)
	plan, err := it.PlanRegistrationCleanup(ctx)
	if !errors.Is(err, ErrIntegrationUnsupported) {
		t.Fatalf("PlanRegistrationCleanup error = %v, want ErrIntegrationUnsupported", err)
	}
	if plan.Platform != "" || plan.Digest != "" || len(plan.Steps) != 0 {
		t.Fatalf("unsupported plan was fabricated: %+v", plan)
	}
	if strings.Contains(err.Error(), stateDir) || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("unsupported error echoed a path or token: %v", err)
	}
	res, err := it.RemoveOwnedRegistration(ctx, RegistrationCleanupPlan{}, integration.Confirmation{Explicit: true, PlanDigest: "sha256:unused"})
	if !errors.Is(err, ErrIntegrationUnsupported) {
		t.Fatalf("RemoveOwnedRegistration error = %v, want ErrIntegrationUnsupported", err)
	}
	if res.Complete {
		t.Fatal("unsupported registration cleanup reported complete")
	}
	if strings.Contains(err.Error(), stateDir) {
		t.Fatalf("unsupported error echoed the state directory: %v", err)
	}
	if _, err := it.RemoveOwnedRegistration(ctx, RegistrationCleanupPlan{}, integration.Confirmation{}); !errors.Is(err, ErrIntegrationUnsupported) {
		t.Fatalf("unsupported RemoveOwnedRegistration without confirmation error = %v, want ErrIntegrationUnsupported", err)
	}
	if counts := fake.counts(); counts != (integrationFakeCounts{}) {
		t.Fatalf("unsupported registration calls touched the core adapter: %+v", counts)
	}
}

func TestIntegrationGetPlanResultDoNotAliasInputsOrOutputs(t *testing.T) {
	ctx := context.Background()
	fake := newIntegrationFake("foo")
	fake.setInfo(func(info *integration.PlatformInfo) {
		info.OpenWith.Notes = []integration.Reason{{Code: "noteA", Message: "note A"}}
	})
	stateDir := filepath.Join(t.TempDir(), "state")
	it := integrationFakeNewFacade(t, fake, stateDir)
	desired := integration.Desired{ContextMenu: true, CommandIDs: []string{"archive.open", "archive.extract"}}
	plan, err := it.Plan(ctx, desired)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	originalDigest := plan.Digest
	desired.CommandIDs[0] = "archive.test"
	if plan.Desired.CommandIDs[0] != "archive.open" {
		t.Fatalf("plan.Desired aliases the input slice: %v", plan.Desired.CommandIDs)
	}
	plan.Desired.CommandIDs[0] = "archive.test"
	plan.Steps[0].Item.Value = "mutated-plan"
	plan2, err := it.Plan(ctx, integration.Desired{ContextMenu: true, CommandIDs: []string{"archive.open", "archive.extract"}})
	if err != nil {
		t.Fatalf("second Plan: %v", err)
	}
	if plan2.Digest != originalDigest {
		t.Fatal("mutating a returned plan changed a later plan digest")
	}

	state, err := it.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if !integrationFakeHasReason(state.OpenWith.Reasons, "noteA") || !integrationFakeHasReason(state.Reasons, "noteA") {
		t.Fatalf("state reasons = %+v / %+v, want noteA", state.OpenWith.Reasons, state.Reasons)
	}
	state.OpenWith.Reasons[0].Code = "mutated-state"
	state.Reasons[0].Code = "mutated-state"
	if notes := fake.infoValue().OpenWith.Notes; len(notes) != 1 || notes[0].Code != "noteA" {
		t.Fatalf("returned state aliases adapter notes: %+v", notes)
	}

	res, err := it.Apply(ctx, plan2, integrationFakeConfirm(plan2))
	if err != nil || !res.Complete {
		t.Fatalf("Apply: complete=%v err=%v", res.Complete, err)
	}
	res.Steps[0].Step.Item.Value = "mutated-result"
	res.State.OpenWith.Reasons = append(res.State.OpenWith.Reasons, integration.Reason{Code: "injected-result"})
	res.State.Reasons = append(res.State.Reasons, integration.Reason{Code: "injected-result"})
	state2, err := it.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect after result mutation: %v", err)
	}
	if integrationFakeHasReason(state2.OpenWith.Reasons, "injected-result") || integrationFakeHasReason(state2.Reasons, "injected-result") {
		t.Fatal("returned result state aliases the ownership/state observation")
	}

	cleanupPlan, err := it.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	cres, err := it.Cleanup(ctx, cleanupPlan, integrationFakeConfirm(cleanupPlan))
	if err != nil || !cres.Complete {
		t.Fatalf("Cleanup: complete=%v err=%v", cres.Complete, err)
	}
	cres.Steps[0].Step.Item.Value = "mutated-cleanup-result"
	cres.State.Reasons = append(cres.State.Reasons, integration.Reason{Code: "injected-cleanup"})
	state3, err := it.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect after cleanup result mutation: %v", err)
	}
	if integrationFakeHasReason(state3.Reasons, "injected-cleanup") {
		t.Fatal("returned cleanup result state aliases later observations")
	}
}

func TestIntegrationStrictJSONNilAndEmptySlices(t *testing.T) {
	ctx := context.Background()
	empty := newIntegrationFake()
	emptyIt := integrationFakeNewFacade(t, empty, filepath.Join(t.TempDir(), "empty-state"))
	emptyPlan, err := emptyIt.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	data, err := json.Marshal(emptyPlan)
	if err != nil {
		t.Fatalf("marshal empty plan: %v", err)
	}
	if !strings.Contains(string(data), `"steps":[]`) {
		t.Fatalf("empty plan steps were not an empty JSON array: %s", data)
	}
	if strings.Contains(string(data), `"warnings"`) || strings.Contains(string(data), `"blockers"`) {
		t.Fatalf("nil findings gained JSON keys: %s", data)
	}

	blocked := newIntegrationFake("foo")
	blocked.setInfo(func(info *integration.PlatformInfo) {
		info.OpenWith.Blocked = &integration.Reason{Code: "blocked", Message: "blocked"}
	})
	blockedIt := integrationFakeNewFacade(t, blocked, filepath.Join(t.TempDir(), "blocked-state"))
	blockedPlan, err := blockedIt.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("blocked Plan: %v", err)
	}
	data, err = json.Marshal(blockedPlan)
	if err != nil {
		t.Fatalf("marshal blocked plan: %v", err)
	}
	if !strings.Contains(string(data), `"steps":[]`) {
		t.Fatalf("blocked plan steps were not an empty JSON array: %s", data)
	}

	state, err := blockedIt.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	data, err = json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if strings.Contains(string(data), `"reasons":null`) {
		t.Fatalf("nil reasons became JSON null: %s", data)
	}
}

func TestIntegrationCloneHelpersPreserveStrictValueSemantics(t *testing.T) {
	expected := integration.Item{Component: integration.ComponentOpenWith, ID: "id", Value: "old"}
	plan := integration.Plan{
		Kind:    integration.PlanApply,
		Desired: integration.Desired{CommandIDs: []string{"archive.open"}, LegacyExtras: true},
		Steps: []integration.Step{{
			Op:       integration.StepUpdate,
			Item:     integration.Item{Component: integration.ComponentOpenWith, ID: "id", Value: "new"},
			Expected: &expected,
		}},
		Warnings:   []integration.Finding{{Code: "warning"}},
		Blockers:   []integration.Finding{},
		BaseDigest: "base",
		Digest:     "digest",
	}
	cloned := cloneIntegrationPlan(plan)
	if cloned.Steps[0].Expected == plan.Steps[0].Expected {
		t.Fatal("cloneIntegrationPlan aliased Expected")
	}
	cloned.Steps[0].Expected.Value = "changed"
	if plan.Steps[0].Expected.Value != "old" {
		t.Fatal("cloneIntegrationPlan mutated the original Expected")
	}
	cloned.Desired.CommandIDs[0] = "changed"
	if plan.Desired.CommandIDs[0] != "archive.open" {
		t.Fatal("cloneIntegrationPlan aliased CommandIDs")
	}
	cloned.Warnings[0].Code = "changed"
	if plan.Warnings[0].Code != "warning" {
		t.Fatal("cloneIntegrationPlan aliased Warnings")
	}
	if cloned.Blockers == nil {
		t.Fatal("non-nil empty Blockers became nil")
	}
	nilPlan := integration.Plan{Desired: integration.Desired{CommandIDs: nil}}
	nilClone := cloneIntegrationPlan(nilPlan)
	if nilClone.Steps != nil || nilClone.Warnings != nil || nilClone.Blockers != nil || nilClone.Desired.CommandIDs != nil {
		t.Fatal("nil slices became non-nil")
	}

	state := integration.State{
		Reasons:     []integration.Reason{},
		OpenWith:    integration.ComponentState{Reasons: nil},
		ContextMenu: integration.ComponentState{Reasons: []integration.Reason{{Code: "context"}}},
	}
	stateClone := cloneIntegrationState(state)
	if stateClone.Reasons == nil || stateClone.OpenWith.Reasons != nil {
		t.Fatal("state clone did not preserve nil/empty reasons")
	}
	stateClone.ContextMenu.Reasons[0].Code = "changed"
	if state.ContextMenu.Reasons[0].Code != "context" {
		t.Fatal("state clone aliased ContextMenu.Reasons")
	}

	result := integration.Result{
		Steps:    []integration.StepOutcome{{Step: integration.Step{Item: integration.Item{Component: integration.ComponentOpenWith, ID: "id"}, Expected: &expected}}},
		Warnings: nil,
		Blockers: []integration.Finding{},
		State:    state,
	}
	resultClone := cloneIntegrationResult(result)
	if resultClone.Steps[0].Step.Expected == result.Steps[0].Step.Expected {
		t.Fatal("result clone aliased Step.Expected")
	}
	if resultClone.Warnings != nil || resultClone.Blockers == nil {
		t.Fatal("result clone did not preserve nil/empty findings")
	}
	resultClone.Steps[0].Step.Expected.Value = "changed"
	if result.Steps[0].Step.Expected.Value != "old" {
		t.Fatal("result clone mutated the original Expected")
	}

	regPlan := RegistrationCleanupPlan{
		Matches:  []RegisteredExtension{{Identifier: "id", Version: "1"}},
		Steps:    []RegistrationCleanupStep{{Op: "op", Target: "target"}},
		Warnings: []string{"warning"},
	}
	regClone := cloneRegistrationCleanupPlan(regPlan)
	regClone.Matches[0].Version = "2"
	regClone.Steps[0].Target = "target2"
	regClone.Warnings[0] = "warning2"
	if regPlan.Matches[0].Version != "1" || regPlan.Steps[0].Target != "target" || regPlan.Warnings[0] != "warning" {
		t.Fatal("registration plan clone aliased slices")
	}
	emptyRegPlan := RegistrationCleanupPlan{Matches: []RegisteredExtension{}, Steps: []RegistrationCleanupStep{}, Warnings: nil}
	emptyRegClone := cloneRegistrationCleanupPlan(emptyRegPlan)
	if emptyRegClone.Matches == nil || emptyRegClone.Steps == nil || emptyRegClone.Warnings != nil {
		t.Fatal("registration plan clone did not preserve nil/empty slices")
	}
	regResult := RegistrationCleanupResult{
		Steps:    []RegistrationCleanupStepOutcome{{Step: RegistrationCleanupStep{Op: "op", Target: "target"}, Executed: true}},
		Warnings: []string{"warning"},
	}
	regResultClone := cloneRegistrationCleanupResult(regResult)
	regResultClone.Steps[0].Step.Target = "target2"
	regResultClone.Warnings[0] = "warning2"
	if regResult.Steps[0].Step.Target != "target" || regResult.Warnings[0] != "warning" {
		t.Fatal("registration result clone aliased slices")
	}
}

func (c *integrationCleanerFake) removeCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.removeCalls
}

func TestIntegrationOwnershipLogNameMatchesCoreFile(t *testing.T) {
	ctx := context.Background()
	fake := newIntegrationFake("foo")
	stateDir := filepath.Join(t.TempDir(), "state")
	it := integrationFakeNewFacade(t, fake, stateDir)
	plan, err := it.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if _, err := it.Apply(ctx, plan, integrationFakeConfirm(plan)); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if integrationOwnershipLogName != "integration-state.json" {
		t.Fatalf("ownership log name = %q, want the core fixed name", integrationOwnershipLogName)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "integration-state.json")); err != nil {
		t.Fatalf("core state file is not at the literal expected path: %v", err)
	}
	if _, err := os.Stat(integrationOwnershipLogPath(stateDir)); err != nil {
		t.Fatalf("facade ownership log path does not match the core file: %v", err)
	}
}

func TestIntegrationRegistrationPlanBindingRejectsOtherRootAndAliases(t *testing.T) {
	ctx := context.Background()
	fake := newIntegrationFake("foo")
	cleaner := newIntegrationCleanerFake(fake)
	stateDirA := filepath.Join(t.TempDir(), "state-a")
	stateDirB := filepath.Join(t.TempDir(), "state-b")
	it := integrationFakeNewFacade(t, cleaner, stateDirA)

	applyPlan, err := it.Plan(ctx, integration.Desired{OpenWith: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if _, err := it.Apply(ctx, applyPlan, integrationFakeConfirm(applyPlan)); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	integrationFakeRequireClaims(t, stateDirA, "openwith:progid:foo", "openwith:value:foo")
	stateBefore, ok := integrationFakeStateBytes(t, stateDirA)
	if !ok {
		t.Fatal("state A missing after Apply")
	}

	cleaner.setPlan(integrationFakeRegistrationPlan(stateDirA))
	cleaner.setRemoveResult(integrationFakeRegistrationResult())
	planA, err := it.PlanRegistrationCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanRegistrationCleanup(A): %v", err)
	}
	if planA.OwnershipLogPath != filepath.Join(stateDirA, "integration-state.json") {
		t.Fatalf("A plan ownership log = %q, want configured A path", planA.OwnershipLogPath)
	}
	planB := integrationFakeRegistrationPlan(stateDirB)
	removeBefore := cleaner.removeCount()
	planBPath := planB.OwnershipLogPath
	res, err := it.RemoveOwnedRegistration(ctx, planB, integration.Confirmation{Explicit: true, PlanDigest: planB.Digest})
	if !errors.Is(err, integration.ErrStalePlan) {
		t.Fatalf("RemoveOwnedRegistration(A facade, B plan) error = %v, want ErrStalePlan", err)
	}
	if res.Complete {
		t.Fatal("B plan removal reported complete")
	}
	if got := cleaner.removeCount(); got != removeBefore {
		t.Fatalf("B plan reached the cleaner: %d calls", got-removeBefore)
	}
	if strings.Contains(err.Error(), stateDirA) || strings.Contains(err.Error(), stateDirB) || strings.Contains(err.Error(), "integration-state.json") {
		t.Fatalf("binding error echoed a path: %v", err)
	}
	if planB.OwnershipLogPath != planBPath {
		t.Fatal("rejected plan input was mutated")
	}
	stateAfter, ok := integrationFakeStateBytes(t, stateDirA)
	if !ok || !bytes.Equal(stateBefore, stateAfter) {
		t.Fatal("rejected B plan changed A ownership state")
	}
	integrationFakeRequireClaims(t, stateDirA, "openwith:progid:foo", "openwith:value:foo")

	changedPath := cloneRegistrationCleanupPlan(planA)
	changedPath.OwnershipLogPath = filepath.Join(stateDirB, "integration-state.json")
	if res, err := it.RemoveOwnedRegistration(ctx, changedPath, integration.Confirmation{Explicit: true, PlanDigest: changedPath.Digest}); !errors.Is(err, integration.ErrStalePlan) || res.Complete {
		t.Fatalf("changed-path plan: complete=%v err=%v, want ErrStalePlan", res.Complete, err)
	}
	recomputed := cloneRegistrationCleanupPlan(planA)
	recomputed.OwnershipLogPath = filepath.Join(stateDirB, "integration-state.json")
	recomputed.Digest = "sha256:" + strings.Repeat("b", 64)
	if res, err := it.RemoveOwnedRegistration(ctx, recomputed, integration.Confirmation{Explicit: true, PlanDigest: recomputed.Digest}); !errors.Is(err, integration.ErrStalePlan) || res.Complete {
		t.Fatalf("recomputed-digest B plan: complete=%v err=%v, want ErrStalePlan", res.Complete, err)
	}
	if got := cleaner.removeCount(); got != removeBefore {
		t.Fatalf("changed-path or recomputed-digest plan reached the cleaner: %d calls", got-removeBefore)
	}

	sep := string(filepath.Separator)
	badPaths := []struct {
		name string
		path string
	}{
		{"empty", ""},
		{"relative", "integration-state.json"},
		{"nonclean-dot", stateDirA + sep + "." + sep + "integration-state.json"},
		{"noncanonical-parent", stateDirA + sep + "sub" + sep + ".." + sep + "integration-state.json"},
		{"wrong-file-same-root", filepath.Join(stateDirA, "other.json")},
		{"parent-root", filepath.Join(filepath.Dir(stateDirA), "integration-state.json")},
		{"other-root", filepath.Join(stateDirB, "integration-state.json")},
		{"other-root-alias", stateDirB + sep + "." + sep + "integration-state.json"},
	}
	for _, tc := range badPaths {
		plan := cloneRegistrationCleanupPlan(planA)
		plan.OwnershipLogPath = tc.path
		res, err := it.RemoveOwnedRegistration(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
		if !errors.Is(err, integration.ErrStalePlan) {
			t.Fatalf("%s: error = %v, want ErrStalePlan", tc.name, err)
		}
		if res.Complete {
			t.Fatalf("%s: reported complete", tc.name)
		}
		if tc.path != "" && strings.Contains(err.Error(), tc.path) {
			t.Fatalf("%s: error echoed the path: %v", tc.name, err)
		}
		if got := cleaner.removeCount(); got != removeBefore {
			t.Fatalf("%s: cleaner called %d times", tc.name, got-removeBefore)
		}
	}

	if _, err := it.RemoveOwnedRegistration(ctx, planB, integration.Confirmation{PlanDigest: planB.Digest}); !errors.Is(err, integration.ErrConfirmationRequired) {
		t.Fatalf("missing explicit with B plan error = %v, want ErrConfirmationRequired", err)
	}
	if _, err := it.RemoveOwnedRegistration(ctx, planB, integration.Confirmation{Explicit: true, PlanDigest: "sha256:" + strings.Repeat("0", 64)}); !errors.Is(err, integration.ErrConfirmationMismatch) {
		t.Fatalf("wrong digest with B plan error = %v, want ErrConfirmationMismatch", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := it.RemoveOwnedRegistration(canceled, planB, integration.Confirmation{Explicit: true, PlanDigest: planB.Digest}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled B plan error = %v, want context.Canceled", err)
	}
	if got := cleaner.removeCount(); got != removeBefore {
		t.Fatalf("precedence checks reached the cleaner: %d calls", got-removeBefore)
	}

	cleanupPlan, err := it.PlanCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanCleanup: %v", err)
	}
	if _, err := it.Cleanup(ctx, cleanupPlan, integrationFakeConfirm(cleanupPlan)); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	integrationFakeRequireNoClaims(t, stateDirA)
	if got := cleaner.removeCount(); got != removeBefore {
		t.Fatalf("ordinary Cleanup reached the registration cleaner: %d calls", got-removeBefore)
	}

	cleaner.setPlan(integrationFakeRegistrationPlan(stateDirA))
	planA, err = it.PlanRegistrationCleanup(ctx)
	if err != nil {
		t.Fatalf("re-plan A: %v", err)
	}
	res, err = it.RemoveOwnedRegistration(ctx, planA, integration.Confirmation{Explicit: true, PlanDigest: planA.Digest})
	if err != nil || !res.Complete {
		t.Fatalf("same-root A removal: complete=%v err=%v", res.Complete, err)
	}
	if got := cleaner.removeCount(); got != removeBefore+1 {
		t.Fatalf("same-root A removal calls = %d, want %d", got, removeBefore+1)
	}

	failErr := errors.New("registration removal failed")
	cleaner.setRemoveErr(failErr)
	if _, err := it.RemoveOwnedRegistration(ctx, planA, integration.Confirmation{Explicit: true, PlanDigest: planA.Digest}); !errors.Is(err, failErr) {
		t.Fatalf("failed removal error = %v, want adapter error", err)
	}
	cleaner.setRemoveErr(nil)
	res, err = it.RemoveOwnedRegistration(ctx, planA, integration.Confirmation{Explicit: true, PlanDigest: planA.Digest})
	if err != nil || !res.Complete {
		t.Fatalf("retry removal: complete=%v err=%v", res.Complete, err)
	}
}

type integrationMacTestRunner struct {
	mu sync.Mutex

	bundlePath string
	appexPath  string
	registered bool
	election   string
	commands   []integrationmac.Command
}

func (r *integrationMacTestRunner) Run(ctx context.Context, cmd integrationmac.Command) (integrationmac.CommandResult, error) {
	if err := ctx.Err(); err != nil {
		return integrationmac.CommandResult{}, err
	}
	r.mu.Lock()
	r.commands = append(r.commands, cmd)
	r.mu.Unlock()
	switch cmd.Kind {
	case integrationmac.CmdPlutilJSON:
		if len(cmd.Args) != 5 {
			return integrationmac.CommandResult{}, fmt.Errorf("integrationMacTestRunner: malformed plutil args")
		}
		switch cmd.Args[4] {
		case filepath.Join(r.bundlePath, "Contents", "Info.plist"):
			return integrationmac.CommandResult{Stdout: []byte(`{"CFBundleIdentifier":"` + integrationmac.AppBundleIdentifier + `","CFBundleDocumentTypes":[]}`)}, nil
		case filepath.Join(r.appexPath, "Contents", "Info.plist"):
			stdout := fmt.Sprintf(`{"CFBundleIdentifier":%q,"NSExtension":{"NSExtensionPointIdentifier":%q,"NSExtensionPrincipalClass":%q}}`, integrationmac.ExtensionBundleIdentifier, integrationmac.ExtensionPointIdentifier, integrationmac.ExtensionPrincipalClass)
			return integrationmac.CommandResult{Stdout: []byte(stdout)}, nil
		default:
			return integrationmac.CommandResult{}, fmt.Errorf("integrationMacTestRunner: unexpected plutil target")
		}
	case integrationmac.CmdPluginkitMatch:
		r.mu.Lock()
		registered := r.registered
		appex := r.appexPath
		election := r.election
		r.mu.Unlock()
		if !registered {
			return integrationmac.CommandResult{Stdout: []byte("  (no matches)\n")}, nil
		}
		if election == "" {
			election = "-"
		}
		line := election + "    " + integrationmac.ExtensionBundleIdentifier + "(1.0)\t11111111-1111-1111-1111-111111111111\t2026-12-29 00:00:00 +0000\t" + appex + "\n (1 plug-in)\n"
		return integrationmac.CommandResult{Stdout: []byte(line)}, nil
	case integrationmac.CmdPluginkitRemove:
		r.mu.Lock()
		if len(cmd.Args) == 2 && cmd.Args[1] == r.appexPath {
			r.registered = false
		}
		r.mu.Unlock()
		return integrationmac.CommandResult{}, nil
	case integrationmac.CmdLSRegisterUnregister:
		return integrationmac.CommandResult{}, nil
	default:
		return integrationmac.CommandResult{}, fmt.Errorf("integrationMacTestRunner: unexpected command %s", cmd.Kind)
	}
}

func (r *integrationMacTestRunner) snapshot() []integrationmac.Command {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]integrationmac.Command(nil), r.commands...)
}

func (r *integrationMacTestRunner) setElection(election string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.election = election
}

func integrationMacTestRequireNoMutation(t *testing.T, commands []integrationmac.Command) {
	t.Helper()
	for _, cmd := range commands {
		switch cmd.Kind {
		case integrationmac.CmdPluginkitRemove, integrationmac.CmdLSRegisterUnregister, integrationmac.CmdPluginkitElectUse, integrationmac.CmdPluginkitElectIgnore, integrationmac.CmdDefaultsWrite, integrationmac.CmdDefaultsDelete:
			t.Fatalf("unexpected mutating command: %+v", cmd)
		}
	}
}

type integrationMacTestSignatures struct {
	mu        sync.Mutex
	team      string
	group     string
	untrusted bool
}

func (s *integrationMacTestSignatures) Read(ctx context.Context, bundlePath string) (integrationmac.SignatureInfo, error) {
	if err := ctx.Err(); err != nil {
		return integrationmac.SignatureInfo{}, err
	}
	s.mu.Lock()
	untrusted, team, group := s.untrusted, s.team, s.group
	s.mu.Unlock()
	if untrusted {
		return integrationmac.SignatureInfo{}, errors.New("integrationMacTestSignatures: untrusted signature")
	}
	authority := "Developer ID Application: Integration Test (" + team + ")"
	if strings.HasSuffix(bundlePath, ".appex") {
		return integrationmac.SignatureInfo{
			Identifier:  integrationmac.ExtensionBundleIdentifier,
			TeamID:      team,
			Authorities: []string{authority},
			AppGroups:   []string{group},
			Sandbox:     true,
		}, nil
	}
	return integrationmac.SignatureInfo{
		Identifier:  integrationmac.AppBundleIdentifier,
		TeamID:      team,
		Authorities: []string{authority},
		AppGroups:   []string{group},
	}, nil
}

func (s *integrationMacTestSignatures) setUntrusted(untrusted bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.untrusted = untrusted
}

type integrationMacTestStore struct{}

func (integrationMacTestStore) ReadPolicy(ctx context.Context, appGroup string) (integrationmac.PolicyState, error) {
	if err := ctx.Err(); err != nil {
		return integrationmac.PolicyState{}, err
	}
	return integrationmac.PolicyState{}, nil
}

func (integrationMacTestStore) WritePolicy(ctx context.Context, appGroup, value string) error {
	return errors.New("integrationMacTestStore: unexpected policy write")
}

func (integrationMacTestStore) DeletePolicy(ctx context.Context, appGroup string) error {
	return errors.New("integrationMacTestStore: unexpected policy delete")
}

func integrationMacTestEnv(t *testing.T) (root, home, bundle, appex, team, group string, manifest []byte) {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temp root: %v", err)
	}
	root = resolved
	home = filepath.Join(root, "home")
	bundle = filepath.Join(root, "MyGoZip.app")
	appex = filepath.Join(bundle, filepath.FromSlash(integrationmac.ExtensionRelativePath))
	team = "ABCDE12345"
	group = team + ".com.mygozip.app.shared"
	for _, dir := range []string{
		filepath.Join(bundle, "Contents"),
		filepath.Join(appex, "Contents"),
		filepath.Join(home, "Library", "Group Containers", group, "Library", "Preferences"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	for _, path := range []string{
		filepath.Join(bundle, "Contents", "Info.plist"),
		filepath.Join(appex, "Contents", "Info.plist"),
	} {
		if err := os.WriteFile(path, []byte("integration-test-placeholder"), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	manifest, err = os.ReadFile(filepath.Join("..", "..", "native", "shell", "generated", "shell-menu.json"))
	if err != nil {
		t.Fatalf("read generated shell manifest: %v", err)
	}
	return root, home, bundle, appex, team, group, manifest
}

func integrationMacTestWriteOwnershipLog(t *testing.T, stateDir, manifestVersion, appVersion string, entries []map[string]any) string {
	t.Helper()
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir state dir: %v", err)
	}
	if entries == nil {
		entries = []map[string]any{}
	}
	log := map[string]any{
		"schema":          1,
		"platform":        integrationmac.Platform,
		"appVersion":      appVersion,
		"manifestVersion": manifestVersion,
		"desired":         map[string]any{"openWith": false, "contextMenu": false},
		"entries":         entries,
	}
	data, err := json.Marshal(log)
	if err != nil {
		t.Fatalf("marshal ownership log: %v", err)
	}
	path := filepath.Join(stateDir, "integration-state.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write ownership log: %v", err)
	}
	return path
}

func TestIntegrationRealMacRegistrationBindingAndRemoval(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS adapter registration cleanup test")
	}
	ctx := context.Background()
	root, home, bundle, appex, team, group, manifest := integrationMacTestEnv(t)
	runner := &integrationMacTestRunner{bundlePath: bundle, appexPath: appex, registered: true}
	signatures := &integrationMacTestSignatures{team: team, group: group}
	adapter, err := integrationmac.New(integrationmac.Config{
		BundlePath:     bundle,
		AppGroup:       group,
		ExpectedTeamID: team,
		Manifest:       manifest,
	}, integrationmac.Deps{
		Runner:     runner,
		Signatures: signatures,
		Store:      integrationMacTestStore{},
		HomeDir:    home,
	})
	if err != nil {
		t.Fatalf("integrationmac.New: %v", err)
	}
	info, err := adapter.Info(ctx)
	if err != nil {
		t.Fatalf("adapter.Info: %v", err)
	}
	if info.Platform != integrationmac.Platform || info.ManifestVersion == "" {
		t.Fatalf("adapter info = %+v", info)
	}

	stateDirA := filepath.Join(root, "state-a")
	stateDirB := filepath.Join(root, "state-b")
	logA := integrationMacTestWriteOwnershipLog(t, stateDirA, info.ManifestVersion, "1.0.0", []map[string]any{{
		"component":   "contextMenu",
		"id":          "policy",
		"fingerprint": "sha256:" + strings.Repeat("a", 64),
	}})
	logB := integrationMacTestWriteOwnershipLog(t, stateDirB, info.ManifestVersion, "1.0.0", nil)
	if _, err := adapter.PlanRegistrationCleanup(ctx, integrationmac.RegistrationCleanupRequest{StateDir: stateDirA}); !errors.Is(err, integrationmac.ErrRegistrationCleanupNotReady) {
		t.Fatalf("adapter PlanRegistrationCleanup(A) error = %v, want ErrRegistrationCleanupNotReady", err)
	}
	it, err := NewIntegration(adapter, IntegrationOptions{StateDir: stateDirA, AppVersion: "1.0.0"})
	if err != nil {
		t.Fatalf("NewIntegration: %v", err)
	}
	if _, err := it.PlanRegistrationCleanup(ctx); !errors.Is(err, integrationmac.ErrRegistrationCleanupNotReady) {
		t.Fatalf("facade PlanRegistrationCleanup(A) error = %v, want ErrRegistrationCleanupNotReady", err)
	}
	planB, err := adapter.PlanRegistrationCleanup(ctx, integrationmac.RegistrationCleanupRequest{StateDir: stateDirB})
	if err != nil {
		t.Fatalf("adapter PlanRegistrationCleanup(B): %v", err)
	}
	if planB.OwnershipLogPath != logB {
		t.Fatalf("B plan ownership log = %q, want %q", planB.OwnershipLogPath, logB)
	}
	before := len(runner.snapshot())
	res, err := it.RemoveOwnedRegistration(ctx, planB, integration.Confirmation{Explicit: true, PlanDigest: planB.Digest})
	if !errors.Is(err, integration.ErrStalePlan) {
		t.Fatalf("RemoveOwnedRegistration(A facade, B plan) error = %v, want ErrStalePlan", err)
	}
	if res.Complete {
		t.Fatal("B plan removal reported complete")
	}
	if strings.Contains(err.Error(), stateDirA) || strings.Contains(err.Error(), stateDirB) || strings.Contains(err.Error(), "integration-state.json") {
		t.Fatalf("binding error echoed a path: %v", err)
	}
	if got := len(runner.snapshot()); got != before {
		t.Fatalf("binding rejection ran %d runner command(s), want 0", got-before)
	}
	if data, err := os.ReadFile(logA); err != nil || !bytes.Contains(data, []byte(`"policy"`)) {
		t.Fatalf("A ownership log changed or missing: err=%v data=%s", err, data)
	}
	if data, err := os.ReadFile(logB); err != nil || !bytes.Contains(data, []byte(`"entries":[]`)) {
		t.Fatalf("B ownership log changed or missing: err=%v data=%s", err, data)
	}

	logA = integrationMacTestWriteOwnershipLog(t, stateDirA, info.ManifestVersion, "1.0.0", nil)
	planA, err := it.PlanRegistrationCleanup(ctx)
	if err != nil {
		t.Fatalf("PlanRegistrationCleanup(A empty): %v", err)
	}
	if planA.OwnershipLogPath != logA || planA.OwnershipLogPath != filepath.Join(stateDirA, "integration-state.json") {
		t.Fatalf("A plan ownership log = %q, want %q", planA.OwnershipLogPath, logA)
	}
	runner.setElection("+")
	before = len(runner.snapshot())
	res, err = it.RemoveOwnedRegistration(ctx, planA, integration.Confirmation{Explicit: true, PlanDigest: planA.Digest})
	if !errors.Is(err, integrationmac.ErrRegistrationCleanupNotReady) {
		t.Fatalf("election-use removal error = %v, want ErrRegistrationCleanupNotReady", err)
	}
	if res.Complete {
		t.Fatal("election-use removal reported complete")
	}
	integrationMacTestRequireNoMutation(t, runner.snapshot()[before:])
	runner.setElection("")
	signatures.setUntrusted(true)
	before = len(runner.snapshot())
	res, err = it.RemoveOwnedRegistration(ctx, planA, integration.Confirmation{Explicit: true, PlanDigest: planA.Digest})
	if !errors.Is(err, integrationmac.ErrSelfIdentity) {
		t.Fatalf("untrusted-signature removal error = %v, want ErrSelfIdentity", err)
	}
	if res.Complete {
		t.Fatal("untrusted-signature removal reported complete")
	}
	integrationMacTestRequireNoMutation(t, runner.snapshot()[before:])
	signatures.setUntrusted(false)
	integrationMacTestWriteOwnershipLog(t, stateDirA, info.ManifestVersion, "2.0.0", nil)
	before = len(runner.snapshot())
	res, err = it.RemoveOwnedRegistration(ctx, planA, integration.Confirmation{Explicit: true, PlanDigest: planA.Digest})
	if !errors.Is(err, integration.ErrStalePlan) {
		t.Fatalf("stale A removal error = %v, want ErrStalePlan", err)
	}
	if res.Complete {
		t.Fatal("stale A removal reported complete")
	}
	for _, cmd := range runner.snapshot()[before:] {
		switch cmd.Kind {
		case integrationmac.CmdPluginkitRemove, integrationmac.CmdLSRegisterUnregister, integrationmac.CmdPluginkitElectUse, integrationmac.CmdPluginkitElectIgnore, integrationmac.CmdDefaultsWrite, integrationmac.CmdDefaultsDelete:
			t.Fatalf("stale A removal ran mutating command: %+v", cmd)
		}
	}

	logA = integrationMacTestWriteOwnershipLog(t, stateDirA, info.ManifestVersion, "1.0.0", nil)
	planA, err = it.PlanRegistrationCleanup(ctx)
	if err != nil {
		t.Fatalf("re-plan A: %v", err)
	}
	before = len(runner.snapshot())
	res, err = it.RemoveOwnedRegistration(ctx, planA, integration.Confirmation{Explicit: true, PlanDigest: planA.Digest})
	if err != nil || !res.Complete {
		t.Fatalf("A removal: complete=%v err=%v", res.Complete, err)
	}
	hasRemove, hasUnregister := false, false
	for _, cmd := range runner.snapshot()[before:] {
		switch cmd.Kind {
		case integrationmac.CmdPluginkitRemove:
			hasRemove = true
			if len(cmd.Args) != 2 || cmd.Args[1] != appex {
				t.Fatalf("pluginkit remove args = %v, want self appex", cmd.Args)
			}
		case integrationmac.CmdLSRegisterUnregister:
			hasUnregister = true
			if len(cmd.Args) != 2 || cmd.Args[1] != bundle {
				t.Fatalf("lsregister unregister args = %v, want self bundle", cmd.Args)
			}
		case integrationmac.CmdPluginkitElectUse, integrationmac.CmdPluginkitElectIgnore, integrationmac.CmdDefaultsWrite, integrationmac.CmdDefaultsDelete:
			t.Fatalf("explicit registration removal ran unexpected command: %+v", cmd)
		}
	}
	if !hasRemove || !hasUnregister {
		t.Fatalf("explicit removal commands: remove=%v unregister=%v", hasRemove, hasUnregister)
	}
}
