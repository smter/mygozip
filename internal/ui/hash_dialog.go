package appui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/task"
)

// Hash commands run through the single command catalog and the app service.
// The UI never invents an algorithm list: command IDs come from the registry,
// HashOptions are derived from archive.DefaultCatalog().HashSpec, and every
// availability answer is resolved against the live runtime hashers. Files,
// recursive folders and raw archive bytes selected in a filesystem pane are
// hashed through App.Plan and App.SubmitBatch; archive-internal entries are
// virtual items and are refused here until the engine exposes per-entry
// hashing (see ticket 98 for the full pending core and UI scope).

type hashState struct {
	overwriteOpen *ui.Signal[bool]
	overwriteForm *hashOverwriteForm
	resultsOpen   *ui.Signal[bool]
	resultsTask   string
}

// hashState returns this controller's hash dialog state. The state is owned by
// the Controller (see Controller.hashUI), created and used only on the UI
// thread, and dropped by Controller.Close through closeHashState; no package
// level registry keeps a closed controller or its dialog signals reachable.
// A closed controller never creates or exposes hash state again.
func (c *Controller) hashState() *hashState {
	if c.closed {
		return nil
	}
	if c.hashUI == nil {
		c.hashUI = &hashState{
			overwriteOpen: ui.NewSignal(false),
			resultsOpen:   ui.NewSignal(false),
		}
	}
	return c.hashUI
}

// closeHashState runs on the UI thread from Controller.Close. It drops the
// transient forms, task reference and dialog signals so a closed window keeps
// no disposed hash signals reachable from the controller.
func (c *Controller) closeHashState() {
	st := c.hashUI
	if st == nil {
		return
	}
	st.overwriteForm = nil
	st.resultsTask = ""
	st.overwriteOpen = nil
	st.resultsOpen = nil
	c.hashUI = nil
}

type hashOverwriteForm struct {
	commandID command.ID
	p         *Pane
	req       archive.Request
	sel       command.Selection
	source    string
	target    string
	// targetIdentity is the Plan-observed identity of the regular target shown
	// in this confirmation. Empty means the target is not a replaceable regular
	// file (or disappeared after a refresh); it is never filled by UI lstat.
	targetIdentity *ui.Signal[string]
	// notice reports a refreshed target identity, a non-regular target or a
	// target that disappeared. It is separate from the red error signal.
	notice *ui.Signal[string]
	batch  task.BatchID
	busy   *ui.Signal[bool]
	err    *ui.Signal[string]
}

// isHashCommand reports whether id is one of the catalog hash commands. New
// decisions about what is enabled still belong to command.Registry, not here.
func isHashCommand(id command.ID) bool {
	switch id {
	case command.IDArchiveHashCRC32, command.IDArchiveHashCRC64, command.IDArchiveHashSHA1,
		command.IDArchiveHashSHA256, command.IDArchiveHashAll, command.IDArchiveHashSHA256ToFile,
		command.IDArchiveTestChecksum:
		return true
	}
	return false
}

// buildHashRequest mirrors the registry request template while taking the
// algorithm and mode from the catalog HashSpec. It never hardcodes a hasher
// name; the "*" placeholder is only used when the catalog says the command
// hashes every live runtime algorithm.
func buildHashRequest(algorithm archive.HashAlgorithm, items []item) (archive.Request, archive.HashSpec, bool) {
	spec, ok := archive.DefaultCatalog().HashSpec(algorithm)
	if !ok || spec.Mode == "" {
		return archive.Request{}, archive.HashSpec{}, false
	}
	h := &archive.HashOptions{Mode: spec.Mode}
	switch spec.Mode {
	case archive.HashModeDigest:
		if len(items) == 0 {
			return archive.Request{}, archive.HashSpec{}, false
		}
		if spec.All {
			h.Algorithms = []archive.HashName{archive.HashAllName}
		} else {
			h.Algorithms = append([]archive.HashName(nil), spec.Algorithms...)
		}
		h.Recursive = true
		inputs := make([]string, 0, len(items))
		for _, it := range items {
			inputs = append(inputs, it.Path)
		}
		return archive.Request{Operation: archive.OperationHash, Inputs: inputs, Hash: h}, spec, true
	case archive.HashModeChecksumFile:
		if len(items) != 1 || items[0].IsDir {
			return archive.Request{}, archive.HashSpec{}, false
		}
		h.Algorithms = append([]archive.HashName(nil), spec.Algorithms...)
		return archive.Request{Operation: archive.OperationHash, Inputs: []string{items[0].Path}, Hash: h}, spec, true
	case archive.HashModeVerifyChecksum:
		if len(items) != 1 || items[0].IsDir {
			return archive.Request{}, archive.HashSpec{}, false
		}
		return archive.Request{Operation: archive.OperationHash, Inputs: []string{items[0].Path}, Hash: h}, spec, true
	}
	return archive.Request{}, archive.HashSpec{}, false
}

// startHashOperation plans and submits one catalog hash command for the
// filesystem selection. It is only reached for commands the registry already
// resolved as available; the archive guard is defensive and never turns a
// virtual entry into a filesystem path.
func (c *Controller) startHashOperation(p *Pane, id command.ID, algorithm archive.HashAlgorithm) {
	if p == nil || !isHashCommand(id) {
		return
	}
	snap := p.snapPeek()
	if snap.Loc.kind != locFS {
		c.showAlert("reason.stageDeferred", c.hiPeek("hash.archiveGuard"))
		return
	}
	c.startHashOperationFor(p, id, algorithm, p.chosenItems(), p.selection())
}

// startHashOperationFor plans and submits one catalog hash command for an
// explicit path selection. It never reads the active pane's selection; the
// caller has already resolved the command against the same selection.
func (c *Controller) startHashOperationFor(p *Pane, id command.ID, algorithm archive.HashAlgorithm, items []item, sel command.Selection) {
	if p == nil || !isHashCommand(id) {
		return
	}
	req, spec, ok := buildHashRequest(algorithm, items)
	if !ok {
		c.showAlert("reason.unavailable", c.trPeek("reason.selection"))
		return
	}
	batch := c.newBatchID()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		plan, err := c.svc.Plan(ctx, req)
		if err != nil {
			c.post(func() {
				key, detail := errorInfo(err)
				c.showAlert(key, detail)
			})
			return
		}
		if spec.Mode == archive.HashModeChecksumFile && planHasWarning(plan, "targetExists") {
			target := filepath.Join(plan.Target.Root, plan.Target.Name)
			source := req.Inputs[0]
			c.post(func() {
				st := c.hashState()
				if st == nil {
					return
				}
				st.overwriteForm = &hashOverwriteForm{
					commandID: id, p: p, req: req, sel: sel, source: source, target: target, batch: batch,
					targetIdentity: ui.NewSignal(plan.Target.ExistingIdentity), notice: ui.NewSignal(""),
					busy: ui.NewSignal(false), err: ui.NewSignal(""),
				}
				st.overwriteOpen.Set(true)
			})
			return
		}
		intents := []app.JobIntent{{BatchID: batch, CommandID: id, Plan: plan}}
		if _, err := c.svc.SubmitBatch(intents); err != nil {
			c.post(func() {
				key, detail := errorInfo(err)
				c.showAlert(key, detail)
			})
			return
		}
		c.post(func() { c.hashSubmitted(id) })
	}()
}

func planHasWarning(plan archive.OperationPlan, code string) bool {
	for _, w := range plan.Warnings {
		if w.Code == code {
			return true
		}
	}
	return false
}

func (c *Controller) hashSubmitted(id command.ID) {
	if c.closed {
		return
	}
	c.refreshTasks()
	c.taskOpen.Set(true)
	c.toast("toast.taskQueued", c.trPeek(cmdLabelKey(string(id))))
}

// resolveHashSelection re-checks one hash command for the selection and
// request captured when it started, so a dialog action can never submit after
// the gate, the runtime hashers or the selection became unusable.
func (c *Controller) resolveHashSelection(id command.ID, sel command.Selection) (command.Invocation, error) {
	ctx := command.Context{Selection: sel, Params: command.Params{}, Options: c.baseOptions()}
	return c.svc.ResolveCommand(id, ctx)
}

func (c *Controller) hashUnavailableText(inv command.Invocation, err error) string {
	if err != nil {
		return err.Error()
	}
	if !inv.Present || !inv.Availability.Available {
		return c.hiPeek("hash.err.unavailable", c.trPeek(reasonKey(inv.Availability.Reason)))
	}
	return ""
}

func (c *Controller) hashErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	key, detail := errorInfo(err)
	if key == "err.unknown" {
		return c.hiPeek("hash.err.detail", detail)
	}
	return c.trPeek(key)
}

// submitHashOverwrite re-plans the generated checksum target with the explicit
// Replace policy only after the user confirmed it in the dialog. Ask remains
// the default: without that confirmation nothing is submitted.
func (c *Controller) submitHashOverwrite(form *hashOverwriteForm) {
	if form == nil || form.busy.Peek() {
		return
	}
	st := c.hashState()
	if st == nil {
		return
	}
	expected := form.targetIdentity.Peek()
	if expected == "" {
		form.err.Set(c.hiPeek("hash.overwrite.notRegular"))
		return
	}
	inv, err := c.resolveHashSelection(form.commandID, form.sel)
	if err != nil || !inv.Present || !inv.Availability.Available {
		form.err.Set(c.hashUnavailableText(inv, err))
		return
	}
	req := form.req
	req.Overwrite = archive.OverwriteReplace
	req.ExpectedTargetIdentity = expected
	req.ExpectedAbsent = false
	form.err.Set("")
	form.busy.Set(true)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		plan, planErr := c.svc.Plan(ctx, req)
		if planErr != nil {
			askReq := form.req
			askReq.Overwrite = archive.OverwriteAsk
			askReq.ExpectedTargetIdentity = ""
			askReq.ExpectedAbsent = false
			askPlan, askErr := c.svc.Plan(ctx, askReq)
			c.post(func() {
				if st.overwriteForm != form {
					return
				}
				form.busy.Set(false)
				c.finishHashReplaceFailure(form, expected, planErr, askPlan, askErr)
			})
			return
		}
		if plan.Target.ExistingIdentity == "" || plan.Target.ExistingIdentity != expected {
			c.post(func() {
				if st.overwriteForm != form {
					return
				}
				form.busy.Set(false)
				form.targetIdentity.Set(plan.Target.ExistingIdentity)
				form.notice.Set(c.hiPeek("hash.overwrite.changed"))
				form.err.Set("")
			})
			return
		}
		intents := []app.JobIntent{{BatchID: form.batch, CommandID: form.commandID, Plan: plan}}
		if _, submitErr := c.svc.SubmitBatch(intents); submitErr != nil {
			c.post(func() {
				if st.overwriteForm != form {
					return
				}
				form.busy.Set(false)
				form.err.Set(c.hashErrorMessage(submitErr))
			})
			return
		}
		c.post(func() {
			if st.overwriteForm == form {
				form.busy.Set(false)
				st.overwriteOpen.Set(false)
			}
			c.hashSubmitted(form.commandID)
		})
	}()
}

// finishHashReplaceFailure refreshes the target shown by the dialog after a
// Replace Plan failed. It never submits: a changed regular target must be
// reviewed and Replace clicked again by the user. A vanished target is only
// reported (not auto-created), and a non-regular target disables Replace.
func (c *Controller) finishHashReplaceFailure(form *hashOverwriteForm, expected string, planErr error, askPlan archive.OperationPlan, askErr error) {
	if form == nil {
		return
	}
	if askErr != nil {
		form.notice.Set("")
		form.err.Set(c.hashErrorMessage(planErr))
		return
	}
	if !planHasWarning(askPlan, "targetExists") {
		form.targetIdentity.Set("")
		form.notice.Set(c.hiPeek("hash.overwrite.targetGone"))
		form.err.Set("")
		return
	}
	pin := askPlan.Target.ExistingIdentity
	if pin == "" {
		form.targetIdentity.Set("")
		form.notice.Set(c.hiPeek("hash.overwrite.notRegular"))
		form.err.Set("")
		return
	}
	if pin != expected {
		form.targetIdentity.Set(pin)
		form.notice.Set(c.hiPeek("hash.overwrite.changed"))
		form.err.Set("")
		return
	}
	form.notice.Set("")
	form.err.Set(c.hashErrorMessage(planErr))
}

// mountHashDialogs is called once from the main view. The dialogs read their
// forms from the controller-owned hash state created for this window.
func (c *Controller) mountHashDialogs() {
	st := c.hashState()
	if st == nil {
		return
	}
	c.hashOverwriteDialog(st)
	c.hashResultsDialog(st)
}

func (c *Controller) hashOverwriteDialog(st *hashState) {
	ui.Dialog(st.overwriteOpen, func(panel ui.Element) {
		form := st.overwriteForm
		if form == nil {
			return
		}
		ui.OnCleanup(func() {
			if st.overwriteForm == form {
				st.overwriteForm = nil
			}
		})
		panel.Style(s.Width(640), s.MaxHeight(560)).Label(c.hiPeek("hash.overwrite.title"))
		ui.Column().Style(s.Gap(10)).Children(func() {
			ui.Text(c.hiPeek("hash.overwrite.title")).Style(s.FontSize(17), s.FontWeight(s.Semibold))
			ui.Text(c.hiPeek("hash.overwrite.target")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			ui.Text(form.target).Style(s.FontSize(12), s.SingleLine(true)).Tooltip(form.target)
			ui.Text(c.hiPeek("hash.overwrite.source")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			ui.Text(form.source).Style(s.FontSize(12), s.SingleLine(true)).Tooltip(form.source)
			ui.Show(func() bool { return form.targetIdentity.Get() != "" }, func() {
				ui.Text(c.hiPeek("hash.overwrite.targetIdentity")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
				ui.Text(func() string { return form.targetIdentity.Get() }).Style(s.FontSize(12), s.SingleLine(true)).TooltipTruncated()
			})
			ui.Text(c.hiPeek("hash.overwrite.explain")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			ui.Show(func() bool { return form.targetIdentity.Get() == "" && form.notice.Get() == "" }, func() {
				ui.Text(c.hiPeek("hash.overwrite.notRegular")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			})
			ui.Show(func() bool { return form.notice.Get() != "" }, func() {
				ui.Text(func() string { return form.notice.Get() }).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			})
			ui.Show(func() bool { return form.err.Get() != "" }, func() {
				ui.Text(func() string { return form.err.Get() }).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			})
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				ui.Button(c.tf("dlg.cancel")).Key("hash-overwrite-cancel").OnClick(func() { st.overwriteOpen.Set(false) })
				ui.PrimaryButton(func() string { return c.hiTr("hash.overwrite.replace") }).Key("hash-overwrite-replace").Disabled(func() bool { return form.busy.Get() || form.targetIdentity.Get() == "" }).OnClick(func() { c.submitHashOverwrite(form) })
			})
		})
	})
}

func (c *Controller) openHashResults(taskID string) {
	st := c.hashState()
	if st == nil {
		return
	}
	st.resultsTask = taskID
	st.resultsOpen.Set(true)
}

func (c *Controller) hashTaskView(taskID string) (app.TaskView, bool) {
	for _, v := range c.tasks.Peek() {
		if v.ID == taskID {
			return v, true
		}
	}
	return app.TaskView{}, false
}

func (c *Controller) copyHashTaskByID(taskID string) {
	v, ok := c.hashTaskView(taskID)
	if !ok || v.Result == nil {
		c.toast("toast.nothingToDo")
		return
	}
	c.copyToClipboard(c.hashTaskText(v))
	c.toast("toast.copied")
}

func (c *Controller) revealHashArtifact(path string) {
	if path == "" {
		c.toast("toast.nothingToDo")
		return
	}
	if err := c.svc.Reveal(path); err != nil {
		c.showAlert("err.reveal", err.Error())
	}
}

func (c *Controller) hashResultsDialog(st *hashState) {
	ui.Dialog(st.resultsOpen, func(panel ui.Element) {
		ui.OnCleanup(func() { st.resultsTask = "" })
		taskID := st.resultsTask
		v, ok := c.hashTaskView(taskID)
		panel.Style(s.Width(760), s.MaxHeight(700)).Label(c.hiPeek("hash.results.title"))
		if !ok || v.Result == nil {
			ui.Column().Style(s.Gap(10)).Children(func() {
				ui.Text(c.hiPeek("hash.results.title")).Style(s.FontSize(17), s.FontWeight(s.Semibold))
				ui.Text(c.hiPeek("hash.results.gone")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
				ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
					ui.Button(c.tf("dlg.close")).OnClick(func() { st.resultsOpen.Set(false) })
				})
			})
			return
		}
		ui.Column().Style(s.Gap(10)).Children(func() {
			ui.Text(c.trPeek(taskCommandLabelKey(v.CommandID))+" · "+c.trPeek(taskStateKey(v.State))).Style(s.FontSize(17), s.FontWeight(s.Semibold))
			ui.ScrollView().Style(s.MaxHeight(480), s.MinHeight(120)).Children(func() {
				ui.Column().Style(s.Gap(8)).Children(func() {
					c.hashResultsBody(v)
				})
			})
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				ui.Button(func() string { return c.hiTr("hash.results.copyAll") }).Key("hash-results-copy-all").OnClick(func() {
					c.copyToClipboard(c.hashTaskText(v))
					c.toast("toast.copied")
				})
				ui.Button(c.tf("dlg.close")).Key("hash-results-close").OnClick(func() { st.resultsOpen.Set(false) })
			})
		})
	})
}

func (c *Controller) hashResultsBody(v app.TaskView) {
	r := v.Result
	if r == nil {
		ui.Text(c.hiPeek("hash.results.none")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		return
	}
	if rk := r.Checksum; rk != nil {
		ui.Text(c.hiPeek("hash.results.checksumFile")+": "+rk.File).Style(s.FontSize(12), s.SingleLine(true)).Tooltip(rk.File)
		ui.Text(c.hashCountsText(rk)).Style(s.FontSize(12), s.FontWeight(s.Medium))
		for _, e := range rk.Entries {
			e := e
			ui.Column().Style(s.Gap(1)).Children(func() {
				ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
					ui.Text(c.hashStatusLabel(e.Status)).Style(s.FontSize(11), s.FontWeight(s.Semibold), s.TextColor(hashStatusColor(e.Status)))
					ui.Text(e.Path).Style(s.FontSize(12), s.SingleLine(true)).Tooltip(e.Path)
					ui.Text(e.Algorithm).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
				})
				if e.Expected != "" || e.Actual != "" {
					ui.Text(func() string {
						parts := make([]string, 0, 2)
						if e.Expected != "" {
							parts = append(parts, c.hiPeek("hash.expected")+"="+e.Expected)
						}
						if e.Actual != "" {
							parts = append(parts, c.hiPeek("hash.actual")+"="+e.Actual)
						}
						return strings.Join(parts, " · ")
					}).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
				}
				if e.Message != "" {
					ui.Text(e.Message).Style(s.FontSize(11), s.TextColor(s.Palette.Warning))
				}
			})
		}
	}
	for i, f := range r.Hashes {
		i, f := i, f
		ui.Column().Style(s.Gap(2)).Children(func() {
			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				ui.Text(f.Path).Style(s.FontSize(12), s.FontWeight(s.Medium), s.SingleLine(true)).Tooltip(f.Path)
				ui.Text(formatSize(f.Size)).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
			})
			for j, d := range f.Digests {
				j, d := j, d
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					ui.Text(d.Algorithm).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.Width(110))
					ui.Text(d.Hex).Style(s.FontSize(12))
					ui.Button(func() string { return c.hiTr("hash.results.copyDigest") }).Key("hash-digest-copy-" + itoa(i) + "-" + itoa(j)).OnClick(func() {
						c.copyToClipboard(d.Hex)
						c.toast("toast.copied")
					})
				})
			}
		})
	}
	if len(r.Failures) > 0 {
		ui.Text(c.hiPeek("hash.results.failures")).Style(s.FontSize(12), s.FontWeight(s.Semibold))
		for _, f := range r.Failures {
			f := f
			ui.Text(func() string {
				text := f.Path + " · " + f.Code
				if f.Message != "" {
					text += " — " + f.Message
				}
				return text
			}).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
		}
	}
	for i, a := range r.Artifacts {
		i, a := i, a
		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.Text(c.hiPeek("hash.results.artifacts")+": "+a).Style(s.FontSize(12), s.SingleLine(true)).Tooltip(a)
			ui.Button(func() string { return c.hiTr("hash.results.copyPath") }).Key("hash-artifact-copy-" + itoa(i)).OnClick(func() {
				c.copyToClipboard(a)
				c.toast("toast.copied")
			})
			ui.Button(c.tf("tasks.reveal")).Key("hash-artifact-reveal-" + itoa(i)).OnClick(func() { c.revealHashArtifact(a) })
		})
	}
	if hint := c.hashWeakHint(r); hint != "" {
		ui.Text(hint).Style(s.FontSize(12), s.TextColor(s.Palette.Warning))
	}
	if r.Checksum == nil && len(r.Hashes) == 0 && len(r.Failures) == 0 && len(r.Artifacts) == 0 {
		ui.Text(c.hiPeek("hash.results.none")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
	}
}

// hashSummaryText is the compact terminal summary shown in the task row. It
// reads only the immutable TaskView snapshot; the separate results dialog shows
// every digest, entry, failure and artifact with copy and reveal actions.
func (c *Controller) hashSummaryText(v app.TaskView) string {
	if v.Result == nil {
		return ""
	}
	r := v.Result
	if rk := r.Checksum; rk != nil {
		parts := []string{c.hiPeek("hash.counts.ok", rk.OK)}
		if rk.Mismatch > 0 {
			parts = append(parts, c.hiPeek("hash.counts.mismatch", rk.Mismatch))
		}
		if rk.Missing > 0 {
			parts = append(parts, c.hiPeek("hash.counts.missing", rk.Missing))
		}
		if rk.Changed > 0 {
			parts = append(parts, c.hiPeek("hash.counts.changed", rk.Changed))
		}
		if rk.Unsupported > 0 {
			parts = append(parts, c.hiPeek("hash.counts.unsupported", rk.Unsupported))
		}
		if len(r.Failures) > 0 {
			parts = append(parts, c.hiPeek("hash.counts.failures", len(r.Failures)))
		}
		return strings.Join(parts, " · ")
	}
	if len(r.Hashes) > 0 {
		parts := make([]string, 0, 4)
		first := r.Hashes[0]
		if len(first.Digests) > 0 {
			parts = append(parts, first.Digests[0].Algorithm+": "+first.Digests[0].Hex)
		}
		more := len(first.Digests) - 1
		if more < 0 {
			more = 0
		}
		for _, other := range r.Hashes[1:] {
			more += len(other.Digests)
		}
		if more > 0 {
			parts = append(parts, c.hiPeek("hash.counts.more", more))
		}
		if len(r.Failures) > 0 {
			parts = append(parts, c.hiPeek("hash.counts.failures", len(r.Failures)))
		}
		return strings.Join(parts, " · ")
	}
	if len(r.Failures) > 0 {
		return c.hiPeek("hash.counts.failures", len(r.Failures))
	}
	return ""
}

func (c *Controller) hashCountsText(rk *archive.ChecksumReport) string {
	if rk == nil {
		return ""
	}
	parts := []string{c.hiPeek("hash.counts.ok", rk.OK)}
	if rk.Mismatch > 0 {
		parts = append(parts, c.hiPeek("hash.counts.mismatch", rk.Mismatch))
	}
	if rk.Missing > 0 {
		parts = append(parts, c.hiPeek("hash.counts.missing", rk.Missing))
	}
	if rk.Changed > 0 {
		parts = append(parts, c.hiPeek("hash.counts.changed", rk.Changed))
	}
	if rk.Unsupported > 0 {
		parts = append(parts, c.hiPeek("hash.counts.unsupported", rk.Unsupported))
	}
	return strings.Join(parts, " · ")
}

func (c *Controller) hashStatusLabel(st archive.ChecksumStatus) string {
	return c.hiPeek("hash.status." + string(st))
}

func hashStatusColor(st archive.ChecksumStatus) s.Color {
	switch st {
	case archive.ChecksumOK:
		return s.Palette.Success
	case archive.ChecksumMismatch, archive.ChecksumChanged:
		return s.Palette.Danger
	case archive.ChecksumMissing, archive.ChecksumUnsupported:
		return s.Palette.Warning
	}
	return s.Palette.TextMuted
}

// weakHashAlgorithm classifies well-known checksums that detect accidental
// corruption but are not collision resistant. It is a security hint, not a
// capability list: availability always comes from the live runtime hashers.
func weakHashAlgorithm(name string) bool {
	n := strings.ToUpper(name)
	n = strings.ReplaceAll(n, "-", "")
	n = strings.ReplaceAll(n, "_", "")
	switch n {
	case "CRC32", "CRC64", "MD2", "MD4", "MD5", "SHA1":
		return true
	}
	return false
}

func (c *Controller) hashWeakHint(r *archive.RunResult) string {
	if r == nil {
		return ""
	}
	seen := map[string]bool{}
	var names []string
	add := func(name string) {
		if !weakHashAlgorithm(name) {
			return
		}
		key := strings.ToLower(name)
		if seen[key] {
			return
		}
		seen[key] = true
		names = append(names, name)
	}
	for _, f := range r.Hashes {
		for _, d := range f.Digests {
			add(d.Algorithm)
		}
	}
	if r.Checksum != nil {
		for _, e := range r.Checksum.Entries {
			add(e.Algorithm)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return c.hiPeek("hash.weak.note", strings.Join(names, ", "))
}

// hashTaskText is the plain-text form of one terminal hash task used by the
// task row Copy action and the results dialog Copy all action. It never
// includes a password (hash requests carry none) or file contents.
func (c *Controller) hashTaskText(v app.TaskView) string {
	var b strings.Builder
	b.WriteString(c.trPeek(taskCommandLabelKey(v.CommandID)))
	b.WriteString(" · ")
	b.WriteString(c.trPeek(taskStateKey(v.State)))
	r := v.Result
	if r == nil {
		return b.String()
	}
	b.WriteString("\n")
	counts := ""
	if rk := r.Checksum; rk != nil {
		b.WriteString(c.hiPeek("hash.results.checksumFile") + ": " + rk.File + "\n")
		counts = c.hashCountsText(rk)
	}
	// Copy text keeps the aggregate failure count next to the per-status
	// counts (for verify and digest failures alike) while the per-entry and
	// per-failure detail lines below stay in place.
	if len(r.Failures) > 0 {
		if counts != "" {
			counts += " · "
		}
		counts += c.hiPeek("hash.counts.failures", len(r.Failures))
	}
	if counts != "" {
		b.WriteString(counts + "\n")
	}
	if rk := r.Checksum; rk != nil {
		for _, e := range rk.Entries {
			b.WriteString("[" + c.hashStatusLabel(e.Status) + "] " + e.Path + " · " + e.Algorithm)
			if e.Expected != "" {
				b.WriteString(" · " + c.hiPeek("hash.expected") + "=" + e.Expected)
			}
			if e.Actual != "" {
				b.WriteString(" · " + c.hiPeek("hash.actual") + "=" + e.Actual)
			}
			if e.Message != "" {
				b.WriteString(" · " + e.Message)
			}
			b.WriteString("\n")
		}
	}
	for _, f := range r.Hashes {
		b.WriteString("[" + c.hiPeek("hash.results.file") + "] " + f.Path + " (" + formatSize(f.Size) + ")\n")
		for _, d := range f.Digests {
			b.WriteString("  " + d.Algorithm + ": " + d.Hex + "\n")
		}
	}
	for _, f := range r.Failures {
		b.WriteString("[" + c.hiPeek("hash.results.failures") + "] " + f.Path + " · " + f.Code)
		if f.Message != "" {
			b.WriteString(": " + f.Message)
		}
		b.WriteString("\n")
	}
	for _, a := range r.Artifacts {
		b.WriteString("[" + c.hiPeek("hash.results.artifacts") + "] " + a + "\n")
	}
	if hint := c.hashWeakHint(r); hint != "" {
		b.WriteString(hint + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// hashMessages holds the hash dialog and result strings next to the UI that
// uses them, so the shared messages table stays owned by its existing users.
var hashMessages = map[string][2]string{
	"hash.archiveEntryUnsupported":  {"归档内条目暂不支持哈希", "Archive entries are not hashable yet"},
	"hash.archiveGuard":             {"归档内条目不是文件系统路径，不能作为哈希输入；当前只支持文件系统文件、递归文件夹和归档文件原始字节，归档内条目哈希待后续实现。", "Archive entries are not filesystem paths and cannot be hashed. This build hashes filesystem files, recursive folders and raw archive bytes; hashing archive-internal entries is not implemented yet."},
	"hash.overwrite.title":          {"校验和文件已存在", "Checksum file already exists"},
	"hash.overwrite.target":         {"将替换的目标：", "Target to replace:"},
	"hash.overwrite.source":         {"校验源文件：", "Source file:"},
	"hash.overwrite.targetIdentity": {"本次确认锁定的目标文件身份：", "Target file identity pinned for this confirmation:"},
	"hash.overwrite.explain":        {"替换会用新计算的 SHA-256 校验和原子覆盖现有普通文件；本次确认锁定该目标文件的身份。若目标在确认后被换成另一个文件，则不会覆盖，你需要核对新文件后再次确认；源文件保持不变，也不会删除其他内容。在同一文件上原地修改内容不会改变其身份。", "Replace atomically overwrites the existing regular file with the newly computed SHA-256 checksum. This confirmation pins the target file's identity; if the target is replaced by a different file, nothing is overwritten and you must review the new file and confirm again. The source file is unchanged and nothing else is deleted. In-place changes to the same file do not change its identity."},
	"hash.overwrite.changed":        {"目标在确认后发生了变化。请核对新的目标身份，再次点击“替换”以确认。", "The target changed after this dialog opened. Review the new target identity and click Replace again to confirm."},
	"hash.overwrite.notRegular":     {"目标不是普通文件（例如文件夹或符号链接），不会被替换。", "The target is not a regular file (for example a folder or symbolic link) and will not be replaced."},
	"hash.overwrite.targetGone":     {"目标文件已不存在；请取消并重新运行命令以生成新的校验和文件。", "The target file no longer exists; cancel and run the command again to create a new checksum file."},
	"hash.overwrite.replace":        {"替换", "Replace"},
	"hash.results.view":             {"查看结果", "View results"},
	"hash.results.copy":             {"复制结果", "Copy results"},
	"hash.results.title":            {"哈希与校验结果", "Hash and checksum results"},
	"hash.results.gone":             {"任务结果已不可用。", "The task result is no longer available."},
	"hash.results.checksumFile":     {"校验和文件", "Checksum file"},
	"hash.results.failures":         {"失败项", "Failures"},
	"hash.results.artifacts":        {"产物", "Artifacts"},
	"hash.results.copyAll":          {"复制全部", "Copy all"},
	"hash.results.copyPath":         {"复制路径", "Copy path"},
	"hash.results.copyDigest":       {"复制", "Copy"},
	"hash.results.file":             {"文件", "File"},
	"hash.results.none":             {"没有可显示的哈希结果。", "No hash result to show."},
	"hash.counts.ok":                {"成功 %d", "OK %d"},
	"hash.counts.mismatch":          {"不匹配 %d", "Mismatch %d"},
	"hash.counts.missing":           {"缺失 %d", "Missing %d"},
	"hash.counts.changed":           {"已变化 %d", "Changed %d"},
	"hash.counts.unsupported":       {"不支持 %d", "Unsupported %d"},
	"hash.counts.failures":          {"失败项 %d", "Failures %d"},
	"hash.counts.more":              {"另有 %d 项", "%d more"},
	"hash.status.ok":                {"一致", "OK"},
	"hash.status.mismatch":          {"不匹配", "Mismatch"},
	"hash.status.missing":           {"缺失", "Missing"},
	"hash.status.changed":           {"已变化", "Changed"},
	"hash.status.unsupported":       {"不支持", "Unsupported"},
	"hash.expected":                 {"期望", "expected"},
	"hash.actual":                   {"实际", "actual"},
	"hash.weak.note":                {"弱校验算法（%s）只适合发现意外损坏，不能抵御有意篡改；安全场景请改用 SHA-256 或更强的哈希。", "Weak checksums (%s) only detect accidental corruption and are not safe against deliberate tampering; use SHA-256 or a stronger hash for security."},
	"hash.err.unavailable":          {"当前不可用：%s", "Not available: %s"},
	"hash.err.detail":               {"操作失败：%s", "The operation failed: %s"},
}

func hiTranslate(lang, key string, args ...any) string {
	pair, ok := hashMessages[key]
	if !ok {
		return key
	}
	text := pair[1]
	if lang == langZh {
		text = pair[0]
	}
	if len(args) > 0 {
		return fmt.Sprintf(text, args...)
	}
	return text
}

// hiPeek translates without subscribing the caller; hiTr follows the language.
func (c *Controller) hiPeek(key string, args ...any) string {
	return hiTranslate(c.lang.Peek(), key, args...)
}

func (c *Controller) hiTr(key string, args ...any) string {
	return hiTranslate(c.lang.Get(), key, args...)
}
