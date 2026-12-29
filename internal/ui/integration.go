package appui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/command"
	"mygozip/internal/integration"
	"mygozip/internal/shellbridge"
)

// integrationOpTimeout bounds one read-only or mutating integration
// operation started from the settings page. Cancelling the settings dialog or
// the explicit cancel action cancels the context; results that arrive after
// the dialog or controller is gone are dropped without touching a window.
const integrationOpTimeout = 30 * time.Second

// trustedPolicyFunc reads the current trusted policy view. ok=false means the
// policy is missing or cannot be proven self/current; err reports a failed
// read. Both are fail-closed for legacy-only commands. The view comes from
// the app facade's live read-only CurrentPolicy (task-232), never from
// preferences, a draft or a cache.
type trustedPolicyFunc = func(ctx context.Context) (integration.PolicyView, bool, error)

// TrustedPolicyReader is implemented by an app facade that exposes the live
// trusted policy projection. The UI accepts it through Options.Integration by
// structural type assertion; a facade without it keeps legacy-only commands
// refused instead of trusting native state or preferences.
type TrustedPolicyReader interface {
	CurrentPolicy(ctx context.Context) (integration.PolicyView, bool, error)
}

// integrationCommandRow is one selectable shell command in the integration
// page. The signal is owned by the settings dialog's integration state.
type integrationCommandRow struct {
	ID         string
	LegacyOnly bool
	Signal     *ui.Signal[bool]
}

// integrationCommandGroup is one shell group rendered from command metadata.
type integrationCommandGroup struct {
	ID       string
	Label    ShellLabel
	Commands []integrationCommandRow
}

// integrationSettings is the transient state of the settings dialog's system
// integration page. Every field is touched on the UI thread; goroutines only
// run pure I/O and post results back through Controller.post.
type integrationSettings struct {
	c      *Controller
	facade *app.Integration

	loading    *ui.Signal[bool]
	inspected  *ui.Signal[bool]
	inspectErr *ui.Signal[string]
	state      *ui.Signal[integration.State]
	ready      *ui.Signal[bool]
	canEnable  *ui.Signal[bool]
	platform   *ui.Signal[string]

	enable           *ui.Signal[bool]
	openWith         *ui.Signal[bool]
	contextMenu      *ui.Signal[bool]
	legacyExtras     *ui.Signal[bool]
	readOnlyOpenWith *ui.Signal[bool]
	readOnlyPresent  *ui.Signal[bool]
	policyKnown      *ui.Signal[bool]
	policyReason     *ui.Signal[string]

	planBusy    *ui.Signal[bool]
	opBusy      *ui.Signal[bool]
	planTitle   *ui.Signal[string]
	planDigest  *ui.Signal[string]
	planSummary *ui.Signal[string]
	planErr     *ui.Signal[string]
	planAck     *ui.Signal[bool]
	resultTitle *ui.Signal[string]
	resultBody  *ui.Signal[string]
	resultErr   *ui.Signal[string]
	resultShown *ui.Signal[bool]

	groups   []integrationCommandGroup
	commands []integrationCommandRow

	seeded          bool
	closed          bool
	inspectSeq      int
	planSeq         int
	opSeq           int
	inspectCancel   context.CancelFunc
	planCancel      context.CancelFunc
	opCancel        context.CancelFunc
	pendingKind     string
	pendingPlan     *integration.Plan
	pendingReg      *app.RegistrationCleanupPlan
	pendingSig      string
	coreCleanupDone *ui.Signal[bool]
}

func integrationStateEqual(a, b integration.State) bool { return reflect.DeepEqual(a, b) }

func newIntegrationSettings(c *Controller, facade *app.Integration) *integrationSettings {
	st := &integrationSettings{
		c:                c,
		facade:           facade,
		loading:          ui.NewSignal(false),
		inspected:        ui.NewSignal(false),
		inspectErr:       ui.NewSignal(""),
		state:            ui.NewSignalFunc(integration.State{}, integrationStateEqual),
		ready:            ui.NewSignal(false),
		canEnable:        ui.NewSignal(false),
		platform:         ui.NewSignal(""),
		enable:           ui.NewSignal(false),
		openWith:         ui.NewSignal(false),
		contextMenu:      ui.NewSignal(false),
		legacyExtras:     ui.NewSignal(false),
		readOnlyOpenWith: ui.NewSignal(false),
		readOnlyPresent:  ui.NewSignal(false),
		policyKnown:      ui.NewSignal(false),
		policyReason:     ui.NewSignal(""),
		planBusy:         ui.NewSignal(false),
		opBusy:           ui.NewSignal(false),
		planTitle:        ui.NewSignal(""),
		planDigest:       ui.NewSignal(""),
		planSummary:      ui.NewSignal(""),
		planErr:          ui.NewSignal(""),
		planAck:          ui.NewSignal(false),
		resultTitle:      ui.NewSignal(""),
		resultBody:       ui.NewSignal(""),
		resultErr:        ui.NewSignal(""),
		resultShown:      ui.NewSignal(false),
		coreCleanupDone:  ui.NewSignal(false),
	}
	st.buildCommandRows()
	return st
}

// buildCommandRows renders the shell command groups from the command catalog
// and the existing UI-owned labels. It never creates a second label table.
func (st *integrationSettings) buildCommandRows() {
	groupLabels := ShellGroupLabels()
	byGroup := make(map[string][]integrationCommandRow)
	for _, spec := range shellbridge.Commands() {
		record, ok := command.ShellCommandByID(command.ID(spec.ID))
		if !ok {
			continue
		}
		row := integrationCommandRow{
			ID:         spec.ID,
			LegacyOnly: spec.LegacyOnly,
			Signal:     ui.NewSignal(false),
		}
		byGroup[string(record.Group)] = append(byGroup[string(record.Group)], row)
		st.commands = append(st.commands, row)
	}
	for _, group := range command.ShellGroups() {
		rows := byGroup[string(group.ID)]
		if len(rows) == 0 {
			continue
		}
		st.groups = append(st.groups, integrationCommandGroup{
			ID:       string(group.ID),
			Label:    groupLabels[string(group.ID)],
			Commands: rows,
		})
	}
}

func (c *Controller) integrationTrustedPolicy() trustedPolicyFunc {
	if c.trustedPolicy != nil {
		return c.trustedPolicy
	}
	if c.opts.TrustedPolicy != nil {
		return c.opts.TrustedPolicy
	}
	if c.opts.Integration != nil {
		if reader, ok := any(c.opts.Integration).(TrustedPolicyReader); ok {
			return reader.CurrentPolicy
		}
	}
	return nil
}

// shellLabelText renders one UI-owned shell label for the current language,
// substituting the bounded label argument when the template carries %s.
func (c *Controller) shellLabelText(label, arg ShellLabel) string {
	text := label.En
	if c.isZh() {
		text = label.ZhHans
	}
	if strings.Contains(text, "%s") {
		fallback := arg.En
		if c.isZh() {
			fallback = arg.ZhHans
		}
		text = fmt.Sprintf(text, fallback)
	}
	return text
}

func (c *Controller) integrationCommandLabel(row integrationCommandRow) string {
	labels := ShellCommandLabels()
	fallbacks := ShellFallbackLabels()
	label := labels[row.ID]
	var arg ShellLabel
	if record, ok := command.ShellCommandByID(command.ID(row.ID)); ok {
		arg = fallbacks[string(record.LabelArgument)]
	}
	return c.shellLabelText(label, arg)
}

// seed fills the desired controls from the observed state and, when the
// trusted policy could be read, from the live policy commands and legacy flag.
func (st *integrationSettings) seed(state integration.State, policy integration.Policy, policyKnown bool) {
	readOnly := state.OpenWith.ReadOnly
	present := state.OpenWith.Active
	st.readOnlyOpenWith.Set(readOnly)
	st.readOnlyPresent.Set(readOnly && present)
	ow := state.OpenWith.Active
	if state.OpenWith.Status == integration.StatusUnsupported && !readOnly {
		ow = false
	}
	cm := state.ContextMenu.Active
	if state.ContextMenu.Status == integration.StatusUnsupported {
		cm = false
	}
	st.openWith.Set(ow)
	st.contextMenu.Set(cm)
	enable := state.ContextMenu.Active || (!readOnly && state.OpenWith.Active)
	st.enable.Set(enable)
	if policyKnown {
		selected := make(map[string]bool, len(policy.CommandIDs))
		for _, id := range policy.CommandIDs {
			selected[id] = true
		}
		st.legacyExtras.Set(policy.LegacyExtras)
		for _, row := range st.commands {
			on := selected[row.ID]
			if row.LegacyOnly && !policy.LegacyExtras {
				on = false
			}
			row.Signal.Set(on)
		}
	} else {
		st.legacyExtras.Set(false)
		for _, row := range st.commands {
			row.Signal.Set(!row.LegacyOnly)
		}
	}
	st.policyKnown.Set(policyKnown)
	st.seeded = true
}

// updateObserved refreshes only the observed state and read-only/availability
// flags without overwriting a user's desired draft.
func (st *integrationSettings) updateObserved(state integration.State) {
	st.state.Set(state)
	st.inspected.Set(true)
	st.ready.Set(true)
	st.platform.Set(state.Platform)
	st.readOnlyOpenWith.Set(state.OpenWith.ReadOnly)
	st.readOnlyPresent.Set(state.OpenWith.ReadOnly && state.OpenWith.Active)
	st.canEnable.Set((state.OpenWith.Status != integration.StatusUnsupported && !state.OpenWith.ReadOnly) || state.ContextMenu.Status != integration.StatusUnsupported)
}

func (st *integrationSettings) desired() integration.Desired {
	readOnly := st.readOnlyOpenWith.Peek()
	present := st.readOnlyPresent.Peek()
	enable := st.enable.Peek()
	ow := enable && st.openWith.Peek()
	if readOnly {
		ow = present
	}
	cm := enable && st.contextMenu.Peek()
	legacy := st.legacyExtras.Peek()
	ids := make([]string, 0, len(st.commands))
	for _, row := range st.commands {
		if !row.Signal.Peek() {
			continue
		}
		if row.LegacyOnly && !legacy {
			continue
		}
		ids = append(ids, row.ID)
	}
	lang := integration.LanguageEnglish
	if st.c.isZh() {
		lang = integration.LanguageChineseSimplified
	}
	return integration.Desired{OpenWith: ow, ContextMenu: cm, CommandIDs: ids, LegacyExtras: legacy, Language: lang}
}

// desiredTracking reads every desired signal with Get so a Watch can follow
// changes; it is only used by the watch below.
func (st *integrationSettings) desiredTracking() integration.Desired {
	readOnly := st.readOnlyOpenWith.Get()
	present := st.readOnlyPresent.Get()
	enable := st.enable.Get()
	ow := enable && st.openWith.Get()
	if readOnly {
		ow = present
	}
	cm := enable && st.contextMenu.Get()
	legacy := st.legacyExtras.Get()
	ids := make([]string, 0, len(st.commands))
	for _, row := range st.commands {
		if !row.Signal.Get() {
			continue
		}
		if row.LegacyOnly && !legacy {
			continue
		}
		ids = append(ids, row.ID)
	}
	lang := integration.LanguageEnglish
	if st.c.lang.Get() == langZh {
		lang = integration.LanguageChineseSimplified
	}
	return integration.Desired{OpenWith: ow, ContextMenu: cm, CommandIDs: ids, LegacyExtras: legacy, Language: lang}
}

func integrationDesiredSignature(desired integration.Desired) (string, error) {
	data, err := json.Marshal(desired)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (st *integrationSettings) clearPendingPlan() {
	st.pendingKind = ""
	st.pendingPlan = nil
	st.pendingReg = nil
	st.pendingSig = ""
	st.planTitle.Set("")
	st.planDigest.Set("")
	st.planSummary.Set("")
	st.planAck.Set(false)
}

func (c *Controller) startIntegrationInspect(st *integrationSettings, seed bool) {
	if st == nil || st.facade == nil || st.closed || c.closed {
		return
	}
	st.cancelInspect()
	st.inspectSeq++
	seq := st.inspectSeq
	ctx, cancel := context.WithTimeout(context.Background(), integrationOpTimeout)
	st.inspectCancel = cancel
	st.loading.Set(true)
	st.inspectErr.Set("")
	st.ready.Set(false)
	facade := st.facade
	reader := c.integrationTrustedPolicy()
	go func() {
		defer cancel()
		state, err := facade.Inspect(ctx)
		var policy integration.Policy
		policyKnown := false
		policyReason := ""
		if err == nil && reader != nil {
			view, ok, perr := reader(ctx)
			if perr == nil && ok && view.Policy.Validate() == nil && len(view.Policy.CommandIDs) > 0 {
				policy = view.Policy
				policyKnown = true
			} else if perr == nil && !ok {
				policyReason = view.Reason
			}
		}
		c.post(func() {
			if c.closed || st.closed || st.inspectSeq != seq {
				return
			}
			st.inspectCancel = nil
			st.loading.Set(false)
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return
				}
				st.inspectErr.Set(c.integrationErrorText(err))
				st.inspected.Set(false)
				st.ready.Set(false)
				st.state.Set(integration.State{})
				return
			}
			st.inspectErr.Set("")
			st.updateObserved(state)
			if seed || !st.seeded {
				st.seed(state, policy, policyKnown)
				st.policyReason.Set(policyReason)
				st.coreCleanupDone.Set(false)
			} else {
				st.policyKnown.Set(policyKnown)
				st.policyReason.Set(policyReason)
			}
		})
	}()
}

func (st *integrationSettings) cancelInspect() {
	if st.inspectCancel != nil {
		st.inspectCancel()
		st.inspectCancel = nil
	}
}

func (st *integrationSettings) cancelPlan() {
	if st.planCancel != nil {
		st.planCancel()
		st.planCancel = nil
	}
}

func (st *integrationSettings) cancelOp() {
	if st.opCancel != nil {
		st.opCancel()
		st.opCancel = nil
	}
}

func (c *Controller) closeIntegrationSettings(st *integrationSettings) {
	if st == nil || st.closed {
		return
	}
	st.closed = true
	st.inspectSeq++
	st.planSeq++
	st.opSeq++
	st.cancelInspect()
	st.cancelPlan()
	st.cancelOp()
}

// cancelIntegrationPlan handles the page's explicit Cancel action: it cancels
// an in-flight read-only Plan and drops any pending plan without writing.
func (c *Controller) cancelIntegrationPlan(st *integrationSettings) {
	if st == nil || st.closed {
		return
	}
	if st.planBusy.Peek() {
		st.planSeq++
		st.cancelPlan()
		st.planBusy.Set(false)
	}
	st.clearPendingPlan()
	st.planErr.Set(c.trPeek("settings.integration.planCanceled"))
}

// cancelIntegrationOperation cancels an in-flight Apply/Cleanup/registration
// removal. The operation's own result (including a partial result or ctx
// error) is still posted back and shown; the sequence is not advanced.
func (c *Controller) cancelIntegrationOperation(st *integrationSettings) {
	if st == nil || st.closed || !st.opBusy.Peek() {
		return
	}
	st.cancelOp()
}

func (c *Controller) refreshIntegration(st *integrationSettings) {
	if st == nil || st.facade == nil || st.closed || st.loading.Peek() || st.planBusy.Peek() || st.opBusy.Peek() {
		return
	}
	st.clearPendingPlan()
	st.planErr.Set("")
	c.startIntegrationInspect(st, false)
}

func (c *Controller) reloadIntegration(st *integrationSettings) {
	if st == nil || st.facade == nil || st.closed || st.loading.Peek() || st.planBusy.Peek() || st.opBusy.Peek() {
		return
	}
	st.seeded = false
	st.clearPendingPlan()
	st.planErr.Set("")
	st.resultShown.Set(false)
	c.startIntegrationInspect(st, true)
}

func (c *Controller) generateIntegrationPlan(st *integrationSettings) {
	if st == nil || st.facade == nil || st.closed || !st.ready.Peek() || st.planBusy.Peek() || st.opBusy.Peek() {
		return
	}
	desired := st.desired()
	if desired.ContextMenu && len(desired.CommandIDs) == 0 {
		st.planErr.Set(c.trPeek("settings.integration.error.noCommands"))
		return
	}
	sig, err := integrationDesiredSignature(desired)
	if err != nil {
		st.planErr.Set(c.trPeek("settings.integration.error.failed", err.Error()))
		return
	}
	st.planSeq++
	seq := st.planSeq
	st.cancelPlan()
	ctx, cancel := context.WithTimeout(context.Background(), integrationOpTimeout)
	st.planCancel = cancel
	st.planBusy.Set(true)
	st.planErr.Set("")
	st.resultShown.Set(false)
	st.clearPendingPlan()
	facade := st.facade
	go func() {
		defer cancel()
		plan, perr := facade.Plan(ctx, desired)
		c.post(func() {
			if c.closed || st.closed || st.planSeq != seq {
				return
			}
			st.planCancel = nil
			st.planBusy.Set(false)
			if perr != nil {
				if errors.Is(perr, context.Canceled) {
					st.planErr.Set(c.trPeek("settings.integration.error.canceled"))
					return
				}
				st.planErr.Set(c.integrationErrorText(perr))
				st.clearPendingPlan()
				return
			}
			st.pendingKind = "apply"
			st.pendingPlan = &plan
			st.pendingReg = nil
			st.pendingSig = sig
			st.planTitle.Set(c.trPeek("settings.integration.planTitle.apply"))
			st.planDigest.Set(plan.Digest)
			st.planSummary.Set(c.integrationPlanSummary(plan))
			st.planAck.Set(false)
			st.planErr.Set("")
		})
	}()
}

func (c *Controller) generateIntegrationCleanupPlan(st *integrationSettings) {
	if st == nil || st.facade == nil || st.closed || !st.ready.Peek() || st.planBusy.Peek() || st.opBusy.Peek() {
		return
	}
	st.planSeq++
	seq := st.planSeq
	st.cancelPlan()
	ctx, cancel := context.WithTimeout(context.Background(), integrationOpTimeout)
	st.planCancel = cancel
	st.planBusy.Set(true)
	st.planErr.Set("")
	st.resultShown.Set(false)
	st.clearPendingPlan()
	facade := st.facade
	go func() {
		defer cancel()
		plan, perr := facade.PlanCleanup(ctx)
		c.post(func() {
			if c.closed || st.closed || st.planSeq != seq {
				return
			}
			st.planCancel = nil
			st.planBusy.Set(false)
			if perr != nil {
				if errors.Is(perr, context.Canceled) {
					st.planErr.Set(c.trPeek("settings.integration.error.canceled"))
					return
				}
				st.planErr.Set(c.integrationErrorText(perr))
				st.clearPendingPlan()
				return
			}
			st.pendingKind = "cleanup"
			st.pendingPlan = &plan
			st.pendingReg = nil
			st.pendingSig = ""
			st.planTitle.Set(c.trPeek("settings.integration.planTitle.cleanup"))
			st.planDigest.Set(plan.Digest)
			st.planSummary.Set(c.integrationPlanSummary(plan))
			st.planAck.Set(false)
			st.planErr.Set("")
		})
	}()
}

func (c *Controller) generateIntegrationRegistrationPlan(st *integrationSettings) {
	if st == nil || st.facade == nil || st.closed || !st.ready.Peek() || st.planBusy.Peek() || st.opBusy.Peek() {
		return
	}
	if st.platform.Peek() != "darwin" {
		st.planErr.Set(c.trPeek("settings.integration.registrationOnlyMac"))
		return
	}
	if !st.coreCleanupDone.Peek() {
		st.planErr.Set(c.trPeek("settings.integration.cleanupRequired"))
		return
	}
	st.planSeq++
	seq := st.planSeq
	st.cancelPlan()
	ctx, cancel := context.WithTimeout(context.Background(), integrationOpTimeout)
	st.planCancel = cancel
	st.planBusy.Set(true)
	st.planErr.Set("")
	st.resultShown.Set(false)
	st.clearPendingPlan()
	facade := st.facade
	go func() {
		defer cancel()
		plan, perr := facade.PlanRegistrationCleanup(ctx)
		c.post(func() {
			if c.closed || st.closed || st.planSeq != seq {
				return
			}
			st.planCancel = nil
			st.planBusy.Set(false)
			if perr != nil {
				if errors.Is(perr, context.Canceled) {
					st.planErr.Set(c.trPeek("settings.integration.error.canceled"))
					return
				}
				st.planErr.Set(c.integrationErrorText(perr))
				st.clearPendingPlan()
				return
			}
			st.pendingKind = "registration"
			st.pendingPlan = nil
			st.pendingReg = &plan
			st.pendingSig = ""
			st.planTitle.Set(c.trPeek("settings.integration.planTitle.registration"))
			st.planDigest.Set(plan.Digest)
			st.planSummary.Set(c.integrationRegistrationPlanSummary(plan))
			st.planAck.Set(false)
			st.planErr.Set("")
		})
	}()
}

func (c *Controller) confirmIntegrationPlan(st *integrationSettings) {
	if st == nil || st.facade == nil || st.closed || st.planBusy.Peek() || st.opBusy.Peek() {
		return
	}
	if st.pendingKind == "" {
		st.planErr.Set(c.trPeek("settings.integration.error.noPending"))
		return
	}
	if !st.planAck.Peek() {
		st.planErr.Set(c.trPeek("settings.integration.error.notAcked"))
		return
	}
	switch st.pendingKind {
	case "apply":
		if st.pendingPlan == nil {
			st.planErr.Set(c.trPeek("settings.integration.error.noPending"))
			return
		}
		desired := st.desired()
		sig, err := integrationDesiredSignature(desired)
		if err != nil || sig != st.pendingSig {
			st.clearPendingPlan()
			st.planErr.Set(c.trPeek("settings.integration.error.desiredChanged"))
			return
		}
		plan := *st.pendingPlan
		c.startIntegrationApply(st, plan)
	case "cleanup":
		if st.pendingPlan == nil {
			st.planErr.Set(c.trPeek("settings.integration.error.noPending"))
			return
		}
		plan := *st.pendingPlan
		c.startIntegrationCleanup(st, plan)
	case "registration":
		if st.pendingReg == nil {
			st.planErr.Set(c.trPeek("settings.integration.error.noPending"))
			return
		}
		plan := *st.pendingReg
		c.startIntegrationRegistrationRemove(st, plan)
	default:
		st.planErr.Set(c.trPeek("settings.integration.error.noPending"))
	}
}

func (st *integrationSettings) beginOp() (context.Context, context.CancelFunc, int) {
	st.opSeq++
	seq := st.opSeq
	st.cancelOp()
	ctx, cancel := context.WithTimeout(context.Background(), integrationOpTimeout)
	st.opCancel = cancel
	st.opBusy.Set(true)
	st.planErr.Set("")
	st.resultShown.Set(false)
	st.resultErr.Set("")
	st.clearPendingPlan()
	return ctx, cancel, seq
}

func (c *Controller) startIntegrationApply(st *integrationSettings, plan integration.Plan) {
	if st == nil || st.facade == nil || st.closed {
		return
	}
	ctx, cancel, seq := st.beginOp()
	facade := st.facade
	go func() {
		defer cancel()
		res, err := facade.Apply(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
		c.post(func() {
			if c.closed || st.closed || st.opSeq != seq {
				return
			}
			st.opCancel = nil
			st.opBusy.Set(false)
			st.coreCleanupDone.Set(false)
			if errors.Is(err, integration.ErrStalePlan) {
				st.planErr.Set(c.integrationErrorText(err))
				st.resultShown.Set(false)
				c.startIntegrationInspect(st, false)
				return
			}
			if res.State.Platform != "" {
				st.updateObserved(res.State)
			}
			st.showIntegrationResult(res, err, "apply")
		})
	}()
}

func (c *Controller) startIntegrationCleanup(st *integrationSettings, plan integration.Plan) {
	if st == nil || st.facade == nil || st.closed {
		return
	}
	ctx, cancel, seq := st.beginOp()
	facade := st.facade
	go func() {
		defer cancel()
		res, err := facade.Cleanup(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
		c.post(func() {
			if c.closed || st.closed || st.opSeq != seq {
				return
			}
			st.opCancel = nil
			st.opBusy.Set(false)
			if errors.Is(err, integration.ErrStalePlan) {
				st.coreCleanupDone.Set(false)
				st.planErr.Set(c.integrationErrorText(err))
				st.resultShown.Set(false)
				c.startIntegrationInspect(st, false)
				return
			}
			if res.State.Platform != "" {
				st.updateObserved(res.State)
			}
			st.coreCleanupDone.Set(err == nil && res.Complete)
			st.showIntegrationResult(res, err, "cleanup")
		})
	}()
}

func (c *Controller) startIntegrationRegistrationRemove(st *integrationSettings, plan app.RegistrationCleanupPlan) {
	if st == nil || st.facade == nil || st.closed {
		return
	}
	ctx, cancel, seq := st.beginOp()
	facade := st.facade
	go func() {
		defer cancel()
		res, err := facade.RemoveOwnedRegistration(ctx, plan, integration.Confirmation{Explicit: true, PlanDigest: plan.Digest})
		c.post(func() {
			if c.closed || st.closed || st.opSeq != seq {
				return
			}
			st.opCancel = nil
			st.opBusy.Set(false)
			if errors.Is(err, integration.ErrStalePlan) {
				st.coreCleanupDone.Set(false)
				st.planErr.Set(c.integrationErrorText(err))
				st.resultShown.Set(false)
				c.startIntegrationInspect(st, false)
				return
			}
			st.showRegistrationResult(res, err)
		})
	}()
}

func (st *integrationSettings) showIntegrationResult(res integration.Result, err error, kind string) {
	st.resultTitle.Set(st.c.trPeek("settings.integration.resultTitle"))
	st.resultBody.Set(st.c.integrationResultSummary(res, kind))
	st.resultShown.Set(true)
	if err != nil {
		st.resultErr.Set(st.c.integrationErrorText(err))
	} else {
		st.resultErr.Set("")
	}
}

func (st *integrationSettings) showRegistrationResult(res app.RegistrationCleanupResult, err error) {
	st.resultTitle.Set(st.c.trPeek("settings.integration.resultTitle"))
	st.resultBody.Set(st.c.integrationRegistrationResultSummary(res))
	st.resultShown.Set(true)
	if err != nil {
		st.resultErr.Set(st.c.integrationErrorText(err))
	} else {
		st.resultErr.Set("")
	}
}

func (c *Controller) integrationErrorText(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, context.Canceled):
		return c.trPeek("settings.integration.error.canceled")
	case errors.Is(err, context.DeadlineExceeded):
		return c.trPeek("settings.integration.error.timeout")
	case errors.Is(err, integration.ErrStalePlan):
		return c.trPeek("settings.integration.error.stale")
	case errors.Is(err, app.ErrIntegrationUnsupported):
		return c.trPeek("settings.integration.error.unsupported")
	case errors.Is(err, integration.ErrConfirmationRequired), errors.Is(err, integration.ErrConfirmationMismatch):
		return c.trPeek("settings.integration.error.confirm")
	case errors.Is(err, integration.ErrIncomplete):
		return c.trPeek("settings.integration.error.incomplete")
	}
	return c.trPeek("settings.integration.error.failed", err.Error())
}

var integrationReasonKeys = map[string]string{
	"trustedSigningMissing":                "settings.integration.reason.trustedSigningMissing",
	"appGroupMissing":                      "settings.integration.reason.appGroupMissing",
	"appGroupFormat":                       "settings.integration.reason.appGroupFormat",
	"appGroupUnauthorized":                 "settings.integration.reason.appGroupUnauthorized",
	"appGroupContainerMissing":             "settings.integration.reason.appGroupContainerMissing",
	"appGroupContainerUnsafe":              "settings.integration.reason.appGroupContainerUnsafe",
	"extensionNotRegistered":               "settings.integration.reason.extensionNotRegistered",
	"extensionIdentityConflict":            "settings.integration.reason.extensionIdentityConflict",
	"selfBundleUnsafe":                     "settings.integration.reason.selfBundleUnsafe",
	"appexInvalid":                         "settings.integration.reason.appexInvalid",
	"finderSyncSDKUnavailable":             "settings.integration.reason.finderSyncSDKUnavailable",
	"observationFailed":                    "settings.integration.reason.observationFailed",
	"shellDllMissing":                      "settings.integration.reason.shellDllMissing",
	"shellDllUnreadable":                   "settings.integration.reason.shellDllUnreadable",
	"shellDllInvalid":                      "settings.integration.reason.shellDllInvalid",
	"shellDllArchitectureMismatch":         "settings.integration.reason.shellDllArchitectureMismatch",
	"signedSparseMSIXMissing":              "settings.integration.reason.signedSparseMSIXMissing",
	"signedSparseMSIXSignatureUnavailable": "settings.integration.reason.signedSparseMSIXSignatureUnavailable",
	"signedSparseMSIXSignatureNotTrusted":  "settings.integration.reason.signedSparseMSIXSignatureNotTrusted",
	"signedSparseMSIXPublisherMismatch":    "settings.integration.reason.signedSparseMSIXPublisherMismatch",
	"osVersionUnavailable":                 "settings.integration.reason.osVersionUnavailable",
	"nativeArchitectureUnavailable":        "settings.integration.reason.nativeArchitectureUnavailable",
	"unsupportedPlatform":                  "settings.integration.reason.unsupportedPlatform",
	"staticOpenWith":                       "settings.integration.reason.staticOpenWith",
	"defaultHandlerUntouched":              "settings.integration.reason.defaultHandlerUntouched",
	"finderSyncLoadingUnknown":             "settings.integration.reason.finderSyncLoadingUnknown",
	"finderSyncFileProviderLimit":          "settings.integration.reason.finderSyncFileProviderLimit",
	"cleanupExplicitEntryRequired":         "settings.integration.reason.cleanupExplicitEntryRequired",
	"noFullDiskAccessException":            "settings.integration.reason.noFullDiskAccessException",
	"policyVisibilityUnverified":           "settings.integration.reason.policyVisibilityUnverified",
	"macOSVersionMatrixUnverified":         "settings.integration.reason.macOSVersionMatrixUnverified",
	"openWithDefaultFound":                 "settings.integration.reason.openWithDefaultFound",
	"readOnlyStatic":                       "settings.integration.reason.readOnlyStatic",
	"cannotDisableReadOnly":                "settings.integration.reason.cannotDisableReadOnly",
	"notRemovedReadOnly":                   "settings.integration.reason.notRemovedReadOnly",
	"componentUnsupported":                 "settings.integration.reason.componentUnsupported",
	"componentBlocked":                     "settings.integration.reason.componentBlocked",
	"ownershipChanged":                     "settings.integration.reason.ownershipChanged",
	"ownedItemMissing":                     "settings.integration.reason.ownedItemMissing",
	"unownedItem":                          "settings.integration.reason.unownedItem",
	"appVersionChanged":                    "settings.integration.reason.appVersionChanged",
	"manifestChanged":                      "settings.integration.reason.manifestChanged",
	"ownedItemsOnReadOnly":                 "settings.integration.reason.ownedItemsOnReadOnly",
}

func (c *Controller) integrationReasonText(r integration.Reason) string {
	if key, ok := integrationReasonKeys[r.Code]; ok {
		return c.tr(key)
	}
	if r.Message != "" {
		return fmt.Sprintf("%s — %s", r.Code, r.Message)
	}
	return r.Code
}

var policyReasonKeys = map[string]string{
	integration.PolicyReasonNoState:             "settings.integration.policyReason.noOwnershipState",
	integration.PolicyReasonContextDisabled:     "settings.integration.policyReason.contextMenuDisabled",
	integration.PolicyReasonUnsupported:         "settings.integration.policyReason.componentUnsupported",
	integration.PolicyReasonReadOnly:            "settings.integration.policyReason.componentReadOnly",
	integration.PolicyReasonBlocked:             "settings.integration.policyReason.componentBlocked",
	integration.PolicyReasonManifestMismatch:    "settings.integration.policyReason.manifestMismatch",
	integration.PolicyReasonDesiredInvalid:      "settings.integration.policyReason.storedDesiredInvalid",
	integration.PolicyReasonPolicyInvalid:       "settings.integration.policyReason.policyInvalid",
	integration.PolicyReasonItemAmbiguous:       "settings.integration.policyReason.policyItemAmbiguous",
	integration.PolicyReasonItemMissing:         "settings.integration.policyReason.policyItemMissing",
	integration.PolicyReasonItemUnowned:         "settings.integration.policyReason.policyItemUnowned",
	integration.PolicyReasonFingerprintMismatch: "settings.integration.policyReason.policyFingerprintMismatch",
	integration.PolicyReasonTargetMismatch:      "settings.integration.policyReason.policyValueMismatch",
	"policyItemSelectorUnavailable":             "settings.integration.policyReason.policyItemSelectorUnavailable",
}

// policyReasonText localizes the stable untrusted CurrentPolicy reasons; an
// unknown reason stays as its non-secret machine code.
func (c *Controller) policyReasonText(code string) string {
	if code == "" {
		return ""
	}
	if key, ok := policyReasonKeys[code]; ok {
		return c.tr(key)
	}
	return code
}

func (c *Controller) integrationFindingLine(f integration.Finding) string {
	text := c.integrationReasonText(integration.Reason{Code: f.Code, Message: f.Message})
	if f.Component != "" || f.ItemID != "" {
		text += " [" + c.integrationComponentText(f.Component) + "/" + string(f.ItemID) + "]"
	}
	return text
}

func (c *Controller) integrationOpText(op integration.StepOp) string {
	switch op {
	case integration.StepCreate:
		return c.tr("settings.integration.op.create")
	case integration.StepUpdate:
		return c.tr("settings.integration.op.update")
	case integration.StepDelete:
		return c.tr("settings.integration.op.delete")
	}
	return string(op)
}

func (c *Controller) integrationComponentText(component integration.Component) string {
	switch component {
	case integration.ComponentOpenWith:
		return c.tr("settings.integration.component.openWith")
	case integration.ComponentContextMenu:
		return c.tr("settings.integration.component.contextMenu")
	}
	return string(component)
}

func (c *Controller) integrationStepStatusText(status integration.StepStatus) string {
	switch status {
	case integration.StepApplied:
		return c.tr("settings.integration.stepStatus.applied")
	case integration.StepFailed:
		return c.tr("settings.integration.stepStatus.failed")
	case integration.StepNotRun:
		return c.tr("settings.integration.stepStatus.notRun")
	case integration.StepRolledBack:
		return c.tr("settings.integration.stepStatus.rolledBack")
	case integration.StepRollbackFailed:
		return c.tr("settings.integration.stepStatus.rollbackFailed")
	}
	return string(status)
}

func (c *Controller) integrationStepLine(step integration.Step) string {
	return c.tr("settings.integration.planStepLine", c.integrationOpText(step.Op), c.integrationComponentText(step.Item.Component), string(step.Item.ID))
}

func (c *Controller) integrationPlanSummary(plan integration.Plan) string {
	lines := []string{c.tr("settings.integration.planSteps")}
	if len(plan.Steps) == 0 {
		lines = append(lines, c.tr("settings.integration.planNoSteps"))
	}
	for _, step := range plan.Steps {
		lines = append(lines, c.integrationStepLine(step))
	}
	if len(plan.Warnings) > 0 {
		lines = append(lines, c.tr("settings.integration.planWarnings"))
		for _, f := range plan.Warnings {
			lines = append(lines, c.integrationFindingLine(f))
		}
	}
	if len(plan.Blockers) > 0 {
		lines = append(lines, c.tr("settings.integration.planBlockers"))
		for _, f := range plan.Blockers {
			lines = append(lines, c.integrationFindingLine(f))
		}
	}
	return strings.Join(lines, "\n")
}

func (c *Controller) integrationResultSummary(res integration.Result, kind string) string {
	lines := make([]string, 0, 8)
	if res.Complete {
		lines = append(lines, c.tr("settings.integration.resultComplete"))
	} else {
		lines = append(lines, c.tr("settings.integration.resultIncomplete"))
	}
	if len(res.Steps) == 0 {
		lines = append(lines, c.tr("settings.integration.resultNoSteps"))
	} else {
		lines = append(lines, c.tr("settings.integration.resultSteps"))
		for _, o := range res.Steps {
			line := c.tr("settings.integration.resultStepLine", c.integrationStepLine(o.Step), c.integrationStepStatusText(o.Status))
			if o.Error != "" {
				line += " — " + o.Error
			}
			lines = append(lines, line)
		}
	}
	if len(res.Warnings) > 0 {
		lines = append(lines, c.tr("settings.integration.resultWarnings"))
		for _, f := range res.Warnings {
			lines = append(lines, c.integrationFindingLine(f))
		}
	}
	if len(res.Blockers) > 0 {
		lines = append(lines, c.tr("settings.integration.resultBlockers"))
		for _, f := range res.Blockers {
			lines = append(lines, c.integrationFindingLine(f))
		}
	}
	_ = kind
	return strings.Join(lines, "\n")
}

func (c *Controller) integrationRegStepLine(step app.RegistrationCleanupStep) string {
	label := step.Op
	switch step.Op {
	case "pluginkit.remove":
		label = c.tr("settings.integration.regstep.pluginkitRemove")
	case "lsregister.unregister":
		label = c.tr("settings.integration.regstep.lsregisterUnregister")
	}
	target := filepath.Base(step.Target)
	return c.tr("settings.integration.regStepLine", label, target)
}

func (c *Controller) integrationRegistrationPlanSummary(plan app.RegistrationCleanupPlan) string {
	lines := []string{c.tr("settings.integration.planSteps")}
	if len(plan.Steps) == 0 {
		lines = append(lines, c.tr("settings.integration.planNoSteps"))
	}
	for _, step := range plan.Steps {
		lines = append(lines, c.integrationRegStepLine(step))
	}
	if len(plan.Warnings) > 0 {
		lines = append(lines, c.tr("settings.integration.planWarnings"))
		lines = append(lines, plan.Warnings...)
	}
	lines = append(lines, c.tr("settings.integration.regNote"))
	return strings.Join(lines, "\n")
}

func (c *Controller) integrationRegistrationResultSummary(res app.RegistrationCleanupResult) string {
	lines := make([]string, 0, 6)
	if res.Complete {
		lines = append(lines, c.tr("settings.integration.resultComplete"))
	} else {
		lines = append(lines, c.tr("settings.integration.resultIncomplete"))
	}
	if len(res.Steps) == 0 {
		lines = append(lines, c.tr("settings.integration.resultNoSteps"))
	} else {
		lines = append(lines, c.tr("settings.integration.resultSteps"))
		for _, o := range res.Steps {
			line := c.integrationRegStepLine(o.Step)
			if o.Executed {
				line += " → " + c.tr("settings.integration.stepStatus.applied")
			} else {
				line += " → " + c.tr("settings.integration.stepStatus.failed")
			}
			if o.Error != "" {
				line += " — " + o.Error
			}
			lines = append(lines, line)
		}
	}
	if len(res.Warnings) > 0 {
		lines = append(lines, c.tr("settings.integration.resultWarnings"))
		lines = append(lines, res.Warnings...)
	}
	lines = append(lines, c.tr("settings.integration.regNote"))
	return strings.Join(lines, "\n")
}

func (c *Controller) integrationStatusText(status integration.ComponentStatus) string {
	switch status {
	case integration.StatusUnsupported:
		return c.tr("settings.integration.status.unsupported")
	case integration.StatusBlocked:
		return c.tr("settings.integration.status.blocked")
	case integration.StatusReadOnly:
		return c.tr("settings.integration.status.readOnly")
	case integration.StatusOff:
		return c.tr("settings.integration.status.off")
	case integration.StatusApplied:
		return c.tr("settings.integration.status.applied")
	case integration.StatusPartial:
		return c.tr("settings.integration.status.partial")
	case integration.StatusNeedsReapply:
		return c.tr("settings.integration.status.needsReapply")
	}
	return c.tr("settings.integration.status.unknown")
}

func (c *Controller) integrationModeText(mode string) string {
	switch mode {
	case "":
		return c.tr("settings.integration.mode.none")
	case "perUserOpenWith":
		return c.tr("settings.integration.mode.perUserOpenWith")
	case "legacyContextMenu":
		return c.tr("settings.integration.mode.legacyContextMenu")
	case "signedSparseMSIX":
		return c.tr("settings.integration.mode.signedSparseMSIX")
	case "finderSync":
		return c.tr("settings.integration.mode.finderSync")
	case "launchservices.staticAlternate":
		return c.tr("settings.integration.mode.staticAlternate")
	case "unavailable":
		return c.tr("settings.integration.mode.unavailable")
	}
	return c.tr("settings.integration.mode.unknown", mode)
}

func (c *Controller) integrationComponentLine(nameKey string, cs integration.ComponentState) string {
	active := c.tr("settings.integration.status.no")
	if cs.Active {
		active = c.tr("settings.integration.status.yes")
	}
	return c.tr("settings.integration.componentLine", c.tr(nameKey), c.integrationStatusText(cs.Status), c.integrationModeText(cs.Mode), active)
}

func (c *Controller) integrationReasonsText(reasons []integration.Reason) string {
	if len(reasons) == 0 {
		return ""
	}
	lines := []string{c.tr("settings.integration.reason.title")}
	for _, r := range reasons {
		lines = append(lines, c.integrationReasonText(r))
	}
	return strings.Join(lines, "\n")
}

// integrationSettingsView renders the settings dialog's system integration
// tab. It replaces the former disabled placeholder with the real typed facade
// flow while keeping the retained, not-yet-verified targets visible.
func (c *Controller) integrationSettingsView() {
	form := c.settings
	if form == nil || form.Integration == nil {
		ui.Column().Style(s.Gap(8)).Children(func() {
			ui.Text(c.tf("settings.integration.unconfigured")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.MaxLines(4))
			c.integrationRetainedTargets()
		})
		return
	}
	st := form.Integration
	ui.Column().Style(s.Gap(8)).Children(func() {
		ui.Text(c.tf("settings.integration.note")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.MaxLines(4))
		if st.facade == nil {
			ui.Text(c.tf("settings.integration.unconfigured")).Style(s.FontSize(12), s.TextColor(s.Palette.Warning), s.MaxLines(4))
		} else {
			ui.Show(func() bool { return st.loading.Get() }, func() {
				ui.Text(c.tf("settings.integration.loading")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			})
			ui.Show(func() bool { return st.inspectErr.Get() != "" }, func() {
				ui.Text(func() string {
					return c.tr("settings.integration.inspectFailed", st.inspectErr.Get())
				}).Style(s.FontSize(12), s.TextColor(s.Palette.Danger), s.MaxLines(4))
			})
			ui.Show(func() bool { return st.inspected.Get() && st.inspectErr.Get() == "" }, func() {
				ui.Text(c.tf("settings.integration.statusTitle")).Style(s.FontWeight(s.Medium))
				ui.Text(func() string {
					s := st.state.Get()
					return c.integrationComponentLine("settings.integration.status.openWith", s.OpenWith)
				}).Style(s.FontSize(12))
				ui.Text(func() string {
					s := st.state.Get()
					return c.integrationComponentLine("settings.integration.status.contextMenu", s.ContextMenu)
				}).Style(s.FontSize(12))
				ui.Show(func() bool { return len(st.state.Get().OpenWith.Reasons) > 0 }, func() {
					ui.Text(func() string { return c.integrationReasonsText(st.state.Get().OpenWith.Reasons) }).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.MaxLines(8))
				})
				ui.Show(func() bool { return len(st.state.Get().ContextMenu.Reasons) > 0 }, func() {
					ui.Text(func() string { return c.integrationReasonsText(st.state.Get().ContextMenu.Reasons) }).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.MaxLines(10))
				})
				ui.Show(func() bool { return st.platform.Get() == "windows" }, func() {
					ui.Text(c.tf("settings.integration.windowsLoadNote")).Style(s.FontSize(11), s.TextColor(s.Palette.Warning), s.MaxLines(3))
				})
				ui.Show(func() bool { return st.platform.Get() == "darwin" }, func() {
					ui.Text(c.tf("settings.integration.macLoadNote")).Style(s.FontSize(11), s.TextColor(s.Palette.Warning), s.MaxLines(3))
				})
				ui.Show(func() bool { return !st.policyKnown.Get() }, func() {
					ui.Text(c.tf("settings.integration.policyUnknown")).Style(s.FontSize(11), s.TextColor(s.Palette.Warning), s.MaxLines(3))
					ui.Show(func() bool { return st.policyReason.Get() != "" }, func() {
						ui.Text(func() string {
							return c.tr("settings.integration.policyReason", c.policyReasonText(st.policyReason.Get()))
						}).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.MaxLines(2))
					})
				})
			})
		}
		ui.Divider()
		ui.Checkbox(st.enable, c.trPeek("settings.integration.enable")).Key("integration-enable").Disabled(func() bool {
			return st.facade == nil || !st.ready.Get() || !st.canEnable.Get()
		})
		ui.Checkbox(st.openWith, c.trPeek("settings.integration.openWith")).Key("integration-openwith").Disabled(func() bool {
			return st.facade == nil || !st.ready.Get() || !st.enable.Get() || st.readOnlyOpenWith.Get() || st.state.Get().OpenWith.Status == integration.StatusUnsupported
		})
		ui.Show(st.readOnlyOpenWith, func() {
			ui.Text(c.tf("settings.integration.readOnlyOpenWith")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.MaxLines(3))
			ui.Text(func() string {
				if st.readOnlyPresent.Get() {
					return c.tr("settings.integration.readOnlyPresent")
				}
				return c.tr("settings.integration.readOnlyMissing")
			}).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
		})
		ui.Checkbox(st.contextMenu, c.trPeek("settings.integration.contextMenu")).Key("integration-contextmenu").Disabled(func() bool {
			return st.facade == nil || !st.ready.Get() || !st.enable.Get() || st.state.Get().ContextMenu.Status == integration.StatusUnsupported
		})
		ui.Checkbox(st.legacyExtras, c.trPeek("settings.integration.legacyExtras")).Key("integration-legacyextras").Disabled(func() bool {
			return st.facade == nil || !st.ready.Get() || !st.enable.Get() || !st.contextMenu.Get() || st.state.Get().ContextMenu.Status == integration.StatusUnsupported
		})
		ui.Text(c.tf("settings.integration.legacyNote")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.MaxLines(3))
		ui.Divider()
		ui.Text(c.tf("settings.integration.commandsTitle")).Style(s.FontWeight(s.Medium))
		ui.Text(c.tf("settings.integration.commandsNote")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.MaxLines(3))
		ui.Watch(func() bool { return st.legacyExtras.Get() }, func(_, next bool) {
			if st.legacyExtras.Peek() {
				return
			}
			for _, row := range st.commands {
				if row.LegacyOnly {
					row.Signal.Set(false)
				}
			}
		})
		ui.Watch(func() string {
			desired := st.desiredTracking()
			sig, err := integrationDesiredSignature(desired)
			if err != nil {
				return ""
			}
			return sig
		}, func(prev, next string) {
			if prev == next || prev == "" {
				return
			}
			if st.pendingKind != "" {
				st.clearPendingPlan()
				st.planErr.Set(c.trPeek("settings.integration.error.desiredChanged"))
			}
		})
		for _, group := range st.groups {
			ui.Text(c.shellLabelText(group.Label, ShellLabel{})).Style(s.FontSize(12), s.FontWeight(s.Medium))
			for _, row := range group.Commands {
				ui.Checkbox(row.Signal, c.integrationCommandLabel(row)).Key("integration-cmd-" + row.ID).Disabled(func() bool {
					return st.facade == nil || !st.ready.Get() || !st.enable.Get() || !st.contextMenu.Get() || (row.LegacyOnly && !st.legacyExtras.Get())
				})
			}
		}
		ui.Divider()
		ui.Text(c.tf("settings.integration.planPendingNote")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.MaxLines(3))
		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.Button(c.tf("settings.integration.refresh")).Key("integration-refresh").Disabled(func() bool {
				return st.facade == nil || st.loading.Get() || st.planBusy.Get() || st.opBusy.Get()
			}).OnClick(func() { c.refreshIntegration(st) })
			ui.Button(c.tf("settings.integration.reload")).Key("integration-reload").Disabled(func() bool {
				return st.facade == nil || !st.ready.Get() || st.loading.Get() || st.planBusy.Get() || st.opBusy.Get()
			}).OnClick(func() { c.reloadIntegration(st) })
		})
		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.Button(c.tf("settings.integration.planGenerate")).Key("integration-plan").Disabled(func() bool {
				return st.facade == nil || !st.ready.Get() || st.planBusy.Get() || st.opBusy.Get()
			}).OnClick(func() { c.generateIntegrationPlan(st) })
			ui.Button(c.tf("settings.integration.cleanupGenerate")).Key("integration-cleanup-plan").Disabled(func() bool {
				return st.facade == nil || !st.ready.Get() || st.planBusy.Get() || st.opBusy.Get()
			}).OnClick(func() { c.generateIntegrationCleanupPlan(st) })
		})
		ui.Show(func() bool { return st.platform.Get() == "darwin" }, func() {
			ui.Button(c.tf("settings.integration.registrationGenerate")).Key("integration-registration-plan").Disabled(func() bool {
				return st.facade == nil || !st.ready.Get() || !st.coreCleanupDone.Get() || st.planBusy.Get() || st.opBusy.Get()
			}).OnClick(func() { c.generateIntegrationRegistrationPlan(st) })
			ui.Text(c.tf("settings.integration.regNote")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.MaxLines(3))
		})
		ui.Show(func() bool { return st.planErr.Get() != "" }, func() {
			ui.Text(func() string { return st.planErr.Get() }).Style(s.FontSize(12), s.TextColor(s.Palette.Danger), s.MaxLines(5))
		})
		ui.Show(func() bool { return st.planDigest.Get() != "" }, func() {
			ui.Text(func() string { return st.planTitle.Get() }).Style(s.FontWeight(s.Medium))
			ui.Text(func() string { return c.tr("settings.integration.planDigest", st.planDigest.Get()) }).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.MaxLines(2))
			ui.Text(func() string { return st.planSummary.Get() }).Style(s.FontSize(12), s.MaxLines(14))
			ui.Checkbox(st.planAck, c.trPeek("settings.integration.planAck")).Key("integration-plan-ack")
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.PrimaryButton(c.tf("settings.integration.planConfirm")).Key("integration-plan-confirm").Disabled(func() bool {
					return !st.planAck.Get() || st.opBusy.Get() || st.planBusy.Get()
				}).OnClick(func() { c.confirmIntegrationPlan(st) })
				ui.Button(c.tf("settings.integration.planCancel")).Key("integration-plan-cancel").Disabled(func() bool {
					return st.opBusy.Get()
				}).OnClick(func() { c.cancelIntegrationPlan(st) })
			})
		})
		ui.Show(func() bool { return st.planBusy.Get() || st.opBusy.Get() }, func() {
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Text(c.tf("settings.integration.working")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
				ui.Show(func() bool { return st.opBusy.Get() }, func() {
					ui.Button(c.tf("settings.integration.cancelOperation")).Key("integration-cancel-op").OnClick(func() { c.cancelIntegrationOperation(st) })
				})
			})
		})
		ui.Show(st.resultShown, func() {
			ui.Divider()
			ui.Text(func() string { return st.resultTitle.Get() }).Style(s.FontWeight(s.Medium))
			ui.Text(func() string { return st.resultBody.Get() }).Style(s.FontSize(12), s.MaxLines(14))
			ui.Show(func() bool { return st.resultErr.Get() != "" }, func() {
				ui.Text(func() string { return st.resultErr.Get() }).Style(s.FontSize(12), s.TextColor(s.Palette.Danger), s.MaxLines(5))
			})
		})
		c.integrationRetainedTargets()
	})
}

func (c *Controller) integrationRetainedTargets() {
	ui.Divider()
	ui.Text(c.tf("settings.integration.retainedTitle")).Style(s.FontWeight(s.Medium))
	ui.Checkbox(ui.NewSignal(false), c.trPeek("settings.integration.extractOnOpen")).Disabled(true)
	ui.Text(c.tf("settings.integration.extractOnOpenNote")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.MaxLines(3))
	ui.Text(c.tf("settings.integration.zone")).Style(s.FontWeight(s.Medium))
	ui.Text(c.tf("settings.integration.zoneNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.MaxLines(3))
	ui.Button(c.tf("settings.integration.defaultHow")).Disabled(true)
	ui.Text(c.tf("settings.integration.defaultNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.MaxLines(3))
	ui.Text(c.tf("settings.integration.unavailable")).Style(s.FontSize(12), s.TextColor(s.Palette.Warning), s.MaxLines(3))
}

// integrationPageView is a small test seam: it renders only the integration
// page inside a standalone column without the rest of the settings dialog.
func integrationPageView(ctrl *Controller) func() {
	return func() {
		ctrl.ui = ui.Current()
		ui.Current().SetThemes(appLightTheme, appDarkTheme)
		ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Padding(16)).Children(func() {
				ui.Show(ctrl.settingsOpen, func() { ctrl.integrationSettingsView() })
			})
		})
	}
}
