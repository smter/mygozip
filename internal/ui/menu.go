package appui

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/archive"
	"mygozip/internal/command"
)

type menuKind int

const (
	miCommand menuKind = iota
	miToggle
	miAction
	miSubmenu
	miSeparator
	miRole
	miHidden
)

// menuNode is the one menu model used for the native menu bar and for the
// in-window context/header menus. Command nodes carry the stable command ID and
// its params; availability and labels are resolved against the active panel and
// the one command registry, never copied into a second catalog.
type menuNode struct {
	Kind      menuKind
	Label     string
	ID        command.ID
	Params    command.Params
	Action    func()
	Enabled   bool
	Checked   bool
	Radio     bool
	Checkable bool
	Shortcut  string
	Sub       []menuNode
	Role      mygo.MenuRole
	Key       string
	Present   bool
}

func menuSep() menuNode { return menuNode{Kind: miSeparator, Present: true} }

func menuSub(key, label string, sub ...menuNode) menuNode {
	return menuNode{Kind: miSubmenu, Key: key, Label: label, Sub: sub, Present: true}
}

func menuRole(role mygo.MenuRole, label, accel string) menuNode {
	return menuNode{Kind: miRole, Role: role, Label: label, Shortcut: accel, Present: true}
}

// menuCmd resolves one command for panel p and returns its node. Unavailable
// commands stay present but disabled and carry their localized reason as a
// suffix, so a disabled item always says why.
func (c *Controller) menuCmd(p *Pane, id command.ID, params command.Params, accel string, opts ...func(*menuNode)) menuNode {
	inv, err := c.resolveFileUIAware(p, id, params, c.baseOptions())
	label := c.commandLabel(p, id, params)
	node := menuNode{Kind: miCommand, ID: id, Params: params, Shortcut: accel, Present: true}
	if err != nil {
		node.Label = label
		node.Enabled = false
	} else {
		node.Present = inv.Present
		node.Enabled = inv.Present && inv.Availability.Available
		if inv.Present && !inv.Availability.Available {
			label += " — " + c.trPeek(reasonKey(inv.Availability.Reason))
		}
		node.Label = label
	}
	for _, opt := range opts {
		opt(&node)
	}
	return node
}

func (c *Controller) menuToggle(p *Pane, id command.ID, params command.Params, checked bool, accel string) menuNode {
	n := c.menuCmd(p, id, params, accel)
	n.Checkable = true
	n.Checked = checked
	return n
}

func (c *Controller) menuRadio(p *Pane, id command.ID, params command.Params, checked bool, label string) menuNode {
	n := c.menuCmd(p, id, params, "")
	if label != "" {
		n.Label = label
	}
	n.Radio = true
	n.Checkable = true
	n.Checked = checked
	return n
}

func menuAction(label string, checked bool, fn func()) menuNode {
	return menuNode{Kind: miToggle, Label: label, Checked: checked, Enabled: true, Action: fn, Present: true}
}

func (c *Controller) filterPresent(nodes []menuNode) []menuNode {
	out := make([]menuNode, 0, len(nodes))
	for _, n := range nodes {
		if !n.Present {
			continue
		}
		if n.Kind == miSubmenu {
			n.Sub = c.filterPresent(n.Sub)
			if len(n.Sub) == 0 {
				continue
			}
			out = append(out, n)
			continue
		}
		if n.Kind == miSeparator {
			// Collapse leading and repeated separators so hidden commands never
			// leave stray rules in a menu.
			if len(out) == 0 || out[len(out)-1].Kind == miSeparator {
				continue
			}
		}
		out = append(out, n)
	}
	for len(out) > 0 && out[len(out)-1].Kind == miSeparator {
		out = out[:len(out)-1]
	}
	return out
}

// bookmarkAccel returns the platform accelerator for one bookmark slot.
func (c *Controller) bookmarkAccel(slot int, add bool) string {
	if c.isMac() {
		if add {
			return fmt.Sprintf("Cmd+Alt+Shift+%d", slot)
		}
		return fmt.Sprintf("Cmd+Alt+%d", slot)
	}
	if add {
		return fmt.Sprintf("Alt+Shift+%d", slot)
	}
	return fmt.Sprintf("Alt+%d", slot)
}

// columnIDs returns the columns a panel shows for its current location.
func (c *Controller) columnIDs(loc location) []string {
	if loc.kind == locArchive {
		return []string{"name", "size", "packed", "method", "encrypted"}
	}
	return []string{"name", "size", "modified", "type"}
}

// colsString renders the visible columns for a location, for structural keys.
func (c *Controller) colsString(loc location) string {
	ids := c.columnIDs(loc)
	out := make([]string, 0, len(ids))
	active := c.activePane()
	if active != nil {
		for _, id := range ids {
			if active.hiddenCols[id] && id != "name" {
				continue
			}
			out = append(out, id)
		}
	}
	return strings.Join(out, ",")
}

func (c *Controller) columnLabel(id string) string {
	return c.trPeek("col." + id)
}

// columnSubmenu lists the dynamic columns of the active panel. Name is always
// visible; the other columns toggle.
func (c *Controller) columnSubmenu(p *Pane) menuNode {
	snap := p.snapPeek()
	ids := c.columnIDs(snap.Loc)
	nodes := make([]menuNode, 0, len(ids))
	for _, id := range ids {
		id := id
		hidden := p.hiddenCols[id]
		checked := !hidden || id == "name"
		if id == "name" {
			nodes = append(nodes, menuNode{Kind: miToggle, Checked: true, Enabled: false, Label: c.columnLabel(id), Present: true})
			continue
		}
		nodes = append(nodes, menuAction(c.columnLabel(id), checked, func() { c.toggleColumn(p, id) }))
	}
	return menuSub("columns", c.trPeek("menu.view.columns"), nodes...)
}

// toggleColumn flips one column's visibility for the panel and resets sort to
// Name ascending when the sorted column was hidden.
func (c *Controller) toggleColumn(p *Pane, id string) {
	if id == "name" {
		return
	}
	if p.hiddenCols == nil {
		p.hiddenCols = make(map[string]bool)
	}
	next := !p.hiddenCols[id]
	if next {
		p.hiddenCols[id] = true
	} else {
		delete(p.hiddenCols, id)
	}
	if next {
		if cur := p.sort.Peek(); cur.Column == id {
			p.sort.Set(sortNameOrder())
		}
	}
	p.colsRev.Set(p.colsRev.Peek() + 1)
}

func sortNameOrder() ui.SortOrder { return ui.SortOrder{Column: "name"} }

func (c *Controller) toolbarToggles() []menuNode {
	return []menuNode{
		menuAction(c.trPeek("sub.toolbar.archive"), c.showTasksBar.Peek(), func() { c.showTasksBar.Set(!c.showTasksBar.Peek()) }),
		menuAction(c.trPeek("sub.toolbar.standard"), c.showStdBar.Peek(), func() { c.showStdBar.Set(!c.showStdBar.Peek()) }),
		menuAction(c.trPeek("sub.toolbar.large"), c.largeButtons.Peek(), func() { c.largeButtons.Set(!c.largeButtons.Peek()) }),
		menuAction(c.trPeek("sub.toolbar.text"), c.buttonText.Peek(), func() { c.buttonText.Set(!c.buttonText.Peek()) }),
	}
}

func (c *Controller) viewToggles(p *Pane) []menuNode {
	return []menuNode{
		menuAction(c.trPeek("sub.view.sidebar"), c.showSidebar.Peek(), func() { c.showSidebar.Set(!c.showSidebar.Peek()) }),
		menuAction(c.trPeek("sub.view.tree"), c.showTree.Peek(), func() { c.showTree.Set(!c.showTree.Peek()) }),
		menuAction(c.trPeek("sub.view.taskCenter"), c.taskOpen.Peek(), func() { c.taskOpen.Set(!c.taskOpen.Peek()) }),
		menuAction(c.trPeek("sub.view.statusBar"), c.showStatusBar.Peek(), func() { c.showStatusBar.Set(!c.showStatusBar.Peek()) }),
	}
}

// modalSpec builds the full native menu bar: macOS has the app menu, Go and
// Window menus and the app menu roles; Windows keeps the six window menus.
func (c *Controller) menuSpec() []menuNode {
	p := c.activePane()
	var top []menuNode
	if c.isMac() {
		top = append(top, menuSub("app", "MyGoZip",
			c.menuCmd(p, command.IDAppAbout, command.Params{}, ""),
			menuSep(),
			c.menuCmd(p, command.IDAppSettings, command.Params{}, "CmdOrCtrl+,"),
			menuSep(),
			menuRole(mygo.RoleHide, c.trPeek("menu.hide"), ""),
			menuRole(mygo.RoleHideOthers, c.trPeek("menu.hideOthers"), ""),
			menuRole(mygo.RoleUnhide, c.trPeek("menu.showAll"), ""),
			menuSep(),
			menuRole(mygo.RoleQuit, c.trPeek("menu.quit"), ""),
		))
	}
	top = append(top, c.fileMenu(p), c.editMenu(p), c.viewMenu(p))
	if c.isMac() {
		top = append(top, c.goMenu(p))
	}
	top = append(top, c.bookmarkMenu(p), c.toolsMenu(p))
	if c.isMac() {
		top = append(top, c.windowMenu())
	}
	top = append(top, c.helpMenu())
	return c.filterPresent(top)
}

func (c *Controller) fileMenu(p *Pane) menuNode {
	items := []menuNode{
		c.menuCmd(p, command.IDArchiveOpen, command.Params{}, "CmdOrCtrl+O"),
		menuSub("openWith", c.trPeek("cmd.archive.openWith"),
			c.menuCmd(p, command.IDArchiveOpenWith, command.Params{OpenType: ""}, ""),
			menuSep(),
			c.menuCmd(p, command.IDArchiveOpenWith, command.Params{OpenType: "*"}, ""),
			c.menuCmd(p, command.IDArchiveOpenWith, command.Params{OpenType: "#"}, ""),
			c.menuCmd(p, command.IDArchiveOpenWith, command.Params{OpenType: "#:e"}, ""),
			menuSep(),
			c.menuCmd(p, command.IDArchiveOpenWith, command.Params{OpenType: "7z"}, ""),
			c.menuCmd(p, command.IDArchiveOpenWith, command.Params{OpenType: "zip"}, ""),
			c.menuCmd(p, command.IDArchiveOpenWith, command.Params{OpenType: "cab"}, ""),
			c.menuCmd(p, command.IDArchiveOpenWith, command.Params{OpenType: "rar"}, ""),
		),
		c.menuCmd(p, command.IDArchiveTest, command.Params{}, ""),
		menuSep(),
		c.menuCmd(p, command.IDArchiveExtract, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveExtractSmart, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveExtractHere, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveExtractTo, command.Params{}, ""),
		menuSep(),
		c.menuCmd(p, command.IDArchiveModifyAdd, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveModifyDelete, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveModifyRename, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveModifyCopy, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveModifyMove, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveModifyComment, command.Params{}, ""),
		menuSep(),
		c.menuCmd(p, command.IDArchiveCreate, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveCreate7z, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveCreateZip, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveCreateAndShare, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveCreate7zAndShare, command.Params{}, ""),
		c.menuCmd(p, command.IDArchiveCreateZipAndShare, command.Params{}, ""),
		menuSep(),
		c.menuCmd(p, command.IDArchiveInfo, command.Params{}, ""),
		menuSep(),
		c.menuCmd(p, command.IDFileOpen, command.Params{}, ""),
		c.menuCmd(p, command.IDFileOpenInside, command.Params{}, ""),
		c.menuCmd(p, command.IDFileOpenOutside, command.Params{}, ""),
		menuSep(),
		c.menuCmd(p, command.IDFileView, command.Params{}, ""),
		c.menuCmd(p, command.IDFileEdit, command.Params{}, ""),
		c.menuCmd(p, command.IDFileRename, command.Params{}, "F2"),
		c.menuCmd(p, command.IDFileCopyTo, command.Params{}, "F5"),
		c.menuCmd(p, command.IDFileMoveTo, command.Params{}, "F6"),
		c.menuCmd(p, command.IDFileDelete, command.Params{}, "Del"),
		c.menuCmd(p, command.IDFileDeletePermanent, command.Params{}, "Shift+Del"),
		menuSep(),
		c.menuCmd(p, command.IDFileSplit, command.Params{}, ""),
		c.menuCmd(p, command.IDFileCombine, command.Params{}, ""),
		c.menuCmd(p, command.IDFileProperties, command.Params{}, "Alt+Enter"),
		c.menuCmd(p, command.IDFileComment, command.Params{}, ""),
		c.menuCmd(p, command.IDFileDiff, command.Params{}, ""),
		menuSep(),
		c.menuCmd(p, command.IDFileCreateFolder, command.Params{}, "F7"),
		c.menuCmd(p, command.IDFileCreateFile, command.Params{}, ""),
		c.menuCmd(p, command.IDFileLink, command.Params{}, ""),
		c.menuCmd(p, command.IDFileAlternateStreams, command.Params{}, ""),
		menuSep(),
		c.hashMenu(p),
		menuSub("versionControl", c.trPeek("menu.file.version"),
			c.menuCmd(p, command.IDFileVersionControlEdit, command.Params{}, ""),
			c.menuCmd(p, command.IDFileVersionControlCommit, command.Params{}, ""),
			c.menuCmd(p, command.IDFileVersionControlRevert, command.Params{}, ""),
			c.menuCmd(p, command.IDFileVersionControlDiff, command.Params{}, ""),
		),
		menuSep(),
	}
	if c.isMac() {
		items = append(items, menuRole(mygo.RoleClose, "", "Cmd+W"))
	} else {
		items = append(items, c.menuCmd(p, command.IDAppExit, command.Params{}, "Alt+F4"))
	}
	return menuSub("file", c.trPeek("menu.file"), items...)
}

func (c *Controller) hashMenu(p *Pane) menuNode {
	// In an archive session the panel lists virtual entries, not filesystem
	// paths. Hashing those entries has no core support yet, so the entries stay
	// present and disabled with an explicit archive-entry reason (the hidden
	// archive bytes are a separate filesystem-selection hash, never a substitute
	// for an entry's digest).
	archiveView := p != nil && p.snapPeek().Loc.kind == locArchive
	hashItem := func(id command.ID) menuNode {
		n := c.menuCmd(p, id, command.Params{}, "")
		if archiveView {
			n.Enabled = false
			n.Label = c.commandLabel(p, id, command.Params{}) + " — " + c.hiPeek("hash.archiveEntryUnsupported")
		}
		return n
	}
	return menuSub("hash", c.trPeek("menu.file.check"),
		hashItem(command.IDArchiveHashCRC32),
		hashItem(command.IDArchiveHashCRC64),
		hashItem(command.IDArchiveHashSHA1),
		hashItem(command.IDArchiveHashSHA256),
		hashItem(command.IDArchiveHashAll),
		menuSep(),
		hashItem(command.IDArchiveHashSHA256ToFile),
		hashItem(command.IDArchiveTestChecksum),
	)
}

func (c *Controller) editMenu(p *Pane) menuNode {
	items := []menuNode{
		menuRole(mygo.RoleUndo, "", ""),
		menuRole(mygo.RoleRedo, "", ""),
		menuSep(),
		menuRole(mygo.RoleCut, "", ""),
		menuRole(mygo.RoleCopy, "", ""),
		menuRole(mygo.RolePaste, "", ""),
		menuRole(mygo.RoleSelectAll, "", ""),
		menuSep(),
		c.menuCmd(p, command.IDEditSelectAll, command.Params{}, ""),
		c.menuCmd(p, command.IDEditDeselectAll, command.Params{}, ""),
		c.menuCmd(p, command.IDEditInvert, command.Params{}, ""),
		c.menuCmd(p, command.IDEditSelectPattern, command.Params{SelectMode: "select", Pattern: "*"}, ""),
		c.menuCmd(p, command.IDEditSelectPattern, command.Params{SelectMode: "deselect", Pattern: "*"}, ""),
		c.menuCmd(p, command.IDEditSelectByType, command.Params{SelectMode: "select", Type: "auto"}, ""),
		c.menuCmd(p, command.IDEditSelectByType, command.Params{SelectMode: "deselect", Type: "auto"}, ""),
	}
	return menuSub("edit", c.trPeek("menu.edit"), items...)
}

func (c *Controller) viewMenu(p *Pane) menuNode {
	snap := p.snapPeek()
	cur := p.sort.Peek()
	curField := sortFieldOf(cur.Column)
	mode := p.mode.Peek()
	items := []menuNode{
		menuSub("viewMode", c.trPeek("menu.view.modes"),
			c.menuRadio(p, command.IDViewMode, command.Params{ViewMode: "largeIcons"}, mode == "largeIcons", ""),
			c.menuRadio(p, command.IDViewMode, command.Params{ViewMode: "smallIcons"}, mode == "smallIcons", ""),
			c.menuRadio(p, command.IDViewMode, command.Params{ViewMode: "list"}, mode == "list", ""),
			c.menuRadio(p, command.IDViewMode, command.Params{ViewMode: "details"}, mode == "details", ""),
		),
		menuSub("viewSort", c.trPeek("menu.view.sort"),
			c.sortChoice(p, "name", curField, cur),
			c.sortChoice(p, "type", curField, cur),
			c.sortChoice(p, "date", curField, cur),
			c.sortChoice(p, "size", curField, cur),
			c.sortChoice(p, "none", curField, cur),
		),
		menuSep(),
		c.menuToggle(p, command.IDViewFlat, command.Params{}, p.flat.Peek(), ""),
		c.menuToggle(p, command.IDViewDualPane, command.Params{}, c.dual.Peek(), ""),
		c.menuToggle(p, command.IDViewAutoRefresh, command.Params{}, c.autoRefresh.Peek(), ""),
		menuSep(),
		c.menuCmd(p, command.IDViewRefresh, command.Params{}, "CmdOrCtrl+R"),
		menuSep(),
		menuSub("toolbars", c.trPeek("menu.view.toolbars"), c.toolbarToggles()...),
		c.columnSubmenu(p),
	}
	if !c.isMac() {
		items = append(items, menuSep(),
			c.menuCmd(p, command.IDGoBack, command.Params{}, "Alt+Left"),
			c.menuCmd(p, command.IDGoForward, command.Params{}, "Alt+Right"),
			c.menuCmd(p, command.IDGoUp, command.Params{}, "Alt+Up"),
			c.menuCmd(p, command.IDGoOpenRoot, command.Params{}, ""),
			c.menuCmd(p, command.IDGoHistory, command.Params{}, ""),
		)
	}
	items = append(items, menuSep())
	items = append(items, c.viewToggles(p)...)
	_ = snap
	return menuSub("view", c.trPeek("menu.view"), items...)
}

// sortChoice builds one Arrange-by entry. Choosing the current field flips its
// direction; another field starts ascending; Unsorted has no direction.
func (c *Controller) sortChoice(p *Pane, field, curField string, cur ui.SortOrder) menuNode {
	checked := cur.Column != "" && curField == field
	if field == "none" {
		return c.menuRadio(p, command.IDViewSort, command.Params{SortField: "none", SortDirection: "asc"}, cur.Column == "", c.trPeek("sub.sort.none"))
	}
	dir := "asc"
	if checked && cur.Descending {
		dir = "asc"
	} else if checked {
		dir = "desc"
	}
	label := c.trPeek("sub.sort." + field)
	if checked {
		if cur.Descending {
			label += "  ↓"
		} else {
			label += "  ↑"
		}
	}
	return c.menuRadio(p, command.IDViewSort, command.Params{SortField: field, SortDirection: dir}, checked, label)
}

func sortFieldOf(column string) string {
	switch column {
	case "modified":
		return "date"
	case "":
		return "none"
	}
	return column
}

func (c *Controller) goMenu(p *Pane) menuNode {
	return menuSub("go", c.trPeek("menu.go"),
		c.menuCmd(p, command.IDGoBack, command.Params{}, "Cmd+["),
		c.menuCmd(p, command.IDGoForward, command.Params{}, "Cmd+]"),
		c.menuCmd(p, command.IDGoUp, command.Params{}, "Cmd+Up"),
		c.menuCmd(p, command.IDGoOpenRoot, command.Params{}, ""),
		menuSep(),
		c.menuCmd(p, command.IDGoHistory, command.Params{}, ""),
	)
}

func (c *Controller) bookmarkMenu(p *Pane) menuNode {
	addItems := make([]menuNode, 0, 10)
	openItems := make([]menuNode, 0, 10)
	for slot := 0; slot < 10; slot++ {
		s := slot
		addItems = append(addItems, c.menuCmd(p, command.IDBookmarkAddCurrent, command.Params{Slot: s}, c.bookmarkAccel(s, true)))
		openItems = append(openItems, c.menuCmd(p, command.IDBookmarkOpen, command.Params{Slot: s}, c.bookmarkAccel(s, false)))
	}
	items := []menuNode{
		menuSub("bookmarkAdd", c.trPeek("menu.bookmarks.add"), addItems...),
		menuSep(),
	}
	items = append(items, openItems...)
	return menuSub("bookmarks", c.trPeek("menu.bookmarks"), items...)
}

func (c *Controller) toolsMenu(p *Pane) menuNode {
	var items []menuNode
	if !c.isMac() {
		items = append(items, c.menuCmd(p, command.IDAppSettings, command.Params{}, "CmdOrCtrl+,"), menuSep())
	}
	items = append(items,
		c.menuCmd(p, command.IDAppBenchmark, command.Params{}, ""),
		menuSep(),
		c.menuCmd(p, command.IDAppExportDiagnostics, command.Params{}, ""),
	)
	return menuSub("tools", c.trPeek("menu.tools"), items...)
}

func (c *Controller) windowMenu() menuNode {
	return menuSub("window", c.trPeek("menu.window"),
		menuRole(mygo.RoleMinimize, "", ""),
		menuRole(mygo.RoleZoom, "", ""),
		menuSep(),
		menuRole(mygo.RoleToggleFullScreen, "", ""),
	)
}

func (c *Controller) helpMenu() menuNode {
	items := []menuNode{c.menuCmd(c.activePane(), command.IDHelpFeatures, command.Params{}, "")}
	if !c.isMac() {
		items = append(items, menuSep(), c.menuCmd(c.activePane(), command.IDAppAbout, command.Params{}, ""))
	}
	return menuSub("help", c.trPeek("menu.help"), items...)
}

// contextMenuSpec builds the row context menu for panel p. It only shows groups
// that fit the context (filesystem vs archive view); commands still resolve
// their own availability and reasons.
func (c *Controller) contextMenuSpec(p *Pane) []menuNode {
	snap := p.snapPeek()
	fs := snap.Loc.kind == locFS
	archiveCtx := snap.Loc.kind == locArchive
	chosen := p.chosenItems()
	archiveSel := false
	for _, it := range chosen {
		if it.IsArchive {
			archiveSel = true
		}
	}
	var groups [][]menuNode
	if fs {
		g := []menuNode{c.menuCmd(p, command.IDFileOpen, command.Params{}, ""), c.menuCmd(p, command.IDFileOpenInside, command.Params{}, ""), c.menuCmd(p, command.IDFileOpenOutside, command.Params{}, "")}
		if archiveSel {
			g = append([]menuNode{c.menuCmd(p, command.IDArchiveOpen, command.Params{}, "")}, g...)
			g = append(g, menuSub("openWith", c.trPeek("cmd.archive.openWith"),
				c.menuCmd(p, command.IDArchiveOpenWith, command.Params{OpenType: ""}, ""),
				menuSep(),
				c.menuCmd(p, command.IDArchiveOpenWith, command.Params{OpenType: "*"}, ""),
				c.menuCmd(p, command.IDArchiveOpenWith, command.Params{OpenType: "#"}, ""),
				c.menuCmd(p, command.IDArchiveOpenWith, command.Params{OpenType: "#:e"}, ""),
				menuSep(),
				c.menuCmd(p, command.IDArchiveOpenWith, command.Params{OpenType: "7z"}, ""),
				c.menuCmd(p, command.IDArchiveOpenWith, command.Params{OpenType: "zip"}, ""),
				c.menuCmd(p, command.IDArchiveOpenWith, command.Params{OpenType: "cab"}, ""),
				c.menuCmd(p, command.IDArchiveOpenWith, command.Params{OpenType: "rar"}, ""),
			))
		}
		groups = append(groups, g)
	} else if archiveCtx {
		groups = append(groups, []menuNode{c.menuCmd(p, command.IDFileOpen, command.Params{}, ""), c.menuCmd(p, command.IDFileOpenOutside, command.Params{}, "")})
	}
	if archiveCtx || archiveSel {
		groups = append(groups, []menuNode{
			c.menuCmd(p, command.IDArchiveExtract, command.Params{}, ""),
			c.menuCmd(p, command.IDArchiveExtractSmart, command.Params{}, ""),
			c.menuCmd(p, command.IDArchiveExtractHere, command.Params{}, ""),
			c.menuCmd(p, command.IDArchiveExtractTo, command.Params{}, ""),
			c.menuCmd(p, command.IDArchiveTest, command.Params{}, ""),
		})
	}
	if fs && len(chosen) > 0 {
		groups = append(groups, []menuNode{
			c.menuCmd(p, command.IDArchiveCreate, command.Params{}, ""),
			c.menuCmd(p, command.IDArchiveCreate7z, command.Params{}, ""),
			c.menuCmd(p, command.IDArchiveCreateZip, command.Params{}, ""),
			c.menuCmd(p, command.IDArchiveCreateAndShare, command.Params{}, ""),
			c.menuCmd(p, command.IDArchiveCreate7zAndShare, command.Params{}, ""),
			c.menuCmd(p, command.IDArchiveCreateZipAndShare, command.Params{}, ""),
		})
	}
	if archiveCtx {
		groups = append(groups, []menuNode{
			c.menuCmd(p, command.IDArchiveModifyAdd, command.Params{}, ""),
			c.menuCmd(p, command.IDArchiveModifyDelete, command.Params{}, ""),
			c.menuCmd(p, command.IDArchiveModifyRename, command.Params{}, ""),
			c.menuCmd(p, command.IDArchiveModifyCopy, command.Params{}, ""),
			c.menuCmd(p, command.IDArchiveModifyMove, command.Params{}, ""),
			c.menuCmd(p, command.IDArchiveModifyComment, command.Params{}, ""),
		})
	}
	if archiveCtx || archiveSel {
		groups = append(groups, []menuNode{
			c.menuCmd(p, command.IDArchiveInfo, command.Params{}, ""),
			c.hashMenu(p),
		})
	}
	if fs {
		fg := []menuNode{
			c.menuCmd(p, command.IDFileView, command.Params{}, ""),
			c.menuCmd(p, command.IDFileEdit, command.Params{}, ""),
			c.menuCmd(p, command.IDFileRename, command.Params{}, "F2"),
			c.menuCmd(p, command.IDFileCopyTo, command.Params{}, "F5"),
			c.menuCmd(p, command.IDFileMoveTo, command.Params{}, "F6"),
			c.menuCmd(p, command.IDFileDelete, command.Params{}, "Del"),
			c.menuCmd(p, command.IDFileDeletePermanent, command.Params{}, "Shift+Del"),
			c.menuCmd(p, command.IDFileProperties, command.Params{}, "Alt+Enter"),
			c.menuCmd(p, command.IDFileComment, command.Params{}, ""),
			c.menuCmd(p, command.IDFileDiff, command.Params{}, ""),
			menuSep(),
			c.menuCmd(p, command.IDFileSplit, command.Params{}, ""),
			c.menuCmd(p, command.IDFileCombine, command.Params{}, ""),
			c.menuCmd(p, command.IDFileCreateFolder, command.Params{}, "F7"),
			c.menuCmd(p, command.IDFileCreateFile, command.Params{}, ""),
			c.menuCmd(p, command.IDFileLink, command.Params{}, ""),
			c.menuCmd(p, command.IDFileAlternateStreams, command.Params{}, ""),
		}
		vc := c.filterPresent([]menuNode{
			c.menuCmd(p, command.IDFileVersionControlEdit, command.Params{}, ""),
			c.menuCmd(p, command.IDFileVersionControlCommit, command.Params{}, ""),
			c.menuCmd(p, command.IDFileVersionControlRevert, command.Params{}, ""),
			c.menuCmd(p, command.IDFileVersionControlDiff, command.Params{}, ""),
		})
		if len(vc) > 0 {
			fg = append(fg, menuSep(), menuSub("versionControl", c.trPeek("menu.file.version"), vc...))
		}
		groups = append(groups, fg)
	}
	var out []menuNode
	for _, g := range groups {
		g = c.filterPresent(g)
		if len(g) == 0 {
			continue
		}
		if len(out) > 0 {
			out = append(out, menuSep())
		}
		out = append(out, g...)
	}
	return out
}

// blankMenuSpec is the empty-area context menu: new folder/file, refresh, the
// dynamic column list and the task center toggle. Archive views offer only the
// view actions.
func (c *Controller) blankMenuSpec(p *Pane) []menuNode {
	var items []menuNode
	if p.snapPeek().Loc.kind == locFS {
		items = append(items,
			c.menuCmd(p, command.IDFileCreateFolder, command.Params{}, ""),
			c.menuCmd(p, command.IDFileCreateFile, command.Params{}, ""),
			menuSep(),
		)
	}
	items = append(items,
		c.menuCmd(p, command.IDViewRefresh, command.Params{}, ""),
		c.columnSubmenu(p),
		menuSep(),
		menuAction(c.trPeek("sub.view.taskCenter"), c.taskOpen.Peek(), func() { c.taskOpen.Set(!c.taskOpen.Peek()) }),
	)
	return c.filterPresent(items)
}

// --- native menu builder ---------------------------------------------------

func (c *Controller) nativeItem(n menuNode) *mygo.MenuItem {
	switch n.Kind {
	case miSeparator:
		return mygo.Separator()
	case miSubmenu:
		sub := make([]*mygo.MenuItem, 0, len(n.Sub))
		for _, ch := range n.Sub {
			if it := c.nativeItem(ch); it != nil {
				sub = append(sub, it)
			}
		}
		if len(sub) == 0 {
			return nil
		}
		return &mygo.MenuItem{Label: n.Label, Submenu: sub}
	case miRole:
		it := &mygo.MenuItem{Role: n.Role, Label: n.Label, Accelerator: n.Shortcut}
		return it
	case miToggle, miAction:
		it := &mygo.MenuItem{Label: n.Label, Type: mygo.MenuItemCheckbox, Checked: n.Checked, Disabled: !n.Enabled, Accelerator: n.Shortcut}
		action := n.Action
		it.Click = func(_ *mygo.MenuItem, _ *mygo.Window) {
			if action != nil {
				action()
			}
		}
		return it
	case miCommand:
		it := &mygo.MenuItem{Label: n.Label, Disabled: !n.Enabled, Accelerator: n.Shortcut}
		switch {
		case n.Radio:
			it.Type = mygo.MenuItemRadio
			it.Checked = n.Checked
		case n.Checkable:
			it.Type = mygo.MenuItemCheckbox
			it.Checked = n.Checked
		default:
			it.Type = mygo.MenuItemNormal
		}
		id, params := n.ID, n.Params
		it.Click = func(_ *mygo.MenuItem, _ *mygo.Window) {
			c.performIn(c.activePane(), id, params)
		}
		return it
	}
	return nil
}

// installMenu builds the native menu bar from the current state and gives it to
// the app (macOS) or the window (Windows/Linux). In tests without a window it
// only notifies the recorder, so no macOS menu API is touched.
func (c *Controller) installMenu() {
	nodes := c.menuSpec()
	if c.onMenuInstall != nil {
		c.onMenuInstall(flattenMenu("", nodes))
	}
	if c.win == nil {
		return
	}
	items := make([]*mygo.MenuItem, 0, len(nodes))
	for _, n := range nodes {
		if it := c.nativeItem(n); it != nil {
			items = append(items, it)
		}
	}
	menu := mygo.NewMenu(items)
	c.menuMu.Lock()
	c.menu = menu
	c.menuMu.Unlock()
	if c.isMac() {
		mygo.App.SetMenu(menu)
	} else {
		c.win.SetMenu(menu)
	}
}

// menuEntry is the flattened menu plan used by tests and automation to check
// that every target menu command is present and enabled/disabled as resolved.
type menuEntry struct {
	Path    string
	Label   string
	ID      string
	Kind    string
	Enabled bool
	Checked bool
}

func flattenMenu(prefix string, nodes []menuNode) []menuEntry {
	var out []menuEntry
	for _, n := range nodes {
		path := prefix
		name := n.Label
		if n.Key != "" && name == "" {
			name = n.Key
		}
		if n.Kind == miRole {
			name = "role:" + string(n.Role)
		}
		if path == "" {
			path = name
		} else if name != "" {
			path = path + " > " + name
		}
		kind := "command"
		switch n.Kind {
		case miSeparator:
			kind = "separator"
		case miSubmenu:
			kind = "submenu"
		case miToggle, miAction:
			kind = "toggle"
		case miRole:
			kind = "role"
		}
		if n.Kind != miSubmenu && n.Kind != miSeparator {
			out = append(out, menuEntry{Path: path, Label: name, ID: string(n.ID), Kind: kind, Enabled: n.Enabled, Checked: n.Checked})
		}
		if n.Kind == miSubmenu {
			out = append(out, menuEntry{Path: path, Label: name, Kind: "submenu", Enabled: true})
			out = append(out, flattenMenu(path, n.Sub)...)
		}
	}
	return out
}

// menuSignature is the reactive key for rebuilding the native menu: it reads
// the state that affects labels, checked states or availability.
func (c *Controller) menuSignature() string {
	var b strings.Builder
	b.WriteString(c.lang.Get())
	b.WriteString("|a=")
	b.WriteString(itoa(c.active.Get()))
	b.WriteString("|d=")
	if c.dual.Get() {
		b.WriteString("1")
	}
	b.WriteString("|ar=")
	if c.autoRefresh.Get() {
		b.WriteString("1")
	}
	b.WriteString("|s=")
	b.WriteString(itoa(c.settingsRev.Get()))
	b.WriteString("|t=")
	for _, v := range c.tasks.Get() {
		b.WriteString(v.ID)
		b.WriteString(":")
		b.WriteString(string(v.State))
		b.WriteString(",")
	}
	for i := 0; i < 2; i++ {
		p := c.panes[i]
		snap := p.snap.Get()
		b.WriteString("|p")
		b.WriteString(itoa(i))
		b.WriteString("=")
		b.WriteString(snap.Loc.key())
		b.WriteString(":")
		b.WriteString(itoa(len(snap.Entries)))
		if snap.Loading {
			b.WriteString("L")
		}
		b.WriteString(":")
		b.WriteString(itoa(p.sel.Len()))
		b.WriteString(":")
		b.WriteString(p.focusKey.Get())
		b.WriteString(":")
		b.WriteString(p.sort.Get().Column)
		if p.sort.Get().Descending {
			b.WriteString("D")
		}
		b.WriteString(":")
		b.WriteString(p.mode.Get())
		b.WriteString(":")
		b.WriteString(p.flatString())
		b.WriteString(":")
		b.WriteString(p.colsString())
	}
	b.WriteString("|tb=")
	for _, v := range []bool{c.showTasksBar.Get(), c.showStdBar.Get(), c.largeButtons.Get(), c.buttonText.Get(), c.showSidebar.Get(), c.showTree.Get(), c.taskOpen.Get(), c.showStatusBar.Get()} {
		if v {
			b.WriteString("1")
		} else {
			b.WriteString("0")
		}
	}
	return b.String()
}

// menuWatch installs a watcher that rebuilds the native menu when its state
// signature changes. It is called once from the view.
func (c *Controller) menuWatch() {
	ui.Watch(func() string { return c.menuSignature() }, func(_, _ string) { c.installMenu() })
}

var _ = archive.Format7z
