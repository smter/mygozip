package appui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/command"
	"mygozip/internal/task"
)

// mainView builds the single main window's static shell. It runs once per
// window: everything that changes is bound or switched by signals, and panels
// are rebuilt through DynamicOn only when their structural key changes.
func (c *Controller) mainView() {
	c.menuWatch()
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Palette.Background)).Children(func() {
		c.alertBanner()
		c.toolbarArea()
		c.splitBody()
		c.mountDialogs()
		c.mountFileOpsDialogs()
		c.mountHashDialogs()
		c.mountBenchmarkDialogs()
	})
}

// splitBody is the body (sidebar, panels) above the task center, followed by
// the status bar.
func (c *Controller) splitBody() {
	taskH := ui.NewSignal[float32](220)
	body := func() {
		ui.Row().Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0), s.Align(s.Stretch)).Children(func() {
			ui.Show(func() bool {
				return !c.dual.Get() && (c.showSidebar.Get() || c.showTree.Get())
			}, c.sideColumn)
			c.panesArea()
		})
	}
	ui.Column().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(func() {
		ui.SplitVertical(taskH, body, c.taskCenter).Second().Collapsed(func() bool { return !c.taskOpen.Get() }).Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0))
		ui.Show(func() bool { return c.showStatusBar.Get() }, c.statusBar)
	})
}

// alertBanner shows the latest failure above the toolbars until dismissed. It
// never hides a failure or claims success.
func (c *Controller) alertBanner() {
	ui.Show(func() bool { return c.alert.Get().Key != "" }, func() {
		ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Padding(8, 12), s.Align(s.Center), s.Background(s.Palette.Danger.Alpha(0.12))).Children(func() {
			ui.Icon(appIcons.Warning).Style(s.TextColor(s.Palette.Danger))
			ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
				ui.Text(func() string {
					a := c.alert.Get()
					if a.Key == "" {
						return ""
					}
					return c.tr(a.Key)
				}).Style(s.FontWeight(s.Semibold), s.TextColor(s.Palette.Danger))
				ui.Show(func() bool { return c.alert.Get().Detail != "" }, func() {
					ui.Text(func() string {
						a := c.alert.Get()
						if a.Detail == "" {
							return ""
						}
						return c.tr("err.details", a.Detail)
					}).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.MaxLines(3))
				})
			})
			ui.Button("").Key("alert-dismiss").Label(c.tf("dlg.close")).Tooltip(c.tf("dlg.close")).OnClick(func() { c.clearAlert() }).Children(func() {
				ui.Icon(appIcons.Close)
			})
		})
	})
}

// toolbarArea holds the archive toolbar and the standard toolbar. Both are
// real MyGo toolbars, so controls that do not fit go to their overflow menu.
func (c *Controller) toolbarArea() {
	ui.Show(func() bool { return c.showTasksBar.Get() || c.showStdBar.Get() }, func() {
		ui.Row().Style(s.Width(s.Fill), s.Gap(10), s.Padding(6, 10), s.Align(s.Center), s.Background(s.Palette.Surface), s.BorderWidth(0, 0, 1, 0), s.BorderColor(s.Palette.Border)).Children(func() {
			ui.Show(func() bool { return c.showTasksBar.Get() }, func() {
				ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(c.archiveToolbar)
			})
			ui.Show(func() bool { return c.showStdBar.Get() }, func() {
				ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(c.standardToolbar)
			})
		})
	})
}

func (c *Controller) archiveToolbar() {
	ui.Toolbar(func() {
		// Open archive: one real archive picker.
		c.toolbarButton("toolbar-open", appIcons.Open, command.IDArchiveOpen, command.Params{}, nil)
		// Add to archive: the menu holds the shared create commands.
		addBtn := c.toolbarMenuButton("toolbar-add", appIcons.Add, func() string {
			return c.commandLabel(c.activePane(), command.IDArchiveCreate, command.Params{})
		}, func() bool {
			return c.anyAvailable(c.activePane(), []command.ID{command.IDArchiveCreate, command.IDArchiveCreate7z, command.IDArchiveCreateZip})
		}, func(m *ui.Menu) {
			c.fillUIMenu(m, c.addMenuSpec(c.activePane()))
		})
		addBtn.Tooltip(func() string { return c.commandLabel(c.activePane(), command.IDArchiveCreate, command.Params{}) })
		// Extract: dialog / here / smart / to.
		extBtn := c.toolbarMenuButton("toolbar-extract", appIcons.Extract, func() string {
			return c.tr("toolbar.extract")
		}, func() bool {
			return c.anyAvailable(c.activePane(), []command.ID{command.IDArchiveExtract, command.IDArchiveExtractHere, command.IDArchiveExtractSmart, command.IDArchiveExtractTo})
		}, func(m *ui.Menu) {
			c.fillUIMenu(m, c.extractMenuSpec(c.activePane()))
		})
		extBtn.Tooltip(func() string { return c.tr("toolbar.extract") })
		c.toolbarButton("toolbar-test", appIcons.Test, command.IDArchiveTest, command.Params{}, nil)
		ui.Spacer()
		c.tasksToggleButton()
	})
}

func (c *Controller) standardToolbar() {
	ui.Toolbar(func() {
		c.toolbarButton("toolbar-copy", appIcons.Copy, command.IDFileCopyTo, command.Params{}, nil)
		c.toolbarButton("toolbar-move", appIcons.Move, command.IDFileMoveTo, command.Params{}, nil)
		c.toolbarButton("toolbar-delete", appIcons.Trash, command.IDFileDelete, command.Params{}, nil)
		c.toolbarButton("toolbar-info", appIcons.Info, "", command.Params{}, nil)
		c.toolbarButton("toolbar-refresh", appIcons.Refresh, command.IDViewRefresh, command.Params{}, nil)
	})
}

// toolbarButton makes one toolbar button. id "" is the Info button, which
// resolves to archive.info or file.properties from the context.
func (c *Controller) toolbarButton(key string, icon *ui.SVG, id command.ID, params command.Params, menu func(*ui.Menu)) ui.Element {
	label := func() string {
		p := c.activePane()
		if id == "" {
			return c.commandLabel(p, c.infoCommand(p), command.Params{})
		}
		return c.commandLabel(p, id, params)
	}
	enabled := func() bool {
		p := c.activePane()
		if id == "" {
			return c.cmdEnabled(p, c.infoCommand(p), command.Params{})
		}
		return c.cmdEnabled(p, id, params)
	}
	b := ui.Button("").Key(key)
	b.Label(label)
	b.Tooltip(label)
	b.Disabled(func() bool { return !enabled() })
	b.OnClick(func() {
		p := c.activePane()
		if id == "" {
			c.performIn(p, c.infoCommand(p), command.Params{})
			return
		}
		c.performIn(p, id, params)
	})
	b.Children(func() {
		ui.Icon(icon)
		ui.Show(func() bool { return c.buttonText.Get() }, func() {
			ui.Text(label)
		})
	})
	b.Style(s.When(func() bool { return c.largeButtons.Get() }, s.Padding(10, 12), s.FontSize(14)))
	return b
}

func (c *Controller) toolbarMenuButton(key string, icon *ui.SVG, label func() string, enabled func() bool, build func(*ui.Menu)) ui.Element {
	b := ui.Button("").Key(key)
	b.Label(label)
	b.Disabled(func() bool { return !enabled() })
	b.Menu(build)
	b.Children(func() {
		ui.Icon(icon)
		ui.Show(func() bool { return c.buttonText.Get() }, func() { ui.Text(label) })
	})
	b.Style(s.When(func() bool { return c.largeButtons.Get() }, s.Padding(10, 12), s.FontSize(14)))
	return b
}

// tasksToggleButton toggles the task center and shows the active count.
func (c *Controller) tasksToggleButton() ui.Element {
	b := ui.Button("").Key("toolbar-tasks")
	b.Label(c.tf("toolbar.tasks"))
	b.Tooltip(c.tf("toolbar.tasks"))
	b.OnClick(func() { c.taskOpen.Set(!c.taskOpen.Peek()) })
	b.Children(func() {
		ui.Icon(appIcons.Task)
		ui.Show(func() bool { return c.buttonText.Get() }, func() { ui.Text(c.tf("toolbar.tasks")) })
		ui.Show(func() bool { return c.activeTaskCount() > 0 }, func() {
			ui.Badge(func() string { return itoa(c.activeTaskCount()) })
		})
	})
	return b
}

// activeTaskCount counts tasks in a non-terminal state.
func (c *Controller) activeTaskCount() int {
	n := 0
	for _, v := range c.tasks.Get() {
		if v.State.IsActive() {
			n++
		}
	}
	return n
}

// infoCommand picks the shared Info command for the context.
func (c *Controller) infoCommand(p *Pane) command.ID {
	snap := p.snapPeek()
	if snap.Loc.kind == locArchive {
		return command.IDArchiveInfo
	}
	for _, it := range p.chosenItems() {
		if it.IsArchive {
			return command.IDArchiveInfo
		}
	}
	return command.IDFileProperties
}

func (c *Controller) cmdEnabled(p *Pane, id command.ID, params command.Params) bool {
	if id == "" {
		return false
	}
	inv, err := c.resolveFileUIAware(p, id, params, c.baseOptions())
	return err == nil && inv.Present && inv.Availability.Available
}

func (c *Controller) anyAvailable(p *Pane, ids []command.ID) bool {
	for _, id := range ids {
		if c.cmdEnabled(p, id, command.Params{}) {
			return true
		}
	}
	return false
}

func (c *Controller) addMenuSpec(p *Pane) []menuNode {
	return c.filterPresent([]menuNode{
		c.menuCmd(p, command.IDArchiveCreate, command.Params{}, ""),
		menuSep(),
		c.menuCmd(p, command.IDArchiveCreate7z, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveCreateZip, command.Params{}, ""),
		menuSep(),
		c.menuCmd(p, command.IDArchiveCreateAndShare, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveCreate7zAndShare, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveCreateZipAndShare, command.Params{}, ""),
	})
}

func (c *Controller) extractMenuSpec(p *Pane) []menuNode {
	return c.filterPresent([]menuNode{
		c.menuCmd(p, command.IDArchiveExtract, command.Params{}, ""),
		menuSep(),
		c.menuCmd(p, command.IDArchiveExtractHere, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveExtractSmart, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveExtractTo, command.Params{}, ""),
	})
}

// fillUIMenu fills an in-window ui.Menu from the shared menu plan.
func (c *Controller) fillUIMenu(m *ui.Menu, nodes []menuNode) {
	lastSep := true
	added := false
	for _, n := range nodes {
		if n.Kind == miSeparator {
			if !lastSep && added {
				m.Separator()
				lastSep = true
			}
			continue
		}
		if !n.Present {
			continue
		}
		added = true
		lastSep = false
		switch n.Kind {
		case miSubmenu:
			sub := n.Sub
			m.Submenu(n.Label, func(sm *ui.Menu) { c.fillUIMenu(sm, sub) })
		case miCommand:
			item := m.Item(n.Label)
			if n.Radio {
				item.Radio(n.Checked)
			} else if n.Checkable {
				item.Checked(n.Checked)
			}
			item.Disabled(!n.Enabled)
			id, params, enabled := n.ID, n.Params, n.Enabled
			item.OnClick(func() {
				if enabled {
					c.performIn(c.activePane(), id, params)
				}
			})
		case miToggle, miAction:
			item := m.Item(n.Label)
			item.Checked(n.Checked)
			item.Disabled(!n.Enabled)
			act := n.Action
			item.OnClick(func() {
				if act != nil {
					act()
				}
			})
		}
	}
}

// --- sidebar and path tree -------------------------------------------------

func (c *Controller) sideColumn() {
	ui.Column().Style(s.Width(440), s.Height(s.Fill), s.NoShrink(true), s.Background(s.Palette.Surface), s.BorderWidth(0, 1, 0, 0), s.BorderColor(s.Palette.Border)).Children(func() {
		ui.Show(func() bool { return c.showSidebar.Get() && c.showTree.Get() }, func() {
			w := ui.NewSignal[float32](210)
			ui.Split(w, c.sidebarView, c.treeView).Style(s.Width(s.Fill), s.Height(s.Fill))
		}, func() {
			ui.Show(func() bool { return c.showSidebar.Get() }, c.sidebarView, c.treeView)
		})
	})
}

func (c *Controller) placeIcon(n int) *ui.SVG {
	switch n {
	case 0:
		return appIcons.Home
	case 1:
		return appIcons.Desktop
	case 2:
		return appIcons.Documents
	case 3:
		return appIcons.Downloads
	default:
		return appIcons.Disk
	}
}

func (c *Controller) sidebarView() {
	ui.Sidebar(c.sidebarSel, func() {
		places := c.places()
		ui.SidebarSection(c.tf("sidebar.places"), nil, func() {
			for _, pl := range places {
				if pl.section != "places" {
					continue
				}
				pl := pl
				ui.SidebarItem(pl.id, c.placeIcon(pl.icon), c.tf(pl.label))
			}
		})
		ui.SidebarSection(c.tf("sidebar.devices"), nil, func() {
			for _, pl := range places {
				if pl.section != "devices" {
					continue
				}
				pl := pl
				ui.SidebarItem(pl.id, c.placeIcon(pl.icon), c.tf(pl.label))
			}
		})
	}).Label(c.tf("sidebar.locations")).OnChange(func() {
		id := c.sidebarSel.Peek()
		for _, pl := range c.places() {
			if pl.id == id && pl.path != "" {
				p := c.activePane()
				c.setActive(p.idx)
				c.beginLoad(p, fsLocation(pl.path), loadPush)
				return
			}
		}
	}).Style(s.Width(s.Fill), s.Height(s.Fill))
}

// treeNode is one row of the folder tree: the ancestor chain of the active
// panel plus the current folder's subfolders.
type treeNode struct {
	Key       string
	Label     string
	IsArchive bool
	IsDir     bool
	Loc       location
	Kids      []treeNode
}

func (c *Controller) treeView() {
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Palette.Surface)).Children(func() {
		ui.Row().Style(s.Padding(8, 10), s.Gap(6), s.Align(s.Center)).Children(func() {
			ui.Text(c.tf("sidebar.tree")).Style(s.FontSize(11), s.FontWeight(s.Semibold), s.TextColor(s.Palette.TextMuted))
		})
		ui.DynamicOn(func() string {
			p := c.activePane()
			snap := p.snap.Get()
			return snap.Loc.key() + "|" + itoa(len(snap.Entries)) + "|" + c.lang.Get()
		}, func(_ string) {
			c.treeBody()
		})
	})
}

func (c *Controller) treeBody() {
	p := c.activePane()
	snap := p.snapPeek()
	if snap.Loading || snap.ErrKey != "" {
		ui.Text(c.trPeek("pane.loading")).Style(s.Padding(10, 12), s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		return
	}
	roots, chain := c.treeRoots(p, snap)
	if len(roots) == 0 {
		ui.Text(c.trPeek("sidebar.tree.empty")).Style(s.Padding(10, 12), s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		return
	}
	expanded := ui.NewSet(chain...)
	sel := ui.NewSignal("")
	curKey := snap.Loc.key()
	ui.Tree(roots, func(n treeNode) string { return n.Key }, func(n treeNode) []treeNode { return n.Kids }, func(n treeNode, r ui.TreeRow) {
		ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Align(s.Center), s.MinWidth(0)).Children(func() {
			icon := appIcons.Folder
			if n.IsArchive {
				icon = appIcons.Archive
			}
			ui.Icon(icon).Style(s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
			ui.Text(n.Label).Style(s.SingleLine(true), s.Grow(1), s.MinWidth(0)).TooltipTruncated()
		})
	}).Expanded(expanded).Select(sel).OnActivate(func(n treeNode) {
		c.setActive(p.idx)
		if n.Loc.key() == curKey {
			return
		}
		c.beginLoad(p, n.Loc, loadPush)
	}).RowLabel(func(n treeNode) string { return n.Label }).Label(c.tf("sidebar.tree")).Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0)).OnChange(func() {
		c.setActive(p.idx)
	})
}

// treeRoots builds the ancestor chain from the root to the active location and
// the current directory's subfolders (one level; deeper folders load when
// entered, so the tree never invents unread listings).
func (c *Controller) treeRoots(p *Pane, snap paneSnap) ([]treeNode, []string) {
	var chain []treeNode
	switch snap.Loc.kind {
	case locFS:
		root, ok := rootPath()
		if !ok {
			return nil, nil
		}
		dir := snap.Loc.fsPath
		rel := strings.TrimPrefix(dir, root)
		var parts []string
		for _, part := range strings.Split(strings.Trim(rel, string(filepath.Separator)), string(filepath.Separator)) {
			if part != "" {
				parts = append(parts, part)
			}
		}
		acc := root
		chain = append(chain, treeNode{Key: "fs:" + acc, Label: c.labelForPath(acc), IsDir: true, Loc: fsLocation(acc)})
		for _, part := range parts {
			acc = filepath.Join(acc, part)
			chain = append(chain, treeNode{Key: "fs:" + acc, Label: part, IsDir: true, Loc: fsLocation(acc)})
		}
		cur := &chain[len(chain)-1]
		cur.Kids = c.subfolderNodes(snap.Entries, func(it item) treeNode {
			return treeNode{Key: it.Key, Label: it.Name, IsDir: true, Loc: fsLocation(it.Path)}
		})
	case locArchive:
		name := snap.Loc.archiveName
		if name == "" {
			name = archiveBaseName(snap.Loc.archivePath)
		}
		rootLoc := archiveLocation(snap.Loc.archivePath, snap.Loc.archiveFormat, "", snap.Loc.archiveName)
		chain = append(chain, treeNode{Key: "arc:" + rootLoc.key(), Label: name, IsArchive: true, Loc: rootLoc})
		prefix := strings.TrimSuffix(snap.Loc.archivePrefix, "/")
		if prefix != "" {
			acc := ""
			for _, part := range strings.Split(prefix, "/") {
				if acc == "" {
					acc = part
				} else {
					acc += "/" + part
				}
				loc := archiveLocation(snap.Loc.archivePath, snap.Loc.archiveFormat, acc+"/", snap.Loc.archiveName)
				chain = append(chain, treeNode{Key: "arc:" + loc.key(), Label: part, IsDir: true, Loc: loc})
			}
		}
		cur := &chain[len(chain)-1]
		cur.Kids = c.subfolderNodes(snap.Entries, func(it item) treeNode {
			loc := archiveLocation(snap.Loc.archivePath, snap.Loc.archiveFormat, strings.TrimSuffix(snap.Loc.archivePrefix, "/")+"/"+it.Path+"/", snap.Loc.archiveName)
			if snap.Loc.archivePrefix == "" {
				loc = archiveLocation(snap.Loc.archivePath, snap.Loc.archiveFormat, it.Path+"/", snap.Loc.archiveName)
			}
			return treeNode{Key: it.Key, Label: it.Name, IsDir: true, Loc: loc}
		})
	}
	// Link each chain node to the next as its child directory, from the bottom
	// up so every node holds its full descendants rather than a stale copy.
	for i := len(chain) - 2; i >= 0; i-- {
		chain[i].Kids = []treeNode{chain[i+1]}
	}
	keys := make([]string, 0, len(chain))
	for _, n := range chain {
		keys = append(keys, n.Key)
	}
	return []treeNode{chain[0]}, keys
}

func (c *Controller) subfolderNodes(entries []item, mk func(item) treeNode) []treeNode {
	dirs := make([]item, 0, 8)
	for _, it := range entries {
		if it.IsDir {
			dirs = append(dirs, it)
		}
	}
	sort.SliceStable(dirs, func(i, j int) bool { return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name) })
	out := make([]treeNode, 0, len(dirs))
	for _, it := range dirs {
		out = append(out, mk(it))
	}
	return out
}

func (c *Controller) labelForPath(path string) string {
	if path == string(filepath.Separator) {
		return c.trPeek("path.root")
	}
	return path
}

// --- panels ----------------------------------------------------------------

func (c *Controller) panesArea() {
	ui.Row().Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0), s.MinHeight(0), s.Align(s.Stretch)).Children(func() {
		ui.Show(func() bool { return c.dual.Get() }, func() {
			c.paneView(c.panes[0])
			ui.Box().Style(s.Width(1), s.Height(s.Fill), s.Background(s.Palette.Border))
			c.paneView(c.panes[1])
		}, func() {
			c.paneView(c.panes[0])
		})
	})
}

func (c *Controller) paneView(p *Pane) {
	activeCond := func() bool { return c.dual.Get() && c.active.Get() == p.idx }
	ui.Column().Style(
		s.Grow(1), s.MinWidth(0), s.Height(s.Fill), s.Background(s.Palette.Background),
		s.When(func() bool { return c.dual.Get() }, s.Of(s.BorderWidth(1), s.BorderColor(s.Palette.Border))),
		s.When(activeCond, s.Of(s.BorderColor(s.Palette.Accent))),
	).OnClick(func() {
		c.setActive(p.idx)
	}).Children(func() {
		c.panePathBar(p)
		ui.Box().Style(s.Height(1), s.Background(s.Palette.Border))
		// A changed archive that could not be reloaded automatically keeps its
		// last good listing and says so; only an explicit Refresh (which may ask
		// for the password again) replaces it. Successful refreshes clear it.
		ui.Show(func() bool { return p.stale.Get().Key != "" }, func() {
			ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Padding(5, 8), s.Align(s.Center), s.Background(s.Palette.Warning.Alpha(0.16))).Children(func() {
				ui.Icon(appIcons.Warning).Style(s.TextColor(s.Palette.Warning))
				ui.Text(func() string { return c.tr(p.stale.Get().Key) }).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.Grow(1))
				ui.Button(c.tf("path.refresh")).Key("stale-refresh-" + itoa(p.idx)).OnClick(func() {
					c.setActive(p.idx)
					c.refresh(p)
				}).Style(s.Padding(2, 6))
			})
		})
		ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(func() {
			ui.DynamicOn(p.bodyKey, func(_ string) { c.paneBody(p) })
		})
	})
}

func (c *Controller) panePathBar(p *Pane) {
	ui.Row().Style(s.Width(s.Fill), s.Gap(4), s.Padding(4, 8), s.Align(s.Center), s.Background(s.Palette.Surface)).Children(func() {
		ui.Show(func() bool { return c.dual.Get() }, func() {
			ui.Text(func() string {
				if p.idx == 0 {
					return c.tr("pane.a")
				}
				return c.tr("pane.b")
			}).Style(s.FontSize(11), s.FontWeight(s.Semibold), s.TextColor(s.Palette.TextMuted), s.Padding(0, 4))
		})
		c.navButton(p, "nav-back-"+itoa(p.idx), appIcons.Back, "path.back", command.IDGoBack)
		c.navButton(p, "nav-forward-"+itoa(p.idx), appIcons.Forward, "path.forward", command.IDGoForward)
		c.navButton(p, "nav-up-"+itoa(p.idx), appIcons.Up, "path.up", command.IDGoUp)
		c.navButton(p, "nav-refresh-"+itoa(p.idx), appIcons.Refresh, "path.refresh", command.IDViewRefresh)
		ui.DynamicOn(func() string {
			snap := p.snap.Get()
			return snap.Loc.key() + "|" + itoa(len(snap.Entries)) + "|" + c.lang.Get()
		}, func(_ string) {
			c.crumbs(p)
		})
		ui.Spacer()
		ui.Show(func() bool { return p.snap.Get().Loading }, func() {
			ui.Text(c.tf("pane.loading")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
		})
	})
}

func (c *Controller) navButton(p *Pane, key string, icon *ui.SVG, labelKey string, id command.ID) ui.Element {
	b := ui.Button("").Key(key)
	b.Label(c.tf(labelKey))
	b.Tooltip(c.tf(labelKey))
	b.Disabled(func() bool { return !c.cmdEnabled(p, id, command.Params{}) })
	b.OnClick(func() {
		c.setActive(p.idx)
		c.performIn(p, id, command.Params{})
	})
	b.Children(func() { ui.Icon(icon) })
	b.Style(s.Padding(4, 6))
	return b
}

func (c *Controller) crumbs(p *Pane) {
	crumbs := p.breadcrumb()
	ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Gap(2), s.Align(s.Center)).Children(func() {
		for i, cr := range crumbs {
			cr := cr
			last := i == len(crumbs)-1
			if last {
				ui.Row().Style(s.Gap(4), s.Align(s.Center), s.MinWidth(0)).Children(func() {
					if cr.Archive {
						ui.Icon(appIcons.Archive).Style(s.TextColor(s.Palette.TextMuted))
					} else if i == 0 {
						ui.Icon(appIcons.Folder).Style(s.TextColor(s.Palette.TextMuted))
					}
					ui.Text(cr.Label).Style(s.FontWeight(s.Semibold), s.NoWrap(true), s.MaxLines(1))
				})
				continue
			}
			ui.Button(cr.Label).Key("crumb-"+itoa(p.idx)+"-"+itoa(i)).Style(s.Padding(2, 6), s.Background(s.Palette.Surface), s.FontWeight(s.Regular)).OnClick(func() {
				c.setActive(p.idx)
				c.beginLoad(p, cr.Loc, loadPush)
			})
			ui.Text("›").Style(s.TextColor(s.Palette.TextMuted))
		}
	})
}

func (c *Controller) paneBody(p *Pane) {
	snap := p.snapPeek()
	if snap.Loading {
		ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Gap(8)).Children(func() {
			ui.Text(c.trPeek("pane.loading")).Style(s.TextColor(s.Palette.TextMuted))
		})
		return
	}
	if snap.ErrKey != "" {
		ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Gap(8), s.Padding(24)).Children(func() {
			ui.Icon(appIcons.Warning).Style(s.TextColor(s.Palette.Danger))
			ui.Text(c.readErrorText(snap)).Style(s.TextColor(s.Palette.Danger))
			ui.Show(func() bool { return snap.ErrText != "" }, func() {
				ui.Text(snap.ErrText).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.MaxLines(3))
			})
			ui.Button(c.tf("path.refresh")).OnClick(func() { c.refresh(p) })
		})
		return
	}
	if len(snap.Entries) == 0 {
		ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Gap(8)).Children(func() {
			ui.Icon(appIcons.Folder).Style(s.TextColor(s.Palette.TextMuted))
			emptyKey := "pane.emptyDir"
			if snap.Loc.kind == locArchive {
				emptyKey = "pane.emptyArc"
			}
			ui.Text(c.trPeek(emptyKey)).Style(s.TextColor(s.Palette.TextMuted))
		})
		return
	}
	switch p.mode.Peek() {
	case "list":
		c.paneList(p)
	case "largeIcons", "smallIcons":
		c.paneGrid(p, p.mode.Peek())
	default:
		c.paneTable(p)
	}
}

func (c *Controller) readErrorText(snap paneSnap) string {
	if snap.ErrKey == "err.passwordRequired" {
		return c.trPeek("pane.openFailEncrypted")
	}
	if snap.ErrKey != "" {
		return c.trPeek(snap.ErrKey)
	}
	return c.trPeek("pane.unreadable")
}

// sortedView returns the panel's rows in its current sort order.
func (c *Controller) sortedView(p *Pane) func() []item {
	return func() []item {
		snap := p.snap.Get()
		order := p.sort.Get()
		return sortedItems(snap.Entries, tableSort{Column: order.Column, Descending: order.Descending})
	}
}

func (c *Controller) tableColumns(p *Pane, loc location) []ui.TableColumn {
	ids := c.columnIDs(loc)
	cols := make([]ui.TableColumn, 0, len(ids))
	for _, id := range ids {
		if id != "name" && p.hiddenCols[id] {
			continue
		}
		col := ui.TableColumn{ID: id, Title: c.columnLabel(id), Sortable: id != "encrypted"}
		switch id {
		case "name":
			col.Width = 0
			col.MinWidth = 200
		case "size":
			col.Width = 96
			col.MinWidth = 72
			col.Align = s.End
		case "packed":
			col.Width = 104
			col.MinWidth = 88
			col.Align = s.End
		case "modified":
			col.Width = 150
			col.MinWidth = 120
		case "type":
			col.Width = 160
			col.MinWidth = 100
		case "method":
			col.Width = 112
			col.MinWidth = 96
		case "encrypted":
			col.Width = 92
			col.MinWidth = 84
			col.Align = s.Center
		}
		cols = append(cols, col)
	}
	return cols
}

func (c *Controller) paneTable(p *Pane) {
	loc := p.snapPeek().Loc
	cols := c.tableColumns(p, loc)
	ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).ContextMenu(func(m *ui.Menu) {
		c.fillUIMenu(m, c.blankMenuSpec(p))
	}).Children(func() {
		tb := ui.Table(c.sortedView(p), func(it item) string { return it.Key }, cols, c.tableCell(cols))
		tb.Sort(p.sort).SelectMany(p.sel).HeaderCell(func(cell ui.Element, col int) {
			if col >= 0 && col < len(cols) {
				cell.Tooltip(cols[col].Title)
			}
		}).OnActivate(func(it item) {
			c.setActive(p.idx)
			c.activate(p, it)
		}).RowLabel(func(it item) string { return it.Name }).CellMenu(func(m *ui.Menu, it item, col int) {
			c.fillUIMenu(m, c.contextMenuSpec(p))
		}).HeaderMenu(func(m *ui.Menu, col int) {
			c.fillUIMenu(m, c.headerMenuSpec(p, cols, col))
		}).OnChange(func() { c.onPaneInteraction(p) })
		tb.Label(func() string {
			if p.idx == 0 {
				return c.trGet("pane.a")
			}
			return c.trGet("pane.b")
		}).Style(s.Width(s.Fill), s.Height(s.Fill))
	})
}

func (c *Controller) paneList(p *Pane) {
	ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).ContextMenu(func(m *ui.Menu) {
		c.fillUIMenu(m, c.blankMenuSpec(p))
	}).Children(func() {
		list := ui.List(c.sortedView(p), func(it item) string { return it.Key }, func(it item, r ui.ListRow) {
			r.Element().ContextMenu(func(m *ui.Menu) { c.fillUIMenu(m, c.contextMenuSpec(p)) })
			ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Icon(itemIcon(it)).Style(s.TextColor(s.Palette.TextMuted))
				ui.Text(it.Name).Style(s.SingleLine(true), s.Grow(1), s.MinWidth(0)).TooltipTruncated()
				ui.Text(c.sizeText(it)).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.NoWrap(true))
			})
		})
		list.SelectMany(p.sel).OnActivate(func(it item) {
			c.setActive(p.idx)
			c.activate(p, it)
		}).RowLabel(func(it item) string { return it.Name }).OnChange(func() { c.onPaneInteraction(p) })
		list.Label(func() string {
			if p.idx == 0 {
				return c.trGet("pane.a")
			}
			return c.trGet("pane.b")
		}).Style(s.Width(s.Fill), s.Height(s.Fill))
	})
}

func (c *Controller) paneGrid(p *Pane, mode string) {
	cellW, cellH := float32(132), float32(116)
	if mode == "smallIcons" {
		cellW, cellH = 108, 88
	}
	ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).ContextMenu(func(m *ui.Menu) {
		c.fillUIMenu(m, c.blankMenuSpec(p))
	}).Children(func() {
		grid := ui.GridView(c.sortedView(p), func(it item) string { return it.Key }, func(it item, r ui.ListRow) {
			r.Element().ContextMenu(func(m *ui.Menu) { c.fillUIMenu(m, c.contextMenuSpec(p)) })
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(6), s.Padding(8), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
				ui.Icon(itemIcon(it)).Style(s.Width(34), s.Height(34))
				ui.Text(it.Name).Style(s.FontSize(12), s.MaxLines(2), s.Width(s.Fill)).TooltipTruncated()
			})
		})
		grid.CellSize(cellW, cellH).SelectMany(p.sel).OnActivate(func(it item) {
			c.setActive(p.idx)
			c.activate(p, it)
		}).ItemLabel(func(it item) string { return it.Name }).OnChange(func() { c.onPaneInteraction(p) })
		grid.Label(func() string {
			if p.idx == 0 {
				return c.trGet("pane.a")
			}
			return c.trGet("pane.b")
		}).Style(s.Width(s.Fill), s.Height(s.Fill))
	})
}

// onPaneInteraction records the active panel and the focused row after a user
// selection change.
func (c *Controller) onPaneInteraction(p *Pane) {
	c.setActive(p.idx)
	keys := p.sel.PeekKeys()
	if len(keys) > 0 {
		p.focusKey.Set(keys[0])
	} else {
		p.focusKey.Set("")
	}
}

func (c *Controller) tableCell(cols []ui.TableColumn) func(item, int) {
	return func(it item, col int) {
		if col < 0 || col >= len(cols) {
			return
		}
		switch cols[col].ID {
		case "name":
			ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Align(s.Center), s.MinWidth(0)).Children(func() {
				ui.Icon(itemIcon(it)).Style(s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
				ui.Text(it.Name).Style(s.SingleLine(true), s.Grow(1), s.MinWidth(0)).TooltipTruncated()
			})
		case "size":
			ui.Text(c.sizeText(it)).Style(s.SingleLine(true), s.TextColor(s.Palette.TextMuted))
		case "packed":
			text := "-"
			if !it.IsDir {
				text = formatSize(it.PackedSize)
			}
			ui.Text(text).Style(s.SingleLine(true), s.TextColor(s.Palette.TextMuted)).TooltipTruncated()
		case "modified":
			text := "-"
			if !it.Modified.IsZero() {
				text = formatTime(it.Modified)
			}
			ui.Text(text).Style(s.SingleLine(true), s.TextColor(s.Palette.TextMuted)).TooltipTruncated()
		case "type":
			ui.Text(c.typeText(it)).Style(s.SingleLine(true), s.TextColor(s.Palette.TextMuted)).TooltipTruncated()
		case "method":
			text := it.Method
			if it.IsDir || text == "" {
				text = "-"
			}
			ui.Text(text).Style(s.SingleLine(true), s.TextColor(s.Palette.TextMuted)).TooltipTruncated()
		case "encrypted":
			if it.Encrypted {
				ui.Text(c.trPeek("type.encryptedYes"))
			} else {
				ui.Text(c.trPeek("type.encryptedNo")).Style(s.TextColor(s.Palette.TextMuted))
			}
		}
	}
}

func (c *Controller) sizeText(it item) string {
	if it.IsDir {
		return "-"
	}
	return formatSize(it.Size)
}

func (c *Controller) typeText(it item) string {
	switch {
	case it.IsDir:
		return c.trPeek("type.folder")
	case it.IsSymlink:
		return c.trPeek("type.symlink")
	case it.IsArchive:
		return c.trPeek("type.archive", c.formatName(it.ArchiveFormat))
	case it.Ext != "":
		return c.trPeek("type.fileExt", strings.ToUpper(it.Ext))
	}
	return c.trPeek("type.file")
}

func itemIcon(it item) *ui.SVG {
	switch {
	case it.IsDir:
		return appIcons.Folder
	case it.IsArchive:
		return appIcons.Archive
	}
	return appIcons.File
}

// headerMenuSpec gives a column header's context menu: the dynamic columns and
// the view refresh.
func (c *Controller) headerMenuSpec(p *Pane, cols []ui.TableColumn, col int) []menuNode {
	nodes := []menuNode{c.columnSubmenu(p), menuSep(), c.menuCmd(p, command.IDViewRefresh, command.Params{}, "")}
	return c.filterPresent(nodes)
}

// --- status bar ------------------------------------------------------------

func (c *Controller) statusBar() {
	ui.Row().Style(s.Width(s.Fill), s.Gap(14), s.Padding(4, 10), s.Align(s.Center), s.Background(s.Palette.Surface), s.BorderWidth(1, 0, 0, 0), s.BorderColor(s.Palette.Border)).Children(func() {
		ui.Text(func() string { return c.statusItemsText() }).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.NoWrap(true))
		ui.Spacer()
		ui.Text(func() string { return c.statusLocationText() }).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.MaxWidth(520)).TooltipTruncated()
		ui.Text("·").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		ui.Text(func() string {
			n := c.activeTaskCount()
			if n == 0 {
				return c.tr("status.noTasks")
			}
			return fmt.Sprintf(c.tr("status.activeTasks"), n)
		}).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.NoWrap(true))
	})
}

func (c *Controller) statusItemsText() string {
	p := c.activePane()
	snap := p.snap.Get()
	n := len(snap.Entries)
	sel := p.sel.Len()
	if n == 0 {
		return c.trGet("status.ready")
	}
	switch {
	case sel == 0 && n == 1:
		return c.trGet("status.itemsOne")
	case sel == 0:
		return fmt.Sprintf(c.trGet("status.items"), n)
	case n == 1:
		return fmt.Sprintf(c.trGet("status.mixedOne"), sel)
	case sel == 1:
		return c.trGet("status.selectedOne")
	default:
		return fmt.Sprintf(c.trGet("status.mixed"), n, sel)
	}
}

func (c *Controller) statusLocationText() string {
	p := c.activePane()
	snap := p.snap.Get()
	switch snap.Loc.kind {
	case locArchive:
		return fmt.Sprintf(c.trGet("status.archive"), snap.Loc.archivePath)
	case locFS:
		return fmt.Sprintf(c.trGet("status.position"), snap.Loc.fsPath)
	}
	return ""
}

// trGet is a binding-safe translation for use in a running view's bindings.
func (c *Controller) trGet(key string, args ...any) string { return c.tr(key, args...) }

var _ = mygo.App
var _ = task.Queued
var _ = app.ErrClosed
