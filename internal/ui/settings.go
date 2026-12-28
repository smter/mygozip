package appui

import (
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/archive"
	"mygozip/internal/settings"
)

// settingsForm holds the settings dialog's transient state. Only the values the
// settings document actually carries (language; compression memory; resource
// limits; bookmarks through their own menu actions) are applied; every retained
// target the current schema or MyGo surface cannot back is shown disabled with
// its reason.
type settingsForm struct {
	tab      *ui.Signal[string]
	language *ui.Signal[string]
	// ResourcesEditor is the draft editor for the persisted resource limits.
	// It is initialized from the current configured Resources when the dialog
	// opens; nothing here is effective until SaveSettings persists it and a
	// new process starts.
	ResourcesEditor *resourceEditor
}

func (c *Controller) openSettings() {
	st := c.svc.Settings()
	lang := c.lang.Peek()
	if st.Language == settings.LanguageChinese {
		lang = langZh
	} else if st.Language == settings.LanguageEnglish {
		lang = langEn
	}
	c.settings = &settingsForm{
		tab:             ui.NewSignal("general"),
		language:        ui.NewSignal(lang),
		ResourcesEditor: newResourceEditor(st.Resources),
	}
	c.settingsOpen.Set(true)
}

// applySettings saves the persisted choices the dialog edits: the UI language
// and the resource limits configuration. Other non-password preferences in the
// schema (compression memory, bookmarks) are edited at their own controls and
// are carried over unchanged. A resource draft is validated before SaveSettings
// is called; an invalid draft leaves the previous configuration untouched and
// shows a localized error in the editor. Saving resource limits only persists
// configuration: the effective policy, budget, running tasks and restart
// requirement are unchanged until a new process starts.
func (c *Controller) applySettings() {
	form := c.settings
	if form == nil {
		return
	}
	next := c.svc.Settings()
	if form.ResourcesEditor != nil {
		resources, code := form.ResourcesEditor.build()
		if code != "" {
			form.ResourcesEditor.err.Set(code)
			return
		}
		form.ResourcesEditor.err.Set("")
		next.Resources = resources
	}
	switch form.language.Peek() {
	case langZh:
		next.Language = settings.LanguageChinese
	case langEn:
		next.Language = settings.LanguageEnglish
	default:
		next.Language = settings.LanguageSystem
	}
	if err := c.svc.SaveSettings(next); err != nil {
		if form.ResourcesEditor != nil {
			form.ResourcesEditor.err.Set("saveFailed")
		} else {
			c.showAlert("err.unknown", err.Error())
		}
		return
	}
	c.bumpSettings()
	// Apply the language choice to the live UI after saving.
	switch form.language.Peek() {
	case langZh:
		c.SetLanguage(langZh)
	case langEn:
		c.SetLanguage(langEn)
	default:
		c.SetLanguage(defaultLanguage(settings.LanguageSystem))
	}
	c.settingsOpen.Set(false)
	c.toast("toast.settingsSaved")
}

// clearRememberedCompression resets the non-password compression memory to the
// first-run choice (Q15); it never touches existing archives.
func (c *Controller) clearRememberedCompression() {
	next := c.svc.Settings()
	next.Compression = settings.DefaultCompression()
	if err := c.svc.SaveSettings(next); err != nil {
		c.showAlert("err.unknown", err.Error())
		return
	}
	c.bumpSettings()
	c.toast("settings.cleared")
}

func (c *Controller) settingsDialog() {
	ui.Dialog(c.settingsOpen, func(panel ui.Element) {
		form := c.settings
		if form == nil {
			return
		}
		ui.OnCleanup(func() {
			if c.settings == form {
				c.settings = nil
			}
		})
		panel.Style(s.Width(780), s.MaxHeight(620)).Label(c.trPeek("settings.title"))
		ui.Column().Style(s.Gap(12)).Children(func() {
			ui.Text(c.trPeek("settings.title")).Style(s.FontSize(17), s.FontWeight(s.Semibold))
			ui.Row().Style(s.Gap(16), s.Align(s.Start)).Children(func() {
				tabButton := func(id, labelKey string) {
					active := s.Of(s.Background(s.Palette.Accent.Alpha(0.14)), s.TextColor(s.Palette.Accent), s.FontWeight(s.Medium))
					ui.Button(c.tf(labelKey)).Key("settings-tab-"+id).Style(s.Width(s.Fill), s.Justify(s.Start), s.When(func() bool { return form.tab.Get() == id }, active)).OnClick(func() { form.tab.Set(id) })
				}
				ui.Column().Style(s.Width(150), s.Gap(4)).Children(func() {
					tabButton("general", "settings.general")
					tabButton("fileList", "settings.fileList")
					tabButton("folders", "settings.folders")
					tabButton("integration", "settings.integration")
					tabButton("tools", "settings.tools")
					tabButton("about", "settings.about")
				})
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Height(440)).Children(func() {
					ui.ScrollView().Style(s.Grow(1)).Children(func() {
						ui.Column().Style(s.Gap(12)).Children(func() {
							ui.Show(func() bool { return form.tab.Get() == "general" }, func() { c.settingsGeneral(form) })
							ui.Show(func() bool { return form.tab.Get() == "fileList" }, func() { c.settingsFileList() })
							ui.Show(func() bool { return form.tab.Get() == "folders" }, func() { c.settingsFolders() })
							ui.Show(func() bool { return form.tab.Get() == "integration" }, func() { c.settingsIntegration() })
							ui.Show(func() bool { return form.tab.Get() == "tools" }, func() { c.settingsTools() })
							ui.Show(func() bool { return form.tab.Get() == "about" }, func() { c.settingsAbout() })
						})
					})
				})
			})
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				ui.Button(c.tf("dlg.cancel")).OnClick(func() { c.settingsOpen.Set(false) })
				ui.PrimaryButton(c.tf("dlg.apply")).Key("settings-done").OnClick(c.applySettings)
			})
		})
	})
}

func (c *Controller) settingsGeneral(form *settingsForm) {
	ui.Column().Style(s.Gap(10)).Children(func() {
		ui.Row().Style(s.Gap(12), s.Align(s.Center)).Children(func() {
			ui.Text(c.trPeek("settings.language")).Style(s.Width(170), s.NoShrink(true))
			ui.SelectNamed(form.language, []string{langZh, langEn}, func(v string) string {
				if v == langZh {
					return c.trPeek("settings.language.zh")
				}
				return c.trPeek("settings.language.en")
			}).Label(c.trPeek("settings.language")).Key("settings-language").Style(s.Width(240))
		})
		ui.Row().Style(s.Gap(12), s.Align(s.Center)).Children(func() {
			ui.Text(c.trPeek("settings.appearance")).Style(s.Width(170), s.NoShrink(true))
			ui.Text(c.trPeek("settings.appearance.system")).Style(s.FontSize(13))
		})
		ui.Text(c.trPeek("settings.appearanceNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		ui.Divider()
		resourceSettingsSection(c.svc.ResourceStatus(), c.lang.Peek())
		if form.ResourcesEditor != nil {
			resourceSettingsEditor(form.ResourcesEditor, c.lang.Peek())
		}
		ui.Text(c.trPeek("settings.compressionMemory")).Style(s.FontWeight(s.Semibold))
		ui.Text(c.trPeek("settings.compressionMemoryNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.MaxLines(4))
		ui.Row().Children(func() {
			ui.Button(c.tf("settings.clearCompression")).OnClick(c.clearRememberedCompression)
		})
		ui.Divider()
		ui.Text(c.trPeek("settings.updates")).Style(s.FontWeight(s.Semibold))
		ui.Checkbox(ui.NewSignal(false), c.trPeek("settings.updatesEnable")).Disabled(true)
		ui.Text(c.trPeek("settings.updatesNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.MaxLines(4))
		ui.Text(c.trPeek("settings.updatesUnavailable")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		ui.Divider()
		ui.Text(c.trPeek("settings.diagnostics")).Style(s.FontWeight(s.Semibold))
		ui.Text(c.trPeek("settings.diagnosticsNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.MaxLines(4))
		ui.Row().Children(func() {
			ui.Button(c.tf("settings.exportDiagnostics")).OnClick(func() { c.exportDiagnostics() })
		})
		ui.Checkbox(ui.NewSignal(false), c.trPeek("settings.largePages")).Disabled(true)
		ui.Text(c.trPeek("settings.largePagesNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
	})
}

func (c *Controller) settingsFileList() {
	ui.Column().Style(s.Gap(8)).Children(func() {
		ui.Text(c.trPeek("settings.pending")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		rows := []struct{ label, note string }{
			{"settings.fileList.showParent", ""},
			{"settings.fileList.realIcons", ""},
			{"settings.fileList.gridLines", ""},
			{"settings.fileList.singleClick", ""},
			{"settings.fileList.fullRow", "settings.fileList.unavailable"},
			{"settings.fileList.altSelection", "settings.fileList.unavailable"},
			{"settings.fileList.systemMenu", "settings.fileList.systemMenuWindowsOnly"},
		}
		for _, row := range rows {
			ui.Checkbox(ui.NewSignal(false), c.trPeek(row.label)).Disabled(true)
			note := row.note
			if note == "" {
				note = "settings.pending"
			}
			ui.Text(c.trPeek(note)).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
		}
	})
}

func (c *Controller) settingsFolders() {
	ui.Column().Style(s.Gap(8)).Children(func() {
		ui.Text(c.trPeek("settings.folders.working")).Style(s.FontWeight(s.Semibold))
		ui.Text(c.trPeek("settings.pending")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		ui.Checkbox(ui.NewSignal(false), c.trPeek("settings.folders.system")).Disabled(true)
		ui.Radio(ui.NewSignal("system"), "system", c.trPeek("settings.folders.system")).Disabled(true)
		ui.Radio(ui.NewSignal("system"), "current", c.trPeek("settings.folders.current")).Disabled(true)
		ui.Radio(ui.NewSignal("system"), "custom", c.trPeek("settings.folders.custom")).Disabled(true)
		ui.Checkbox(ui.NewSignal(false), c.trPeek("settings.folders.removable")).Disabled(true)
		ui.Divider()
		ui.Text(c.trPeek("settings.folders.smartNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.MaxLines(4))
		ui.Text(c.trPeek("settings.folders.overwriteNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.MaxLines(4))
	})
}

func (c *Controller) settingsIntegration() {
	ui.Column().Style(s.Gap(8)).Children(func() {
		ui.Text(c.trPeek("settings.integration.note")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.MaxLines(4))
		ui.Checkbox(ui.NewSignal(false), c.trPeek("settings.integration.enable")).Disabled(true)
		ui.Checkbox(ui.NewSignal(false), c.trPeek("settings.integration.openWith")).Disabled(true)
		ui.Checkbox(ui.NewSignal(false), c.trPeek("settings.integration.contextMenu")).Disabled(true)
		ui.Button(c.tf("settings.integration.defaultHow")).Disabled(true)
		ui.Text(c.trPeek("settings.integration.defaultNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.MaxLines(3))
		ui.Checkbox(ui.NewSignal(false), c.trPeek("settings.integration.extractOnOpen")).Disabled(true)
		ui.Text(c.trPeek("settings.integration.zone")).Style(s.FontWeight(s.Medium))
		ui.Text(c.trPeek("settings.integration.zoneNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		ui.Text(c.trPeek("settings.integration.unavailable")).Style(s.FontSize(12), s.TextColor(s.Palette.Warning))
	})
}

func (c *Controller) settingsTools() {
	ui.Column().Style(s.Gap(8)).Children(func() {
		ui.Text(c.trPeek("settings.tools.note")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.MaxLines(3))
		for _, key := range []string{"settings.tools.viewer", "settings.tools.editor", "settings.tools.diff"} {
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Text(c.trPeek(key)).Style(s.Width(120), s.NoShrink(true))
				ui.TextInput(ui.NewSignal("")).Label(c.trPeek(key)).Disabled(true).Style(s.Grow(1))
				ui.Button(c.tf("dlg.browse")).Disabled(true)
			})
		}
		ui.Text(c.trPeek("settings.tools.unavailable")).Style(s.FontSize(12), s.TextColor(s.Palette.Warning))
	})
}

func (c *Controller) settingsAbout() {
	ui.Column().Style(s.Gap(6)).Children(func() {
		ui.Text("MyGoZip " + c.opts.Version).Style(s.FontWeight(s.Semibold))
		ui.Text(c.trPeek("about.short")).Style(s.FontSize(13))
		ui.Text(c.opts.Platform+" · "+c.opts.OS+"/"+c.opts.Arch).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		ui.Text(c.trPeek("settings.about.offline")).Style(s.FontSize(12))
		ui.Text(c.trPeek("settings.about.licenseNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.MaxLines(5))
		ui.Text(c.trPeek("settings.about.iconNote")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		ui.Text(c.trPeek("settings.about.nana")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
	})
}

var _ = archive.Format7z
var _ = strings.TrimSpace
