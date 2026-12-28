package appui

import (
	"context"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/archive"
	"mygozip/internal/command"
)

// historyView is one row of the folders history dialog.
type historyView struct {
	Index   int
	Label   string
	Current bool
}

// archiveInfo is what the Info dialog shows. It is filled only from a real
// Inspect listing or the open panel's summary; nothing is invented.
type archiveInfo struct {
	Path      string
	Format    archive.Format
	Entries   int
	Files     int
	Dirs      int
	Encrypted int
	Size      int64
	Packed    int64
	Warnings  []archive.Warning
}

func (c *Controller) showArchiveInfo(info archiveInfo) {
	c.infoData = &info
	c.infoOpen.Set(true)
}

// openArchiveInfo shows archive information from the open archive's summary or
// by really inspecting the selected archive file.
func (c *Controller) openArchiveInfo(p *Pane, inv command.Invocation) {
	snap := p.snapPeek()
	if snap.Archive && snap.Summary != nil {
		c.showArchiveInfo(archiveInfo{
			Path:      snap.Summary.Path,
			Format:    snap.Summary.Format,
			Entries:   snap.Summary.Entries,
			Files:     snap.Summary.Files,
			Dirs:      snap.Summary.Dirs,
			Encrypted: snap.Summary.Encrypted,
			Size:      snap.Summary.Size,
			Packed:    snap.Summary.PackedSize,
			Warnings:  snap.Summary.Warnings,
		})
		return
	}
	paths := c.selectionArchivePaths(p)
	if len(paths) == 0 {
		c.showAlert("reason.noArchive", "")
		return
	}
	c.inspectArchiveInfo(paths[0], nil)
}

// inspectArchiveInfo reads one archive for the Info dialog; on an encrypted
// header it prompts for a password and retries with a temporary credential.
func (c *Controller) inspectArchiveInfo(archivePath string, password []byte) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		ref, err := archive.NewArchiveRef(archivePath)
		if err != nil {
			c.post(func() { c.showAlert("err.invalidPath", err.Error()) })
			return
		}
		var cred *app.BatchCredential
		if len(password) > 0 {
			cred = app.NewBatchCredential(password)
			defer cred.Destroy()
		}
		var listing archive.ArchiveListing
		if cred != nil {
			listing, err = c.inspect(ctx, ref, archive.InspectOptions{}, cred)
		} else {
			listing, err = c.inspect(ctx, ref, archive.InspectOptions{})
		}
		if err != nil {
			if isPasswordRequired(err) {
				c.post(func() {
					initErr := ""
					if len(password) > 0 {
						initErr = c.trPeek("password.wrong")
					}
					c.askPassword("password.title", "password.messageOpen", false, initErr, func(pw []byte, _ bool) error {
						c.inspectArchiveInfo(archivePath, append([]byte(nil), pw...))
						return nil
					})
				})
				return
			}
			c.post(func() {
				key, detail := errorInfo(err)
				c.showAlert(key, detail)
			})
			return
		}
		info := archiveInfo{Path: archivePath, Format: listing.Format, Warnings: append([]archive.Warning(nil), listing.Warnings...)}
		for _, e := range listing.Entries {
			info.Entries++
			if e.Directory {
				info.Dirs++
			} else {
				info.Files++
			}
			if e.Encrypted {
				info.Encrypted++
			}
			info.Size += e.Size
			info.Packed += e.PackedSize
		}
		c.post(func() { c.showArchiveInfo(info) })
	}()
}

// --- password prompt -------------------------------------------------------

type passwordForm struct {
	titleKey   string
	messageKey string
	pw         *ui.Signal[string]
	show       *ui.Signal[bool]
	reuse      *ui.Signal[bool]
	err        *ui.Signal[string]
	allowReuse bool
	submit     func(pw []byte, reuse bool) error
}

func (f *passwordForm) wipe() {
	if f != nil && f.pw != nil {
		f.pw.Set("")
	}
}

// askPassword opens the password prompt and wires its submit callback. The
// callback returns an error to keep the dialog open with that error; nil closes
// it and wipes the field.
func (c *Controller) askPassword(titleKey, messageKey string, allowReuse bool, initialErr string, submit func(pw []byte, reuse bool) error) {
	form := &passwordForm{
		titleKey:   titleKey,
		messageKey: messageKey,
		pw:         ui.NewSignal(""),
		show:       ui.NewSignal(false),
		reuse:      ui.NewSignal(false),
		err:        ui.NewSignal(initialErr),
		allowReuse: allowReuse,
		submit:     submit,
	}
	c.password = form
	c.passwordOpen.Set(true)
}

// promptArchivePassword asks for the password of an archive being opened and
// retries Inspect with one explicit in-memory credential.
func (c *Controller) promptArchivePassword(p *Pane, loc location, mode loadMode, prev paneSnap, wrong bool) {
	restore := prev
	if !prev.Loaded {
		restore = paneSnap{Loc: loc, Loaded: true, ErrKey: "err.passwordRequired"}
	}
	p.snap.Set(restore)
	initErr := ""
	if wrong {
		initErr = c.trPeek("password.wrong")
	}
	c.askPassword("password.title", "password.messageOpen", false, initErr, func(pw []byte, _ bool) error {
		cred := app.NewBatchCredential(pw)
		p.snap.Set(restore)
		c.startLoad(p, loc, mode, cred)
		return nil
	})
}

func (c *Controller) submitPassword() {
	form := c.password
	if form == nil {
		return
	}
	pw := form.pw.Peek()
	if pw == "" {
		form.err.Set(c.trPeek("password.required"))
		return
	}
	if err := form.submit([]byte(pw), form.reuse.Peek()); err != nil {
		form.err.Set(c.errorText(err))
		return
	}
	c.passwordOpen.Set(false)
	form.wipe()
}

func (c *Controller) passwordDialog() {
	ui.Dialog(c.passwordOpen, func(panel ui.Element) {
		form := c.password
		if form == nil {
			return
		}
		ui.OnCleanup(form.wipe)
		panel.Style(s.Width(440)).Label(c.trPeek(form.titleKey))
		ui.Column().Style(s.Gap(12)).Children(func() {
			ui.Text(func() string { return c.tr(form.titleKey) }).Style(s.FontSize(16), s.FontWeight(s.Semibold))
			if form.messageKey != "" {
				ui.Text(func() string { return c.tr(form.messageKey) }).Style(s.TextColor(s.Palette.TextMuted))
			}
			pwInput := ui.TextInput(form.pw).Password(func() bool { return !form.show.Get() }).OnSubmit(c.submitPassword).Label(c.trPeek("password.hint")).Key("password")
			pwInput.Focus()
			ui.Row().Style(s.Gap(12), s.Align(s.Center)).Children(func() {
				ui.Checkbox(form.show, c.trPeek("password.hint")+" · "+c.trPeek("dlg.showPassword"))
				if form.allowReuse {
					ui.Checkbox(form.reuse, c.trPeek("password.reuse"))
				}
			})
			ui.Show(func() bool { return form.err.Get() != "" }, func() {
				ui.Text(func() string { return form.err.Get() }).Style(s.TextColor(s.Palette.Danger), s.FontSize(13))
			})
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				ui.Button(c.tf("password.cancel")).OnClick(func() { c.passwordOpen.Set(false) })
				ui.PrimaryButton(c.tf("password.ok")).Key("password-ok").OnClick(c.submitPassword)
			})
		})
	})
}

// --- pattern select dialog -------------------------------------------------

type patternForm struct {
	mode    string
	pattern *ui.Signal[string]
	err     *ui.Signal[string]
}

func (c *Controller) openPatternDialog(mode string) {
	if mode != "deselect" {
		mode = "select"
	}
	c.pattern = &patternForm{mode: mode, pattern: ui.NewSignal(""), err: ui.NewSignal("")}
	c.patternOpen.Set(true)
}

// wildcardMatch matches a case-insensitive wildcard pattern with * and ? against
// a file name; unlike path.Match, * also crosses a display path's '/' in the
// flat view, as selection masks do.
func wildcardMatch(pattern, name string) bool {
	p := []rune(strings.ToLower(pattern))
	n := []rune(strings.ToLower(name))
	pi, ni := 0, 0
	star, match := -1, 0
	for ni < len(n) {
		if pi < len(p) && (p[pi] == '?' || p[pi] == n[ni]) {
			pi++
			ni++
			continue
		}
		if pi < len(p) && p[pi] == '*' {
			star = pi
			match = ni
			pi++
			continue
		}
		if star >= 0 {
			pi = star + 1
			match++
			ni = match
			continue
		}
		return false
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

func (c *Controller) applyPattern() {
	form := c.pattern
	if form == nil {
		return
	}
	pat := strings.TrimSpace(form.pattern.Peek())
	if pat == "" {
		form.err.Set(c.trPeek("pattern.empty"))
		return
	}
	p := c.activePane()
	matched := 0
	for _, it := range p.snapPeek().Entries {
		if !wildcardMatch(pat, it.Name) {
			continue
		}
		matched++
		if form.mode == "deselect" {
			p.sel.Delete(it.Key)
		} else {
			p.sel.Add(it.Key)
			if matched == 1 {
				p.focusKey.Set(it.Key)
			}
		}
	}
	c.patternOpen.Set(false)
}

func (c *Controller) patternDialog() {
	ui.Dialog(c.patternOpen, func(panel ui.Element) {
		form := c.pattern
		if form == nil {
			return
		}
		titleKey := "pattern.titleSelect"
		if form.mode == "deselect" {
			titleKey = "pattern.titleDeselect"
		}
		panel.Style(s.Width(460)).Label(c.trPeek(titleKey))
		ui.Column().Style(s.Gap(12)).Children(func() {
			ui.Text(c.trPeek(titleKey)).Style(s.FontSize(16), s.FontWeight(s.Semibold))
			patInput := ui.TextInput(form.pattern).Placeholder("*.txt").OnSubmit(c.applyPattern).Label(c.trPeek("pattern.label")).Key("pattern")
			patInput.Focus()
			ui.Text(c.trPeek("pattern.note")).Style(s.TextColor(s.Palette.TextMuted), s.FontSize(12))
			ui.Show(func() bool { return form.err.Get() != "" }, func() {
				ui.Text(func() string { return form.err.Get() }).Style(s.TextColor(s.Palette.Danger), s.FontSize(13))
			})
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				ui.Button(c.tf("dlg.cancel")).OnClick(func() { c.patternOpen.Set(false) })
				ui.PrimaryButton(c.tf("dlg.select")).Key("pattern-ok").OnClick(c.applyPattern)
			})
		})
	})
}

// --- history dialog --------------------------------------------------------

func (c *Controller) historyDialog() {
	ui.Dialog(c.historyOpen, func(panel ui.Element) {
		panel.Style(s.Width(560)).Label(c.trPeek("history.title"))
		ui.Column().Style(s.Gap(10)).Children(func() {
			ui.Text(c.trPeek("history.title")).Style(s.FontSize(16), s.FontWeight(s.Semibold))
			ui.Text(c.trPeek("history.note")).Style(s.TextColor(s.Palette.TextMuted), s.FontSize(12))
			ui.ScrollView().Style(s.MaxHeight(320), s.MinHeight(80)).Children(func() {
				ui.Column().Style(s.Gap(2)).Children(func() {
					ui.Show(func() bool { return len(c.historyItems.Get()) == 0 }, func() {
						ui.Text(c.trPeek("history.empty")).Style(s.TextColor(s.Palette.TextMuted))
					}, func() {
						ui.For(c.historyItems, func(h historyView) int { return h.Index }, func(h historyView) {
							label := h.Label
							if h.Current {
								label += "  ·  " + c.trPeek("history.title")
							}
							ui.Button(label).Key("history-"+itoa(h.Index)).Style(s.Width(s.Fill), s.Justify(s.Start)).OnClick(func() { c.jumpHistory(h.Index) })
						})
					})
				})
			})
			ui.Row().Style(s.Justify(s.End)).Children(func() {
				ui.Button(c.tf("history.back")).OnClick(func() { c.historyOpen.Set(false) })
			})
		})
	})
}

// --- info dialog -----------------------------------------------------------

func (c *Controller) infoDialog() {
	ui.Dialog(c.infoOpen, func(panel ui.Element) {
		info := c.infoData
		if info == nil {
			return
		}
		panel.Style(s.Width(520)).Label(c.trPeek("info.title"))
		warningText := ""
		for _, w := range info.Warnings {
			if warningText != "" {
				warningText += "; "
			}
			warningText += w.Code
		}
		if warningText == "" {
			warningText = c.trPeek("info.noWarnings")
		}
		row := func(label, value string) {
			ui.Row().Style(s.Gap(12), s.Align(s.Start)).Children(func() {
				ui.Text(label).Style(s.Width(120), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
				ui.Text(value).Style(s.Grow(1))
			})
		}
		ui.Column().Style(s.Gap(8)).Children(func() {
			ui.Text(c.trPeek("info.title")).Style(s.FontSize(16), s.FontWeight(s.Semibold))
			row(c.trPeek("info.path"), info.Path)
			row(c.trPeek("info.format"), c.formatName(info.Format))
			row(c.trPeek("info.entries"), itoa(info.Entries))
			row(c.trPeek("info.files"), itoa(info.Files))
			row(c.trPeek("info.directories"), itoa(info.Dirs))
			row(c.trPeek("info.size"), formatSize(info.Size))
			row(c.trPeek("info.packed"), formatSize(info.Packed))
			row(c.trPeek("info.encrypted"), itoa(info.Encrypted))
			row(c.trPeek("info.warnings"), warningText)
			ui.Row().Style(s.Justify(s.End)).Children(func() {
				ui.PrimaryButton(c.tf("dlg.close")).OnClick(func() { c.infoOpen.Set(false) })
			})
		})
	})
}

// --- about dialog ----------------------------------------------------------

func (c *Controller) openAbout() { c.aboutOpen.Set(true) }

func (c *Controller) aboutDialog() {
	ui.Dialog(c.aboutOpen, func(panel ui.Element) {
		panel.Style(s.Width(520)).Label(c.trPeek("about.title"))
		buildTypeKey := "settings.about.development"
		if c.opts.BuildType == "release" {
			buildTypeKey = "settings.about.release"
		}
		ui.Column().Style(s.Gap(10)).Children(func() {
			ui.Row().Style(s.Gap(12), s.Align(s.Center)).Children(func() {
				ui.Icon(appIcons.Archive).Style(s.Width(40), s.Height(40), s.TextColor(s.Palette.Accent))
				ui.Column().Style(s.Gap(2)).Children(func() {
					ui.Text("MyGoZip").Style(s.FontSize(20), s.FontWeight(s.Bold))
					ui.Text(c.trPeek("about.short")).Style(s.TextColor(s.Palette.TextMuted))
				})
			})
			ui.Divider()
			ui.Row().Style(s.Gap(12)).Children(func() {
				ui.Text(c.trPeek("settings.about.version")).Style(s.Width(120), s.TextColor(s.Palette.TextMuted))
				ui.Text(c.opts.Version)
			})
			ui.Row().Style(s.Gap(12)).Children(func() {
				ui.Text(c.trPeek("settings.about.build")).Style(s.Width(120), s.TextColor(s.Palette.TextMuted))
				ui.Text(c.trPeek(buildTypeKey))
			})
			ui.Row().Style(s.Gap(12)).Children(func() {
				ui.Text(c.trPeek("settings.about.platform")).Style(s.Width(120), s.TextColor(s.Palette.TextMuted))
				ui.Text(c.opts.Platform + " · " + c.opts.OS + "/" + c.opts.Arch)
			})
			ui.Text(c.trPeek("settings.about.offline")).Style(s.FontSize(13))
			ui.Text(c.trPeek("settings.about.licenseNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			ui.Text(c.trPeek("settings.about.iconNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			ui.Text(c.trPeek("settings.about.nana")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			ui.Text(c.trPeek("about.builtBy")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			ui.Row().Style(s.Justify(s.End)).Children(func() {
				ui.PrimaryButton(c.tf("about.close")).OnClick(func() { c.aboutOpen.Set(false) })
			})
		})
	})
}

// --- feature coverage dialog ----------------------------------------------

type featureFormat struct {
	Name    string
	Read    bool
	Write   bool
	Group   string
	Levels  string
	Methods string
}

type featureGate struct {
	Name     string
	Verified bool
}

type featureCommand struct {
	Name  string
	State string
}

type featureData struct {
	Formats     []featureFormat
	Readable    int
	Writable    int
	SafeExtract bool
	Gates       []featureGate
	Commands    []featureCommand
	Snapshot    string
	Platform    string
	Build       string
}

func (c *Controller) openFeatures() {
	c.featureData = c.buildFeatureData()
	c.featuresOpen.Set(true)
}

// buildFeatureData reads the live capability snapshot and resolves graders
// from the one command registry; it never calls the engine and never writes.
func (c *Controller) buildFeatureData() *featureData {
	caps := c.svc.Capabilities()
	cat := archive.DefaultCatalog()
	data := &featureData{Snapshot: caps.SnapshotID, SafeExtract: caps.SupportsSafeExtract,
		Platform: c.opts.Platform + " · " + c.opts.OS + "/" + c.opts.Arch,
		Build:    caps.Build.UpstreamTag + " · " + caps.Build.UpstreamCommit}
	for _, fc := range caps.Formats {
		if fc.Read {
			data.Readable++
		}
		if fc.Write {
			data.Writable++
		}
		profile, _ := cat.FormatProfile(fc.Format)
		group := c.trPeek("fmt.group.readonly")
		switch profile.Group {
		case archive.FormatGroupGUI:
			group = c.trPeek("fmt.group.gui")
		case archive.FormatGroupExtension:
			group = c.trPeek("fmt.group.extension")
		}
		ff := featureFormat{Name: c.formatName(fc.Format), Read: fc.Read, Write: fc.Write, Group: group}
		if fc.Write {
			var lv []string
			for _, l := range fc.WriteLevels.Levels() {
				lv = append(lv, itoa(int(l)))
			}
			ff.Levels = strings.Join(lv, "/")
			var ms []string
			for _, m := range fc.WriteCodecs {
				ms = append(ms, c.codecName(m))
			}
			ff.Methods = strings.Join(ms, ", ")
		}
		data.Formats = append(data.Formats, ff)
	}
	data.Gates = c.gateProbes()
	for _, e := range command.DefaultRegistry().Entries() {
		if !e.Menu {
			continue
		}
		inv, err := c.resolveActive(e.ID, command.Params{Slot: 0, SelectMode: "select", Pattern: "*", Type: "auto", SortField: "name", SortDirection: "asc", ViewMode: "details"}, c.baseOptions())
		fc := featureCommand{Name: c.commandLabel(c.activePane(), e.ID, command.Params{Slot: 0}), State: c.trPeek("reason.available")}
		if err != nil {
			fc.State = c.trPeek("reason.unavailable")
		} else if !inv.Present {
			fc.State = c.trPeek("features.notProvided")
		} else if !inv.Availability.Available {
			fc.State = c.trPeek(reasonKey(inv.Availability.Reason))
		}
		data.Commands = append(data.Commands, fc)
	}
	return data
}

// gateProbes infers each verified stage gate from the live capability snapshot
// and the one command registry: a probe command is available exactly when its
// gates are verified. It is a read-only presentation helper, not a second
// catalog.
func (c *Controller) gateProbes() []featureGate {
	caps := c.svc.Capabilities()
	fsEligible := command.Selection{Location: command.LocationFS, Count: 1, AllFiles: true, SingleFileExists: true, SingleFileSize: 8, ArchiveFormat: archive.FormatZip}
	archiveSel := command.Selection{Location: command.LocationArchive, Count: 1, ArchiveFormat: archive.FormatZip}
	probe := func(id command.ID, sel command.Selection, params command.Params, opts command.Options) bool {
		ctx := command.Context{Selection: sel, Params: params, Options: opts, Config: command.Config{
			ViewerConfigured: true, EditorConfigured: true, DiffConfigured: true, VersionControlConfigured: true, UpdatesEnabled: true, UpdatesSupported: true}}
		inv, err := c.svc.ResolveCommand(id, ctx)
		if err != nil {
			return false
		}
		return inv.Availability.Available
	}
	anyWrite := false
	extWrite := false
	for _, fc := range caps.Formats {
		if fc.Write {
			anyWrite = true
			if profile, ok := archive.DefaultCatalog().FormatProfile(fc.Format); ok && profile.Group == archive.FormatGroupExtension {
				extWrite = true
			}
		}
	}
	read := false
	for _, fc := range caps.Formats {
		if fc.Read {
			read = true
		}
	}
	return []featureGate{
		{Name: c.trPeek("features.gate.read"), Verified: read},
		{Name: c.trPeek("features.gate.extractSafe"), Verified: caps.SupportsSafeExtract},
		{Name: c.trPeek("features.gate.create"), Verified: anyWrite},
		{Name: c.trPeek("features.gate.nativeExtension"), Verified: extWrite},
		{Name: c.trPeek("features.gate.share"), Verified: probe(command.IDSharePresent, command.Selection{}, command.Params{}, command.Options{})},
		{Name: c.trPeek("features.gate.hash"), Verified: probe(command.IDArchiveHashCRC32, archiveSel, command.Params{}, command.Options{})},
		{Name: c.trPeek("features.gate.modify"), Verified: probe(command.IDArchiveModifyDelete, archiveSel, command.Params{}, command.Options{})},
		{Name: c.trPeek("features.gate.fileOps"), Verified: probe(command.IDFileRename, fsEligible, command.Params{}, command.Options{})},
		{Name: c.trPeek("features.gate.appUI"), Verified: probe(command.IDAppSettings, command.Selection{}, command.Params{}, command.Options{})},
		{Name: c.trPeek("features.gate.benchmark"), Verified: probe(command.IDAppBenchmark, command.Selection{}, command.Params{}, command.Options{})},
		{Name: c.trPeek("features.gate.versionControl"), Verified: probe(command.IDFileVersionControlEdit, fsEligible, command.Params{}, command.Options{})},
	}
}

func (c *Controller) featuresDialog() {
	ui.Dialog(c.featuresOpen, func(panel ui.Element) {
		data := c.featureData
		if data == nil {
			return
		}
		panel.Style(s.Width(760), s.MaxHeight(640)).Label(c.trPeek("features.title"))
		ui.Column().Style(s.Gap(10)).Children(func() {
			ui.Row().Style(s.Align(s.Center)).Children(func() {
				ui.Text(c.trPeek("features.title")).Style(s.FontSize(17), s.FontWeight(s.Semibold))
				ui.Spacer()
				ui.Badge(c.trPeek("features.readOnly"))
			})
			ui.Text(func() string {
				return c.trPeek("features.platformValue", data.Platform, data.Build, data.Snapshot)
			}).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			ui.ScrollView().Style(s.MaxHeight(500), s.MinHeight(160)).Children(func() {
				ui.Column().Style(s.Gap(14)).Children(func() {
					// Formats.
					ui.Column().Style(s.Gap(4)).Children(func() {
						ui.Text(c.trPeek("features.formats")).Style(s.FontWeight(s.Semibold))
						ui.Text(c.trPeek("features.formatsNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
						ui.For(data.Formats, func(f featureFormat) string { return f.Name + "|" + f.Group }, func(f featureFormat) {
							ui.Row().Style(s.Gap(10), s.Align(s.Center)).Children(func() {
								ui.Text(f.Name).Style(s.Width(180), s.NoShrink(true))
								ui.Text(f.Group).Style(s.Width(130), s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
								ui.Text(c.trPeek("features.readable")+": "+yesNo(c, f.Read)).Style(s.FontSize(12), s.NoShrink(true))
								ui.Text(c.trPeek("features.writable")+": "+yesNo(c, f.Write)).Style(s.FontSize(12), s.NoShrink(true))
								if f.Write && (f.Levels != "" || f.Methods != "") {
									ui.Text("· "+f.Levels+" · "+f.Methods).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
								}
							})
						})
					})
					// Capabilities.
					ui.Column().Style(s.Gap(4)).Children(func() {
						ui.Text(c.trPeek("features.capabilities")).Style(s.FontWeight(s.Semibold))
						ui.Text(c.trPeek("features.safeExtract") + ": " + yesNo(c, data.SafeExtract)).Style(s.FontSize(13))
						ui.Text(c.trPeek("features.methodsNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
						ui.Row().Style(s.Gap(16), s.Wrap(true)).Children(func() {
							ui.For(data.Gates, func(g featureGate) string { return g.Name }, func(g featureGate) {
								ui.Text(g.Name+": "+yesNo(c, g.Verified)).Style(s.FontSize(12), s.TextColor(func() s.Color {
									if g.Verified {
										return s.Palette.Success
									}
									return s.Palette.TextMuted
								}))
							})
						})
					})
					// Commands.
					ui.Column().Style(s.Gap(4)).Children(func() {
						ui.Text(c.trPeek("features.commands")).Style(s.FontWeight(s.Semibold))
						ui.Text(c.trPeek("features.commandsNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
						ui.For(data.Commands, func(fc featureCommand) string { return fc.Name }, func(fc featureCommand) {
							ui.Row().Style(s.Gap(10)).Children(func() {
								ui.Text(fc.Name).Style(s.Width(280), s.FontSize(12), s.NoShrink(true), s.SingleLine(true))
								ui.Text(fc.State).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
							})
						})
					})
					ui.Text(c.trPeek("features.unknown")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
				})
			})
			ui.Row().Style(s.Justify(s.End)).Children(func() {
				ui.PrimaryButton(c.tf("dlg.close")).OnClick(func() { c.featuresOpen.Set(false) })
			})
		})
	})
}

func yesNo(c *Controller, ok bool) string {
	if ok {
		return c.trPeek("features.verified")
	}
	return c.trPeek("features.unverified")
}

// --- quit confirmation -----------------------------------------------------

func (c *Controller) quitDialog() {
	ui.Dialog(c.quitOpen, func(panel ui.Element) {
		n := c.quitActive
		panel.Style(s.Width(440)).Label(c.trPeek("confirm.quitTitle"))
		ui.Column().Style(s.Gap(12)).Children(func() {
			ui.Text(c.trPeek("confirm.quitTitle")).Style(s.FontSize(16), s.FontWeight(s.Semibold))
			ui.Text(c.trPeek("confirm.quitBody", n)).Style(s.TextColor(s.Palette.TextMuted))
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				ui.PrimaryButton(c.tf("confirm.return")).OnClick(func() { c.quitOpen.Set(false) })
				ui.Button("").Label(c.trPeek("confirm.cancelTasksQuit")).Children(func() {
					ui.Text(c.trPeek("confirm.cancelTasksQuit"))
				}).Style(s.TextColor(s.Palette.Danger)).OnClick(c.confirmQuit).Key("quit-confirm")
			})
		})
	})
}

// mountDialogs adds every overlay to the window. Each runs its builder when it
// opens, so transient forms are read at open time.
func (c *Controller) mountDialogs() {
	c.passwordDialog()
	c.patternDialog()
	c.historyDialog()
	c.infoDialog()
	c.aboutDialog()
	c.featuresDialog()
	c.quitDialog()
	c.createDialog()
	c.extractDialog()
	c.settingsDialog()
}
