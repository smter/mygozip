package appui

import (
	"context"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"strconv"
	"time"
)

// Auto Refresh (view.autoRefresh) is a real capability, not only a menu check:
// while it is on, the folder/archive panels pick up external filesystem
// changes and the completion of background tasks by themselves; while it is
// off nothing refreshes automatically, and the manual View > Refresh command
// still works. Watching is a cheap timer-driven metadata poll: a directory's
// own mtime plus size/mtime of its listed entries, or an archive file's
// size/mtime. Nothing reads archive contents until that metadata changed, so
// no new module dependency or OS watcher is needed, and the poll is a UI
// timer (ui.After) driven by the Tester clock in tests instead of a sleep.
//
// Every signal is read and written on the UI thread. The probe goroutine gets
// an immutable copy of what to check and posts only plain results back; a
// generation number rejects results that land after a disable, a close, or a
// newer navigation.

const (
	// autoRefreshInterval is the poll period. Tests drive it deterministically
	// with the Tester's clock (Advance/Frame).
	autoRefreshInterval = time.Second

	staleArchiveChanged  = "pane.staleArchive"
	staleArchivePassword = "pane.staleArchivePassword"
)

// staleState is one panel's persistent stale marker: empty Key means fresh.
// It is set only when an externally changed archive could not be reloaded
// automatically (its password is needed, or it became unreadable); a
// successful load of the panel clears it. Stale is never a popup loop: the
// panel keeps showing the last good listing until the user explicitly
// refreshes, and the manual Refresh path may then ask for the password again.
type staleState struct {
	Key string
}

// watchTarget is an immutable description of one panel handed to the probe
// goroutine. It copies the values it needs and never carries a signal, a Pane
// or a controller pointer that the goroutine could read.
type watchTarget struct {
	idx   int
	token int
	loc   location
	fp    string
	items []item
	// force asks for a reload even when the fingerprint still matches (used for
	// folder panes when the user turns Auto Refresh back on, so a refresh that
	// was cancelled mid-flight is not lost).
	force bool
}

// watchResult is what a probe posts back to the UI thread: the fresh
// metadata fingerprint and whether it differs from the baseline handed out.
type watchResult struct {
	idx     int
	token   int
	locKey  string
	fp      string
	changed bool
}

// autoPending identifies the one automatic archive reload the watcher has in
// flight for a pane. The token, location key and fingerprint are compared on
// the UI thread so a late completion from an older load can never clear or
// replace a newer request's pending state.
type autoPending struct {
	active bool
	token  int
	locKey string
	fp     string
}

// startAutoRefresh starts (or restarts) the poll loop with an immediate probe.
// It is called when the window's first work starts and when the user turns
// Auto Refresh back on, so changes missed while it was off are picked up at
// once.
func (c *Controller) startAutoRefresh(force bool) {
	if c.closed || !c.started || c.ui == nil || !c.autoRefresh.Peek() {
		return
	}
	c.stopAutoRefresh()
	c.autoRun++
	c.autoStarted = true
	c.autoCtx, c.autoCancel = context.WithCancel(context.Background())
	c.autoForce = force
	c.autoTick(c.autoRun)
}

// stopAutoRefresh cancels the pending timer and the in-flight probe context,
// and advances the generation so a late probe result can never apply. It never
// touches pane state, so the last good listing stays on screen.
func (c *Controller) stopAutoRefresh() {
	c.autoRun++
	if c.autoTimer != nil {
		c.autoTimer()
		c.autoTimer = nil
	}
	if c.autoCancel != nil {
		c.autoCancel()
		c.autoCancel = nil
		c.autoCtx = nil
	}
	// A silent reload started by the watcher may still be reading an archive
	// in the engine; cancel it too, and the generation bump makes its late
	// result a no-op.
	for _, p := range c.panes {
		if p == nil {
			continue
		}
		p.autoPending = autoPending{}
		if p.loadAuto {
			p.cancelLoad()
			p.loadAuto = false
		}
	}
	c.autoBusy = false
	c.autoKick = false
	c.autoStarted = false
}

// toggleAutoRefresh flips the persisted-in-memory state and starts or stops
// the watcher. The menu reads the same signal, so the check mark can never
// disagree with what is running.
func (c *Controller) toggleAutoRefresh() {
	next := !c.autoRefresh.Peek()
	c.autoRefresh.Set(next)
	if next {
		c.startAutoRefresh(true)
	} else {
		c.stopAutoRefresh()
	}
}

// kickAutoRefresh runs a probe now instead of waiting for the next poll, for a
// task reaching a terminal state or the user turning Auto Refresh back on.
// While a probe is in flight it remembers to probe again as soon as that one
// posts, so a change that happened mid-probe is not delayed to the next tick.
func (c *Controller) kickAutoRefresh() {
	if c.closed || !c.autoStarted || c.ui == nil || !c.autoRefresh.Peek() {
		return
	}
	if c.autoTimer != nil {
		c.autoTimer()
		c.autoTimer = nil
	}
	if c.autoBusy {
		c.autoKick = true
		return
	}
	c.autoTick(c.autoRun)
}

// autoRefreshAfterTask is called from handleTaskEvent on the UI thread when a
// task reaches a terminal state. One kick per task keeps follow-up events from
// repeating the same probe, and the kick is skipped entirely while Auto
// Refresh is off so a disabled watcher never refreshes behind the user's back.
func (c *Controller) autoRefreshAfterTask(taskID string) {
	if c.closed || !c.autoStarted || c.ui == nil || !c.autoRefresh.Peek() {
		return
	}
	if c.autoSeen == nil {
		c.autoSeen = make(map[string]bool)
	}
	if taskID != "" {
		if c.autoSeen[taskID] {
			return
		}
		c.autoSeen[taskID] = true
	}
	c.kickAutoRefresh()
}

// autoTick begins one probe on the UI thread. It must only run when the UI
// loop owns the controller; tests reach it through the Tester clock.
func (c *Controller) autoTick(run int) {
	if c.closed || run != c.autoRun || c.ui == nil || !c.autoRefresh.Peek() {
		return
	}
	c.autoTimer = nil
	if c.autoBusy {
		c.autoKick = true
		return
	}
	targets := c.watchTargets()
	if len(targets) == 0 {
		c.scheduleAuto(run)
		return
	}
	if c.autoCtx == nil {
		return
	}
	ctx, cancel := context.WithCancel(c.autoCtx)
	force := c.autoForce && len(targets) > 0
	if force {
		c.autoForce = false
	}
	c.autoBusy = true
	c.autoKick = false
	for i := range targets {
		// Only folder panes are force-reloaded: an unchanged archive is never
		// inspected or marked stale just because Auto Refresh was toggled.
		targets[i].force = force && targets[i].loc.kind == locFS
	}
	c.autoWG.Add(1)
	go func() {
		defer c.autoWG.Done()
		defer cancel()
		results := c.probeWatch(ctx, targets)
		c.post(func() {
			if c.closed || run != c.autoRun {
				return
			}
			c.autoBusy = false
			if !c.autoRefresh.Peek() {
				return
			}
			c.applyWatchResults(results)
			if c.autoKick {
				c.autoKick = false
				c.autoTick(run)
				return
			}
			c.scheduleAuto(run)
		})
	}()
}

// scheduleAuto arms the next poll on the window's UI timer. It never sleeps or
// busy-polls: one timer at a time, cancelled on disable and on close.
func (c *Controller) scheduleAuto(run int) {
	if c.closed || run != c.autoRun || c.ui == nil || !c.autoRefresh.Peek() {
		return
	}
	if c.autoTimer != nil {
		c.autoTimer()
		c.autoTimer = nil
	}
	c.autoTimer = c.ui.After(c.autoPollInterval(), func() {
		c.autoTimer = nil
		if c.closed || run != c.autoRun || !c.autoRefresh.Peek() {
			return
		}
		c.autoTick(run)
	})
}

// autoPollInterval is the period the next poll is armed with. Tests may set
// c.autoInterval to control it (a long value keeps the timer from firing while
// a test drives a task-completion refresh; a short one speeds the poll up).
func (c *Controller) autoPollInterval() time.Duration {
	if c.autoInterval > 0 {
		return c.autoInterval
	}
	return autoRefreshInterval
}

// watchTargets copies what a probe may inspect. Panes that are not showing a
// settled location, or have no baseline yet, are left alone. Both panes are
// watched so a dual-pane layout keeps each directory current without changing
// the active pane, its location, selection, sort or history.
func (c *Controller) watchTargets() []watchTarget {
	out := make([]watchTarget, 0, len(c.panes))
	for _, p := range c.panes {
		snap := p.snapPeek()
		if !snap.Loaded || snap.Loading || snap.ErrKey != "" || snap.Loc.kind == locNone || p.watchFP == "" {
			continue
		}
		wt := watchTarget{idx: p.idx, token: p.token, loc: snap.Loc, fp: p.watchFP}
		if snap.Loc.kind == locFS {
			wt.items = append([]item(nil), snap.Entries...)
		}
		out = append(out, wt)
	}
	return out
}

// probeWatch runs off the UI thread using only the copied targets, and checks
// the probe context between targets so a closed/detached watcher stops early.
func (c *Controller) probeWatch(ctx context.Context, targets []watchTarget) []watchResult {
	out := make([]watchResult, 0, len(targets))
	for _, t := range targets {
		if ctx.Err() != nil {
			return out
		}
		var fp string
		switch t.loc.kind {
		case locFS:
			fp = fsWatchFingerprint(t.loc.fsPath, t.items)
		case locArchive:
			fp = archiveWatchFingerprint(t.loc.archivePath)
		default:
			continue
		}
		out = append(out, watchResult{t.idx, t.token, t.loc.key(), fp, fp != t.fp || t.force})
	}
	return out
}

// applyWatchResults reloads only the panes whose metadata really changed and
// only if they still show the same location and load generation the probe saw.
// A folder's baseline becomes the changed fingerprint before the reload so a
// lost folder is acknowledged once; an archive's baseline only moves when the
// reload succeeds or leaves a visible stale mark, so cancelling it mid-flight
// (turning Auto Refresh off) does not silently swallow the external change.
func (c *Controller) applyWatchResults(results []watchResult) {
	for _, r := range results {
		if r.idx < 0 || r.idx >= len(c.panes) {
			continue
		}
		p := c.panes[r.idx]
		snap := p.snapPeek()
		if p.token != r.token || snap.Loc.key() != r.locKey || !snap.Loaded || snap.Loading {
			continue
		}
		if snap.Loc.kind != locArchive {
			if !r.changed {
				continue
			}
			p.watchFP = r.fp
			p.autoLoadRun = c.autoRun
			c.startLoad(p, snap.Loc, loadAuto, nil)
			continue
		}
		// Archive pane: an automatic reload may take a long time inside Inspect.
		// Track the exact request (location, fingerprint, load token) so a poll
		// tick for the same fingerprint leaves it alone, while a newer
		// fingerprint can still cancel it and start over.
		if p.loadAuto {
			pending := p.autoPending
			if pending.active && pending.token == p.token && pending.locKey == r.locKey && pending.fp == r.fp {
				// Same path and fingerprint already in flight: let it finish.
				continue
			}
			// The source changed again while the request was running (or the
			// in-flight request has no matching pending state). Cancel it and
			// invalidate its late completion, then either start over for the new
			// fingerprint or drop the request if the source reverted to what is
			// already shown.
			p.cancelLoad()
			p.loadAuto = false
			p.token++
			p.autoPending = autoPending{}
			if r.fp == p.watchFP {
				continue
			}
		} else {
			pending := p.autoPending
			forced := false
			if pending.active {
				if pending.token != p.token || pending.locKey != r.locKey {
					// Navigation or a manual load superseded the request; forget it.
					p.autoPending = autoPending{}
				} else if pending.fp == p.watchFP {
					// The request completed for exactly the fingerprint it asked for.
					p.autoPending = autoPending{}
				} else {
					// The load settled on different metadata than it was started
					// for: the source moved during the Inspect, so the result cannot
					// be trusted as current. Load again for the current source.
					p.autoPending = autoPending{}
					forced = true
				}
			}
			if !r.changed && !forced {
				continue
			}
		}
		// Never serve the cached listing of an archive whose file changed.
		delete(c.archives, snap.Loc.archivePath)
		p.autoLoadRun = c.autoRun
		c.startLoad(p, snap.Loc, loadAuto, nil)
		p.autoPending = autoPending{active: true, token: p.token, locKey: r.locKey, fp: r.fp}
	}
}

// autoArchiveStale keeps the last good listing and marks the pane stale after
// an automatic reload of an externally changed archive failed. It never opens
// a password prompt and never reuses a remembered password: only an explicit
// manual Refresh may ask for one again. It records the changed fingerprint as
// the new baseline so the same state is not retried every tick, while a later
// change is still detected.
func (c *Controller) autoArchiveStale(p *Pane, prev paneSnap, token int, key, fp string) {
	if c.closed || p.token != token || !c.autoRefresh.Peek() || p.autoLoadRun != c.autoRun {
		return
	}
	p.watchFP = fp
	p.loadAuto = false
	if p.autoPending.active && p.autoPending.token == token && p.autoPending.locKey == prev.Loc.key() {
		p.autoPending = autoPending{}
	}
	p.cancel = nil
	prev.Loading = false
	p.snap.Set(prev)
	p.stale.Set(staleState{Key: key})
}

// fsWatchFingerprint is the cheap metadata fingerprint of a filesystem listing:
// the folder's own size/mtime (it moves when entries are added, removed or
// renamed) plus each listed item's size/mtime/type (a modified file, a changed
// subfolder). It reads no file contents and uses Lstat so symlinks are not
// followed. A missing folder or entry is part of the fingerprint, so deleting
// or recreating something changes it.
func fsWatchFingerprint(root string, items []item) string {
	h := fnv.New64a()
	io.WriteString(h, root)
	if info, err := os.Stat(root); err == nil {
		fmt.Fprintf(h, "|d|%d|%d|%d", info.Size(), info.ModTime().UnixNano(), info.Mode())
	} else {
		io.WriteString(h, "|d|err")
	}
	for _, it := range items {
		info, err := os.Lstat(it.Path)
		if err != nil {
			fmt.Fprintf(h, "|e|%s|err", it.Key)
			continue
		}
		fmt.Fprintf(h, "|e|%s|%d|%d|%t|%d", it.Key, info.Size(), info.ModTime().UnixNano(), info.IsDir(), info.Mode())
	}
	return strconv.FormatUint(h.Sum64(), 16)
}

// archiveWatchFingerprint is the cheap metadata fingerprint of an archive file:
// only its size, mtime and mode. An archive is inspected again only when this
// changes, so an idle open archive never touches the engine.
func archiveWatchFingerprint(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return "missing"
	}
	return fmt.Sprintf("%d:%d:%d", info.Size(), info.ModTime().UnixNano(), info.Mode())
}
