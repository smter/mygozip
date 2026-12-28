package appui

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/archive"
	"mygozip/internal/resourcebudget"
	"mygozip/internal/settings"
)

func controlsCaps(t *testing.T) archive.Capabilities {
	t.Helper()
	caps := archive.Capabilities{
		SnapshotID: "snap-ui-controls",
		Build:      archive.BuildInfo{UpstreamTag: "7.0.1935.0", UpstreamCommit: "test", Protocol: 1},
		Formats:    []archive.FormatCapability{{Format: archive.FormatZip, Read: true}},
	}
	if err := caps.Validate(); err != nil {
		t.Fatalf("caps.Validate: %v", err)
	}
	return caps
}

func controlsService(t *testing.T, effective resourcebudget.Policy, configured settings.Resources, mutate func(*settings.Settings)) (*app.Service, string) {
	t.Helper()
	storePath := filepath.Join(t.TempDir(), "settings.json")
	store, err := settings.Open(storePath)
	if err != nil {
		t.Fatalf("settings.Open: %v", err)
	}
	initial := settings.Default()
	initial.Resources = configured
	if mutate != nil {
		mutate(&initial)
	}
	if err := store.Set(initial); err != nil {
		t.Fatalf("store.Set(initial): %v", err)
	}
	budget, err := resourcebudget.NewBudget(effective)
	if err != nil {
		t.Fatalf("NewBudget: %v", err)
	}
	svc, err := app.New(context.Background(), app.Options{
		Engine:       &uiResourceEngine{caps: controlsCaps(t), policy: effective},
		Platform:     uiResourcePlatform{},
		Settings:     store,
		Budget:       budget,
		PlatformName: archive.PlatformMacOS,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc, storePath
}

func controlsController(t *testing.T, svc *app.Service, lang string) *Controller {
	t.Helper()
	ctrl := &Controller{
		svc:          svc,
		opts:         Options{Version: "test", BuildType: "development", Platform: "macOS", OS: runtime.GOOS, Arch: runtime.GOARCH},
		lang:         ui.NewSignal(lang),
		settingsRev:  ui.NewSignal(0),
		settingsOpen: ui.NewSignal(false),
		alert:        ui.NewSignal(alertState{}),
	}
	ctrl.openSettings()
	if ctrl.settings == nil || ctrl.settings.ResourcesEditor == nil {
		t.Fatalf("openSettings did not create the resource editor")
	}
	return ctrl
}

func controlsEditorView(ctrl *Controller) func() {
	return func() {
		ui.Current().SetThemes(appLightTheme, appDarkTheme)
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(16)).Children(func() {
			if ctrl.settings != nil {
				ctrl.settingsGeneral(ctrl.settings)
			}
			ui.Row().Style(s.Gap(8)).Children(func() {
				ui.PrimaryButton("Apply").OnClick(ctrl.applySettings)
			})
		})
	}
}

func controlsDialogView(ctrl *Controller) func() {
	return func() {
		ui.Current().SetThemes(appLightTheme, appDarkTheme)
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ctrl.settingsDialog()
		})
	}
}

func controlsClick(t *testing.T, tester *ui.Tester, role ui.AccessRole, name string) {
	t.Helper()
	info, ok := tester.AccessByRole(role, name)
	if !ok {
		t.Fatalf("no %v named %q; texts=%q", role, name, tester.Texts())
	}
	tester.ClickAt(ui.Point{X: info.Bounds.X + info.Bounds.W/2, Y: info.Bounds.Y + info.Bounds.H/2})
	tester.Frame()
}

func controlsField(t *testing.T, tester *ui.Tester, label string) ui.AccessInfo {
	t.Helper()
	info, ok := tester.AccessByRole(ui.RoleTextField, label)
	if !ok {
		t.Fatalf("no resource text field named %q; texts=%q", label, tester.Texts())
	}
	return info
}

func controlsFillField(t *testing.T, tester *ui.Tester, label, text string) {
	t.Helper()
	info := controlsField(t, tester, label)
	tester.ClickAt(ui.Point{X: info.Bounds.X + info.Bounds.W/2, Y: info.Bounds.Y + info.Bounds.H/2})
	tester.Key(ui.Cmd, ui.KeyA)
	tester.Type(text)
	tester.Frame()
}

func controlsResource(value string, unit string) *resourceByteInput {
	return &resourceByteInput{value: ui.NewSignal(value), unit: ui.NewSignal(unit)}
}

func controlsPolicy(t *testing.T, run, shared int64, slots, entries int, listing int64, perFile int64) resourcebudget.Policy {
	t.Helper()
	p := resourcebudget.Policy{
		MaxRunBytes: run, SharedBytes: shared, MaxConcurrentRuns: slots,
		MaxEntries: entries, MaxListingBytes: listing, PerFileBytes: perFile,
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("bad resource policy: %v", err)
	}
	return p
}

func controlsResources(p resourcebudget.Policy) settings.Resources {
	return settings.Resources{
		Mode: settings.ResourceModeCustom, MaxRunBytes: p.MaxRunBytes, SharedBytes: p.SharedBytes,
		MaxConcurrentRuns: p.MaxConcurrentRuns, MaxEntries: p.MaxEntries,
		MaxListingBytes: p.MaxListingBytes, PerFileBytes: p.PerFileBytes,
	}
}

func TestResourceEditorByteDisplayExactAndRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		bytes int64
		value string
		unit  string
	}{
		{0, "0", "B"},
		{1, "1", "B"},
		{1024, "1024", "B"},
		{1 << 20, "1", "MiB"},
		{3 << 30, "3", "GiB"},
		{(1 << 30) + (5 << 20) + 7, "1078984711", "B"},
		{6 << 20, "6", "MiB"},
	} {
		value, unit := resourceByteDisplay(tc.bytes)
		if value != tc.value || unit != tc.unit {
			t.Fatalf("resourceByteDisplay(%d) = %q/%q, want %q/%q", tc.bytes, value, unit, tc.value, tc.unit)
		}
	}
	res := settings.Resources{
		Mode:              settings.ResourceModeCustom,
		MaxRunBytes:       (3 << 30) + (5 << 20) + 7,
		SharedBytes:       4 << 30,
		MaxConcurrentRuns: 2,
		MaxEntries:        1000,
		MaxListingBytes:   (5 << 20) + 3,
		PerFileBytes:      (1 << 20) + 1,
	}
	if err := res.Validate(); err != nil {
		t.Fatalf("test resources invalid: %v", err)
	}
	ed := newResourceEditor(res)
	if ed.mode.Peek() != string(settings.ResourceModeCustom) {
		t.Fatalf("mode = %q, want custom", ed.mode.Peek())
	}
	for _, tc := range []struct {
		name      string
		field     *resourceByteInput
		wantValue string
		wantUnit  string
	}{
		{"maxRunBytes", ed.maxRunBytes, "3226468359", "B"},
		{"sharedBytes", ed.sharedBytes, "4", "GiB"},
		{"maxListingBytes", ed.maxListingBytes, "5242883", "B"},
		{"perFileBytes", ed.perFileBytes, "1048577", "B"},
	} {
		if tc.field.value.Peek() != tc.wantValue || tc.field.unit.Peek() != tc.wantUnit {
			t.Fatalf("%s displayed %q/%q, want exact %q/%q", tc.name, tc.field.value.Peek(), tc.field.unit.Peek(), tc.wantValue, tc.wantUnit)
		}
	}
	built, code := ed.build()
	if code != "" || built != res {
		t.Fatalf("build of unedited exact editor = %+v code=%q, want %+v with no rounding", built, code, res)
	}
	// A MiB-aligned value that is not GiB-aligned stays exact.
	miBOnly := res
	miBOnly.MaxRunBytes = 1536 << 20
	miBOnly.SharedBytes = 2048 << 20
	miBOnly.MaxListingBytes = 2 << 20
	miBOnly.PerFileBytes = 0
	ed = newResourceEditor(miBOnly)
	if ed.maxRunBytes.value.Peek() != "1536" || ed.maxRunBytes.unit.Peek() != "MiB" {
		t.Fatalf("MiB-aligned maxRun = %q/%q, want 1536/MiB", ed.maxRunBytes.value.Peek(), ed.maxRunBytes.unit.Peek())
	}
	if ed.perFileBytes.value.Peek() != "0" || ed.perFileBytes.unit.Peek() != "B" {
		t.Fatalf("zero per-file = %q/%q, want 0/B", ed.perFileBytes.value.Peek(), ed.perFileBytes.unit.Peek())
	}
	if built, code := ed.build(); code != "" || built != miBOnly {
		t.Fatalf("MiB-only round trip = %+v code=%q, want %+v", built, code, miBOnly)
	}
}

func TestResourceEditorInitializesFromConfiguredAndLegacySettings(t *testing.T) {
	t.Run("custom configured exact", func(t *testing.T) {
		effective := controlsPolicy(t, 1<<30, 4<<30, 1, 1000, 8<<20, 0)
		configured := settings.Resources{
			Mode: settings.ResourceModeCustom, MaxRunBytes: 3226468359, SharedBytes: 5 << 30,
			MaxConcurrentRuns: 2, MaxEntries: 4321, MaxListingBytes: (2 << 20) + 1, PerFileBytes: 1024,
		}
		if err := configured.Validate(); err != nil {
			t.Fatalf("configured invalid: %v", err)
		}
		svc, _ := controlsService(t, effective, configured, nil)
		ctrl := controlsController(t, svc, langEn)
		ed := ctrl.settings.ResourcesEditor
		if ed.mode.Peek() != "custom" {
			t.Fatalf("editor mode = %q, want custom", ed.mode.Peek())
		}
		if ed.maxRunBytes.value.Peek() != "3226468359" || ed.maxRunBytes.unit.Peek() != "B" {
			t.Fatalf("editor maxRun = %q/%q, want exact bytes 3226468359/B", ed.maxRunBytes.value.Peek(), ed.maxRunBytes.unit.Peek())
		}
		if ed.sharedBytes.value.Peek() != "5" || ed.sharedBytes.unit.Peek() != "GiB" {
			t.Fatalf("editor shared = %q/%q, want 5/GiB", ed.sharedBytes.value.Peek(), ed.sharedBytes.unit.Peek())
		}
		if ed.maxConcurrentRuns.Peek() != "2" || ed.maxEntries.Peek() != "4321" {
			t.Fatalf("editor ints = %q/%q, want 2/4321", ed.maxConcurrentRuns.Peek(), ed.maxEntries.Peek())
		}
		if ed.maxListingBytes.value.Peek() != "2097153" || ed.maxListingBytes.unit.Peek() != "B" {
			t.Fatalf("editor listing = %q/%q, want exact 2097153/B", ed.maxListingBytes.value.Peek(), ed.maxListingBytes.unit.Peek())
		}
		if ed.perFileBytes.value.Peek() != "1024" || ed.perFileBytes.unit.Peek() != "B" {
			t.Fatalf("editor perFile = %q/%q, want 1024/B", ed.perFileBytes.value.Peek(), ed.perFileBytes.unit.Peek())
		}
		if built, code := ed.build(); code != "" || built != configured {
			t.Fatalf("unedited build = %+v code=%q, want %+v", built, code, configured)
		}
	})
	t.Run("legacy document missing resources is auto defaults", func(t *testing.T) {
		storePath := filepath.Join(t.TempDir(), "settings.json")
		if err := os.WriteFile(storePath, []byte(`{"language":"en"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		store, err := settings.Open(storePath)
		if err != nil {
			t.Fatalf("settings.Open(legacy): %v", err)
		}
		if store.Get().Resources != settings.DefaultResources() {
			t.Fatalf("legacy resources = %+v, want Auto", store.Get().Resources)
		}
		effective := resourcebudget.DefaultPolicy()
		budget, err := resourcebudget.NewBudget(effective)
		if err != nil {
			t.Fatal(err)
		}
		svc, err := app.New(context.Background(), app.Options{
			Engine: &uiResourceEngine{caps: controlsCaps(t), policy: effective}, Platform: uiResourcePlatform{},
			Settings: store, Budget: budget, PlatformName: archive.PlatformMacOS,
		})
		if err != nil {
			t.Fatalf("app.New: %v", err)
		}
		t.Cleanup(func() { _ = svc.Close() })
		ctrl := controlsController(t, svc, langEn)
		ed := ctrl.settings.ResourcesEditor
		if ed.mode.Peek() != "auto" {
			t.Fatalf("legacy editor mode = %q, want auto", ed.mode.Peek())
		}
		for _, want := range []struct {
			name, value, unit string
			field             *resourceByteInput
		}{
			{"maxRunBytes", "64", "GiB", ed.maxRunBytes},
			{"sharedBytes", "128", "GiB", ed.sharedBytes},
			{"maxListingBytes", "256", "MiB", ed.maxListingBytes},
			{"perFileBytes", "0", "B", ed.perFileBytes},
		} {
			if want.field.value.Peek() != want.value || want.field.unit.Peek() != want.unit {
				t.Fatalf("%s = %q/%q, want %q/%q", want.name, want.field.value.Peek(), want.field.unit.Peek(), want.value, want.unit)
			}
		}
		if ed.maxConcurrentRuns.Peek() != "2" || ed.maxEntries.Peek() != "500000" {
			t.Fatalf("legacy editor ints = %q/%q, want 2/500000", ed.maxConcurrentRuns.Peek(), ed.maxEntries.Peek())
		}
		if built, code := ed.build(); code != "" || built.Mode != settings.ResourceModeAuto ||
			built.MaxRunBytes != 0 || built.SharedBytes != 0 || built.MaxConcurrentRuns != 0 ||
			built.MaxEntries != 0 || built.MaxListingBytes != 0 || built.PerFileBytes != 0 {
			t.Fatalf("legacy editor build = %+v code=%q, want zeroed Auto", built, code)
		}
		if got := ctrl.settings.language.Peek(); got != langEn {
			t.Fatalf("legacy settings language form = %q, want en", got)
		}
	})
}

func TestResourceEditorRendersStructuredControlsAndAutoDefaults(t *testing.T) {
	effective := resourcebudget.DefaultPolicy()
	svc, _ := controlsService(t, effective, settings.DefaultResources(), nil)
	ctrl := controlsController(t, svc, langEn)
	tester := ui.NewTester(controlsEditorView(ctrl), 1150, 2300)
	defer tester.Close()
	tester.Frame()
	for _, want := range []string{
		"Resource budget", "Effective for this session (fixed at startup)",
		"Resource limits (apply after restart)", "Mode", "Auto (built-in defaults)", "Custom",
		"Concurrent staging runs", "Per-run ceiling", "Shared ceiling", "Listing entries", "Listing estimate", "Per-file ceiling",
		"Bytes", "MiB", "GiB",
		"Auto uses the built-in defaults: 64 GiB per run, 128 GiB shared, 2 concurrent staging runs, 500000 listing entries, 256 MiB listing estimate and no extra per-file cap.",
		"not OS memory, RSS or disk quotas",
		"Byte fields take whole numbers in Bytes, MiB (1024² bytes) or GiB (1024³ bytes) and are stored as exact bytes; nothing is rounded.",
		"Leave the per-file ceiling empty or 0 for no extra per-file cap.",
		"Saving only updates the configuration; it does not change the effective values or running tasks. Restart MyGoZip to apply it.",
	} {
		if !tester.HasText(want) {
			t.Errorf("resource editor lacks %q; texts=%q", want, tester.Texts())
		}
	}
	for _, field := range []struct{ label, value string }{
		{"Concurrent staging runs", "2"}, {"Per-run ceiling", "64"}, {"Shared ceiling", "128"},
		{"Listing entries", "500000"}, {"Listing estimate", "256"}, {"Per-file ceiling", "0"},
	} {
		info := controlsField(t, tester, field.label)
		if info.Value != field.value {
			t.Errorf("Auto field %q = %q, want %q", field.label, info.Value, field.value)
		}
		if !info.Disabled {
			t.Errorf("Auto field %q is editable, want disabled while Auto forbids numbers", field.label)
		}
	}
	autoRadio, ok := tester.AccessByRole(ui.RoleRadio, "Auto (built-in defaults)")
	if !ok || !autoRadio.Checked || autoRadio.Disabled {
		t.Fatalf("Auto mode radio = %+v ok=%v, want checked and enabled", autoRadio, ok)
	}
	for _, tc := range []struct {
		label  string
		unit   string
		value  string
		active bool
	}{
		{"Per-run ceiling", "GiB", "64", true},
		{"Shared ceiling", "GiB", "128", true},
		{"Listing estimate", "MiB", "256", true},
		{"Per-file ceiling", "Bytes", "0", true},
	} {
		radio, ok := tester.AccessByRole(ui.RoleRadio, resourceUnitOptionLabel(tc.label, resourceUnitFromLabel(tc.unit), resourceStringsFor(langEn)))
		if !ok || !radio.Checked || !radio.Disabled {
			t.Fatalf("unit radio %s/%s = %+v ok=%v, want checked and disabled in Auto", tc.label, tc.unit, radio, ok)
		}
	}
	// Switching to Custom enables every numeric field and unit choice, with the
	// Auto defaults prefilled as the starting draft.
	controlsClick(t, tester, ui.RoleRadio, "Custom")
	for _, field := range []string{"Concurrent staging runs", "Per-run ceiling", "Shared ceiling", "Listing entries", "Listing estimate", "Per-file ceiling"} {
		if info := controlsField(t, tester, field); info.Disabled {
			t.Errorf("Custom field %q remained disabled", field)
		}
	}
	if tester.HasText("Auto uses the built-in defaults") {
		t.Errorf("Auto defaults note stayed visible in Custom mode; texts=%q", tester.Texts())
	}
	if !tester.HasText("Custom requires all five limits") {
		t.Errorf("Custom note missing after switching mode; texts=%q", tester.Texts())
	}
	radio, ok := tester.AccessByRole(ui.RoleRadio, resourceUnitOptionLabel("Per-file ceiling", "MiB", resourceStringsFor(langEn)))
	if !ok || radio.Checked || radio.Disabled {
		t.Fatalf("per-file MiB radio in Custom = %+v ok=%v, want enabled and not checked", radio, ok)
	}
	// Chinese rendering localizes the editor controls and source note.
	ctrlZh := controlsController(t, svc, langZh)
	testerZh := ui.NewTester(controlsEditorView(ctrlZh), 1150, 2300)
	defer testerZh.Close()
	testerZh.Frame()
	for _, want := range []string{
		"资源配置（保存后需重启生效）", "模式", "自动（内置默认值）", "自定义", "字节", "MiB", "GiB",
		"自动模式使用内置默认值：单任务 64 GiB、共享 128 GiB、并发暂存任务 2、列表条目 500000、列表估算 256 MiB、无额外单文件上限。",
		"不是操作系统内存、RSS 或磁盘配额", "保存只更新配置，不会在运行中改变当前生效值或正在运行的任务；重启 MyGoZip 后生效。",
	} {
		if !testerZh.HasText(want) {
			t.Errorf("Chinese resource editor lacks %q; texts=%q", want, testerZh.Texts())
		}
	}
}

func resourceUnitFromLabel(label string) string {
	switch label {
	case "Bytes", "字节":
		return resourceUnitBytes
	case "MiB":
		return resourceUnitMiB
	case "GiB":
		return resourceUnitGiB
	}
	return label
}

func TestResourceEditorSaveCustomPersistsOnlyConfigAndPreservesPrefs(t *testing.T) {
	effective := controlsPolicy(t, 1<<30, 3<<30, 1, 420000, 8<<20, 0)
	configured := controlsResources(effective)
	bookmarkDir := t.TempDir()
	var bookmarks settings.Bookmarks
	bookmarks[2] = filepath.Join(bookmarkDir, "bookmarked")
	level, err := archive.ExplicitLevel(archive.LevelMaximum)
	if err != nil {
		t.Fatal(err)
	}
	compression := settings.Compression{
		Format: archive.FormatZip, Level: level, Method: archive.CodecDeflate,
		Parameters: []archive.Property{{Key: "pass", Value: "2"}},
	}
	columns := []settings.Column{{ID: "name", Width: 240}, {ID: "size", Width: 96}}
	svc, storePath := controlsService(t, effective, configured, func(st *settings.Settings) {
		st.Language = settings.LanguageEnglish
		st.Bookmarks = bookmarks
		st.Compression = compression
		st.Columns = columns
	})
	statusBefore := svc.ResourceStatus()
	if statusBefore.Effective != effective || statusBefore.Usage.Policy != effective || statusBefore.RestartRequired || statusBefore.Configured != configured {
		t.Fatalf("initial status = %+v", statusBefore)
	}
	ctrl := controlsController(t, svc, langEn)
	tester := ui.NewTester(controlsEditorView(ctrl), 1150, 2300)
	defer tester.Close()
	tester.Frame()
	// Edit through the rendered general tab using the real inputs and unit radio.
	controlsFillField(t, tester, "Per-run ceiling", "2")
	controlsFillField(t, tester, "Shared ceiling", "4")
	controlsFillField(t, tester, "Concurrent staging runs", "2")
	controlsFillField(t, tester, "Listing entries", "600000")
	controlsFillField(t, tester, "Listing estimate", "16")
	controlsFillField(t, tester, "Per-file ceiling", "1")
	controlsClick(t, tester, ui.RoleRadio, resourceUnitOptionLabel("Per-file ceiling", "MiB", resourceStringsFor(langEn)))
	if info, ok := tester.AccessByRole(ui.RoleRadio, resourceUnitOptionLabel("Per-file ceiling", "MiB", resourceStringsFor(langEn))); !ok || !info.Checked {
		t.Fatalf("per-file MiB radio was not selected through UI: %+v ok=%v", info, ok)
	}
	if err := tester.Click("Apply"); err != nil {
		t.Fatalf("click Apply: %v (texts=%q)", err, tester.Texts())
	}
	tester.Frame()
	if ctrl.settingsOpen.Peek() {
		t.Fatalf("Apply did not close the settings dialog")
	}
	want := settings.Resources{
		Mode: settings.ResourceModeCustom, MaxRunBytes: 2 << 30, SharedBytes: 4 << 30,
		MaxConcurrentRuns: 2, MaxEntries: 600000, MaxListingBytes: 16 << 20, PerFileBytes: 1 << 20,
	}
	if err := want.Validate(); err != nil {
		t.Fatalf("test target resources invalid: %v", err)
	}
	got := svc.Settings()
	if got.Resources != want {
		t.Fatalf("saved resources = %+v, want %+v", got.Resources, want)
	}
	if got.Language != settings.LanguageEnglish || !reflect.DeepEqual(got.Bookmarks, bookmarks) ||
		!reflect.DeepEqual(got.Compression, compression) || !reflect.DeepEqual(got.Columns, columns) {
		t.Fatalf("non-resource preferences changed: language=%q bookmarks=%v compression=%+v columns=%+v", got.Language, got.Bookmarks, got.Compression, got.Columns)
	}
	statusAfter := svc.ResourceStatus()
	wantPolicy := resourcebudget.Policy{
		MaxRunBytes: 2 << 30, SharedBytes: 4 << 30, MaxConcurrentRuns: 2,
		MaxEntries: 600000, MaxListingBytes: 16 << 20, PerFileBytes: 1 << 20,
	}
	if statusAfter.Configured != want || statusAfter.ConfiguredPolicy != wantPolicy || statusAfter.ConfiguredInvalid {
		t.Fatalf("status after save configured = %+v, want %+v", statusAfter, want)
	}
	if statusAfter.Effective != effective || statusAfter.Usage.Policy != effective || !statusAfter.RestartRequired {
		t.Fatalf("status after save effective/usage/restart = %+v, want effective %+v and RestartRequired", statusAfter, effective)
	}
	if !reflect.DeepEqual(statusAfter.Usage, statusBefore.Usage) {
		t.Fatalf("SaveSettings changed budget usage: before %+v after %+v", statusBefore.Usage, statusAfter.Usage)
	}
	// The persisted document reopens with resources and all non-password
	// preferences intact and no credential fields.
	reopened, err := settings.Open(storePath)
	if err != nil {
		t.Fatalf("settings.Open(reopen): %v", err)
	}
	if rg := reopened.Get(); rg.Resources != want || rg.Language != settings.LanguageEnglish ||
		!reflect.DeepEqual(rg.Bookmarks, bookmarks) || !reflect.DeepEqual(rg.Compression, compression) || !reflect.DeepEqual(rg.Columns, columns) {
		t.Fatalf("reopened settings = %+v, want resources %+v and preserved preferences", rg, want)
	}
	raw, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"password", "passwd", "secret", "credential", "sfx", "deleteSource", "volumes", "batchReuse"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("saved settings contain forbidden field %q", forbidden)
		}
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	resMap, ok := doc["resources"].(map[string]any)
	if !ok || resMap["mode"] != "custom" || resMap["maxRunBytes"] != float64(2<<30) {
		t.Fatalf("saved resources document = %#v, want custom with exact bytes", doc["resources"])
	}
	// Reopening the dialog shows the saved configuration as the editable draft
	// while the read-only effective section still reports the old session policy.
	ctrl2 := controlsController(t, svc, langEn)
	tester2 := ui.NewTester(controlsEditorView(ctrl2), 1150, 2300)
	defer tester2.Close()
	tester2.Frame()
	for _, wantText := range []string{"Configured mode: Custom", "Restart MyGoZip to apply them", "this session keeps using the effective values above", "3.0 GB", "420000", "8.0 MB"} {
		if !tester2.HasText(wantText) {
			t.Errorf("reopened general tab lacks read-only text %q; texts=%q", wantText, tester2.Texts())
		}
	}
	for _, field := range []struct{ label, value string }{
		{"Per-run ceiling", "2"}, {"Shared ceiling", "4"}, {"Concurrent staging runs", "2"},
		{"Listing entries", "600000"}, {"Listing estimate", "16"}, {"Per-file ceiling", "1"},
	} {
		if info := controlsField(t, tester2, field.label); info.Value != field.value {
			t.Errorf("reopened editor field %q = %q, want saved draft %q", field.label, info.Value, field.value)
		}
	}
	perFileRadio, ok := tester2.AccessByRole(ui.RoleRadio, resourceUnitOptionLabel("Per-file ceiling", "MiB", resourceStringsFor(langEn)))
	if !ok || !perFileRadio.Checked {
		t.Fatalf("reopened per-file MiB radio = %+v ok=%v, want checked", perFileRadio, ok)
	}
}

func TestResourceEditorAutoSaveSerializesNoNumbers(t *testing.T) {
	effective := controlsPolicy(t, 1<<30, 3<<30, 1, 420000, 8<<20, 0)
	svc, storePath := controlsService(t, effective, controlsResources(effective), nil)
	statusBefore := svc.ResourceStatus()
	ctrl := controlsController(t, svc, langEn)
	tester := ui.NewTester(controlsEditorView(ctrl), 1150, 2300)
	defer tester.Close()
	tester.Frame()
	controlsClick(t, tester, ui.RoleRadio, "Auto (built-in defaults)")
	for _, label := range []string{"Concurrent staging runs", "Per-run ceiling", "Shared ceiling", "Listing entries", "Listing estimate", "Per-file ceiling"} {
		if info := controlsField(t, tester, label); !info.Disabled {
			t.Errorf("Auto field %q is editable after switching to Auto", label)
		}
	}
	if err := tester.Click("Apply"); err != nil {
		t.Fatalf("click Apply: %v", err)
	}
	tester.Frame()
	if ctrl.settingsOpen.Peek() {
		t.Fatalf("Auto save did not close the dialog")
	}
	got := svc.Settings()
	want := settings.Resources{Mode: settings.ResourceModeAuto}
	if got.Resources != want {
		t.Fatalf("Auto saved resources = %+v, want zeroed Auto", got.Resources)
	}
	raw, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	resMap, ok := doc["resources"].(map[string]any)
	if !ok || len(resMap) != 1 || resMap["mode"] != "auto" {
		t.Fatalf("Auto resources document = %#v, want only mode auto without numbers", doc["resources"])
	}
	statusAfter := svc.ResourceStatus()
	if statusAfter.Configured != want || statusAfter.ConfiguredPolicy != resourcebudget.DefaultPolicy() || statusAfter.ConfiguredInvalid {
		t.Fatalf("status after Auto save = %+v", statusAfter)
	}
	if statusAfter.Effective != effective || statusAfter.Usage.Policy != effective || !statusAfter.RestartRequired {
		t.Fatalf("Auto save changed effective/usage or restart: %+v (before %+v)", statusAfter, statusBefore)
	}
	if !reflect.DeepEqual(statusAfter.Usage, statusBefore.Usage) {
		t.Fatalf("Auto save changed budget usage: before %+v after %+v", statusBefore.Usage, statusAfter.Usage)
	}
	// Reopening in Auto mode still shows the defaults as disabled fields and
	// saving again without edits writes no numbers.
	ctrl2 := controlsController(t, svc, langEn)
	tester2 := ui.NewTester(controlsEditorView(ctrl2), 1150, 2300)
	defer tester2.Close()
	tester2.Frame()
	if info := controlsField(t, tester2, "Per-run ceiling"); info.Value != "64" || !info.Disabled {
		t.Fatalf("reopened Auto field = %+v, want disabled 64", info)
	}
	if err := tester2.Click("Apply"); err != nil {
		t.Fatalf("click Apply (reopened Auto): %v", err)
	}
	tester2.Frame()
	if got := svc.Settings().Resources; got != want {
		t.Fatalf("unedited Auto save = %+v, want zeroed Auto", got)
	}
}

func TestResourceEditorSaveWithLanguageChangePreservesPrefs(t *testing.T) {
	effective := controlsPolicy(t, 1<<30, 3<<30, 1, 420000, 8<<20, 0)
	configured := controlsResources(effective)
	var bookmarks settings.Bookmarks
	bookmarks[0] = filepath.Join(t.TempDir(), "slot0")
	level, err := archive.ExplicitLevel(archive.LevelMaximum)
	if err != nil {
		t.Fatal(err)
	}
	compression := settings.Compression{
		Format: archive.FormatZip, Level: level, Method: archive.CodecDeflate,
		Parameters: []archive.Property{{Key: "pass", Value: "2"}},
	}
	svc, storePath := controlsService(t, effective, configured, func(st *settings.Settings) {
		st.Language = settings.LanguageEnglish
		st.Bookmarks = bookmarks
		st.Compression = compression
	})
	ctrl := controlsController(t, svc, langEn)
	ed := ctrl.settings.ResourcesEditor
	ctrl.settings.language.Set(langZh)
	ed.maxRunBytes.value.Set("2")
	ed.maxRunBytes.unit.Set("GiB")
	ed.sharedBytes.value.Set("5")
	ed.sharedBytes.unit.Set("GiB")
	ed.maxConcurrentRuns.Set("3")
	ed.maxEntries.Set("700000")
	ed.maxListingBytes.value.Set("12")
	ed.maxListingBytes.unit.Set("MiB")
	ed.perFileBytes.value.Set("0")
	ed.perFileBytes.unit.Set("B")
	tester := ui.NewTester(controlsEditorView(ctrl), 1150, 2300)
	defer tester.Close()
	tester.Frame()
	if err := tester.Click("Apply"); err != nil {
		t.Fatalf("click Apply: %v", err)
	}
	tester.Frame()
	if ctrl.settingsOpen.Peek() {
		t.Fatalf("Apply with language change did not close the dialog")
	}
	want := settings.Resources{
		Mode: settings.ResourceModeCustom, MaxRunBytes: 2 << 30, SharedBytes: 5 << 30,
		MaxConcurrentRuns: 3, MaxEntries: 700000, MaxListingBytes: 12 << 20, PerFileBytes: 0,
	}
	got := svc.Settings()
	if got.Resources != want {
		t.Fatalf("saved resources after language change = %+v, want %+v", got.Resources, want)
	}
	if got.Language != settings.LanguageChinese {
		t.Fatalf("saved language = %q, want Chinese", got.Language)
	}
	if ctrl.lang.Peek() != langZh {
		t.Fatalf("live UI language = %q, want zh", ctrl.lang.Peek())
	}
	if !reflect.DeepEqual(got.Bookmarks, bookmarks) || !reflect.DeepEqual(got.Compression, compression) {
		t.Fatalf("language/resources save lost preferences: bookmarks=%v compression=%+v", got.Bookmarks, got.Compression)
	}
	reopened, err := settings.Open(storePath)
	if err != nil {
		t.Fatalf("settings.Open(reopen): %v", err)
	}
	if rg := reopened.Get(); rg.Resources != want || rg.Language != settings.LanguageChinese ||
		!reflect.DeepEqual(rg.Bookmarks, bookmarks) || !reflect.DeepEqual(rg.Compression, compression) {
		t.Fatalf("reopened settings after language change = %+v, want resources %+v and preserved prefs", rg, want)
	}
	status := svc.ResourceStatus()
	if status.Configured != want || status.Effective != effective || status.Usage.Policy != effective || !status.RestartRequired {
		t.Fatalf("status after language/resources save = %+v", status)
	}
}

func TestResourceEditorInvalidDraftKeepsConfigAndShowsLocalizedErrors(t *testing.T) {
	effective := controlsPolicy(t, 1<<30, 4<<30, 1, 420000, 8<<20, 0)
	configured := controlsResources(effective)
	svc, storePath := controlsService(t, effective, configured, nil)
	beforeSettings := svc.Settings()
	beforeStatus := svc.ResourceStatus()
	beforeFile, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatal(err)
	}
	type invalidCase struct {
		name     string
		lang     string
		code     string
		setup    func(*resourceEditor)
		sentinel string
	}
	cases := []invalidCase{
		{"missing required byte field", langEn, "missing", func(ed *resourceEditor) {
			ed.maxRunBytes.value.Set("   ")
		}, ""},
		{"negative integer", langZh, "negative", func(ed *resourceEditor) {
			ed.maxConcurrentRuns.Set("-2")
		}, "-2"},
		{"fractional number", langEn, "invalidNumber", func(ed *resourceEditor) {
			ed.maxEntries.Set("1.5")
		}, "1.5"},
		{"exponent number", langEn, "invalidNumber", func(ed *resourceEditor) {
			ed.maxEntries.Set("1e3")
		}, "1e3"},
		{"huge digits overflow", langZh, "overflow", func(ed *resourceEditor) {
			ed.maxRunBytes.value.Set("999999999999999999999999")
			ed.maxRunBytes.unit.Set("GiB")
		}, "999999999999999999999999"},
		{"product overflow", langEn, "overflow", func(ed *resourceEditor) {
			ed.maxRunBytes.value.Set("999999999999")
			ed.maxRunBytes.unit.Set("GiB")
		}, "999999999999"},
		{"shared below run out of range", langEn, "outOfRange", func(ed *resourceEditor) {
			ed.maxRunBytes.value.Set("2")
			ed.maxRunBytes.unit.Set("GiB")
			ed.sharedBytes.value.Set("1")
			ed.sharedBytes.unit.Set("GiB")
		}, ""},
		{"zero slots out of range", langZh, "outOfRange", func(ed *resourceEditor) {
			ed.maxConcurrentRuns.Set("0")
		}, ""},
		{"per-file above run out of range", langEn, "outOfRange", func(ed *resourceEditor) {
			ed.maxRunBytes.value.Set("1")
			ed.maxRunBytes.unit.Set("GiB")
			ed.perFileBytes.value.Set("2")
			ed.perFileBytes.unit.Set("GiB")
		}, ""},
		{"invalid unit", langEn, "invalidUnit", func(ed *resourceEditor) {
			ed.maxRunBytes.unit.Set("TiB")
		}, "TiB"},
		{"invalid mode", langZh, "invalidMode", func(ed *resourceEditor) {
			ed.mode.Set("manual")
		}, "manual"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := controlsController(t, svc, tc.lang)
			ed := ctrl.settings.ResourcesEditor
			tc.setup(ed)
			tester := ui.NewTester(controlsEditorView(ctrl), 1150, 2300)
			defer tester.Close()
			tester.Frame()
			if err := tester.Click("Apply"); err != nil {
				t.Fatalf("click Apply: %v", err)
			}
			tester.Frame()
			if !ctrl.settingsOpen.Peek() {
				t.Fatalf("invalid draft closed the settings dialog")
			}
			if got := ed.err.Peek(); got != tc.code {
				t.Fatalf("editor error code = %q, want %q", got, tc.code)
			}
			errText := resourceEditorError(tc.code, resourceStringsFor(tc.lang))
			if errText == "" {
				t.Fatalf("localized error text is empty")
			}
			if tc.sentinel != "" && strings.Contains(errText, tc.sentinel) {
				t.Fatalf("localized error text echoed the input %q: %q", tc.sentinel, errText)
			}
			if !tester.HasText(errText) {
				t.Fatalf("editor does not show localized error %q; texts=%q", errText, tester.Texts())
			}
			if got := svc.Settings(); !reflect.DeepEqual(got, beforeSettings) {
				t.Fatalf("invalid draft mutated settings: got %+v want %+v", got, beforeSettings)
			}
			if got := svc.ResourceStatus(); !reflect.DeepEqual(got, beforeStatus) {
				t.Fatalf("invalid draft mutated resource status: got %+v want %+v", got, beforeStatus)
			}
			file, err := os.ReadFile(storePath)
			if err != nil {
				t.Fatal(err)
			}
			if string(file) != string(beforeFile) {
				t.Fatalf("invalid draft wrote the settings file")
			}
		})
	}
	// Every error code has a distinct non-empty localized message in both languages.
	en := resourceStringsFor(langEn)
	zh := resourceStringsFor(langZh)
	for _, code := range []string{"missing", "negative", "invalidNumber", "overflow", "outOfRange", "invalidUnit", "invalidMode", "saveFailed"} {
		enText := resourceEditorError(code, en)
		zhText := resourceEditorError(code, zh)
		if enText == "" || zhText == "" || enText == zhText {
			t.Fatalf("error code %q not localized: en=%q zh=%q", code, enText, zhText)
		}
	}
}

func TestResourceEditorCancelAndDialogApplyPaths(t *testing.T) {
	effective := controlsPolicy(t, 1<<30, 3<<30, 1, 420000, 8<<20, 0)
	configured := controlsResources(effective)
	svc, storePath := controlsService(t, effective, configured, func(st *settings.Settings) {
		st.Language = settings.LanguageEnglish
	})
	beforeSettings := svc.Settings()
	beforeStatus := svc.ResourceStatus()
	beforeFile, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatal(err)
	}
	ctrl := controlsController(t, svc, langEn)
	ed := ctrl.settings.ResourcesEditor
	// Draft a materially different valid configuration without applying it.
	ed.mode.Set("custom")
	ed.maxRunBytes.value.Set("8")
	ed.maxRunBytes.unit.Set("GiB")
	ed.sharedBytes.value.Set("16")
	ed.sharedBytes.unit.Set("GiB")
	ed.maxConcurrentRuns.Set("4")
	ed.maxEntries.Set("800000")
	ed.maxListingBytes.value.Set("32")
	ed.maxListingBytes.unit.Set("MiB")
	ed.perFileBytes.value.Set("1")
	ed.perFileBytes.unit.Set("GiB")
	tester := ui.NewTester(controlsDialogView(ctrl), 1180, 900)
	defer tester.Close()
	tester.Frame()
	if err := tester.Click("Cancel"); err != nil {
		t.Fatalf("click Cancel: %v (texts=%q)", err, tester.Texts())
	}
	tester.Frame()
	if ctrl.settingsOpen.Peek() {
		t.Fatalf("Cancel did not close the settings dialog")
	}
	if got := svc.Settings(); !reflect.DeepEqual(got, beforeSettings) {
		t.Fatalf("Cancel mutated settings: got %+v want %+v", got, beforeSettings)
	}
	if got := svc.ResourceStatus(); !reflect.DeepEqual(got, beforeStatus) {
		t.Fatalf("Cancel mutated resource status: got %+v want %+v", got, beforeStatus)
	}
	file, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(file) != string(beforeFile) {
		t.Fatalf("Cancel wrote the settings file")
	}
	// Reopening reinitializes from the persisted configuration, not the cancelled draft.
	ctrl.openSettings()
	ed = ctrl.settings.ResourcesEditor
	if ed.maxRunBytes.value.Peek() != "1" || ed.maxRunBytes.unit.Peek() != "GiB" ||
		ed.sharedBytes.value.Peek() != "3" || ed.sharedBytes.unit.Peek() != "GiB" ||
		ed.maxConcurrentRuns.Peek() != "1" || ed.maxEntries.Peek() != "420000" ||
		ed.maxListingBytes.value.Peek() != "8" || ed.maxListingBytes.unit.Peek() != "MiB" {
		t.Fatalf("cancelled draft leaked into reopened editor: maxRun=%q/%q shared=%q/%q slots=%q entries=%q listing=%q/%q",
			ed.maxRunBytes.value.Peek(), ed.maxRunBytes.unit.Peek(), ed.sharedBytes.value.Peek(), ed.sharedBytes.unit.Peek(),
			ed.maxConcurrentRuns.Peek(), ed.maxEntries.Peek(), ed.maxListingBytes.value.Peek(), ed.maxListingBytes.unit.Peek())
	}
	// Use the actual dialog Done button for a valid custom save.
	ed.maxRunBytes.value.Set("2")
	ed.maxRunBytes.unit.Set("GiB")
	ed.sharedBytes.value.Set("5")
	ed.sharedBytes.unit.Set("GiB")
	ed.maxConcurrentRuns.Set("3")
	ed.maxEntries.Set("700000")
	ed.maxListingBytes.value.Set("12")
	ed.maxListingBytes.unit.Set("MiB")
	ed.perFileBytes.value.Set("0")
	ed.perFileBytes.unit.Set("B")
	tester2 := ui.NewTester(controlsDialogView(ctrl), 1180, 900)
	defer tester2.Close()
	tester2.Frame()
	if err := tester2.Click("Done"); err != nil {
		t.Fatalf("click Done: %v (texts=%q)", err, tester2.Texts())
	}
	tester2.Frame()
	if ctrl.settingsOpen.Peek() {
		t.Fatalf("Done did not close the settings dialog")
	}
	want := settings.Resources{
		Mode: settings.ResourceModeCustom, MaxRunBytes: 2 << 30, SharedBytes: 5 << 30,
		MaxConcurrentRuns: 3, MaxEntries: 700000, MaxListingBytes: 12 << 20, PerFileBytes: 0,
	}
	if got := svc.Settings().Resources; got != want {
		t.Fatalf("Done saved resources = %+v, want %+v", got, want)
	}
	status := svc.ResourceStatus()
	if status.Configured != want || status.Effective != effective || status.Usage.Policy != effective || !status.RestartRequired {
		t.Fatalf("status after dialog Done = %+v, want saved config and unchanged effective", status)
	}
}
