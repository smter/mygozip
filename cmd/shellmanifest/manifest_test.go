package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/integration"
	"mygozip/internal/shellbridge"
	appui "mygozip/internal/ui"
)

func testRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above test directory")
		}
		dir = parent
	}
}

func generatedMap(files []generatedFile) map[string][]byte {
	out := make(map[string][]byte, len(files))
	for _, file := range files {
		out[file.Path] = file.Data
	}
	return out
}

func TestManifestMatchesSourcesAndSafetyFacts(t *testing.T) {
	root := testRoot(t)
	files, err := generate(root)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if len(files) != 5 {
		t.Fatalf("generated files=%d want 5", len(files))
	}
	data := generatedMap(files)
	manifestBytes := data[generatedDir+"/shell-menu.json"]
	if len(manifestBytes) == 0 {
		t.Fatal("missing shell-menu.json")
	}

	var wrapper struct {
		Schema          string          `json:"schema"`
		V               int             `json:"v"`
		ManifestVersion string          `json:"manifestVersion"`
		Payload         json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(manifestBytes, &wrapper); err != nil {
		t.Fatalf("parse shell-menu.json: %v", err)
	}
	if wrapper.Schema != manifestSchema || wrapper.V != manifestSchemaV {
		t.Fatalf("schema=%q v=%d", wrapper.Schema, wrapper.V)
	}
	if !regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(wrapper.ManifestVersion) {
		t.Fatalf("manifestVersion=%q is not sha256:<64hex>", wrapper.ManifestVersion)
	}
	sum := sha256.Sum256(wrapper.Payload)
	if want := "sha256:" + hex.EncodeToString(sum[:]); wrapper.ManifestVersion != want {
		t.Fatalf("manifestVersion=%q, payload sha256=%q", wrapper.ManifestVersion, want)
	}
	var p payload
	if err := json.Unmarshal(wrapper.Payload, &p); err != nil {
		t.Fatalf("parse payload: %v", err)
	}
	canonical, err := canonicalJSON(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(canonical, wrapper.Payload) {
		t.Fatal("payload bytes are not the canonical compact JSON encoding")
	}

	// Token and policy metadata must be linked to the Go sources of truth.
	if p.Token.Version != shellbridge.Version || p.Token.MaxTokenASCII != shellbridge.MaxTokenASCII ||
		p.Token.MaxPayloadBytes != shellbridge.MaxPayloadBytes || p.Token.MaxPaths != shellbridge.MaxPaths ||
		p.Token.MaxPathBytes != shellbridge.MaxPathBytes || p.Token.MaxTotalPathBytes != shellbridge.MaxTotalPathBytes ||
		p.Token.ParamsCommand != string(command.IDArchiveOpenWith) || p.Token.ParamsKey != "openType" {
		t.Fatalf("token metadata drift: %+v", p.Token)
	}
	if p.Policy.Version != integration.PolicyVersion || p.Policy.MaxBytes != integration.MaxPolicyBytes ||
		!reflect.DeepEqual(p.Policy.Languages, []string{string(integration.LanguageEnglish), string(integration.LanguageChineseSimplified)}) ||
		p.Policy.InitialLegacyExtras || !p.Policy.LegacyExtrasAppliesToAllSurfaces {
		t.Fatalf("policy metadata drift: %+v", p.Policy)
	}
	if len(p.Surfaces) != 3 {
		t.Fatalf("surfaces=%d want 3", len(p.Surfaces))
	}
	wantSurfaceIDs := []string{string(shellbridge.SurfaceWin10Legacy), string(shellbridge.SurfaceWin11Modern), string(shellbridge.SurfaceMacFinder)}
	for i, surface := range p.Surfaces {
		if surface.ID != wantSurfaceIDs[i] || !surface.LegacyExtrasAllowed {
			t.Errorf("surface[%d]=%+v want id=%q legacyExtrasAllowed=true", i, surface, wantSurfaceIDs[i])
		}
	}
	if p.Activation.HandlersEnabled || !p.Activation.Experimental || !p.Activation.FailClosed || p.Activation.SystemRegistration {
		t.Fatalf("activation must be disabled/experimental/fail-closed: %+v", p.Activation)
	}

	// Command metadata, IDs, legacy split and labels.
	if len(p.Commands) != 20 {
		t.Fatalf("commands=%d want 20", len(p.Commands))
	}
	wantIDs := shellbridge.CommandIDs()
	bridge := shellbridge.Commands()
	legacy := 0
	for i, cmd := range p.Commands {
		if cmd.ID != wantIDs[i] {
			t.Errorf("command[%d]=%q want %q", i, cmd.ID, wantIDs[i])
		}
		if cmd.Order != i+1 || cmd.LegacyOnly != bridge[i].LegacyOnly || !cmd.RuntimeGated {
			t.Errorf("command %s order=%d legacy=%v bridgeLegacy=%v runtimeGated=%v", cmd.ID, cmd.Order, cmd.LegacyOnly, bridge[i].LegacyOnly, cmd.RuntimeGated)
		}
		if cmd.LegacyOnly {
			legacy++
		}
		if cmd.Label.En == "" || cmd.Label.ZhHans == "" {
			t.Errorf("%s: incomplete label %+v", cmd.ID, cmd.Label)
		}
		wantPlaceholders := 0
		if cmd.LabelArgument != string(command.ShellLabelArgumentNone) {
			wantPlaceholders = 1
			if cmd.LabelFallback.En == "" || cmd.LabelFallback.ZhHans == "" {
				t.Errorf("%s: missing fallback %+v", cmd.ID, cmd.LabelFallback)
			}
		}
		if strings.Count(cmd.Label.En, "%s") != wantPlaceholders || strings.Count(cmd.Label.ZhHans, "%s") != wantPlaceholders {
			t.Errorf("%s: placeholder mismatch en=%q zh=%q arg=%s", cmd.ID, cmd.Label.En, cmd.Label.ZhHans, cmd.LabelArgument)
		}
		switch command.ShellSelection(cmd.Selection) {
		case command.ShellSelectionAny, command.ShellSelectionAllArchives, command.ShellSelectionSingleArchive, command.ShellSelectionSingleRegularFile:
		default:
			t.Errorf("%s: invalid selection %q", cmd.ID, cmd.Selection)
		}
	}
	if legacy != 3 {
		t.Errorf("legacy commands=%d want 3", legacy)
	}
	if records := command.ShellCommands(); len(records) != len(p.Commands) {
		t.Errorf("command metadata count=%d payload=%d", len(records), len(p.Commands))
	}
	groupLabels := map[string]bool{}
	for _, group := range p.Groups {
		if group.Label.En == "" || group.Label.ZhHans == "" {
			t.Errorf("group %s: incomplete label", group.ID)
		}
		groupLabels[group.ID] = true
	}
	for _, cmd := range p.Commands {
		if !groupLabels[cmd.Group] {
			t.Errorf("%s references unknown group %q", cmd.ID, cmd.Group)
		}
	}

	// Open types are a legacy schema table, not compression formats or availability.
	catalogOpenTypes := archive.OpenTypes()
	if len(p.OpenTypes) != 8 || len(catalogOpenTypes) != 8 {
		t.Fatalf("open types=%d catalog=%d want 8", len(p.OpenTypes), len(catalogOpenTypes))
	}
	verifiedTrue, verifiedFalse := 0, 0
	for i, openType := range p.OpenTypes {
		if openType.Value != catalogOpenTypes[i].Value || openType.Verified != catalogOpenTypes[i].Verified ||
			openType.Format != string(catalogOpenTypes[i].Format) || !openType.RuntimeGated {
			t.Errorf("open type[%d]=%+v catalog=%+v", i, openType, catalogOpenTypes[i])
		}
		if openType.Label.En == "" || openType.Label.ZhHans == "" {
			t.Errorf("open type %q: incomplete label", openType.Value)
		}
		if openType.Verified {
			verifiedTrue++
		} else {
			verifiedFalse++
		}
	}
	if verifiedTrue == 0 || verifiedFalse == 0 {
		t.Errorf("open type static verified flags are all the same: true=%d false=%d", verifiedTrue, verifiedFalse)
	}
	for _, value := range []string{"*", "#", "#:e"} {
		for _, openType := range p.OpenTypes {
			if openType.Value == value && openType.Verified {
				t.Errorf("open type %q must remain statically unverified", value)
			}
		}
	}

	// Association materials: catalog-readable extension coverage, runtime read
	// format candidates, no default, no UTI export.
	a := p.Associations
	if a.Role != "Viewer" || a.HandlerRank != "Alternate" || len(a.ExportedUTIs) != 0 ||
		a.SystemHandlerChanges != "none" || a.UsesMyGoFileAssociationConfig || a.RegistrationEnabled ||
		!a.Experimental || !a.FailClosed || !a.RuntimeGated {
		t.Fatalf("association invariants violated: %+v", a)
	}
	allDocs := make([]documentTypeSpec, 0, len(a.DocumentTypes)+len(a.RuntimeDocumentTypes)+len(a.SharedDocumentTypes))
	allDocs = append(allDocs, a.DocumentTypes...)
	allDocs = append(allDocs, a.RuntimeDocumentTypes...)
	allDocs = append(allDocs, a.SharedDocumentTypes...)
	docFormats := map[archive.Format]bool{}
	seenNames := map[string]bool{}
	var flattened []string
	seenExt := map[string]bool{}
	utiByFormat := map[archive.Format]string{}
	for _, doc := range allDocs {
		format := archive.Format(doc.Format)
		if doc.Role != "Viewer" || doc.HandlerRank != "Alternate" || !doc.RegisteredReadable || !doc.RuntimeGated || !doc.ExecutionGated || doc.DocumentTypeName == "" {
			t.Errorf("document type %q has invalid fields: %+v", doc.Format, doc)
		}
		if seenNames[doc.DocumentTypeName] {
			t.Errorf("duplicate document type name %q", doc.DocumentTypeName)
		}
		seenNames[doc.DocumentTypeName] = true
		if doc.CatalogReadable {
			profile, ok := archive.DefaultCatalog().FormatProfile(format)
			if !ok || !profile.Readable {
				t.Errorf("document type %q is not catalog-readable", doc.Format)
			}
			if doc.Format == "" || doc.Candidates != nil {
				t.Errorf("static document type %q carries runtime-only fields", doc.Format)
			}
			docFormats[format] = true
		} else if doc.Format == "" {
			if len(doc.Candidates) != len(doc.Extensions) || len(doc.Candidates) == 0 {
				t.Errorf("shared document type has candidates=%d extensions=%d", len(doc.Candidates), len(doc.Extensions))
			}
			for i, candidate := range doc.Candidates {
				if candidate.Extension != doc.Extensions[i] || len(candidate.CandidateFormats) < 2 || candidate.StaticOwner != "" {
					t.Errorf("shared candidate[%d]=%+v", i, candidate)
				}
			}
		} else if doc.Candidates != nil {
			t.Errorf("runtime format document type %q carries shared candidates", doc.Format)
		}
		if doc.UTI != "" {
			if !doc.CatalogReadable {
				t.Errorf("non-catalog document type %q carries UTI %q", doc.Format, doc.UTI)
			}
			utiByFormat[format] = doc.UTI
		}
		if doc.UTI == "" && len(doc.Extensions) == 0 {
			t.Errorf("document type %q has neither UTI nor extension fallback", doc.Format)
		}
		for _, ext := range doc.Extensions {
			if !simpleExtension(ext) {
				t.Errorf("document type %q has non-simple extension %q", doc.Format, ext)
			}
			if seenExt[ext] {
				t.Errorf("duplicate extension %q", ext)
			}
			seenExt[ext] = true
			flattened = append(flattened, ext)
		}
	}
	if !reflect.DeepEqual(flattened, a.ReadableExtensions) {
		t.Errorf("readableExtensions=%v flattened documents=%v", a.ReadableExtensions, flattened)
	}
	for _, ext := range appui.ShellOpenFilterExtensions() {
		if !seenExt[ext] {
			t.Errorf("UI open filter extension %q is missing from generated catalog-readable set", ext)
		}
	}
	for _, profile := range archive.DefaultCatalog().FormatProfiles() {
		if !profile.Readable {
			continue
		}
		if profile.Format == archive.FormatRar5 {
			if !docFormats[archive.FormatRar] {
				t.Errorf("readable RAR5 is not covered by the shared RAR document type")
			}
			continue
		}
		if !docFormats[profile.Format] {
			t.Errorf("readable catalog format %q has no document type", profile.Format)
		}
	}
	wantUTIs := map[archive.Format]string{
		archive.Format7z:    "org.7-zip.7-zip-archive",
		archive.FormatZip:   "public.zip-archive",
		archive.FormatGZip:  "org.gnu.gnu-zip-archive",
		archive.FormatBZip2: "public.bzip2-archive",
		archive.FormatXZ:    "org.tukaani.xz-archive",
		archive.FormatTar:   "public.tar-archive",
	}
	if !reflect.DeepEqual(utiByFormat, wantUTIs) {
		t.Errorf("known UTI map=%v want=%v", utiByFormat, wantUTIs)
	}
	rarDoc := documentTypeSpec{}
	for _, doc := range allDocs {
		if doc.Format == string(archive.FormatRar) {
			rarDoc = doc
		}
	}
	if rarDoc.UTI != "" || strings.Join(rarDoc.Extensions, ",") != "rar,r00" {
		t.Errorf("RAR must use portable extension fallback: %+v", rarDoc)
	}

	// The pure macOS fragment must match associations exactly and carry no extra keys.
	var fragment struct {
		DocumentTypes []map[string]any `json:"CFBundleDocumentTypes"`
	}
	if err := json.Unmarshal(data[generatedDir+"/macos-document-types.json"], &fragment); err != nil {
		t.Fatalf("parse macos-document-types.json: %v", err)
	}
	if len(fragment.DocumentTypes) != len(allDocs) {
		t.Fatalf("mac document types=%d associations=%d", len(fragment.DocumentTypes), len(allDocs))
	}
	for i, doc := range allDocs {
		entry := fragment.DocumentTypes[i]
		if entry["CFBundleTypeName"] != doc.DocumentTypeName || entry["CFBundleTypeRole"] != "Viewer" || entry["LSHandlerRank"] != "Alternate" {
			t.Errorf("mac document[%d] base fields=%v", i, entry)
		}
		_, hasUTI := entry["LSItemContentTypes"]
		_, hasExt := entry["CFBundleTypeExtensions"]
		if doc.UTI != "" {
			if !hasUTI || hasExt {
				t.Errorf("mac document %q must use only LSItemContentTypes: %v", doc.Format, entry)
			}
			if got := entry["LSItemContentTypes"]; !reflect.DeepEqual(got, []any{doc.UTI}) {
				t.Errorf("mac document %q UTI=%v want [%s]", doc.Format, got, doc.UTI)
			}
		} else {
			if hasUTI || !hasExt {
				t.Errorf("mac document %q must use only CFBundleTypeExtensions: %v", doc.Format, entry)
			}
			want := make([]any, len(doc.Extensions))
			for j, ext := range doc.Extensions {
				want[j] = ext
			}
			if got := entry["CFBundleTypeExtensions"]; !reflect.DeepEqual(got, want) {
				t.Errorf("mac document %q extensions=%v want %v", doc.Format, got, want)
			}
		}
		if len(entry) != 4 {
			t.Errorf("mac document %q has unexpected keys: %v", doc.Format, entry)
		}
	}

	// associations.json carries the same manifest/version payload.
	var assocWrapper struct {
		Schema          string          `json:"schema"`
		V               int             `json:"v"`
		ManifestVersion string          `json:"manifestVersion"`
		Payload         json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(data[generatedDir+"/associations.json"], &assocWrapper); err != nil {
		t.Fatalf("parse associations.json: %v", err)
	}
	if assocWrapper.Schema != "mygozip.shell-associations" || assocWrapper.V != 1 || assocWrapper.ManifestVersion != wrapper.ManifestVersion {
		t.Errorf("associations wrapper=%+v", assocWrapper)
	}
	assocCanonical, err := canonicalJSON(a)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(assocCanonical, assocWrapper.Payload) {
		t.Error("associations.json payload is not the canonical associations object")
	}

	// Runtime metadata: every pinned snapshot format is reported, shared
	// extensions keep all candidate formats, and metadata read registration is
	// separate from the execution gate. Counts come from the pinned catalog,
	// not from a hand-maintained subset.
	runtimeInput, err := loadRuntimeInput(root)
	if err != nil {
		t.Fatalf("load pinned runtime input: %v", err)
	}
	rt := p.Runtime
	if !reflect.DeepEqual(rt.Provenance, runtimeInput.provenance) {
		t.Errorf("payload runtime provenance drifted: %+v", rt.Provenance)
	}
	if rt.Provenance.Snapshot.Formats != 82 || rt.Provenance.Snapshot.Codecs != 36 || rt.Provenance.Snapshot.Hashers != 47 {
		t.Errorf("pinned production snapshot counts=%d/%d/%d want 82/36/47", rt.Provenance.Snapshot.Formats, rt.Provenance.Snapshot.Codecs, rt.Provenance.Snapshot.Hashers)
	}
	catSummary := runtimeInput.catalog.Summary
	if rt.Summary.TotalFormats != catSummary.TotalFormats || rt.Summary.MappedFormats != catSummary.MappedFormats ||
		rt.Summary.ReadableFormats != catSummary.ReadableFormats || rt.Summary.ExcludedFormats != catSummary.ExcludedFormats ||
		rt.Summary.AssociationFormats != catSummary.AssociationFormats || rt.Summary.DocumentTypeFormats != catSummary.DocumentTypeFormats ||
		rt.Summary.SharedDocumentTypes != catSummary.SharedDocumentTypes || rt.Summary.IsolatedExtensions != catSummary.IsolatedExtensions ||
		rt.Summary.SharedExtensions != catSummary.SharedExtensions || rt.Summary.EligibleExtensions != catSummary.EligibleExtensions ||
		rt.Summary.RejectedExtensions != catSummary.RejectedExtensions || rt.Summary.HandlerProfile != runtimeHandlerProfile {
		t.Errorf("runtime summary drifted: %+v vs %+v", rt.Summary, catSummary)
	}
	if len(rt.Formats) != len(runtimeInput.catalog.Formats) || rt.Summary.TotalFormats != len(rt.Formats) {
		t.Fatalf("runtime report formats=%d catalog=%d total=%d", len(rt.Formats), len(runtimeInput.catalog.Formats), rt.Summary.TotalFormats)
	}
	if rt.Summary.MappedFormats != rt.Summary.TotalFormats || rt.Summary.ReadableFormats != rt.Summary.TotalFormats {
		t.Errorf("pinned production snapshot is not fully mapped/readable: %+v", rt.Summary)
	}
	reportedNames := map[string]bool{}
	rejectedTotal := 0
	for i, entry := range runtimeInput.catalog.Formats {
		report := rt.Formats[i]
		if report.Name != entry.RuntimeName || report.Format != string(entry.Format) || report.AssociationFormat != string(entry.AssociationFormat) {
			t.Errorf("runtime report[%d]=%+v catalog=%+v", i, report, entry)
		}
		if reportedNames[report.Name] {
			t.Errorf("runtime report repeats format name %q", report.Name)
		}
		reportedNames[report.Name] = true
		if report.Readable != entry.Readable || report.RegisteredReadable != entry.Readable || !report.ExecutionGated {
			t.Errorf("runtime report %q flags=%+v", report.Name, report)
		}
		wantProfile := "none"
		if entry.Readable {
			wantProfile = runtimeHandlerProfile
		}
		if report.HandlerProfile != wantProfile {
			t.Errorf("runtime report %q handlerProfile=%q want %q", report.Name, report.HandlerProfile, wantProfile)
		}
		if report.ExtensionEligible != (len(entry.Extensions)+len(entry.SharedExtensions) > 0) {
			t.Errorf("runtime report %q extensionEligible=%v extensions=%d shared=%d", report.Name, report.ExtensionEligible, len(entry.Extensions), len(entry.SharedExtensions))
		}
		if !reflect.DeepEqual(report.Extensions, append([]string{}, entry.Extensions...)) ||
			!reflect.DeepEqual(report.SharedExtensions, append([]string{}, entry.SharedExtensions...)) {
			t.Errorf("runtime report %q extensions drifted: %+v vs %+v", report.Name, report, entry)
		}
		for _, rejection := range report.Rejected {
			rejectedTotal++
			if rejection.Reason != archive.RuntimeExtensionReasonInvalidSimpleToken || simpleExtension(rejection.Extension) {
				t.Errorf("runtime report %q rejected invalid token %q reason %q", report.Name, rejection.Extension, rejection.Reason)
			}
		}
	}
	for _, format := range rt.Formats {
		if !reportedNames[format.Name] {
			t.Errorf("runtime format %q missing from report", format.Name)
		}
	}
	if rejectedTotal != rt.Summary.RejectedExtensions {
		t.Errorf("reported rejected tokens=%d summary=%d", rejectedTotal, rt.Summary.RejectedExtensions)
	}
	if len(rt.Shared) != catSummary.SharedExtensions {
		t.Errorf("runtime shared candidates=%d summary=%d", len(rt.Shared), catSummary.SharedExtensions)
	}
	for _, shared := range rt.Shared {
		if !simpleExtension(shared.Extension) || len(shared.CandidateFormats) < 2 {
			t.Errorf("runtime shared candidate=%+v", shared)
		}
		for i, candidate := range shared.CandidateFormats {
			if candidate == "" || indexOfString(shared.CandidateFormats, candidate) != i {
				t.Errorf("runtime shared candidate %q has duplicate/empty format %q", shared.Extension, candidate)
			}
		}
		if !seenExt[shared.Extension] {
			t.Errorf("runtime shared candidate %q is not registered", shared.Extension)
		}
	}
	if rt.Summary.IsolatedExtensions != catSummary.IsolatedExtensions || rt.Summary.EligibleExtensions != len(a.ReadableExtensions) {
		t.Errorf("extension counts isolated=%d eligible=%d readable=%d", rt.Summary.IsolatedExtensions, rt.Summary.EligibleExtensions, len(a.ReadableExtensions))
	}
	if len(a.DocumentTypes)+len(a.RuntimeDocumentTypes) != rt.Summary.DocumentTypeFormats {
		t.Errorf("format document types=%d summary=%d", len(a.DocumentTypes)+len(a.RuntimeDocumentTypes), rt.Summary.DocumentTypeFormats)
	}
	if len(a.SharedDocumentTypes) != rt.Summary.SharedDocumentTypes {
		t.Errorf("shared document types=%d summary=%d", len(a.SharedDocumentTypes), rt.Summary.SharedDocumentTypes)
	}

	// Windows identity is copied from the single source file and linked through all tables.
	identityData, err := os.ReadFile(filepath.Join(root, identityRelPath))
	if err != nil {
		t.Fatal(err)
	}
	var sourceIdentity windowsIdentity
	if err := json.Unmarshal(identityData, &sourceIdentity); err != nil {
		t.Fatal(err)
	}
	if p.WindowsIdentity != sourceIdentity {
		t.Errorf("payload identity=%+v source=%+v", p.WindowsIdentity, sourceIdentity)
	}
	header := string(data[generatedDir+"/shell_menu_win.h"])
	swift := string(data[generatedDir+"/ShellCommands.generated.swift"])
	for _, text := range []string{header, swift, string(data[generatedDir+"/associations.json"])} {
		if !strings.Contains(text, wrapper.ManifestVersion) {
			t.Error("manifestVersion is not linked into every native/association artifact")
		}
	}
	for _, text := range []string{header, swift, string(manifestBytes)} {
		if !strings.Contains(text, sourceIdentity.LegacyContextMenuClsid) || !strings.Contains(text, sourceIdentity.ModernExplorerCommandClsid) {
			t.Error("Windows identity GUIDs are not linked into every artifact that carries identity")
		}
	}
	if !strings.HasPrefix(header, "// Code generated") || !strings.Contains(header, "namespace mygozip::shell") || !strings.Contains(header, "kCommands[]") {
		t.Error("C++ header contract markers missing")
	}
	if !strings.Contains(swift, "enum ShellManifest") || !strings.Contains(swift, "static let commands: [Command]") ||
		!strings.Contains(swift, "static let runtimeDocumentTypes: [AssociationDocument]") ||
		!strings.Contains(swift, "static let sharedDocumentTypes: [AssociationDocument]") ||
		!strings.Contains(swift, "static let sharedExtensions: [SharedExtension]") {
		t.Error("Swift table contract markers missing")
	}
	for i := 0; i < len(data[generatedDir+"/shell_menu_win.h"]); i++ {
		if data[generatedDir+"/shell_menu_win.h"][i] >= 0x80 {
			t.Fatal("C++ header is not ASCII-only")
		}
	}

	// Ambient data, timestamps, absolute host paths and default/export declarations are forbidden.
	uuids := []string{sourceIdentity.LegacyContextMenuClsid, sourceIdentity.ModernExplorerCommandClsid}
	for path, content := range data {
		text := string(content)
		if strings.Contains(text, root) || strings.Contains(text, "/Users/") {
			t.Errorf("%s contains an absolute host path", path)
		}
		if regexp.MustCompile(`20[0-9]{2}-[0-9]{2}-[0-9]{2}`).MatchString(text) {
			t.Errorf("%s contains a date/timestamp", path)
		}
		if strings.Contains(text, "UTExportedTypeDeclarations") || strings.Contains(text, "UTImportedTypeDeclarations") ||
			strings.Contains(text, "fileAssociations") || strings.Contains(text, "LSHandlerRank=Default") || strings.Contains(text, "Default") {
			t.Errorf("%s contains forbidden default/export/fileAssociations material", path)
		}
		for _, guid := range uuids {
			if strings.Contains(text, guid) && path != generatedDir+"/shell-menu.json" && path != generatedDir+"/shell_menu_win.h" &&
				path != generatedDir+"/ShellCommands.generated.swift" && path != generatedDir+"/associations.json" {
				t.Errorf("%s unexpectedly embeds Windows identity", path)
			}
		}
	}
}

func TestRepeatGenerationIsByteIdentical(t *testing.T) {
	root := testRoot(t)
	first, err := generate(root)
	if err != nil {
		t.Fatal(err)
	}
	second, err := generate(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != len(second) {
		t.Fatalf("file counts differ: %d vs %d", len(first), len(second))
	}
	for i := range first {
		if first[i].Path != second[i].Path {
			t.Fatalf("file[%d] path=%q vs %q", i, first[i].Path, second[i].Path)
		}
		if !bytes.Equal(first[i].Data, second[i].Data) {
			t.Errorf("%s changed between identical generator runs", first[i].Path)
		}
		if len(first[i].Data) == 0 || first[i].Data[len(first[i].Data)-1] != '\n' {
			t.Errorf("%s must end with one LF", first[i].Path)
		}
	}
}

func TestCommittedGeneratedFilesMatchGenerator(t *testing.T) {
	root := testRoot(t)
	files, err := generate(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		path := filepath.Join(root, filepath.FromSlash(file.Path))
		committed, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v (run go run ./cmd/shellmanifest)", file.Path, err)
		}
		if !bytes.Equal(committed, file.Data) {
			t.Errorf("%s is stale (run go run ./cmd/shellmanifest)", file.Path)
		}
	}
}

func TestIdentityValidationAndCheckMode(t *testing.T) {
	root := testRoot(t)
	valid, err := os.ReadFile(filepath.Join(root, identityRelPath))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		body string
	}{
		{"missing", ""},
		{"malformed", "{"},
		{"uppercase uuid", strings.Replace(string(valid), "b943b142-32e7-4894-b9d9-e9845d0f31d7", "B943B142-32E7-4894-B9D9-E9845D0F31D7", 1)},
		{"wrong schema", strings.Replace(string(valid), `"schemaVersion": 1`, `"schemaVersion": 2`, 1)},
		{"unknown field", strings.Replace(string(valid), `"schemaVersion": 1,`, `"schemaVersion": 1, "extra": true,`, 1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			temp := preparePinnedTempRoot(t, root)
			if tc.body != "" {
				if err := os.WriteFile(filepath.Join(temp, identityRelPath), []byte(tc.body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := generate(temp); err == nil {
				t.Fatalf("generate accepted invalid identity case %q", tc.name)
			}
		})
	}

	temp := preparePinnedTempRoot(t, root)
	if err := os.WriteFile(filepath.Join(temp, identityRelPath), valid, 0o644); err != nil {
		t.Fatal(err)
	}
	files, err := generate(temp)
	if err != nil {
		t.Fatalf("generate valid temp root: %v", err)
	}
	if err := writeGenerated(temp, files); err != nil {
		t.Fatalf("writeGenerated: %v", err)
	}
	if err := checkGenerated(temp, files); err != nil {
		t.Fatalf("checkGenerated fresh output: %v", err)
	}
	stalePath := filepath.Join(temp, filepath.FromSlash(files[0].Path))
	if err := os.WriteFile(stalePath, append(files[0].Data, ' '), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkGenerated(temp, files); err == nil {
		t.Fatal("checkGenerated accepted stale output")
	}
}

func indexOfString(list []string, value string) int {
	for i, item := range list {
		if item == value {
			return i
		}
	}
	return -1
}

func copyTestFile(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// preparePinnedTempRoot creates a throwaway workspace containing only the
// pinned public inputs: the two runtime JSON files, the source manifest and
// the pinned source patches. The identity is intentionally left absent so
// tests can exercise missing/invalid identity cases.
func preparePinnedTempRoot(t *testing.T, root string) string {
	t.Helper()
	temp := t.TempDir()
	for _, rel := range []string{runtimeCapabilitiesRel, runtimeProvenanceRel, runtimeSourceManifestRel} {
		copyTestFile(t, filepath.Join(root, filepath.FromSlash(rel)), filepath.Join(temp, filepath.FromSlash(rel)))
	}
	patchFiles, err := filepath.Glob(filepath.Join(root, "native", "patches", "*.patch"))
	if err != nil {
		t.Fatal(err)
	}
	if len(patchFiles) == 0 {
		t.Fatal("no pinned source patches found")
	}
	for _, patch := range patchFiles {
		copyTestFile(t, patch, filepath.Join(temp, "native", "patches", filepath.Base(patch)))
	}
	if err := os.MkdirAll(filepath.Join(temp, "native", "shell", "windows"), 0o755); err != nil {
		t.Fatal(err)
	}
	return temp
}
