package archive_test

import (
	"reflect"
	"strings"
	"testing"

	"mygozip/internal/archive"
)

func rtFormat(name string, canExtract, canUpdate, isHash, external bool, exts ...string) archive.RuntimeFormat {
	return archive.RuntimeFormat{Name: name, Extensions: append([]string(nil), exts...), CanExtract: canExtract, CanUpdate: canUpdate, IsHashHandler: isHash, External: external}
}

func findRuntimeGroup(t *testing.T, catalog archive.RuntimeExtensionCatalog, format archive.Format) archive.RuntimeExtensionGroup {
	t.Helper()
	for _, group := range catalog.Groups {
		if group.Format == format {
			return group
		}
	}
	t.Fatalf("runtime group %q not found in %+v", format, catalog.Groups)
	return archive.RuntimeExtensionGroup{}
}

func findRuntimeEntry(t *testing.T, catalog archive.RuntimeExtensionCatalog, name string) archive.RuntimeFormatReadExtension {
	t.Helper()
	for _, entry := range catalog.Formats {
		if entry.RuntimeName == name {
			return entry
		}
	}
	t.Fatalf("runtime entry %q not found", name)
	return archive.RuntimeFormatReadExtension{}
}

func TestRuntimeCatalogRetainsStaticAliasesAndSharesRarRar5(t *testing.T) {
	catalog, err := archive.BuildRuntimeExtensionCatalog(archive.RuntimeSnapshot{Formats: []archive.RuntimeFormat{
		rtFormat("Rar", true, false, false, true, "rar", "r00"),
		rtFormat("Rar5", true, false, false, true, "rar", "r00"),
	}})
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	if len(catalog.Shared) != 0 {
		t.Fatalf("RAR/RAR5 same association group must not be shared: %+v", catalog.Shared)
	}
	if len(catalog.Groups) != 13 {
		t.Fatalf("groups=%d want 13 static groups", len(catalog.Groups))
	}
	rar := findRuntimeGroup(t, catalog, archive.FormatRar)
	if !rar.StaticCatalog || strings.Join(rar.Extensions, ",") != "rar,r00" || len(rar.SharedExtensions) != 0 {
		t.Errorf("RAR group=%+v want static rar,r00", rar)
	}
	for _, name := range []string{"Rar", "Rar5"} {
		entry := findRuntimeEntry(t, catalog, name)
		if entry.AssociationFormat != archive.FormatRar || !entry.Readable || len(entry.Rejected) != 0 {
			t.Errorf("%s entry=%+v", name, entry)
		}
		if strings.Join(entry.Extensions, ",") != "rar,r00" {
			t.Errorf("%s extensions=%v want rar,r00", name, entry.Extensions)
		}
	}
	if catalog.Summary.TotalFormats != 2 || catalog.Summary.ReadableFormats != 2 || catalog.Summary.DocumentTypeFormats != 13 {
		t.Errorf("summary=%+v", catalog.Summary)
	}
	if catalog.Summary.SharedDocumentTypes != 0 || catalog.Summary.SharedExtensions != 0 {
		t.Errorf("shared summary=%+v", catalog.Summary)
	}
	// All 20 original static aliases remain present and start each static
	// format's extension list; runtime extras are appended after them.
	static := archive.ReadableFormatExtensions()
	var staticCount int
	for _, want := range static {
		group := findRuntimeGroup(t, catalog, want.Format)
		if len(group.Extensions) < len(want.Extensions) {
			t.Errorf("static format %q lost aliases: %v", want.Format, group.Extensions)
			continue
		}
		for i, alias := range want.Extensions {
			if group.Extensions[i] != alias {
				t.Errorf("static format %q alias[%d]=%q want %q in %v", want.Format, i, group.Extensions[i], alias, group.Extensions)
			}
		}
		staticCount += len(want.Extensions)
	}
	if staticCount != 20 {
		t.Fatalf("static aliases=%d want 20", staticCount)
	}
	for _, group := range catalog.Groups {
		if !group.StaticCatalog || len(group.Extensions) == 0 {
			t.Errorf("static-only snapshot group=%+v", group)
		}
	}
}

func TestRuntimeCatalogKeepsSharedExtensionsAsCandidateSets(t *testing.T) {
	catalog, err := archive.BuildRuntimeExtensionCatalog(archive.RuntimeSnapshot{Formats: []archive.RuntimeFormat{
		rtFormat("zip", true, true, false, true, "zip", "apk"),
		rtFormat("gzip", true, true, false, true, "gz", "gzip", "tgz", "apk"),
		rtFormat("APFS", true, false, false, true, "apfs", "img"),
		rtFormat("Ext", true, false, false, true, "ext", "ext4", "img"),
	}})
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	if len(catalog.Shared) != 2 {
		t.Fatalf("shared=%+v want apk,img", catalog.Shared)
	}
	byExt := map[string]archive.RuntimeExtensionCandidate{}
	for _, candidate := range catalog.Shared {
		byExt[candidate.Extension] = candidate
	}
	if got := byExt["apk"]; !reflect.DeepEqual(got.CandidateFormats, []archive.Format{archive.FormatZip, archive.FormatGZip}) || got.StaticOwner != "" {
		t.Errorf("apk candidate=%+v", got)
	}
	if got := byExt["img"]; !reflect.DeepEqual(got.CandidateFormats, []archive.Format{"apfs", "ext"}) || got.StaticOwner != "" {
		t.Errorf("img candidate=%+v", got)
	}
	zip := findRuntimeGroup(t, catalog, archive.FormatZip)
	if reflect.DeepEqual(zip.Extensions, []string{"zip", "apk"}) {
		t.Error("shared apk must not be registered under zip alone")
	}
	if strings.Join(zip.Extensions, ",") != "zip" || strings.Join(zip.SharedExtensions, ",") != "apk" {
		t.Errorf("zip group=%+v", zip)
	}
	gzip := findRuntimeGroup(t, catalog, archive.FormatGZip)
	if strings.Join(gzip.Extensions, ",") != "gz,gzip,tgz" || strings.Join(gzip.SharedExtensions, ",") != "apk" {
		t.Errorf("gzip group=%+v", gzip)
	}
	for _, name := range []string{"APFS", "Ext"} {
		entry := findRuntimeEntry(t, catalog, name)
		if len(entry.SharedExtensions) == 0 || entry.SharedExtensions[0] != "img" {
			t.Errorf("%s entry shared=%v", name, entry.SharedExtensions)
		}
	}
	if catalog.Summary.SharedDocumentTypes != 1 || catalog.Summary.SharedExtensions != 2 {
		t.Errorf("summary=%+v", catalog.Summary)
	}
	if catalog.Summary.EligibleExtensions != catalog.Summary.IsolatedExtensions+catalog.Summary.SharedExtensions {
		t.Errorf("eligible must include shared candidates: %+v", catalog.Summary)
	}
	for _, group := range catalog.Groups {
		for _, ext := range group.Extensions {
			if ext == "apk" || ext == "img" {
				t.Errorf("shared token %q must not be owned by group %q", ext, group.Format)
			}
		}
	}
}

func TestRuntimeCatalogStaticAliasOwnerWinsSharedConflict(t *testing.T) {
	catalog, err := archive.BuildRuntimeExtensionCatalog(archive.RuntimeSnapshot{Formats: []archive.RuntimeFormat{
		rtFormat("zip", true, true, false, true, "zip"),
		rtFormat("gzip", true, true, false, true, "gz", "gzip", "tgz", "zip"),
	}})
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	if len(catalog.Shared) != 1 {
		t.Fatalf("shared=%+v want zip candidate", catalog.Shared)
	}
	got := catalog.Shared[0]
	if got.Extension != "zip" || got.StaticOwner != archive.FormatZip || !reflect.DeepEqual(got.CandidateFormats, []archive.Format{archive.FormatZip, archive.FormatGZip}) {
		t.Fatalf("zip candidate=%+v", got)
	}
	if catalog.Summary.SharedDocumentTypes != 0 {
		t.Errorf("static alias owner must not create a shared document type: %+v", catalog.Summary)
	}
	zipGroup := findRuntimeGroup(t, catalog, archive.FormatZip)
	if strings.Join(zipGroup.Extensions, ",") != "zip" || strings.Join(zipGroup.SharedExtensions, ",") != "zip" {
		t.Errorf("zip group=%+v", zipGroup)
	}
	gzipGroup := findRuntimeGroup(t, catalog, archive.FormatGZip)
	if strings.Join(gzipGroup.Extensions, ",") != "gz,gzip,tgz" || strings.Join(gzipGroup.SharedExtensions, ",") != "zip" {
		t.Errorf("gzip group=%+v", gzipGroup)
	}
	if catalog.Summary.EligibleExtensions != catalog.Summary.IsolatedExtensions {
		t.Errorf("static-owned shared token must not be double counted: %+v", catalog.Summary)
	}
	gzip := findRuntimeEntry(t, catalog, "gzip")
	if strings.Join(gzip.Extensions, ",") != "gz,gzip,tgz" || strings.Join(gzip.SharedExtensions, ",") != "zip" {
		t.Errorf("gzip entry=%+v", gzip)
	}
}

func TestRuntimeCatalogRejectsInvalidTokensButKeepsCandidates(t *testing.T) {
	catalog, err := archive.BuildRuntimeExtensionCatalog(archive.RuntimeSnapshot{Formats: []archive.RuntimeFormat{
		rtFormat("Z", true, false, false, true, ".tar", "~.swf", "TAR", "a_b", "", "tar", "z"),
	}})
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	entry := findRuntimeEntry(t, catalog, "Z")
	if strings.Join(entry.Extensions, ",") != "z" {
		t.Errorf("Z isolated extensions=%v want [z]", entry.Extensions)
	}
	if strings.Join(entry.SharedExtensions, ",") != "tar" {
		t.Errorf("Z shared extensions=%v want [tar]", entry.SharedExtensions)
	}
	var reasons []string
	for _, rejection := range entry.Rejected {
		reasons = append(reasons, rejection.Extension+":"+rejection.Reason)
	}
	for _, want := range []string{".tar:invalid-simple-token", "~.swf:invalid-simple-token", "TAR:invalid-simple-token", "a_b:invalid-simple-token", ":invalid-simple-token"} {
		found := false
		for _, got := range reasons {
			if got == want {
				found = true
			}
		}
		if !found {
			t.Errorf("missing rejection %q in %v", want, reasons)
		}
	}
	// tar is a valid token shared with the static tar alias owner; it is
	// never rejected and never removed from the static owner.
	for _, rejection := range entry.Rejected {
		if rejection.Extension == "tar" {
			t.Errorf("valid shared token tar was rejected: %+v", rejection)
		}
	}
	if len(catalog.Shared) != 1 || catalog.Shared[0].Extension != "tar" || catalog.Shared[0].StaticOwner != archive.FormatTar {
		t.Fatalf("shared=%+v want static-owned tar", catalog.Shared)
	}
	tarGroup := findRuntimeGroup(t, catalog, archive.FormatTar)
	if strings.Join(tarGroup.Extensions, ",") != "tar" {
		t.Errorf("static tar alias lost: %+v", tarGroup)
	}
	if catalog.Summary.RejectedExtensions != len(entry.Rejected) {
		t.Errorf("summary rejected=%d entry=%d", catalog.Summary.RejectedExtensions, len(entry.Rejected))
	}
}

func TestRuntimeCatalogExcludesUnverifiedRegistrationHandlers(t *testing.T) {
	catalog, err := archive.BuildRuntimeExtensionCatalog(archive.RuntimeSnapshot{Formats: []archive.RuntimeFormat{
		rtFormat("7z", true, true, false, true, "7z"),
		rtFormat("Windows Overlay Filter", true, false, false, true, "wof"),
		rtFormat("Windows Storage Spaces", true, false, false, true, "storage"),
		rtFormat("Windows Side-by-Side (SxS)", true, false, false, true, "sxs"),
	}})
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	if catalog.Summary.TotalFormats != 4 || catalog.Summary.MappedFormats != 1 || catalog.Summary.ReadableFormats != 1 || catalog.Summary.ExcludedFormats != 3 {
		t.Fatalf("summary=%+v", catalog.Summary)
	}
	for _, name := range []string{"Windows Overlay Filter", "Windows Storage Spaces", "Windows Side-by-Side (SxS)"} {
		entry := findRuntimeEntry(t, catalog, name)
		if !entry.RegistrationExcluded || entry.Readable || entry.RejectionReason != archive.RuntimeFormatReasonRegistrationExcluded || entry.Format != "" || len(entry.Extensions) != 0 || len(entry.SharedExtensions) != 0 {
			t.Errorf("excluded entry=%+v", entry)
		}
	}
	if len(catalog.Shared) != 0 {
		t.Errorf("excluded handlers leaked into shared candidates: %+v", catalog.Shared)
	}
	for _, group := range catalog.Groups {
		for _, ext := range group.Extensions {
			if ext == "wof" || ext == "storage" || ext == "sxs" {
				t.Errorf("excluded handler extension %q leaked into group %q", ext, group.Format)
			}
		}
	}
}

func TestRuntimeCatalogHashAndNonExtractableHandlersAreNotFormats(t *testing.T) {
	catalog, err := archive.BuildRuntimeExtensionCatalog(archive.RuntimeSnapshot{
		Formats: []archive.RuntimeFormat{
			rtFormat("7z", true, true, false, true, "7z"),
			rtFormat("APFS", true, false, true, true, "apfs"),
			rtFormat("Ext", false, false, false, true, "ext4"),
		},
		Codecs:  []archive.RuntimeCodec{{Name: "ZSTD", NumStreams: 1, CanEncode: true, CanDecode: true}},
		Hashers: []archive.RuntimeHasher{{Name: "SHA256", DigestSize: 32}},
	})
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	if catalog.Summary.TotalFormats != 3 || catalog.Summary.ReadableFormats != 1 || catalog.Summary.MappedFormats != 3 {
		t.Fatalf("summary=%+v", catalog.Summary)
	}
	hash := findRuntimeEntry(t, catalog, "APFS")
	if hash.Readable || hash.RejectionReason != archive.RuntimeFormatReasonHashHandler || hash.Format != "apfs" || len(hash.Extensions) != 0 {
		t.Errorf("hash handler entry=%+v", hash)
	}
	noExtract := findRuntimeEntry(t, catalog, "Ext")
	if noExtract.Readable || noExtract.RejectionReason != archive.RuntimeFormatReasonNotExtractable || len(noExtract.Extensions) != 0 {
		t.Errorf("non-extractable entry=%+v", noExtract)
	}
	if len(catalog.Groups) != 13 {
		t.Fatalf("groups=%d want only static groups; non-read handlers must not create groups", len(catalog.Groups))
	}
	for _, group := range catalog.Groups {
		if group.Format == archive.Format("zstd") || group.Format == archive.FormatZstd && len(group.RuntimeNames) != 0 {
			t.Errorf("codec-only ZSTD became a format: %+v", group)
		}
		for _, name := range group.RuntimeNames {
			if name == "ZSTD" || name == "SHA256" {
				t.Errorf("codec/hasher %q became a runtime format", name)
			}
		}
	}
}

func TestRuntimeCatalogCodecLikeFormatNameStillMapsFromFormats(t *testing.T) {
	catalog, err := archive.BuildRuntimeExtensionCatalog(archive.RuntimeSnapshot{
		Formats: []archive.RuntimeFormat{rtFormat("Ppmd", true, false, false, true, "pmd")},
		Codecs:  []archive.RuntimeCodec{{Name: "PPMD", NumStreams: 1, CanEncode: true, CanDecode: true}},
	})
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	entry := findRuntimeEntry(t, catalog, "Ppmd")
	if entry.Format != archive.Format("ppmd") || strings.Join(entry.Extensions, ",") != "pmd" {
		t.Errorf("Ppmd entry=%+v", entry)
	}
	if len(catalog.Formats) != 1 {
		t.Errorf("codecs were converted to formats: %+v", catalog.Formats)
	}
}

func TestRuntimeCatalogUnknownDescriptiveAndDuplicateNamesFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		formats []archive.RuntimeFormat
	}{
		{"unknown descriptive", []archive.RuntimeFormat{rtFormat("Mystery Archive (XYZ)", true, false, false, true, "mystery")}},
		{"bad name", []archive.RuntimeFormat{rtFormat("bad name!", true, false, false, true, "bad")}},
		{"empty name", []archive.RuntimeFormat{rtFormat("", true, false, false, true, "x")}},
		{"leading whitespace", []archive.RuntimeFormat{rtFormat(" 7z", true, true, false, true, "7z")}},
		{"duplicate exact", []archive.RuntimeFormat{rtFormat("7z", true, true, false, true, "7z"), rtFormat("7z", true, true, false, true, "7z")}},
		{"duplicate case", []archive.RuntimeFormat{rtFormat("7z", true, true, false, true, "7z"), rtFormat("7Z", true, true, false, true, "7z")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := archive.BuildRuntimeExtensionCatalog(archive.RuntimeSnapshot{Formats: tc.formats}); err == nil {
				t.Fatalf("catalog accepted %s", tc.name)
			}
		})
	}
}

func TestRuntimeCatalogMergesAliasesAndIsDeterministic(t *testing.T) {
	snapshot := archive.RuntimeSnapshot{Formats: []archive.RuntimeFormat{
		rtFormat("zstd", true, true, false, true, "zst", "zstd", ".tar", "tzst"),
		rtFormat("Brotli", true, true, false, true, "br", "brotli", "tbr"),
		rtFormat(".NET Single File Application", true, false, false, true, "coreclrapphost"),
		rtFormat("dotnet", true, false, false, true, "coreclrapphost", "dotnet"),
	}}
	first, err := archive.BuildRuntimeExtensionCatalog(snapshot)
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	second, err := archive.BuildRuntimeExtensionCatalog(snapshot)
	if err != nil {
		t.Fatalf("catalog second: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Error("catalog is not deterministic")
	}
	zstd := findRuntimeGroup(t, first, archive.FormatZstd)
	if strings.Join(zstd.Extensions, ",") != "zst,zstd,tzst" || !reflect.DeepEqual(zstd.RuntimeNames, []string{"zstd"}) {
		t.Errorf("zstd group=%+v", zstd)
	}
	br := findRuntimeGroup(t, first, archive.FormatBrotli)
	if strings.Join(br.Extensions, ",") != "br,brotli,tbr" || !reflect.DeepEqual(br.RuntimeNames, []string{"Brotli"}) {
		t.Errorf("brotli group=%+v", br)
	}
	dotnet := findRuntimeGroup(t, first, archive.Format("dotnet"))
	if strings.Join(dotnet.Extensions, ",") != "coreclrapphost,dotnet" || !reflect.DeepEqual(dotnet.RuntimeNames, []string{".NET Single File Application", "dotnet"}) {
		t.Errorf("dotnet group=%+v", dotnet)
	}
	if first.Summary.TotalFormats != 4 || first.Summary.MappedFormats != 4 || first.Summary.ReadableFormats != 4 {
		t.Errorf("summary=%+v", first.Summary)
	}
	if len(first.Shared) != 0 {
		t.Errorf("alias names for the same canonical format must merge, not become shared: %+v", first.Shared)
	}
}
