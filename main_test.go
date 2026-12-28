package main

import (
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
