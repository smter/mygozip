// The tests in this file cover the app composition root without a worker:
// command resolution against live capabilities and verified gates, selection
// types, settings/bookmarks persistence and path actions. The success chain
// with the pinned worker (Plan/Submit/Test, prompt credential, unsupported
// writes, batch share) is in real_engine_test.go.
package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/platform"
	"mygozip/internal/settings"
	"mygozip/internal/task"
	"mygozip/internal/taskservice"
)

type fakePlatform struct {
	mu          sync.Mutex
	shareCalls  [][]string
	shareTitles []string
	shareErr    error
	revealCalls []string
	trashCalls  []string
	openCalls   []string
	revealErr   error
	trashErr    error
	openErr     error
}

func (f *fakePlatform) Share(files []platform.ShareFile, title string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	paths := make([]string, len(files))
	for i, file := range files {
		paths[i] = file.Path()
	}
	f.shareCalls = append(f.shareCalls, paths)
	f.shareTitles = append(f.shareTitles, title)
	return f.shareErr
}

func (f *fakePlatform) Reveal(path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revealCalls = append(f.revealCalls, path)
	return f.revealErr
}

func (f *fakePlatform) Trash(path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.trashCalls = append(f.trashCalls, path)
	return f.trashErr
}

func (f *fakePlatform) OpenExternal(path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.openCalls = append(f.openCalls, path)
	return f.openErr
}

func (f *fakePlatform) counts() (share, reveal, trash, open int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.shareCalls), len(f.revealCalls), len(f.trashCalls), len(f.openCalls)
}

type fakeEngine struct {
	caps archive.Capabilities
	run  func(ctx context.Context, plan archive.OperationPlan, opts archive.RunOptions) (archive.RunResult, error)
}

func (f *fakeEngine) Capabilities(context.Context) (archive.Capabilities, error) {
	return copyCapabilities(f.caps), nil
}

func (f *fakeEngine) Inspect(context.Context, archive.ArchiveRef, archive.InspectOptions) (archive.ArchiveListing, error) {
	return archive.ArchiveListing{}, errors.New("fake: inspect is not used")
}

func (f *fakeEngine) Plan(context.Context, archive.Request) (archive.OperationPlan, error) {
	return archive.OperationPlan{}, errors.New("fake: plan is not used")
}

func (f *fakeEngine) Run(ctx context.Context, plan archive.OperationPlan, opts archive.RunOptions) (archive.RunResult, error) {
	if f.run != nil {
		return f.run(ctx, plan, opts)
	}
	return archive.RunResult{Status: archive.RunCompleted}, nil
}

func testCapabilities(t *testing.T, formats ...archive.FormatCapability) archive.Capabilities {
	t.Helper()
	caps := archive.Capabilities{
		SnapshotID: "snap-app-test",
		Build:      archive.BuildInfo{UpstreamTag: "7.0.1935.0", UpstreamCommit: "test", Protocol: 1},
		Formats:    formats,
	}
	if err := caps.Validate(); err != nil {
		t.Fatalf("test capabilities: %v", err)
	}
	return caps
}

func readableZipCaps(t *testing.T) archive.Capabilities {
	return testCapabilities(t, archive.FormatCapability{Format: archive.FormatZip, Read: true})
}

func fsSelection(count int, allFiles, allArchives bool) command.Selection {
	return command.Selection{
		Location:         command.LocationFS,
		Count:            count,
		AllFiles:         allFiles,
		AllArchives:      allArchives,
		ArchiveFormat:    archive.FormatZip,
		SingleFileExists: true,
		SingleFileSize:   10,
	}
}

func archiveSelection() command.Selection {
	return command.Selection{Location: command.LocationArchive, ArchiveFormat: archive.FormatZip}
}

func newService(t *testing.T, engine archive.Engine, plat Platform, opts func(*Options)) *Service {
	t.Helper()
	cfg := Options{Engine: engine, Platform: plat, PlatformName: archive.PlatformMacOS}
	if opts != nil {
		opts(&cfg)
	}
	svc, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

func TestCapabilitiesSnapshotAndCommandCatalogTruth(t *testing.T) {
	plat := &fakePlatform{}
	svc := newService(t, &fakeEngine{caps: readableZipCaps(t)}, plat, nil)
	caps := svc.Capabilities()
	if len(caps.Formats) != 1 || caps.Formats[0].Format != archive.FormatZip || !caps.Formats[0].Read {
		t.Fatalf("Capabilities() = %+v", caps)
	}
	// The returned snapshot is a copy: mutating it never changes the service.
	caps.Formats[0].Read = false
	if again := svc.Capabilities(); !again.Formats[0].Read {
		t.Fatalf("Capabilities() copy was mutated through the returned value")
	}
	entries := command.DefaultRegistry().Entries()
	if len(entries) != 80 {
		t.Fatalf("catalog entries = %d, want 80", len(entries))
	}
	wide := command.Context{
		Selection: command.Selection{
			Location: command.LocationFS, Count: 1, AllFiles: true, AllArchives: true, ArchiveFormat: archive.FormatZip,
			SingleFileExists: true, SingleFileSize: 10,
		},
		Params:  command.Params{Pattern: "*.txt", Type: "archive"},
		Options: command.Options{ListCount: 1, CanGoBack: true, CanGoForward: true, CanGoUp: true, CanGoToRoot: true, HasHistory: true},
	}
	for _, entry := range entries {
		if _, err := svc.ResolveCommand(entry.ID, wide); err != nil {
			t.Fatalf("ResolveCommand(%s): %v", entry.ID, err)
		}
	}
	if _, err := svc.ResolveCommand("not.a.command", wide); !errors.Is(err, command.ErrUnknownCommand) {
		t.Fatalf("unknown command error = %v, want command.ErrUnknownCommand", err)
	}
}

func TestResolveCommandReadsCurrentSelectionTypeAndLiveGates(t *testing.T) {
	plat := &fakePlatform{}
	svc := newService(t, &fakeEngine{caps: readableZipCaps(t)}, plat, nil)
	mustResolve := func(id command.ID, ctx command.Context) command.Invocation {
		t.Helper()
		inv, err := svc.ResolveCommand(id, ctx)
		if err != nil {
			t.Fatalf("ResolveCommand(%s): %v", id, err)
		}
		return inv
	}
	// Read/test commands follow the current selection type.
	if inv := mustResolve(command.IDArchiveTest, command.Context{Selection: fsSelection(1, true, true)}); !inv.Availability.Available {
		t.Fatalf("archive.test on a selected archive = %+v, want available", inv.Availability)
	}
	if inv := mustResolve(command.IDArchiveTest, command.Context{Selection: fsSelection(1, true, false)}); inv.Availability.Available || inv.Availability.Reason != command.ReasonNoArchive {
		t.Fatalf("archive.test on a non-archive selection = %+v, want unavailable(noArchive)", inv.Availability)
	}
	if inv := mustResolve(command.IDArchiveTest, command.Context{Selection: archiveSelection()}); !inv.Availability.Available {
		t.Fatalf("archive.test inside an open archive = %+v, want available", inv.Availability)
	}
	// Writes are disabled without a live write capability and a verified gate.
	if inv := mustResolve(command.IDArchiveCreate7z, command.Context{Selection: fsSelection(1, true, false)}); inv.Availability.Available || inv.Availability.Reason != command.ReasonStageDeferred {
		t.Fatalf("create.7z without a write bridge = %+v, want unavailable(stageDeferred)", inv.Availability)
	}
	if inv := mustResolve(command.IDArchiveExtractSmart, command.Context{Selection: fsSelection(1, true, true)}); inv.Availability.Available || inv.Availability.Reason != command.ReasonStageDeferred {
		t.Fatalf("extract.smart without a write bridge = %+v, want unavailable(stageDeferred)", inv.Availability)
	}
	// App/UI and share gates stay unavailable until the caller passes
	// independently verified gates.
	if inv := mustResolve(command.IDAppSettings, command.Context{}); inv.Availability.Available || inv.Availability.Reason != command.ReasonStageDeferred {
		t.Fatalf("app.settings with zero gates = %+v, want unavailable(stageDeferred)", inv.Availability)
	}
	if inv := mustResolve(command.IDSharePresent, command.Context{}); inv.Availability.Available || inv.Availability.Reason != command.ReasonWrapperUnverified {
		t.Fatalf("share.present with zero gates = %+v, want unavailable(wrapperUnverified)", inv.Availability)
	}
	if inv := mustResolve(command.IDHelpFeatures, command.Context{}); inv.Availability.Available {
		t.Fatalf("help.features with zero gates = %+v, want unavailable", inv.Availability)
	}
}

func TestResolveCommandTaskBookmarkAndShareState(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	engine := &fakeEngine{caps: readableZipCaps(t), run: func(ctx context.Context, _ archive.OperationPlan, _ archive.RunOptions) (archive.RunResult, error) {
		once.Do(func() { close(started) })
		select {
		case <-release:
			return archive.RunResult{Status: archive.RunCompleted}, nil
		case <-ctx.Done():
			return archive.RunResult{Status: archive.RunCancelled}, nil
		}
	}}
	plat := &fakePlatform{}
	svc := newService(t, engine, plat, func(o *Options) {
		o.Gates = archive.StageGates{archive.GateAppUI: true, archive.GatePlatform: true, archive.GateShare: true}
	})
	mustResolve := func(id command.ID, ctx command.Context) command.Invocation {
		t.Helper()
		inv, err := svc.ResolveCommand(id, ctx)
		if err != nil {
			t.Fatalf("ResolveCommand(%s): %v", id, err)
		}
		return inv
	}
	if inv := mustResolve(command.IDAppSettings, command.Context{}); !inv.Availability.Available {
		t.Fatalf("app.settings with GateAppUI = %+v, want available", inv.Availability)
	}
	if inv := mustResolve(command.IDSharePresent, command.Context{}); !inv.Availability.Available {
		t.Fatalf("share.present with GateShare = %+v, want available", inv.Availability)
	}
	if inv := mustResolve(command.IDTaskCancel, command.Context{}); inv.Availability.Available || inv.Availability.Reason != command.ReasonSelection {
		t.Fatalf("task.cancel without a task = %+v, want unavailable(selection)", inv.Availability)
	}
	if inv := mustResolve(command.IDBookmarkOpen, command.Context{Params: command.Params{Slot: 3}}); inv.Availability.Available || inv.Availability.Reason != command.ReasonSelection {
		t.Fatalf("bookmark.open on an empty slot = %+v, want unavailable(selection)", inv.Availability)
	}
	if inv := mustResolve(command.IDBookmarkAddCurrent, command.Context{Selection: command.Selection{Location: command.LocationNone}}); inv.Availability.Available || inv.Availability.Reason != command.ReasonSelection {
		t.Fatalf("bookmark.addCurrent without a location = %+v, want unavailable(selection)", inv.Availability)
	}
	if inv := mustResolve(command.IDBookmarkAddCurrent, command.Context{Selection: fsSelection(1, true, true)}); !inv.Availability.Available {
		t.Fatalf("bookmark.addCurrent with a location = %+v, want available", inv.Availability)
	}

	// Bookmarks persist through the service and unlock bookmark.open.
	root := t.TempDir()
	plan := appTestPlan(t, "slot", root, "slot.7z")
	st := svc.Settings()
	st.Bookmarks[3] = root
	if err := svc.SaveSettings(st); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	if inv := mustResolve(command.IDBookmarkOpen, command.Context{Params: command.Params{Slot: 3}}); !inv.Availability.Available {
		t.Fatalf("bookmark.open on a filled slot = %+v, want available", inv.Availability)
	}

	// A live task unlocks task.cancel and a finished task unlocks clearFinished.
	first, err := svc.Submit(JobIntent{BatchID: "app-tasks", CommandID: command.IDArchiveTest, Plan: plan})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatalf("task did not start")
	}
	if inv := mustResolve(command.IDTaskCancel, command.Context{}); !inv.Availability.Available {
		t.Fatalf("task.cancel with a running task = %+v, want available", inv.Availability)
	}
	if inv := mustResolve(command.IDTaskClearFinished, command.Context{}); inv.Availability.Available {
		t.Fatalf("task.clearFinished before any finished task = %+v, want unavailable", inv.Availability)
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if view := findTask(svc, first.ID); view != nil && view.State.IsTerminal() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("task did not finish")
		}
		time.Sleep(time.Millisecond)
	}
	if inv := mustResolve(command.IDTaskCancel, command.Context{}); inv.Availability.Available || inv.Availability.Reason != command.ReasonSelection {
		t.Fatalf("task.cancel after finish = %+v, want unavailable(selection)", inv.Availability)
	}
	if inv := mustResolve(command.IDTaskClearFinished, command.Context{}); !inv.Availability.Available {
		t.Fatalf("task.clearFinished with a finished task = %+v, want available", inv.Availability)
	}

	// A platform without a share sheet hides share.present regardless of gates.
	linux := newService(t, &fakeEngine{caps: readableZipCaps(t)}, plat, func(o *Options) {
		o.PlatformName = archive.Platform("linux")
		o.Gates = archive.StageGates{archive.GateShare: true}
	})
	inv, err := linux.ResolveCommand(command.IDSharePresent, command.Context{})
	if err != nil {
		t.Fatal(err)
	}
	if inv.Present || inv.Availability.Available || inv.Availability.Reason != command.ReasonPlatform {
		t.Fatalf("share.present on an unsupported platform = present %v %+v", inv.Present, inv.Availability)
	}
}

func TestEffectiveGatesNeedLiveCapabilityAndVerifiedGate(t *testing.T) {
	readOnly := readableZipCaps(t)
	writeCaps := testCapabilities(t, archive.FormatCapability{Format: archive.FormatZip, Read: true, Write: true})
	writeCaps.SupportsSafeExtract = true
	gates := effectiveGates(nil, writeCaps)
	if gates[archive.GateRead] != true {
		t.Fatalf("GateRead = %v, want true from live readable caps", gates[archive.GateRead])
	}
	if gates[archive.GateCreate] || gates[archive.GateNativeExtension] || gates[archive.GateExtractSafe] {
		t.Fatalf("write gates enabled without verified gates: %+v", gates)
	}
	verified := effectiveGates(archive.StageGates{archive.GateCreate: true, archive.GateExtractSafe: true}, writeCaps)
	if !verified[archive.GateCreate] || !verified[archive.GateExtractSafe] {
		t.Fatalf("write gates with live capability and verified gates = %+v", verified)
	}
	noCaps := effectiveGates(archive.StageGates{archive.GateCreate: true, archive.GateExtractSafe: true, archive.GateNativeExtension: true}, readOnly)
	if noCaps[archive.GateCreate] || noCaps[archive.GateExtractSafe] || noCaps[archive.GateNativeExtension] {
		t.Fatalf("verified write gates enabled without live write caps: %+v", noCaps)
	}
	if noCaps[archive.GateRead] != true {
		t.Fatalf("GateRead = %v, want true", noCaps[archive.GateRead])
	}

	// Through the service: create is available only when both hold.
	plat := &fakePlatform{}
	noWrite := newService(t, &fakeEngine{caps: writeCaps}, plat, func(o *Options) { o.Gates = archive.StageGates{archive.GateAppUI: true} })
	inv, err := noWrite.ResolveCommand(command.IDArchiveCreate, command.Context{Selection: fsSelection(1, true, false)})
	if err != nil {
		t.Fatal(err)
	}
	if inv.Availability.Available {
		t.Fatalf("archive.create available without a verified GateCreate: %+v", inv.Availability)
	}
	writeEnabled := newService(t, &fakeEngine{caps: writeCaps}, plat, func(o *Options) { o.Gates = archive.StageGates{archive.GateCreate: true} })
	inv, err = writeEnabled.ResolveCommand(command.IDArchiveCreate, command.Context{Selection: fsSelection(1, true, false)})
	if err != nil {
		t.Fatal(err)
	}
	if !inv.Availability.Available {
		t.Fatalf("archive.create with live write caps and verified GateCreate = %+v, want available", inv.Availability)
	}
}

func TestServiceSettingsBookmarksAndPathActions(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "config", "settings.json")
	store, err := settings.Open(storePath)
	if err != nil {
		t.Fatal(err)
	}
	plat := &fakePlatform{}
	svc := newService(t, &fakeEngine{caps: readableZipCaps(t)}, plat, func(o *Options) { o.Settings = store })
	if got := svc.Settings(); got.Language != settings.LanguageSystem || got.Compression.Format != archive.Format7z {
		t.Fatalf("initial Settings = %+v", got)
	}
	bookmarks := settings.Bookmarks{}
	for i := range bookmarks {
		bookmarks[i] = filepath.Join(dir, "bookmark", string(rune('a'+i)))
	}
	next := svc.Settings()
	next.Language = settings.LanguageChinese
	next.Bookmarks = bookmarks
	next.Window = settings.Window{X: 10, Y: 20, Width: 1024, Height: 700}
	level, err := archive.ExplicitLevel(archive.LevelMaximum)
	if err != nil {
		t.Fatal(err)
	}
	next.Compression = settings.Compression{Format: archive.Format7z, Level: level, Method: archive.CodecLZMA2}
	if err := svc.SaveSettings(next); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	// A copy is returned: mutating it does not change the service.
	read := svc.Settings()
	read.Bookmarks[0] = "/changed"
	if svc.Settings().Bookmarks[0] != bookmarks[0] {
		t.Fatalf("Settings copy was mutated through the returned value")
	}
	bad := svc.Settings()
	bad.Language = settings.Language("fr")
	if err := svc.SaveSettings(bad); !errors.Is(err, settings.ErrInvalid) {
		t.Fatalf("SaveSettings(invalid) error = %v, want settings.ErrInvalid", err)
	}
	if got := svc.Settings(); got.Language != settings.LanguageChinese {
		t.Fatalf("failed save changed language to %q", got.Language)
	}

	// Reopen as a fresh app service: non-password settings and all ten
	// bookmarks survive a restart; no password fields exist anywhere.
	reopened, err := settings.Open(storePath)
	if err != nil {
		t.Fatal(err)
	}
	svc2 := newService(t, &fakeEngine{caps: readableZipCaps(t)}, &fakePlatform{}, func(o *Options) { o.Settings = reopened })
	got := svc2.Settings()
	if got.Language != settings.LanguageChinese || got.Window.Width != 1024 || got.Compression.Format != archive.Format7z {
		t.Fatalf("reopened settings = %+v", got)
	}
	if l, ok := got.Compression.Level.Level(); !ok || l != archive.LevelMaximum {
		t.Fatalf("reopened level = %v/%v, want Maximum 7", l, ok)
	}
	for i := range bookmarks {
		if got.Bookmarks[i] != bookmarks[i] {
			t.Fatalf("reopened bookmark %d = %q, want %q", i, got.Bookmarks[i], bookmarks[i])
		}
	}
	raw, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatal(err)
	}
	lowered := strings.ToLower(string(raw))
	for _, forbidden := range []string{"password", "passwd", "secret", "sfx", "shareafter", "deletesource", "volumes", "encryption", "batchreuse"} {
		if strings.Contains(lowered, forbidden) {
			t.Fatalf("persisted settings JSON contains forbidden field %q: %s", forbidden, raw)
		}
	}

	// Explicit path actions validate at the app boundary before the platform
	// adapter is called; the production adapter is shared with UI.Window.
	item := filepath.Join(dir, "item.txt")
	if err := os.WriteFile(item, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := svc.Reveal("relative/path"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("Reveal(relative) error = %v, want ErrInvalidPath", err)
	}
	if err := svc.Trash("relative/path"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("Trash(relative) error = %v, want ErrInvalidPath", err)
	}
	if err := svc.OpenExternal("relative/path"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("OpenExternal(relative) error = %v, want ErrInvalidPath", err)
	}
	if _, reveal, trash, open := plat.counts(); reveal != 0 || trash != 0 || open != 0 {
		t.Fatalf("invalid paths reached the platform adapter: reveal=%d trash=%d open=%d", reveal, trash, open)
	}
	if err := svc.Reveal(item); err != nil {
		t.Fatalf("Reveal: %v", err)
	}
	if err := svc.Trash(item); err != nil {
		t.Fatalf("Trash: %v", err)
	}
	if err := svc.OpenExternal(item); err != nil {
		t.Fatalf("OpenExternal: %v", err)
	}
	if _, reveal, trash, open := plat.counts(); reveal != 1 || trash != 1 || open != 1 {
		t.Fatalf("platform action calls reveal=%d trash=%d open=%d, want 1/1/1", reveal, trash, open)
	}
	plat.mu.Lock()
	trashCalls := append([]string(nil), plat.trashCalls...)
	plat.mu.Unlock()
	if len(trashCalls) != 1 || trashCalls[0] != item {
		t.Fatalf("trash calls = %v, want [%s]", trashCalls, item)
	}
	// A trash failure leaves the item and is returned, never a permanent delete.
	plat.trashErr = errors.New("recycle bin unavailable")
	if err := svc.Trash(item); err == nil {
		t.Fatalf("Trash failure was swallowed")
	}
	if _, err := os.Stat(item); err != nil {
		t.Fatalf("Trash failure affected the item: %v", err)
	}
}

func findTask(svc *Service, id string) *TaskView {
	for _, view := range svc.Tasks() {
		if view.ID == id {
			copyView := view
			return &copyView
		}
	}
	return nil
}

func appTestPlan(t *testing.T, label, root, name string) archive.OperationPlan {
	t.Helper()
	input := filepath.Join(root, "input-"+label+".txt")
	params := &archive.ResolvedParameters{Level: archive.AutoLevel(), Encryption: archive.Encryption{Mode: archive.EncryptionNone}}
	plan := archive.OperationPlan{
		PlanID:     "plan-" + label,
		SnapshotID: "snap-app-test",
		Build:      archive.BuildInfo{UpstreamTag: "7.0.1935.0", UpstreamCommit: "test", Protocol: 1},
		Operation:  archive.OperationCreate,
		Format:     archive.Format7z,
		Source:     archive.Source{Inputs: []string{input}, Fingerprint: "fp-" + label},
		Target:     archive.Target{Root: root, Name: name},
		Parameters: params,
		Overwrite:  archive.OverwriteAsk,
	}
	if err := plan.Validate(); err != nil {
		t.Fatalf("bad app test plan: %v", err)
	}
	return plan
}

func TestDefaultPlatformShareWindowUnavailableUntilInjected(t *testing.T) {
	dir := t.TempDir()
	artifact := filepath.Join(dir, "out.7z")
	if err := os.WriteFile(artifact, []byte("artifact"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Platform nil uses platform.NewSystem(): no window is constructed by the
	// app core, so sharing fails with a real availability error and no fake
	// success; SetWindow(nil) keeps it unavailable.
	svc, err := New(context.Background(), Options{Engine: &fakeEngine{caps: readableZipCaps(t)}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = svc.Close() }()
	svc.SetWindow(nil)
	if err := svc.Share([]string{artifact}, "MyGoZip"); !errors.Is(err, ErrWindowUnavailable) {
		t.Fatalf("Share without a window error = %v, want ErrWindowUnavailable", err)
	}
	if got := ReasonOf(svc.Share([]string{artifact}, "")); got != command.ReasonShareUnavailable {
		t.Fatalf("ReasonOf(Share) = %q, want %q", got, command.ReasonShareUnavailable)
	}
	if _, err := os.Stat(artifact); err != nil {
		t.Fatalf("share without a window removed the artifact: %v", err)
	}
}

func TestSubmitRejectsForeignPlanAndInvalidArguments(t *testing.T) {
	root := t.TempDir()
	engine := &fakeEngine{caps: readableZipCaps(t)}
	svc := newService(t, engine, &fakePlatform{}, nil)
	plan := appTestPlan(t, "foreign", root, "foreign.7z")
	foreign := plan
	foreign.SnapshotID = "other-snapshot"
	if _, err := svc.Submit(JobIntent{BatchID: "b", CommandID: command.IDArchiveCreate7z, Plan: foreign}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("foreign snapshot plan error = %v, want ErrInvalidIntent", err)
	}
	foreignBuild := plan
	foreignBuild.Build.UpstreamCommit = "other"
	if _, err := svc.Submit(JobIntent{BatchID: "b", CommandID: command.IDArchiveCreate7z, Plan: foreignBuild}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("foreign build plan error = %v, want ErrInvalidIntent", err)
	}
	bad := plan
	bad.PlanID = ""
	if _, err := svc.Submit(JobIntent{BatchID: "b", CommandID: command.IDArchiveCreate7z, Plan: bad}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("invalid plan error = %v, want ErrInvalidIntent", err)
	}
	cred := NewBatchCredential([]byte("x"))
	defer cred.Destroy()
	if _, err := svc.Submit(JobIntent{BatchID: "b", CommandID: command.IDArchiveCreate7z, Plan: plan}, SubmitOptions{Credential: cred}, SubmitOptions{Credential: cred}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("two options error = %v, want ErrInvalidIntent", err)
	}
	if _, err := svc.Plan(context.Background(), archive.Request{}, cred, cred); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("Plan two credentials error = %v, want ErrInvalidIntent", err)
	}
	if _, err := svc.SubmitBatch([]JobIntent{
		{BatchID: "b", CommandID: command.IDArchiveCreate7z, Plan: plan},
		{BatchID: "b", CommandID: command.IDArchiveCreate7z, Plan: foreignBuild},
	}); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("SubmitBatch with a foreign plan error = %v, want ErrInvalidIntent", err)
	}
	if views := svc.Tasks(); len(views) != 0 {
		t.Fatalf("rejected SubmitBatch created tasks: %+v", views)
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := svc.Submit(JobIntent{BatchID: "b", CommandID: command.IDArchiveCreate7z, Plan: plan}); !errors.Is(err, ErrClosed) {
		t.Fatalf("Submit after Close error = %v, want ErrClosed", err)
	}
	if err := svc.Share([]string{"/tmp/x"}, ""); !errors.Is(err, ErrClosed) {
		t.Fatalf("Share after Close error = %v, want ErrClosed", err)
	}
}

// The app must not invent a parallel task model or copy the command catalog;
// these aliases keep the UI-facing shapes identical to the service shapes.
var (
	_ taskservice.JobIntent = JobIntent{}
	_ taskservice.TaskView  = TaskView{}
	_ taskservice.TaskEvent = TaskEvent{}
	_ *enginehost.Error     = (*enginehost.Error)(nil)
	_ task.TaskState        = task.Queued
)
