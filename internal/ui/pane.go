package appui

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/archive"
	"mygozip/internal/command"
)

type loadMode int

const (
	loadPush loadMode = iota
	loadBack
	loadForward
	loadReplace
	loadInitial
	// loadAuto is the silent in-place auto refresh: it keeps the last good
	// listing visible while reloading, keeps the selection, focus and the
	// history position, and never pushes a history entry.
	loadAuto
)

// Pane is one file/archive panel with its own location, history, selection,
// sort order and view state. All mutable fields are touched on the UI thread.
type Pane struct {
	c   *Controller
	idx int

	snap     *ui.Signal[paneSnap]
	sel      *ui.Set[string]
	focusKey *ui.Signal[string]
	sort     *ui.Signal[ui.SortOrder]
	flat     *ui.Signal[bool]
	mode     *ui.Signal[string]
	histRev  *ui.Signal[int]

	history []location
	histIdx int

	token  int
	cancel context.CancelFunc

	selMemory  map[string][]string
	pendingSel string

	hiddenCols map[string]bool
	colsRev    *ui.Signal[int]

	wantFormat archive.Format // explicit legacy "Open with type" check; reset per load

	// watchFP is the baseline metadata fingerprint of the displayed location
	// that the auto-refresh probe compares against; set on the UI thread when a
	// load succeeds (or when a changed location is acknowledged).
	watchFP string
	// stale marks that the archive shown here changed on disk and could not be
	// reloaded automatically; the listing on screen is the last good one until
	// the user explicitly refreshes. See auto_refresh.go.
	stale *ui.Signal[staleState]

	// autoLoadRun is the watcher generation that started the in-flight silent
	// load, and loadAuto reports whether the in-flight load is that silent one;
	// both keep a cancelled or superseded auto refresh from applying its result.
	autoLoadRun int
	loadAuto    bool

	// autoPending identifies the automatic archive reload this pane has in
	// flight (its location, metadata fingerprint and load token). The watcher
	// compares it so a slow Inspect is not restarted every poll tick, while a
	// newer fingerprint can still cancel it. Maintained on the UI thread by
	// auto_refresh.go.
	autoPending autoPending
}

func newPane(c *Controller, idx int, loc location) *Pane {
	p := &Pane{
		c:          c,
		idx:        idx,
		snap:       ui.NewSignalFunc[paneSnap](paneSnap{Loc: loc, Loading: true}, nil),
		sel:        ui.NewSet[string](),
		focusKey:   ui.NewSignal(""),
		sort:       ui.NewSignal(ui.SortOrder{Column: "name"}),
		flat:       ui.NewSignal(false),
		hiddenCols: make(map[string]bool),
		colsRev:    ui.NewSignal(0),
		mode:       ui.NewSignal("details"),
		histRev:    ui.NewSignal(0),
		stale:      ui.NewSignal(staleState{}),
		histIdx:    -1,
		selMemory:  make(map[string][]string),
	}
	return p
}

// resetLocation replaces the location before the first load; no history yet.
func (p *Pane) resetLocation(loc location, selectKey string) {
	if loc.kind == locArchive && loc.archiveFormat == "" {
		// Open archive loads fill the real format from Inspect.
	}
	p.snap.Set(paneSnap{Loc: loc, Loading: true})
	p.pendingSel = selectKey
	p.history = nil
	p.histIdx = -1
}

func (p *Pane) cancelLoad() {
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
}

func (p *Pane) snapPeek() paneSnap { return p.snap.Peek() }

// canBack/canForward read histRev so command availability bindings follow
// navigation.
func (p *Pane) canBack() bool {
	p.histRev.Get()
	return p.histIdx > 0
}

func (p *Pane) canForward() bool {
	p.histRev.Get()
	return p.histIdx >= 0 && p.histIdx < len(p.history)-1
}

func (p *Pane) historyLen() int {
	p.histRev.Get()
	return len(p.history)
}

func (p *Pane) pushHistory(loc location) {
	if p.histIdx < len(p.history)-1 {
		p.history = append([]location(nil), p.history[:p.histIdx+1]...)
	}
	if p.histIdx >= 0 && p.history[p.histIdx].key() == loc.key() {
		p.histRev.Set(p.histRev.Peek() + 1)
		return
	}
	p.history = append(p.history, loc)
	p.histIdx = len(p.history) - 1
	p.histRev.Set(p.histRev.Peek() + 1)
}

// selection builds the command selection from the panel's chosen rows. Reading
// it subscribes to the snapshot and selection set.
func (p *Pane) selection() command.Selection {
	snap := p.snap.Get()
	chosen := p.sel.PeekKeys()
	sel := command.Selection{Count: len(chosen)}
	switch snap.Loc.kind {
	case locArchive:
		sel.Location = command.LocationArchive
		sel.ArchiveFormat = snap.Loc.archiveFormat
		allFiles := true
		for _, it := range snap.Entries {
			if !p.sel.Has(it.Key) {
				continue
			}
			if it.IsDir {
				allFiles = false
			}
		}
		sel.AllFiles = allFiles && len(chosen) > 0
	case locFS:
		sel.Location = command.LocationFS
		allFiles, allArchives := len(chosen) > 0, len(chosen) > 0
		var onlyFormat archive.Format
		for _, it := range snap.Entries {
			if !p.sel.Has(it.Key) {
				continue
			}
			if it.IsDir {
				allFiles = false
			}
			if !it.IsArchive {
				allArchives = false
			} else if onlyFormat == "" {
				onlyFormat = it.ArchiveFormat
			} else if onlyFormat != it.ArchiveFormat {
				onlyFormat = ""
			}
		}
		sel.AllFiles = allFiles
		sel.AllArchives = allArchives
		if allArchives && len(chosen) == 1 {
			sel.ArchiveFormat = onlyFormat
		}
		if len(chosen) == 1 {
			for _, it := range snap.Entries {
				if !p.sel.Has(it.Key) {
					continue
				}
				sel.SingleFileExists = true
				sel.SingleFileIsDir = it.IsDir
				sel.SingleFileIsArchive = it.IsArchive
				sel.SingleFileSize = it.Size
				break
			}
		}
	}
	// Reading the whole set ensures bindings follow additions and removals.
	_ = p.sel.Len()
	return sel
}

// chosenItems returns selected rows in snapshot order.
func (p *Pane) chosenItems() []item {
	snap := p.snapPeek()
	if p.sel.PeekLen() == 0 {
		return nil
	}
	out := make([]item, 0, p.sel.PeekLen())
	for _, it := range snap.Entries {
		if p.sel.PeekHas(it.Key) {
			out = append(out, it)
		}
	}
	return out
}

func (p *Pane) focusedItem() (item, bool) {
	key := p.focusKey.Peek()
	if key != "" {
		for _, it := range p.snapPeek().Entries {
			if it.Key == key {
				return it, true
			}
		}
	}
	chosen := p.chosenItems()
	if len(chosen) == 1 {
		return chosen[0], true
	}
	if len(chosen) > 0 {
		return chosen[0], true
	}
	return item{}, false
}

// saveSelection remembers the current selection under the current location so
// returning through history restores it.
func (p *Pane) saveSelection() {
	snap := p.snapPeek()
	if snap.Loc.key() == "" {
		return
	}
	keys := p.sel.PeekKeys()
	if len(keys) == 0 {
		delete(p.selMemory, snap.Loc.key())
		return
	}
	p.selMemory[snap.Loc.key()] = append([]string(nil), keys...)
}

func (p *Pane) restoreSelection(loc location, entries []item) {
	existing := make(map[string]struct{}, len(entries))
	for _, it := range entries {
		existing[it.Key] = struct{}{}
	}
	p.sel.Clear()
	for _, key := range p.selMemory[loc.key()] {
		if _, ok := existing[key]; ok {
			p.sel.Add(key)
		}
	}
}

// beginLoad starts loading loc in p. It must be called on the UI thread. The
// previous snapshot stays available until the new one succeeds; on failure it
// is restored and the error shown without losing the current location.
func (c *Controller) beginLoad(p *Pane, loc location, mode loadMode) {
	c.startLoad(p, loc, mode, nil)
}

func (c *Controller) startLoad(p *Pane, loc location, mode loadMode, cred *app.BatchCredential) {
	c.nextTok++
	token := c.nextTok
	p.token = token
	p.cancelLoad()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	p.cancel = cancel
	prev := p.snap.Peek()
	// Auto refresh and navigation both remember the selection so it comes
	// back when the listing is replaced; loads that go through the normal
	// Loading state keep that state visible.
	auto := mode == loadAuto
	p.loadAuto = auto
	if mode == loadPush || auto {
		p.saveSelection()
	}
	if !auto {
		p.snap.Set(paneSnap{Loc: loc, Loading: true})
	}
	flat := p.flat.Peek()

	if loc.kind == locFS {
		go func() {
			var items []item
			var err error
			parentOK := true
			if flat {
				items, err = c.listFlat(ctx, loc.fsPath)
				parentOK = filepath.Dir(loc.fsPath) != loc.fsPath
			} else {
				var listing app.DirListing
				listing, err = c.svc.ListDir(loc.fsPath)
				if err == nil {
					items = make([]item, 0, len(listing.Entries))
					for _, e := range listing.Entries {
						it := item{
							Key:       "f:" + e.Path,
							Name:      e.Name,
							Path:      e.Path,
							Ext:       extensionOf(e.Name),
							IsDir:     e.IsDir,
							IsSymlink: e.IsSymlink,
							Size:      e.Size,
							Modified:  e.Modified,
						}
						if !e.IsDir {
							if format, ok := archiveFormatForName(e.Name); ok {
								it.IsArchive = true
								it.ArchiveFormat = format
							}
						}
						items = append(items, it)
					}
					parentOK = listing.Parent != ""
				}
			}
			var fp string
			if err == nil {
				fp = fsWatchFingerprint(loc.fsPath, items)
			}
			c.post(func() {
				defer cancel()
				if c.closed || p.token != token {
					return
				}
				if auto && p.autoLoadRun != c.autoRun {
					p.loadAuto = false
					return
				}
				if err != nil {
					c.failLoad(p, loc, mode, prev, err, token)
					return
				}
				p.watchFP = fp
				snap := paneSnap{
					Loc:      loc,
					Entries:  items,
					Loaded:   true,
					ParentOK: parentOK,
				}
				c.completeLoad(p, loc, mode, snap, token)
			})
		}()
		return
	}

	// Archive location: use the session cache only while the archive file still
	// matches the metadata it was read from; a changed archive is never served
	// from a stale cache entry (its contents must be read again, or a password
	// asked for).
	arcFP := archiveWatchFingerprint(loc.archivePath)
	if cached := c.archives[loc.archivePath]; cached != nil && cached.format != "" && loc.archiveFormat == "" {
		loc.archiveFormat = cached.format
	}
	if cached := c.archives[loc.archivePath]; cached != nil && cred == nil && cached.fp != "" && cached.fp == arcFP {
		defer cancel()
		p.watchFP = arcFP
		c.applyArchive(p, loc, mode, prev, cached.listing, token)
		return
	}
	if cached := c.archives[loc.archivePath]; cached != nil && cred == nil {
		delete(c.archives, loc.archivePath)
	}

	ref, rerr := archive.NewArchiveRef(loc.archivePath)
	if rerr != nil {
		cancel()
		if auto {
			c.autoArchiveStale(p, prev, token, staleArchiveChanged, arcFP)
			return
		}
		c.failLoad(p, loc, mode, prev, rerr, token)
		return
	}
	go func() {
		var listing archive.ArchiveListing
		var err error
		if cred != nil {
			listing, err = c.inspect(ctx, ref, archive.InspectOptions{}, cred)
		} else {
			listing, err = c.inspect(ctx, ref, archive.InspectOptions{})
		}
		fp := archiveWatchFingerprint(loc.archivePath)
		c.post(func() {
			defer cancel()
			if cred != nil {
				defer cred.Destroy()
			}
			if c.closed || p.token != token {
				return
			}
			if auto && p.autoLoadRun != c.autoRun {
				p.loadAuto = false
				return
			}
			if err != nil {
				if auto {
					// Auto refresh never prompts for a password and never reuses
					// one: a changed encrypted archive stays on its last good
					// listing with a visible stale mark until the user chooses
					// Refresh (or the archive changes back to a readable one).
					key := staleArchiveChanged
					if isPasswordRequired(err) {
						key = staleArchivePassword
					}
					c.autoArchiveStale(p, prev, token, key, fp)
					return
				}
				if isPasswordRequired(err) {
					// Ask for the password without discarding the current view.
					c.promptArchivePassword(p, loc, mode, prev, cred != nil)
					return
				}
				if cred != nil {
					cred.Destroy()
				}
				c.failLoad(p, loc, mode, prev, err, token)
				return
			}
			p.watchFP = fp
			c.archives[loc.archivePath] = &cachedArchive{format: listing.Format, listing: listing, fp: fp}
			loc.archiveFormat = listing.Format
			c.applyArchive(p, loc, mode, prev, listing, token)
		})
	}()
}

// failLoad restores the previous snapshot when there is one and surfaces the
// error; a first load shows its error inside the panel.
func (c *Controller) failLoad(p *Pane, loc location, mode loadMode, prev paneSnap, err error, token int) {
	if p.token != token {
		return
	}
	p.wantFormat = ""
	p.cancel = nil
	p.loadAuto = false
	key, detail := errorInfo(err)
	if prev.Loaded || prev.Loading {
		// Keep the last good view and report the failure without changing it.
		p.snap.Set(prev)
	} else {
		p.snap.Set(paneSnap{Loc: loc, Loaded: true, ErrKey: key, ErrText: detail})
	}
	if key == "err.cancelled" {
		return
	}
	c.showAlert(key, detail)
}

func (c *Controller) showAlert(key, detail string) {
	c.alert.Set(alertState{Key: key, Detail: detail})
}

func (c *Controller) clearAlert() { c.alert.Set(alertState{}) }

func (c *Controller) completeLoad(p *Pane, loc location, mode loadMode, snap paneSnap, token int) {
	if p.token != token {
		return
	}
	switch mode {
	case loadPush:
		p.pushHistory(loc)
	case loadBack:
		if p.histIdx > 0 {
			p.histIdx--
		}
	case loadForward:
		if p.histIdx < len(p.history)-1 {
			p.histIdx++
		}
	case loadReplace:
		if p.histIdx >= 0 && p.histIdx < len(p.history) {
			p.history[p.histIdx] = loc
		} else {
			p.pushHistory(loc)
		}
		p.histRev.Set(p.histRev.Peek() + 1)
	case loadInitial:
		p.pushHistory(loc)
	}
	p.restoreSelection(loc, snap.Entries)
	// Keep the focused row while it still exists; a row that disappeared must
	// not leave a stale focus key behind. Selection itself was restored above
	// from what saveSelection remembered for this location.
	if key := p.focusKey.Peek(); key != "" {
		found := false
		for _, it := range snap.Entries {
			if it.Key == key {
				found = true
				break
			}
		}
		if !found {
			p.focusKey.Set("")
		}
	}
	// A successful load (manual Refresh, navigation, auto or task refresh)
	// proves the listing matches what is on disk now; a stale mark is cleared.
	p.stale.Set(staleState{})
	p.loadAuto = false
	p.snap.Set(snap)
	if p.pendingSel != "" {
		if !p.selectKey(p.pendingSel) {
			// A pending initial file may sit in the snapshot; otherwise drop it.
		}
		p.pendingSel = ""
	}
	p.cancel = nil
	if c.activePane() == p {
		c.sidebarSel.Set(c.sidebarIDFor(loc))
	}
}

func (c *Controller) applyArchive(p *Pane, loc location, mode loadMode, prev paneSnap, listing archive.ArchiveListing, token int) {
	if p.token != token {
		return
	}
	want := p.wantFormat
	p.wantFormat = ""
	if want != "" && listing.Format != want {
		c.failLoad(p, loc, mode, prev, fmt.Errorf("NotAnArchive: requested %s but the content is %s", want, listing.Format), token)
		return
	}
	loc.archiveFormat = listing.Format
	loc.archiveName = archiveBaseName(loc.archivePath)
	var items []item
	var summary *archiveSummary
	if p.flat.Peek() {
		items, summary = flatArchiveItems(listing, loc)
	} else {
		items, summary = archiveItemsFor(listing, loc)
	}
	snap := paneSnap{Loc: loc, Entries: items, Loaded: true, Archive: true, Summary: summary}
	c.completeLoad(p, loc, mode, snap, token)
}

// openArchiveTyped opens an archive demanding the content be the legacy
// "Open with type" format; a mismatch fails without inventing a listing.
func (c *Controller) openArchiveTyped(p *Pane, archivePath string, want archive.Format) {
	abs, err := filepath.Abs(archivePath)
	if err != nil {
		c.showAlert("err.invalidPath", err.Error())
		return
	}
	c.clearAlert()
	p.wantFormat = want
	loc := archiveLocation(abs, "", "", archiveBaseName(abs))
	c.beginLoad(p, loc, loadPush)
}

// listFlat walks a folder tree for the flat view. It only reads through the
// app service, skips symlinks and stops on cancellation.
func (c *Controller) listFlat(ctx context.Context, root string) ([]item, error) {
	out := make([]item, 0, 64)
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		if depth > 32 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		listing, err := c.svc.ListDir(dir)
		if err != nil {
			if dir == root {
				return err
			}
			return nil // a child that cannot be read does not hide the others
		}
		for _, e := range listing.Entries {
			rel, rerr := filepath.Rel(root, e.Path)
			if rerr != nil {
				continue
			}
			it := item{
				Key:       "f:" + e.Path,
				Name:      rel,
				Path:      e.Path,
				Ext:       extensionOf(e.Name),
				IsDir:     e.IsDir,
				IsSymlink: e.IsSymlink,
				Size:      e.Size,
				Modified:  e.Modified,
			}
			if !e.IsDir {
				if format, ok := archiveFormatForName(e.Name); ok {
					it.IsArchive = true
					it.ArchiveFormat = format
				}
			}
			out = append(out, it)
			if e.IsDir && !e.IsSymlink {
				if werr := walk(e.Path, depth+1); werr != nil {
					return werr
				}
			}
		}
		return nil
	}
	if err := walk(root, 0); err != nil {
		return nil, err
	}
	return out, nil
}

// flatArchiveItems lists every entry under the archive prefix as a flat table.
func flatArchiveItems(listing archive.ArchiveListing, loc location) ([]item, *archiveSummary) {
	prefix := loc.archivePrefix
	summary := &archiveSummary{Format: listing.Format, Path: loc.archivePath, Warnings: append([]archive.Warning(nil), listing.Warnings...)}
	items := make([]item, 0, len(listing.Entries))
	seen := make(map[string]struct{}, len(listing.Entries))
	for idx, entry := range listing.Entries {
		summary.Entries++
		if entry.Directory {
			summary.Dirs++
		} else {
			summary.Files++
		}
		if entry.Encrypted {
			summary.Encrypted++
		}
		summary.Size += entry.Size
		summary.PackedSize += entry.PackedSize
		raw := strings.ReplaceAll(entry.Path, "\\", "/")
		raw = strings.TrimPrefix(raw, "./")
		raw = strings.TrimSuffix(raw, "/")
		if raw == "" {
			continue
		}
		rel := raw
		if prefix != "" {
			if !strings.HasPrefix(raw, prefix) {
				continue
			}
			rel = raw[len(prefix):]
			if rel == "" {
				continue
			}
		}
		key := "a:" + raw
		if entry.Directory {
			key += "/"
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		items = append(items, item{
			Key:           key,
			Name:          rel,
			Path:          raw,
			Ext:           extensionOf(path.Base(rel)),
			IsDir:         entry.Directory,
			Size:          entry.Size,
			PackedSize:    entry.PackedSize,
			Method:        string(entry.Method),
			Encrypted:     entry.Encrypted,
			LinkTarget:    entry.LinkTarget,
			ArchivePrefix: prefix,
			EntryIndex:    idx,
		})
	}
	return items, summary
}

func isPasswordRequired(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "passwordrequired") || strings.Contains(lower, "requires a password") ||
		strings.Contains(lower, "wrongpassword") || strings.Contains(lower, "wrong password")
}

// archiveItemsFor derives the immediate children under the archive prefix and
// the read-only archive summary from a real Inspect listing.
func archiveItemsFor(listing archive.ArchiveListing, loc location) ([]item, *archiveSummary) {
	prefix := loc.archivePrefix
	dirs := make(map[string]item)
	files := make([]item, 0)
	summary := &archiveSummary{Format: listing.Format, Path: loc.archivePath, Warnings: append([]archive.Warning(nil), listing.Warnings...)}
	for idx, entry := range listing.Entries {
		summary.Entries++
		if entry.Directory {
			summary.Dirs++
		} else {
			summary.Files++
		}
		if entry.Encrypted {
			summary.Encrypted++
		}
		summary.Size += entry.Size
		summary.PackedSize += entry.PackedSize
		raw := strings.ReplaceAll(entry.Path, "\\", "/")
		raw = strings.TrimPrefix(raw, "./")
		raw = strings.TrimSuffix(raw, "/")
		if raw == "" {
			continue
		}
		if prefix != "" {
			if !strings.HasPrefix(raw, prefix) {
				continue
			}
			raw = raw[len(prefix):]
		}
		if raw == "" {
			continue
		}
		if slash := strings.IndexByte(raw, '/'); slash >= 0 {
			name := raw[:slash]
			if name == "" {
				continue
			}
			dpath := prefix + name
			key := "a:" + dpath + "/"
			if _, ok := dirs[key]; !ok {
				dirs[key] = item{Key: key, Name: name, Path: dpath, IsDir: true, ArchivePrefix: prefix}
			}
			continue
		}
		key := "a:" + prefix + raw
		fullPath := prefix + raw
		if entry.Directory {
			key = "a:" + fullPath + "/"
			if _, ok := dirs[key]; !ok {
				dirs[key] = item{Key: key, Name: raw, Path: fullPath, IsDir: true, ArchivePrefix: prefix}
			}
			continue
		}
		if _, ok := dirs[key]; ok {
			continue
		}
		files = append(files, item{
			Key:           key,
			Name:          raw,
			Path:          fullPath,
			Ext:           extensionOf(raw),
			Size:          entry.Size,
			PackedSize:    entry.PackedSize,
			Method:        string(entry.Method),
			Encrypted:     entry.Encrypted,
			LinkTarget:    entry.LinkTarget,
			ArchivePrefix: prefix,
			EntryIndex:    idx,
		})
	}
	items := make([]item, 0, len(dirs)+len(files))
	for _, d := range dirs {
		items = append(items, d)
	}
	items = append(items, files...)
	return items, summary
}

// selectKey selects one row by key and recounts.
func (p *Pane) selectKey(key string) bool {
	for _, it := range p.snapPeek().Entries {
		if it.Key == key {
			p.sel.Replace(key)
			p.focusKey.Set(key)
			return true
		}
	}
	return false
}

// navigateFS loads a filesystem folder in the panel as a new history entry.
func (c *Controller) navigateFS(p *Pane, dir string) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		c.showAlert("err.invalidPath", err.Error())
		return
	}
	c.clearAlert()
	c.beginLoad(p, fsLocation(abs), loadPush)
}

// openArchive opens an archive file in the panel (in-window, no new window or
// tab). The engine detects the real format from the content.
func (c *Controller) openArchive(p *Pane, archivePath string) {
	abs, err := filepath.Abs(archivePath)
	if err != nil {
		c.showAlert("err.invalidPath", err.Error())
		return
	}
	c.clearAlert()
	loc := archiveLocation(abs, "", "", archiveBaseName(abs))
	c.beginLoad(p, loc, loadPush)
}

// openArchiveWithSelection opens an archive and selects the given entry path
// after it loads; it is used by initial file arguments.
func (c *Controller) openArchiveWithSelection(p *Pane, archivePath, entryPath string) {
	abs, err := filepath.Abs(archivePath)
	if err != nil {
		return
	}
	loc := archiveLocation(abs, "", "", archiveBaseName(abs))
	p.pendingSel = "a:" + entryPath
	c.beginLoad(p, loc, loadPush)
}

// goBack and goForward move through the panel's history.
func (c *Controller) goBack(p *Pane) {
	if !p.canBack() {
		return
	}
	target := p.history[p.histIdx-1]
	c.beginLoad(p, target, loadBack)
}

func (c *Controller) goForward(p *Pane) {
	if !p.canForward() {
		return
	}
	target := p.history[p.histIdx+1]
	c.beginLoad(p, target, loadForward)
}

func (c *Controller) goUp(p *Pane) {
	snap := p.snapPeek()
	if snap.Loading {
		return
	}
	if up, ok := snap.Loc.up(); ok {
		c.beginLoad(p, up, loadPush)
	}
}

func (c *Controller) goRoot(p *Pane) {
	snap := p.snapPeek()
	switch snap.Loc.kind {
	case locFS:
		vol := filepath.VolumeName(snap.Loc.fsPath)
		root := vol + string(filepath.Separator)
		if root == "" {
			root = string(filepath.Separator)
		}
		c.beginLoad(p, fsLocation(root), loadPush)
	case locArchive:
		root := archiveLocation(snap.Loc.archivePath, snap.Loc.archiveFormat, "", snap.Loc.archiveName)
		c.beginLoad(p, root, loadPush)
	}
}

// refresh reloads the current location in place, bypassing the archive cache
// and keeping the history position.
func (c *Controller) refresh(p *Pane) {
	c.clearAlert()
	snap := p.snapPeek()
	if snap.Loc.kind == locArchive {
		delete(c.archives, snap.Loc.archivePath)
	}
	// Manual Refresh always runs (even when Auto Refresh is off) and keeps the
	// selection it had, like the automatic in-place refresh.
	p.saveSelection()
	c.beginLoad(p, snap.Loc, loadReplace)
}

// activate opens the row a user double-clicked or pressed Enter on: folders
// enter, archives open in the panel, other files ask the OS to open them.
func (c *Controller) activate(p *Pane, it item) {
	snap := p.snapPeek()
	if it.IsDir {
		if snap.Loc.kind == locArchive {
			prefix := strings.TrimSuffix(it.Path, "/") + "/"
			loc := archiveLocation(snap.Loc.archivePath, snap.Loc.archiveFormat, prefix, snap.Loc.archiveName)
			c.beginLoad(p, loc, loadPush)
			return
		}
		c.navigateFS(p, it.Path)
		return
	}
	if it.IsArchive && snap.Loc.kind == locFS {
		c.openArchive(p, it.Path)
		return
	}
	if snap.Loc.kind == locArchive {
		c.showAlert("err.unsupported", c.trPeek("ui.keepArchive"))
		return
	}
	if err := c.svc.OpenExternal(it.Path); err != nil {
		c.showAlert("err.open", err.Error())
	}
}

// sidebarIDFor maps a location to the matching sidebar item, if any.
func (c *Controller) sidebarIDFor(loc location) string {
	if loc.kind != locFS {
		return ""
	}
	for _, pl := range c.places() {
		if pl.path != "" && filepath.Clean(loc.fsPath) == filepath.Clean(pl.path) {
			return pl.id
		}
	}
	return ""
}

type placeItem struct {
	id      string
	label   string
	icon    int
	path    string
	section string // "places" or "devices"
}

// places lists the sidebar's stable locations from the OS. Missing folders are
// omitted instead of invented.
func (c *Controller) places() []placeItem {
	var out []placeItem
	add := func(id, label string, icon int, kind mygoPath) {
		if p, err := pathFor(kind); err == nil && p != "" {
			out = append(out, placeItem{id: id, label: label, icon: icon, path: p, section: "places"})
		}
	}
	add("home", "sidebar.place.home", 0, pathHome)
	add("desktop", "sidebar.place.desktop", 1, pathDesktop)
	add("documents", "sidebar.place.documents", 2, pathDocuments)
	add("downloads", "sidebar.place.downloads", 3, pathDownloads)
	if root, ok := rootPath(); ok {
		out = append(out, placeItem{id: "root", label: "sidebar.place.root", icon: 4, path: root, section: "devices"})
	}
	return out
}

type mygoPath int

const (
	pathHome mygoPath = iota
	pathDesktop
	pathDocuments
	pathDownloads
)

func pathFor(kind mygoPath) (string, error) {
	switch kind {
	case pathHome:
		if h, err := os.UserHomeDir(); err == nil && h != "" {
			return h, nil
		}
	case pathDesktop:
		return mygo.App.Path(mygo.PathDesktop)
	case pathDocuments:
		return mygo.App.Path(mygo.PathDocuments)
	case pathDownloads:
		return mygo.App.Path(mygo.PathDownloads)
	}
	return "", nil
}

func rootPath() (string, bool) {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		root := filepath.VolumeName(home) + string(filepath.Separator)
		if root != "" {
			return root, true
		}
	}
	return string(filepath.Separator), true
}

// selectionKeys returns the selected keys for tree/view helpers.
func (p *Pane) selectionKeys() []string { return p.sel.PeekKeys() }

// pendingNav returns the active file path for the breadcrumb (FS or archive).
func (p *Pane) breadcrumb() []crumb {
	snap := p.snapPeek()
	var out []crumb
	switch snap.Loc.kind {
	case locFS:
		dir := snap.Loc.fsPath
		vol := filepath.VolumeName(dir)
		rest := strings.TrimPrefix(dir, vol)
		parts := strings.Split(strings.Trim(rest, string(filepath.Separator)), string(filepath.Separator))
		acc := vol
		if acc == "" && len(parts) > 0 && parts[0] == "" {
			acc = string(filepath.Separator)
		}
		if acc == "" {
			acc = string(filepath.Separator)
		}
		out = append(out, crumb{Label: p.c.trPeek("path.root"), Loc: fsLocation(string(filepath.Separator))})
		for _, part := range parts {
			if part == "" {
				continue
			}
			if acc == string(filepath.Separator) {
				acc = acc + part
			} else if acc == "" {
				acc = part
			} else {
				acc = filepath.Join(acc, part)
			}
			out = append(out, crumb{Label: part, Loc: fsLocation(acc)})
		}
		if len(out) > 1 {
			out = out[1:]
		}
	case locArchive:
		out = append(out, crumb{Label: snap.Loc.archiveName, Archive: true, Loc: archiveLocation(snap.Loc.archivePath, snap.Loc.archiveFormat, "", snap.Loc.archiveName)})
		prefix := strings.TrimSuffix(snap.Loc.archivePrefix, "/")
		if prefix != "" {
			acc := ""
			for _, part := range strings.Split(prefix, "/") {
				if acc == "" {
					acc = part
				} else {
					acc = acc + "/" + part
				}
				out = append(out, crumb{Label: part, Archive: true, Loc: archiveLocation(snap.Loc.archivePath, snap.Loc.archiveFormat, acc+"/", snap.Loc.archiveName)})
			}
		}
	}
	return out
}

type crumb struct {
	Label   string
	Loc     location
	Archive bool
}

// updateTitleText is used by tests and diagnostics: a compact one-line status
// of the active panel.
func (p *Pane) statusLine() string {
	snap := p.snapPeek()
	if snap.Loading {
		return "loading"
	}
	if snap.ErrKey != "" {
		return "error:" + snap.ErrKey
	}
	return snap.Loc.key()
}

// bodyKey is the structural key of a panel's content area: it changes when the
// location, load state, empty/non-empty state, view mode, columns or language
// change, and stays put when only the rows change, so the view is rebuilt
// exactly when its structure differs.
func (p *Pane) bodyKey() string {
	snap := p.snap.Get()
	lang := p.c.lang.Get()
	state := "ok"
	if snap.Loading {
		state = "load"
	} else if snap.ErrKey != "" {
		state = "err:" + snap.ErrKey
	}
	empty := "0"
	if len(snap.Entries) == 0 {
		empty = "1"
	}
	return strings.Join([]string{state, snap.Loc.key(), empty, p.mode.Get(), p.c.colsString(snap.Loc), itoa(p.colsRev.Get()), lang}, "|")
}

// flatString renders the flat-view toggle for menu signatures.
func (p *Pane) flatString() string {
	if p.flat.Get() {
		return "1"
	}
	return "0"
}

// colsString renders the visible-column state of the panel.
func (p *Pane) colsString() string {
	ids := p.c.columnIDs(p.snap.Peek().Loc)
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if p.hiddenCols[id] && id != "name" {
			continue
		}
		out = append(out, id)
	}
	return strings.Join(out, ",")
}
