package appui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync/atomic"
	"testing"
	"time"

	"mygozip/internal/app"
	"mygozip/internal/archive"
	"mygozip/internal/command"
)

// sarReplaceZip builds a new zip at dst so an external archive change has a
// distinct metadata fingerprint. It returns that fingerprint and fails if the
// replacement somehow kept the old one.
func sarReplaceZip(t *testing.T, zz, dst string, files map[string]string) string {
	t.Helper()
	stage := t.TempDir()
	names := make([]string, 0, len(files))
	for name, body := range files {
		writeFile(t, stage, name, body)
		names = append(names, name)
	}
	sort.Strings(names)
	out := filepath.Join(t.TempDir(), "next.zip")
	run7z(t, zz, stage, append([]string{"a", "-tzip", out}, names...)...)
	before := archiveWatchFingerprint(dst)
	if err := os.Rename(out, dst); err != nil {
		t.Fatal(err)
	}
	fp := archiveWatchFingerprint(dst)
	if fp == before {
		t.Fatalf("replacement of %s kept fingerprint %s", dst, fp)
	}
	return fp
}

// sarWaitEvent waits for one numbered Inspect call event on ch.
func sarWaitEvent(t *testing.T, h *testHarness, ch <-chan int32, what string) int32 {
	t.Helper()
	var got int32
	h.waitFor(what, func() bool {
		select {
		case v := <-ch:
			got = v
			return true
		default:
			return false
		}
	})
	return got
}

func sarWaitSignal(t *testing.T, h *testHarness, ch <-chan struct{}, what string) {
	t.Helper()
	h.waitFor(what, func() bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	})
}

func sarAssertNoEvent(t *testing.T, ch <-chan int32, what string) {
	t.Helper()
	select {
	case v := <-ch:
		t.Fatalf("%s (unexpected event %d)", what, v)
	default:
	}
}

// sarWaitEventSoon waits for one event but gives up after a bounded number of
// frames so an old source that never cancels fails quickly instead of waiting
// for the harness deadline.
func sarWaitEventSoon(t *testing.T, h *testHarness, ch <-chan int32, what string, frames int) int32 {
	t.Helper()
	for i := 0; i < frames; i++ {
		select {
		case v := <-ch:
			return v
		default:
		}
		h.tt.Frame()
		time.Sleep(2 * time.Millisecond)
	}
	select {
	case v := <-ch:
		return v
	default:
	}
	t.Fatalf("timed out waiting for %s after %d frames", what, frames)
	return 0
}

// sarPump drains posted callbacks so a late worker completion is delivered.
func sarPump(h *testHarness, frames int) {
	for i := 0; i < frames; i++ {
		h.tt.Frame()
		time.Sleep(2 * time.Millisecond)
	}
}

// TestSlowArchiveAutoRefreshOneRequestPerFingerprint reproduces the slow
// Inspect restart bug: while an archive's automatic reload is blocked, idle
// poll ticks must not cancel and restart the same path/fingerprint request.
// A new source fingerprint must still cancel the old request and start a new
// one, the other pane must keep refreshing, and dual-pane active/location/
// selection/focus/history must survive the slow reloads.
func TestSlowArchiveAutoRefreshOneRequestPerFingerprint(t *testing.T) {
	zz := findSevenZip(t)
	_, zipPath, _, _ := makeArchiveFixtures(t)
	rootB := t.TempDir()
	writeFile(t, rootB, "b.txt", "b\n")
	h := newHarness(t, []string{zipPath}, productionGates(), true, nil)
	h.waitText("alpha.txt")
	ctl := h.ctrl
	p0, p1 := ctl.panes[0], ctl.panes[1]

	ctl.perform(command.IDViewDualPane, command.Params{})
	h.waitFor("dual pane on", func() bool { return ctl.dual.Peek() && ctl.active.Peek() == 1 })
	ctl.navigateFS(p1, rootB)
	h.waitFor("pane B at rootB", func() bool {
		return p1.snapPeek().Loc.fsPath == rootB && p1.snapPeek().Loaded && !p1.snapPeek().Loading && !p1.loadAuto
	})
	h.waitText("b.txt")
	ctl.setActive(0)
	h.waitFor("active pane 0", func() bool { return ctl.active.Peek() == 0 })
	h.click("alpha.txt")
	alphaKey := "a:alpha.txt"
	h.waitFor("archive alpha selected", func() bool { return p0.sel.PeekHas(alphaKey) })
	ctl.setActive(1)
	h.waitFor("active pane 1", func() bool { return ctl.active.Peek() == 1 })
	h.click("b.txt")
	bKey := "f:" + filepath.Join(rootB, "b.txt")
	h.waitFor("folder b selected", func() bool { return p1.sel.PeekHas(bKey) })
	ctl.setActive(0)
	h.waitFor("active pane 0 again", func() bool { return ctl.active.Peek() == 0 })
	arWaitTimer(h)
	hist0, hist1 := len(p0.history), len(p1.history)
	idx0, idx1 := p0.histIdx, p1.histIdx
	focus0, focus1 := p0.focusKey.Peek(), p1.focusKey.Peek()
	if focus0 == "" || focus1 == "" {
		t.Fatalf("prerequisite focus keys missing: p0=%q p1=%q", focus0, focus1)
	}

	started := make(chan int32, 8)
	canceled := make(chan int32, 8)
	var calls int32
	var block atomic.Bool
	block.Store(true)
	realInspect := ctl.inspect
	ctl.inspect = func(ctx context.Context, ref archive.ArchiveRef, opts archive.InspectOptions, creds ...*app.BatchCredential) (archive.ArchiveListing, error) {
		n := atomic.AddInt32(&calls, 1)
		if block.Load() {
			started <- n
			<-ctx.Done()
			canceled <- n
			return archive.ArchiveListing{}, ctx.Err()
		}
		return realInspect(ctx, ref, opts, creds...)
	}

	// First external change: automatic reload target 1, held inside Inspect.
	sarReplaceZip(t, zz, zipPath, map[string]string{"alpha.txt": "hello alpha\n", "gamma.txt": "gamma\n"})
	arPoll(h)
	if got := sarWaitEvent(t, h, started, "first slow inspect started"); got != 1 {
		t.Fatalf("first slow inspect event = %d, want 1", got)
	}

	// The other pane still refreshes while the archive request is slow, and
	// the same archive path/fingerprint must not start a second request.
	writeFile(t, rootB, "b2.txt", "b2\n")
	arPoll(h)
	h.waitFor("other pane refreshed while archive inspect is slow", func() bool {
		_, ok := arEntry(p1, "b2.txt")
		return ok && !p1.loadAuto
	})
	for i := 0; i < 2; i++ {
		arPoll(h)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("same path+fingerprint in flight started %d Inspect calls, want 1", got)
	}
	sarAssertNoEvent(t, canceled, "slow inspect was cancelled while its fingerprint was unchanged")

	// A new fingerprint while the first request is still running must cancel
	// the old request and start exactly one request for the new fingerprint.
	sarReplaceZip(t, zz, zipPath, map[string]string{"alpha.txt": "hello alpha\n", "delta.txt": "delta-longer-content\n", "extra.txt": "extra\n"})
	arPoll(h)
	if got := sarWaitEvent(t, h, canceled, "first slow inspect cancelled on new fingerprint"); got != 1 {
		t.Fatalf("cancelled inspect event = %d, want 1", got)
	}
	if got := sarWaitEvent(t, h, started, "second slow inspect started for new fingerprint"); got != 2 {
		t.Fatalf("second slow inspect event = %d, want 2", got)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("Inspect calls after new fingerprint = %d, want 2", got)
	}

	// A newer fingerprint cancels the second request; the third is a real
	// worker Inspect whose listing must appear with state preserved.
	block.Store(false)
	sarReplaceZip(t, zz, zipPath, map[string]string{"alpha.txt": "hello alpha\n", "omega.txt": "omega content\n"})
	arPoll(h)
	if got := sarWaitEvent(t, h, canceled, "second slow inspect cancelled on newer fingerprint"); got != 2 {
		t.Fatalf("second cancelled inspect event = %d, want 2", got)
	}
	h.waitFor("final archive listing loaded by the real worker", func() bool {
		_, ok := arEntry(p0, "omega.txt")
		return ok && p0.stale.Peek().Key == "" && !p0.loadAuto
	})
	h.waitFor("omega visible", func() bool { return h.tt.HasText("omega.txt") })
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Errorf("Inspect calls after settle = %d, want 3", got)
	}
	sarAssertNoEvent(t, canceled, "extra slow inspect was cancelled after settle")

	if !ctl.dual.Peek() || ctl.active.Peek() != 0 {
		t.Errorf("dual/active changed: dual=%v active=%d, want true/0", ctl.dual.Peek(), ctl.active.Peek())
	}
	if p0.snapPeek().Loc.archivePath != zipPath || p1.snapPeek().Loc.fsPath != rootB {
		t.Errorf("pane locations changed: A=%q B=%q", p0.snapPeek().Loc.archivePath, p1.snapPeek().Loc.fsPath)
	}
	if !p0.sel.PeekHas(alphaKey) || p0.sel.PeekLen() != 1 {
		t.Errorf("archive selection lost after slow reloads: %v", p0.sel.PeekKeys())
	}
	if !p1.sel.PeekHas(bKey) || p1.sel.PeekLen() != 1 {
		t.Errorf("folder selection lost after slow reloads: %v", p1.sel.PeekKeys())
	}
	if p0.focusKey.Peek() != focus0 || p1.focusKey.Peek() != focus1 {
		t.Errorf("focus changed: p0=%q p1=%q, want %q/%q", p0.focusKey.Peek(), p1.focusKey.Peek(), focus0, focus1)
	}
	if len(p0.history) != hist0 || p0.histIdx != idx0 || len(p1.history) != hist1 || p1.histIdx != idx1 {
		t.Errorf("history changed: p0=%d/%d->%d/%d p1=%d/%d->%d/%d", hist0, idx0, len(p0.history), p0.histIdx, hist1, idx1, len(p1.history), p1.histIdx)
	}
	if p0.stale.Peek().Key != "" {
		t.Errorf("settled archive left stale: %+v", p0.stale.Peek())
	}
	if ctl.passwordOpen.Peek() {
		t.Error("slow auto refresh opened a password dialog")
	}
	if a := ctl.alert.Peek(); a.Key != "" {
		t.Errorf("slow auto refresh raised an alert: %+v", a)
	}
	arPoll(h)
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Errorf("idle poll after settle inspected again: calls=%d want 3", got)
	}
	h.assertUIOK()
}

// TestSlowArchiveAutoRefreshFailureRetriesWithoutLoop checks that a failing
// slow Inspect settles once (visible stale mark, no alert/password, no busy
// retry every tick), manual Refresh can retry it, and a later external change
// is still detected instead of being swallowed forever.
func TestSlowArchiveAutoRefreshFailureRetriesWithoutLoop(t *testing.T) {
	zz := findSevenZip(t)
	_, zipPath, _, _ := makeArchiveFixtures(t)
	h := newHarness(t, []string{zipPath}, productionGates(), true, nil)
	h.waitText("alpha.txt")
	ctl := h.ctrl
	p := ctl.activePane()
	arWaitTimer(h)

	started := make(chan int32, 8)
	canceled := make(chan int32, 8)
	failFirst := make(chan struct{}, 1)
	defer func() {
		select {
		case failFirst <- struct{}{}:
		default:
		}
	}()
	var calls int32
	realInspect := ctl.inspect
	ctl.inspect = func(ctx context.Context, ref archive.ArchiveRef, opts archive.InspectOptions, creds ...*app.BatchCredential) (archive.ArchiveListing, error) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			started <- n
			select {
			case <-ctx.Done():
				canceled <- n
				return archive.ArchiveListing{}, ctx.Err()
			case <-failFirst:
				return archive.ArchiveListing{}, fmt.Errorf("controlled slow inspect failure")
			}
		}
		return realInspect(ctx, ref, opts, creds...)
	}

	sarReplaceZip(t, zz, zipPath, map[string]string{"alpha.txt": "hello alpha\n", "gamma.txt": "gamma\n"})
	arPoll(h)
	if got := sarWaitEvent(t, h, started, "first slow inspect started"); got != 1 {
		t.Fatalf("first slow inspect event = %d, want 1", got)
	}
	for i := 0; i < 2; i++ {
		arPoll(h)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("same fingerprint in flight started %d Inspect calls, want 1", got)
	}
	sarAssertNoEvent(t, canceled, "in-flight inspect was cancelled before its fingerprint changed")

	// The blocked Inspect fails with a non-password error.
	failFirst <- struct{}{}
	h.waitFor("failed slow inspect marked the changed archive stale", func() bool {
		return p.stale.Peek().Key == staleArchiveChanged && !p.loadAuto && ctl.autoTimer != nil
	})
	h.tt.Frame()
	if _, ok := arEntry(p, "gamma.txt"); ok {
		t.Error("failed auto reload installed gamma.txt")
	}
	if _, ok := arEntry(p, "alpha.txt"); !ok {
		t.Error("failed auto reload lost the last good listing")
	}
	if got := p.watchFP; got != archiveWatchFingerprint(zipPath) {
		t.Errorf("failed auto reload baseline = %q, want current fingerprint %q", got, archiveWatchFingerprint(zipPath))
	}
	if ctl.passwordOpen.Peek() {
		t.Error("failed auto reload opened a password dialog")
	}
	if a := ctl.alert.Peek(); a.Key != "" {
		t.Errorf("failed auto reload raised an alert: %+v", a)
	}

	// Idle ticks keep the stale mark without retrying every tick.
	for i := 0; i < 2; i++ {
		arPoll(h)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("failed auto reload retried on idle polls: calls=%d want 1", got)
	}
	if p.stale.Peek().Key != staleArchiveChanged {
		t.Errorf("stale mark changed on idle polls: %+v", p.stale.Peek())
	}

	// An explicit manual Refresh still retries and succeeds.
	ctl.perform(command.IDViewRefresh, command.Params{})
	h.waitFor("manual refresh after failed auto reload loaded gamma", func() bool {
		_, ok := arEntry(p, "gamma.txt")
		return ok && p.stale.Peek().Key == "" && !p.snapPeek().Loading
	})
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Errorf("Inspect calls after manual refresh = %d, want 2", got)
	}
	if ctl.passwordOpen.Peek() {
		t.Error("manual refresh of an unencrypted archive opened a password dialog")
	}
	if a := ctl.alert.Peek(); a.Key != "" {
		t.Errorf("manual refresh after failure raised an alert: %+v", a)
	}

	// A later external change is still picked up automatically.
	sarReplaceZip(t, zz, zipPath, map[string]string{"delta.txt": "delta content\n"})
	arPoll(h)
	h.waitFor("later change after failure loaded by auto refresh", func() bool {
		_, ok := arEntry(p, "delta.txt")
		return ok && p.stale.Peek().Key == "" && !p.loadAuto
	})
	if _, ok := arEntry(p, "gamma.txt"); ok {
		t.Error("old gamma listing survived the later change")
	}
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Errorf("Inspect calls after later change = %d, want 3", got)
	}
	if ctl.passwordOpen.Peek() {
		t.Error("later automatic reload opened a password dialog")
	}
	if a := ctl.alert.Peek(); a.Key != "" {
		t.Errorf("later automatic reload raised an alert: %+v", a)
	}
	h.assertUIOK()
}

// TestSlowArchiveRevertedSourceDropsInFlightRequest changes an archive's
// metadata while a slow inspect is in flight, then restores the exact
// original fingerprint: the request must be cancelled and dropped (no stale,
// no wrong listing), and a later real change must still trigger a new load.
func TestSlowArchiveRevertedSourceDropsInFlightRequest(t *testing.T) {
	zz := findSevenZip(t)
	_, zipPath, _, _ := makeArchiveFixtures(t)
	h := newHarness(t, []string{zipPath}, productionGates(), true, nil)
	h.waitText("alpha.txt")
	ctl := h.ctrl
	p := ctl.activePane()
	arWaitTimer(h)
	origInfo, err := os.Stat(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	origFP := archiveWatchFingerprint(zipPath)
	changedAt := origInfo.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(zipPath, changedAt, changedAt); err != nil {
		t.Fatal(err)
	}
	if archiveWatchFingerprint(zipPath) == origFP {
		t.Fatal("metadata change did not alter the fingerprint")
	}
	started := make(chan int32, 8)
	canceled := make(chan int32, 8)
	var calls int32
	var block atomic.Bool
	block.Store(true)
	realInspect := ctl.inspect
	ctl.inspect = func(ctx context.Context, ref archive.ArchiveRef, opts archive.InspectOptions, creds ...*app.BatchCredential) (archive.ArchiveListing, error) {
		n := atomic.AddInt32(&calls, 1)
		if block.Load() {
			started <- n
			<-ctx.Done()
			canceled <- n
			return archive.ArchiveListing{}, ctx.Err()
		}
		return realInspect(ctx, ref, opts, creds...)
	}

	arPoll(h)
	if got := sarWaitEvent(t, h, started, "slow inspect started on changed metadata"); got != 1 {
		t.Fatalf("slow inspect event = %d, want 1", got)
	}

	// Restore the original metadata fingerprint while the request is in flight.
	if err := os.Chtimes(zipPath, origInfo.ModTime(), origInfo.ModTime()); err != nil {
		t.Fatal(err)
	}
	if got := archiveWatchFingerprint(zipPath); got != origFP {
		t.Fatalf("restored fingerprint = %q, want %q", got, origFP)
	}
	arPoll(h)
	if got := sarWaitEventSoon(t, h, canceled, "in-flight inspect cancelled when source reverted", 30); got != 1 {
		t.Fatalf("cancelled inspect event = %d, want 1", got)
	}
	h.waitFor("reverted source drops in-flight auto load", func() bool {
		return !p.loadAuto && p.stale.Peek().Key == "" && p.watchFP == origFP
	})
	if _, ok := arEntry(p, "alpha.txt"); !ok {
		t.Error("reverted source lost the original listing")
	}
	if a := ctl.alert.Peek(); a.Key != "" {
		t.Errorf("reverting the source raised an alert: %+v", a)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("Inspect calls after revert = %d, want 1", got)
	}

	// A later real change is still picked up automatically.
	block.Store(false)
	sarReplaceZip(t, zz, zipPath, map[string]string{"delta.txt": "delta content\n"})
	arPoll(h)
	h.waitFor("later change after revert loaded", func() bool {
		_, ok := arEntry(p, "delta.txt")
		return ok && p.stale.Peek().Key == "" && !p.loadAuto
	})
	if _, ok := arEntry(p, "alpha.txt"); ok {
		t.Error("old alpha listing survived the later change")
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Errorf("Inspect calls after later change = %d, want 2", got)
	}
	if a := ctl.alert.Peek(); a.Key != "" {
		t.Errorf("later change raised an alert: %+v", a)
	}
	h.assertUIOK()
}

// TestSlowArchiveLateCompletionCannotDisturbNewRequest makes a superseded slow
// Inspect return its old listing after a newer request is already in flight.
// The late result must not install the old listing, mark stale, alert, or
// clear the new request's pending state (an idle poll must not restart it);
// the newer real-worker request must then settle exactly once.
func TestSlowArchiveLateCompletionCannotDisturbNewRequest(t *testing.T) {
	zz := findSevenZip(t)
	_, zipPath, _, _ := makeArchiveFixtures(t)
	h := newHarness(t, []string{zipPath}, productionGates(), true, nil)
	h.waitText("alpha.txt")
	ctl := h.ctrl
	p := ctl.activePane()
	h.click("alpha.txt")
	alphaKey := "a:alpha.txt"
	h.waitFor("archive alpha selected", func() bool { return p.sel.PeekHas(alphaKey) })
	arWaitTimer(h)
	cached := ctl.archives[zipPath]
	if cached == nil || len(cached.listing.Entries) == 0 {
		t.Fatalf("no cached listing to replay late: %+v", cached)
	}
	oldListing := cached.listing

	started := make(chan int32, 8)
	canceled := make(chan int32, 8)
	oldReturned := make(chan struct{}, 1)
	release1 := make(chan struct{}, 1)
	release2 := make(chan struct{}, 1)
	defer func() {
		select {
		case release1 <- struct{}{}:
		default:
		}
		select {
		case release2 <- struct{}{}:
		default:
		}
	}()
	var calls int32
	realInspect := ctl.inspect
	ctl.inspect = func(ctx context.Context, ref archive.ArchiveRef, opts archive.InspectOptions, creds ...*app.BatchCredential) (archive.ArchiveListing, error) {
		n := atomic.AddInt32(&calls, 1)
		started <- n
		switch n {
		case 1:
			// Ignore the cancellation until the test releases the late result.
			<-ctx.Done()
			canceled <- n
			<-release1
			oldReturned <- struct{}{}
			return oldListing, nil
		case 2:
			select {
			case <-release2:
				return realInspect(ctx, ref, opts, creds...)
			case <-ctx.Done():
				canceled <- n
				return archive.ArchiveListing{}, ctx.Err()
			}
		default:
			return realInspect(ctx, ref, opts, creds...)
		}
	}

	sarReplaceZip(t, zz, zipPath, map[string]string{"alpha.txt": "hello alpha\n", "gamma.txt": "gamma\n"})
	arPoll(h)
	if got := sarWaitEvent(t, h, started, "first slow inspect started"); got != 1 {
		t.Fatalf("first slow inspect event = %d, want 1", got)
	}
	sarReplaceZip(t, zz, zipPath, map[string]string{"delta.txt": "delta content\n"})
	arPoll(h)
	if got := sarWaitEvent(t, h, canceled, "first slow inspect cancelled for new fingerprint"); got != 1 {
		t.Fatalf("cancelled inspect event = %d, want 1", got)
	}
	if got := sarWaitEvent(t, h, started, "second slow inspect started"); got != 2 {
		t.Fatalf("second slow inspect event = %d, want 2", got)
	}

	// The superseded request now completes late with the old alpha listing.
	release1 <- struct{}{}
	sarWaitSignal(t, h, oldReturned, "superseded inspect returned late")
	sarPump(h, 8)
	if _, ok := arEntry(p, "alpha.txt"); !ok {
		t.Fatal("late superseded result replaced the displayed listing")
	}
	if _, ok := arEntry(p, "delta.txt"); ok {
		t.Fatal("new listing appeared before the new request was released")
	}
	if p.stale.Peek().Key != "" {
		t.Errorf("late superseded result marked the pane stale: %+v", p.stale.Peek())
	}
	if a := ctl.alert.Peek(); a.Key != "" {
		t.Errorf("late superseded result raised an alert: %+v", a)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("Inspect calls after late result = %d, want 2", got)
	}

	// The new request's pending state must survive the old completion: an
	// idle poll for the same current fingerprint must not cancel/restart it.
	arPoll(h)
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("late completion disturbed the new in-flight request: calls=%d want 2", got)
	}
	sarAssertNoEvent(t, canceled, "new in-flight request was cancelled on an idle poll")

	release2 <- struct{}{}
	h.waitFor("new request loaded delta with the real worker", func() bool {
		_, ok := arEntry(p, "delta.txt")
		return ok && p.stale.Peek().Key == "" && !p.loadAuto
	})
	if _, ok := arEntry(p, "alpha.txt"); ok {
		t.Error("old alpha listing survived the newer request")
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Errorf("Inspect calls after new request settled = %d, want 2", got)
	}
	if a := ctl.alert.Peek(); a.Key != "" {
		t.Errorf("new request raised an alert: %+v", a)
	}
	arPoll(h)
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Errorf("idle poll after settle started extra Inspect: calls=%d want 2", got)
	}
	h.assertUIOK()
}
