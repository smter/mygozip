package appui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/settings"
	"mygozip/internal/shellbridge"
	"mygozip/internal/task"
)

// Options configures the native UI controller.
type Options struct {
	// Service is the application composition root; the UI reaches the engine,
	// tasks, settings, platform actions and the command registry only through
	// it, plus the read-only Inspect wrapper it exposes for archive listings.
	Service *app.Service
	// Version and BuildType describe the running build for About and
	// diagnostics. Development builds must not be presented as signed releases.
	Version   string
	BuildType string // "development" or "release"
	Platform  string // display name, e.g. "macOS"
	OS, Arch  string
	// InitialPaths are filesystem paths passed at launch or by the OS. Archive
	// files open in the window; folders navigate; other files select their row
	// in the parent folder.
	InitialPaths []string
	// PickOpen and PickSave default to the native MyGo dialogs; tests inject
	// fakes so no OS panel is needed. PickOpen resolves to an empty slice when
	// the user cancels.
	PickOpen func(mygo.OpenDialogOptions) ([]string, error)
	PickSave func(mygo.SaveDialogOptions) (string, error)
	// Quit defaults to mygo.App.Quit; tests inject a recorder.
	Quit func()
	// Integration is the optional typed platform integration facade. Nil means
	// this build has no configured adapter: the settings page shows the
	// unconfigured reason and offers no apply/cleanup path.
	Integration *app.Integration
	// TrustedPolicy optionally supplies the live trusted shell policy
	// projection for legacy-only shell commands. When nil, the UI tries the
	// Integration facade's read-only getter; if neither is available the
	// legacy-only commands are refused (fail closed).
	TrustedPolicy trustedPolicyFunc
}

// Controller owns the single main window's native UI state. All state changes
// run on the UI thread; slow I/O runs in goroutines and posts back.
type Controller struct {
	svc  *app.Service
	opts Options
	ui   *ui.Context
	win  *mygo.Window

	lang        *ui.Signal[string]
	settingsRev *ui.Signal[int]

	panes  [2]*Pane
	active *ui.Signal[int]
	dual   *ui.Signal[bool]

	sidebarSel     *ui.Signal[string]
	showSidebar    *ui.Signal[bool]
	showTree       *ui.Signal[bool]
	showTaskCenter *ui.Signal[bool]
	showStatusBar  *ui.Signal[bool]
	showTasksBar   *ui.Signal[bool] // archive toolbar
	showStdBar     *ui.Signal[bool] // standard toolbar
	largeButtons   *ui.Signal[bool]
	buttonText     *ui.Signal[bool]
	taskOpen       *ui.Signal[bool]

	tasks       *ui.Signal[[]app.TaskView]
	taskSub     *app.Subscription
	taskMetaRev *ui.Signal[int]
	shareMu     sync.Mutex
	shares      map[string]shareState
	encMu       sync.Mutex
	encrypted   map[string]bool
	openAfterMu sync.Mutex
	openAfter   map[string]string

	// batchPw holds a password the user explicitly chose to reuse inside the
	// current batch only. It is memory-only, never persisted, and wiped when the
	// batch finishes or the controller closes.
	batchPwMu sync.Mutex
	batchPw   map[task.BatchID][]byte

	// archives caches listings opened in this session. It is memory-only and
	// never written anywhere.
	archives map[string]*cachedArchive

	alert *ui.Signal[alertState]

	// Dialog open signals and their transient forms.
	createOpen   *ui.Signal[bool]
	create       *createForm
	extractOpen  *ui.Signal[bool]
	extract      *extractForm
	settingsOpen *ui.Signal[bool]
	settings     *settingsForm
	aboutOpen    *ui.Signal[bool]
	featuresOpen *ui.Signal[bool]
	featureData  *featureData
	infoOpen     *ui.Signal[bool]
	infoData     *archiveInfo
	historyOpen  *ui.Signal[bool]
	historyItems *ui.Signal[[]historyView]
	patternOpen  *ui.Signal[bool]
	pattern      *patternForm
	// hashUI is this window's private hash/checksum dialog state. It is
	// created and used on the UI thread and dropped by Close, so no closed
	// window leaves dialog forms or signals reachable.
	hashUI *hashState
	// benchmarkUI is this window's private benchmark dialog state. It is
	// created and used on the UI thread and dropped by Close, so no closed
	// window leaves benchmark forms or signals reachable.
	benchmarkUI  *benchmarkState
	passwordOpen *ui.Signal[bool]
	password     *passwordForm
	quitOpen     *ui.Signal[bool]
	quitActive   int

	started        bool
	startScheduled bool
	closed         bool
	// closedFlag mirrors closed for reads from other goroutines (post is
	// called by load/probe/subscription goroutines while Close runs on the UI
	// thread); it keeps the race detector clean.
	closedFlag   atomic.Bool
	approvedQuit bool
	pendingOpen  []string
	// pendingShell holds decoded shell requests that arrived before the first
	// frame (for example from OnOpenURL or a second-instance argv). They are
	// delivered in arrival order after startWork; a closed controller drops
	// them without touching the window.
	shellMu      sync.Mutex
	pendingShell []shellbridge.Request
	// trustedPolicy is an optional trusted policy reader injected by tests or
	// the composition root; Options.Integration can also implement the narrow
	// reader interface.
	trustedPolicy trustedPolicyFunc
	nextBat       int
	nextTok       int

	// Auto Refresh state (view.autoRefresh), all touched on the UI thread.
	// autoRefresh drives the menu check and whether auto refresh runs; the
	// rest is the poll loop: a UI timer (autoTimer), its generation (autoRun),
	// the probe context, and one in-flight probe at a time. See auto_refresh.go.
	autoRefresh *ui.Signal[bool]
	autoStarted bool
	autoRun     int
	autoBusy    bool
	autoKick    bool
	autoForce   bool
	autoTimer   func()
	autoCtx     context.Context
	autoCancel  context.CancelFunc
	autoWG      sync.WaitGroup
	autoSeen    map[string]bool
	// autoInterval overrides the poll period; zero uses autoRefreshInterval.
	// Tests set it to a long value when they want the timer not to fire, or to
	// shorten it when they drive the poll explicitly.
	autoInterval time.Duration

	inspect func(ctx context.Context, ref archive.ArchiveRef, opts archive.InspectOptions, creds ...*app.BatchCredential) (archive.ArchiveListing, error)

	menuMu sync.Mutex
	menu   *mygo.Menu

	// onMenuInstall is called after the native menu is rebuilt; tests attach a
	// recorder without a real window.
	onMenuInstall func(entries []menuEntry)
}

type cachedArchive struct {
	format  archive.Format
	listing archive.ArchiveListing
	// fp is the archive file's metadata fingerprint when the listing was read;
	// a cache entry is only served while the file still matches it.
	fp string
}

type alertState struct {
	Key    string
	Text   string
	Detail string
}

// New builds the controller, wires defaults and prepares the initial panel
// locations without touching the filesystem yet.
func New(opts Options) (*Controller, error) {
	if opts.Service == nil {
		return nil, fmt.Errorf("appui: an app service is required")
	}
	if opts.PickOpen == nil {
		opts.PickOpen = mygo.Dialog.Open
	}
	if opts.PickSave == nil {
		opts.PickSave = mygo.Dialog.Save
	}
	if opts.Quit == nil {
		opts.Quit = mygo.App.Quit
	}
	if opts.Version == "" {
		opts.Version = "0.1.0"
	}
	if opts.BuildType == "" {
		opts.BuildType = "development"
	}
	if opts.Platform == "" {
		switch runtime.GOOS {
		case "darwin":
			opts.Platform = "macOS"
		case "windows":
			opts.Platform = "Windows"
		default:
			opts.Platform = runtime.GOOS
		}
	}
	if opts.OS == "" {
		opts.OS = runtime.GOOS
	}
	if opts.Arch == "" {
		opts.Arch = runtime.GOARCH
	}
	c := &Controller{
		svc:  opts.Service,
		opts: opts,
		// isMac drives key names in displayed hints; native menus use CmdOrCtrl
		// accelerators that MyGo maps per platform.
		lang:           ui.NewSignal(defaultLanguage(opts.Service.Settings().Language)),
		settingsRev:    ui.NewSignal(0),
		active:         ui.NewSignal(0),
		dual:           ui.NewSignal(false),
		sidebarSel:     ui.NewSignal(""),
		showSidebar:    ui.NewSignal(true),
		showTree:       ui.NewSignal(true),
		showStatusBar:  ui.NewSignal(true),
		showTaskCenter: ui.NewSignal(true),
		showTasksBar:   ui.NewSignal(true),
		showStdBar:     ui.NewSignal(true),
		largeButtons:   ui.NewSignal(false),
		buttonText:     ui.NewSignal(true),
		taskOpen:       ui.NewSignal(false),
		tasks:          ui.NewSignalFunc[[]app.TaskView](nil, nil),
		taskMetaRev:    ui.NewSignal(0),
		shares:         make(map[string]shareState),
		encrypted:      make(map[string]bool),
		openAfter:      make(map[string]string),
		batchPw:        make(map[task.BatchID][]byte),
		archives:       make(map[string]*cachedArchive),
		alert:          ui.NewSignal(alertState{}),
		createOpen:     ui.NewSignal(false),
		extractOpen:    ui.NewSignal(false),
		settingsOpen:   ui.NewSignal(false),
		aboutOpen:      ui.NewSignal(false),
		featuresOpen:   ui.NewSignal(false),
		infoOpen:       ui.NewSignal(false),
		historyOpen:    ui.NewSignal(false),
		historyItems:   ui.NewSignalFunc[[]historyView](nil, nil),
		patternOpen:    ui.NewSignal(false),
		passwordOpen:   ui.NewSignal(false),
		quitOpen:       ui.NewSignal(false),
		autoRefresh:    ui.NewSignal(true),
		autoSeen:       make(map[string]bool),
	}
	c.inspect = c.svc.Inspect

	startDir := initialDir()
	for i := range c.panes {
		loc := fsLocation(startDir)
		c.panes[i] = newPane(c, i, loc)
	}
	c.applyInitialPaths(opts.InitialPaths)
	c.sidebarSel.Set(c.sidebarIDFor(c.panes[0].snap.Peek().Loc))
	return c, nil
}

func initialDir() string {
	if home, err := mygo.App.Path(mygo.PathHome); err == nil && home != "" {
		if abs, aerr := filepath.Abs(home); aerr == nil {
			return abs
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home
	}
	return string(filepath.Separator)
}

func defaultLanguage(pref settings.Language) string {
	switch pref {
	case settings.LanguageChinese:
		return langZh
	case settings.LanguageEnglish:
		return langEn
	}
	if strings.HasPrefix(strings.ToLower(mygo.App.Locale()), "zh") {
		return langZh
	}
	return langEn
}

// applyInitialPaths points panel A at the first launch path: an archive opens,
// a folder navigates, a regular file selects its row in the parent folder.
func (c *Controller) applyInitialPaths(paths []string) {
	if len(paths) == 0 {
		return
	}
	first := paths[0]
	if abs, err := filepath.Abs(first); err == nil {
		first = abs
	}
	info, err := os.Stat(first)
	if err != nil {
		return
	}
	p := c.panes[0]
	switch {
	case info.IsDir():
		p.resetLocation(fsLocation(first), "")
	default:
		if _, ok := archiveFormatForName(first); ok {
			p.resetLocation(archiveLocation(first, "", "", archiveBaseName(first)), first)
			return
		}
		p.resetLocation(fsLocation(filepath.Dir(first)), first)
	}
}

// View returns the window's view function. The view runs once per window; the
// controller is single-window.
func (c *Controller) View() func() {
	return func() {
		c.ui = ui.Current()
		c.ui.SetThemes(appLightTheme, appDarkTheme)
		c.mainView()
		// The first frame only reads state. Starting tasks and initial loads
		// happens on the next main-loop turn, where writes are allowed.
		if !c.startScheduled {
			c.startScheduled = true
			c.ui.Post(c.startWork)
		}
	}
}

// AttachWindow binds the real window: it receives the share sheet injection
// and the platform menu, and refreshes the menu once the window exists.
func (c *Controller) AttachWindow(win *mygo.Window) {
	c.win = win
	if win != nil {
		c.svc.SetWindow(win)
	}
	c.installMenu()
}

// SetLanguage switches every UI string and persists the non-sensitive choice.
// The current language is already reflected by the signal handlers.
func (c *Controller) SetLanguage(lang string) {
	if lang != langZh && lang != langEn {
		return
	}
	if c.lang.Peek() == lang {
		return
	}
	c.lang.Set(lang)
	next := c.svc.Settings()
	switch lang {
	case langZh:
		next.Language = settings.LanguageChinese
	default:
		next.Language = settings.LanguageEnglish
	}
	if err := c.svc.SaveSettings(next); err == nil {
		c.bumpSettings()
	}
}

func (c *Controller) bumpSettings() { c.settingsRev.Set(c.settingsRev.Peek() + 1) }

func (c *Controller) isZh() bool { return c.lang.Peek() == langZh }

// startWork launches the first loads and the task subscription. It runs once,
// on the main loop after the first frame, because it writes signals.
func (c *Controller) startWork() {
	if c.started || c.closed {
		return
	}
	c.shellMu.Lock()
	c.started = true
	shellPending := c.pendingShell
	c.pendingShell = nil
	c.shellMu.Unlock()
	c.subscribeTasks()
	for _, p := range c.panes {
		snap := p.snap.Peek()
		if snap.Loading && !snap.Loaded {
			c.beginLoad(p, snap.Loc, loadPush)
		}
	}
	// Auto Refresh is on by default; start its poll loop once the first loads
	// are under way, on the UI thread where the timer may be armed.
	if c.autoRefresh.Peek() {
		c.startAutoRefresh(false)
	}
	pending := c.pendingOpen
	c.pendingOpen = nil
	if len(pending) > 0 {
		c.openPaths(pending)
	}
	for _, req := range shellPending {
		c.handleShellRequest(req)
	}
}

func (c *Controller) subscribeTasks() {
	c.refreshTasks()
	sub := c.svc.Subscribe()
	c.taskSub = sub
	go func() {
		for ev := range sub.Events() {
			ev := ev
			c.post(func() { c.handleTaskEvent(ev) })
		}
	}()
}

func (c *Controller) refreshTasks() {
	list := c.svc.Tasks()
	c.tasks.Set(list)
}

// handleTaskEvent refreshes the task snapshot and reacts to prompts and
// failures. It runs on the UI thread through Post.
func (c *Controller) handleTaskEvent(ev app.TaskEvent) {
	c.refreshTasks()
	list := c.tasks.Peek()
	c.applyOpenAfter(list)
	if ev.Prompt != nil {
		if pw, ok := c.lookupBatchPassword(ev.TaskID, list); ok {
			if err := c.svc.AnswerPrompt(ev.TaskID, ev.Prompt.ID, pw); err == nil {
				c.refreshTasks()
				return
			}
		}
	}
	switch ev.State {
	case task.WaitingForPassword, task.WaitingForConflict, task.Failed:
		c.taskOpen.Set(true)
	case task.Completed, task.CompletedWithFailures:
		if ev.Result != nil {
			// no automatic reveal or share: the user chooses from the task row
		}
	}
	c.pruneBatchPasswords(list)
	if !ev.Cleared && ev.State.IsTerminal() {
		// A finished task may have written into a folder or changed an open
		// archive; probe at once so the listing shows the result without a
		// manual Refresh (only while Auto Refresh is on).
		c.autoRefreshAfterTask(ev.TaskID)
	}
}

// lookupBatchPassword returns the explicitly remembered password for the
// batch of taskID, only while that batch is still active.
func (c *Controller) lookupBatchPassword(taskID string, list []app.TaskView) ([]byte, bool) {
	var batch task.BatchID
	for _, v := range list {
		if v.ID == taskID {
			batch = v.BatchID
			break
		}
	}
	if batch == "" {
		return nil, false
	}
	c.batchPwMu.Lock()
	defer c.batchPwMu.Unlock()
	pw, ok := c.batchPw[batch]
	if !ok || len(pw) == 0 {
		return nil, false
	}
	return append([]byte(nil), pw...), true
}

// setBatchPassword remembers a copy of password for one batch only.
func (c *Controller) setBatchPassword(batch task.BatchID, password []byte) {
	if batch == "" || len(password) == 0 {
		return
	}
	c.batchPwMu.Lock()
	defer c.batchPwMu.Unlock()
	if old := c.batchPw[batch]; old != nil {
		for i := range old {
			old[i] = 0
		}
	}
	c.batchPw[batch] = append([]byte(nil), password...)
}

func (c *Controller) clearBatchPasswords() {
	c.batchPwMu.Lock()
	defer c.batchPwMu.Unlock()
	for k, pw := range c.batchPw {
		for i := range pw {
			pw[i] = 0
		}
		delete(c.batchPw, k)
	}
}

// pruneBatchPasswords wipes remembered batch passwords once no active task of
// their batch remains; a batch's password never outlives the batch.
func (c *Controller) pruneBatchPasswords(list []app.TaskView) {
	active := make(map[task.BatchID]bool)
	for _, v := range list {
		if v.State.IsActive() {
			active[v.BatchID] = true
		}
	}
	c.batchPwMu.Lock()
	defer c.batchPwMu.Unlock()
	for batch, pw := range c.batchPw {
		if active[batch] {
			continue
		}
		for i := range pw {
			pw[i] = 0
		}
		delete(c.batchPw, batch)
	}
}

// Close stops the task subscription and pending loads, wipes memory-only
// passwords and marks the controller closed. It does not close the service.
func (c *Controller) Close() {
	if c.closed {
		return
	}
	c.closed = true
	c.closedFlag.Store(true)
	c.stopAutoRefresh()
	c.autoWG.Wait()
	if c.taskSub != nil {
		c.taskSub.Close()
		c.taskSub = nil
	}
	for _, p := range c.panes {
		if p != nil {
			p.cancelLoad()
		}
	}
	c.clearBatchPasswords()
	c.clearDialogPasswords()
	c.closeHashState()
	c.closeBenchmarkState()
	if c.settings != nil {
		c.closeIntegrationSettings(c.settings.Integration)
	}
}

// HandleOpenFiles opens paths delivered by an OS open-file event or the
// command line: a folder navigates, a recognized archive opens in the active
// panel, and any other file selects its row in its parent folder. Extra paths
// are reported rather than silently dropped.
func (c *Controller) HandleOpenFiles(paths []string) {
	if len(paths) == 0 {
		return
	}
	if !c.started {
		c.pendingOpen = append(c.pendingOpen, paths...)
		return
	}
	c.post(func() { c.openPaths(paths) })
}

func (c *Controller) openPaths(paths []string) {
	if c.closed || len(paths) == 0 {
		return
	}
	c.openPath(c.activePane(), paths[0])
	if len(paths) > 1 {
		c.showAlert("open.multiple", strings.Join(paths[1:], ", "))
	}
}

func (c *Controller) openPath(p *Pane, path string) {
	if path == "" {
		return
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		c.showAlert("err.invalidPath", path)
		return
	}
	info, err := os.Stat(abs)
	if err != nil {
		c.showAlert("err.missing", abs)
		return
	}
	c.setActive(p.idx)
	switch {
	case info.IsDir():
		c.beginLoad(p, fsLocation(abs), loadPush)
	case isArchiveName(abs):
		c.openArchive(p, abs)
	default:
		p.pendingSel = "f:" + abs
		c.beginLoad(p, fsLocation(filepath.Dir(abs)), loadPush)
	}
}

// ShouldConfirmQuit reports whether quitting now would drop active tasks and
// so needs the user's confirmation. After confirmation it lets the quit pass.
func (c *Controller) ShouldConfirmQuit() bool {
	if c.approvedQuit {
		return false
	}
	for _, v := range c.tasks.Peek() {
		if v.State.IsActive() {
			return true
		}
	}
	return false
}

// PromptQuit shows the quit confirmation from an OS close/quit event. It runs
// on the UI thread.
func (c *Controller) PromptQuit() {
	if c.closed {
		return
	}
	if c.ui == nil {
		c.requestQuit()
		return
	}
	c.post(func() { c.requestQuit() })
}

func (c *Controller) post(fn func()) {
	u := c.ui
	if u == nil || c.closedFlag.Load() {
		return
	}
	u.Post(fn)
}

func (c *Controller) toast(key string, args ...any) {
	if c.ui == nil {
		return
	}
	c.ui.Toast(c.trPeek(key, args...))
}

func (c *Controller) copyToClipboard(text string) {
	if c.ui == nil {
		return
	}
	c.ui.WriteClipboard(text)
}

// activePane returns the panel the commands act on.
func (c *Controller) activePane() *Pane {
	idx := c.active.Peek()
	if idx < 0 || idx > 1 {
		idx = 0
	}
	return c.panes[idx]
}

// setActive switches the active panel (the keyboard/commands target).
func (c *Controller) setActive(idx int) {
	if idx < 0 || idx > 1 || c.active.Peek() == idx {
		return
	}
	c.active.Set(idx)
	if p := c.panes[idx]; p != nil {
		c.sidebarSel.Set(c.sidebarIDFor(p.snap.Peek().Loc))
	}
}

// NewBatchID returns a fresh batch id for one user action: all jobs submitted
// together share it so batch credentials and share follow-ups have an exact
// boundary.
func (c *Controller) newBatchID() task.BatchID {
	c.nextBat++
	return task.BatchID(fmt.Sprintf("ui-%d", c.nextBat))
}

// commandContext builds the command resolution context from the active panel's
// selection and UI-owned state. Params and options are filled by the caller.
func (c *Controller) commandContext(p *Pane, params command.Params, opts command.Options) command.Context {
	// Reading the signals here makes resolvers used in bindings follow the
	// selection, location, tasks and bookmarks.
	tasks := c.tasks.Get()
	c.settingsRev.Get()
	snap := p.snap.Get()
	sel := p.selection()
	opts.HasVolumes = false
	opts.HasSFX = false
	// History/navigation state for the active panel.
	opts.CanGoBack = p.canBack()
	opts.CanGoForward = p.canForward()
	if _, ok := snap.Loc.up(); ok {
		opts.CanGoUp = true
	}
	opts.CanGoToRoot = snap.Loc.kind == locFS
	opts.HasHistory = p.historyLen() > 1
	opts.ListCount = len(snap.Entries)
	opts.HasActiveTask = hasActiveTask(tasks)
	opts.HasFinishedTask = hasFinishedTask(tasks)
	return command.Context{
		Selection: sel,
		Params:    params,
		Options:   opts,
		Config: command.Config{
			UpdatesEnabled:   false,
			UpdatesSupported: false,
		},
	}
}

// resolve resolves one command for the active panel, with params and extra
// options. It is safe to call from bindings: it reads the signals involved.
func (c *Controller) resolve(p *Pane, id command.ID, params command.Params, opts command.Options) (command.Invocation, error) {
	return c.svc.ResolveCommand(id, c.commandContext(p, params, opts))
}

// resolveActive resolves one command for the currently active panel.
func (c *Controller) resolveActive(id command.ID, params command.Params, opts command.Options) (command.Invocation, error) {
	return c.resolve(c.activePane(), id, params, opts)
}

func hasActiveTask(list []app.TaskView) bool {
	for _, v := range list {
		if v.State.IsActive() {
			return true
		}
	}
	return false
}

func hasFinishedTask(list []app.TaskView) bool {
	for _, v := range list {
		if v.State.IsTerminal() {
			return true
		}
	}
	return false
}

// clearDialogPasswords wipes transient password fields when dialogs close or
// the window closes. It is best effort: Go strings cannot be securely erased.
func (c *Controller) clearDialogPasswords() {
	if c.create != nil {
		c.create.wipe()
	}
	if c.extract != nil {
		c.extract.wipe()
	}
	if c.password != nil {
		c.password.wipe()
	}
}

// timeNow is replaced in tests when a deterministic clock is needed.
var timeNow = time.Now

// markOpenAfter remembers the output folder a completed extract task should
// open, since the task service records share follow-ups only. It is keyed by
// task ID and removed once used or when the task fails.
func (c *Controller) markOpenAfter(taskIDs []string, dir string) {
	if dir == "" {
		return
	}
	c.openAfterMu.Lock()
	defer c.openAfterMu.Unlock()
	for _, id := range taskIDs {
		c.openAfter[id] = dir
	}
}

func (c *Controller) applyOpenAfter(list []app.TaskView) {
	for _, v := range list {
		if !v.State.IsTerminal() {
			continue
		}
		c.openAfterMu.Lock()
		dir, ok := c.openAfter[v.ID]
		if ok {
			delete(c.openAfter, v.ID)
		}
		c.openAfterMu.Unlock()
		if !ok {
			continue
		}
		if v.State != task.Completed {
			continue
		}
		if err := c.svc.OpenExternal(dir); err != nil {
			c.showAlert("err.open", err.Error())
		}
	}
}
