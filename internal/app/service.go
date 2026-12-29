package app

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/fileops"
	"mygozip/internal/platform"
	"mygozip/internal/resourcebudget"
	"mygozip/internal/settings"
	"mygozip/internal/taskservice"
)

// Service is the UI's only entry point to the application core.
type Service struct {
	engine       archive.Engine
	platform     Platform
	registry     *command.Registry
	settings     *settings.Store
	platformName archive.Platform
	caps         archive.Capabilities
	gates        archive.StageGates
	tasks        *taskservice.Service
	files        *fileops.Service
	budget       *resourcebudget.Budget
	effective    resourcebudget.Policy
	benchmark    taskservice.BenchmarkRunner
	benchmarkRAM uint64
	benchmarkSeq atomic.Uint64

	memMu       sync.Mutex
	memSettings settings.Settings

	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

// New builds the composition root. It reads the live capability snapshot once
// and derives the command gates from it: read comes from the live readable
// formats, write gates require both a live writable capability and a verified
// gate passed in Options.Gates, and all other gates come from Options.Gates.
func New(ctx context.Context, opts Options) (*Service, error) {
	if opts.Engine == nil {
		return nil, errors.New("app: an archive engine is required")
	}
	ctx = contextOrBackground(ctx)
	if opts.Platform == nil {
		opts.Platform = platform.NewSystem()
	}
	if opts.Registry == nil {
		opts.Registry = command.DefaultRegistry()
	}
	if opts.PlatformName == "" {
		opts.PlatformName = hostPlatform()
	}
	budget, effective, err := resolveResourceBudget(opts)
	if err != nil {
		return nil, err
	}
	caps, err := opts.Engine.Capabilities(ctx)
	if err != nil {
		return nil, fmt.Errorf("app: live capabilities are unavailable: %w", err)
	}
	if err := caps.Validate(); err != nil {
		return nil, fmt.Errorf("app: engine capabilities are invalid: %w", err)
	}
	svc := &Service{
		engine:       opts.Engine,
		platform:     opts.Platform,
		registry:     opts.Registry,
		settings:     opts.Settings,
		platformName: opts.PlatformName,
		caps:         copyCapabilities(caps),
		budget:       budget,
		effective:    effective,
	}
	if opts.Settings == nil {
		svc.memSettings = settings.Default()
	}
	svc.benchmarkRAM = opts.BenchmarkRAMBytes
	benchmarkRunner, _ := opts.Engine.(taskservice.BenchmarkRunner)
	svc.benchmark = benchmarkRunner
	svc.gates = effectiveGates(opts.Gates, caps)
	// File management shares one fileops service between planning and task
	// execution. Its only OS bridge is the injected platform Trash adapter:
	// a refusal or an adapter that reports success without removing the source
	// stays a fileops.ErrTrashFailed and never becomes a permanent delete.
	svc.files = fileops.New(fileops.Config{Trash: fileops.TrashFunc(svc.trashForFileOps)})
	tasks, terr := taskservice.New(taskservice.Options{
		Engine:    opts.Engine,
		Registry:  opts.Registry,
		Share:     svc.shareFollowUp,
		FileOps:   svc.files,
		Budget:    budget,
		Benchmark: benchmarkRunner,
	})
	if terr != nil {
		return nil, fmt.Errorf("app: %w", terr)
	}
	svc.tasks = tasks
	return svc, nil
}

// runPolicyProvider is implemented by an engine that exposes the fixed policy
// snapshot chosen when it was opened (the production enginehost.Engine does).
// The app uses it only to verify that the engine and shared budget agree.
type runPolicyProvider interface {
	RunPolicy() resourcebudget.Policy
}

// resolveResourceBudget selects the app's effective resource policy and
// shared budget. An explicit Budget is validated and must match the engine's
// fixed RunPolicy when the engine exposes one; otherwise the app creates a
// non-nil budget from the engine's fixed policy or the Auto defaults. It never
// changes an engine policy or a budget policy after creation.
func resolveResourceBudget(opts Options) (*resourcebudget.Budget, resourcebudget.Policy, error) {
	provider, hasProvider := opts.Engine.(runPolicyProvider)
	if opts.Budget != nil {
		policy := opts.Budget.Policy()
		if err := policy.Validate(); err != nil {
			return nil, resourcebudget.Policy{}, fmt.Errorf("app: the shared resource budget policy is invalid: %w", err)
		}
		if hasProvider && provider.RunPolicy() != policy {
			return nil, resourcebudget.Policy{}, errors.New("app: the engine's fixed run policy does not match the shared resource budget policy")
		}
		return opts.Budget, policy, nil
	}
	policy := resourcebudget.DefaultPolicy()
	if hasProvider {
		policy = provider.RunPolicy()
	}
	budget, err := resourcebudget.NewBudget(policy)
	if err != nil {
		return nil, resourcebudget.Policy{}, fmt.Errorf("app: the effective resource budget policy is invalid: %w", err)
	}
	return budget, policy, nil
}

func hostPlatform() archive.Platform {
	switch runtime.GOOS {
	case "darwin":
		return archive.PlatformMacOS
	case "windows":
		return archive.PlatformWindows
	default:
		return ""
	}
}

// effectiveGates intersects the caller's independently verified gates with the
// live capability snapshot. A write gate is never enabled by configuration
// alone: GateCreate and GateNativeExtension also need the engine to publish a
// writable format. GateExtractSafe needs the live safe-extraction capability
// projected by the engine plus a verified gate, and is independent of
// GateCreate; the command catalog still checks the selected format is readable.
// Read is true only when the live snapshot exposes a readable format.
func effectiveGates(passed archive.StageGates, caps archive.Capabilities) archive.StageGates {
	gates := make(archive.StageGates, len(passed)+4)
	for gate, verified := range passed {
		gates[gate] = verified
	}
	readable, writable, extensionWritable := false, false, false
	for _, fc := range caps.Formats {
		if fc.Read {
			readable = true
		}
		if fc.Write {
			writable = true
			if profile, ok := archive.DefaultCatalog().FormatProfile(fc.Format); ok && profile.Group == archive.FormatGroupExtension {
				extensionWritable = true
			}
		}
	}
	gates[archive.GateRead] = readable
	gates[archive.GateCreate] = writable && passed[archive.GateCreate]
	gates[archive.GateNativeExtension] = extensionWritable && passed[archive.GateNativeExtension]
	gates[archive.GateExtractSafe] = caps.SupportsSafeExtract && passed[archive.GateExtractSafe]
	return gates
}

func copyCapabilities(c archive.Capabilities) archive.Capabilities {
	out := c
	out.Formats = make([]archive.FormatCapability, len(c.Formats))
	for i, fc := range c.Formats {
		fc.WriteCodecs = append([]archive.Codec(nil), fc.WriteCodecs...)
		fc.WriteEncryption = append([]archive.EncryptionSupport(nil), fc.WriteEncryption...)
		out.Formats[i] = fc
	}
	out.Hashers = append([]archive.RuntimeHasher(nil), c.Hashers...)
	return out
}

// Capabilities returns a copy of the live capability snapshot the service
// resolved its commands against. A capability absent from it is not available.
func (s *Service) Capabilities() archive.Capabilities {
	return copyCapabilities(s.caps)
}

// ResolveCommand resolves one command id against the catalog, the live
// capability snapshot, the verified gates, the service's live task and
// bookmark state, and the caller's current selection, params, options and
// config. Platform, Gates and Capabilities in ctx are always replaced by the
// live service values; the caller supplies only UI-owned state and the current
// selection type (filesystem vs archive).
func (s *Service) ResolveCommand(id command.ID, ctx command.Context) (command.Invocation, error) {
	ctx.Platform = s.platformName
	ctx.Gates = s.gates
	ctx.Capabilities = &s.caps
	if id == command.IDBookmarkOpen && ctx.Params.BookmarkPath == "" {
		bookmarks := s.currentSettings().Bookmarks
		if ctx.Params.Slot >= 0 && ctx.Params.Slot < len(bookmarks) && bookmarks[ctx.Params.Slot] != "" {
			ctx.Options.BookmarkSlotFilled = true
		}
	}
	active, finished := 0, 0
	for _, view := range s.tasks.Tasks() {
		switch {
		case view.State.IsActive():
			active++
		case view.State.IsTerminal():
			finished++
		}
	}
	ctx.Options.HasActiveTask = active > 0
	ctx.Options.HasFinishedTask = finished > 0
	ctx.Options.BenchmarkSupported = s.BenchmarkSupported()
	return s.registry.Resolve(id, ctx)
}

// Plan resolves one request against the live engine without writing files. It
// never re-plans in Submit. A request never carries a password. Pass one
// explicit source-role batch credential only when the old archive needs a
// password to read or inspect; without one the engine fails with its stable
// PasswordRequired error, and no empty password is guessed. A new-role
// credential is refused here: Plan only reads the old archive.
func (s *Service) Plan(ctx context.Context, req archive.Request, credentials ...*BatchCredential) (archive.OperationPlan, error) {
	if s.closed.Load() {
		return archive.OperationPlan{}, ErrClosed
	}
	if len(credentials) > 1 {
		return archive.OperationPlan{}, fmt.Errorf("%w: %v", ErrInvalidIntent, errTwoCredentials)
	}
	ctx = contextOrBackground(ctx)
	if len(credentials) == 1 && credentials[0] != nil {
		if credentials[0].IsDestroyed() {
			return archive.OperationPlan{}, ErrCredentialDestroyed
		}
		if credentials[0].Role() != CredentialRoleSource {
			return archive.OperationPlan{}, fmt.Errorf("%w: Plan reads the old archive and accepts only a source-role credential", ErrInvalidIntent)
		}
		ctx = enginehost.WithPrompter(ctx, credentials[0])
	}
	return s.engine.Plan(ctx, req)
}

// Submit queues one confirmed job. The plan must already be valid and belong
// to this engine's snapshot and build; Submit never re-plans. Exactly one
// optional SubmitOptions may be given to opt into batch password reuse.
func (s *Service) Submit(intent JobIntent, opts ...SubmitOptions) (TaskView, error) {
	if s.closed.Load() {
		return TaskView{}, ErrClosed
	}
	if len(opts) > 1 {
		return TaskView{}, fmt.Errorf("%w: at most one submit options value is allowed", ErrInvalidIntent)
	}
	if err := s.confirmPlan(intent); err != nil {
		return TaskView{}, err
	}
	submitOpts := SubmitOptions{}
	if len(opts) == 1 {
		submitOpts = opts[0]
	}
	return s.tasks.Submit(intent, submitOpts)
}

// SubmitBatch registers every confirmed job of one user action atomically.
// Every plan is checked against this engine snapshot and build before anything
// is queued, and no job can finish before its siblings are known: the batch
// boundary is exact, so a batch share follow-up runs once with all completed
// artifacts and an explicit batch credential lives until the last task ends.
// Use it for multi-job actions (batch extract/test, *.andShare, batch reuse).
func (s *Service) SubmitBatch(intents []JobIntent, opts ...SubmitOptions) ([]TaskView, error) {
	if s.closed.Load() {
		return nil, ErrClosed
	}
	if len(opts) > 1 {
		return nil, fmt.Errorf("%w: at most one submit options value is allowed", ErrInvalidIntent)
	}
	for i := range intents {
		if err := s.confirmPlan(intents[i]); err != nil {
			return nil, fmt.Errorf("job %d: %w", i, err)
		}
	}
	submitOpts := SubmitOptions{}
	if len(opts) == 1 {
		submitOpts = opts[0]
	}
	return s.tasks.SubmitBatch(intents, submitOpts)
}

// confirmPlan checks that a plan is a valid confirmed plan of this engine.
func (s *Service) confirmPlan(intent JobIntent) error {
	if err := intent.Plan.Validate(); err != nil {
		return fmt.Errorf("%w: plan: %v", ErrInvalidIntent, err)
	}
	if intent.Plan.SnapshotID != s.caps.SnapshotID || intent.Plan.Build != s.caps.Build {
		return fmt.Errorf("%w: the plan was not made against this engine snapshot and build; re-plan before submitting", ErrInvalidIntent)
	}
	return nil
}

// Cancel requests cancellation of one task; see taskservice.Cancel.
func (s *Service) Cancel(taskID string) error {
	if s.closed.Load() {
		return ErrClosed
	}
	return s.tasks.Cancel(taskID)
}

// CancelAll requests cancellation of every active task.
func (s *Service) CancelAll() error {
	if s.closed.Load() {
		return ErrClosed
	}
	return s.tasks.CancelAll()
}

// Tasks returns a snapshot of every task in submission order.
func (s *Service) Tasks() []TaskView { return s.tasks.Tasks() }

// ClearFinished removes terminal task records of finished batches whose
// follow-up is settled. It never touches artifacts.
func (s *Service) ClearFinished() int {
	if s.closed.Load() {
		return 0
	}
	return s.tasks.ClearFinished()
}

// Subscribe returns a live task event stream that cannot be stalled by a slow
// reader. The caller must Close it when done.
func (s *Service) Subscribe() *Subscription { return s.tasks.Subscribe() }

// AnswerPrompt answers a pending password prompt with a fresh opaque Secret
// copy. The password never enters a task record, plan, settings or log.
func (s *Service) AnswerPrompt(taskID string, promptID uint64, password []byte) error {
	if s.closed.Load() {
		return ErrClosed
	}
	return s.tasks.AnswerPrompt(taskID, promptID, password)
}

// Share presents existing successful artifacts in one system share call. The
// files are validated at the platform boundary (clean absolute, existing
// regular files); an empty, missing, duplicate or non-regular list never
// reaches the share sheet. A nil return means only that the sheet was shown,
// not that the user sent or completed anything, and the artifacts stay where
// they are. There is no mail, MAPI, SMTP or account channel.
func (s *Service) Share(files []string, title string) error {
	if s.closed.Load() {
		return ErrClosed
	}
	shareFiles, err := platform.NewShareFiles(files)
	if err != nil {
		return err
	}
	return s.platform.Share(shareFiles, title)
}

func (s *Service) shareFollowUp(files []string, title string) error {
	return s.Share(files, title)
}

func (s *Service) performPathAction(path string, action func(string) error) error {
	if s.closed.Load() {
		return ErrClosed
	}
	abs, err := platform.CheckPath(path)
	if err != nil {
		return err
	}
	return action(abs)
}

// Reveal asks the OS file manager to select path. Callers invoke it only for
// an explicit user action, never automatically from task completion.
func (s *Service) Reveal(path string) error {
	return s.performPathAction(path, s.platform.Reveal)
}

// Trash moves path to the OS trash/recycle bin. Callers invoke it only for an
// explicit, confirmed user action. It never falls back to permanent deletion.
func (s *Service) Trash(path string) error {
	return s.performPathAction(path, s.platform.Trash)
}

// OpenExternal opens path with the OS default application. Callers invoke it
// only for an explicit user action; no shell command string is built.
func (s *Service) OpenExternal(path string) error {
	return s.performPathAction(path, s.platform.OpenExternal)
}

// SetWindow injects the MyGo window that presents the system share sheet. It
// forwards to the production platform adapter; a custom platform without a
// share window ignores it. Passing nil makes sharing unavailable again.
func (s *Service) SetWindow(window *mygo.Window) {
	if setter, ok := s.platform.(windowSetter); ok {
		setter.SetWindow(window)
	}
}

// Settings returns a deep copy of the non-password settings and bookmarks.
func (s *Service) Settings() settings.Settings { return s.currentSettings() }

// ResourceStatus reports the persisted resource configuration beside the
// fixed effective policy and current ledger usage of this process. Saving a
// new configuration never changes Effective, Usage or the engine; it only
// makes RestartRequired true when the valid saved policy differs. Safe for
// concurrent use: it reads the settings store and budget under their own locks
// without taking the task-service mutex.
func (s *Service) ResourceStatus() ResourceStatus {
	configured := s.currentSettings().Resources
	status := ResourceStatus{Configured: configured, Effective: s.effective}
	if s.budget != nil {
		status.Usage = s.budget.Usage()
	}
	policy, err := configured.Policy()
	if err != nil {
		status.ConfiguredInvalid = true
		return status
	}
	status.ConfiguredPolicy = policy
	status.RestartRequired = policy != s.effective
	return status
}

// SaveSettings validates and persists the complete non-password settings
// document. A rejected or failed save leaves the previous settings in effect.
// Resource settings are persisted only: the running engine keeps its fixed
// RunPolicy, the shared budget keeps its startup policy and no engine reopen
// or live policy setter happens here. ResourceStatus reports RestartRequired
// until a new process starts with the saved policy.
func (s *Service) SaveSettings(next settings.Settings) error {
	if s.closed.Load() {
		return ErrClosed
	}
	if s.settings != nil {
		return s.settings.Set(next)
	}
	if err := next.Validate(); err != nil {
		return err
	}
	s.memMu.Lock()
	s.memSettings = next.Clone()
	s.memMu.Unlock()
	return nil
}

func (s *Service) currentSettings() settings.Settings {
	if s.settings != nil {
		return s.settings.Get()
	}
	s.memMu.Lock()
	defer s.memMu.Unlock()
	return s.memSettings.Clone()
}

// Close cancels active tasks, waits for engine runs and follow-ups to settle,
// wipes batch credentials and closes subscriptions. The archive engine is
// owned by the caller and is not closed here. Close is safe to call twice.
func (s *Service) Close() error {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		s.closeErr = s.tasks.Close()
	})
	return s.closeErr
}
