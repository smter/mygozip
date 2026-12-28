package appui

import (
	"strings"
	"testing"

	"mygozip/internal/archive"
	"mygozip/internal/command"
)

func TestShellCommandLabelsCoverMetadataAndPlaceholders(t *testing.T) {
	labels := ShellCommandLabels()
	fallbacks := ShellFallbackLabels()
	records := command.ShellCommands()
	if len(labels) != len(records) || len(records) != 20 {
		t.Fatalf("command labels=%d records=%d want 20", len(labels), len(records))
	}
	for _, record := range records {
		label, ok := labels[string(record.ID)]
		if !ok {
			t.Errorf("%s: missing label", record.ID)
			continue
		}
		if label.En == "" || label.ZhHans == "" {
			t.Errorf("%s: incomplete label %+v", record.ID, label)
		}
		wantKey := cmdLabelKey(string(record.ID))
		switch record.ID {
		case command.IDArchiveExtractTo:
			wantKey = "cmd.archive.extract.to"
		case command.IDArchiveCreate7z, command.IDArchiveCreate7zAndShare:
			wantKey = "cmd.archive.create.7z"
		case command.IDArchiveCreateZip, command.IDArchiveCreateZipAndShare:
			wantKey = "cmd.archive.create.zip"
		}
		pair, ok := messages[wantKey]
		if !ok {
			t.Fatalf("%s: expected UI message key %q missing", record.ID, wantKey)
		}
		if label.ZhHans != pair[0] || label.En != pair[1] {
			t.Errorf("%s: label=%+v want zh=%q en=%q", record.ID, label, pair[0], pair[1])
		}
		wantDynamic := record.LabelArgument != command.ShellLabelArgumentNone
		for _, text := range []string{label.En, label.ZhHans} {
			got := strings.Count(text, "%s")
			if wantDynamic && got != 1 {
				t.Errorf("%s: %q placeholder count=%d want 1", record.ID, text, got)
			}
			if !wantDynamic && got != 0 {
				t.Errorf("%s: %q placeholder count=%d want 0", record.ID, text, got)
			}
		}
		fallback, ok := fallbacks[string(record.LabelArgument)]
		if !ok {
			t.Errorf("%s: fallback key %q missing", record.ID, record.LabelArgument)
		}
		if wantDynamic && (fallback.En == "" || fallback.ZhHans == "") {
			t.Errorf("%s: missing nonempty fallback %+v", record.ID, fallback)
		}
		if !wantDynamic && (fallback.En != "" || fallback.ZhHans != "") {
			t.Errorf("%s: unexpected fallback %+v", record.ID, fallback)
		}
	}
}

func TestShellGroupAndOpenTypeLabels(t *testing.T) {
	groups := ShellGroupLabels()
	if len(groups) != len(command.ShellGroups()) || len(groups) != 5 {
		t.Fatalf("group labels=%d shell groups=%d want 5", len(groups), len(command.ShellGroups()))
	}
	for _, group := range command.ShellGroups() {
		label, ok := groups[string(group.ID)]
		if !ok || label.En == "" || label.ZhHans == "" {
			t.Errorf("group %s label=%+v ok=%v", group.ID, label, ok)
		}
	}
	openTypes := ShellOpenTypeLabels()
	catalog := archive.OpenTypes()
	if len(openTypes) != len(catalog) || len(catalog) != 8 {
		t.Fatalf("open type labels=%d catalog=%d want 8", len(openTypes), len(catalog))
	}
	wantKeys := map[string]string{
		"":    "sub.openWith.auto",
		"*":   "sub.openWith.star",
		"#":   "sub.openWith.hash",
		"#:e": "sub.openWith.hashExt",
		"7z":  "sub.openWith.7z",
		"zip": "sub.openWith.zip",
		"cab": "sub.openWith.cab",
		"rar": "sub.openWith.rar",
	}
	for _, openType := range catalog {
		label, ok := openTypes[openType.Value]
		if !ok {
			t.Errorf("open type %q missing label", openType.Value)
			continue
		}
		key, ok := wantKeys[openType.Value]
		if !ok {
			t.Fatalf("open type %q has no expected UI key", openType.Value)
		}
		pair := messages[key]
		if label.En != pair[1] || label.ZhHans != pair[0] || label.En == "" || label.ZhHans == "" {
			t.Errorf("open type %q label=%+v want en=%q zh=%q", openType.Value, label, pair[1], pair[0])
		}
	}
}

func TestShellOpenFilterExtensionsAreReadableSimpleReferences(t *testing.T) {
	extensions := ShellOpenFilterExtensions()
	if len(extensions) == 0 {
		t.Fatal("empty open filter extension reference")
	}
	seen := map[string]bool{}
	for _, ext := range extensions {
		if ext == "" || ext != strings.ToLower(ext) || strings.ContainsAny(ext, ".*/\\") {
			t.Errorf("open filter extension %q is not a simple lowercase extension", ext)
		}
		if seen[ext] {
			t.Errorf("duplicate open filter extension %q", ext)
		}
		seen[ext] = true
		format, ok := ShellArchiveFormatForExtension(ext)
		if !ok {
			t.Errorf("open filter extension %q has no UI format", ext)
			continue
		}
		profile, ok := archive.DefaultCatalog().FormatProfile(format)
		if !ok || !profile.Readable {
			t.Errorf("open filter extension %q maps to format %q that is not catalog-readable", ext, format)
		}
	}
	if _, ok := ShellArchiveFormatForExtension("tar.gz"); ok {
		t.Error("multi-dot extension must not be treated as a simple extension")
	}
	if _, ok := ShellArchiveFormatForExtension("7Z"); ok {
		t.Error("uppercase extension must not be accepted")
	}
}
