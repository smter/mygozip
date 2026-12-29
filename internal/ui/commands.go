package appui

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/archive"
	"mygozip/internal/command"
)

// isMac reports the platform key conventions for displayed hints and
// bookmark shortcuts.
func (c *Controller) isMac() bool { return runtime.GOOS == "darwin" }

// reasonKey maps a stable command reason code to its localized text key.
func reasonKey(r command.Reason) string {
	switch r {
	case command.ReasonSelection:
		return "reason.selection"
	case command.ReasonNoArchive:
		return "reason.noArchive"
	case command.ReasonReadOnlyFormat:
		return "reason.readOnlyFormat"
	case command.ReasonCodecNotPorted:
		return "reason.codecNotPorted"
	case command.ReasonPlatform:
		return "reason.platform"
	case command.ReasonStageDeferred:
		return "reason.stageDeferred"
	case command.ReasonWrapperUnverified:
		return "reason.wrapperUnverified"
	case command.ReasonShareUnavailable:
		return "reason.shareUnavailable"
	case command.ReasonEngineUnavailable:
		return "reason.engineUnavailable"
	case command.ReasonSFXUnverified:
		return "reason.sfxUnverified"
	case command.ReasonComboUnsupported:
		return "reason.comboUnsupported"
	case command.ReasonBenchmarkUnavailable:
		return "reason.benchmarkUnavailable"
	}
	return "reason.unavailable"
}

// errorText renders a localized short message for an error from the app,
// platform or engine. It never includes a password.
func (c *Controller) errorText(err error) string {
	if err == nil {
		return ""
	}
	key, detail := errorInfo(err)
	if key == "err.unknown" {
		return c.trPeek(key, detail)
	}
	return c.trPeek(key)
}

// selectionArchiveBase returns the archive base name the dynamic labels and
// extract dialog use for the active panel's selection (or open archive).
func (c *Controller) selectionArchiveBase(p *Pane) string {
	snap := p.snapPeek()
	switch snap.Loc.kind {
	case locArchive:
		return snap.Loc.archiveName
	case locFS:
		chosen := p.chosenItems()
		archives := make([]item, 0, len(chosen))
		for _, it := range chosen {
			if it.IsArchive {
				archives = append(archives, it)
			}
		}
		if len(archives) == 1 {
			return archiveBaseName(archives[0].Name)
		}
		if len(archives) > 1 {
			return c.trPeek("status.multiArchives", len(archives))
		}
	}
	return c.trPeek("path.archiveTag")
}

// firstSelectedBase returns a name for "Add to <name>.7z" labels: the base
// name of the first selected item, or the current folder's name.
func (c *Controller) firstSelectedBase(p *Pane) string {
	if chosen := p.chosenItems(); len(chosen) > 0 {
		return strings.TrimSuffix(chosen[0].Name, filepath.Ext(chosen[0].Name))
	}
	snap := p.snapPeek()
	if snap.Loc.kind == locFS {
		return filepath.Base(snap.Loc.fsPath)
	}
	if snap.Loc.archiveName != "" {
		return snap.Loc.archiveName
	}
	return c.trPeek("ui.untitled")
}

// commandLabel returns the localized label for one command with its params.
// Dynamic labels use the active panel's selection; call it on the UI thread.
func (c *Controller) commandLabel(p *Pane, id command.ID, params command.Params) string {
	if p == nil {
		p = c.activePane()
	}
	base := ""
	switch id {
	case command.IDArchiveExtractTo:
		base = c.tr("cmd.archive.extract.to", c.selectionArchiveBase(p))
	case command.IDArchiveCreate7z, command.IDArchiveCreate7zAndShare:
		base = c.tr("cmd.archive.create.7z", c.firstSelectedBase(p))
	case command.IDArchiveCreateZip, command.IDArchiveCreateZipAndShare:
		base = c.tr("cmd.archive.create.zip", c.firstSelectedBase(p))
	case command.IDBookmarkAddCurrent, command.IDBookmarkOpen:
		base = c.tr(cmdLabelKey(string(id)), params.Slot)
		if id == command.IDBookmarkOpen {
			bookmarks := c.svc.Settings().Bookmarks
			if params.BookmarkPath != "" {
				base += " — " + abbreviatePath(params.BookmarkPath, 48)
			} else if params.Slot >= 0 && params.Slot < len(bookmarks) && bookmarks[params.Slot] != "" {
				base += " — " + abbreviatePath(bookmarks[params.Slot], 48)
			} else {
				base += " — -"
			}
		}
	case command.IDEditSelectPattern:
		if params.SelectMode == "deselect" {
			base = c.tr("cmd.edit.deselectPattern")
		} else {
			base = c.tr("cmd.edit.selectPattern")
		}
	case command.IDEditSelectByType:
		if params.SelectMode == "deselect" {
			base = c.tr("cmd.edit.deselectByType")
		} else {
			base = c.tr("cmd.edit.selectByType")
		}
	default:
		base = c.tr(cmdLabelKey(string(id)))
	}
	return base
}

func abbreviatePath(p string, max int) string {
	if len(p) <= max {
		return p
	}
	keep := max - 1
	head := keep / 3
	tail := keep - head
	if head < 1 {
		head = 1
	}
	return p[:head] + "…" + p[len(p)-tail:]
}

// baseOptions returns the UI-owned command options shared by every resolve.
func (c *Controller) baseOptions() command.Options {
	return command.Options{}
}

// resolveSelection resolves one command against an explicit filesystem
// selection. It never reads or mutates the active pane; the live platform,
// capabilities and gates still come from the app service.
func (c *Controller) resolveSelection(sel command.Selection, id command.ID, params command.Params, opts command.Options) (command.Invocation, error) {
	return c.svc.ResolveCommand(id, command.Context{
		Selection: sel,
		Params:    params,
		Options:   opts,
		Config:    command.Config{UpdatesEnabled: false, UpdatesSupported: false},
	})
}

func (c *Controller) anyAvailableSelection(sel command.Selection, ids []command.ID) bool {
	for _, id := range ids {
		inv, err := c.resolveSelection(sel, id, command.Params{}, c.baseOptions())
		if err == nil && inv.Present && inv.Availability.Available {
			return true
		}
	}
	return false
}

// perform resolves and executes one command against the active panel. A
// command whose resolved availability is false never runs; the user sees its
// reason instead of a fake result.
func (c *Controller) perform(id command.ID, params command.Params) {
	c.performIn(c.activePane(), id, params)
}

func (c *Controller) performIn(p *Pane, id command.ID, params command.Params) {
	// Hash commands never consume archive entries: an archive session shows
	// virtual entries, not filesystem paths, and archive-internal hashing has
	// no core support yet. Refuse before any resolution or plan so no entry
	// path can ever be handed to a filesystem hash request.
	if isHashCommand(id) && p != nil && p.snapPeek().Loc.kind == locArchive {
		c.showAlert("reason.stageDeferred", c.hiPeek("hash.archiveGuard"))
		return
	}
	inv, err := c.resolveFileUIAware(p, id, params, c.baseOptions())
	if err != nil {
		c.showAlert("err.unknown", err.Error())
		return
	}
	if !inv.Present || !inv.Availability.Available {
		c.showAlert("reason.unavailable", c.trPeek(reasonKey(inv.Availability.Reason)))
		return
	}
	c.execute(p, inv)
}

// execute dispatches an already-resolved, available command.
func (c *Controller) execute(p *Pane, inv command.Invocation) {
	switch inv.ID {
	case command.IDArchiveOpen:
		c.pickAndOpenArchive(p)
	case command.IDArchiveOpenWith:
		c.executeOpenWith(p, inv.Params.OpenType)
	case command.IDArchiveTest:
		c.startTestSelected(p)
	case command.IDArchiveExtract:
		c.openExtractDialog(p)
	case command.IDArchiveExtractHere:
		c.startDirectExtract(p, inv.ID, archive.ExtractHere)
	case command.IDArchiveExtractSmart:
		c.startDirectExtract(p, inv.ID, archive.ExtractSmart)
	case command.IDArchiveExtractTo:
		c.startDirectExtract(p, inv.ID, archive.ExtractTo)
	case command.IDArchiveCreate, command.IDArchiveCreate7z, command.IDArchiveCreateZip,
		command.IDArchiveCreateAndShare, command.IDArchiveCreate7zAndShare, command.IDArchiveCreateZipAndShare:
		c.executeCreate(p, inv.ID)
	case command.IDArchiveInfo:
		c.openArchiveInfo(p, inv)
	case command.IDArchiveModifyAdd, command.IDArchiveModifyDelete, command.IDArchiveModifyRename,
		command.IDArchiveModifyCopy, command.IDArchiveModifyMove, command.IDArchiveModifyComment:
		c.showAlert("reason.unavailable", c.trPeek("reason.stageDeferred"))
	case command.IDArchiveHashCRC32, command.IDArchiveHashCRC64, command.IDArchiveHashSHA1,
		command.IDArchiveHashSHA256, command.IDArchiveHashAll, command.IDArchiveHashSHA256ToFile,
		command.IDArchiveTestChecksum:
		c.startHashOperation(p, inv.ID, inv.Params.HashAlgorithm)
	case command.IDFileCreateFolder, command.IDFileCreateFile, command.IDFileRename,
		command.IDFileCopyTo, command.IDFileMoveTo, command.IDFileDelete, command.IDFileDeletePermanent:
		c.startFileOperation(p, inv.ID)

	case command.IDBookmarkAddCurrent:
		c.addBookmark(inv.Params.Slot)
	case command.IDBookmarkOpen:
		c.openBookmark(inv.Params)
	case command.IDEditSelectAll:
		c.selectAll(p)
	case command.IDEditDeselectAll:
		p.sel.Clear()
	case command.IDEditInvert:
		c.invertSelection(p)
	case command.IDEditSelectPattern:
		c.openPatternDialog(inv.Params.SelectMode)
	case command.IDEditSelectByType:
		c.selectByType(p, inv.Params.SelectMode)
	case command.IDViewFlat:
		c.toggleFlat(p)
	case command.IDViewDualPane:
		c.toggleDualPane()
	case command.IDViewSort:
		c.applySort(p, inv.Params.SortField, inv.Params.SortDirection)
	case command.IDViewRefresh:
		c.refresh(p)
	case command.IDViewAutoRefresh:
		c.toggleAutoRefresh()
	case command.IDViewMode:
		c.setViewMode(p, inv.Params.ViewMode)
	case command.IDGoBack:
		c.goBack(p)
	case command.IDGoForward:
		c.goForward(p)
	case command.IDGoUp:
		c.goUp(p)
	case command.IDGoHistory:
		c.openHistoryDialog()
	case command.IDGoOpenRoot:
		c.goRoot(p)

	case command.IDAppSettings:
		c.openSettings()
	case command.IDAppAbout:
		c.openAbout()
	case command.IDAppExit:
		c.requestQuit()
	case command.IDAppExportDiagnostics:
		c.exportDiagnostics()
	case command.IDHelpFeatures:
		c.openFeatures()
	case command.IDTaskCancelAll:
		c.cancelAllTasks()
	case command.IDTaskClearFinished:
		c.clearFinishedTasks()
	case command.IDSharePresent:
		c.shareActiveTask()
	case command.IDAppBenchmark:
		c.openBenchmarkDialog()
	default:
		c.showAlert("reason.unavailable", c.trPeek("ui.notImplemented", string(inv.ID)))
	}
}

func (c *Controller) pickAndOpenArchive(p *Pane) {
	dir := ""
	if snap := p.snapPeek(); snap.Loc.kind == locFS {
		dir = snap.Loc.fsPath
	}
	paths, err := c.opts.PickOpen(mygo.OpenDialogOptions{
		Title:       c.trPeek("picker.openArchive"),
		DefaultPath: dir,
		Filters: []mygo.FileFilter{
			{Name: c.trPeek("picker.openFilterArchives"), Extensions: archiveExtensions()},
			{Name: c.trPeek("picker.openFilterAll"), Extensions: []string{"*"}},
		},
	})
	if err != nil {
		c.showAlert("err.open", err.Error())
		return
	}
	if len(paths) == 0 {
		return
	}
	c.openArchive(p, paths[0])
}

func archiveExtensions() []string {
	return []string{"7z", "zip", "gz", "gzip", "bz2", "bzip2", "xz", "tar", "wim", "rar", "zst", "br", "lz4", "lz5", "liz"}
}

func (c *Controller) executeOpenWith(p *Pane, openType string) {
	chosen := p.chosenItems()
	if len(chosen) != 1 {
		c.showAlert("reason.selection", "")
		return
	}
	c.openArchiveWithPath(p, chosen[0].Path, openType)
}

// openArchiveWithPath applies the verified legacy open-type mapping to one
// explicit archive path. It never invokes an external program or executes any
// payload from the request.
func (c *Controller) openArchiveWithPath(p *Pane, archivePath, openType string) {
	format, ok := openTypeFormat(openType)
	if !ok {
		c.showAlert("reason.unavailable", c.trPeek("reason.selection"))
		return
	}
	c.openArchiveTyped(p, archivePath, format)
}

// openTypeFormat maps the verified legacy open types to archive formats.
func openTypeFormat(value string) (archive.Format, bool) {
	switch value {
	case "", "*", "#", "#:e":
		return "", value == ""
	case "7z":
		return archive.Format7z, true
	case "zip":
		return archive.FormatZip, true
	case "cab":
		return archive.Format("cab"), true
	case "rar":
		return archive.FormatRar, true
	}
	return "", false
}

// selectionArchivePaths returns the archive files the extract/test commands act
// on: the open archive in archive view, or the selected archive files.
func (c *Controller) selectionArchivePaths(p *Pane) []string {
	snap := p.snapPeek()
	if snap.Loc.kind == locArchive {
		return []string{snap.Loc.archivePath}
	}
	var out []string
	for _, it := range p.chosenItems() {
		if it.IsArchive {
			out = append(out, it.Path)
		}
	}
	return out
}

// startTestSelected plans and submits real Test tasks for the selected
// archives (or the open archive). It uses the real Plan/SubmitBatch path and
// never fakes a result.
func (c *Controller) startTestSelected(p *Pane) {
	paths := c.selectionArchivePaths(p)
	if len(paths) == 0 {
		c.showAlert("reason.noArchive", "")
		return
	}
	c.startTestPaths(paths, nil)
}

func (c *Controller) startTestPaths(paths []string, password []byte) {
	batchID := c.newBatchID()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		var cred *app.BatchCredential
		if len(password) > 0 {
			cred = app.NewBatchCredential(password)
		}
		intents := make([]app.JobIntent, 0, len(paths))
		var planErr error
		for _, archivePath := range paths {
			ref, err := archive.NewArchiveRef(archivePath)
			if err != nil {
				planErr = err
				break
			}
			req := archive.Request{Operation: archive.OperationTest, Archive: &ref}
			var plan archive.OperationPlan
			if cred != nil {
				plan, err = c.svc.Plan(ctx, req, cred)
			} else {
				plan, err = c.svc.Plan(ctx, req)
			}
			if err != nil {
				planErr = err
				break
			}
			intents = append(intents, app.JobIntent{BatchID: batchID, CommandID: command.IDArchiveTest, Plan: plan})
		}
		if planErr != nil {
			if cred != nil {
				cred.Destroy()
			}
			if isPasswordRequired(planErr) && len(password) == 0 {
				c.post(func() {
					c.askPassword("password.title", "password.messageOpen", len(paths) > 1, "", func(pw []byte, reuse bool) error {
						c.startTestPaths(paths, append([]byte(nil), pw...))
						if reuse && len(paths) > 1 {
							c.setBatchPassword(batchID, pw)
						}
						return nil
					})
				})
				return
			}
			c.post(func() {
				key, detail := errorInfo(planErr)
				c.showAlert(key, detail)
			})
			return
		}
		var opts []app.SubmitOptions
		if cred != nil {
			opts = append(opts, app.SubmitOptions{Credential: cred})
		}
		_, err := c.svc.SubmitBatch(intents, opts...)
		if err != nil {
			if cred != nil {
				cred.Destroy()
			}
			c.post(func() { c.showAlert("err.unknown", err.Error()) })
			return
		}
		c.post(func() {
			c.refreshTasks()
			c.taskOpen.Set(true)
			c.toast("toast.taskQueued", c.trPeek(cmdLabelKey(string(command.IDArchiveTest))))
		})
	}()
}

// startDirectExtract submits an extract job for the selected archives without
// a dialog: Smart/Here/To.
func (c *Controller) startDirectExtract(p *Pane, id command.ID, layout archive.ExtractLayout) {
	paths := c.selectionArchivePaths(p)
	c.startDirectExtractPaths(p, id, layout, paths, nil)
}

// startDirectExtractPaths runs a direct extract for explicit archive paths.
// A non-nil sel is used for command resolution so a shell request never
// depends on, or changes, the active pane's selection.
func (c *Controller) startDirectExtractPaths(p *Pane, id command.ID, layout archive.ExtractLayout, paths []string, sel *command.Selection) {
	if len(paths) == 0 {
		c.showAlert("reason.noArchive", "")
		return
	}
	if layout == archive.ExtractHere && len(paths) > 1 {
		c.showAlert("reason.selection", "")
		return
	}
	jobs := make([]extractJob, 0, len(paths))
	for _, archivePath := range paths {
		targetDir := filepath.Dir(archivePath)
		jobs = append(jobs, extractJob{archivePath: archivePath, targetDir: targetDir})
	}
	c.startExtractJobs(extractRun{
		p:         p,
		commandID: id,
		jobs:      jobs,
		layout:    layout,
		overwrite: archive.OverwriteAsk,
		sel:       sel,
	})
}

// executeCreate opens the create dialog (or performs the direct preset) for
// the filesystem selection.
func (c *Controller) executeCreate(p *Pane, id command.ID) {
	// New-archive create is only for a filesystem selection; archive-internal
	// selections never silently become a new archive.
	if snap := p.snapPeek(); snap.Loc.kind != locFS {
		c.showAlert("reason.selection", "")
		return
	}
	chosen := p.chosenItems()
	inputs := make([]string, 0, len(chosen))
	for _, it := range chosen {
		inputs = append(inputs, it.Path)
	}
	dir := p.snapPeek().Loc.fsPath
	if dir == "" && len(inputs) > 0 {
		dir = filepath.Dir(inputs[0])
	}
	c.executeCreateWithInputs(p, id, inputs, dir, nil)
}

// executeCreatePaths opens the create flow for explicit filesystem inputs.
// The command is resolved against the explicit selection, so a shell request
// never depends on, or changes, the active pane's selection.
func (c *Controller) executeCreatePaths(p *Pane, id command.ID, paths []string, sel *command.Selection) {
	if len(paths) == 0 {
		c.showAlert("reason.selection", "")
		return
	}
	dir := filepath.Dir(paths[0])
	c.executeCreateWithInputs(p, id, paths, dir, sel)
}

func (c *Controller) executeCreateWithInputs(p *Pane, id command.ID, inputs []string, dir string, sel *command.Selection) {
	c.openCreateDialogWithInputs(p, id, inputs, dir, sel)
	form := c.create
	if form == nil {
		return
	}
	// Direct presets (.7z/.zip, plain or sharing) submit right away with the
	// chosen format and remembered non-password compression settings. They
	// never overwrite an existing target silently: when the target exists the
	// dialog stays open for the explicit overwrite confirmation.
	switch id {
	case command.IDArchiveCreate7z, command.IDArchiveCreateZip,
		command.IDArchiveCreate7zAndShare, command.IDArchiveCreateZipAndShare:
		if form.previewOnly || form.existing.Peek() {
			return
		}
		c.createOpen.Set(false)
		c.submitCreate()
	}
}

// applySort applies a view.sort command to the panel.
func (c *Controller) applySort(p *Pane, field, direction string) {
	column := ""
	switch field {
	case "name":
		column = "name"
	case "type":
		column = "type"
	case "date":
		column = "modified"
	case "size":
		column = "size"
	case "", "none":
		p.sort.Set(ui.SortOrder{})
		return
	}
	p.sort.Set(ui.SortOrder{Column: column, Descending: direction == "desc"})
}

func (c *Controller) toggleFlat(p *Pane) {
	next := !p.flat.Peek()
	p.flat.Set(next)
	// Reload the panel in place so the listing reflects flat or folder view.
	snap := p.snapPeek()
	if snap.Loaded {
		if snap.Loc.kind == locArchive {
			c.beginLoad(p, snap.Loc, loadReplace)
		} else {
			c.beginLoad(p, snap.Loc, loadReplace)
		}
	}
}

func (c *Controller) toggleDualPane() {
	next := !c.dual.Peek()
	c.dual.Set(next)
	if next {
		b := c.panes[1]
		if snap := b.snapPeek(); snap.Loading && !snap.Loaded {
			c.beginLoad(b, snap.Loc, loadInitial)
		}
		if c.active.Peek() == 0 {
			c.setActive(1)
		} else {
			c.setActive(0)
		}
	} else {
		c.setActive(0)
	}
}

func (c *Controller) setViewMode(p *Pane, mode string) {
	switch mode {
	case "", "details":
		p.mode.Set("details")
	case "list", "largeIcons", "smallIcons":
		p.mode.Set(mode)
	}
}

// selectAll chooses every visible row in the panel.
func (c *Controller) selectAll(p *Pane) {
	snap := p.snapPeek()
	for _, it := range snap.Entries {
		p.sel.Add(it.Key)
	}
	if len(snap.Entries) > 0 {
		p.focusKey.Set(snap.Entries[0].Key)
	}
}

func (c *Controller) invertSelection(p *Pane) {
	snap := p.snapPeek()
	next := make([]string, 0, len(snap.Entries))
	for _, it := range snap.Entries {
		if !p.sel.PeekHas(it.Key) {
			next = append(next, it.Key)
		}
	}
	p.sel.Replace(next...)
}

// selectByType selects or deselects rows of the focused item's kind: folders
// for a folder, the same extension group for a file, and the extensionless
// group for a name without one.
func (c *Controller) selectByType(p *Pane, mode string) {
	focus, ok := p.focusedItem()
	if !ok {
		return
	}
	snap := p.snapPeek()
	match := func(it item) bool {
		if focus.IsDir {
			return it.IsDir
		}
		if it.IsDir {
			return false
		}
		return it.Ext == focus.Ext
	}
	if mode == "deselect" {
		for _, it := range snap.Entries {
			if match(it) {
				p.sel.Delete(it.Key)
			}
		}
		return
	}
	for _, it := range snap.Entries {
		if match(it) {
			p.sel.Add(it.Key)
		}
	}
}

// addBookmark stores the active panel's path in a non-sensitive local
// bookmark slot. Archive views store the archive file path so opening the
// bookmark reopens the archive.
func (c *Controller) addBookmark(slot int) {
	if slot < 0 || slot > 9 {
		return
	}
	p := c.activePane()
	snap := p.snapPeek()
	var target string
	switch snap.Loc.kind {
	case locFS:
		target = snap.Loc.fsPath
	case locArchive:
		target = snap.Loc.archivePath
	default:
		c.showAlert("reason.selection", "")
		return
	}
	next := c.svc.Settings()
	next.Bookmarks[slot] = target
	if err := c.svc.SaveSettings(next); err != nil {
		c.showAlert("err.unknown", err.Error())
		return
	}
	c.bumpSettings()
	c.toast("toast.done")
}

// openBookmark navigates the active panel to a stored bookmark (or an explicit
// path). Folders navigate; archive files open in the panel.
func (c *Controller) openBookmark(params command.Params) {
	path := params.BookmarkPath
	if path == "" {
		bookmarks := c.svc.Settings().Bookmarks
		if params.Slot < 0 || params.Slot >= len(bookmarks) {
			return
		}
		path = bookmarks[params.Slot]
	}
	if path == "" {
		return
	}
	p := c.activePane()
	if info, err := os.Stat(path); err == nil {
		if info.IsDir() {
			c.navigateFS(p, path)
			return
		}
		if _, ok := archiveFormatForName(path); ok {
			c.openArchive(p, path)
			return
		}
	}
	c.showAlert("err.missing", path)
}

// openHistoryDialog refreshes the active panel's history list and shows the
// picker dialog.
func (c *Controller) openHistoryDialog() {
	p := c.activePane()
	items := make([]historyView, 0, len(p.history))
	for i := len(p.history) - 1; i >= 0; i-- {
		loc := p.history[i]
		hv := historyView{Index: i, Label: c.locationLabel(loc), Current: i == p.histIdx}
		items = append(items, hv)
	}
	c.historyItems.Set(items)
	c.historyOpen.Set(true)
}

func (c *Controller) locationLabel(loc location) string {
	switch loc.kind {
	case locFS:
		return loc.fsPath
	case locArchive:
		if loc.archivePrefix == "" {
			return loc.archivePath
		}
		return loc.archivePath + " › " + strings.TrimSuffix(loc.archivePrefix, "/")
	}
	return ""
}

// jumpHistory navigates the active panel to a history index. The target is
// loaded as a fresh history entry, so jumping keeps the full trail.
func (c *Controller) jumpHistory(index int) {
	p := c.activePane()
	if index < 0 || index >= len(p.history) {
		return
	}
	loc := p.history[index]
	c.historyOpen.Set(false)
	c.beginLoad(p, loc, loadPush)
}

// requestQuit confirms before quitting when tasks are active.
func (c *Controller) requestQuit() {
	active := 0
	for _, v := range c.tasks.Peek() {
		if v.State.IsActive() {
			active++
		}
	}
	if active == 0 {
		c.opts.Quit()
		return
	}
	c.quitActive = active
	c.quitOpen.Set(true)
}

// confirmQuit cancels active tasks and quits after the user confirms.
func (c *Controller) confirmQuit() {
	c.approvedQuit = true
	c.quitOpen.Set(false)
	_ = c.svc.CancelAll()
	c.opts.Quit()
}

// exportDiagnostics writes a local redacted summary with the user's chosen
// path. It never uploads, never contains a password and never includes archive
// contents.
func (c *Controller) exportDiagnostics() {
	path, err := c.opts.PickSave(mygo.SaveDialogOptions{Title: c.trPeek("picker.saveDiagnostics"), DefaultPath: "mygozip-diagnostics.json"})
	if err != nil {
		c.showAlert("diagnostics.failed", err.Error())
		return
	}
	if path == "" {
		c.toast("diagnostics.cancelled")
		return
	}
	doc := c.diagnosticsDocument()
	data, jerr := json.MarshalIndent(doc, "", "  ")
	if jerr != nil {
		c.showAlert("diagnostics.failed", jerr.Error())
		return
	}
	if werr := os.WriteFile(path, data, 0o600); werr != nil {
		c.showAlert("diagnostics.failed", werr.Error())
		return
	}
	c.toast("diagnostics.exported", path)
}

type diagnosticsDoc struct {
	App         string            `json:"app"`
	Version     string            `json:"version"`
	BuildType   string            `json:"buildType"`
	Platform    string            `json:"platform"`
	OS          string            `json:"os"`
	Arch        string            `json:"arch"`
	Generated   string            `json:"generated"`
	SnapshotID  string            `json:"snapshotId"`
	Build       archive.BuildInfo `json:"build"`
	Formats     []diagFormat      `json:"formats"`
	SafeExtract bool              `json:"supportsSafeExtract"`
	Tasks       []diagTask        `json:"tasks"`
	Settings    diagSettings      `json:"settings"`
	Note        string            `json:"note"`
}

type diagFormat struct {
	Format   string `json:"format"`
	Read     bool   `json:"read"`
	Write    bool   `json:"write"`
	Levels   uint64 `json:"writeLevels"`
	Methods  int    `json:"writeMethods"`
	Encrypts int    `json:"writeEncryption"`
}

type diagTask struct {
	ID        string `json:"id"`
	CommandID string `json:"commandId"`
	State     string `json:"state"`
	Files     int    `json:"files,omitempty"`
	Failed    int    `json:"failed,omitempty"`
	HasError  bool   `json:"hasError,omitempty"`
}

type diagSettings struct {
	Language  string `json:"language"`
	Bookmarks int    `json:"bookmarks"`
}

// diagnosticsDocument builds the local, redacted diagnostics summary. It has no
// password, no archive entry contents and no recipient information.
func (c *Controller) diagnosticsDocument() diagnosticsDoc {
	caps := c.svc.Capabilities()
	doc := diagnosticsDoc{
		App:         "MyGoZip",
		Version:     c.opts.Version,
		BuildType:   c.opts.BuildType,
		Platform:    c.opts.Platform,
		OS:          c.opts.OS,
		Arch:        c.opts.Arch,
		Generated:   time.Now().UTC().Format(time.RFC3339),
		SnapshotID:  caps.SnapshotID,
		Build:       caps.Build,
		SafeExtract: caps.SupportsSafeExtract,
		Note:        "Local redacted summary; contains no password, archive contents or recipient. Never uploaded.",
	}
	for _, fc := range caps.Formats {
		doc.Formats = append(doc.Formats, diagFormat{
			Format:   string(fc.Format),
			Read:     fc.Read,
			Write:    fc.Write,
			Levels:   uint64(fc.WriteLevels),
			Methods:  len(fc.WriteCodecs),
			Encrypts: len(fc.WriteEncryption),
		})
	}
	for _, v := range c.tasks.Peek() {
		dt := diagTask{ID: v.ID, CommandID: string(v.CommandID), State: string(v.State), HasError: v.Error != nil}
		if v.Result != nil {
			dt.Files = v.Result.Files
			dt.Failed = len(v.Result.Failures)
		}
		doc.Tasks = append(doc.Tasks, dt)
	}
	st := c.svc.Settings()
	bookmarks := 0
	for _, b := range st.Bookmarks {
		if b != "" {
			bookmarks++
		}
	}
	doc.Settings = diagSettings{Language: string(st.Language), Bookmarks: bookmarks}
	return doc
}

// task helpers used by the task center.

func (c *Controller) cancelTask(id string) {
	if err := c.svc.Cancel(id); err != nil {
		c.showAlert("err.unknown", err.Error())
		return
	}
	c.refreshTasks()
}

func (c *Controller) cancelAllTasks() {
	if err := c.svc.CancelAll(); err != nil {
		c.showAlert("err.unknown", err.Error())
		return
	}
	c.refreshTasks()
}

func (c *Controller) clearFinishedTasks() {
	c.svc.ClearFinished()
	c.refreshTasks()
}

func (c *Controller) revealTask(v app.TaskView) {
	path := ""
	if v.FileResult != nil {
		if len(v.FileResult.Artifacts) > 0 {
			path = v.FileResult.Artifacts[0]
		}
		if path == "" {
			c.toast("toast.nothingToDo")
			return
		}
		if err := c.svc.Reveal(path); err != nil {
			c.showAlert("err.reveal", err.Error())
		}
		return
	}
	if v.Result != nil && len(v.Result.Artifacts) > 0 {
		path = v.Result.Artifacts[0]
	}
	if path == "" && v.Result != nil && len(v.Result.Failures) > 0 {
		path = v.Result.Failures[0].Path
	}
	if path == "" {
		// Locate the archive or target directory a task referred to.
		if plan := c.lastPlanFor(v.ID); plan != nil {
			if plan.Target.Root != "" {
				path = plan.Target.Root
			} else if plan.Source.Archive != nil {
				path = plan.Source.Archive.Path
			}
		}
	}
	if path == "" {
		c.toast("toast.nothingToDo")
		return
	}
	if err := c.svc.Reveal(path); err != nil {
		c.showAlert("err.reveal", err.Error())
	}
}

// lastPlanFor is not persisted by the task service; reveal falls back to task
// artifacts. It exists so reveal never invents a path.
func (c *Controller) lastPlanFor(id string) *archive.OperationPlan { return nil }

// shareTask presents every successful artifact of one completed task through
// one system share call. It never deletes or moves the archive and reports
// "opened", not "sent".
func (c *Controller) shareTask(v app.TaskView) {
	if v.Result == nil || len(v.Result.Artifacts) == 0 {
		c.showAlert("err.share", c.trPeek("reason.selection"))
		return
	}
	files := append([]string(nil), v.Result.Artifacts...)
	title := filepath.Base(files[0])
	if len(files) > 1 {
		title = c.trPeek("tasks.title")
	}
	c.setShareState(v.ID, shareState{Preparing: true})
	go func() {
		err := c.svc.Share(files, title)
		c.post(func() {
			if err != nil {
				c.setShareState(v.ID, shareState{Error: err.Error()})
				c.showAlert("err.share", err.Error())
				return
			}
			c.setShareState(v.ID, shareState{Shown: true})
			c.toast("task.followUpShown")
		})
	}()
}

// shareActiveTask shares artifacts of the first completed task that has any.
func (c *Controller) shareActiveTask() {
	for _, v := range c.tasks.Peek() {
		if v.Result != nil && len(v.Result.Artifacts) > 0 {
			c.shareTask(v)
			return
		}
	}
	c.showAlert("reason.selection", "")
}
