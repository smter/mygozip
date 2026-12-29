package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"

	"mygozip/internal/integration"
	"mygozip/internal/integrationmac"
)

// ErrIntegrationUnsupported reports that the active adapter does not expose
// the requested optional platform operation, for example macOS uninstall
// registration cleanup on a non-macOS adapter. Its text is fixed and never
// includes a path, token, or secret.
var ErrIntegrationUnsupported = errors.New("app: platform integration operation is not supported")

// integrationOwnershipLogName is the core integration ownership log file name
// (stateFileName in internal/integration/state.go). The facade uses it only to
// bind a macOS registration cleanup plan to the configured StateDir; it never
// reads or writes the log itself.
const integrationOwnershipLogName = "integration-state.json"

// IntegrationOptions configures the platform-integration facade. StateDir is
// the caller's explicit absolute private state directory shared with the core
// Manager; it is never defaulted from the app support directory or the home
// directory. AppVersion is recorded in the ownership log by the core.
type IntegrationOptions struct {
	StateDir   string
	AppVersion string
}

// Type aliases for the optional macOS uninstall registration cleanup API, so
// callers use the app surface without copying the integrationmac field
// definitions. Values are produced and validated by the macOS adapter.
type (
	RegistrationCleanupRequest     = integrationmac.RegistrationCleanupRequest
	RegistrationCleanupPlan        = integrationmac.RegistrationCleanupPlan
	RegistrationCleanupResult      = integrationmac.RegistrationCleanupResult
	RegistrationCleanupStep        = integrationmac.RegistrationCleanupStep
	RegistrationCleanupStepOutcome = integrationmac.RegistrationCleanupStepOutcome
	RegisteredExtension            = integrationmac.RegisteredExtension
)

// macRegistrationCleaner is the optional uninstall registration cleanup API
// implemented by *integrationmac.Adapter. It is separate from
// integration.Manager: core Cleanup only ignores the extension election and
// removes owned policy, while uninstall registration removal needs its own
// read-only plan and explicit digest-bound confirmation.
type macRegistrationCleaner interface {
	PlanRegistrationCleanup(context.Context, integrationmac.RegistrationCleanupRequest) (integrationmac.RegistrationCleanupPlan, error)
	RemoveOwnedRegistration(context.Context, integrationmac.RegistrationCleanupPlan, integration.Confirmation) (integrationmac.RegistrationCleanupResult, error)
}

// Integration is the typed app facade over integration.Manager. It owns no
// second schema or state store and performs no OS observation itself: every
// core operation is delegated to the Manager with the caller-supplied adapter
// unchanged. Keeping the adapter unwrapped is deliberate: optional core
// capabilities such as integration.KnownOwnedInspector must continue to work,
// and the core remains the only owner of confirmation binding, stale-plan
// detection, CAS, ownership, residuals and context handling.
type Integration struct {
	manager  *integration.Manager
	stateDir string
	cleaner  macRegistrationCleaner
}

// NewIntegration builds the facade around adapter and the core Manager. The
// constructor is pure: it never calls the adapter, never creates or inspects
// the state directory, never probes the OS, and never applies or registers
// anything. StateDir must be explicitly configured as an absolute private
// path; the core rejects an empty, relative or root path. AppVersion is passed
// to the core unchanged.
func NewIntegration(adapter integration.Adapter, opts IntegrationOptions) (*Integration, error) {
	if adapter != nil && integrationAdapterIsNil(adapter) {
		return nil, fmt.Errorf("app: platform integration: %w: adapter is nil", integration.ErrInvalidOptions)
	}
	manager, err := integration.New(adapter, integration.Options{StateDir: opts.StateDir, AppVersion: opts.AppVersion})
	if err != nil {
		return nil, fmt.Errorf("app: platform integration: %w", err)
	}
	cleaner, _ := adapter.(macRegistrationCleaner)
	return &Integration{
		manager:  manager,
		stateDir: filepath.Clean(opts.StateDir),
		cleaner:  cleaner,
	}, nil
}

// integrationAdapterIsNil detects a typed-nil adapter stored in the interface.
// The core only rejects a nil interface; a typed-nil pointer would otherwise
// pass construction and panic later when a method is called.
func integrationAdapterIsNil(adapter integration.Adapter) bool {
	value := reflect.ValueOf(adapter)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Ptr, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}

// Inspect returns a deep copy of the core observed state. It never writes,
// never creates StateDir and never treats an unavailable or unknown adapter as
// an empty/off state.
func (i *Integration) Inspect(ctx context.Context) (integration.State, error) {
	state, err := i.manager.Inspect(ctx)
	return cloneIntegrationState(state), err
}

// Plan returns a deep copy of the pure core plan for desired. The desired
// input is copied before the core sees it.
func (i *Integration) Plan(ctx context.Context, desired integration.Desired) (integration.Plan, error) {
	plan, err := i.manager.Plan(ctx, cloneIntegrationDesired(desired))
	return cloneIntegrationPlan(plan), err
}

// Apply executes only a plan with explicit confirmation bound to its digest.
// Confirmation, stale-plan detection, CAS, ownership, rollback, residuals and
// context cancellation are all enforced by the core Manager.
func (i *Integration) Apply(ctx context.Context, plan integration.Plan, confirm integration.Confirmation) (integration.Result, error) {
	result, err := i.manager.Apply(ctx, cloneIntegrationPlan(plan), confirm)
	return cloneIntegrationResult(result), err
}

// PlanCleanup returns a deep copy of the pure core cleanup plan.
func (i *Integration) PlanCleanup(ctx context.Context) (integration.Plan, error) {
	plan, err := i.manager.PlanCleanup(ctx)
	return cloneIntegrationPlan(plan), err
}

// Cleanup executes only a cleanup plan with explicit confirmation bound to its
// digest. It never invokes uninstall registration cleanup.
func (i *Integration) Cleanup(ctx context.Context, plan integration.Plan, confirm integration.Confirmation) (integration.Result, error) {
	result, err := i.manager.Cleanup(ctx, cloneIntegrationPlan(plan), confirm)
	return cloneIntegrationResult(result), err
}

// CurrentPolicy returns the core's read-only trusted policy view. It never
// mutates, never creates the state directory, and never calls the registration
// cleaner. The returned view is a deep copy; callers must fail closed unless
// trusted is true. Errors are reserved for context, state, adapter
// observation/compile failures, or invalid adapter data; untrusted observable
// states return trusted=false with a stable view.Reason.
func (i *Integration) CurrentPolicy(ctx context.Context) (integration.PolicyView, bool, error) {
	view, trusted, err := i.manager.CurrentPolicy(ctx)
	if err != nil {
		return integration.PolicyView{}, false, err
	}
	return cloneIntegrationPolicyView(view), trusted, nil
}

// PlanRegistrationCleanup returns the macOS uninstall registration cleanup
// plan bound to the facade's configured StateDir. It is read-only and is not
// part of core integration.Manager; a non-macOS adapter (or any adapter that
// does not expose the optional API) returns ErrIntegrationUnsupported rather
// than a fabricated plan.
func (i *Integration) PlanRegistrationCleanup(ctx context.Context) (RegistrationCleanupPlan, error) {
	if i.cleaner == nil {
		return RegistrationCleanupPlan{}, ErrIntegrationUnsupported
	}
	ctx = integrationContext(ctx)
	if err := ctx.Err(); err != nil {
		return RegistrationCleanupPlan{}, err
	}
	plan, err := i.cleaner.PlanRegistrationCleanup(ctx, integrationmac.RegistrationCleanupRequest{StateDir: i.stateDir})
	if err != nil {
		return RegistrationCleanupPlan{}, err
	}
	return cloneRegistrationCleanupPlan(plan), nil
}

// RemoveOwnedRegistration executes only the explicit, digest-bound macOS
// uninstall registration cleanup. Ordinary Cleanup/disable never calls this
// method or its adapter side effects. The adapter still revalidates identity,
// ownership evidence, plan digest and staleness.
func (i *Integration) RemoveOwnedRegistration(ctx context.Context, plan RegistrationCleanupPlan, confirm integration.Confirmation) (RegistrationCleanupResult, error) {
	if i.cleaner == nil {
		return RegistrationCleanupResult{}, ErrIntegrationUnsupported
	}
	ctx = integrationContext(ctx)
	if err := ctx.Err(); err != nil {
		return RegistrationCleanupResult{}, err
	}
	if !confirm.Explicit {
		return RegistrationCleanupResult{}, integration.ErrConfirmationRequired
	}
	if confirm.PlanDigest == "" || plan.Digest == "" || confirm.PlanDigest != plan.Digest {
		return RegistrationCleanupResult{}, integration.ErrConfirmationMismatch
	}
	if i.stateDir == "" || !filepath.IsAbs(i.stateDir) || plan.OwnershipLogPath != integrationOwnershipLogPath(i.stateDir) {
		return RegistrationCleanupResult{}, fmt.Errorf("%w: registration cleanup plan is not bound to the configured state directory", integration.ErrStalePlan)
	}
	result, err := i.cleaner.RemoveOwnedRegistration(ctx, cloneRegistrationCleanupPlan(plan), confirm)
	return cloneRegistrationCleanupResult(result), err
}

func cloneIntegrationDesired(in integration.Desired) integration.Desired {
	out := in
	if in.CommandIDs != nil {
		out.CommandIDs = append([]string{}, in.CommandIDs...)
	}
	return out
}

func cloneIntegrationPolicyView(in integration.PolicyView) integration.PolicyView {
	out := in
	out.Policy = cloneIntegrationPolicy(in.Policy)
	return out
}

func cloneIntegrationPolicy(in integration.Policy) integration.Policy {
	out := in
	if in.CommandIDs != nil {
		out.CommandIDs = append([]string(nil), in.CommandIDs...)
	}
	return out
}

func integrationContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func integrationOwnershipLogPath(stateDir string) string {
	return filepath.Join(stateDir, integrationOwnershipLogName)
}

func cloneIntegrationPlan(in integration.Plan) integration.Plan {
	out := in
	out.Desired = cloneIntegrationDesired(in.Desired)
	out.Steps = cloneIntegrationSteps(in.Steps)
	out.Warnings = cloneIntegrationFindings(in.Warnings)
	out.Blockers = cloneIntegrationFindings(in.Blockers)
	return out
}

func cloneIntegrationSteps(in []integration.Step) []integration.Step {
	if in == nil {
		return nil
	}
	out := make([]integration.Step, len(in))
	for idx, step := range in {
		out[idx] = cloneIntegrationStep(step)
	}
	return out
}

func cloneIntegrationStep(in integration.Step) integration.Step {
	out := in
	if in.Expected != nil {
		expected := *in.Expected
		out.Expected = &expected
	}
	return out
}

func cloneIntegrationFindings(in []integration.Finding) []integration.Finding {
	if in == nil {
		return nil
	}
	out := make([]integration.Finding, len(in))
	copy(out, in)
	return out
}

func cloneIntegrationState(in integration.State) integration.State {
	out := in
	out.OpenWith = cloneIntegrationComponentState(in.OpenWith)
	out.ContextMenu = cloneIntegrationComponentState(in.ContextMenu)
	out.Reasons = cloneIntegrationReasons(in.Reasons)
	return out
}

func cloneIntegrationComponentState(in integration.ComponentState) integration.ComponentState {
	out := in
	out.Reasons = cloneIntegrationReasons(in.Reasons)
	return out
}

func cloneIntegrationReasons(in []integration.Reason) []integration.Reason {
	if in == nil {
		return nil
	}
	out := make([]integration.Reason, len(in))
	copy(out, in)
	return out
}

func cloneIntegrationResult(in integration.Result) integration.Result {
	out := in
	out.Steps = cloneIntegrationStepOutcomes(in.Steps)
	out.Warnings = cloneIntegrationFindings(in.Warnings)
	out.Blockers = cloneIntegrationFindings(in.Blockers)
	out.State = cloneIntegrationState(in.State)
	return out
}

func cloneIntegrationStepOutcomes(in []integration.StepOutcome) []integration.StepOutcome {
	if in == nil {
		return nil
	}
	out := make([]integration.StepOutcome, len(in))
	for idx, outcome := range in {
		out[idx] = outcome
		out[idx].Step = cloneIntegrationStep(outcome.Step)
	}
	return out
}

func cloneRegistrationCleanupPlan(in RegistrationCleanupPlan) RegistrationCleanupPlan {
	out := in
	if in.Matches != nil {
		out.Matches = append([]RegisteredExtension{}, in.Matches...)
	}
	if in.Steps != nil {
		out.Steps = append([]RegistrationCleanupStep{}, in.Steps...)
	}
	if in.Warnings != nil {
		out.Warnings = append([]string{}, in.Warnings...)
	}
	return out
}

func cloneRegistrationCleanupResult(in RegistrationCleanupResult) RegistrationCleanupResult {
	out := in
	if in.Steps != nil {
		out.Steps = make([]RegistrationCleanupStepOutcome, len(in.Steps))
		copy(out.Steps, in.Steps)
	}
	if in.Warnings != nil {
		out.Warnings = append([]string{}, in.Warnings...)
	}
	return out
}
