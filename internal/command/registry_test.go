package command_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"mygozip/internal/archive"
	"mygozip/internal/command"
)

func cmdGates() archive.StageGates {
	gates := archive.StageGates{}
	for _, gate := range []archive.Gate{
		archive.GateRead, archive.GateExtractSafe, archive.GateCreate, archive.GateNativeExtension,
		archive.GateHash, archive.GateShare, archive.GateSplit, archive.GateSFX, archive.GateSplitShare,
		archive.GateSFXShare, archive.GateModify, archive.GateFileOps, archive.GateAppUI,
		archive.GateBenchmark, archive.GatePlatform, archive.GateVersionControl,
	} {
		gates[gate] = true
	}
	return gates
}

func cmdRuntime() archive.RuntimeSnapshot {
	update := map[string]bool{"7z": true, "zip": true, "gzip": true, "bzip2": true, "xz": true, "tar": true, "wim": true, "zstd": true}
	formats := make([]archive.RuntimeFormat, 0)
	for _, name := range []string{"7z", "zip", "gzip", "bzip2", "xz", "tar", "wim", "Rar", "Rar5", "Cab", "zstd"} {
		formats = append(formats, archive.RuntimeFormat{Name: name, CanExtract: true, CanUpdate: update[name], External: true})
	}
	codecs := make([]archive.RuntimeCodec, 0)
	for _, name := range []string{"LZMA2", "LZMA", "PPMD", "BZip2", "Deflate", "Deflate64", "Copy", "ZSTD"} {
		codecs = append(codecs, archive.RuntimeCodec{Name: name, NumStreams: 1, CanEncode: true, CanDecode: true})
	}
	return archive.RuntimeSnapshot{Formats: formats, Codecs: codecs, Hashers: []archive.RuntimeHasher{{Name: "CRC32", DigestSize: 4}, {Name: "SHA256", DigestSize: 32}}}
}

func cmdCapsWith(t *testing.T, gates archive.StageGates) *archive.Capabilities {
	t.Helper()
	caps, err := archive.ProjectCapabilities(archive.ProjectInput{
		SnapshotID: "cmd-snap-1",
		Build:      archive.BuildInfo{UpstreamTag: "7.0.1935.0", UpstreamCommit: "b41904d1c7d5ea8401af91b107f8f6c9411d3df5", Patch: "cmd-test", Protocol: 1},
		Platform:   archive.PlatformMacOS,
		Runtime:    cmdRuntime(),
		Gates:      gates,
	})
	if err != nil {
		t.Fatalf("project capabilities: %v", err)
	}
	return &caps
}

func cmdCaps(t *testing.T) *archive.Capabilities { return cmdCapsWith(t, cmdGates()) }

func cmdFS(count int) command.Selection {
	return command.Selection{Location: command.LocationFS, Count: count, AllFiles: true}
}

func cmdFSArchives(count int, format archive.Format) command.Selection {
	return command.Selection{Location: command.LocationFS, Count: count, AllFiles: true, AllArchives: true, ArchiveFormat: format}
}

func cmdArchiveView(format archive.Format, count int) command.Selection {
	return command.Selection{Location: command.LocationArchive, Count: count, ArchiveFormat: format}
}

func cmdResolve(t *testing.T, id command.ID, ctx command.Context) command.Invocation {
	t.Helper()
	invocation, err := command.DefaultRegistry().Resolve(id, ctx)
	if err != nil {
		t.Fatalf("resolve %s: %v", id, err)
	}
	return invocation
}

func cmdResolveErr(t *testing.T, id command.ID, ctx command.Context) error {
	t.Helper()
	_, err := command.DefaultRegistry().Resolve(id, ctx)
	if err == nil {
		t.Fatalf("resolve %s succeeded, want error", id)
	}
	return err
}

func cmdWantAvailable(t *testing.T, inv command.Invocation) {
	t.Helper()
	if !inv.Present {
		t.Fatalf("%s: Present=false, want true (%+v)", inv.ID, inv.Availability)
	}
	if !inv.Availability.Available {
		t.Fatalf("%s: unavailable reason=%s stage=%s, want available", inv.ID, inv.Availability.Reason, inv.Availability.Stage)
	}
	if inv.Availability.Reason != "" {
		t.Errorf("%s: available with reason %q", inv.ID, inv.Availability.Reason)
	}
}

func cmdWantUnavailable(t *testing.T, inv command.Invocation, reason command.Reason, stage archive.Stage) {
	t.Helper()
	if !inv.Present {
		t.Fatalf("%s: Present=false, want true (%+v)", inv.ID, inv.Availability)
	}
	if inv.Availability.Available {
		t.Fatalf("%s: available, want unavailable(%s)", inv.ID, reason)
	}
	if inv.Availability.Reason != reason {
		t.Errorf("%s: reason = %q, want %q", inv.ID, inv.Availability.Reason, reason)
	}
	if stage != "" && inv.Availability.Stage != stage {
		t.Errorf("%s: stage = %q, want %q", inv.ID, inv.Availability.Stage, stage)
	}
}

func cmdExpectedIDs() []string {
	return []string{
		"archive.open", "archive.openWith", "archive.test", "archive.extract", "archive.extract.here",
		"archive.extract.smart", "archive.extract.to", "archive.create", "archive.create.7z",
		"archive.create.zip", "archive.create.andShare", "archive.create.7z.andShare",
		"archive.create.zip.andShare", "archive.hash.crc32", "archive.hash.crc64", "archive.hash.sha1",
		"archive.hash.sha256", "archive.hash.all", "archive.hash.sha256ToFile", "archive.test.checksum",
		"archive.info", "archive.modify.add", "archive.modify.delete", "archive.modify.rename",
		"archive.modify.copy", "archive.modify.move", "archive.modify.comment",
		"file.open", "file.openInside", "file.openOutside", "file.view", "file.edit", "file.rename",
		"file.copyTo", "file.moveTo", "file.delete", "file.deletePermanent", "file.split", "file.combine",
		"file.properties", "file.comment", "file.diff", "file.createFolder", "file.createFile", "file.link",
		"file.alternateStreams", "file.versionControl.edit", "file.versionControl.commit",
		"file.versionControl.revert", "file.versionControl.diff",
		"app.settings", "app.about", "app.exit", "app.exportDiagnostics", "app.checkForUpdates",
		"app.benchmark", "help.features", "task.cancel", "task.cancelAll", "task.revealOutput",
		"task.clearFinished", "share.present",
		"bookmark.addCurrent", "bookmark.open", "edit.selectAll", "edit.deselectAll", "edit.invert",
		"edit.selectPattern", "edit.selectByType", "view.flat", "view.dualPane", "view.sort",
		"view.refresh", "view.mode", "view.autoRefresh", "go.back", "go.forward", "go.up",
		"go.history", "go.openRoot",
	}
}

func TestRegistryCompleteness(t *testing.T) {
	registry := command.DefaultRegistry()
	expected := cmdExpectedIDs()
	if len(expected) != 80 {
		t.Fatalf("expected ID table = %d, want 80", len(expected))
	}
	entries := registry.Entries()
	if len(entries) != len(expected) {
		t.Fatalf("registry entries = %d, want %d", len(entries), len(expected))
	}
	seen := map[command.ID]bool{}
	for _, entry := range entries {
		if seen[entry.ID] {
			t.Errorf("duplicate command id %q", entry.ID)
		}
		seen[entry.ID] = true
		if !entry.Stage.Valid() {
			t.Errorf("%s: invalid stage %q", entry.ID, entry.Stage)
		}
		if entry.Owner == "" || entry.Kind == "" {
			t.Errorf("%s: missing owner or kind", entry.ID)
		}
		if len(entry.Gates) == 0 {
			t.Errorf("%s: no gate; every command must be gated or explicitly UI-local", entry.ID)
		}
		lower := strings.ToLower(string(entry.ID))
		if strings.Contains(lower, "email") || strings.Contains(lower, "mapi") || strings.Contains(lower, "smtp") {
			t.Errorf("%s: email/MAPI command must not exist", entry.ID)
		}
		if strings.Contains(lower, "default") || strings.Contains(lower, "associate") {
			t.Errorf("%s: must not claim or set default associations", entry.ID)
		}
		if entry.ID == command.IDSharePresent {
			if entry.Menu || entry.Kind != command.KindFollowUp {
				t.Errorf("share.present must be a follow-up, not a menu command: %+v", entry)
			}
		} else if !entry.Menu {
			t.Errorf("%s: non-follow-up entry marked Menu=false", entry.ID)
		}
		ctx := command.Context{}
		if entry.ID == command.IDEditSelectPattern {
			ctx.Params.Pattern = "*"
		}
		if _, err := registry.Resolve(entry.ID, ctx); err != nil {
			t.Errorf("%s: resolve with empty context returned error: %v", entry.ID, err)
		}
	}
	for _, id := range expected {
		if !seen[command.ID(id)] {
			t.Errorf("missing command id %q", id)
		}
	}
	for _, id := range []command.ID{command.IDBookmarkAddCurrent, command.IDEditSelectPattern, command.IDViewDualPane,
		command.IDViewAutoRefresh, command.IDGoOpenRoot, command.IDAppBenchmark, command.IDSharePresent,
		command.IDFileVersionControlEdit, command.IDFileAlternateStreams, command.IDHelpFeatures} {
		if !seen[id] {
			t.Errorf("required command id %q missing", id)
		}
	}
	if _, ok := registry.Entry(command.IDFileVersionControlEdit); !ok {
		t.Error("versionControl.edit entry missing")
	}
}

func TestFollowUpDeclarations(t *testing.T) {
	for _, id := range []command.ID{command.IDArchiveCreateAndShare, command.IDArchiveCreate7zAndShare, command.IDArchiveCreateZipAndShare} {
		invocation := cmdResolve(t, id, command.Context{Platform: archive.PlatformMacOS, Gates: cmdGates(), Capabilities: cmdCaps(t), Selection: cmdFS(2)})
		cmdWantAvailable(t, invocation)
		if len(invocation.FollowUps) != 1 {
			t.Fatalf("%s follow-ups = %+v, want one share.present", id, invocation.FollowUps)
		}
		followUp := invocation.FollowUps[0]
		if followUp.Kind != command.FollowUpSharePresent || followUp.Optional || !followUp.AllArtifactsOnFullSuccess {
			t.Fatalf("%s share follow-up = %+v", id, followUp)
		}
		if len(followUp.Files) != 0 {
			t.Errorf("%s static follow-up must not carry files yet: %v", id, followUp.Files)
		}
	}
	for _, id := range []command.ID{command.IDArchiveCreate, command.IDArchiveCreate7z, command.IDArchiveCreateZip} {
		invocation := cmdResolve(t, id, command.Context{Platform: archive.PlatformMacOS, Gates: cmdGates(), Capabilities: cmdCaps(t), Selection: cmdFS(1)})
		if len(invocation.FollowUps) != 0 {
			t.Errorf("%s must not auto-share: %+v", id, invocation.FollowUps)
		}
	}
	for _, id := range []command.ID{command.IDArchiveExtract, command.IDArchiveExtractHere, command.IDArchiveExtractSmart, command.IDArchiveExtractTo} {
		invocation := cmdResolve(t, id, command.Context{Platform: archive.PlatformMacOS, Gates: cmdGates(), Capabilities: cmdCaps(t), Selection: cmdArchiveView(archive.Format7z, 1)})
		cmdWantAvailable(t, invocation)
		if len(invocation.FollowUps) != 2 {
			t.Fatalf("%s follow-ups = %+v, want optional reveal/openFolder", id, invocation.FollowUps)
		}
		for _, followUp := range invocation.FollowUps {
			if !followUp.Optional {
				t.Errorf("%s follow-up %+v must be optional", id, followUp)
			}
			if followUp.Kind != command.FollowUpReveal && followUp.Kind != command.FollowUpOpenFolder {
				t.Errorf("%s unexpected follow-up %+v", id, followUp)
			}
		}
	}
	share := cmdResolve(t, command.IDSharePresent, command.Context{Platform: archive.PlatformMacOS, Gates: cmdGates()})
	cmdWantAvailable(t, share)
	if len(share.FollowUps) != 0 {
		t.Errorf("share.present follow-ups = %+v, want none", share.FollowUps)
	}
	all := command.NewShareFollowUp([]string{"/tmp/a.7z.001", "/tmp/a.7z.002"})
	if all.Kind != command.FollowUpSharePresent || !reflect.DeepEqual(all.Files, []string{"/tmp/a.7z.001", "/tmp/a.7z.002"}) || !all.AllArtifactsOnFullSuccess {
		t.Fatalf("share follow-up with volume set = %+v", all)
	}
	for _, followUp := range []command.FollowUp{all} {
		if followUp.Kind == command.FollowUpKind("email") || followUp.Kind == command.FollowUpKind("mapi") {
			t.Errorf("email follow-up kind must not exist: %+v", followUp)
		}
	}
}

func TestUnknownCommandAndInvalidParams(t *testing.T) {
	if _, err := command.DefaultRegistry().Resolve("archive.nope", command.Context{}); !errors.Is(err, command.ErrUnknownCommand) {
		t.Errorf("unknown command error = %v, want ErrUnknownCommand", err)
	}
	invalid := []struct {
		id     command.ID
		params command.Params
	}{
		{command.IDBookmarkAddCurrent, command.Params{Slot: -1}},
		{command.IDBookmarkOpen, command.Params{Slot: 10}},
		{command.IDArchiveOpenWith, command.Params{OpenType: "rar5"}},
		{command.IDFileOpenInside, command.Params{OpenType: "#:e"}},
		{command.IDEditSelectPattern, command.Params{Pattern: ""}},
		{command.IDEditSelectPattern, command.Params{Pattern: "*.txt", SelectMode: "toggle"}},
		{command.IDEditSelectByType, command.Params{Type: "file", SelectMode: "all"}},
		{command.IDViewSort, command.Params{SortField: "color"}},
		{command.IDViewSort, command.Params{SortDirection: "sideways"}},
		{command.IDViewMode, command.Params{ViewMode: "mosaic"}},
		{command.IDArchiveModifyAdd, command.Params{UpdateMode: "replaceAll"}},
	}
	for _, tc := range invalid {
		if err := cmdResolveErr(t, tc.id, command.Context{Params: tc.params}); !errors.Is(err, command.ErrInvalidParams) {
			t.Errorf("%s params %+v error = %v, want ErrInvalidParams", tc.id, tc.params, err)
		}
	}
	base := command.Context{Platform: archive.PlatformMacOS, Gates: cmdGates(), Capabilities: cmdCaps(t), Selection: cmdFS(1), Options: command.Options{ListCount: 3}}
	base.Params = command.Params{Slot: 9}
	cmdWantAvailable(t, cmdResolve(t, command.IDBookmarkAddCurrent, base))
	for _, params := range []command.Params{{Pattern: "*.txt"}, {Pattern: "*.txt", SelectMode: "deselect"}} {
		ctx := base
		ctx.Params = params
		inv := cmdResolve(t, command.IDEditSelectPattern, ctx)
		cmdWantAvailable(t, inv)
		if inv.Params.SelectMode == "" {
			t.Errorf("select mode was not normalized: %+v", inv.Params)
		}
	}
	ctx := base
	ctx.Params = command.Params{}
	inv := cmdResolve(t, command.IDViewSort, ctx)
	if inv.Params.SortField != "name" || inv.Params.SortDirection != "asc" {
		t.Errorf("default sort params = %+v", inv.Params)
	}
	inv = cmdResolve(t, command.IDViewMode, ctx)
	if inv.Params.ViewMode != "details" {
		t.Errorf("default view mode = %q", inv.Params.ViewMode)
	}
	inv = cmdResolve(t, command.IDArchiveModifyAdd, command.Context{Platform: archive.PlatformMacOS, Gates: cmdGates(), Capabilities: cmdCaps(t), Selection: cmdArchiveView(archive.Format7z, 0)})
	if inv.Params.UpdateMode != archive.UpdateAddAndReplace {
		t.Errorf("default update mode = %q", inv.Params.UpdateMode)
	}
}

func TestEngineAndStageGating(t *testing.T) {
	noEngine := command.Context{Platform: archive.PlatformMacOS, Gates: cmdGates(), Selection: cmdArchiveView(archive.Format7z, 1)}
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveOpen, noEngine), command.ReasonEngineUnavailable, archive.StageP1)
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveExtract, noEngine), command.ReasonEngineUnavailable, archive.StageP1)
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveCreate, command.Context{Platform: archive.PlatformMacOS, Gates: cmdGates(), Selection: cmdFS(1)}), command.ReasonEngineUnavailable, archive.StageP2)
	cmdWantUnavailable(t, cmdResolve(t, command.IDAppBenchmark, noEngine), command.ReasonEngineUnavailable, archive.StageP3)
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveModifyDelete, noEngine), command.ReasonEngineUnavailable, archive.StageP3)
	emptyGates := command.Context{Platform: archive.PlatformMacOS, Capabilities: cmdCaps(t), Selection: cmdArchiveView(archive.Format7z, 1)}
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveOpen, emptyGates), command.ReasonStageDeferred, archive.StageP1)
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveTest, emptyGates), command.ReasonStageDeferred, archive.StageP1)
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveExtract, emptyGates), command.ReasonStageDeferred, archive.StageP1)
	cmdWantUnavailable(t, cmdResolve(t, command.IDAppSettings, command.Context{}), command.ReasonStageDeferred, archive.StageP3)
	cmdWantUnavailable(t, cmdResolve(t, command.IDViewDualPane, command.Context{}), command.ReasonStageDeferred, archive.StageP3)
	cmdWantUnavailable(t, cmdResolve(t, command.IDHelpFeatures, command.Context{}), command.ReasonStageDeferred, archive.StageP3)
	cmdWantAvailable(t, cmdResolve(t, command.IDHelpFeatures, command.Context{Gates: archive.StageGates{archive.GateAppUI: true}}))
	cmdWantAvailable(t, cmdResolve(t, command.IDAppExit, command.Context{Gates: archive.StageGates{archive.GateAppUI: true}}))
	readOnlyGates := archive.StageGates{archive.GateRead: true, archive.GateCreate: true}
	readOnlyCaps := cmdCapsWith(t, readOnlyGates)
	ctx := command.Context{Platform: archive.PlatformMacOS, Gates: readOnlyGates, Capabilities: readOnlyCaps, Selection: cmdArchiveView(archive.Format7z, 1)}
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveExtract, ctx), command.ReasonStageDeferred, archive.StageP1)
	cmdWantAvailable(t, cmdResolve(t, command.IDArchiveTest, ctx))
	cmdWantAvailable(t, cmdResolve(t, command.IDArchiveOpen, ctx))
}

func TestArchiveOpenExtractAndRar(t *testing.T) {
	caps := cmdCaps(t)
	allGates := cmdGates()
	rarView := command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: caps, Selection: cmdArchiveView(archive.FormatRar, 1)}
	inv := cmdResolve(t, command.IDArchiveExtract, rarView)
	cmdWantAvailable(t, inv)
	if inv.Operation != archive.OperationExtract || inv.Request == nil || inv.Request.Layout != archive.ExtractSmart {
		t.Fatalf("extract request = %+v, op=%q", inv.Request, inv.Operation)
	}
	if inv.Request.TargetDir != "" || inv.Request.Format != "" {
		t.Errorf("command template must not resolve target/format: %+v", inv.Request)
	}
	cmdWantAvailable(t, cmdResolve(t, command.IDArchiveTest, rarView))
	cmdWantAvailable(t, cmdResolve(t, command.IDArchiveInfo, rarView))
	for _, id := range []command.ID{command.IDArchiveExtractHere, command.IDArchiveExtractSmart, command.IDArchiveExtractTo} {
		inv := cmdResolve(t, id, rarView)
		cmdWantAvailable(t, inv)
		wantLayout := archive.ExtractHere
		if id == command.IDArchiveExtractSmart {
			wantLayout = archive.ExtractSmart
		} else if id == command.IDArchiveExtractTo {
			wantLayout = archive.ExtractTo
		}
		if inv.Request == nil || inv.Request.Layout != wantLayout {
			t.Errorf("%s layout = %+v, want %q", id, inv.Request, wantLayout)
		}
	}
	// extract.here is single-archive only; smart/to handle a batch independently.
	multi := command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: caps, Selection: cmdFSArchives(2, archive.Format7z)}
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveExtractHere, multi), command.ReasonSelection, archive.StageP1)
	cmdWantAvailable(t, cmdResolve(t, command.IDArchiveExtractSmart, multi))
	cmdWantAvailable(t, cmdResolve(t, command.IDArchiveExtractTo, multi))
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveExtract, command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: caps, Selection: cmdFS(1)}), command.ReasonNoArchive, archive.StageP1)
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveTest, command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: caps, Selection: command.Selection{}}), command.ReasonNoArchive, archive.StageP1)
	noExtractSafe := command.Context{Platform: archive.PlatformMacOS, Gates: archive.StageGates{archive.GateRead: true}, Capabilities: cmdCapsWith(t, archive.StageGates{archive.GateRead: true}), Selection: cmdArchiveView(archive.Format7z, 1)}
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveExtract, noExtractSafe), command.ReasonStageDeferred, archive.StageP1)
	cmdWantAvailable(t, cmdResolve(t, command.IDArchiveTest, noExtractSafe))
	// A format missing from the compiled runtime is codecNotPorted, never available.
	missingCaps, err := archive.ProjectCapabilities(archive.ProjectInput{
		SnapshotID: "cmd-missing", Build: archive.BuildInfo{UpstreamTag: "7.0.1935.0", UpstreamCommit: "b41904d1c7d5ea8401af91b107f8f6c9411d3df5", Protocol: 1},
		Platform: archive.PlatformMacOS, Runtime: archive.RuntimeSnapshot{}, Gates: allGates,
	})
	if err != nil {
		t.Fatal(err)
	}
	missing := command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: &missingCaps, Selection: cmdArchiveView(archive.FormatRar, 1)}
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveTest, missing), command.ReasonCodecNotPorted, archive.StageP1)
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveOpen, missing), command.ReasonCodecNotPorted, archive.StageP1)
	// An archive file selected on the filesystem resolves the same extract intent as an open archive view.
	fsArchive := command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: caps, Selection: cmdFSArchives(1, archive.FormatRar)}
	inv = cmdResolve(t, command.IDArchiveExtract, fsArchive)
	cmdWantAvailable(t, inv)
	if inv.Request == nil || inv.Request.Layout != archive.ExtractSmart {
		t.Fatalf("filesystem archive extract request = %+v", inv.Request)
	}
}

func TestArchiveOpenWithTypes(t *testing.T) {
	base := command.Context{Platform: archive.PlatformMacOS, Gates: cmdGates(), Capabilities: cmdCaps(t), Selection: cmdFSArchives(1, archive.Format7z)}
	for _, openType := range []string{"", "7z", "zip", "cab", "rar"} {
		ctx := base
		ctx.Params.OpenType = openType
		inv := cmdResolve(t, command.IDArchiveOpenWith, ctx)
		cmdWantAvailable(t, inv)
		if openType == "" {
			if inv.Request != nil {
				t.Errorf("auto openWith request = %+v, want nil hint", inv.Request)
			}
		} else if inv.Request == nil || inv.Request.FormatHint != archive.Format(openType) {
			t.Errorf("openWith %s request = %+v", openType, inv.Request)
		}
		if inv.Params.OpenType != openType {
			t.Errorf("openWith params = %+v", inv.Params)
		}
	}
	for _, openType := range []string{"*", "#", "#:e"} {
		ctx := base
		ctx.Params.OpenType = openType
		inv := cmdResolve(t, command.IDArchiveOpenWith, ctx)
		cmdWantUnavailable(t, inv, command.ReasonStageDeferred, archive.StageP1)
	}
	noSelection := base
	noSelection.Selection = command.Selection{}
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveOpenWith, noSelection), command.ReasonNoArchive, archive.StageP1)
	multi := base
	multi.Selection = cmdFSArchives(2, archive.Format7z)
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveOpenWith, multi), command.ReasonSelection, archive.StageP1)
	archiveView := base
	archiveView.Selection = cmdArchiveView(archive.Format7z, 1)
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveOpenWith, archiveView), command.ReasonSelection, archive.StageP1)
}

func TestCreateAndShareGating(t *testing.T) {
	allGates := cmdGates()
	caps := cmdCaps(t)
	base := command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: caps, Selection: cmdFS(2)}
	inv := cmdResolve(t, command.IDArchiveCreate, base)
	cmdWantAvailable(t, inv)
	if inv.Operation != archive.OperationCreate || inv.Request == nil || inv.Request.Format != "" {
		t.Fatalf("create dialog request = %+v, op=%q", inv.Request, inv.Operation)
	}
	inv = cmdResolve(t, command.IDArchiveCreate7z, base)
	if inv.Request == nil || inv.Request.Format != archive.Format7z {
		t.Fatalf("create.7z request = %+v", inv.Request)
	}
	inv = cmdResolve(t, command.IDArchiveCreateZip, base)
	if inv.Request == nil || inv.Request.Format != archive.FormatZip {
		t.Fatalf("create.zip request = %+v", inv.Request)
	}
	inv = cmdResolve(t, command.IDArchiveCreate7zAndShare, base)
	if inv.Request == nil || inv.Request.Format != archive.Format7z || len(inv.FollowUps) != 1 {
		t.Fatalf("create.7z.andShare = request %+v follow-ups %+v", inv.Request, inv.FollowUps)
	}
	archiveView := base
	archiveView.Selection = cmdArchiveView(archive.Format7z, 2)
	for _, id := range []command.ID{command.IDArchiveCreate, command.IDArchiveCreate7z, command.IDArchiveCreateZip, command.IDArchiveCreateAndShare, command.IDArchiveCreate7zAndShare, command.IDArchiveCreateZipAndShare} {
		cmdWantUnavailable(t, cmdResolve(t, id, archiveView), command.ReasonSelection, archive.StageP2)
	}
	noSelection := base
	noSelection.Selection = cmdFS(0)
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveCreate, noSelection), command.ReasonSelection, archive.StageP2)
	noShareGate := base
	noShareGate.Gates = archive.StageGates{archive.GateRead: true, archive.GateCreate: true}
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveCreateAndShare, noShareGate), command.ReasonWrapperUnverified, archive.StageP2)
	cmdWantAvailable(t, cmdResolve(t, command.IDArchiveCreate, noShareGate))
	linux := base
	linux.Platform = archive.Platform("linux")
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveCreateAndShare, linux), command.ReasonPlatform, archive.StageP2)
	// Volumes + share and SFX + share are gated wrappers, not permanent E_NOTIMPL.
	volumes := base
	volumes.Options.HasVolumes = true
	noSplitShare := archive.StageGates{}
	for gate, ok := range allGates {
		if gate != archive.GateSplitShare {
			noSplitShare[gate] = ok
		}
	}
	volumesNoGate := volumes
	volumesNoGate.Gates = noSplitShare
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveCreate7zAndShare, volumesNoGate), command.ReasonWrapperUnverified, archive.StageP2)
	inv = cmdResolve(t, command.IDArchiveCreate7zAndShare, volumes)
	cmdWantAvailable(t, inv)
	if len(inv.FollowUps) != 1 || !inv.FollowUps[0].AllArtifactsOnFullSuccess {
		t.Errorf("split share follow-up must carry all successful volumes: %+v", inv.FollowUps)
	}
	splitOff := archive.StageGates{}
	for gate, ok := range allGates {
		if gate != archive.GateSplit && gate != archive.GateSplitShare {
			splitOff[gate] = ok
		}
	}
	volumesSplitOff := volumes
	volumesSplitOff.Gates = splitOff
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveCreate7zAndShare, volumesSplitOff), command.ReasonStageDeferred, archive.StageP2)
	sfx := base
	sfx.Options.HasSFX = true
	sfxOff := archive.StageGates{}
	for gate, ok := range allGates {
		if gate != archive.GateSFX && gate != archive.GateSFXShare {
			sfxOff[gate] = ok
		}
	}
	sfxNoGate := sfx
	sfxNoGate.Gates = sfxOff
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveCreate7zAndShare, sfxNoGate), command.ReasonSFXUnverified, archive.StageP2)
	sfxNoShareGate := archive.StageGates{}
	for gate, ok := range allGates {
		if gate != archive.GateSFXShare {
			sfxNoShareGate[gate] = ok
		}
	}
	sfxOnlyGate := sfx
	sfxOnlyGate.Gates = sfxNoShareGate
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveCreate7zAndShare, sfxOnlyGate), command.ReasonWrapperUnverified, archive.StageP2)
	cmdWantAvailable(t, cmdResolve(t, command.IDArchiveCreate7zAndShare, sfx))
	// A live snapshot without writable formats is codecNotPorted even when gates pass.
	readOnlyCaps := cmdCapsWith(t, archive.StageGates{archive.GateRead: true})
	noWritable := base
	noWritable.Capabilities = readOnlyCaps
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveCreate7z, noWritable), command.ReasonCodecNotPorted, archive.StageP2)
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveCreate, noWritable), command.ReasonCodecNotPorted, archive.StageP2)
	// share.present availability follows platform and the share gate.
	shareCtx := command.Context{Platform: archive.PlatformMacOS, Gates: allGates}
	cmdWantAvailable(t, cmdResolve(t, command.IDSharePresent, shareCtx))
	shareNoGate := command.Context{Platform: archive.PlatformMacOS}
	cmdWantUnavailable(t, cmdResolve(t, command.IDSharePresent, shareNoGate), command.ReasonWrapperUnverified, archive.StageP2)
	shareLinux := command.Context{Platform: archive.Platform("linux"), Gates: allGates}
	shareInv := cmdResolve(t, command.IDSharePresent, shareLinux)
	if shareInv.Present || shareInv.Availability.Reason != command.ReasonPlatform {
		t.Errorf("share.present on linux = %+v", shareInv)
	}
}

func TestModifyAndRarReadOnly(t *testing.T) {
	allGates := cmdGates()
	caps := cmdCaps(t)
	seven := command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: caps, Selection: cmdArchiveView(archive.Format7z, 2)}
	inv := cmdResolve(t, command.IDArchiveModifyAdd, seven)
	cmdWantAvailable(t, inv)
	if inv.Operation != archive.OperationModify || inv.Request == nil || inv.Params.UpdateMode != archive.UpdateAddAndReplace {
		t.Fatalf("modify.add = %+v params=%+v", inv, inv.Params)
	}
	if inv.Request.Update == nil || inv.Request.Update.Mode != archive.UpdateAddAndReplace {
		t.Fatalf("modify.add request update = %+v, want mode %q", inv.Request.Update, archive.UpdateAddAndReplace)
	}
	ctx := seven
	ctx.Params.UpdateMode = archive.UpdateSynchronize
	inv = cmdResolve(t, command.IDArchiveModifyAdd, ctx)
	cmdWantAvailable(t, inv)
	if inv.Params.UpdateMode != archive.UpdateSynchronize {
		t.Errorf("update mode = %q", inv.Params.UpdateMode)
	}
	if inv.Request == nil || inv.Request.Update == nil || inv.Request.Update.Mode != archive.UpdateSynchronize {
		t.Fatalf("modify.add synchronize request update = %+v, want mode %q", inv.Request, archive.UpdateSynchronize)
	}
	emptyView := command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: caps, Selection: cmdArchiveView(archive.Format7z, 0)}
	cmdWantAvailable(t, cmdResolve(t, command.IDArchiveModifyAdd, emptyView))
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveModifyDelete, emptyView), command.ReasonSelection, archive.StageP3)
	cmdWantAvailable(t, cmdResolve(t, command.IDArchiveModifyDelete, seven))
	rar := command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: caps, Selection: cmdArchiveView(archive.FormatRar, 1)}
	for _, id := range []command.ID{command.IDArchiveModifyAdd, command.IDArchiveModifyDelete, command.IDArchiveModifyRename, command.IDArchiveModifyCopy, command.IDArchiveModifyMove, command.IDArchiveModifyComment} {
		cmdWantUnavailable(t, cmdResolve(t, id, rar), command.ReasonReadOnlyFormat, archive.StageP3)
	}
	noModifyGate := rar
	noModifyGate.Gates = archive.StageGates{archive.GateRead: true}
	noModifyGate.Capabilities = cmdCapsWith(t, archive.StageGates{archive.GateRead: true})
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveModifyDelete, noModifyGate), command.ReasonReadOnlyFormat, archive.StageP3)
	fsArchive := command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: caps, Selection: cmdFSArchives(1, archive.Format7z)}
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveModifyAdd, fsArchive), command.ReasonSelection, archive.StageP3)
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveModifyAdd, command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: caps, Selection: command.Selection{}}), command.ReasonNoArchive, archive.StageP3)
	noModify := seven
	noModify.Gates = archive.StageGates{archive.GateRead: true, archive.GateCreate: true}
	noModify.Capabilities = cmdCapsWith(t, noModify.Gates)
	cmdWantUnavailable(t, cmdResolve(t, command.IDArchiveModifyDelete, noModify), command.ReasonStageDeferred, archive.StageP3)
}

func TestFileCommandsAndVersionControl(t *testing.T) {
	allGates := cmdGates()
	caps := cmdCaps(t)
	base := command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: caps, Selection: cmdFS(2)}
	cmdWantAvailable(t, cmdResolve(t, command.IDFileDelete, base))
	cmdWantAvailable(t, cmdResolve(t, command.IDFileOpen, base))
	for _, id := range []command.ID{command.IDFileRename, command.IDFileProperties, command.IDFileLink, command.IDFileSplit, command.IDFileCombine} {
		cmdWantUnavailable(t, cmdResolve(t, id, base), command.ReasonSelection, archive.StageP3)
	}
	empty := base
	empty.Selection = cmdFS(0)
	cmdWantAvailable(t, cmdResolve(t, command.IDFileCreateFolder, empty))
	cmdWantAvailable(t, cmdResolve(t, command.IDFileCreateFile, empty))
	cmdWantUnavailable(t, cmdResolve(t, command.IDFileDelete, empty), command.ReasonSelection, archive.StageP3)
	cmdWantUnavailable(t, cmdResolve(t, command.IDFileOpen, empty), command.ReasonSelection, archive.StageP3)
	archiveView := base
	archiveView.Selection = cmdArchiveView(archive.Format7z, 2)
	cmdWantUnavailable(t, cmdResolve(t, command.IDFileDelete, archiveView), command.ReasonSelection, archive.StageP3)
	cmdWantUnavailable(t, cmdResolve(t, command.IDFileCreateFolder, archiveView), command.ReasonSelection, archive.StageP3)
	// openInside base is available; * and # stay deferred because their semantics are unverified.
	inside := command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: caps, Selection: cmdFS(1)}
	cmdWantAvailable(t, cmdResolve(t, command.IDFileOpenInside, inside))
	for _, openType := range []string{"*", "#"} {
		ctx := inside
		ctx.Params.OpenType = openType
		cmdWantUnavailable(t, cmdResolve(t, command.IDFileOpenInside, ctx), command.ReasonStageDeferred, archive.StageP3)
	}
	// External programs require configuration; the reason set has no config code.
	viewCtx := inside
	cmdWantUnavailable(t, cmdResolve(t, command.IDFileView, viewCtx), command.ReasonSelection, archive.StageP3)
	viewCtx.Config.ViewerConfigured = true
	cmdWantAvailable(t, cmdResolve(t, command.IDFileView, viewCtx))
	cmdWantUnavailable(t, cmdResolve(t, command.IDFileEdit, inside), command.ReasonSelection, archive.StageP3)
	editCtx := inside
	editCtx.Config.EditorConfigured = true
	cmdWantAvailable(t, cmdResolve(t, command.IDFileEdit, editCtx))
	cmdWantUnavailable(t, cmdResolve(t, command.IDFileDiff, inside), command.ReasonSelection, archive.StageP3)
	diffCtx := inside
	diffCtx.Config.DiffConfigured = true
	cmdWantAvailable(t, cmdResolve(t, command.IDFileDiff, diffCtx))
	// Alternate streams is Windows-only and hidden elsewhere.
	macAlt := inside
	altInv := cmdResolve(t, command.IDFileAlternateStreams, macAlt)
	if altInv.Present || altInv.Availability.Reason != command.ReasonPlatform {
		t.Errorf("alternateStreams on macOS = %+v", altInv)
	}
	winAlt := inside
	winAlt.Platform = archive.PlatformWindows
	winAlt.Options.AlternateStreamsSupported = true
	cmdWantAvailable(t, cmdResolve(t, command.IDFileAlternateStreams, winAlt))
	winAlt.Options.AlternateStreamsSupported = false
	cmdWantUnavailable(t, cmdResolve(t, command.IDFileAlternateStreams, winAlt), command.ReasonPlatform, archive.StageP3)
	// FileOps gate.
	noOps := command.Context{Platform: archive.PlatformMacOS, Gates: archive.StageGates{archive.GateRead: true}, Capabilities: caps, Selection: cmdFS(1)}
	cmdWantUnavailable(t, cmdResolve(t, command.IDFileDelete, noOps), command.ReasonStageDeferred, archive.StageP3)

	// Version control: hidden by default, and hidden for any unmet condition.
	vcSelection := command.Selection{Location: command.LocationFS, Count: 1, AllFiles: true, SingleFileExists: true, SingleFileSize: 1024}
	vcBase := command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: caps, Selection: vcSelection, Config: command.Config{VersionControlConfigured: true, DiffConfigured: true}}
	for _, id := range []command.ID{command.IDFileVersionControlEdit, command.IDFileVersionControlCommit, command.IDFileVersionControlRevert, command.IDFileVersionControlDiff} {
		inv := cmdResolve(t, id, vcBase)
		cmdWantAvailable(t, inv)
		if !inv.Present {
			t.Errorf("%s should be present when configured: %+v", id, inv)
		}
	}
	hidden := []command.Context{
		{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: caps, Selection: vcSelection},
		func() command.Context { c := vcBase; c.Config.DiffConfigured = false; return c }(),
		func() command.Context { c := vcBase; c.Selection.Count = 2; return c }(),
		func() command.Context { c := vcBase; c.Selection.AllFiles = false; return c }(),
		func() command.Context { c := vcBase; c.Selection.SingleFileExists = false; return c }(),
		func() command.Context { c := vcBase; c.Selection.SingleFileIsDir = true; return c }(),
		func() command.Context { c := vcBase; c.Selection.SingleFileIsArchive = true; return c }(),
		func() command.Context { c := vcBase; c.Selection.SingleFileSize = 2 << 30; return c }(),
		func() command.Context { c := vcBase; c.Selection.Location = command.LocationArchive; return c }(),
		func() command.Context { c := vcBase; c.Selection.SingleFileSize = -1; return c }(),
	}
	for _, ctx := range hidden {
		inv := cmdResolve(t, command.IDFileVersionControlEdit, ctx)
		if inv.Present {
			t.Errorf("versionControl.edit must be hidden for %+v: %+v", ctx.Selection, inv)
		}
		if inv.Availability.Available || inv.Availability.Reason != command.ReasonSelection || inv.Availability.Stage != archive.StageP3 {
			t.Errorf("hidden versionControl.edit availability = %+v", inv.Availability)
		}
	}
	noVCGate := vcBase
	noVCGate.Gates = archive.StageGates{}
	for gate, ok := range allGates {
		if gate != archive.GateVersionControl {
			noVCGate.Gates[gate] = ok
		}
	}
	noVCGate.Capabilities = cmdCapsWith(t, noVCGate.Gates)
	vcInv := cmdResolve(t, command.IDFileVersionControlEdit, noVCGate)
	if !vcInv.Present {
		t.Error("versionControl.edit must be present (but unavailable) when only its gate is missing")
	}
	cmdWantUnavailable(t, vcInv, command.ReasonStageDeferred, archive.StageP3)
}

func TestAppTaskBookmarkEditViewGo(t *testing.T) {
	allGates := cmdGates()
	caps := cmdCaps(t)
	uiOnly := command.Context{Gates: archive.StageGates{archive.GateAppUI: true}}
	for _, id := range []command.ID{command.IDAppSettings, command.IDAppAbout, command.IDAppExit, command.IDAppExportDiagnostics, command.IDHelpFeatures} {
		cmdWantAvailable(t, cmdResolve(t, id, uiOnly))
	}
	noBenchmark := cmdGates()
	delete(noBenchmark, archive.GateBenchmark)
	cmdWantUnavailable(t, cmdResolve(t, command.IDAppBenchmark, command.Context{Platform: archive.PlatformMacOS, Gates: noBenchmark, Capabilities: caps}), command.ReasonBenchmarkUnavailable, archive.StageP3)
	benchmarkCtx := command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: caps, Options: command.Options{BenchmarkSupported: true}}
	cmdWantAvailable(t, cmdResolve(t, command.IDAppBenchmark, benchmarkCtx))
	cmdWantUnavailable(t, cmdResolve(t, command.IDAppBenchmark, command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Capabilities: caps}), command.ReasonEngineUnavailable, archive.StageP3)
	cmdWantUnavailable(t, cmdResolve(t, command.IDAppBenchmark, command.Context{Platform: archive.PlatformMacOS, Gates: allGates}), command.ReasonEngineUnavailable, archive.StageP3)

	// Updates are hidden unless enabled and supported; then they need the platform gate.
	updateHidden := cmdResolve(t, command.IDAppCheckForUpdates, command.Context{Platform: archive.PlatformMacOS, Gates: allGates})
	if updateHidden.Present || updateHidden.Availability.Available {
		t.Errorf("checkForUpdates must be hidden by default: %+v", updateHidden)
	}
	updateCtx := command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Config: command.Config{UpdatesEnabled: true, UpdatesSupported: true}}
	cmdWantAvailable(t, cmdResolve(t, command.IDAppCheckForUpdates, updateCtx))
	updateCtx.Gates = archive.StageGates{archive.GateAppUI: true}
	cmdWantUnavailable(t, cmdResolve(t, command.IDAppCheckForUpdates, updateCtx), command.ReasonStageDeferred, archive.StageP4)
	updateNoSupport := command.Context{Platform: archive.PlatformMacOS, Gates: allGates, Config: command.Config{UpdatesEnabled: true}}
	if inv := cmdResolve(t, command.IDAppCheckForUpdates, updateNoSupport); inv.Present || inv.Availability.Reason != command.ReasonPlatform {
		t.Errorf("checkForUpdates without support = %+v", inv)
	}

	// Task actions require a matching task and the app gate.
	cmdWantUnavailable(t, cmdResolve(t, command.IDTaskCancel, uiOnly), command.ReasonSelection, archive.StageP3)
	cmdWantUnavailable(t, cmdResolve(t, command.IDTaskCancelAll, uiOnly), command.ReasonSelection, archive.StageP3)
	cmdWantUnavailable(t, cmdResolve(t, command.IDTaskRevealOutput, uiOnly), command.ReasonSelection, archive.StageP3)
	cmdWantUnavailable(t, cmdResolve(t, command.IDTaskClearFinished, uiOnly), command.ReasonSelection, archive.StageP3)
	taskCtx := command.Context{Gates: archive.StageGates{archive.GateAppUI: true}, Options: command.Options{HasActiveTask: true, HasFinishedTask: true}}
	cmdWantAvailable(t, cmdResolve(t, command.IDTaskCancel, taskCtx))
	cmdWantAvailable(t, cmdResolve(t, command.IDTaskCancelAll, taskCtx))
	cmdWantAvailable(t, cmdResolve(t, command.IDTaskRevealOutput, taskCtx))
	cmdWantAvailable(t, cmdResolve(t, command.IDTaskClearFinished, taskCtx))
	noTaskGate := command.Context{Options: command.Options{HasActiveTask: true}}
	cmdWantUnavailable(t, cmdResolve(t, command.IDTaskCancel, noTaskGate), command.ReasonStageDeferred, archive.StageP3)
	finishedOnly := command.Context{Gates: archive.StageGates{archive.GateAppUI: true}, Options: command.Options{HasFinishedTask: true}}
	cmdWantUnavailable(t, cmdResolve(t, command.IDTaskCancel, finishedOnly), command.ReasonSelection, archive.StageP3)
	cmdWantAvailable(t, cmdResolve(t, command.IDTaskClearFinished, finishedOnly))

	// Bookmarks: fixed 10 slots, no manager, local non-sensitive preference.
	if _, ok := command.DefaultRegistry().Entry(command.ID("bookmark.manage")); ok {
		t.Error("bookmark.manage must not exist")
	}
	addCtx := command.Context{Gates: archive.StageGates{archive.GateAppUI: true}, Selection: cmdFS(1), Params: command.Params{Slot: 9}}
	cmdWantAvailable(t, cmdResolve(t, command.IDBookmarkAddCurrent, addCtx))
	cmdWantUnavailable(t, cmdResolve(t, command.IDBookmarkAddCurrent, command.Context{Gates: archive.StageGates{archive.GateAppUI: true}}), command.ReasonSelection, archive.StageP3)
	cmdWantUnavailable(t, cmdResolve(t, command.IDBookmarkOpen, uiOnly), command.ReasonSelection, archive.StageP3)
	openSlot := command.Context{Gates: archive.StageGates{archive.GateAppUI: true}, Options: command.Options{BookmarkSlotFilled: true}, Params: command.Params{Slot: 0}}
	cmdWantAvailable(t, cmdResolve(t, command.IDBookmarkOpen, openSlot))
	openPath := command.Context{Gates: archive.StageGates{archive.GateAppUI: true}, Params: command.Params{BookmarkPath: "/tmp/somewhere"}}
	cmdWantAvailable(t, cmdResolve(t, command.IDBookmarkOpen, openPath))

	// Edit selection commands.
	editCtx := command.Context{Gates: archive.StageGates{archive.GateAppUI: true}, Options: command.Options{ListCount: 5}, Selection: command.Selection{Count: 2}}
	cmdWantAvailable(t, cmdResolve(t, command.IDEditSelectAll, editCtx))
	cmdWantAvailable(t, cmdResolve(t, command.IDEditDeselectAll, editCtx))
	cmdWantAvailable(t, cmdResolve(t, command.IDEditInvert, editCtx))
	cmdWantUnavailable(t, cmdResolve(t, command.IDEditSelectAll, command.Context{Gates: archive.StageGates{archive.GateAppUI: true}}), command.ReasonSelection, archive.StageP3)
	cmdWantUnavailable(t, cmdResolve(t, command.IDEditDeselectAll, command.Context{Gates: archive.StageGates{archive.GateAppUI: true}, Options: command.Options{ListCount: 5}}), command.ReasonSelection, archive.StageP3)
	patternCtx := command.Context{Gates: archive.StageGates{archive.GateAppUI: true}, Options: command.Options{ListCount: 5}, Params: command.Params{Pattern: "*.txt"}}
	cmdWantAvailable(t, cmdResolve(t, command.IDEditSelectPattern, patternCtx))
	typeEmpty := command.Context{Gates: archive.StageGates{archive.GateAppUI: true}, Options: command.Options{ListCount: 5}}
	cmdWantUnavailable(t, cmdResolve(t, command.IDEditSelectByType, typeEmpty), command.ReasonSelection, archive.StageP3)
	typeCtx := typeEmpty
	typeCtx.Params.Type = "file:txt"
	cmdWantAvailable(t, cmdResolve(t, command.IDEditSelectByType, typeCtx))

	// View and navigation commands.
	for _, id := range []command.ID{command.IDViewFlat, command.IDViewDualPane, command.IDViewSort, command.IDViewRefresh, command.IDViewMode, command.IDViewAutoRefresh} {
		cmdWantAvailable(t, cmdResolve(t, id, uiOnly))
	}
	watchCtx := command.Context{Gates: archive.StageGates{archive.GateAppUI: true}, Options: command.Options{WatchUnsupported: true}}
	cmdWantUnavailable(t, cmdResolve(t, command.IDViewAutoRefresh, watchCtx), command.ReasonPlatform, archive.StageP3)
	cmdWantUnavailable(t, cmdResolve(t, command.IDViewDualPane, command.Context{}), command.ReasonStageDeferred, archive.StageP3)
	for _, id := range []command.ID{command.IDGoBack, command.IDGoForward, command.IDGoUp, command.IDGoHistory, command.IDGoOpenRoot} {
		cmdWantUnavailable(t, cmdResolve(t, id, uiOnly), command.ReasonSelection, archive.StageP3)
	}
	goCtx := command.Context{Gates: archive.StageGates{archive.GateAppUI: true}, Options: command.Options{CanGoBack: true, CanGoForward: true, CanGoUp: true, HasHistory: true, CanGoToRoot: true}}
	for _, id := range []command.ID{command.IDGoBack, command.IDGoForward, command.IDGoUp, command.IDGoHistory, command.IDGoOpenRoot} {
		cmdWantAvailable(t, cmdResolve(t, id, goCtx))
	}
}
