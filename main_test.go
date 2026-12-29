package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/egoist/mygo"

	"mygozip/internal/appconfig"
	"mygozip/internal/resourcebudget"
	"mygozip/internal/settings"
	"mygozip/internal/shellbridge"
)

type pathCall struct {
	name string
	path string
}

func envLookup(values map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		v, ok := values[key]
		return v, ok
	}
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func TestConfigureUserDataWithoutOverrideLeavesProductionPathsAlone(t *testing.T) {
	var envCalls, pathCalls []string
	override, err := configureUserData(
		func(string) (string, bool) { return "", false },
		func(k, _ string) error { envCalls = append(envCalls, k); return nil },
		func(n mygo.PathName, _ string) { pathCalls = append(pathCalls, string(n)) },
	)
	if err != nil || override {
		t.Fatalf("configureUserData() = override %v, err %v; want no override and no error", override, err)
	}
	if len(envCalls) != 0 || len(pathCalls) != 0 {
		t.Fatalf("unset override called env %v and paths %v; production defaults must be untouched", envCalls, pathCalls)
	}
}

func TestConfigureUserDataOverrideMapsAllWritablePaths(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	env := map[string]string{appconfig.EnvUserDataDir: root}
	var envCalls []string
	var pathCalls []pathCall
	override, err := configureUserData(
		envLookup(env),
		func(k, v string) error { envCalls = append(envCalls, k+"="+v); env[k] = v; return nil },
		func(n mygo.PathName, p string) { pathCalls = append(pathCalls, pathCall{name: string(n), path: p}) },
	)
	if err != nil || !override {
		t.Fatalf("configureUserData() = override %v, err %v; want active override", override, err)
	}
	if len(envCalls) != 1 || envCalls[0] != appconfig.EnvAutomation+"="+filepath.Join(root, "automation.sock") {
		t.Fatalf("automation env calls = %v; want one private socket", envCalls)
	}
	want := []pathCall{
		{name: string(mygo.PathUserData), path: root},
		{name: string(mygo.PathCache), path: filepath.Join(root, "cache")},
		{name: string(mygo.PathLogs), path: filepath.Join(root, "logs")},
	}
	if !reflect.DeepEqual(pathCalls, want) {
		t.Fatalf("path calls = %+v; want %+v", pathCalls, want)
	}
	for _, c := range pathCalls {
		if !within(root, c.path) {
			t.Fatalf("%s path %q is outside the private root %q", c.name, c.path, root)
		}
		info, err := os.Stat(c.path)
		if err != nil || !info.IsDir() {
			t.Fatalf("%s path %q is not a prepared directory: %v", c.name, c.path, err)
		}
	}
}

func TestConfigureUserDataKeepsExplicitAutomationSocket(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	socket := filepath.Join(t.TempDir(), "explicit.sock")
	env := map[string]string{appconfig.EnvUserDataDir: root, appconfig.EnvAutomation: socket}
	var envCalls, pathCalls []string
	override, err := configureUserData(
		envLookup(env),
		func(k, _ string) error { envCalls = append(envCalls, k); return nil },
		func(n mygo.PathName, _ string) { pathCalls = append(pathCalls, string(n)) },
	)
	if err != nil || !override {
		t.Fatalf("configureUserData() = override %v, err %v", override, err)
	}
	if len(envCalls) != 0 {
		t.Fatalf("explicit MYGO_AUTOMATION was overwritten via %v", envCalls)
	}
	if len(pathCalls) != 3 {
		t.Fatalf("path calls = %v; want three writable paths", pathCalls)
	}
}

func TestConfigureUserDataTreatsEmptyAutomationEnvAsUnset(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	env := map[string]string{appconfig.EnvUserDataDir: root, appconfig.EnvAutomation: ""}
	var envCalls []string
	override, err := configureUserData(
		envLookup(env),
		func(k, v string) error { envCalls = append(envCalls, k+"="+v); env[k] = v; return nil },
		func(mygo.PathName, string) {},
	)
	if err != nil || !override {
		t.Fatalf("configureUserData() = override %v, err %v", override, err)
	}
	want := appconfig.EnvAutomation + "=" + filepath.Join(root, "automation.sock")
	if len(envCalls) != 1 || envCalls[0] != want {
		t.Fatalf("automation env calls = %v; want [%s]", envCalls, want)
	}
}

func TestConfigureUserDataRejectsInvalidOverrideWithoutSideEffects(t *testing.T) {
	cases := []string{"", "   ", "relative", "./relative", "/tmp/x\x00y"}
	if runtime.GOOS != "windows" {
		cases = append(cases, "/")
	}
	for _, raw := range cases {
		env := map[string]string{appconfig.EnvUserDataDir: raw}
		var envCalls, pathCalls []string
		override, err := configureUserData(
			envLookup(env),
			func(k, _ string) error { envCalls = append(envCalls, k); return nil },
			func(n mygo.PathName, _ string) { pathCalls = append(pathCalls, string(n)) },
		)
		if err == nil || !override {
			t.Fatalf("override %q: override=%v err=%v; want an active override that fails", raw, override, err)
		}
		if !strings.Contains(err.Error(), appconfig.EnvUserDataDir) {
			t.Fatalf("override %q error %q does not name %s", raw, err, appconfig.EnvUserDataDir)
		}
		if len(envCalls) != 0 || len(pathCalls) != 0 {
			t.Fatalf("invalid override %q called env %v and paths %v; must fail before side effects", raw, envCalls, pathCalls)
		}
	}
}

func TestConfigureUserDataRejectsUnpreparableOverride(t *testing.T) {
	root := filepath.Join(t.TempDir(), "occupied")
	if err := os.WriteFile(root, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{appconfig.EnvUserDataDir: root}
	var envCalls, pathCalls []string
	override, err := configureUserData(
		envLookup(env),
		func(k, _ string) error { envCalls = append(envCalls, k); return nil },
		func(n mygo.PathName, _ string) { pathCalls = append(pathCalls, string(n)) },
	)
	if err == nil || !override {
		t.Fatalf("configureUserData() = override %v, err %v; want failure", override, err)
	}
	if len(envCalls) != 0 || len(pathCalls) != 0 {
		t.Fatalf("preparation failure called env %v and paths %v; must fail before side effects", envCalls, pathCalls)
	}
}

func TestConfigureUserDataAppliesToMyGoPaths(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	env := map[string]string{appconfig.EnvUserDataDir: root}
	t.Cleanup(func() {
		mygo.App.SetPath(mygo.PathUserData, "")
		mygo.App.SetPath(mygo.PathCache, "")
		mygo.App.SetPath(mygo.PathLogs, "")
	})
	override, err := configureUserData(
		envLookup(env),
		func(k, v string) error { env[k] = v; return nil },
		mygo.App.SetPath,
	)
	if err != nil || !override {
		t.Fatalf("configureUserData() = override %v, err %v", override, err)
	}
	want := map[mygo.PathName]string{
		mygo.PathUserData: root,
		mygo.PathCache:    filepath.Join(root, "cache"),
		mygo.PathLogs:     filepath.Join(root, "logs"),
	}
	for name, expected := range want {
		got, err := mygo.App.Path(name)
		if err != nil || got != expected {
			t.Fatalf("mygo.App.Path(%s) = %q, %v; want %q", name, got, err, expected)
		}
	}
}

func TestResourceBudgetForResolvedSettings(t *testing.T) {
	autoPolicy, autoBudget, err := resourceBudgetFor(settings.DefaultResources())
	if err != nil {
		t.Fatalf("resourceBudgetFor(Auto): %v", err)
	}
	if autoPolicy != resourcebudget.DefaultPolicy() || autoBudget == nil || autoBudget.Policy() != autoPolicy {
		t.Fatalf("Auto budget = %+v / %+v, want shared Auto defaults", autoPolicy, autoBudget)
	}
	if usage := autoBudget.Usage(); usage.UsedBytes != 0 || usage.ActiveSlots != 0 || usage.ActiveLeases != 0 {
		t.Fatalf("fresh Auto budget usage = %+v, want empty", usage)
	}

	custom := settings.Resources{
		Mode: settings.ResourceModeCustom, MaxRunBytes: 1 << 20, SharedBytes: 2 << 20,
		MaxConcurrentRuns: 2, MaxEntries: 100, MaxListingBytes: 1 << 20,
	}
	want := resourcebudget.Policy{
		MaxRunBytes: 1 << 20, SharedBytes: 2 << 20, MaxConcurrentRuns: 2, MaxEntries: 100, MaxListingBytes: 1 << 20,
	}
	policy, budget, err := resourceBudgetFor(custom)
	if err != nil {
		t.Fatalf("resourceBudgetFor(Custom): %v", err)
	}
	if policy != want || budget == nil || budget.Policy() != want {
		t.Fatalf("Custom budget = %+v / %+v, want %+v", policy, budget, want)
	}

	// The startup source is the private settings store: a missing file resolves
	// Auto, and a saved Custom document resolves the same policy after reopening.
	root := t.TempDir()
	path := filepath.Join(root, "settings.json")
	store, err := settings.Open(path)
	if err != nil {
		t.Fatalf("settings.Open(missing): %v", err)
	}
	if policy, budget, err := resourceBudgetFor(store.Get().Resources); err != nil || policy != resourcebudget.DefaultPolicy() || budget.Policy() != policy {
		t.Fatalf("resourceBudgetFor(store default) = %+v / %+v, %v; want Auto", policy, budget, err)
	}
	next := store.Get()
	next.Resources = custom
	if err := store.Set(next); err != nil {
		t.Fatalf("store.Set(Custom): %v", err)
	}
	reopened, err := settings.Open(path)
	if err != nil {
		t.Fatalf("settings.Open(reopened): %v", err)
	}
	if policy, budget, err := resourceBudgetFor(reopened.Get().Resources); err != nil || policy != want || budget.Policy() != want {
		t.Fatalf("resourceBudgetFor(reopened Custom) = %+v / %+v, %v; want %+v", policy, budget, err, want)
	}

	for _, invalid := range []settings.Resources{
		{},
		{Mode: settings.ResourceModeAuto, MaxRunBytes: 1},
		{Mode: settings.ResourceModeCustom},
		{Mode: settings.ResourceModeCustom, MaxRunBytes: 1 << 20, SharedBytes: 1 << 20, MaxConcurrentRuns: 1, MaxEntries: 0, MaxListingBytes: 1 << 20},
	} {
		if _, budget, err := resourceBudgetFor(invalid); err == nil || budget != nil {
			t.Fatalf("resourceBudgetFor(%+v) = %v, %v; want error and nil budget", invalid, budget, err)
		}
	}
}

type fakeHost struct {
	env              map[string]string
	paths            map[mygo.PathName]string
	setenvCalls      []string
	pathCalls        []pathCall
	lock             bool
	lockCalled       bool
	runCalled        bool
	runHook          func()
	onSecondInstance func([]string, string)
	onOpenURL        func(string)
	onOpenFiles      func([]string)
	whenReady        func()
	order            []string
	runErr           error
}

func (h *fakeHost) LookupEnv(key string) (string, bool) {
	v, ok := h.env[key]
	return v, ok
}

func (h *fakeHost) Setenv(key, value string) error {
	if h.env == nil {
		h.env = make(map[string]string)
	}
	h.env[key] = value
	h.setenvCalls = append(h.setenvCalls, key+"="+value)
	return nil
}

func (h *fakeHost) SetPath(name mygo.PathName, path string) {
	if h.paths == nil {
		h.paths = make(map[mygo.PathName]string)
	}
	h.paths[name] = path
	h.pathCalls = append(h.pathCalls, pathCall{name: string(name), path: path})
}

func (h *fakeHost) Path(name mygo.PathName) (string, error) {
	return h.paths[name], nil
}

func (h *fakeHost) RequestSingleInstanceLock() bool {
	h.lockCalled = true
	return h.lock
}

func (h *fakeHost) OnSecondInstance(fn func([]string, string)) {
	h.onSecondInstance = fn
	h.order = append(h.order, "OnSecondInstance")
}

func (h *fakeHost) OnOpenURL(fn func(string)) {
	h.onOpenURL = fn
	h.order = append(h.order, "OnOpenURL")
}

func (h *fakeHost) OnOpenFiles(fn func([]string)) {
	h.onOpenFiles = fn
	h.order = append(h.order, "OnOpenFiles")
}

func (h *fakeHost) WhenReady(fn func()) {
	h.whenReady = fn
	h.order = append(h.order, "WhenReady")
}

func (h *fakeHost) Run() error {
	h.runCalled = true
	h.order = append(h.order, "Run")
	if h.whenReady != nil {
		h.whenReady()
	}
	if h.runHook != nil {
		h.runHook()
	}
	return h.runErr
}

type fakeStartRecord struct {
	called        bool
	start         appStart
	sink          *fakeSink
	cleanupCalled bool
	err           error
}

func (f *fakeStartRecord) run(start appStart) (func(), error) {
	f.called = true
	f.start = start
	if f.err != nil {
		return nil, f.err
	}
	if start.events != nil {
		start.events.attach(f.sink)
	}
	return func() {
		f.cleanupCalled = true
		if start.events != nil {
			start.events.close()
		}
	}, nil
}

func newTestRuntime(t *testing.T, host *fakeHost, platform string, start *fakeStartRecord, uninstall func(uninstallInput) int, showError func(error)) (mainRuntime, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	var out, errOut bytes.Buffer
	if uninstall == nil {
		uninstall = func(uninstallInput) int {
			t.Errorf("unexpected uninstall CLI call")
			return 99
		}
	}
	if showError == nil {
		showError = func(error) {}
	}
	rt := mainRuntime{
		host:      host,
		platform:  platform,
		stdout:    &out,
		stderr:    &errOut,
		start:     start.run,
		uninstall: uninstall,
		showError: showError,
	}
	return rt, &out, &errOut
}

func TestRunMainRejectsInvalidInitialArgvWithoutUI(t *testing.T) {
	winToken := testWinToken(t, shellbridge.SurfaceWin10Legacy, `C:\work\a.zip`)
	macToken := testMacToken(t, "/tmp/a.zip")
	cases := []struct {
		name     string
		platform string
		args     []string
		want     error
	}{
		{"windows invalid token", "windows", []string{shellTokenArgPrefix + "bad"}, errInvalidShellToken},
		{"windows token plus file", "windows", []string{shellTokenArgPrefix + winToken, `C:\work\a.zip`}, errInvalidShellCombination},
		{"macOS shell token", "darwin", []string{shellTokenArgPrefix + macToken}, errUnsupportedShellToken},
		{"macOS invalid URL", "darwin", []string{testMacURL("bad")}, errInvalidShellURL},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := &fakeHost{lock: true}
			start := &fakeStartRecord{sink: &fakeSink{}}
			rt, _, errOut := newTestRuntime(t, host, tc.platform, start, nil, nil)
			code := runMain(tc.args, rt)
			if code != 2 {
				t.Fatalf("code = %d; want 2", code)
			}
			if errOut.String() != tc.want.Error()+"\n" {
				t.Fatalf("stderr = %q; want fixed %q", errOut.String(), tc.want.Error())
			}
			for _, secret := range []string{winToken, macToken, "/tmp/a.zip", `C:\work\a.zip`, "mygozip://"} {
				if strings.Contains(errOut.String(), secret) {
					t.Fatalf("stderr leaked %q: %q", secret, errOut.String())
				}
			}
			if !host.lockCalled || host.runCalled || start.called || len(host.order) != 0 {
				t.Fatalf("lockCalled=%v runCalled=%v startCalled=%v order=%v; want only the lock", host.lockCalled, host.runCalled, start.called, host.order)
			}
			if len(host.setenvCalls) != 0 || len(host.pathCalls) != 0 {
				t.Fatalf("invalid argv configured user data: env=%v paths=%v", host.setenvCalls, host.pathCalls)
			}
		})
	}
}

func TestRunMainRejectsMixedUninstallFlag(t *testing.T) {
	for _, args := range [][]string{{uninstallIntegrationFlag, "x"}, {uninstallIntegrationFlag, uninstallIntegrationFlag}} {
		host := &fakeHost{lock: true}
		start := &fakeStartRecord{sink: &fakeSink{}}
		uninstallCalled := false
		rt, _, errOut := newTestRuntime(t, host, "darwin", start, func(uninstallInput) int {
			uninstallCalled = true
			return 0
		}, nil)
		code := runMain(args, rt)
		if code != 2 || errOut.String() != errInvalidCommandLine.Error()+"\n" {
			t.Fatalf("args=%v code=%d stderr=%q; want fixed invalid command line", args, code, errOut.String())
		}
		if uninstallCalled || host.lockCalled || host.runCalled || start.called {
			t.Fatalf("args=%v: uninstall=%v lock=%v run=%v start=%v; mixed flag must do nothing", args, uninstallCalled, host.lockCalled, host.runCalled, start.called)
		}
	}
}

func TestRunMainUninstallModeConfiguresStateBeforeCleanup(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	host := &fakeHost{env: map[string]string{appconfig.EnvUserDataDir: root}, lock: true}
	start := &fakeStartRecord{sink: &fakeSink{}}
	var got uninstallInput
	uninstall := func(in uninstallInput) int {
		got = in
		return 7
	}
	rt, _, _ := newTestRuntime(t, host, "darwin", start, uninstall, nil)
	code := runMain([]string{uninstallIntegrationFlag}, rt)
	if code != 7 {
		t.Fatalf("code = %d; want the uninstall exit code", code)
	}
	if got.platform != "darwin" || got.stateDir != root {
		t.Fatalf("uninstall input = %+v; want platform darwin and private user data %q", got, root)
	}
	if host.lockCalled || host.runCalled || start.called {
		t.Fatalf("lockCalled=%v runCalled=%v startCalled=%v; uninstall CLI must not use single instance or UI", host.lockCalled, host.runCalled, start.called)
	}
	if len(host.pathCalls) == 0 || host.pathCalls[0].name != string(mygo.PathUserData) || host.pathCalls[0].path != root {
		t.Fatalf("path calls = %+v; want configureUserData first", host.pathCalls)
	}
	if host.env[appconfig.EnvAutomation] == "" {
		t.Fatalf("configureUserData did not set the private automation socket")
	}
}

func TestRunMainUninstallConfigureFailureIsFixedAndNonZero(t *testing.T) {
	host := &fakeHost{env: map[string]string{appconfig.EnvUserDataDir: "relative"}, lock: true}
	start := &fakeStartRecord{sink: &fakeSink{}}
	uninstallCalled := false
	rt, _, errOut := newTestRuntime(t, host, "darwin", start, func(uninstallInput) int {
		uninstallCalled = true
		return 0
	}, nil)
	code := runMain([]string{uninstallIntegrationFlag}, rt)
	if code != 1 || errOut.String() != uninstallStateUnavailable+"\n" {
		t.Fatalf("code=%d stderr=%q; want fixed state diagnostic", code, errOut.String())
	}
	if strings.Contains(errOut.String(), "relative") {
		t.Fatalf("diagnostic leaked the configured path: %q", errOut.String())
	}
	if uninstallCalled || host.lockCalled || host.runCalled || start.called {
		t.Fatalf("uninstall=%v lock=%v run=%v start=%v; configure failure must not continue", uninstallCalled, host.lockCalled, host.runCalled, start.called)
	}
}

func TestRunMainSecondInstanceExitsWithoutStartingUI(t *testing.T) {
	host := &fakeHost{lock: false}
	start := &fakeStartRecord{sink: &fakeSink{}}
	rt, _, errOut := newTestRuntime(t, host, "darwin", start, nil, nil)
	code := runMain([]string{testMacURL("bad")}, rt)
	if code != 0 {
		t.Fatalf("code = %d; want 0 for the second instance", code)
	}
	if errOut.Len() != 0 {
		t.Fatalf("second instance wrote stderr: %q", errOut.String())
	}
	if !host.lockCalled || host.runCalled || start.called || len(host.order) != 0 {
		t.Fatalf("lockCalled=%v runCalled=%v startCalled=%v order=%v; second instance must only lock/forward", host.lockCalled, host.runCalled, start.called, host.order)
	}
	if len(host.setenvCalls) != 0 || len(host.pathCalls) != 0 {
		t.Fatalf("second instance configured user data: env=%v paths=%v", host.setenvCalls, host.pathCalls)
	}
}

func TestRunMainWindowsTokenQueuesInitialEventAndSecondInstanceFile(t *testing.T) {
	token := testWinToken(t, shellbridge.SurfaceWin10Legacy, `C:\work\a.zip`)
	host := &fakeHost{lock: true}
	start := &fakeStartRecord{sink: &fakeSink{}}
	late := filepath.Join("/tmp/work", "sub/file.zip")
	host.runHook = func() {
		host.onSecondInstance([]string{"sub/file.zip"}, "/tmp/work")
	}
	rt, _, errOut := newTestRuntime(t, host, "windows", start, nil, nil)
	code := runMain([]string{"--unknown", shellTokenArgPrefix + token}, rt)
	if code != 0 || errOut.Len() != 0 {
		t.Fatalf("code=%d stderr=%q; want clean startup", code, errOut.String())
	}
	wantOrder := []string{"OnSecondInstance", "OnOpenURL", "OnOpenFiles", "WhenReady", "Run"}
	if !reflect.DeepEqual(host.order, wantOrder) {
		t.Fatalf("host order = %v; want handlers registered before Run: %v", host.order, wantOrder)
	}
	if !start.called || !start.cleanupCalled || start.start.platform != "windows" || len(start.start.initialPaths) != 0 {
		t.Fatalf("start = %+v; want called once with windows and no initial paths", start)
	}
	got := start.sink.snapshot()
	if len(got) != 2 || got[0].kind != "token" || got[0].surface != shellbridge.SurfaceWin10Legacy || got[0].token != token || got[1].kind != "files" || !reflect.DeepEqual(got[1].paths, []string{late}) {
		t.Fatalf("deliveries = %+v; want initial token then resolved second-instance file", got)
	}
	// The queue is closed with the window: a late event must not reach the sink.
	host.onOpenFiles([]string{"/tmp/late"})
	if len(start.sink.snapshot()) != 2 {
		t.Fatalf("closed queue delivered a late event: %+v", start.sink.snapshot())
	}
}

func TestRunMainMacOSInitialFileAndURLOrder(t *testing.T) {
	token1 := testMacToken(t, "/tmp/a.zip")
	token2 := testMacToken(t, "/tmp/b.zip")
	token3 := testMacToken(t, "/tmp/c.zip")
	url1, url2, url3 := testMacURL(token1), testMacURL(token2), testMacURL(token3)
	host := &fakeHost{lock: true}
	start := &fakeStartRecord{sink: &fakeSink{}}
	relative := filepath.Join("/tmp/work", "sub/rel.zip")
	host.runHook = func() {
		host.onOpenURL(url2)
		host.onSecondInstance([]string{"sub/rel.zip", url3}, "/tmp/work")
		host.onOpenFiles([]string{"/tmp/opened.zip"})
	}
	rt, _, errOut := newTestRuntime(t, host, "darwin", start, nil, nil)
	code := runMain([]string{"/tmp/initial.zip", url1}, rt)
	if code != 0 || errOut.Len() != 0 {
		t.Fatalf("code=%d stderr=%q; want clean startup", code, errOut.String())
	}
	if !reflect.DeepEqual(start.start.initialPaths, []string{"/tmp/initial.zip"}) {
		t.Fatalf("initialPaths = %v; want the ordinary file only", start.start.initialPaths)
	}
	got := start.sink.snapshot()
	if len(got) != 4 {
		t.Fatalf("deliveries = %+v; want initial URL, OnOpenURL, second-instance file, OnOpenFiles", got)
	}
	if got[0].kind != "token" || got[0].token != token1 || got[1].kind != "token" || got[1].token != token2 {
		t.Fatalf("first deliveries = %+v; want initial and OnOpenURL tokens in order", got[:2])
	}
	if got[2].kind != "files" || !reflect.DeepEqual(got[2].paths, []string{relative}) {
		t.Fatalf("third delivery = %+v; want the second-instance relative file resolved by workingDir", got[2])
	}
	if got[3].kind != "files" || !reflect.DeepEqual(got[3].paths, []string{"/tmp/opened.zip"}) {
		t.Fatalf("fourth delivery = %+v; want the OnOpenFiles event", got[3])
	}
	for _, delivery := range got {
		if delivery.token == token3 {
			t.Fatalf("OnSecondInstance delivered mygozip:// twice: %+v", got)
		}
	}
}

func TestRunMainSecondInstanceInvalidEventsAreDropped(t *testing.T) {
	t.Run("windows invalid token", func(t *testing.T) {
		host := &fakeHost{lock: true}
		start := &fakeStartRecord{sink: &fakeSink{}}
		host.runHook = func() {
			host.onSecondInstance([]string{shellTokenArgPrefix + "bad"}, "/tmp/work")
		}
		rt, _, errOut := newTestRuntime(t, host, "windows", start, nil, nil)
		code := runMain(nil, rt)
		if code != 0 || errOut.String() != errInvalidShellToken.Error()+"\n" {
			t.Fatalf("code=%d stderr=%q; want fixed invalid token diagnostic", code, errOut.String())
		}
		if len(start.sink.snapshot()) != 0 {
			t.Fatalf("invalid token was delivered: %+v", start.sink.snapshot())
		}
	})
	t.Run("macOS invalid URL on OnOpenURL", func(t *testing.T) {
		host := &fakeHost{lock: true}
		start := &fakeStartRecord{sink: &fakeSink{}}
		host.runHook = func() {
			host.onOpenURL(testMacURL("bad"))
		}
		rt, _, errOut := newTestRuntime(t, host, "darwin", start, nil, nil)
		code := runMain(nil, rt)
		if code != 0 || errOut.String() != errInvalidShellURL.Error()+"\n" {
			t.Fatalf("code=%d stderr=%q; want fixed invalid URL diagnostic", code, errOut.String())
		}
		if len(start.sink.snapshot()) != 0 {
			t.Fatalf("invalid URL was delivered: %+v", start.sink.snapshot())
		}
	})
	t.Run("macOS invalid URL in second instance", func(t *testing.T) {
		host := &fakeHost{lock: true}
		start := &fakeStartRecord{sink: &fakeSink{}}
		host.runHook = func() {
			host.onSecondInstance([]string{testMacURL("bad")}, "")
		}
		rt, _, errOut := newTestRuntime(t, host, "darwin", start, nil, nil)
		code := runMain(nil, rt)
		if code != 0 || errOut.String() != errInvalidShellURL.Error()+"\n" {
			t.Fatalf("code=%d stderr=%q; want fixed invalid URL diagnostic", code, errOut.String())
		}
		if len(start.sink.snapshot()) != 0 {
			t.Fatalf("invalid second-instance URL was delivered: %+v", start.sink.snapshot())
		}
	})
	t.Run("windows OnOpenURL is unsupported", func(t *testing.T) {
		host := &fakeHost{lock: true}
		start := &fakeStartRecord{sink: &fakeSink{}}
		host.runHook = func() {
			host.onOpenURL(testMacURL(testMacToken(t, "/tmp/a.zip")))
		}
		rt, _, errOut := newTestRuntime(t, host, "windows", start, nil, nil)
		code := runMain(nil, rt)
		if code != 0 || errOut.String() != errUnsupportedShellURL.Error()+"\n" {
			t.Fatalf("code=%d stderr=%q; want fixed unsupported URL diagnostic", code, errOut.String())
		}
		if len(start.sink.snapshot()) != 0 {
			t.Fatalf("Windows OnOpenURL delivered an event: %+v", start.sink.snapshot())
		}
	})
}

func TestRunMainStartErrorReportsWithoutWindowAndClosesQueue(t *testing.T) {
	host := &fakeHost{lock: true}
	start := &fakeStartRecord{sink: &fakeSink{}, err: errors.New("start failed")}
	var shown error
	rt, _, errOut := newTestRuntime(t, host, "darwin", start, nil, func(err error) { shown = err })
	code := runMain(nil, rt)
	if code != 0 || errOut.Len() != 0 {
		t.Fatalf("code=%d stderr=%q; want clean exit after reporting startup error", code, errOut.String())
	}
	if shown == nil || shown.Error() != "start failed" {
		t.Fatalf("shown error = %v; want the startup error", shown)
	}
	if !start.called || start.cleanupCalled {
		t.Fatalf("start called=%v cleanupCalled=%v; failed start has no cleanup", start.called, start.cleanupCalled)
	}
	host.onOpenURL(testMacURL(testMacToken(t, "/tmp/a.zip")))
	if len(start.sink.snapshot()) != 0 {
		t.Fatalf("failed start still delivered an event: %+v", start.sink.snapshot())
	}
}

func TestWorkerExecutableRequiresExecutableBitOnNonWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows regular files have no execute bits; covered by main_windows_test.go")
	}
	path := filepath.Join(t.TempDir(), "engine-worker")
	if err := os.WriteFile(path, []byte("worker"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := workerExecutable(path); err == nil {
		t.Fatalf("workerExecutable(non-executable) = nil; want error on %s", runtime.GOOS)
	}
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := workerExecutable(path); err != nil {
		t.Fatalf("workerExecutable(executable) = %v; want nil", err)
	}
}
