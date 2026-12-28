package appui

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/archive"
	"mygozip/internal/platform"
	"mygozip/internal/resourcebudget"
	"mygozip/internal/settings"
)

func resourceTestView(status app.ResourceStatus, lang string) func() {
	return func() {
		ui.Current().SetThemes(appLightTheme, appDarkTheme)
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(16)).Children(func() {
			resourceSettingsSection(status, lang)
		})
	}
}

func TestResourceSettingsSectionAutoMatchesEffective(t *testing.T) {
	policy := resourcebudget.DefaultPolicy()
	status := app.ResourceStatus{
		Configured:       resourcebudgetDefaultResources(),
		ConfiguredPolicy: policy,
		Effective:        policy,
		Usage:            resourcebudget.Usage{Policy: policy},
	}
	for _, tc := range []struct {
		name string
		lang string
		want []string
		deny []string
	}{
		{
			name: "english", lang: langEn,
			want: []string{"Resource budget", "Effective for this session (fixed at startup)", "Configured mode: Auto (built-in defaults)", "64 GB", "128 GB", "500000", "256 MB", "no extra per-file cap", "not OS memory, RSS or disk quotas", "match the effective values"},
			deny: []string{"Restart MyGoZip", "invalid", "already applied"},
		},
		{
			name: "chinese", lang: langZh,
			want: []string{"资源预算", "当前会话生效值（启动时固定）", "已保存配置模式：自动（内置默认值）", "64 GB", "128 GB", "500000", "256 MB", "未设置额外单文件上限", "与当前生效值一致"},
			deny: []string{"重启 MyGoZip", "无效", "已生效"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tester := ui.NewTester(resourceTestView(status, tc.lang), 900, 620)
			defer tester.Close()
			tester.Frame()
			if !tester.HasExactText("2") {
				t.Fatalf("default concurrent staging runs value is not shown exactly once as 2; texts=%q", tester.Texts())
			}
			for _, want := range tc.want {
				if !tester.HasText(want) {
					t.Errorf("resource section lacks %q; texts=%q", want, tester.Texts())
				}
			}
			for _, deny := range tc.deny {
				if tester.HasText(deny) {
					t.Errorf("auto matching section unexpectedly contains %q; texts=%q", deny, tester.Texts())
				}
			}
		})
	}
}

func TestResourceSettingsSectionRestartRequiredDoesNotShowSavedAsEffective(t *testing.T) {
	effective := resourcebudget.Policy{MaxRunBytes: 1 << 30, SharedBytes: 3 << 30, MaxConcurrentRuns: 1, MaxEntries: 420000, MaxListingBytes: 8 << 20}
	saved := resourcebudget.Policy{MaxRunBytes: 2 << 30, SharedBytes: 9 << 30, MaxConcurrentRuns: 4, MaxEntries: 999999, MaxListingBytes: 64 << 20}
	status := app.ResourceStatus{
		Configured:       resourcebudgetCustomResources(saved),
		ConfiguredPolicy: saved,
		Effective:        effective,
		Usage:            resourcebudget.Usage{Policy: effective},
		RestartRequired:  true,
	}
	for _, tc := range []struct {
		name string
		lang string
		want []string
		deny []string
	}{
		{
			name: "english", lang: langEn,
			want: []string{"Resource budget", "Configured mode: Custom", "3.0 GB", "420000", "8.0 MB", "Restart MyGoZip to apply them", "this session keeps using the effective values above"},
			deny: []string{"9.0 GB", "999999", "64 MB", "match the effective values"},
		},
		{
			name: "chinese", lang: langZh,
			want: []string{"资源预算", "已保存配置模式：自定义", "3.0 GB", "420000", "8.0 MB", "重启 MyGoZip 后生效", "本会话仍使用上面的生效值"},
			deny: []string{"9.0 GB", "999999", "64 MB", "与当前生效值一致"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tester := ui.NewTester(resourceTestView(status, tc.lang), 900, 620)
			defer tester.Close()
			tester.Frame()
			if !tester.HasExactText("1") {
				t.Fatalf("effective concurrent staging runs value is not shown exactly as 1; texts=%q", tester.Texts())
			}
			for _, want := range tc.want {
				if !tester.HasText(want) {
					t.Errorf("restart-required section lacks %q; texts=%q", want, tester.Texts())
				}
			}
			for _, deny := range tc.deny {
				if tester.HasText(deny) {
					t.Errorf("restart-required section displays saved/current claim %q as effective; texts=%q", deny, tester.Texts())
				}
			}
		})
	}
}

func TestResourceSettingsSectionConfiguredInvalid(t *testing.T) {
	policy := resourcebudget.DefaultPolicy()
	status := app.ResourceStatus{
		Configured:        resourcebudgetCustomInvalidResources(),
		ConfiguredInvalid: true,
		Effective:         policy,
		Usage:             resourcebudget.Usage{Policy: policy},
	}
	tester := ui.NewTester(resourceTestView(status, langEn), 900, 620)
	defer tester.Close()
	tester.Frame()
	for _, want := range []string{"Configured mode: Custom", "invalid and will not be applied", "Correct it before restarting"} {
		if !tester.HasText(want) {
			t.Errorf("invalid-configuration section lacks %q; texts=%q", want, tester.Texts())
		}
	}
	for _, deny := range []string{"Restart MyGoZip", "match the effective values"} {
		if tester.HasText(deny) {
			t.Errorf("invalid-configuration section claims %q; texts=%q", deny, tester.Texts())
		}
	}
}

func resourcebudgetDefaultResources() settings.Resources {
	return settings.DefaultResources()
}

func resourcebudgetCustomResources(p resourcebudget.Policy) settings.Resources {
	return settings.Resources{
		Mode: settings.ResourceModeCustom, MaxRunBytes: p.MaxRunBytes, SharedBytes: p.SharedBytes,
		MaxConcurrentRuns: p.MaxConcurrentRuns, MaxEntries: p.MaxEntries,
		MaxListingBytes: p.MaxListingBytes, PerFileBytes: p.PerFileBytes,
	}
}

func resourcebudgetCustomInvalidResources() settings.Resources {
	return settings.Resources{Mode: settings.ResourceModeCustom}
}

// uiResourceEngine and uiResourcePlatform are minimal fakes for the focused
// settingsGeneral render test; no worker, OS dialog, user directory or file
// outside t.TempDir() is touched.
type uiResourceEngine struct {
	caps   archive.Capabilities
	policy resourcebudget.Policy
}

func (e *uiResourceEngine) Capabilities(context.Context) (archive.Capabilities, error) {
	return e.caps, nil
}

func (e *uiResourceEngine) Inspect(context.Context, archive.ArchiveRef, archive.InspectOptions) (archive.ArchiveListing, error) {
	return archive.ArchiveListing{}, errors.New("test: inspect is not used")
}

func (e *uiResourceEngine) Plan(context.Context, archive.Request) (archive.OperationPlan, error) {
	return archive.OperationPlan{}, errors.New("test: plan is not used")
}

func (e *uiResourceEngine) Run(context.Context, archive.OperationPlan, archive.RunOptions) (archive.RunResult, error) {
	return archive.RunResult{}, errors.New("test: run is not used")
}

func (e *uiResourceEngine) RunPolicy() resourcebudget.Policy { return e.policy }

type uiResourcePlatform struct{}

func (uiResourcePlatform) Share([]platform.ShareFile, string) error { return nil }
func (uiResourcePlatform) Reveal(string) error                      { return nil }
func (uiResourcePlatform) Trash(string) error                       { return nil }
func (uiResourcePlatform) OpenExternal(string) error                { return nil }

func resourceUIService(t *testing.T, effective resourcebudget.Policy, configured settings.Resources) *app.Service {
	t.Helper()
	store, err := settings.Open(filepath.Join(t.TempDir(), "settings.json"))
	if err != nil {
		t.Fatalf("settings.Open: %v", err)
	}
	initial := settings.Default()
	initial.Resources = configured
	if err := store.Set(initial); err != nil {
		t.Fatalf("store.Set: %v", err)
	}
	budget, err := resourcebudget.NewBudget(effective)
	if err != nil {
		t.Fatalf("NewBudget: %v", err)
	}
	caps := archive.Capabilities{
		SnapshotID: "snap-ui-resource",
		Build:      archive.BuildInfo{UpstreamTag: "7.0.1935.0", UpstreamCommit: "test", Protocol: 1},
		Formats:    []archive.FormatCapability{{Format: archive.FormatZip, Read: true}},
	}
	if err := caps.Validate(); err != nil {
		t.Fatalf("caps.Validate: %v", err)
	}
	svc, err := app.New(context.Background(), app.Options{
		Engine:       &uiResourceEngine{caps: caps, policy: effective},
		Platform:     uiResourcePlatform{},
		Settings:     store,
		Budget:       budget,
		PlatformName: archive.PlatformMacOS,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

func resourceSettingsGeneralView(ctrl *Controller) func() {
	return func() {
		ui.Current().SetThemes(appLightTheme, appDarkTheme)
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(16)).Children(func() {
			form := ctrl.settings
			if form == nil {
				form = &settingsForm{
					tab:             ui.NewSignal("general"),
					language:        ui.NewSignal(langEn),
					ResourcesEditor: newResourceEditor(ctrl.svc.Settings().Resources),
				}
			}
			ctrl.settingsGeneral(form)
		})
	}
}

// TestSettingsGeneralShowsResourceStatusAndRestartHint renders the actual
// existing Settings general tab (not only the standalone component), proving
// the read-only ResourceStatus call is wired where the user sees it and that a
// saved configuration different from the effective startup policy is shown as
// needing a restart instead of being presented as already effective.
func TestSettingsGeneralShowsResourceStatusAndRestartHint(t *testing.T) {
	effective := resourcebudget.Policy{MaxRunBytes: 1 << 30, SharedBytes: 3 << 30, MaxConcurrentRuns: 1, MaxEntries: 420000, MaxListingBytes: 8 << 20}
	saved := resourcebudget.Policy{MaxRunBytes: 2 << 30, SharedBytes: 9 << 30, MaxConcurrentRuns: 4, MaxEntries: 999999, MaxListingBytes: 64 << 20}
	t.Run("saved differs shows restart", func(t *testing.T) {
		svc := resourceUIService(t, effective, resourcebudgetCustomResources(saved))
		ctrl := &Controller{svc: svc, lang: ui.NewSignal(langEn)}
		tester := ui.NewTester(resourceSettingsGeneralView(ctrl), 980, 1400)
		defer tester.Close()
		tester.Frame()
		if !tester.HasText("Language") {
			t.Fatalf("settings general tab did not render its existing content; texts=%q", tester.Texts())
		}
		for _, want := range []string{
			"Resource budget", "Effective for this session (fixed at startup)", "Configured mode: Custom",
			"3.0 GB", "420000", "8.0 MB", "Restart MyGoZip to apply them",
			"this session keeps using the effective values above",
		} {
			if !tester.HasText(want) {
				t.Errorf("settings general tab lacks visible resource text %q; texts=%q", want, tester.Texts())
			}
		}
		for _, deny := range []string{"9.0 GB", "64 MB", "match the effective values"} {
			if tester.HasText(deny) {
				t.Errorf("settings general tab shows saved/current value %q as effective; texts=%q", deny, tester.Texts())
			}
		}
		// The editor draft holds the saved configured values while the read-only
		// section above keeps showing the fixed effective values.
		for _, field := range []struct{ label, want string }{
			{"Per-run ceiling", "2"}, {"Shared ceiling", "9"}, {"Concurrent staging runs", "4"},
			{"Listing entries", "999999"}, {"Listing estimate", "64"}, {"Per-file ceiling", "0"},
		} {
			info, ok := tester.AccessByRole(ui.RoleTextField, field.label)
			if !ok || info.Value != field.want {
				t.Errorf("settings general editor field %q = %q ok=%v, want saved draft %q", field.label, info.Value, ok, field.want)
			}
		}
	})
	t.Run("saved matches shows consistent", func(t *testing.T) {
		svc := resourceUIService(t, effective, resourcebudgetCustomResources(effective))
		ctrl := &Controller{svc: svc, lang: ui.NewSignal(langZh)}
		tester := ui.NewTester(resourceSettingsGeneralView(ctrl), 980, 1400)
		defer tester.Close()
		tester.Frame()
		for _, want := range []string{"资源预算", "已保存配置模式：自定义", "3.0 GB", "420000", "8.0 MB", "与当前生效值一致"} {
			if !tester.HasText(want) {
				t.Errorf("settings general tab lacks %q; texts=%q", want, tester.Texts())
			}
		}
		for _, deny := range []string{"已保存的资源配置与当前生效值不同", "本会话仍使用上面的生效值", "9.0 GB", "999999", "64 MB"} {
			if tester.HasText(deny) {
				t.Errorf("matching settings general tab unexpectedly shows %q; texts=%q", deny, tester.Texts())
			}
		}
	})
}
