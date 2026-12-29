package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/egoist/mygo"

	"mygozip/internal/app"
	"mygozip/internal/integration"
	"mygozip/internal/integrationmac"
	"mygozip/internal/integrationwin"
	"mygozip/internal/shellbridge"
	shellgenerated "mygozip/native/shell/generated"
)

// Command-line protocol arguments. The shell token is only a Windows channel
// and the mygozip:// URL is only a macOS channel; ordinary files are never
// normalized and unknown -/-- options are ignored rather than treated as
// paths or tokens.
const (
	uninstallIntegrationFlag = "--mygozip-uninstall-integration"
	shellTokenArgPrefix      = "--mygozip-shell="
	shellURLArgPrefix        = "mygozip://"
	integrationStateFileName = "integration-state.json"
	unavailableManifestName  = "unavailable"
)

// Fixed diagnostics. None of them includes a token, a path, or a password.
var (
	errInvalidCommandLine      = errors.New("mygozip: invalid command line")
	errInvalidShellToken       = errors.New("mygozip: invalid shell token")
	errInvalidShellURL         = errors.New("mygozip: invalid shell URL")
	errUnsupportedShellToken   = errors.New("mygozip: shell token is not supported on this platform")
	errUnsupportedShellURL     = errors.New("mygozip: shell URL is not supported on this platform")
	errInvalidShellCombination = errors.New("mygozip: invalid shell command line")
	errIntegrationUnavailable  = errors.New("platform integration is unavailable")
)

const (
	uninstallAdapterUnavailable        = "mygozip: integration cleanup failed: adapter unavailable"
	uninstallStateUnavailable          = "mygozip: integration cleanup failed: state directory unavailable"
	uninstallPlanFailed                = "mygozip: integration cleanup failed: plan failed"
	uninstallCleanupFailed             = "mygozip: integration cleanup failed"
	uninstallCleanupIncomplete         = "mygozip: integration cleanup incomplete"
	uninstallStateCheckFailed          = "mygozip: registration cleanup failed: state check failed"
	uninstallRegistrationPlanFailed    = "mygozip: registration cleanup failed: plan failed"
	uninstallRegistrationCleanupFailed = "mygozip: registration cleanup failed"
	uninstallRegistrationIncomplete    = "mygozip: registration cleanup incomplete"
)

// The receiving codecs accept exactly the surfaces of their platform channel:
// Windows accepts the two Explorer surfaces, macOS accepts only Finder Sync.
var (
	windowsShellCodec = mustShellCodec(shellbridge.SurfaceWin10Legacy, shellbridge.SurfaceWin11Modern)
	macShellCodec     = mustShellCodec(shellbridge.SurfaceMacFinder)
)

func mustShellCodec(surfaces ...shellbridge.Surface) *shellbridge.Codec {
	codec, err := shellbridge.NewCodec(surfaces...)
	if err != nil {
		panic(err)
	}
	return codec
}

// mainHost is the narrow MyGo lifecycle surface main needs. Tests replace it
// with a fake so no real window, single-instance socket, or event loop runs.
type mainHost interface {
	LookupEnv(string) (string, bool)
	Setenv(string, string) error
	SetPath(mygo.PathName, string)
	Path(mygo.PathName) (string, error)
	RequestSingleInstanceLock() bool
	OnSecondInstance(func([]string, string))
	OnOpenURL(func(string))
	OnOpenFiles(func([]string))
	WhenReady(func())
	Run() error
}

type mygoHost struct{}

func (mygoHost) LookupEnv(key string) (string, bool) { return os.LookupEnv(key) }
func (mygoHost) Setenv(key, value string) error      { return os.Setenv(key, value) }
func (mygoHost) SetPath(name mygo.PathName, path string) {
	mygo.App.SetPath(name, path)
}
func (mygoHost) Path(name mygo.PathName) (string, error) { return mygo.App.Path(name) }
func (mygoHost) RequestSingleInstanceLock() bool         { return mygo.App.RequestSingleInstanceLock() }
func (mygoHost) OnSecondInstance(fn func([]string, string)) {
	mygo.App.OnSecondInstance(fn)
}
func (mygoHost) OnOpenURL(fn func(string))     { mygo.App.OnOpenURL(fn) }
func (mygoHost) OnOpenFiles(fn func([]string)) { mygo.App.OnOpenFiles(fn) }
func (mygoHost) WhenReady(fn func())           { mygo.App.WhenReady(fn) }
func (mygoHost) Run() error                    { return mygo.App.Run() }

// mainRuntime carries the test seams of runMain. Production uses the zero
// value, which selects the real MyGo host, startApp, and uninstall CLI.
type mainRuntime struct {
	host      mainHost
	platform  string
	stdout    io.Writer
	stderr    io.Writer
	start     func(appStart) (func(), error)
	uninstall func(uninstallInput) int
	showError func(error)
}

// appStart is what runMain hands to the composition root once MyGo is ready.
type appStart struct {
	platform     string
	initialPaths []string
	events       *eventQueue
}

// uninstallInput is the configured private state directory for the explicit
// uninstall cleanup mode.
type uninstallInput struct {
	platform string
	stateDir string
	stdout   io.Writer
	stderr   io.Writer
}

func (rt *mainRuntime) applyDefaults() {
	if rt.host == nil {
		rt.host = mygoHost{}
	}
	if rt.platform == "" {
		rt.platform = runtime.GOOS
	}
	if rt.stdout == nil {
		rt.stdout = os.Stdout
	}
	if rt.stderr == nil {
		rt.stderr = os.Stderr
	}
	if rt.start == nil {
		rt.start = startApp
	}
	if rt.uninstall == nil {
		rt.uninstall = defaultUninstall
	}
	if rt.showError == nil {
		rt.showError = showStartupError
	}
}

// runMain is the whole startup decision tree: the explicit uninstall mode runs
// before any UI, engine, or single-instance lock; the normal mode takes the
// single-instance lock first, validates the initial argv strictly, and only
// then configures user data and starts the UI. Invalid initial argv exits 2
// with a fixed diagnostic and starts nothing.
func runMain(args []string, rt mainRuntime) int {
	rt.applyDefaults()
	report := func(message string) {
		fmt.Fprintln(rt.stderr, message)
	}

	if containsArgument(args, uninstallIntegrationFlag) {
		if len(args) != 1 {
			report(errInvalidCommandLine.Error())
			return 2
		}
		if _, err := configureUserData(rt.host.LookupEnv, rt.host.Setenv, rt.host.SetPath); err != nil {
			report(uninstallStateUnavailable)
			return 1
		}
		stateDir, err := rt.host.Path(mygo.PathUserData)
		if err != nil || stateDir == "" {
			report(uninstallStateUnavailable)
			return 1
		}
		return rt.uninstall(uninstallInput{platform: rt.platform, stateDir: stateDir, stdout: rt.stdout, stderr: rt.stderr})
	}

	// The second instance forwards its command line to the first one here and
	// exits; the first instance parses those arguments in OnSecondInstance, so
	// invalid forwarded arguments are diagnosed there and dropped.
	if !rt.host.RequestSingleInstanceLock() {
		return 0
	}
	invocation, err := parseInvocation(rt.platform, args)
	if err != nil {
		report(err.Error())
		return 2
	}
	if _, err := configureUserData(rt.host.LookupEnv, rt.host.Setenv, rt.host.SetPath); err != nil {
		report(fmt.Sprintf("mygozip: %v", err))
		return 2
	}

	queue := newEventQueue()
	rt.host.OnSecondInstance(func(forwarded []string, workingDir string) {
		for _, event := range parseSecondInstance(rt.platform, forwarded, workingDir, report) {
			queue.enqueue(event)
		}
	})
	rt.host.OnOpenURL(func(raw string) {
		if rt.platform != "darwin" {
			report(errUnsupportedShellURL.Error())
			return
		}
		event, err := parseShellURL(raw)
		if err != nil {
			report(errInvalidShellURL.Error())
			return
		}
		queue.enqueue(event)
	})
	rt.host.OnOpenFiles(func(paths []string) {
		if len(paths) == 0 {
			return
		}
		queue.enqueue(shellEvent{isPaths: true, paths: append([]string(nil), paths...)})
	})
	for _, event := range invocation.events {
		queue.enqueue(event)
	}

	var cleanup func()
	rt.host.WhenReady(func() {
		c, err := rt.start(appStart{platform: rt.platform, initialPaths: invocation.files, events: queue})
		if err != nil {
			queue.close()
			rt.showError(err)
			return
		}
		cleanup = c
	})
	if err := rt.host.Run(); err != nil {
		report(fmt.Sprintf("mygozip: %v", err))
	}
	if cleanup != nil {
		cleanup()
	}
	return 0
}

func containsArgument(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

// shellEvent is one queued delivery: a shell token for one surface or a group
// of explicit paths.
type shellEvent struct {
	surface shellbridge.Surface
	token   string
	paths   []string
	isPaths bool
}

// invocation is the validated initial command line of the first instance.
type invocation struct {
	events []shellEvent
	files  []string
}

// parseInvocation validates the initial argv strictly. Unknown -/-- options are
// ignored; ordinary files are kept verbatim; a Windows shell token must be the
// only shell channel on the command line; a macOS URL may coexist with files.
func parseInvocation(platform string, args []string) (invocation, error) {
	var inv invocation
	tokens := 0
	files := 0
	for _, arg := range args {
		switch {
		case arg == "":
			continue
		case arg == uninstallIntegrationFlag:
			return invocation{}, errInvalidCommandLine
		case strings.HasPrefix(arg, shellTokenArgPrefix):
			if platform != "windows" {
				return invocation{}, errUnsupportedShellToken
			}
			token := strings.TrimPrefix(arg, shellTokenArgPrefix)
			req, err := windowsShellCodec.Decode(token)
			if err != nil {
				return invocation{}, errInvalidShellToken
			}
			inv.events = append(inv.events, shellEvent{surface: req.Surface, token: token})
			tokens++
		case strings.HasPrefix(arg, shellURLArgPrefix):
			if platform != "darwin" {
				return invocation{}, errUnsupportedShellURL
			}
			event, err := parseShellURL(arg)
			if err != nil {
				return invocation{}, errInvalidShellURL
			}
			inv.events = append(inv.events, event)
		case strings.HasPrefix(arg, "-"):
			continue
		default:
			inv.files = append(inv.files, arg)
			files++
		}
	}
	if platform == "windows" && tokens > 0 && (tokens > 1 || files > 0) {
		return invocation{}, errInvalidShellCombination
	}
	return inv, nil
}

// parseShellURL accepts exactly mygozip://run?t=<token>: host run, no path, no
// fragment, exactly one t query parameter, and a strict macOS Finder token. It
// never echoes the URL or token.
func parseShellURL(raw string) (shellEvent, error) {
	if !strings.HasPrefix(raw, shellURLArgPrefix) || strings.Contains(raw, "#") {
		return shellEvent{}, errInvalidShellURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "mygozip" || u.Host != "run" || u.Path != "" || u.Opaque != "" || u.User != nil || u.Fragment != "" || u.RawFragment != "" {
		return shellEvent{}, errInvalidShellURL
	}
	query := u.RawQuery
	if !strings.HasPrefix(query, "t=") {
		return shellEvent{}, errInvalidShellURL
	}
	token := query[len("t="):]
	if token == "" || strings.ContainsAny(token, "&=#?") {
		return shellEvent{}, errInvalidShellURL
	}
	req, err := macShellCodec.Decode(token)
	if err != nil {
		return shellEvent{}, errInvalidShellURL
	}
	return shellEvent{surface: req.Surface, token: token}, nil
}

// parseSecondInstance validates arguments forwarded by a later instance. It
// never exits: invalid tokens or URLs are reported with a fixed diagnostic and
// dropped. Valid mygozip:// URLs are skipped because OnOpenURL delivers them;
// relative file paths are resolved against the second instance's workingDir.
func parseSecondInstance(platform string, args []string, workingDir string, report func(string)) []shellEvent {
	var events []shellEvent
	var filePaths []string
	fileEventIndex := -1
	tokens := 0
	files := 0
	for _, arg := range args {
		switch {
		case arg == "":
			continue
		case strings.HasPrefix(arg, shellTokenArgPrefix):
			if platform != "windows" {
				report(errUnsupportedShellToken.Error())
				continue
			}
			token := strings.TrimPrefix(arg, shellTokenArgPrefix)
			req, err := windowsShellCodec.Decode(token)
			if err != nil {
				report(errInvalidShellToken.Error())
				continue
			}
			events = append(events, shellEvent{surface: req.Surface, token: token})
			tokens++
		case strings.HasPrefix(arg, shellURLArgPrefix):
			if _, err := parseShellURL(arg); err != nil {
				report(errInvalidShellURL.Error())
			}
			continue
		case strings.HasPrefix(arg, "-"):
			continue
		default:
			path := arg
			if !filepath.IsAbs(path) && workingDir != "" {
				path = filepath.Join(workingDir, path)
			}
			if fileEventIndex < 0 {
				fileEventIndex = len(events)
				events = append(events, shellEvent{isPaths: true})
			}
			filePaths = append(filePaths, path)
			files++
		}
	}
	if fileEventIndex >= 0 {
		events[fileEventIndex].paths = filePaths
	}
	if platform == "windows" && tokens > 0 && (tokens > 1 || files > 0) {
		report(errInvalidShellCombination.Error())
		filtered := make([]shellEvent, 0, len(events))
		for _, event := range events {
			if event.isPaths {
				filtered = append(filtered, event)
			}
		}
		events = filtered
	}
	return events
}

// eventSink is the UI entry point the queue delivers to once the controller
// exists: the typed shell token entry and the open-files entry.
type eventSink interface {
	HandleShellToken(surface shellbridge.Surface, token string) error
	HandleOpenFiles(paths []string)
}

// eventQueue holds events that arrive before the controller exists and drops
// everything once the window is closed. Delivery order is arrival order.
type eventQueue struct {
	mu      sync.Mutex
	sink    eventSink
	pending []shellEvent
	closed  bool
}

func newEventQueue() *eventQueue { return &eventQueue{} }

func (q *eventQueue) enqueue(event shellEvent) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	q.deliverLocked(event)
}

func (q *eventQueue) deliverLocked(event shellEvent) {
	if q.sink == nil {
		q.pending = append(q.pending, event)
		return
	}
	if event.isPaths {
		q.sink.HandleOpenFiles(append([]string(nil), event.paths...))
		return
	}
	_ = q.sink.HandleShellToken(event.surface, event.token)
}

func (q *eventQueue) attach(sink eventSink) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || q.sink != nil || sink == nil {
		return
	}
	q.sink = sink
	pending := q.pending
	q.pending = nil
	for _, event := range pending {
		q.deliverLocked(event)
	}
}

func (q *eventQueue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.pending = nil
	q.sink = nil
}

// adapterBuild is the outcome of trying the real platform adapter. When real
// is false the startup uses a fail-closed unavailable wrapper and the uninstall
// CLI fails instead of treating the installation as having no owned items.
type adapterBuild struct {
	adapter integration.Adapter
	real    bool
	reason  string
}

// adapterConfig carries the build identity and the test seams for the real
// platform constructors.
type adapterConfig struct {
	platform      string
	exePath       string
	installDir    string
	appVersion    string
	manifest      []byte
	appGroup      string
	teamID        string
	msixIdentity  string
	msixPublisher string
	msixVersion   string
	newMac        func(integrationmac.Config, integrationmac.Deps) (integration.Adapter, error)
	newWindows    func(integrationwin.SystemOptions) (integration.Adapter, error)
	parseManifest func([]byte) (integrationwin.GeneratedManifest, error)
}

func productionAdapterConfig(platform string) adapterConfig {
	exe, _ := os.Executable()
	cfg := adapterConfig{
		platform:      platform,
		exePath:       exe,
		appVersion:    appVersion,
		manifest:      shellgenerated.ShellMenuJSON(),
		appGroup:      appGroup,
		teamID:        teamID,
		msixIdentity:  msixIdentity,
		msixPublisher: msixPublisher,
		msixVersion:   msixVersion,
	}
	if platform == "windows" && exe != "" {
		cfg.installDir = filepath.Dir(exe)
	}
	return cfg
}

func (cfg adapterConfig) macConstructor() func(integrationmac.Config, integrationmac.Deps) (integration.Adapter, error) {
	if cfg.newMac != nil {
		return cfg.newMac
	}
	return func(c integrationmac.Config, d integrationmac.Deps) (integration.Adapter, error) {
		return integrationmac.New(c, d)
	}
}

func (cfg adapterConfig) windowsConstructor() func(integrationwin.SystemOptions) (integration.Adapter, error) {
	if cfg.newWindows != nil {
		return cfg.newWindows
	}
	return integrationwin.NewSystem
}

func (cfg adapterConfig) manifestParser() func([]byte) (integrationwin.GeneratedManifest, error) {
	if cfg.parseManifest != nil {
		return cfg.parseManifest
	}
	return integrationwin.ParseGeneratedManifest
}

// buildIntegrationAdapter tries the real adapter for the platform. On macOS a
// missing bundle or a failed constructor leaves the adapter unavailable; a
// missing Team ID or App Group still constructs the real (blocked) adapter so
// owned items remain observable and cleanable. On Windows the generated
// manifest and the ldflags MSIX identity must be present and valid.
func buildIntegrationAdapter(cfg adapterConfig) adapterBuild {
	switch cfg.platform {
	case "darwin":
		bundle, ok := findMacBundle(cfg.exePath)
		if !ok {
			return adapterBuild{reason: "bundleUnavailable"}
		}
		if len(cfg.manifest) == 0 {
			return adapterBuild{reason: "manifestUnavailable"}
		}
		adapter, err := cfg.macConstructor()(integrationmac.Config{
			BundlePath:     bundle,
			AppGroup:       cfg.appGroup,
			ExpectedTeamID: cfg.teamID,
			Manifest:       cfg.manifest,
		}, integrationmac.Deps{})
		if err != nil || adapter == nil {
			return adapterBuild{reason: "adapterUnavailable"}
		}
		return adapterBuild{adapter: adapter, real: true}
	case "windows":
		if len(cfg.manifest) == 0 {
			return adapterBuild{reason: "manifestUnavailable"}
		}
		manifest, err := cfg.manifestParser()(cfg.manifest)
		if err != nil {
			return adapterBuild{reason: "manifestUnavailable"}
		}
		if cfg.msixIdentity == "" || cfg.msixPublisher == "" || cfg.msixVersion == "" {
			return adapterBuild{reason: "identityUnavailable"}
		}
		installDir := cfg.installDir
		if installDir == "" && cfg.exePath != "" {
			installDir = filepath.Dir(cfg.exePath)
		}
		if installDir == "" {
			return adapterBuild{reason: "installDirUnavailable"}
		}
		adapter, err := cfg.windowsConstructor()(integrationwin.SystemOptions{
			InstallDir: installDir,
			AppVersion: cfg.appVersion,
			Manifest:   manifest,
			Package: integrationwin.PackageConfig{
				IdentityName: cfg.msixIdentity,
				Publisher:    cfg.msixPublisher,
				Version:      cfg.msixVersion,
			},
		})
		if err != nil || adapter == nil {
			return adapterBuild{reason: "adapterUnavailable"}
		}
		return adapterBuild{adapter: adapter, real: true}
	default:
		return adapterBuild{reason: "unsupportedPlatform"}
	}
}

// findMacBundle walks up from the executable to its enclosing .app bundle.
func findMacBundle(exe string) (string, bool) {
	if exe == "" || !filepath.IsAbs(exe) {
		return "", false
	}
	dir := filepath.Dir(exe)
	for {
		if strings.HasSuffix(dir, ".app") {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// unavailableAdapter is the fail-closed wrapper used when the real adapter
// could not be constructed. The core only accepts Blocked on a supported
// component, so unavailability is reported as Supported=false with a fixed
// reason note; it never reports off or applied and never writes anything.
type unavailableAdapter struct {
	platform string
	reason   integration.Reason
}

func newUnavailableAdapter(platform, code string) integration.Adapter {
	name := "unsupported"
	switch platform {
	case "darwin":
		name = integrationmac.Platform
	case "windows":
		name = integrationwin.PlatformName
	}
	if code == "" {
		code = "adapterUnavailable"
	}
	return unavailableAdapter{
		platform: name,
		reason: integration.Reason{
			Code:    code,
			Message: "platform integration is unavailable in this build; no system change is made",
		},
	}
}

func (u unavailableAdapter) Info(ctx context.Context) (integration.PlatformInfo, error) {
	if err := ctx.Err(); err != nil {
		return integration.PlatformInfo{}, err
	}
	component := integration.ComponentInfo{
		Supported: false,
		Mode:      "unavailable",
		Notes:     []integration.Reason{u.reason},
	}
	return integration.PlatformInfo{
		Platform:        u.platform,
		ManifestVersion: unavailableManifestName,
		OpenWith:        component,
		ContextMenu:     component,
	}, nil
}

func (u unavailableAdapter) Inspect(ctx context.Context) (integration.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return integration.Snapshot{}, err
	}
	return integration.Snapshot{}, nil
}

func (u unavailableAdapter) Compile(ctx context.Context, _ integration.Desired) ([]integration.Item, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, nil
}

func (u unavailableAdapter) Mutate(ctx context.Context, _ integration.Mutation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return errIntegrationUnavailable
}

// newIntegrationForStartup always returns a facade: an unavailable adapter
// still yields an Inspectable facade that reports unsupported, never off.
func newIntegrationForStartup(platform string, cfg adapterConfig, stateDir, version string) (*app.Integration, error) {
	cfg.platform = platform
	build := buildIntegrationAdapter(cfg)
	adapter := build.adapter
	if !build.real {
		adapter = newUnavailableAdapter(platform, build.reason)
	}
	return app.NewIntegration(adapter, app.IntegrationOptions{StateDir: stateDir, AppVersion: version})
}

// integrationCleanupFacade is the subset of app.Integration the uninstall CLI
// uses. Tests inject a fake so no adapter or OS command runs.
type integrationCleanupFacade interface {
	PlanCleanup(context.Context) (integration.Plan, error)
	Cleanup(context.Context, integration.Plan, integration.Confirmation) (integration.Result, error)
	PlanRegistrationCleanup(context.Context) (app.RegistrationCleanupPlan, error)
	RemoveOwnedRegistration(context.Context, app.RegistrationCleanupPlan, integration.Confirmation) (app.RegistrationCleanupResult, error)
}

// newIntegrationForUninstall constructs the same real adapter as normal
// startup. It reports real=false when no real adapter exists so the CLI fails
// instead of interpreting an unavailable adapter as having nothing to clean.
func newIntegrationForUninstall(platform string, cfg adapterConfig, stateDir, version string) (integrationCleanupFacade, bool, error) {
	cfg.platform = platform
	build := buildIntegrationAdapter(cfg)
	if !build.real {
		return nil, false, nil
	}
	integ, err := app.NewIntegration(build.adapter, app.IntegrationOptions{StateDir: stateDir, AppVersion: version})
	if err != nil {
		return nil, true, err
	}
	return integ, true, nil
}

// uninstallDeps is the uninstall CLI's test seam.
type uninstallDeps struct {
	platform        string
	stateDir        string
	facade          integrationCleanupFacade
	stdout          io.Writer
	stderr          io.Writer
	stateFileExists func(string) (bool, error)
}

func integrationStateFileExists(stateDir string) (bool, error) {
	_, err := os.Stat(filepath.Join(stateDir, integrationStateFileName))
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

// runUninstallIntegration is the explicit uninstall cleanup: core PlanCleanup
// with a fixed digest summary, explicit digest-bound Cleanup, then on macOS
// the separate digest-bound registration cleanup. It exits 0 only when the
// core cleanup completed and either no ownership log exists or the registration
// cleanup completed. Errors print fixed diagnostics without token, path, or
// password.
func runUninstallIntegration(ctx context.Context, deps uninstallDeps) int {
	if ctx == nil {
		ctx = context.Background()
	}
	if deps.stdout == nil {
		deps.stdout = io.Discard
	}
	if deps.stderr == nil {
		deps.stderr = io.Discard
	}
	if deps.stateFileExists == nil {
		deps.stateFileExists = integrationStateFileExists
	}
	if deps.facade == nil {
		fmt.Fprintln(deps.stderr, uninstallAdapterUnavailable)
		return 1
	}
	if deps.stateDir == "" {
		fmt.Fprintln(deps.stderr, uninstallStateUnavailable)
		return 1
	}
	plan, err := deps.facade.PlanCleanup(ctx)
	if err != nil {
		fmt.Fprintln(deps.stderr, uninstallPlanFailed)
		return 1
	}
	fmt.Fprintf(deps.stdout, "mygozip: integration cleanup plan: %d step(s), %d warning(s), %d blocker(s), digest %s\n", len(plan.Steps), len(plan.Warnings), len(plan.Blockers), plan.Digest)
	result, err := deps.facade.Cleanup(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
	if err != nil {
		fmt.Fprintln(deps.stderr, uninstallCleanupFailed)
		return 1
	}
	if !result.Complete {
		fmt.Fprintln(deps.stderr, uninstallCleanupIncomplete)
		return 1
	}
	fmt.Fprintf(deps.stdout, "mygozip: integration cleanup complete: %d step(s)\n", len(result.Steps))
	if deps.platform != "darwin" {
		return 0
	}
	exists, err := deps.stateFileExists(deps.stateDir)
	if err != nil {
		fmt.Fprintln(deps.stderr, uninstallStateCheckFailed)
		return 1
	}
	if !exists {
		fmt.Fprintln(deps.stdout, "mygozip: registration cleanup: no owned registration")
		return 0
	}
	registrationPlan, err := deps.facade.PlanRegistrationCleanup(ctx)
	if err != nil {
		fmt.Fprintln(deps.stderr, uninstallRegistrationPlanFailed)
		return 1
	}
	fmt.Fprintf(deps.stdout, "mygozip: registration cleanup plan: %d step(s), %d warning(s), digest %s\n", len(registrationPlan.Steps), len(registrationPlan.Warnings), registrationPlan.Digest)
	registrationResult, err := deps.facade.RemoveOwnedRegistration(ctx, registrationPlan, integration.Confirmation{Explicit: true, PlanDigest: registrationPlan.Digest})
	if err != nil {
		fmt.Fprintln(deps.stderr, uninstallRegistrationCleanupFailed)
		return 1
	}
	if !registrationResult.Complete {
		fmt.Fprintln(deps.stderr, uninstallRegistrationIncomplete)
		return 1
	}
	fmt.Fprintln(deps.stdout, "mygozip: registration cleanup complete")
	return 0
}

// runUninstall builds the same real adapter as normal startup and runs the
// explicit cleanup. A missing or unavailable adapter fails non-zero.
func runUninstall(platform string, cfg adapterConfig, stateDir string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if stateDir == "" {
		fmt.Fprintln(stderr, uninstallStateUnavailable)
		return 1
	}
	facade, real, err := newIntegrationForUninstall(platform, cfg, stateDir, appVersion)
	if err != nil {
		fmt.Fprintln(stderr, uninstallStateUnavailable)
		return 1
	}
	if !real || facade == nil {
		fmt.Fprintln(stderr, uninstallAdapterUnavailable)
		return 1
	}
	return runUninstallIntegration(context.Background(), uninstallDeps{
		platform:        platform,
		stateDir:        stateDir,
		facade:          facade,
		stdout:          stdout,
		stderr:          stderr,
		stateFileExists: integrationStateFileExists,
	})
}

func defaultUninstall(in uninstallInput) int {
	return runUninstall(in.platform, productionAdapterConfig(in.platform), in.stateDir, in.stdout, in.stderr)
}
