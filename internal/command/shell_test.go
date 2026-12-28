package command_test

import (
	"reflect"
	"testing"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/integration"
	"mygozip/internal/shellbridge"
)

func TestShellMetadataMatchesRealCatalogs(t *testing.T) {
	records := command.ShellCommands()
	bridge := shellbridge.Commands()
	if len(records) != 20 || len(bridge) != 20 {
		t.Fatalf("shell counts: records=%d bridge=%d, want 20", len(records), len(bridge))
	}
	seen := map[command.ID]bool{}
	legacy := 0
	for i, record := range records {
		if seen[record.ID] {
			t.Fatalf("duplicate shell command %q", record.ID)
		}
		seen[record.ID] = true
		if record.Order != i+1 {
			t.Errorf("%s order=%d want %d", record.ID, record.Order, i+1)
		}
		if record.ID == "" {
			t.Fatal("empty shell command ID")
		}
		entry, ok := command.DefaultRegistry().Entry(record.ID)
		if !ok {
			t.Errorf("%s is not in the real command registry", record.ID)
		} else if entry.Kind != command.KindArchive {
			t.Errorf("%s registry kind=%q want archive", record.ID, entry.Kind)
		}
		if bridge[i].ID != string(record.ID) {
			t.Errorf("shellbridge order[%d]=%q metadata=%q", i, bridge[i].ID, record.ID)
		}
		if bridge[i].LegacyOnly != record.LegacyOnly {
			t.Errorf("%s legacyOnly=%v shellbridge=%v", record.ID, record.LegacyOnly, bridge[i].LegacyOnly)
		}
		wantParams := command.ShellParamNone
		switch bridge[i].Params {
		case shellbridge.ParamsNone:
		case shellbridge.ParamsOpenType:
			wantParams = command.ShellParamOpenType
		default:
			t.Errorf("%s unknown shellbridge params kind %v", record.ID, bridge[i].Params)
		}
		if record.Params != wantParams {
			t.Errorf("%s params=%q want %q", record.ID, record.Params, wantParams)
		}
		switch record.Selection {
		case command.ShellSelectionAny, command.ShellSelectionAllArchives,
			command.ShellSelectionSingleArchive, command.ShellSelectionSingleRegularFile:
		default:
			t.Errorf("%s has unknown selection predicate %q", record.ID, record.Selection)
		}
		switch record.LabelArgument {
		case command.ShellLabelArgumentNone, command.ShellLabelArgumentArchiveBase, command.ShellLabelArgumentSelectionBase:
		default:
			t.Errorf("%s has unknown label argument %q", record.ID, record.LabelArgument)
		}
		if record.LegacyOnly {
			legacy++
		}
	}
	if legacy != 3 {
		t.Errorf("legacy-only=%d want 3", legacy)
	}
	if !reflect.DeepEqual(integration.DefaultPolicyCommandIDs(), nonLegacyShellIDs(records)) {
		t.Errorf("integration default command IDs drift from shell metadata")
	}
	if !reflect.DeepEqual(integration.LegacyPolicyCommandIDs(), legacyShellIDs(records)) {
		t.Errorf("integration legacy command IDs drift from shell metadata")
	}
	if got := len(shellbridge.OpenTypes()); got != 8 {
		t.Errorf("shellbridge open types=%d want 8", got)
	}
	if got := len(archive.OpenTypes()); got != 8 {
		t.Errorf("archive open types=%d want 8", got)
	}
	for i, openType := range archive.OpenTypes() {
		if got := shellbridge.OpenTypes()[i]; got != openType.Value {
			t.Errorf("open type[%d] shellbridge=%q catalog=%q", i, got, openType.Value)
		}
	}

	groups := command.ShellGroups()
	if len(groups) != 5 {
		t.Fatalf("shell groups=%d want 5", len(groups))
	}
	groupOrder := map[command.ShellGroupID]int{}
	lastGroupOrder := 0
	for i, group := range groups {
		if group.Order != i+1 {
			t.Errorf("group %s order=%d want %d", group.ID, group.Order, i+1)
		}
		if group.SeparatorBefore != (i != 0) {
			t.Errorf("group %s separatorBefore=%v at index %d", group.ID, group.SeparatorBefore, i)
		}
		groupOrder[group.ID] = group.Order
	}
	for _, record := range records {
		order, ok := groupOrder[record.Group]
		if !ok {
			t.Errorf("%s references unknown group %q", record.ID, record.Group)
			continue
		}
		if order < lastGroupOrder {
			t.Errorf("%s is out of group order", record.ID)
		}
		lastGroupOrder = order
	}

	dynamic := map[command.ID]command.ShellLabelArgument{
		command.IDArchiveExtractTo:         command.ShellLabelArgumentArchiveBase,
		command.IDArchiveCreate7z:          command.ShellLabelArgumentSelectionBase,
		command.IDArchiveCreateZip:         command.ShellLabelArgumentSelectionBase,
		command.IDArchiveCreate7zAndShare:  command.ShellLabelArgumentSelectionBase,
		command.IDArchiveCreateZipAndShare: command.ShellLabelArgumentSelectionBase,
	}
	for _, record := range records {
		want := command.ShellLabelArgumentNone
		if value, ok := dynamic[record.ID]; ok {
			want = value
		}
		if record.LabelArgument != want {
			t.Errorf("%s labelArgument=%q want %q", record.ID, record.LabelArgument, want)
		}
		lookup, ok := command.ShellCommandByID(record.ID)
		if !ok || lookup != record {
			t.Errorf("ShellCommandByID(%q) = %+v, %v", record.ID, lookup, ok)
		}
	}
}

func nonLegacyShellIDs(records []command.ShellCommand) []string {
	var out []string
	for _, record := range records {
		if !record.LegacyOnly {
			out = append(out, string(record.ID))
		}
	}
	return out
}

func legacyShellIDs(records []command.ShellCommand) []string {
	var out []string
	for _, record := range records {
		if record.LegacyOnly {
			out = append(out, string(record.ID))
		}
	}
	return out
}

func shellPredicateMatches(selector command.ShellSelection, sel command.Selection) bool {
	if sel.Location != command.LocationFS || sel.Count == 0 {
		return false
	}
	switch selector {
	case command.ShellSelectionAny:
		return true
	case command.ShellSelectionAllArchives:
		return sel.AllArchives
	case command.ShellSelectionSingleArchive:
		return sel.Count == 1 && sel.AllArchives
	case command.ShellSelectionSingleRegularFile:
		return sel.Count == 1 && sel.AllFiles && !sel.SingleFileIsDir
	default:
		return false
	}
}

func TestShellSelectionPredicatesMatchRegistryResolution(t *testing.T) {
	caps := cmdHashCaps(t, cmdHashHashers())
	gates := cmdGates()
	selections := []struct {
		name string
		sel  command.Selection
	}{
		{"one regular file", command.Selection{Location: command.LocationFS, Count: 1, AllFiles: true, SingleFileExists: true, SingleFileSize: 10}},
		{"one directory", command.Selection{Location: command.LocationFS, Count: 1, SingleFileExists: true, SingleFileIsDir: true}},
		{"one archive", command.Selection{Location: command.LocationFS, Count: 1, AllFiles: true, AllArchives: true, ArchiveFormat: archive.Format7z, SingleFileExists: true, SingleFileIsArchive: true}},
		{"two regular files", command.Selection{Location: command.LocationFS, Count: 2, AllFiles: true}},
		{"two archives", command.Selection{Location: command.LocationFS, Count: 2, AllFiles: true, AllArchives: true, ArchiveFormat: archive.Format7z}},
		{"mixed archive and file", command.Selection{Location: command.LocationFS, Count: 2}},
	}
	for _, record := range command.ShellCommands() {
		for _, tc := range selections {
			ctx := command.Context{
				Platform:     archive.PlatformMacOS,
				Gates:        gates,
				Capabilities: caps,
				Selection:    tc.sel,
			}
			inv, err := command.DefaultRegistry().Resolve(record.ID, ctx)
			if err != nil {
				t.Fatalf("%s resolve(%s): %v", record.ID, tc.name, err)
			}
			want := shellPredicateMatches(record.Selection, tc.sel)
			got := inv.Present && inv.Availability.Available
			if want != got {
				t.Errorf("%s predicate=%s on %q: predicate=%v registry available=%v (%+v)",
					record.ID, record.Selection, tc.name, want, got, inv.Availability)
			}
		}
	}
}
