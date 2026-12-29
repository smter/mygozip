package appui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/archive"
	"mygozip/internal/command"
)

// extractJob is one archive of an extract action.
type extractJob struct {
	archivePath string
	targetDir   string
	outputName  string
}

// extractRun is one batch extract action shared by the dialog and the direct
// Smart/Here/To commands. Passwords live here only while planning/submitting
// and are never stored in tasks or plans.
type extractRun struct {
	p          *Pane
	commandID  command.ID
	jobs       []extractJob
	layout     archive.ExtractLayout
	overwrite  archive.OverwritePolicy
	password   []byte
	reuseBatch bool
	openAfter  bool
	sel        *command.Selection
}

// extractForm holds the extract dialog's transient state.
type extractForm struct {
	p         *Pane
	commandID command.ID
	paths     []string
	// sel is the explicit path selection for a shell-triggered extract; nil
	// means the active pane's selection is the source.
	sel *command.Selection

	target     *ui.Signal[string]
	uniform    *ui.Signal[bool]
	layout     *ui.Signal[string]
	subName    *ui.Signal[string]
	overwrite  *ui.Signal[string]
	password   *ui.Signal[string]
	showPw     *ui.Signal[bool]
	reuse      *ui.Signal[bool]
	openFolder *ui.Signal[bool]
	busy       *ui.Signal[bool]
	preview    *ui.Signal[string]
	err        *ui.Signal[string]

	single        bool
	targetTouched bool
	previewSeq    int
}

func (f *extractForm) wipe() {
	if f != nil && f.password != nil {
		f.password.Set("")
	}
}

func (f *extractForm) layoutValue() archive.ExtractLayout {
	switch f.layout.Get() {
	case "here":
		return archive.ExtractHere
	case "to":
		return archive.ExtractTo
	}
	return archive.ExtractSmart
}

func (f *extractForm) overwriteValue() archive.OverwritePolicy {
	switch archive.OverwritePolicy(f.overwrite.Get()) {
	case archive.OverwriteReplace, archive.OverwriteSkip, archive.OverwriteAutoRename, archive.OverwriteRenameExisting:
		return archive.OverwritePolicy(f.overwrite.Get())
	}
	return archive.OverwriteAsk
}

// openExtractDialog builds the extract dialog for the selected archives or
// the currently open archive. Defaults: target = the archive's folder, folder
// handling = Smart (the documented product difference from the original
// target+subfolder default), overwrite = Ask.
func (c *Controller) openExtractDialog(p *Pane) {
	paths := c.selectionArchivePaths(p)
	if len(paths) == 0 {
		c.showAlert("reason.noArchive", "")
		return
	}
	c.openExtractDialogPaths(p, paths, nil)
}

// openExtractDialogPaths builds the extract dialog for explicit archive paths.
// A non-nil sel is used for command resolution so a shell request never
// depends on, or changes, the active pane's selection.
func (c *Controller) openExtractDialogPaths(p *Pane, paths []string, sel *command.Selection) {
	if len(paths) == 0 {
		c.showAlert("reason.noArchive", "")
		return
	}
	paths = append([]string(nil), paths...)
	form := &extractForm{
		p:          p,
		commandID:  command.IDArchiveExtract,
		paths:      paths,
		sel:        sel,
		single:     len(paths) == 1,
		target:     ui.NewSignal(""),
		uniform:    ui.NewSignal(false),
		layout:     ui.NewSignal("smart"),
		subName:    ui.NewSignal(""),
		overwrite:  ui.NewSignal(string(archive.OverwriteAsk)),
		password:   ui.NewSignal(""),
		showPw:     ui.NewSignal(false),
		reuse:      ui.NewSignal(false),
		openFolder: ui.NewSignal(false),
		busy:       ui.NewSignal(false),
		preview:    ui.NewSignal(""),
		err:        ui.NewSignal(""),
	}
	if form.single {
		form.target.Set(filepath.Dir(paths[0]))
		form.subName.Set(archiveBaseName(paths[0]))
	}
	c.extract = form
	c.extractOpen.Set(true)
	c.computeExtractPreview(form)
}

// extractJobs builds the jobs for the form as it currently stands. It returns
// a localized validation error when a required target or name is missing.
func (c *Controller) extractJobs(form *extractForm) ([]extractJob, string) {
	layout := form.layoutValue()
	uniform := form.single || form.uniform.Get()
	target := strings.TrimSpace(form.target.Get())
	if uniform {
		if target == "" {
			return nil, c.trPeek("extract.targetRequired")
		}
		if !filepath.IsAbs(target) {
			return nil, c.trPeek("extract.targetInvalid")
		}
		target = filepath.Clean(target)
	}
	sub := strings.TrimSpace(form.subName.Get())
	if layout == archive.ExtractTo && form.single {
		if sub == "" {
			return nil, c.trPeek("extract.subNameRequired")
		}
		if sub == "." || sub == ".." || strings.ContainsAny(sub, "/\\") {
			return nil, c.trPeek("extract.subNameRequired")
		}
	}
	jobs := make([]extractJob, 0, len(form.paths))
	for _, archivePath := range form.paths {
		dir := target
		if !uniform {
			dir = filepath.Dir(archivePath)
		}
		job := extractJob{archivePath: archivePath, targetDir: dir}
		if layout == archive.ExtractTo && form.single {
			job.outputName = sub
		}
		jobs = append(jobs, job)
	}
	return jobs, ""
}

func (c *Controller) extractRequest(job extractJob, layout archive.ExtractLayout, overwrite archive.OverwritePolicy) (archive.Request, error) {
	ref, err := archive.NewArchiveRef(job.archivePath)
	if err != nil {
		return archive.Request{}, err
	}
	return archive.Request{
		Operation:  archive.OperationExtract,
		Archive:    &ref,
		TargetDir:  job.targetDir,
		OutputName: job.outputName,
		Layout:     layout,
		Overwrite:  overwrite,
	}, nil
}

// planExtractJobs runs the real planner for every job. It returns the plans or
// the first error. The catalog/engine remains the single source of naming,
// smart placement and conflict warnings; nothing is predicted in the UI.
func (c *Controller) planExtractJobs(jobs []extractJob, layout archive.ExtractLayout, overwrite archive.OverwritePolicy, password []byte) ([]archive.OperationPlan, *app.BatchCredential, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var cred *app.BatchCredential
	if len(password) > 0 {
		cred = app.NewBatchCredential(password)
	}
	plans := make([]archive.OperationPlan, 0, len(jobs))
	for _, job := range jobs {
		req, err := c.extractRequest(job, layout, overwrite)
		if err != nil {
			if cred != nil {
				cred.Destroy()
			}
			return nil, nil, err
		}
		var plan archive.OperationPlan
		if cred != nil {
			plan, err = c.svc.Plan(ctx, req, cred)
		} else {
			plan, err = c.svc.Plan(ctx, req)
		}
		if err != nil {
			if cred != nil {
				cred.Destroy()
			}
			return nil, nil, err
		}
		plans = append(plans, plan)
	}
	return plans, cred, nil
}

// computeExtractPreview plans the current form off the UI thread and writes a
// short preview built only from the real Plan targets and warnings.
func (c *Controller) computeExtractPreview(form *extractForm) {
	form.previewSeq++
	seq := form.previewSeq
	form.preview.Set(c.trPeek("extract.previewPending"))
	jobs, msg := c.extractJobs(form)
	if msg != "" {
		form.preview.Set(msg)
		return
	}
	layout := form.layoutValue()
	overwrite := form.overwriteValue()
	pw := []byte(form.password.Peek())
	go func() {
		plans, cred, err := c.planExtractJobs(jobs, layout, overwrite, pw)
		if cred != nil {
			cred.Destroy()
		}
		text := c.extractPreviewText(cmplans(plans), layout, jobs, err)
		c.post(func() {
			if c.closed || form.previewSeq != seq || c.extract != form {
				return
			}
			form.preview.Set(text)
		})
	}()
}

func cmplans(plans []archive.OperationPlan) []archive.OperationPlan { return plans }

// extractPreviewText builds the output preview lines from real Plan targets and
// warnings. It never predicts a path the planner did not resolve.
func (c *Controller) extractPreviewText(plans []archive.OperationPlan, layout archive.ExtractLayout, jobs []extractJob, err error) string {
	if err != nil {
		if isPasswordRequired(err) {
			return c.trPeek("extract.previewPassword")
		}
		key, _ := errorInfo(err)
		return c.trPeek("extract.previewUnavailable", c.trPeek(key))
	}
	var lines []string
	for i, plan := range plans {
		root := plan.Target.Root
		out := root
		if plan.Target.Name != "" {
			out = filepath.Join(root, plan.Target.Name)
		}
		empty := false
		var warns []string
		for _, w := range plan.Warnings {
			if w.Code == "emptyArchive" {
				empty = true
				continue
			}
			warns = append(warns, c.warningText(w, plan.Format, ""))
		}
		var line string
		switch layout {
		case archive.ExtractHere:
			line = c.trPeek("extract.previewHere", out)
		case archive.ExtractTo:
			line = c.trPeek("extract.previewTo", out)
		default:
			if empty {
				line = c.trPeek("extract.previewSmartEmpty")
			} else {
				line = c.trPeek("extract.previewSmart", out)
			}
		}
		if len(jobs) > 1 {
			line = fmt.Sprintf("%s: %s", filepath.Base(jobs[i].archivePath), line)
		}
		if len(warns) > 0 {
			line += " · " + strings.Join(warns, " · ")
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n")
}

// computeExtractPreviewAgain re-plans after the password or layout changed.
// It is wired to the explicit refresh action and the password submit.
func (c *Controller) computeExtractPreviewAgain() {
	if c.extract != nil {
		c.computeExtractPreview(c.extract)
	}
}

// submitExtractDialog validates, plans against the real engine and submits the
// batch. With no verified GateExtractSafe it reports the honest unavailable
// reason after planning and writes nothing.
func (c *Controller) submitExtractDialog() {
	form := c.extract
	if form == nil || form.busy.Get() {
		return
	}
	c.computeExtractPreview(form)
	form.err.Set("")
	jobs, msg := c.extractJobs(form)
	if msg != "" {
		form.err.Set(msg)
		return
	}
	layout := form.layoutValue()
	overwrite := form.overwriteValue()
	pw := []byte(form.password.Get())
	reuse := form.reuse.Get()
	openAfter := form.openFolder.Get() && form.single
	// The gate is resolved on the UI thread before planning: a planning
	// success never bypasses an unverified safe-write gate, and signals are
	// only read on the main thread.
	var inv command.Invocation
	var rerr error
	if form.sel != nil {
		inv, rerr = c.resolveSelection(*form.sel, command.IDArchiveExtract, command.Params{}, c.baseOptions())
	} else {
		inv, rerr = c.resolve(form.p, command.IDArchiveExtract, command.Params{}, c.baseOptions())
	}
	if rerr != nil || !inv.Present || !inv.Availability.Available {
		reason := c.trPeek("reason.unavailable")
		if rerr == nil {
			reason = c.trPeek(reasonKey(inv.Availability.Reason))
		}
		form.err.Set(c.trPeek("extract.unavailableReason", reason))
		return
	}
	form.busy.Set(true)
	go func() {
		plans, cred, err := c.planExtractJobs(jobs, layout, overwrite, pw)
		if err != nil {
			c.post(func() {
				form.busy.Set(false)
				if isPasswordRequired(err) {
					form.err.Set(c.trPeek("extract.passwordRequired"))
					return
				}
				key, _ := errorInfo(err)
				form.err.Set(c.trPeek("extract.previewUnavailable", c.trPeek(key)))
			})
			return
		}
		c.post(func() {
			form.busy.Set(false)
			run := extractRun{p: form.p, commandID: command.IDArchiveExtract, jobs: jobs, layout: layout, overwrite: overwrite, openAfter: openAfter, sel: form.sel}
			if !c.finishExtractPlans(form, run, plans, cred, pw, reuse, true) {
				return
			}
		})
	}()
}

// finishExtractPlans submits a planned batch. It returns false when a submit
// error was shown and the dialog stays open. Credential ownership: a credential
// handed to SubmitBatch belongs to the service; on any earlier return it is
// destroyed here.
func (c *Controller) finishExtractPlans(form *extractForm, run extractRun, plans []archive.OperationPlan, cred *app.BatchCredential, pw []byte, reuse bool, fromDialog bool) bool {
	batchID := c.newBatchID()
	intents := make([]app.JobIntent, 0, len(plans))
	for i, plan := range plans {
		intents = append(intents, app.JobIntent{BatchID: batchID, CommandID: run.commandID, Plan: plan})
		_ = i
	}
	// Batch password reuse: a credential is passed to the whole batch only when
	// there is one task, or the user explicitly checked reuse inside this batch.
	passCred := cred
	if cred != nil && len(plans) > 1 && !reuse {
		cred.Destroy()
		passCred = nil
	}
	var opts []app.SubmitOptions
	if passCred != nil {
		opts = append(opts, app.SubmitOptions{Credential: passCred})
	}
	views, err := c.svc.SubmitBatch(intents, opts...)
	if err != nil {
		if passCred != nil {
			passCred.Destroy()
		}
		c.showAlert("err.unknown", err.Error())
		if fromDialog && form != nil {
			form.err.Set(c.errorText(err))
		}
		return false
	}
	ids := make([]string, 0, len(views))
	for _, v := range views {
		ids = append(ids, v.ID)
	}
	if run.openAfter && len(plans) == 1 {
		root := plans[0].Target.Root
		if plans[0].Target.Name != "" {
			root = filepath.Join(root, plans[0].Target.Name)
		}
		if root != "" {
			c.markOpenAfter(ids, root)
		}
	}
	_ = pw
	if fromDialog && form != nil {
		c.extractOpen.Set(false)
		form.wipe()
	}
	c.refreshTasks()
	c.taskOpen.Set(true)
	c.toast("toast.taskQueued", c.trPeek(taskCommandLabelKey(run.commandID)))
	return true
}

// startExtractJobs runs a direct extract (Smart/Here/To) without a dialog. On
// an encrypted-header archive Plan asks for a password and retries once with an
// explicit batch credential; a cancelled or failed prompt writes nothing.
func (c *Controller) startExtractJobs(run extractRun) {
	p := run.p
	// The gate is resolved on the UI thread before planning.
	var inv command.Invocation
	var rerr error
	if run.sel != nil {
		inv, rerr = c.resolveSelection(*run.sel, run.commandID, command.Params{}, c.baseOptions())
	} else {
		inv, rerr = c.resolve(p, run.commandID, command.Params{}, c.baseOptions())
	}
	if rerr != nil || !inv.Present || !inv.Availability.Available {
		reason := c.trPeek("reason.unavailable")
		if rerr == nil {
			reason = c.trPeek(reasonKey(inv.Availability.Reason))
		}
		c.showAlert("create.unavailableReason", reason)
		return
	}
	go func() {
		plans, cred, err := c.planExtractJobs(run.jobs, run.layout, run.overwrite, run.password)
		if err != nil {
			if cred != nil {
				cred.Destroy()
			}
			if isPasswordRequired(err) && len(run.password) == 0 {
				c.post(func() {
					c.askPassword("password.title", "password.messageOpen", len(run.jobs) > 1, "", func(pw []byte, reuse bool) error {
						next := run
						next.password = append([]byte(nil), pw...)
						next.reuseBatch = reuse
						c.startExtractJobs(next)
						return nil
					})
				})
				return
			}
			c.post(func() {
				key, _ := errorInfo(err)
				c.showAlert(key, "")
			})
			return
		}
		c.post(func() {
			c.finishExtractPlans(nil, run, plans, cred, run.password, run.reuseBatch, false)
		})
	}()
}

// extractDialog mounts the extract dialog.
func (c *Controller) extractDialog() {
	ui.Dialog(c.extractOpen, func(panel ui.Element) {
		form := c.extract
		if form == nil {
			return
		}
		ui.OnCleanup(func() {
			form.wipe()
			if c.extract == form {
				c.extract = nil
			}
		})
		title := c.trPeek("extract.title", filepath.Base(form.paths[0]))
		if !form.single {
			title = c.trPeek("extract.titleMulti", len(form.paths))
		}
		panel.Style(s.Width(640), s.MaxHeight(680)).Label(title)
		ui.Column().Style(s.Gap(10)).Children(func() {
			ui.Text(title).Style(s.FontSize(17), s.FontWeight(s.Semibold))
			if !form.single {
				ui.Text(c.trPeek("extract.multiTargetNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			}
			ui.ScrollView().Style(s.MaxHeight(520), s.MinHeight(120)).Children(func() {
				ui.Column().Style(s.Gap(10)).Children(func() {
					// Target and layout.
					ui.Column().Style(s.Gap(6)).Children(func() {
						ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
							ui.Text(c.trPeek("extract.to")).Style(s.Width(80), s.NoShrink(true))
							ui.Show(func() bool { return !form.single && !form.uniform.Get() }, func() {
								ui.Text(c.trPeek("extract.eachFolder")).Style(s.Grow(1), s.TextColor(s.Palette.TextMuted), s.FontSize(12))
							})
							ui.Show(func() bool { return form.single || form.uniform.Get() }, func() {
								ui.TextInput(form.target).Label(c.trPeek("extract.to")).Placeholder(c.trPeek("extract.toPh")).Key("extract-target").Style(s.Grow(1))
								ui.Button(c.tf("dlg.browse")).OnClick(func() {
									dir, err := c.opts.PickOpen(mygo.OpenDialogOptions{Title: c.trPeek("picker.chooseFolder"), DefaultPath: form.target.Peek(), Directory: true})
									if err != nil {
										form.err.Set(c.errorText(err))
										return
									}
									if len(dir) > 0 {
										form.target.Set(dir[0])
										form.targetTouched = true
										c.computeExtractPreview(form)
									}
								})
							})
						})
						if !form.single {
							ui.Checkbox(form.uniform, c.trPeek("extract.multiTargetToggle")).Key("extract-uniform").OnChange(func() {
								if form.uniform.Peek() && strings.TrimSpace(form.target.Peek()) == "" {
									form.target.Set(filepath.Dir(form.paths[0]))
								}
								c.computeExtractPreview(form)
							})
						}
						ui.Row().Style(s.Gap(12), s.Align(s.Center)).Children(func() {
							ui.Text(c.trPeek("extract.mode")).Style(s.Width(80), s.NoShrink(true))
							ui.Radio(form.layout, "smart", c.trPeek("extract.layout.smart")).Key("extract-smart").OnChange(func() {
								form.err.Set("")
								c.computeExtractPreview(form)
							})
							ui.Radio(form.layout, "here", c.trPeek("extract.layout.here")).Key("extract-here").OnChange(func() {
								form.err.Set("")
								c.computeExtractPreview(form)
							})
							ui.Radio(form.layout, "to", c.trPeek("extract.layout.to")).Key("extract-to").OnChange(func() {
								form.err.Set("")
								c.computeExtractPreview(form)
							})
						})
						ui.Show(func() bool { return form.single && form.layout.Get() == "to" }, func() {
							ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
								ui.Text(c.trPeek("extract.subfolder")).Style(s.Width(80), s.NoShrink(true))
								ui.TextInput(form.subName).Label(c.trPeek("extract.subfolder")).Key("extract-subname").Style(s.Width(240)).OnChange(func() { c.computeExtractPreview(form) })
							})
						})
						ui.Text(func() string {
							switch form.layout.Get() {
							case "here":
								return c.tr("extract.hereNote")
							case "to":
								return c.tr("extract.toNote")
							}
							return c.tr("extract.smartNote")
						}).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
					})
					// Preview and overwrite.
					ui.Divider()
					ui.Column().Style(s.Gap(4)).Children(func() {
						ui.Row().Style(s.Align(s.Center)).Children(func() {
							ui.Text(c.trPeek("extract.preview")).Style(s.FontWeight(s.Semibold))
							ui.Spacer()
							ui.Button(c.tf("extract.previewRefresh")).OnClick(func() { c.computeExtractPreview(form) })
						})
						ui.Text(func() string { return form.preview.Get() }).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
					})
					ui.Row().Style(s.Gap(12), s.Align(s.Center), s.Wrap(true)).Children(func() {
						ui.Text(c.trPeek("extract.overwrite")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
						ui.SelectNamed(form.overwrite, []string{
							string(archive.OverwriteAsk), string(archive.OverwriteReplace), string(archive.OverwriteSkip),
							string(archive.OverwriteAutoRename), string(archive.OverwriteRenameExisting),
						}, func(v string) string { return c.trPeek("extract.overwrite." + v) }).Label(c.trPeek("extract.overwrite")).Key("extract-overwrite").Style(s.Width(220))
					})
					ui.Text(c.trPeek("extract.pathModeUnsupported")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
					// Password and batch reuse.
					ui.Divider()
					ui.Column().Style(s.Gap(6)).Children(func() {
						if !form.single {
							ui.Checkbox(form.reuse, c.trPeek("extract.batchReuse")).Key("extract-reuse")
						}
						ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
							ui.Text(c.trPeek("extract.password")).Style(s.Width(120), s.NoShrink(true))
							ui.TextInput(form.password).Password(func() bool { return !form.showPw.Get() }).Label(c.trPeek("extract.password")).Key("extract-password").Style(s.Width(220)).Disabled(func() bool {
								return !form.single && !form.reuse.Get()
							})
							ui.Checkbox(form.showPw, c.trPeek("dlg.showPassword")).Key("extract-showpw")
						})
						ui.Text(c.trPeek("create.reuseNote")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
					})
					ui.Divider()
					ui.Column().Style(s.Gap(6)).Children(func() {
						ui.Checkbox(form.openFolder, c.trPeek("extract.openFolder")).Key("extract-openfolder").Disabled(func() bool { return !form.single })
						if !form.single {
							ui.Text(c.trPeek("extract.openFolderBatch")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
						}
						ui.Text(c.trPeek("extract.nestedNote")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
					})
					ui.Show(func() bool { return form.err.Get() != "" }, func() {
						ui.Text(func() string { return form.err.Get() }).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
					})
				})
			})
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Show(func() bool {
					if form.sel != nil {
						return !c.anyAvailableSelection(*form.sel, []command.ID{command.IDArchiveExtract, command.IDArchiveExtractHere, command.IDArchiveExtractSmart, command.IDArchiveExtractTo})
					}
					return !c.anyAvailable(form.p, []command.ID{command.IDArchiveExtract, command.IDArchiveExtractHere, command.IDArchiveExtractSmart, command.IDArchiveExtractTo})
				}, func() {
					ui.Text(c.trPeek("extract.gateHint")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
				})
				ui.Spacer()
				ui.Button(c.tf("dlg.cancel")).OnClick(func() { c.extractOpen.Set(false) })
				ui.PrimaryButton(c.tf("extract.submit")).Key("extract-submit").Disabled(func() bool { return form.busy.Get() }).OnClick(c.submitExtractDialog)
			})
		})
	})
}
