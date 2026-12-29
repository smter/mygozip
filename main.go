package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/egoist/mygo"
	_ "github.com/egoist/mygo/plugins/automation"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/appconfig"
	"mygozip/internal/archive"
	"mygozip/internal/enginehost"
	"mygozip/internal/platform"
	"mygozip/internal/resourcebudget"
	"mygozip/internal/settings"
	appui "mygozip/internal/ui"
)

// appVersion and buildType are the build's own description, shown by About and
// the diagnostics export. Release packaging may override them with -ldflags
// "-X main.appVersion=... -X main.buildType=release"; a local build stays an
// honest development build.
var (
	appVersion = "0.1.0"
	buildType  = "development"
)

// Platform integration identity injected by release packaging with
// -ldflags "-X main.appGroup=... -X main.teamID=... -X main.msixIdentity=...
// -X main.msixPublisher=... -X main.msixVersion=...". Empty values are missing
// prerequisites: macOS still constructs its real adapter (blocked), Windows
// cannot construct it and falls back to the fail-closed unavailable wrapper.
var (
	appGroup      = ""
	teamID        = ""
	msixIdentity  = ""
	msixPublisher = ""
	msixVersion   = ""
)

// verifiedGates are the stage gates this composition root turns on. Reading,
// safe extraction and creation on the verified main profile, the app/UI command
// path, the system share sheet, the filesystem operations (create folder/file,
// copy, move, rename, trash and explicit permanent delete through the app
// FileOps bridge) and hashing/checksum generation and verification were
// independently verified; the engine sanitizes write gates against the live
// platform (so Windows still reports them unsupported). Hash commands hash
// filesystem files, recursive folders and raw archive bytes through the live
// runtime hashers; hashing archive-internal entries is not implemented and is
// marked unavailable. Archive modification, splitting/SFX, benchmark, version
// control and native extensions stay off until their own verification passes,
// and the UI marks commands it has no handler for as not provided at this
// stage: an unverified path is never advertised as available.
func verifiedGates() archive.StageGates {
	return archive.StageGates{
		archive.GateRead:        true,
		archive.GateExtractSafe: true,
		archive.GateCreate:      true,
		archive.GateShare:       true,
		archive.GateAppUI:       true,
		archive.GateFileOps:     true,
		archive.GateHash:        true,
	}
}

func main() {
	if code := runMain(os.Args[1:], mainRuntime{}); code != 0 {
		os.Exit(code)
	}
}

// configureUserData points MyGo's writable per-app directories at the private
// tree named by MYGOZIP_USER_DATA_DIR before anything reads or writes them.
// Without the variable it leaves MyGo's production paths alone. With the
// variable set, it prepares the private directories and puts the development
// automation socket inside them unless the caller already chose one. An
// explicit MYGO_AUTOMATION is kept as the caller's choice: a socket outside
// the private root is then caller-owned state, not a write of this override.
// It reports whether an override is active.
func configureUserData(lookup func(string) (string, bool), setenv func(string, string) error, setPath func(mygo.PathName, string)) (bool, error) {
	layout, override, err := appconfig.Override(lookup)
	if err != nil || !override {
		return override, err
	}
	if err := appconfig.Prepare(layout); err != nil {
		return true, err
	}
	if raw, set := lookup(appconfig.EnvAutomation); !set || strings.TrimSpace(raw) == "" {
		if err := setenv(appconfig.EnvAutomation, layout.AutomationSocket()); err != nil {
			return true, fmt.Errorf("%s: %w", appconfig.EnvAutomation, err)
		}
	}
	setPath(mygo.PathUserData, layout.UserData)
	setPath(mygo.PathCache, layout.Cache)
	setPath(mygo.PathLogs, layout.Logs)
	return true, nil
}

// startApp wires the real engine, settings, application service and native UI,
// then opens the one main window. It returns the cleanup that stops the
// controller, service and engine after the event loop ends.
func startApp(start appStart) (func(), error) {
	plat, display, err := hostPlatform()
	if err != nil {
		return nil, err
	}
	workerPath, moduleDir, err := locateWorker()
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	gates := verifiedGates()
	userData, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return nil, fmt.Errorf("the user data folder is unavailable: %w", err)
	}
	if err := os.MkdirAll(userData, 0o700); err != nil {
		return nil, fmt.Errorf("the user data folder cannot be created: %w", err)
	}
	// Platform integration is always attempted. A missing bundle or build
	// identity never stops the application: the UI receives a fail-closed
	// unavailable adapter and shows it as unavailable/unconfigured.
	integrationFacade, err := newIntegrationForStartup(start.platform, productionAdapterConfig(start.platform), userData, appVersion)
	if err != nil {
		log.Printf("mygozip: platform integration is unavailable")
		integrationFacade = nil
	}
	store, err := settings.Open(filepath.Join(userData, "settings.json"))
	if err != nil {
		return nil, fmt.Errorf("the settings could not be read: %w", err)
	}
	// Resolve the configured resource policy before starting the worker so an
	// invalid configuration fails without launching an engine, and open the
	// engine with exactly the same fixed policy the shared budget uses.
	policy, budget, err := resourceBudgetFor(store.Get().Resources)
	if err != nil {
		return nil, err
	}
	eng, err := enginehost.OpenEngine(ctx, enginehost.EngineOptions{
		WorkerPath: workerPath,
		ModuleDir:  moduleDir,
		Gates:      gates,
		RunPolicy:  &policy,
	})
	if err != nil {
		return nil, fmt.Errorf("the archive engine could not start: %w", err)
	}
	svc, err := app.New(ctx, app.Options{
		Engine:       eng,
		Platform:     platform.NewSystem(),
		Settings:     store,
		Budget:       budget,
		Gates:        gates,
		PlatformName: plat,
	})
	if err != nil {
		_ = eng.Close()
		return nil, err
	}
	ctrl, err := appui.New(appui.Options{
		Service:      svc,
		Version:      appVersion,
		BuildType:    buildType,
		Platform:     display,
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		InitialPaths: start.initialPaths,
		Integration:  integrationFacade,
	})
	if err != nil {
		_ = svc.Close()
		_ = eng.Close()
		return nil, err
	}
	win := mygo.NewWindow(mygo.WindowOptions{
		Title:           "MyGoZip",
		Width:           1180,
		Height:          760,
		MinWidth:        960,
		MinHeight:       600,
		StateKey:        "main",
		BackgroundColor: "light-dark(#f5f6f8, #101114)",
		Content:         ui.View(ctrl.View()),
	})
	ctrl.AttachWindow(win)

	// Closing the window or quitting with active tasks asks first; the quit
	// dialog cancels them before the app quits.
	win.OnClose(func(e *mygo.CloseEvent) {
		if ctrl.ShouldConfirmQuit() {
			e.PreventDefault()
			ctrl.PromptQuit()
		}
	})
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		if ctrl.ShouldConfirmQuit() {
			e.PreventDefault()
			ctrl.PromptQuit()
		}
	})
	if start.events != nil {
		start.events.attach(ctrl)
	}
	cleanup := func() {
		if start.events != nil {
			start.events.close()
		}
		ctrl.Close()
		_ = svc.Close()
		_ = eng.Close()
	}
	return cleanup, nil
}

// resourceBudgetFor resolves the configured resource resources into the fixed
// logical policy and the one shared admission ledger used by both the engine
// and the task service. The settings document is the only source for a restart:
// neither value changes at runtime, so a later settings save keeps this
// process on the old fixed policy and the UI reports RestartRequired.
func resourceBudgetFor(resources settings.Resources) (resourcebudget.Policy, *resourcebudget.Budget, error) {
	policy, err := resources.Policy()
	if err != nil {
		return resourcebudget.Policy{}, nil, fmt.Errorf("the configured resource limits are invalid: %w", err)
	}
	budget, err := resourcebudget.NewBudget(policy)
	if err != nil {
		return resourcebudget.Policy{}, nil, fmt.Errorf("the resource budget could not be created: %w", err)
	}
	return policy, budget, nil
}

// hostPlatform maps the build target to the only two verified product
// platforms. Linux is not a verified target and is refused instead of
// pretending its commands are available.
func hostPlatform() (archive.Platform, string, error) {
	switch runtime.GOOS {
	case "darwin":
		return archive.PlatformMacOS, "macOS", nil
	case "windows":
		return archive.PlatformWindows, "Windows", nil
	}
	return "", runtime.GOOS, fmt.Errorf("MyGoZip supports macOS and Windows only; %s is not a verified platform", runtime.GOOS)
}

// locateWorker finds the fixed engine worker executable and its module
// directory. MYGOZIP_WORKER_BIN (and optionally MYGOZIP_WORKER_DIR) is the
// explicit override for development and tests; otherwise the packaged
// Resources folder is searched for a platform folder or the packaged layout.
func locateWorker() (string, string, error) {
	if env := strings.TrimSpace(os.Getenv("MYGOZIP_WORKER_BIN")); env != "" {
		bin, err := filepath.Abs(env)
		if err != nil {
			return "", "", fmt.Errorf("MYGOZIP_WORKER_BIN: %w", err)
		}
		if err := workerExecutable(bin); err != nil {
			return "", "", fmt.Errorf("MYGOZIP_WORKER_BIN: %w", err)
		}
		dir := strings.TrimSpace(os.Getenv("MYGOZIP_WORKER_DIR"))
		if dir == "" {
			dir = filepath.Dir(bin)
		}
		return bin, dir, nil
	}
	resources, err := mygo.App.Path(mygo.PathResources)
	if err != nil {
		return "", "", fmt.Errorf("the app resources folder is unavailable: %w", err)
	}
	name := "engine-worker"
	if runtime.GOOS == "windows" {
		name = "engine-worker.exe"
	}
	candidates := []string{
		filepath.Join(resources, runtime.GOOS+"-"+runtime.GOARCH, "bin", name),
		filepath.Join(resources, "bin", name),
	}
	if runtime.GOOS == "windows" {
		// Keep the extensionless names as fallbacks for older layouts; the
		// .exe candidates above are what Windows can execute directly.
		candidates = append(candidates,
			filepath.Join(resources, runtime.GOOS+"-"+runtime.GOARCH, "bin", "engine-worker"),
			filepath.Join(resources, "bin", "engine-worker"),
		)
	}
	var tried []string
	for _, bin := range candidates {
		tried = append(tried, bin)
		if err := workerExecutable(bin); err == nil {
			return bin, filepath.Dir(bin), nil
		}
	}
	return "", "", fmt.Errorf("the bundled engine worker was not found (tried %s); set MYGOZIP_WORKER_BIN for a development build", strings.Join(tried, ", "))
}

func workerExecutable(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("no file at %s", path)
		}
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	// Windows regular files report mode 0666 (no execute bits), so the
	// executable bit is a Unix-only check.
	if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
		return fmt.Errorf("%s is not executable", path)
	}
	return nil
}

// showStartupError opens a small honest window when the engine or data folder
// cannot start, so the failure is visible instead of a silent exit.
func showStartupError(err error) {
	msg := err.Error()
	mygo.NewWindow(mygo.WindowOptions{
		Title:           "MyGoZip",
		Width:           660,
		Height:          380,
		MinWidth:        480,
		MinHeight:       260,
		BackgroundColor: "light-dark(#f5f6f8, #101114)",
		Content: ui.View(func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(24), s.Gap(12), s.Background(s.Palette.Background)).Children(func() {
				ui.Text("MyGoZip could not start").Style(s.FontSize(18), s.FontWeight(s.Bold))
				ui.Text("No archive operation was performed.").Style(s.TextColor(s.Palette.TextMuted))
				ui.Text(msg).Style(s.FontSize(13), s.MaxLines(8)).Label("startup error")
				ui.Row().Style(s.Gap(8)).Children(func() {
					ui.PrimaryButton("Quit").OnClick(func() { mygo.App.Quit() })
				})
			})
		}),
	})
}
