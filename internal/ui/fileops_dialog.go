package appui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/command"
	"mygozip/internal/task"
)

// This file owns the filesystem operation dialogs and the Controller state
// that drives them. Only the seven file commands implemented by this build
// have real handlers; the rest of the file family stays present in the
// catalog and menus but is reported as not provided at this stage so it can
// never be advertised as a working command.

type fileOpState struct {
	nameOpen     *ui.Signal[bool]
	nameForm     *fileOpNameForm
	targetOpen   *ui.Signal[bool]
	targetForm   *fileOpTargetForm
	conflictOpen *ui.Signal[bool]
	conflictForm *fileOpConflictForm
	deleteOpen   *ui.Signal[bool]
	deleteForm   *fileOpDeleteForm
}

var fileOpStates = struct {
	sync.Mutex
	m map[*Controller]*fileOpState
}{m: map[*Controller]*fileOpState{}}

// fileOpState returns the per-controller file operation UI state, creating
// its dialog signals on first use. It is only called on the UI thread.
func (c *Controller) fileOpState() *fileOpState {
	fileOpStates.Lock()
	defer fileOpStates.Unlock()
	st := fileOpStates.m[c]
	if st == nil {
		st = &fileOpState{
			nameOpen:     ui.NewSignal(false),
			targetOpen:   ui.NewSignal(false),
			conflictOpen: ui.NewSignal(false),
			deleteOpen:   ui.NewSignal(false),
		}
		fileOpStates.m[c] = st
	}
	return st
}

// otherFilePane returns the pane other than p, or nil when p is not one of the
// controller's panes.
func (c *Controller) otherFilePane(p *Pane) *Pane {
	if c.panes[0] == p {
		return c.panes[1]
	}
	if c.panes[1] == p {
		return c.panes[0]
	}
	return nil
}

type fileOpNameForm struct {
	commandID command.ID
	p         *Pane
	targetDir string
	source    string
	name      *ui.Signal[string]
	busy      *ui.Signal[bool]
	err       *ui.Signal[string]
}

type fileOpTargetForm struct {
	commandID command.ID
	p         *Pane
	sources   []string
	otherPane string
	otherName string
	usedOther bool
	target    *ui.Signal[string]
	busy      *ui.Signal[bool]
	err       *ui.Signal[string]
}

type fileOpConflictForm struct {
	commandID command.ID
	p         *Pane
	req       app.FileRequest
	conflicts []app.FileConflict
	replace   []*ui.Signal[bool]
	busy      *ui.Signal[bool]
	err       *ui.Signal[string]
	batch     task.BatchID
}

type fileOpDeleteForm struct {
	commandID command.ID
	p         *Pane
	sources   []string
	ack       *ui.Signal[bool]
	busy      *ui.Signal[bool]
	err       *ui.Signal[string]
}

var (
	errFileOpPlanChanged      = errors.New("file operation targets changed while deciding; nothing was submitted")
	errFileOpConflictUnmapped = errors.New("a target conflict could not be matched to the selected items; nothing was submitted")
)

// isImplementedFileCommand lists the file family commands this build really
// executes. Everything else in that family is intentionally unavailable until
// its own implementation and verification.
func isImplementedFileCommand(id command.ID) bool {
	switch id {
	case command.IDFileCreateFolder, command.IDFileCreateFile, command.IDFileRename,
		command.IDFileCopyTo, command.IDFileMoveTo, command.IDFileDelete, command.IDFileDeletePermanent:
		return true
	}
	return false
}

func isFileFamilyCommand(id command.ID) bool {
	switch id {
	case command.IDFileOpen, command.IDFileOpenInside, command.IDFileOpenOutside,
		command.IDFileView, command.IDFileEdit, command.IDFileRename,
		command.IDFileCopyTo, command.IDFileMoveTo, command.IDFileDelete,
		command.IDFileDeletePermanent, command.IDFileSplit, command.IDFileCombine,
		command.IDFileProperties, command.IDFileComment, command.IDFileDiff,
		command.IDFileCreateFolder, command.IDFileCreateFile, command.IDFileLink,
		command.IDFileAlternateStreams, command.IDFileVersionControlEdit,
		command.IDFileVersionControlCommit, command.IDFileVersionControlRevert,
		command.IDFileVersionControlDiff:
		return true
	}
	return false
}

// limitFileCommandAvailability keeps the catalog honest for file commands the
// UI has no handler for. They stay present (not removed from the catalog,
// menus or future scope) but are disabled with the same "not provided at this
// stage" reason the catalog gives before the fileOps gate opens.
func limitFileCommandAvailability(inv command.Invocation) command.Invocation {
	if inv.Present && inv.Availability.Available && isFileFamilyCommand(inv.ID) && !isImplementedFileCommand(inv.ID) {
		inv.Availability.Available = false
		inv.Availability.Reason = command.ReasonStageDeferred
	}
	return inv
}

// resolveFileUIAware is resolve plus the UI availability limit above. Menus,
// toolbar enablement and command execution all go through it; probes that ask
// the service directly (Features) still see the catalog's own answer.
func (c *Controller) resolveFileUIAware(p *Pane, id command.ID, params command.Params, opts command.Options) (command.Invocation, error) {
	inv, err := c.resolve(p, id, params, opts)
	if err != nil {
		return inv, err
	}
	return limitFileCommandAvailability(inv), nil
}

func (c *Controller) fileOpUnavailableReason(inv command.Invocation, err error) string {
	if err != nil {
		return err.Error()
	}
	if !inv.Present || !inv.Availability.Available {
		return c.trPeek(reasonKey(inv.Availability.Reason))
	}
	return ""
}

// fileOpNameDialog is the small name prompt shared by create folder, create
// file and rename.
func (c *Controller) fileOpNameDialog(st *fileOpState) {
	ui.Dialog(st.nameOpen, func(panel ui.Element) {
		form := st.nameForm
		if form == nil {
			return
		}
		ui.OnCleanup(func() {
			if st.nameForm == form {
				st.nameForm = nil
			}
		})
		titleKey := "fileop.createFolder.title"
		switch form.commandID {
		case command.IDFileCreateFile:
			titleKey = "fileop.createFile.title"
		case command.IDFileRename:
			titleKey = "fileop.rename.title"
		}
		panel.Style(s.Width(540)).Label(c.foPeek(titleKey))
		ui.Column().Style(s.Gap(10)).Children(func() {
			ui.Text(c.foPeek(titleKey)).Style(s.FontSize(17), s.FontWeight(s.Semibold))
			ui.Text(func() string {
				if form.commandID == command.IDFileRename {
					return c.foTr("fileop.rename.desc", form.source)
				}
				return c.foTr("fileop.create.desc", form.targetDir)
			}).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			labelKey := "fileop.name"
			if form.commandID == command.IDFileRename {
				labelKey = "fileop.newName"
			}
			ui.TextInput(form.name).OnSubmit(func() { c.submitFileOpName(form) }).Label(c.foPeek(labelKey)).Key("fileop-name")
			ui.Show(func() bool { return form.err.Get() != "" }, func() {
				ui.Text(func() string { return form.err.Get() }).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			})
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				ui.Button(c.tf("dlg.cancel")).OnClick(func() { st.nameOpen.Set(false) })
				submitKey := "fileop.createFolder.submit"
				switch form.commandID {
				case command.IDFileCreateFile:
					submitKey = "fileop.createFile.submit"
				case command.IDFileRename:
					submitKey = "fileop.rename.submit"
				}
				ui.PrimaryButton(func() string { return c.foTr(submitKey) }).Key("fileop-name-submit").Disabled(func() bool { return form.busy.Get() }).OnClick(func() { c.submitFileOpName(form) })
			})
		})
	})
}

func (c *Controller) startFileOperation(p *Pane, id command.ID) {
	if p == nil {
		return
	}
	snap := p.snapPeek()
	if snap.Loc.kind != locFS {
		// Archive sessions contain virtual entries, never filesystem paths:
		// file operations are not offered there and this guard is defensive.
		c.showAlert("reason.selection", "")
		return
	}
	st := c.fileOpState()
	switch id {
	case command.IDFileCreateFolder, command.IDFileCreateFile:
		name := "New Folder"
		if id == command.IDFileCreateFile {
			name = "New File.txt"
		}
		st.nameForm = &fileOpNameForm{
			commandID: id,
			p:         p,
			targetDir: snap.Loc.fsPath,
			name:      ui.NewSignal(name),
			busy:      ui.NewSignal(false),
			err:       ui.NewSignal(""),
		}
		st.nameOpen.Set(true)
	case command.IDFileRename:
		chosen := p.chosenItems()
		if len(chosen) != 1 {
			c.showAlert("reason.selection", "")
			return
		}
		it := chosen[0]
		st.nameForm = &fileOpNameForm{
			commandID: id,
			p:         p,
			source:    it.Path,
			name:      ui.NewSignal(it.Name),
			busy:      ui.NewSignal(false),
			err:       ui.NewSignal(""),
		}
		st.nameOpen.Set(true)
	case command.IDFileCopyTo, command.IDFileMoveTo:
		chosen := p.chosenItems()
		if len(chosen) == 0 {
			c.showAlert("reason.selection", "")
			return
		}
		sources := make([]string, 0, len(chosen))
		for _, it := range chosen {
			sources = append(sources, it.Path)
		}
		target := snap.Loc.fsPath
		otherPath, otherName := "", ""
		usedOther := false
		if c.dual.Peek() {
			if other := c.otherFilePane(p); other != nil {
				if osnap := other.snapPeek(); osnap.Loc.kind == locFS && osnap.Loc.fsPath != "" {
					otherPath = osnap.Loc.fsPath
					otherName = c.foPeek("fileop.panelA")
					if other == c.panes[1] {
						otherName = c.foPeek("fileop.panelB")
					}
					target = otherPath
					usedOther = true
				}
			}
		}
		st.targetForm = &fileOpTargetForm{
			commandID: id,
			p:         p,
			sources:   sources,
			otherPane: otherPath,
			otherName: otherName,
			usedOther: usedOther,
			target:    ui.NewSignal(target),
			busy:      ui.NewSignal(false),
			err:       ui.NewSignal(""),
		}
		st.targetOpen.Set(true)
	case command.IDFileDelete, command.IDFileDeletePermanent:
		chosen := p.chosenItems()
		if len(chosen) == 0 {
			c.showAlert("reason.selection", "")
			return
		}
		sources := make([]string, 0, len(chosen))
		for _, it := range chosen {
			sources = append(sources, it.Path)
		}
		st.deleteForm = &fileOpDeleteForm{
			commandID: id,
			p:         p,
			sources:   sources,
			ack:       ui.NewSignal(false),
			busy:      ui.NewSignal(false),
			err:       ui.NewSignal(""),
		}
		st.deleteOpen.Set(true)
	}
}

func fileOpValidName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	return !strings.ContainsAny(name, "/\\")
}

func (c *Controller) checkFileOpGate(formP *Pane, id command.ID) (command.Invocation, error) {
	inv, err := c.resolveFileUIAware(formP, id, command.Params{}, c.baseOptions())
	if err != nil || !inv.Present || !inv.Availability.Available {
		return inv, fmt.Errorf("%s", c.fileOpUnavailableReason(inv, err))
	}
	return inv, nil
}

func (c *Controller) submitFileOpName(form *fileOpNameForm) {
	if form == nil || form.busy.Peek() {
		return
	}
	st := c.fileOpState()
	name := strings.TrimSpace(form.name.Get())
	if !fileOpValidName(name) {
		form.err.Set(c.foPeek("fileop.err.name"))
		return
	}
	if _, err := c.checkFileOpGate(form.p, form.commandID); err != nil {
		form.err.Set(c.foPeek("fileop.err.unavailable", err.Error()))
		return
	}
	req := app.FileRequest{Name: name, Conflict: app.ConflictAsk}
	switch form.commandID {
	case command.IDFileCreateFolder:
		req.Op = app.OpCreateDir
		req.TargetDir = form.targetDir
	case command.IDFileCreateFile:
		req.Op = app.OpCreateFile
		req.TargetDir = form.targetDir
	case command.IDFileRename:
		req.Op = app.OpRename
		req.Sources = []string{form.source}
	default:
		return
	}
	form.err.Set("")
	form.busy.Set(true)
	batch := c.newBatchID()
	// Copies of the captured form/pane stay on the UI thread through c.post;
	// the goroutine only reads immutable request values and the service.
	go func() {
		plan, err := c.svc.PlanFile(context.Background(), req)
		if err != nil {
			c.post(func() {
				if st.nameForm != form {
					return
				}
				form.busy.Set(false)
				form.err.Set(c.fileOpErrorText(err))
			})
			return
		}
		if len(plan.Conflicts()) > 0 {
			c.post(func() {
				if st.nameForm != form {
					return
				}
				form.busy.Set(false)
				st.nameOpen.Set(false)
				c.openFileOpConflict(st, form.commandID, form.p, req, plan.Conflicts(), batch)
			})
			return
		}
		confirm, err := c.svc.ConfirmFile(plan)
		if err != nil {
			c.post(func() {
				if st.nameForm != form {
					return
				}
				form.busy.Set(false)
				form.err.Set(c.fileOpErrorText(err))
			})
			return
		}
		intents := []app.FileIntent{{BatchID: batch, CommandID: form.commandID, Plan: plan, Confirmation: confirm}}
		if _, err := c.svc.SubmitFileBatch(intents); err != nil {
			c.post(func() {
				if st.nameForm != form {
					return
				}
				form.busy.Set(false)
				form.err.Set(c.fileOpErrorText(err))
			})
			return
		}
		c.post(func() {
			if st.nameForm == form {
				form.busy.Set(false)
				st.nameOpen.Set(false)
			}
			c.fileOpSubmitted(form.commandID)
		})
	}()
}

func (c *Controller) fileOpTargetDialog(st *fileOpState) {
	ui.Dialog(st.targetOpen, func(panel ui.Element) {
		form := st.targetForm
		if form == nil {
			return
		}
		ui.OnCleanup(func() {
			if st.targetForm == form {
				st.targetForm = nil
			}
		})
		titleKey, noteKey, submitKey := "fileop.target.copyTitle", "fileop.target.copyNote", "fileop.target.copySubmit"
		switch form.commandID {
		case command.IDFileMoveTo:
			titleKey, noteKey, submitKey = "fileop.target.moveTitle", "fileop.target.moveNote", "fileop.target.moveSubmit"
		}
		panel.Style(s.Width(640), s.MaxHeight(660)).Label(c.foPeek(titleKey))
		ui.Column().Style(s.Gap(10)).Children(func() {
			ui.Text(c.foPeek(titleKey)).Style(s.FontSize(17), s.FontWeight(s.Semibold))
			ui.Text(func() string { return c.foTr("fileop.target.sources", len(form.sources)) }).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			ui.ScrollView().Style(s.MaxHeight(130), s.MinHeight(56)).Children(func() {
				ui.Column().Style(s.Gap(2)).Children(func() {
					for _, src := range form.sources {
						src := src
						ui.Text(filepath.Base(src)).Style(s.FontSize(12)).Tooltip(src)
					}
				})
			})
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Text(c.foPeek("fileop.target.label")).Style(s.Width(96), s.NoShrink(true))
				ui.TextInput(form.target).Label(c.foPeek("fileop.target.label")).Key("fileop-target").Style(s.Grow(1))
				ui.Button(c.tf("dlg.browse")).OnClick(func() {
					dir, err := c.opts.PickOpen(mygo.OpenDialogOptions{Title: c.foPeek("fileop.target.browseTitle"), DefaultPath: form.target.Peek(), Directory: true})
					if err != nil {
						form.err.Set(c.fileOpErrorText(err))
						return
					}
					if len(dir) > 0 {
						form.target.Set(dir[0])
					}
				})
			})
			ui.Show(func() bool { return form.otherPane != "" }, func() {
				ui.Column().Style(s.Gap(4)).Children(func() {
					ui.Text(func() string {
						if form.usedOther {
							return c.foTr("fileop.target.otherDefault", form.otherPane)
						}
						return c.foTr("fileop.target.otherHint", form.otherPane)
					}).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.SingleLine(true)).Tooltip(form.otherPane)
					ui.Button(func() string { return c.foTr("fileop.target.useOther", form.otherName) }).Key("fileop-target-other").OnClick(func() { form.target.Set(form.otherPane) })
				})
			})
			ui.Text(c.foPeek(noteKey)).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			ui.Show(func() bool { return form.err.Get() != "" }, func() {
				ui.Text(func() string { return form.err.Get() }).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			})
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				ui.Button(c.tf("dlg.cancel")).OnClick(func() { st.targetOpen.Set(false) })
				ui.PrimaryButton(func() string { return c.foTr(submitKey) }).Key("fileop-target-submit").Disabled(func() bool { return form.busy.Get() }).OnClick(func() { c.submitFileOpTarget(form) })
			})
		})
	})
}

func (c *Controller) submitFileOpTarget(form *fileOpTargetForm) {
	if form == nil || form.busy.Peek() {
		return
	}
	st := c.fileOpState()
	target := strings.TrimSpace(form.target.Get())
	if target == "" {
		form.err.Set(c.foPeek("fileop.err.target"))
		return
	}
	if !filepath.IsAbs(target) {
		form.err.Set(c.foPeek("fileop.err.targetAbs"))
		return
	}
	if _, err := c.checkFileOpGate(form.p, form.commandID); err != nil {
		form.err.Set(c.foPeek("fileop.err.unavailable", err.Error()))
		return
	}
	op := app.OpCopy
	if form.commandID == command.IDFileMoveTo {
		op = app.OpMove
	}
	req := app.FileRequest{
		Op:        op,
		Sources:   append([]string(nil), form.sources...),
		TargetDir: target,
		Conflict:  app.ConflictAsk,
	}
	form.err.Set("")
	form.busy.Set(true)
	batch := c.newBatchID()
	go func() {
		plan, err := c.svc.PlanFile(context.Background(), req)
		if err != nil {
			c.post(func() {
				if st.targetForm != form {
					return
				}
				form.busy.Set(false)
				form.err.Set(c.fileOpErrorText(err))
			})
			return
		}
		if len(plan.Conflicts()) > 0 {
			c.post(func() {
				if st.targetForm != form {
					return
				}
				form.busy.Set(false)
				st.targetOpen.Set(false)
				c.openFileOpConflict(st, form.commandID, form.p, req, plan.Conflicts(), batch)
			})
			return
		}
		confirm, err := c.svc.ConfirmFile(plan)
		if err != nil {
			c.post(func() {
				if st.targetForm != form {
					return
				}
				form.busy.Set(false)
				form.err.Set(c.fileOpErrorText(err))
			})
			return
		}
		intents := []app.FileIntent{{BatchID: batch, CommandID: form.commandID, Plan: plan, Confirmation: confirm}}
		if _, err := c.svc.SubmitFileBatch(intents); err != nil {
			c.post(func() {
				if st.targetForm != form {
					return
				}
				form.busy.Set(false)
				form.err.Set(c.fileOpErrorText(err))
			})
			return
		}
		c.post(func() {
			if st.targetForm == form {
				form.busy.Set(false)
				st.targetOpen.Set(false)
			}
			c.fileOpSubmitted(form.commandID)
		})
	}()
}

func (c *Controller) openFileOpConflict(st *fileOpState, id command.ID, p *Pane, req app.FileRequest, conflicts []app.FileConflict, batch task.BatchID) {
	replace := make([]*ui.Signal[bool], len(conflicts))
	for i := range replace {
		replace[i] = ui.NewSignal(false)
	}
	st.conflictForm = &fileOpConflictForm{
		commandID: id,
		p:         p,
		req:       req,
		conflicts: append([]app.FileConflict(nil), conflicts...),
		replace:   replace,
		busy:      ui.NewSignal(false),
		err:       ui.NewSignal(""),
		batch:     batch,
	}
	st.conflictOpen.Set(true)
}

func (c *Controller) fileOpConflictDialog(st *fileOpState) {
	ui.Dialog(st.conflictOpen, func(panel ui.Element) {
		form := st.conflictForm
		if form == nil {
			return
		}
		ui.OnCleanup(func() {
			if st.conflictForm == form {
				st.conflictForm = nil
			}
		})
		panel.Style(s.Width(680), s.MaxHeight(680)).Label(c.foPeek("fileop.conflict.title"))
		ui.Column().Style(s.Gap(10)).Children(func() {
			ui.Text(c.foPeek("fileop.conflict.title")).Style(s.FontSize(17), s.FontWeight(s.Semibold))
			ui.Text(func() string { return c.foTr("fileop.conflict.note", len(form.conflicts)) }).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			ui.ScrollView().Style(s.MaxHeight(320), s.MinHeight(90)).Children(func() {
				ui.Column().Style(s.Gap(8)).Children(func() {
					for i, cf := range form.conflicts {
						i, cf := i, cf
						ui.Column().Style(s.Gap(2)).Children(func() {
							cb := ui.Checkbox(form.replace[i], c.foPeek("fileop.conflict.replaceTarget", filepath.Base(cf.Target))).Key("fileop-replace-" + itoa(i))
							if !cf.Replaceable {
								cb.Disabled(true)
							}
							ui.Text(cf.Target).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.SingleLine(true)).Tooltip(cf.Target)
							if cf.Replaceable {
								ui.Text(func() string { return c.foTr("fileop.conflict.kind", cf.Kind.String()) }).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
							} else {
								ui.Text(func() string { return c.foTr("fileop.conflict.notReplaceable", cf.Kind.String()) }).Style(s.FontSize(11), s.TextColor(s.Palette.Warning))
							}
						})
					}
				})
			})
			ui.Show(func() bool { return form.err.Get() != "" }, func() {
				ui.Text(func() string { return form.err.Get() }).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			})
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				ui.Button(c.tf("dlg.cancel")).OnClick(func() { st.conflictOpen.Set(false) })
				ui.PrimaryButton(func() string { return c.foTr("fileop.conflict.apply") }).Key("fileop-conflict-submit").Disabled(func() bool { return form.busy.Get() }).OnClick(func() { c.submitFileOpConflicts(form) })
			})
		})
	})
}

// fileOpConflictRequests turns the user's per-target Replace choices into
// fresh requests. Replace-only sources and skipped sources are split into
// separate plans (same batch at submit) because fileops applies one conflict
// policy to a whole plan; nothing is replanned implicitly.
func (c *Controller) fileOpConflictRequests(form *fileOpConflictForm) ([]app.FileRequest, error) {
	chosen := make(map[string]bool, len(form.conflicts))
	for i, cf := range form.conflicts {
		yes := i < len(form.replace) && form.replace[i].Get() && cf.Replaceable
		chosen[filepath.Clean(cf.Target)] = yes
	}
	req := form.req
	switch req.Op {
	case app.OpCreateDir, app.OpCreateFile, app.OpRename:
		all := len(form.conflicts) > 0
		for _, cf := range form.conflicts {
			if !chosen[filepath.Clean(cf.Target)] {
				all = false
			}
		}
		if all {
			req.Conflict = app.ConflictReplace
		} else {
			req.Conflict = app.ConflictSkip
		}
		return []app.FileRequest{req}, nil
	case app.OpCopy, app.OpMove:
		var replaceSources, skipSources []string
		for _, src := range req.Sources {
			target := filepath.Clean(filepath.Join(req.TargetDir, filepath.Base(src)))
			has, replaceAll := false, true
			for _, cf := range form.conflicts {
				if filepath.Clean(cf.Target) != target {
					continue
				}
				has = true
				if !chosen[target] {
					replaceAll = false
				}
			}
			if has && replaceAll {
				replaceSources = append(replaceSources, src)
			} else {
				skipSources = append(skipSources, src)
			}
		}
		matched := 0
		for _, cf := range form.conflicts {
			for _, src := range req.Sources {
				if filepath.Clean(cf.Target) == filepath.Clean(filepath.Join(req.TargetDir, filepath.Base(src))) {
					matched++
					break
				}
			}
		}
		if matched != len(form.conflicts) {
			return nil, errFileOpConflictUnmapped
		}
		var out []app.FileRequest
		if len(replaceSources) > 0 {
			r := req
			r.Sources = replaceSources
			r.Conflict = app.ConflictReplace
			out = append(out, r)
		}
		if len(skipSources) > 0 {
			r := req
			r.Sources = skipSources
			r.Conflict = app.ConflictSkip
			out = append(out, r)
		}
		if len(out) == 0 {
			return nil, errFileOpConflictUnmapped
		}
		return out, nil
	}
	return nil, errFileOpConflictUnmapped
}

func (c *Controller) submitFileOpConflicts(form *fileOpConflictForm) {
	if form == nil || form.busy.Peek() {
		return
	}
	st := c.fileOpState()
	if _, err := c.checkFileOpGate(form.p, form.commandID); err != nil {
		form.err.Set(c.foPeek("fileop.err.unavailable", err.Error()))
		return
	}
	reqs, err := c.fileOpConflictRequests(form)
	if err != nil {
		form.err.Set(c.fileOpFormError(err))
		return
	}
	// Remember exactly which targets the user explicitly chose to replace.
	// A fresh plan may only replace those targets; anything new aborts.
	allowedReplace := make(map[string]bool, len(form.conflicts))
	for i, cf := range form.conflicts {
		if i < len(form.replace) && form.replace[i].Get() && cf.Replaceable {
			allowedReplace[filepath.Clean(cf.Target)] = true
		}
	}
	form.err.Set("")
	form.busy.Set(true)
	commandID := form.commandID
	batch := form.batch
	go func() {
		intents := make([]app.FileIntent, 0, len(reqs))
		for _, r := range reqs {
			plan, err := c.svc.PlanFile(context.Background(), r)
			if err != nil {
				c.post(func() {
					if st.conflictForm != form {
						return
					}
					form.busy.Set(false)
					form.err.Set(c.fileOpFormError(err))
				})
				return
			}
			var confirm app.FileConfirmation
			if r.Conflict == app.ConflictReplace {
				for _, cf := range plan.Conflicts() {
					if !allowedReplace[filepath.Clean(cf.Target)] {
						c.post(func() {
							if st.conflictForm != form {
								return
							}
							form.busy.Set(false)
							form.err.Set(c.fileOpFormError(errFileOpPlanChanged))
						})
						return
					}
				}
				confirm, err = c.svc.ConfirmFile(plan, plan.RequiredReplacements()...)
			} else {
				for _, cf := range plan.Conflicts() {
					seen := false
					for _, orig := range form.conflicts {
						if filepath.Clean(orig.Target) == filepath.Clean(cf.Target) {
							seen = true
							break
						}
					}
					if !seen {
						c.post(func() {
							if st.conflictForm != form {
								return
							}
							form.busy.Set(false)
							form.err.Set(c.fileOpFormError(errFileOpPlanChanged))
						})
						return
					}
				}
				confirm, err = c.svc.ConfirmFile(plan)
			}
			if err != nil {
				c.post(func() {
					if st.conflictForm != form {
						return
					}
					form.busy.Set(false)
					form.err.Set(c.fileOpFormError(err))
				})
				return
			}
			intents = append(intents, app.FileIntent{BatchID: batch, CommandID: commandID, Plan: plan, Confirmation: confirm})
		}
		if _, err := c.svc.SubmitFileBatch(intents); err != nil {
			c.post(func() {
				if st.conflictForm != form {
					return
				}
				form.busy.Set(false)
				form.err.Set(c.fileOpFormError(err))
			})
			return
		}
		c.post(func() {
			if st.conflictForm == form {
				form.busy.Set(false)
				st.conflictOpen.Set(false)
			}
			c.fileOpSubmitted(commandID)
		})
	}()
}

func (c *Controller) fileOpDeleteDialog(st *fileOpState) {
	ui.Dialog(st.deleteOpen, func(panel ui.Element) {
		form := st.deleteForm
		if form == nil {
			return
		}
		ui.OnCleanup(func() {
			if st.deleteForm == form {
				st.deleteForm = nil
			}
		})
		permanent := form.commandID == command.IDFileDeletePermanent
		titleKey, descKey, submitKey := "fileop.delete.trashTitle", "fileop.delete.trashDesc", "fileop.delete.trashSubmit"
		if permanent {
			titleKey, descKey, submitKey = "fileop.delete.permTitle", "fileop.delete.permDesc", "fileop.delete.permSubmit"
		}
		panel.Style(s.Width(600), s.MaxHeight(620)).Label(c.foPeek(titleKey))
		ui.Column().Style(s.Gap(10)).Children(func() {
			ui.Text(c.foPeek(titleKey)).Style(s.FontSize(17), s.FontWeight(s.Semibold))
			ui.Text(func() string { return c.foTr(descKey, len(form.sources)) }).Style(s.FontSize(12), s.TextColor(func() s.Color { return s.Palette.TextMuted }))
			ui.ScrollView().Style(s.MaxHeight(200), s.MinHeight(70)).Children(func() {
				ui.Column().Style(s.Gap(2)).Children(func() {
					for _, src := range form.sources {
						src := src
						ui.Text(filepath.Base(src)).Style(s.FontSize(12)).Tooltip(src)
					}
				})
			})
			if permanent {
				ui.Checkbox(form.ack, c.foPeek("fileop.delete.ack")).Key("fileop-delete-ack")
				ui.Text(c.foPeek("fileop.delete.permNote")).Style(s.FontSize(12), s.TextColor(s.Palette.Warning))
			} else {
				ui.Text(c.foPeek("fileop.delete.trashNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			}
			ui.Show(func() bool { return form.err.Get() != "" }, func() {
				ui.Text(func() string { return form.err.Get() }).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			})
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				ui.Button(c.tf("dlg.cancel")).OnClick(func() { st.deleteOpen.Set(false) })
				ui.PrimaryButton(func() string { return c.foTr(submitKey) }).Key("fileop-delete-submit").Disabled(func() bool {
					if form.busy.Get() {
						return true
					}
					return permanent && !form.ack.Get()
				}).OnClick(func() { c.submitFileOpDelete(form) })
			})
		})
	})
}

func (c *Controller) submitFileOpDelete(form *fileOpDeleteForm) {
	if form == nil || form.busy.Peek() {
		return
	}
	st := c.fileOpState()
	permanent := form.commandID == command.IDFileDeletePermanent
	if permanent && !form.ack.Get() {
		form.err.Set(c.foPeek("fileop.err.ack"))
		return
	}
	if _, err := c.checkFileOpGate(form.p, form.commandID); err != nil {
		form.err.Set(c.foPeek("fileop.err.unavailable", err.Error()))
		return
	}
	op := app.OpTrash
	if permanent {
		op = app.OpDeletePermanent
	}
	req := app.FileRequest{Op: op, Sources: append([]string(nil), form.sources...)}
	form.err.Set("")
	form.busy.Set(true)
	batch := c.newBatchID()
	commandID := form.commandID
	go func() {
		plan, err := c.svc.PlanFile(context.Background(), req)
		if err != nil {
			c.post(func() {
				if st.deleteForm != form {
					return
				}
				form.busy.Set(false)
				form.err.Set(c.fileOpErrorText(err))
			})
			return
		}
		if len(plan.Conflicts()) > 0 {
			c.post(func() {
				if st.deleteForm != form {
					return
				}
				form.busy.Set(false)
				form.err.Set(c.foPeek("fileop.err.unexpectedConflict"))
			})
			return
		}
		confirm, err := c.svc.ConfirmFile(plan)
		if err != nil {
			c.post(func() {
				if st.deleteForm != form {
					return
				}
				form.busy.Set(false)
				form.err.Set(c.fileOpErrorText(err))
			})
			return
		}
		intents := []app.FileIntent{{BatchID: batch, CommandID: commandID, Plan: plan, Confirmation: confirm}}
		if _, err := c.svc.SubmitFileBatch(intents); err != nil {
			c.post(func() {
				if st.deleteForm != form {
					return
				}
				form.busy.Set(false)
				form.err.Set(c.fileOpErrorText(err))
			})
			return
		}
		c.post(func() {
			if st.deleteForm == form {
				form.busy.Set(false)
				st.deleteOpen.Set(false)
			}
			c.fileOpSubmitted(commandID)
		})
	}()
}

func (c *Controller) fileOpSubmitted(id command.ID) {
	c.refreshTasks()
	c.taskOpen.Set(true)
	c.toast("toast.taskQueued", c.trPeek(cmdLabelKey(string(id))))
}

// mountFileOpsDialogs is called once from the main view; every dialog reads
// its form from the controller-attached state.
func (c *Controller) mountFileOpsDialogs() {
	st := c.fileOpState()
	c.fileOpNameDialog(st)
	c.fileOpTargetDialog(st)
	c.fileOpConflictDialog(st)
	c.fileOpDeleteDialog(st)
}

// fileOpFormError localizes the few UI-side failures that are not fileops
// sentinels, then falls back to the shared file error mapping.
func (c *Controller) fileOpFormError(err error) string {
	switch {
	case errors.Is(err, errFileOpPlanChanged):
		return c.foPeek("fileop.err.changed")
	case errors.Is(err, errFileOpConflictUnmapped):
		return c.foPeek("fileop.err.unmapped")
	}
	return c.fileOpErrorText(err)
}

// fileOpErrorText renders a PlanFile/ConfirmFile/SubmitFileBatch error with a
// stable fileops code and the safe technical detail, never a password (file
// operations carry none).
func (c *Controller) fileOpErrorText(err error) string {
	if err == nil {
		return ""
	}
	code := app.FileErrorCodeOf(err)
	if code == "" {
		code = app.FileErrorFailed
		if errors.Is(err, app.ErrFileConflict) {
			code = app.FileErrorConflict
		}
	}
	key := "fileop.err." + string(code)
	if _, ok := fileOpsMessages[key]; !ok {
		key = "fileop.err.failed"
	}
	return c.foPeek(key) + " — " + err.Error()
}

// fileOpTaskErrorLabel is the localized, secret-free label for a terminal
// FileResult.Error code shown in the task center.
func (c *Controller) fileOpTaskErrorLabel(code app.FileErrorCode) string {
	key := "fileop.err." + string(code)
	if _, ok := fileOpsMessages[key]; !ok {
		key = "fileop.err.failed"
	}
	return c.foTr(key)
}

// fileOpResultText summarizes a terminal file task: all item counts and any
// published artifacts. Counts come straight from FileResult.Counts.
func (c *Controller) fileOpResultText(fr *app.FileResult) string {
	if fr == nil {
		return ""
	}
	parts := []string{c.foTr("fileop.result.counts", fr.Counts.Done, fr.Counts.Skipped, fr.Counts.Partial, fr.Counts.Failed, fr.Counts.Canceled)}
	if len(fr.Artifacts) > 0 {
		parts = append(parts, c.tr("tasks.resultArtifacts", strings.Join(fr.Artifacts, ", ")))
	}
	return strings.Join(parts, " · ")
}

// fileOpProgressText adds the synchronous fileops byte/entry/item phase to
// the task center progress line. It never claims a rate or quota.
func (c *Controller) fileOpProgressText(p app.Progress) string {
	if p.File == nil {
		return ""
	}
	f := p.File
	var parts []string
	if f.BytesTotal > 0 {
		parts = append(parts, c.foTr("fileop.progress.bytes", formatSize(f.BytesDone), formatSize(f.BytesTotal)))
	} else if f.BytesDone > 0 {
		parts = append(parts, formatSize(f.BytesDone))
	}
	if f.ItemCount > 0 {
		idx := f.ItemIndex + 1
		if idx < 1 {
			idx = 1
		}
		if idx > f.ItemCount {
			idx = f.ItemCount
		}
		parts = append(parts, c.foTr("fileop.progress.item", idx, f.ItemCount))
	}
	if name := fileOpPhaseName(f.Phase); name != "" {
		if _, ok := fileOpsMessages["fileop.phase."+name]; ok {
			parts = append(parts, c.foTr("fileop.phase."+name))
		}
	}
	return strings.Join(parts, " · ")
}

func fileOpPhaseName(phase app.FilePhase) string {
	switch phase {
	case app.FilePhasePrepare:
		return "prepare"
	case app.FilePhaseCopy:
		return "copy"
	case app.FilePhasePublish:
		return "publish"
	case app.FilePhaseRemoveSource:
		return "removeSource"
	case app.FilePhaseTrash:
		return "trash"
	case app.FilePhaseRemove:
		return "remove"
	case app.FilePhaseDone:
		return "done"
	}
	return ""
}

// fileOpsMessages holds the file-operation dialog and result strings so the
// localized copy stays next to the UI that uses it.
var fileOpsMessages = map[string][2]string{
	"fileop.panelA":                  {"Panel A", "Panel A"},
	"fileop.panelB":                  {"Panel B", "Panel B"},
	"fileop.createFolder.title":      {"新建文件夹", "New folder"},
	"fileop.createFolder.submit":     {"创建文件夹", "Create folder"},
	"fileop.createFile.title":        {"新建文件", "New file"},
	"fileop.createFile.submit":       {"创建文件", "Create file"},
	"fileop.rename.title":            {"重命名项目", "Rename item"},
	"fileop.rename.submit":           {"重命名", "Rename"},
	"fileop.create.desc":             {"将在 %s 中创建。", "Creates inside %s."},
	"fileop.rename.desc":             {"当前路径：%s。条目留在原文件夹，只更改名称。", "Current path: %s. The item stays in its current folder; only the name changes."},
	"fileop.name":                    {"名称", "Name"},
	"fileop.newName":                 {"新名称", "New name"},
	"fileop.target.copyTitle":        {"复制到文件夹", "Copy to folder"},
	"fileop.target.moveTitle":        {"移动到文件夹", "Move to folder"},
	"fileop.target.copySubmit":       {"复制", "Copy"},
	"fileop.target.moveSubmit":       {"移动", "Move"},
	"fileop.target.copyNote":         {"按原名称复制到目标文件夹；若目标已存在，会在写入前让你逐项选择替换或跳过。", "Copies keep their names in the target folder. If a target already exists you choose Replace or Skip per item before anything is written."},
	"fileop.target.moveNote":         {"按原名称移动到目标文件夹；若目标已存在，会在写入前让你逐项选择替换或跳过。", "Moves keep their names in the target folder. If a target already exists you choose Replace or Skip per item before anything is written."},
	"fileop.target.sources":          {"已选 %d 项", "%d selected item(s)"},
	"fileop.target.label":            {"目标文件夹", "Target folder"},
	"fileop.target.browseTitle":      {"选择目标文件夹", "Choose target folder"},
	"fileop.target.otherDefault":     {"%s 是另一面板的当前文件夹，也是默认目标。", "%s is the other panel's current folder and the default target."},
	"fileop.target.otherHint":        {"另一面板当前文件夹：%s", "Other panel folder: %s"},
	"fileop.target.useOther":         {"使用%s文件夹", "Use %s folder"},
	"fileop.conflict.title":          {"处理目标冲突", "Resolve conflicting targets"},
	"fileop.conflict.note":           {"%d 个目标已存在。勾选要覆盖的普通文件；未勾选的目标会被跳过且保持不变。其他类型不会被替换。", "%d target(s) already exist. Check Replace for the regular files you want to overwrite; unchecked targets are skipped and left untouched. Other entry kinds are never replaced."},
	"fileop.conflict.replaceTarget":  {"替换“%s”", "Replace \"%s\""},
	"fileop.conflict.kind":           {"现有目标类型：%s", "Existing target kind: %s"},
	"fileop.conflict.notReplaceable": {"现有 %s 不能替换；将跳过并保持不变。", "Existing %s cannot be replaced; it will be skipped and left untouched."},
	"fileop.conflict.apply":          {"应用", "Apply"},
	"fileop.delete.trashTitle":       {"将项目移到废纸篓", "Move items to Trash"},
	"fileop.delete.trashSubmit":      {"移到废纸篓", "Move to Trash"},
	"fileop.delete.permTitle":        {"永久删除项目", "Permanently delete items"},
	"fileop.delete.permSubmit":       {"永久删除", "Delete permanently"},
	"fileop.delete.trashDesc":        {"将把 %d 个所选项目移到系统废纸篓。", "%d selected item(s) will be moved to the system Trash."},
	"fileop.delete.trashNote":        {"只会移入废纸篓；如果废纸篓不可用，任务会失败且文件留在原处，绝不会回退为永久删除。", "This only moves items to the Trash. If the Trash is unavailable the task fails and the items stay in place; it never falls back to permanent deletion."},
	"fileop.delete.permDesc":         {"将永久删除 %d 个所选项目。", "Permanently delete %d selected item(s)?"},
	"fileop.delete.permNote":         {"不经过废纸篓，删除后无法恢复。", "The Trash is not used and the items cannot be recovered."},
	"fileop.delete.ack":              {"我明白此操作无法撤销", "I understand this cannot be undone"},
	"fileop.err.name":                {"请输入单个名称，不能包含 / 或 \\，也不能是 . 或 ..。", "Enter a single name without / or \\, and not . or .."},
	"fileop.err.target":              {"请输入目标文件夹。", "Enter a target folder."},
	"fileop.err.targetAbs":           {"目标文件夹必须是绝对路径。", "The target folder must be an absolute path."},
	"fileop.err.unavailable":         {"当前不可用：%s", "Not available: %s"},
	"fileop.err.ack":                 {"请先勾选确认永久删除。", "Confirm that the permanent deletion cannot be undone first."},
	"fileop.err.changed":             {"作出选择期间目标已变化，未提交任何操作；请重新执行该操作。", "The targets changed while you were deciding; nothing was submitted. Start the operation again."},
	"fileop.err.unmapped":            {"有目标冲突无法匹配到所选项目，未提交任何操作。", "A target conflict could not be matched to the selected items; nothing was submitted."},
	"fileop.err.unexpectedConflict":  {"删除操作出现了未预期的目标冲突，未提交任何操作。", "The delete operation reported an unexpected target conflict; nothing was submitted."},
	"fileop.err.invalidRequest":      {"文件操作请求无效。", "The file operation request is invalid."},
	"fileop.err.unsupported":         {"当前平台或构建不支持该文件操作。", "This file operation is not supported on this platform or build."},
	"fileop.err.conflict":            {"目标已存在；请选择替换或跳过。", "The target already exists; choose Replace or Skip."},
	"fileop.err.confirmation":        {"确认信息与计划不一致或缺失；未提交。", "The confirmation is missing or does not match the plan; nothing was submitted."},
	"fileop.err.planStale":           {"计划已过期；请重新执行该操作。", "The plan is stale; start the operation again."},
	"fileop.err.sourceChanged":       {"源条目在计划后发生了变化；未提交。", "A source entry changed after planning; nothing was submitted."},
	"fileop.err.unsafePath":          {"路径不安全，操作被拒绝。", "The path was rejected as unsafe."},
	"fileop.err.trashFailed":         {"移到废纸篓失败；源文件保留，未回退为永久删除。", "Moving to the Trash failed; the source was kept and nothing was permanently deleted."},
	"fileop.err.cancelled":           {"操作已取消。", "The operation was cancelled."},
	"fileop.err.failed":              {"文件操作失败。", "The file operation failed."},
	"fileop.result.counts":           {"完成 %d · 跳过 %d · 部分 %d · 失败 %d · 取消 %d", "Done %d · Skipped %d · Partial %d · Failed %d · Canceled %d"},
	"fileop.progress.bytes":          {"%s / %s", "%s / %s"},
	"fileop.progress.item":           {"项目 %d/%d", "item %d/%d"},
	"fileop.phase.prepare":           {"准备", "Preparing"},
	"fileop.phase.copy":              {"复制中", "Copying"},
	"fileop.phase.publish":           {"发布中", "Publishing"},
	"fileop.phase.removeSource":      {"移除源", "Removing source"},
	"fileop.phase.trash":             {"移入废纸篓", "Moving to Trash"},
	"fileop.phase.remove":            {"删除中", "Deleting"},
	"fileop.phase.done":              {"收尾", "Finalizing"},
}

func foTranslate(lang, key string, args ...any) string {
	pair, ok := fileOpsMessages[key]
	if !ok {
		return key
	}
	text := pair[1]
	if lang == langZh {
		text = pair[0]
	}
	if len(args) > 0 {
		text = fmt.Sprintf(text, args...)
	}
	return text
}

// foPeek translates without subscribing the caller; foTr is for bindings and
// follows language changes; foTf returns a binding-friendly translator.
func (c *Controller) foPeek(key string, args ...any) string {
	return foTranslate(c.lang.Peek(), key, args...)
}

func (c *Controller) foTr(key string, args ...any) string {
	return foTranslate(c.lang.Get(), key, args...)
}
