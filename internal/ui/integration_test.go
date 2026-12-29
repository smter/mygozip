package appui

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/integration"
	"mygozip/internal/integrationmac"
	"mygozip/internal/platform"
	"mygozip/internal/settings"
)

// ---- shared fakes for UI tests (real app.Service + fake engine) ----

type uiIntEngine struct {
	caps archive.Capabilities

	mu        sync.Mutex
	planCalls []archive.Request
	planFn    func(context.Context, archive.Request) (archive.OperationPlan, error)
}

func (e *uiIntEngine) Capabilities(context.Context) (archive.Capabilities, error) {
	return e.caps, nil
}

func (e *uiIntEngine) Inspect(context.Context, archive.ArchiveRef, archive.InspectOptions) (archive.ArchiveListing, error) {
	return archive.ArchiveListing{}, errors.New("test: inspect is not used")
}

func (e *uiIntEngine) Plan(ctx context.Context, req archive.Request) (archive.OperationPlan, error) {
	e.mu.Lock()
	e.planCalls = append(e.planCalls, req)
	fn := e.planFn
	e.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return archive.OperationPlan{}, errors.New("test: plan is not configured")
}

func (e *uiIntEngine) Run(context.Context, archive.OperationPlan, archive.RunOptions) (archive.RunResult, error) {
	return archive.RunResult{}, nil
}

func (e *uiIntEngine) planCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.planCalls)
}

func (e *uiIntEngine) requests() []archive.Request {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]archive.Request(nil), e.planCalls...)
}

type uiIntPlatform struct {
	mu       sync.Mutex
	shares   int
	reveals  []string
	trashed  []string
	openExts []string
}

func (p *uiIntPlatform) Share([]platform.ShareFile, string) error {
	p.mu.Lock()
	p.shares++
	p.mu.Unlock()
	return nil
}

func (p *uiIntPlatform) Reveal(path string) error {
	p.mu.Lock()
	p.reveals = append(p.reveals, path)
	p.mu.Unlock()
	return nil
}

func (p *uiIntPlatform) Trash(path string) error {
	p.mu.Lock()
	p.trashed = append(p.trashed, path)
	p.mu.Unlock()
	return nil
}

func (p *uiIntPlatform) OpenExternal(path string) error {
	p.mu.Lock()
	p.openExts = append(p.openExts, path)
	p.mu.Unlock()
	return nil
}

func uiIntCaps(t *testing.T) archive.Capabilities {
	t.Helper()
	levels, err := archive.NewLevelSet(0, 1, 2, 3, 4, 5, 6, 7, 8, 9)
	if err != nil {
		t.Fatalf("NewLevelSet: %v", err)
	}
	caps := archive.Capabilities{
		SnapshotID: "snap-ui-integration",
		Build:      archive.BuildInfo{UpstreamTag: "7.0.1935.0", UpstreamCommit: "test", Protocol: 1},
		Formats: []archive.FormatCapability{
			{Format: archive.FormatZip, Read: true, Write: true, WriteLevels: levels},
			{Format: archive.Format7z, Read: true, Write: true, WriteLevels: levels},
		},
		Hashers: []archive.RuntimeHasher{
			{Name: "CRC32", DigestSize: 4},
			{Name: "CRC64", DigestSize: 8},
			{Name: "SHA1", DigestSize: 20},
			{Name: "SHA256", DigestSize: 32},
		},
		SupportsSafeExtract: true,
	}
	if err := caps.Validate(); err != nil {
		t.Fatalf("caps.Validate: %v", err)
	}
	return caps
}

func uiIntService(t *testing.T) (*app.Service, *uiIntEngine) {
	t.Helper()
	svc, eng, _ := uiIntServiceWithPlatform(t, &uiIntPlatform{})
	return svc, eng
}

func uiIntServiceWithPlatform(t *testing.T, plat *uiIntPlatform) (*app.Service, *uiIntEngine, *uiIntPlatform) {
	t.Helper()
	store, err := settings.Open(filepath.Join(t.TempDir(), "settings.json"))
	if err != nil {
		t.Fatalf("settings.Open: %v", err)
	}
	eng := &uiIntEngine{caps: uiIntCaps(t)}
	svc, err := app.New(context.Background(), app.Options{
		Engine:       eng,
		Platform:     plat,
		Settings:     store,
		PlatformName: archive.PlatformMacOS,
		Gates: archive.StageGates{
			archive.GateRead:        true,
			archive.GateExtractSafe: true,
			archive.GateCreate:      true,
			archive.GateHash:        true,
			archive.GateShare:       true,
			archive.GateAppUI:       true,
		},
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc, eng, plat
}

// ---- fake platform integration adapter ----

type uiIntItemKey struct {
	component integration.Component
	id        integration.ItemID
}

type uiIntAdapter struct {
	mu       sync.Mutex
	platform string
	manifest string

	openWith    integration.ComponentInfo
	contextMenu integration.ComponentInfo
	items       map[uiIntItemKey]integration.Item

	inspectErr  error
	inspectGate <-chan struct{}
	compileErr  error
	mutateErr   error
	onMutate    func(integration.Mutation) error
	mutateCalls []integration.Mutation
}

func newUIIntAdapter(platformName string) *uiIntAdapter {
	a := &uiIntAdapter{
		platform: platformName,
		manifest: "manifest-test",
		items:    make(map[uiIntItemKey]integration.Item),
	}
	if platformName == "darwin" {
		a.openWith = integration.ComponentInfo{
			Supported: true,
			ReadOnly:  true,
			Present:   true,
			Mode:      "launchservices.staticAlternate",
			Notes:     []integration.Reason{{Code: "staticOpenWith"}, {Code: "defaultHandlerUntouched"}},
		}
		a.contextMenu = integration.ComponentInfo{
			Supported: true,
			Mode:      "finderSync",
			Notes: []integration.Reason{
				{Code: "finderSyncLoadingUnknown"},
				{Code: "policyVisibilityUnverified"},
				{Code: "macOSVersionMatrixUnverified"},
			},
		}
	} else {
		a.platform = "windows"
		a.openWith = integration.ComponentInfo{Supported: true, Mode: "perUserOpenWith"}
		a.contextMenu = integration.ComponentInfo{Supported: true, Mode: "legacyContextMenu"}
	}
	return a
}

func (a *uiIntAdapter) Info(context.Context) (integration.PlatformInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return integration.PlatformInfo{
		Platform:        a.platform,
		ManifestVersion: a.manifest,
		OpenWith:        a.openWith,
		ContextMenu:     a.contextMenu,
	}, nil
}

// PolicyItemID is the optional read-only selector used by the core's
// CurrentPolicy to identify the shared policy item without language probing.
func (a *uiIntAdapter) PolicyItemID() integration.ItemID { return "policy" }

func (a *uiIntAdapter) Inspect(ctx context.Context) (integration.Snapshot, error) {
	a.mu.Lock()
	gate := a.inspectGate
	a.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return integration.Snapshot{}, ctx.Err()
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.inspectErr != nil {
		return integration.Snapshot{}, a.inspectErr
	}
	items := make([]integration.Item, 0, len(a.items))
	for _, it := range a.items {
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Component != items[j].Component {
			return items[i].Component < items[j].Component
		}
		return items[i].ID < items[j].ID
	})
	return integration.Snapshot{Items: items}, nil
}

func (a *uiIntAdapter) Compile(_ context.Context, desired integration.Desired) ([]integration.Item, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.compileErr != nil {
		return nil, a.compileErr
	}
	var items []integration.Item
	if a.openWith.Supported && !a.openWith.ReadOnly && a.openWith.Blocked == nil && desired.OpenWith {
		items = append(items, integration.Item{Component: integration.ComponentOpenWith, ID: "openwith", Value: "v1"})
	}
	if a.contextMenu.Supported && !a.contextMenu.ReadOnly && a.contextMenu.Blocked == nil && desired.ContextMenu {
		policy, err := integration.ResolvePolicy(desired, a.manifest)
		if err != nil {
			return nil, err
		}
		data, err := integration.MarshalPolicy(policy)
		if err != nil {
			return nil, err
		}
		items = append(items, integration.Item{Component: integration.ComponentContextMenu, ID: "policy", Value: string(data)})
	}
	return items, nil
}

func (a *uiIntAdapter) Mutate(_ context.Context, m integration.Mutation) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.mutateCalls = append(a.mutateCalls, m)
	if a.mutateErr != nil {
		return a.mutateErr
	}
	key := uiIntItemKey{m.Item.Component, m.Item.ID}
	cur, present := a.items[key]
	switch m.Op {
	case integration.MutationCreate:
		if m.Expect.Present || present {
			return integration.ErrPrecondition
		}
		a.items[key] = m.Item
	case integration.MutationUpdate:
		if !m.Expect.Present || !present || cur.Value != m.Expect.Value {
			return integration.ErrPrecondition
		}
		a.items[key] = m.Item
	case integration.MutationDelete:
		if !m.Expect.Present || !present || cur.Value != m.Expect.Value {
			return integration.ErrPrecondition
		}
		delete(a.items, key)
	default:
		return integration.ErrPrecondition
	}
	if a.onMutate != nil {
		if err := a.onMutate(m); err != nil {
			return err
		}
	}
	return nil
}

func (a *uiIntAdapter) setItem(item integration.Item) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.items[uiIntItemKey{item.Component, item.ID}] = item
}

func (a *uiIntAdapter) item(component integration.Component, id integration.ItemID) (integration.Item, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	it, ok := a.items[uiIntItemKey{component, id}]
	return it, ok
}

func (a *uiIntAdapter) mutateCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.mutateCalls)
}

// uiIntCleanerAdapter adds the optional macOS registration cleanup API.
type uiIntCleanerAdapter struct {
	*uiIntAdapter

	cmu            sync.Mutex
	regPlanCalls   int
	regRemoveCalls int
	regPlanErr     error
	regRemoveErr   error
	lastRegPlan    integrationmac.RegistrationCleanupPlan
	lastRegConfirm integration.Confirmation
}

func newUIIntCleanerAdapter() *uiIntCleanerAdapter {
	return &uiIntCleanerAdapter{uiIntAdapter: newUIIntAdapter("darwin")}
}

func (a *uiIntCleanerAdapter) PlanRegistrationCleanup(_ context.Context, req integrationmac.RegistrationCleanupRequest) (integrationmac.RegistrationCleanupPlan, error) {
	a.cmu.Lock()
	defer a.cmu.Unlock()
	a.regPlanCalls++
	if a.regPlanErr != nil {
		return integrationmac.RegistrationCleanupPlan{}, a.regPlanErr
	}
	plan := integrationmac.RegistrationCleanupPlan{
		Platform:            "darwin",
		BundlePath:          "/self/MyGoZip.app",
		AppexPath:           "/self/MyGoZip.app/Contents/PlugIns/MyGoZipFinder.appex",
		ExtensionIdentifier: "com.mygozip.app.finder",
		TeamID:              "TEAM",
		Election:            "use",
		OwnershipLogPath:    filepath.Join(req.StateDir, "integration-state.json"),
		Steps: []integrationmac.RegistrationCleanupStep{
			{Op: "pluginkit.remove", Target: "/self/MyGoZip.app/Contents/PlugIns/MyGoZipFinder.appex"},
			{Op: "lsregister.unregister", Target: "/self/MyGoZip.app"},
		},
		Warnings: []string{"test registration warning"},
		Digest:   "sha256:test-registration-digest",
	}
	return plan, nil
}

func (a *uiIntCleanerAdapter) RemoveOwnedRegistration(_ context.Context, plan integrationmac.RegistrationCleanupPlan, confirm integration.Confirmation) (integrationmac.RegistrationCleanupResult, error) {
	a.cmu.Lock()
	defer a.cmu.Unlock()
	a.regRemoveCalls++
	a.lastRegPlan = plan
	a.lastRegConfirm = confirm
	if a.regRemoveErr != nil {
		return integrationmac.RegistrationCleanupResult{
			Complete: false,
			Steps:    []integrationmac.RegistrationCleanupStepOutcome{{Step: plan.Steps[0], Executed: false, Error: "test failure"}},
		}, a.regRemoveErr
	}
	res := integrationmac.RegistrationCleanupResult{Complete: true, Warnings: plan.Warnings}
	for _, step := range plan.Steps {
		res.Steps = append(res.Steps, integrationmac.RegistrationCleanupStepOutcome{Step: step, Executed: true})
	}
	return res, nil
}

func (a *uiIntCleanerAdapter) counts() (plan, remove int) {
	a.cmu.Lock()
	defer a.cmu.Unlock()
	return a.regPlanCalls, a.regRemoveCalls
}

// ---- trusted policy fake ----

func uiIntPolicy(legacy bool, ids ...string) trustedPolicyFunc {
	if ids == nil {
		ids = integration.DefaultPolicyCommandIDs()
		if legacy {
			ids = append(ids, integration.LegacyPolicyCommandIDs()...)
		}
	}
	p := integration.Policy{
		Version:         integration.PolicyVersion,
		ManifestVersion: "manifest-test",
		Language:        integration.LanguageEnglish,
		LegacyExtras:    legacy,
		CommandIDs:      append([]string(nil), ids...),
	}
	return func(context.Context) (integration.PolicyView, bool, error) {
		return integration.PolicyView{Policy: p, Platform: "windows"}, true, nil
	}
}

func uiIntPolicyUnavailable(reason string) trustedPolicyFunc {
	return func(context.Context) (integration.PolicyView, bool, error) {
		return integration.PolicyView{Reason: reason}, false, nil
	}
}

// ---- controller / tester helpers ----

func uiIntFacade(t *testing.T, adapter integration.Adapter, stateDir, appVersion string) *app.Integration {
	t.Helper()
	integ, err := app.NewIntegration(adapter, app.IntegrationOptions{StateDir: stateDir, AppVersion: appVersion})
	if err != nil {
		t.Fatalf("NewIntegration: %v", err)
	}
	return integ
}

func uiIntController(t *testing.T, svc *app.Service, integ *app.Integration, lang string, policy trustedPolicyFunc) *Controller {
	t.Helper()
	if policy == nil {
		policy = uiIntPolicy(false)
	}
	ctrl := &Controller{
		svc:          svc,
		opts:         Options{Version: "1.0.0-test", BuildType: "development", Platform: "macOS", OS: runtime.GOOS, Arch: runtime.GOARCH, Integration: integ, TrustedPolicy: policy},
		lang:         ui.NewSignal(lang),
		settingsRev:  ui.NewSignal(0),
		settingsOpen: ui.NewSignal(false),
		alert:        ui.NewSignal(alertState{}),
		tasks:        ui.NewSignalFunc[[]app.TaskView](nil, nil),
	}
	t.Cleanup(func() { ctrl.Close() })
	return ctrl
}

func waitUI(t *testing.T, tt *ui.Tester, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		tt.Frame()
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; texts=%q", what, tt.Texts())
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func clickUI(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err == nil {
		tt.Frame()
		return
	}
	for i := 0; i < 12; i++ {
		tt.Scroll(ui.Point{X: 590, Y: 420}, 0, 420)
		tt.Frame()
		if err := tt.Click(label); err == nil {
			tt.Frame()
			return
		}
	}
	for i := 0; i < 12; i++ {
		tt.Scroll(ui.Point{X: 590, Y: 420}, 0, -420)
		tt.Frame()
		if err := tt.Click(label); err == nil {
			tt.Frame()
			return
		}
	}
	t.Fatalf("could not click %q; texts=%q", label, tt.Texts())
}

func uiIntOpenPage(t *testing.T, ctrl *Controller) (*ui.Tester, func()) {
	t.Helper()
	tt := ui.NewTester(integrationPageView(ctrl), 1180, 1100)
	tt.Frame()
	ctrl.openSettings()
	if ctrl.settings == nil || ctrl.settings.Integration == nil {
		t.Fatalf("openSettings did not create integration state")
	}
	tt.Frame()
	return tt, func() {
		tt.Close()
		ctrl.Close()
	}
}

func uiIntWaitReady(t *testing.T, tt *ui.Tester, ctrl *Controller) {
	t.Helper()
	waitUI(t, tt, "integration ready", func() bool {
		st := ctrl.settings.Integration
		return st != nil && st.ready.Peek() && !st.loading.Peek()
	})
}

func uiIntApply(t *testing.T, integ *app.Integration, desired integration.Desired) {
	t.Helper()
	plan, err := integ.Plan(context.Background(), desired)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	res, err := integ.Apply(context.Background(), plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
	if err != nil || !res.Complete {
		t.Fatalf("Apply: err=%v complete=%v blockers=%v", err, res.Complete, res.Blockers)
	}
}

func uiIntDesired() integration.Desired {
	return integration.Desired{OpenWith: true, ContextMenu: true, LegacyExtras: false, Language: integration.LanguageEnglish}
}

// ---- tests ----

func TestIntegrationSettingsNilFacadeShowsUnconfigured(t *testing.T) {
	svc, _ := uiIntService(t)
	ctrl := uiIntController(t, svc, nil, langEn, nil)
	tt, done := uiIntOpenPage(t, ctrl)
	defer done()
	tt.Frame()
	waitUI(t, tt, "unconfigured text", func() bool {
		return tt.HasText("This build has no configured system integration adapter (no platform integration service injected); nothing is registered.")
	})
	if ctrl.settings.Integration.ready.Peek() {
		t.Fatalf("nil facade became ready")
	}
	if !tt.HasText("Retained targets (not implemented/verified)") {
		t.Fatalf("retained targets disappeared; texts=%q", tt.Texts())
	}
	if tt.HasText("Off · mode:") || tt.HasText("Written and observed (does not mean the file manager loaded it)") {
		t.Fatalf("nil facade showed off/applied; texts=%q", tt.Texts())
	}
}

func TestIntegrationSettingsLoadingErrorAndTwoLanguages(t *testing.T) {
	t.Run("loading then state", func(t *testing.T) {
		adapter := newUIIntAdapter("windows")
		gate := make(chan struct{})
		adapter.inspectGate = gate
		svc, _ := uiIntService(t)
		integ := uiIntFacade(t, adapter, filepath.Join(t.TempDir(), "state"), "1.0.0-test")
		ctrl := uiIntController(t, svc, integ, langEn, nil)
		tt, done := uiIntOpenPage(t, ctrl)
		defer done()
		waitUI(t, tt, "loading text", func() bool {
			return tt.HasText("Checking the current system integration state…")
		})
		if ctrl.settings.Integration.ready.Peek() {
			t.Fatalf("ready became true while Inspect was blocked")
		}
		close(gate)
		uiIntWaitReady(t, tt, ctrl)
		waitUI(t, tt, "off state", func() bool {
			return tt.HasText("Off · mode:") && tt.HasText("Windows per-user Open With candidate (never the default)") && tt.HasText("Windows 10 legacy IContextMenu")
		})
		if tt.HasText("Written and observed (does not mean the file manager loaded it)") {
			t.Fatalf("off state showed applied; texts=%q", tt.Texts())
		}
		if !tt.HasText("Real Windows Explorer/menu loading is not verified on this machine; applied only means the owned items were written and observed.") {
			t.Fatalf("Windows load caveat missing; texts=%q", tt.Texts())
		}
	})
	t.Run("inspect error is not off or applied", func(t *testing.T) {
		adapter := newUIIntAdapter("windows")
		adapter.inspectErr = errors.New("inspect failed test")
		svc, _ := uiIntService(t)
		integ := uiIntFacade(t, adapter, filepath.Join(t.TempDir(), "state"), "1.0.0-test")
		ctrl := uiIntController(t, svc, integ, langEn, nil)
		tt, done := uiIntOpenPage(t, ctrl)
		defer done()
		waitUI(t, tt, "inspect error text", func() bool {
			return tt.HasText("Checking system integration state failed:") && tt.HasText("inspect failed test")
		})
		if ctrl.settings.Integration.ready.Peek() {
			t.Fatalf("ready true after inspect error")
		}
		if tt.HasText("Off · mode:") || tt.HasText("Written and observed (does not mean the file manager loaded it)") {
			t.Fatalf("inspect error showed off/applied; texts=%q", tt.Texts())
		}
	})
	t.Run("Chinese strings", func(t *testing.T) {
		adapter := newUIIntAdapter("windows")
		svc, _ := uiIntService(t)
		integ := uiIntFacade(t, adapter, filepath.Join(t.TempDir(), "state"), "1.0.0-test")
		ctrl := uiIntController(t, svc, integ, langZh, nil)
		tt, done := uiIntOpenPage(t, ctrl)
		defer done()
		uiIntWaitReady(t, tt, ctrl)
		for _, want := range []string{
			"当前观测状态（分别显示各组件）",
			"未启用",
			"Windows 当前用户 Open With 候选（不抢默认）",
			"Windows 10 旧版 IContextMenu",
			"生成应用计划…",
			"兼容旧版额外项（3 个 legacy-only 命令）",
		} {
			if !tt.HasText(want) {
				t.Errorf("Chinese integration page lacks %q; texts=%q", want, tt.Texts())
			}
		}
	})
}

func TestIntegrationSettingsComponentStates(t *testing.T) {
	t.Run("unsupported", func(t *testing.T) {
		adapter := newUIIntAdapter("windows")
		adapter.openWith = integration.ComponentInfo{Supported: false, Notes: []integration.Reason{{Code: "unsupportedPlatform"}}}
		adapter.contextMenu = integration.ComponentInfo{Supported: false, Notes: []integration.Reason{{Code: "unsupportedPlatform"}}}
		svc, _ := uiIntService(t)
		integ := uiIntFacade(t, adapter, filepath.Join(t.TempDir(), "state"), "1.0.0-test")
		ctrl := uiIntController(t, svc, integ, langEn, nil)
		tt, done := uiIntOpenPage(t, ctrl)
		defer done()
		uiIntWaitReady(t, tt, ctrl)
		if !tt.HasText("Unsupported · mode:") {
			t.Fatalf("unsupported state missing; texts=%q", tt.Texts())
		}
		if ctrl.settings.Integration.canEnable.Peek() {
			t.Fatalf("enable allowed with no writable component")
		}
	})
	t.Run("blocked with reason", func(t *testing.T) {
		adapter := newUIIntAdapter("windows")
		adapter.contextMenu.Blocked = &integration.Reason{Code: "trustedSigningMissing", Message: "raw blocked"}
		svc, _ := uiIntService(t)
		integ := uiIntFacade(t, adapter, filepath.Join(t.TempDir(), "state"), "1.0.0-test")
		ctrl := uiIntController(t, svc, integ, langEn, nil)
		tt, done := uiIntOpenPage(t, ctrl)
		defer done()
		uiIntWaitReady(t, tt, ctrl)
		for _, want := range []string{"Blocked", "Trusted signing identity is missing (unconfigured or unsigned)"} {
			if !tt.HasText(want) {
				t.Errorf("blocked state lacks %q; texts=%q", want, tt.Texts())
			}
		}
	})
	t.Run("mac static read-only open with is not falsely disabled", func(t *testing.T) {
		adapter := newUIIntAdapter("darwin")
		svc, _ := uiIntService(t)
		integ := uiIntFacade(t, adapter, filepath.Join(t.TempDir(), "state"), "1.0.0-test")
		ctrl := uiIntController(t, svc, integ, langEn, nil)
		tt, done := uiIntOpenPage(t, ctrl)
		defer done()
		uiIntWaitReady(t, tt, ctrl)
		for _, want := range []string{
			"Static read-only (cannot be toggled at runtime)",
			"macOS static read-only Open With (Alternate): cannot be disabled at runtime and is removed only with the app.",
			"The static declaration is present.",
			"macOS Finder Sync extension",
			"Finder Sync loading in Finder is not observable through pluginkit; an election is not proof of loading.",
			"Applied policy is verified only as the App Group preferences file content; cfprefsd caching and native reads are not verified.",
			"Commands and output were checked against the documented tools; the macOS 13+ real-machine matrix is still required.",
		} {
			if !tt.HasText(want) {
				t.Errorf("mac page lacks %q; texts=%q", want, tt.Texts())
			}
		}
		clickUI(t, tt, "Enable system integration")
		clickUI(t, tt, "File manager context menu")
		clickUI(t, tt, "Generate apply plan…")
		waitUI(t, tt, "mac apply plan", func() bool {
			st := ctrl.settings.Integration
			return st.pendingKind == "apply" && st.pendingPlan != nil
		})
		st := ctrl.settings.Integration
		if !st.pendingPlan.Desired.OpenWith {
			t.Fatalf("static read-only Open With desired became false: %+v", st.pendingPlan.Desired)
		}
		for _, f := range st.pendingPlan.Warnings {
			if f.Code == integration.CodeCannotDisableReadOnly {
				t.Fatalf("plan tried to disable static read-only Open With: %+v", f)
			}
		}
	})
	t.Run("applied partial needsReapply", func(t *testing.T) {
		adapter := newUIIntAdapter("windows")
		stateDir := filepath.Join(t.TempDir(), "state")
		integ := uiIntFacade(t, adapter, stateDir, "1.0.0-test")
		uiIntApply(t, integ, uiIntDesired())
		svc, _ := uiIntService(t)
		ctrl := uiIntController(t, svc, integ, langEn, nil)
		tt, done := uiIntOpenPage(t, ctrl)
		defer done()
		uiIntWaitReady(t, tt, ctrl)
		if !tt.HasText("Written and observed (does not mean the file manager loaded it)") {
			t.Fatalf("applied state not shown; texts=%q", tt.Texts())
		}
		// External drift makes the component partial while preserving the foreign value.
		adapter.setItem(integration.Item{Component: integration.ComponentContextMenu, ID: "policy", Value: "foreign-value"})
		clickUI(t, tt, "Refresh state")
		waitUI(t, tt, "partial state", func() bool {
			return tt.HasText("Partial or changed outside MyGoZip")
		})
		if !tt.HasText("The item was changed outside MyGoZip; it is preserved and its ownership claim is released.") {
			t.Fatalf("partial reason missing; texts=%q", tt.Texts())
		}
		// A newer app version needs reapply without rewriting automatically.
		integ2 := uiIntFacade(t, adapter, stateDir, "2.0.0-test")
		ctrl2 := uiIntController(t, svc, integ2, langEn, nil)
		tt2, done2 := uiIntOpenPage(t, ctrl2)
		defer done2()
		uiIntWaitReady(t, tt2, ctrl2)
		if !tt2.HasText("Needs reapply") {
			t.Fatalf("needsReapply state missing; texts=%q", tt2.Texts())
		}
		if !tt2.HasText("The application version changed since this integration was applied.") {
			t.Fatalf("appVersionChanged reason missing; texts=%q", tt2.Texts())
		}
	})
}

func TestIntegrationSettingsPlanConfirmCancelAndApply(t *testing.T) {
	adapter := newUIIntAdapter("windows")
	svc, _ := uiIntService(t)
	integ := uiIntFacade(t, adapter, filepath.Join(t.TempDir(), "state"), "1.0.0-test")
	ctrl := uiIntController(t, svc, integ, langEn, nil)
	tt, done := uiIntOpenPage(t, ctrl)
	defer done()
	uiIntWaitReady(t, tt, ctrl)
	clickUI(t, tt, "Enable system integration")
	clickUI(t, tt, "Register “Open with”")
	clickUI(t, tt, "File manager context menu")
	st := ctrl.settings.Integration
	waitUI(t, tt, "desired enabled", func() bool {
		return st.enable.Peek() && st.openWith.Peek() && st.contextMenu.Peek()
	})
	clickUI(t, tt, "Generate apply plan…")
	waitUI(t, tt, "apply plan", func() bool { return st.pendingKind == "apply" && st.planDigest.Peek() != "" })
	if adapter.mutateCount() != 0 {
		t.Fatalf("plan generation mutated the system: %d", adapter.mutateCount())
	}
	digest := st.planDigest.Peek()
	for _, want := range []string{
		"Apply plan awaiting confirmation",
		"Plan digest: " + digest,
		"Planned operations:",
		"Create Open With: openwith",
		"Create Context menu: policy",
	} {
		if !tt.HasText(want) {
			t.Errorf("plan panel lacks %q; texts=%q", want, tt.Texts())
		}
	}
	// Explicit confirmation is required; direct handler call must not write.
	ctrl.confirmIntegrationPlan(st)
	tt.Frame()
	if adapter.mutateCount() != 0 {
		t.Fatalf("confirm without ack mutated the system")
	}
	if !strings.Contains(st.planErr.Peek(), "Check the confirmation first") {
		t.Fatalf("missing ack error = %q", st.planErr.Peek())
	}
	// Cancel drops the plan without writing.
	clickUI(t, tt, "Cancel plan")
	if st.pendingKind != "" || st.planDigest.Peek() != "" {
		t.Fatalf("cancel left a pending plan: kind=%q digest=%q", st.pendingKind, st.planDigest.Peek())
	}
	if adapter.mutateCount() != 0 {
		t.Fatalf("cancel mutated the system")
	}
	// Regenerate, acknowledge and apply.
	clickUI(t, tt, "Generate apply plan…")
	waitUI(t, tt, "second apply plan", func() bool { return st.pendingKind == "apply" && st.planDigest.Peek() != "" })
	clickUI(t, tt, "I have read the plan, digest, warnings and blockers and confirm executing this plan.")
	waitUI(t, tt, "ack", func() bool { return st.planAck.Peek() })
	clickUI(t, tt, "Confirm and execute plan")
	waitUI(t, tt, "apply result", func() bool {
		return !st.opBusy.Peek() && st.resultShown.Peek() && adapter.mutateCount() > 0
	})
	if !tt.HasText("Completed.") {
		t.Fatalf("apply result not complete; texts=%q", tt.Texts())
	}
	if st.state.Peek().ContextMenu.Status != integration.StatusApplied {
		t.Fatalf("context menu state = %q, want applied", st.state.Peek().ContextMenu.Status)
	}
	if !tt.HasText("Written and observed (does not mean the file manager loaded it)") {
		t.Fatalf("applied caveat missing; texts=%q", tt.Texts())
	}
	if adapter.mutateCount() == 0 {
		t.Fatalf("apply did not mutate")
	}
}

func TestIntegrationSettingsStalePlanAndForeignPreserved(t *testing.T) {
	t.Run("stale plan after external change", func(t *testing.T) {
		adapter := newUIIntAdapter("windows")
		svc, _ := uiIntService(t)
		integ := uiIntFacade(t, adapter, filepath.Join(t.TempDir(), "state"), "1.0.0-test")
		ctrl := uiIntController(t, svc, integ, langEn, nil)
		tt, done := uiIntOpenPage(t, ctrl)
		defer done()
		uiIntWaitReady(t, tt, ctrl)
		clickUI(t, tt, "Enable system integration")
		clickUI(t, tt, "File manager context menu")
		clickUI(t, tt, "Generate apply plan…")
		st := ctrl.settings.Integration
		waitUI(t, tt, "plan", func() bool { return st.pendingKind == "apply" && st.planDigest.Peek() != "" })
		// External change between plan and confirmation must reject the stale digest.
		adapter.setItem(integration.Item{Component: integration.ComponentContextMenu, ID: "policy", Value: "foreign-after-plan"})
		clickUI(t, tt, "I have read the plan, digest, warnings and blockers and confirm executing this plan.")
		clickUI(t, tt, "Confirm and execute plan")
		waitUI(t, tt, "stale error", func() bool {
			return strings.Contains(st.planErr.Peek(), "The plan is stale or the state changed")
		})
		if adapter.mutateCount() != 0 {
			t.Fatalf("stale apply mutated the system: %d", adapter.mutateCount())
		}
		if st.pendingKind != "" || st.planDigest.Peek() != "" {
			t.Fatalf("stale apply left a pending plan")
		}
		// The stale path re-inspects; a fresh plan then reports the foreign value as preserved.
		uiIntWaitReady(t, tt, ctrl)
		clickUI(t, tt, "Generate apply plan…")
		waitUI(t, tt, "fresh plan", func() bool { return st.pendingKind == "apply" && st.planDigest.Peek() != "" })
		if !strings.Contains(st.planSummary.Peek(), "An item not owned by MyGoZip exists at this location; it is preserved.") {
			t.Fatalf("fresh plan summary lacks foreign blocker: %q", st.planSummary.Peek())
		}
		if adapter.mutateCount() != 0 {
			t.Fatalf("stale/fresh plan mutated the system: %d", adapter.mutateCount())
		}
	})
	t.Run("foreign item blocks apply and is preserved", func(t *testing.T) {
		adapter := newUIIntAdapter("windows")
		adapter.setItem(integration.Item{Component: integration.ComponentContextMenu, ID: "policy", Value: "foreign-value"})
		svc, _ := uiIntService(t)
		integ := uiIntFacade(t, adapter, filepath.Join(t.TempDir(), "state"), "1.0.0-test")
		ctrl := uiIntController(t, svc, integ, langEn, nil)
		tt, done := uiIntOpenPage(t, ctrl)
		defer done()
		uiIntWaitReady(t, tt, ctrl)
		clickUI(t, tt, "Enable system integration")
		clickUI(t, tt, "File manager context menu")
		clickUI(t, tt, "Generate apply plan…")
		st := ctrl.settings.Integration
		waitUI(t, tt, "plan with blocker", func() bool { return st.pendingKind == "apply" && st.planDigest.Peek() != "" })
		if !strings.Contains(st.planSummary.Peek(), "An item not owned by MyGoZip exists at this location; it is preserved.") {
			t.Fatalf("plan summary lacks foreign blocker: %q", st.planSummary.Peek())
		}
		clickUI(t, tt, "I have read the plan, digest, warnings and blockers and confirm executing this plan.")
		clickUI(t, tt, "Confirm and execute plan")
		waitUI(t, tt, "incomplete result", func() bool { return st.resultShown.Peek() && !st.opBusy.Peek() })
		if !strings.Contains(st.resultErr.Peek(), "did not complete fully") {
			t.Fatalf("result error = %q, want incomplete", st.resultErr.Peek())
		}
		if adapter.mutateCount() != 0 {
			t.Fatalf("foreign item caused a mutation: %d", adapter.mutateCount())
		}
		it, ok := adapter.item(integration.ComponentContextMenu, "policy")
		if !ok || it.Value != "foreign-value" {
			t.Fatalf("foreign item changed: %+v ok=%v", it, ok)
		}
	})
}

func TestIntegrationSettingsMacCleanupAndRegistrationSeparate(t *testing.T) {
	adapter := newUIIntCleanerAdapter()
	svc, _ := uiIntService(t)
	stateDir := filepath.Join(t.TempDir(), "state")
	integ := uiIntFacade(t, adapter, stateDir, "1.0.0-test")
	ctrl := uiIntController(t, svc, integ, langEn, nil)
	tt, done := uiIntOpenPage(t, ctrl)
	defer done()
	uiIntWaitReady(t, tt, ctrl)
	st := ctrl.settings.Integration
	if st.platform.Peek() != "darwin" {
		t.Fatalf("platform = %q, want darwin", st.platform.Peek())
	}
	clickUI(t, tt, "Enable system integration")
	clickUI(t, tt, "File manager context menu")
	clickUI(t, tt, "Generate apply plan…")
	waitUI(t, tt, "apply plan", func() bool { return st.pendingKind == "apply" && st.planDigest.Peek() != "" })
	clickUI(t, tt, "I have read the plan, digest, warnings and blockers and confirm executing this plan.")
	clickUI(t, tt, "Confirm and execute plan")
	waitUI(t, tt, "applied", func() bool {
		return st.resultShown.Peek() && !st.opBusy.Peek() && st.state.Peek().ContextMenu.Status == integration.StatusApplied
	})
	if p, r := adapter.counts(); p != 0 || r != 0 {
		t.Fatalf("ordinary apply called registration cleaner: plan=%d remove=%d", p, r)
	}
	// Ordinary disable removes owned items without -r/-u.
	clickUI(t, tt, "Enable system integration")
	clickUI(t, tt, "Generate apply plan…")
	waitUI(t, tt, "disable plan", func() bool { return st.pendingKind == "apply" && st.planDigest.Peek() != "" })
	clickUI(t, tt, "I have read the plan, digest, warnings and blockers and confirm executing this plan.")
	clickUI(t, tt, "Confirm and execute plan")
	waitUI(t, tt, "disabled", func() bool {
		return st.resultShown.Peek() && !st.opBusy.Peek() && st.state.Peek().ContextMenu.Status == integration.StatusOff
	})
	if p, r := adapter.counts(); p != 0 || r != 0 {
		t.Fatalf("ordinary disable called registration cleaner: plan=%d remove=%d", p, r)
	}
	// Registration cleanup is refused until core Cleanup completed.
	ctrl.generateIntegrationRegistrationPlan(st)
	tt.Frame()
	if !strings.Contains(st.planErr.Peek(), "Complete core cleanup") {
		t.Fatalf("registration plan before core cleanup error = %q", st.planErr.Peek())
	}
	if p, r := adapter.counts(); p != 0 || r != 0 {
		t.Fatalf("refused registration plan called cleaner: plan=%d remove=%d", p, r)
	}
	// Core cleanup is separate and explicit.
	clickUI(t, tt, "Generate cleanup plan…")
	waitUI(t, tt, "cleanup plan", func() bool { return st.pendingKind == "cleanup" && st.planDigest.Peek() != "" })
	clickUI(t, tt, "I have read the plan, digest, warnings and blockers and confirm executing this plan.")
	clickUI(t, tt, "Confirm and execute plan")
	waitUI(t, tt, "cleanup done", func() bool { return st.resultShown.Peek() && !st.opBusy.Peek() && st.coreCleanupDone.Peek() })
	if p, r := adapter.counts(); p != 0 || r != 0 {
		t.Fatalf("core cleanup called registration cleaner: plan=%d remove=%d", p, r)
	}
	coreMutates := adapter.mutateCount()
	// Registration removal is a separate digest-bound plan and explicit confirm.
	clickUI(t, tt, "Generate macOS registration removal plan…")
	waitUI(t, tt, "registration plan", func() bool { return st.pendingKind == "registration" && st.planDigest.Peek() != "" })
	if !tt.HasText("Plan digest: sha256:test-registration-digest") {
		t.Fatalf("registration digest missing; texts=%q", tt.Texts())
	}
	clickUI(t, tt, "I have read the plan, digest, warnings and blockers and confirm executing this plan.")
	clickUI(t, tt, "Confirm and execute plan")
	waitUI(t, tt, "registration result", func() bool {
		_, r := adapter.counts()
		return r == 1 && st.resultShown.Peek() && !st.opBusy.Peek()
	})
	if p, r := adapter.counts(); p != 1 || r != 1 {
		t.Fatalf("registration counts plan=%d remove=%d, want 1/1", p, r)
	}
	adapter.cmu.Lock()
	confirm := adapter.lastRegConfirm
	plan := adapter.lastRegPlan
	adapter.cmu.Unlock()
	if !confirm.Explicit || confirm.PlanDigest != plan.Digest || confirm.PlanDigest == "" {
		t.Fatalf("registration confirm not explicit/digest-bound: %+v plan digest=%q", confirm, plan.Digest)
	}
	if plan.OwnershipLogPath != filepath.Join(stateDir, "integration-state.json") {
		t.Fatalf("registration plan ownership log = %q", plan.OwnershipLogPath)
	}
	if adapter.mutateCount() != coreMutates {
		t.Fatalf("registration removal touched core items: before=%d after=%d", coreMutates, adapter.mutateCount())
	}
	if !tt.HasText("Completed.") {
		t.Fatalf("registration result not complete; texts=%q", tt.Texts())
	}
}

func TestIntegrationSettingsRegistrationStaleReconfirm(t *testing.T) {
	adapter := newUIIntCleanerAdapter()
	svc, _ := uiIntService(t)
	integ := uiIntFacade(t, adapter, filepath.Join(t.TempDir(), "state"), "1.0.0-test")
	ctrl := uiIntController(t, svc, integ, langEn, nil)
	tt, done := uiIntOpenPage(t, ctrl)
	defer done()
	uiIntWaitReady(t, tt, ctrl)
	st := ctrl.settings.Integration
	// No claims: core cleanup completes without steps and sets the gate.
	clickUI(t, tt, "Generate cleanup plan…")
	waitUI(t, tt, "cleanup plan", func() bool { return st.pendingKind == "cleanup" && st.planDigest.Peek() != "" })
	clickUI(t, tt, "I have read the plan, digest, warnings and blockers and confirm executing this plan.")
	clickUI(t, tt, "Confirm and execute plan")
	waitUI(t, tt, "cleanup done", func() bool { return st.resultShown.Peek() && !st.opBusy.Peek() && st.coreCleanupDone.Peek() })
	// First removal is stale; the plan must be discarded and reconfirmed.
	adapter.cmu.Lock()
	adapter.regRemoveErr = integration.ErrStalePlan
	adapter.cmu.Unlock()
	clickUI(t, tt, "Generate macOS registration removal plan…")
	waitUI(t, tt, "registration plan", func() bool { return st.pendingKind == "registration" && st.planDigest.Peek() != "" })
	clickUI(t, tt, "I have read the plan, digest, warnings and blockers and confirm executing this plan.")
	clickUI(t, tt, "Confirm and execute plan")
	waitUI(t, tt, "stale registration", func() bool {
		return strings.Contains(st.planErr.Peek(), "The plan is stale or the state changed")
	})
	if st.pendingKind != "" || st.planDigest.Peek() != "" {
		t.Fatalf("stale registration left a pending plan")
	}
	// A fresh plan and confirmation succeeds after the adapter recovers.
	adapter.cmu.Lock()
	adapter.regRemoveErr = nil
	adapter.cmu.Unlock()
	uiIntWaitReady(t, tt, ctrl)
	// The stale path re-inspected; re-run core cleanup gate before registration.
	clickUI(t, tt, "Generate cleanup plan…")
	waitUI(t, tt, "cleanup plan 2", func() bool { return st.pendingKind == "cleanup" && st.planDigest.Peek() != "" })
	clickUI(t, tt, "I have read the plan, digest, warnings and blockers and confirm executing this plan.")
	clickUI(t, tt, "Confirm and execute plan")
	waitUI(t, tt, "cleanup done 2", func() bool { return st.resultShown.Peek() && !st.opBusy.Peek() && st.coreCleanupDone.Peek() })
	clickUI(t, tt, "Generate macOS registration removal plan…")
	waitUI(t, tt, "registration plan 2", func() bool { return st.pendingKind == "registration" && st.planDigest.Peek() != "" })
	clickUI(t, tt, "I have read the plan, digest, warnings and blockers and confirm executing this plan.")
	clickUI(t, tt, "Confirm and execute plan")
	waitUI(t, tt, "registration done", func() bool {
		_, r := adapter.counts()
		return r == 2 && st.resultShown.Peek() && !st.opBusy.Peek() && st.resultErr.Peek() == ""
	})
}

func TestIntegrationSettingsDialogTabAndCancelNoWrite(t *testing.T) {
	adapter := newUIIntAdapter("windows")
	svc, _ := uiIntService(t)
	integ := uiIntFacade(t, adapter, filepath.Join(t.TempDir(), "state"), "1.0.0-test")
	ctrl := uiIntController(t, svc, integ, langEn, nil)
	tt := ui.NewTester(func() {
		ctrl.ui = ui.Current()
		ui.Current().SetThemes(appLightTheme, appDarkTheme)
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() { ctrl.settingsDialog() })
	}, 1180, 900)
	defer func() { tt.Close(); ctrl.Close() }()
	tt.Frame()
	ctrl.openSettings()
	tt.Frame()
	waitUI(t, tt, "settings dialog", func() bool { return tt.HasText("System integration") })
	clickUI(t, tt, "System integration")
	uiIntWaitReady(t, tt, ctrl)
	clickUI(t, tt, "Enable system integration")
	clickUI(t, tt, "File manager context menu")
	clickUI(t, tt, "Generate apply plan…")
	st := ctrl.settings.Integration
	waitUI(t, tt, "plan", func() bool { return st.pendingKind == "apply" && st.planDigest.Peek() != "" })
	clickUI(t, tt, "Cancel")
	waitUI(t, tt, "settings closed", func() bool { return !ctrl.settingsOpen.Peek() })
	if adapter.mutateCount() != 0 {
		t.Fatalf("dialog Cancel wrote to the system: %d", adapter.mutateCount())
	}
}

func TestIntegrationSettingsRetainsBookmarksToolbarAndShareDefaults(t *testing.T) {
	// This guard checks the retained settings targets and default update off
	// remain visible alongside the real integration page.
	adapter := newUIIntAdapter("windows")
	svc, _ := uiIntService(t)
	integ := uiIntFacade(t, adapter, filepath.Join(t.TempDir(), "state"), "1.0.0-test")
	ctrl := uiIntController(t, svc, integ, langEn, nil)
	tt, done := uiIntOpenPage(t, ctrl)
	defer done()
	uiIntWaitReady(t, tt, ctrl)
	for _, want := range []string{
		"Retained targets (not implemented/verified)",
		"Extract directly when opening an archive",
		"Safety mark propagation (Zone.Id / quarantine)",
		"How to set as default…",
	} {
		if !tt.HasText(want) {
			t.Errorf("integration page lost retained target %q; texts=%q", want, tt.Texts())
		}
	}
	// The 10 bookmark slots and toolbar/task-center signals are still present.
	if got := len(ctrl.svc.Settings().Bookmarks); got != 10 {
		t.Fatalf("bookmark slots = %d, want 10", got)
	}
	if ctrl.tasks == nil {
		t.Fatalf("task signal missing")
	}
	if ctrl.svc.Settings().Language == "" {
		t.Fatalf("settings language unexpectedly empty")
	}
}

func TestIntegrationSettingsForeignAndErrorNeverClaimSuccess(t *testing.T) {
	// Compile error is surfaced and never becomes a plan or a write.
	adapter := newUIIntAdapter("windows")
	adapter.compileErr = errors.New("compile failed test")
	svc, _ := uiIntService(t)
	integ := uiIntFacade(t, adapter, filepath.Join(t.TempDir(), "state"), "1.0.0-test")
	ctrl := uiIntController(t, svc, integ, langEn, nil)
	tt, done := uiIntOpenPage(t, ctrl)
	defer done()
	uiIntWaitReady(t, tt, ctrl)
	clickUI(t, tt, "Enable system integration")
	clickUI(t, tt, "File manager context menu")
	clickUI(t, tt, "Generate apply plan…")
	st := ctrl.settings.Integration
	waitUI(t, tt, "plan error", func() bool { return st.planErr.Peek() != "" })
	if !strings.Contains(st.planErr.Peek(), "Operation failed") {
		t.Fatalf("compile error not surfaced: %q", st.planErr.Peek())
	}
	if st.pendingKind != "" || st.planDigest.Peek() != "" {
		t.Fatalf("compile error left a pending plan")
	}
	if adapter.mutateCount() != 0 {
		t.Fatalf("compile error mutated the system")
	}
}

func TestIntegrationSettingsUsesRealCurrentPolicyGetter(t *testing.T) {
	adapter := newUIIntAdapter("windows")
	svc, _ := uiIntService(t)
	integ := uiIntFacade(t, adapter, filepath.Join(t.TempDir(), "state"), "1.0.0-test")
	ids := append(integration.DefaultPolicyCommandIDs(), string(command.IDArchiveOpenWith))
	desired := integration.Desired{OpenWith: true, ContextMenu: true, CommandIDs: ids, LegacyExtras: true, Language: integration.LanguageEnglish}
	uiIntApply(t, integ, desired)
	ctrl := uiIntController(t, svc, integ, langEn, uiIntPolicy(false))
	// Force the UI to use the real facade getter instead of the test policy.
	ctrl.opts.TrustedPolicy = nil
	tt, done := uiIntOpenPage(t, ctrl)
	defer done()
	uiIntWaitReady(t, tt, ctrl)
	st := ctrl.settings.Integration
	if !st.policyKnown.Peek() {
		t.Fatalf("real CurrentPolicy getter was not trusted; reason=%q", st.policyReason.Peek())
	}
	if !st.legacyExtras.Peek() {
		t.Fatalf("real CurrentPolicy legacyExtras was not seeded true")
	}
	for _, row := range st.commands {
		if row.ID == string(command.IDArchiveOpenWith) && !row.Signal.Peek() {
			t.Fatalf("real CurrentPolicy command list was not seeded")
		}
	}
}

func TestIntegrationSettingsApplyFailureShowsIncompleteResult(t *testing.T) {
	adapter := newUIIntAdapter("windows")
	adapter.onMutate = func(m integration.Mutation) error {
		if m.Op == integration.MutationCreate && m.Item.Component == integration.ComponentContextMenu {
			item := m.Item
			return &integration.PartialMutationError{Err: errors.New("residual failure test"), Residual: &item}
		}
		return nil
	}
	svc, _ := uiIntService(t)
	integ := uiIntFacade(t, adapter, filepath.Join(t.TempDir(), "state"), "1.0.0-test")
	ctrl := uiIntController(t, svc, integ, langEn, nil)
	tt, done := uiIntOpenPage(t, ctrl)
	defer done()
	uiIntWaitReady(t, tt, ctrl)
	clickUI(t, tt, "Enable system integration")
	clickUI(t, tt, "File manager context menu")
	clickUI(t, tt, "Generate apply plan…")
	st := ctrl.settings.Integration
	waitUI(t, tt, "plan", func() bool { return st.pendingKind == "apply" && st.planDigest.Peek() != "" })
	clickUI(t, tt, "I have read the plan, digest, warnings and blockers and confirm executing this plan.")
	clickUI(t, tt, "Confirm and execute plan")
	waitUI(t, tt, "incomplete result", func() bool { return st.resultShown.Peek() && !st.opBusy.Peek() })
	if !strings.Contains(st.resultBody.Peek(), "Incomplete") {
		t.Fatalf("result body does not say incomplete: %q", st.resultBody.Peek())
	}
	if st.resultErr.Peek() == "" {
		t.Fatalf("failed apply reported no error")
	}
	if st.state.Peek().ContextMenu.Status == integration.StatusApplied {
		t.Fatalf("failed residual apply still showed applied")
	}
}
