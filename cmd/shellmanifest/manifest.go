package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/integration"
	"mygozip/internal/shellbridge"
	appui "mygozip/internal/ui"
)

const (
	generatedDir                  = "native/shell/generated"
	identityRelPath               = "native/shell/windows/identity.json"
	runtimeInputDir               = "native/shell/runtime"
	runtimeCapabilitiesRel        = "native/shell/runtime/capabilities.json"
	runtimeProvenanceRel          = "native/shell/runtime/provenance.json"
	runtimeSourceManifestRel      = "native/worker/manifest_source.json"
	runtimePatchRootRel           = "native"
	runtimeProvenanceSchema       = "mygozip.runtime-shell-source"
	runtimeHandlerProfile         = "read-only"
	manifestSchema                = "mygozip.shell-manifest"
	manifestSchemaV               = 1
	maxRuntimeCapabilitiesBytes   = 512 << 10
	maxRuntimeProvenanceBytes     = 64 << 10
	maxRuntimeSourceBytes         = 256 << 10
	maxRuntimePatchBytes          = 8 << 20
	maxRuntimeFormats             = 256
	maxRuntimeCodecs              = 256
	maxRuntimeHashers             = 256
	maxRuntimeExtensionsPerFormat = 64
	maxRuntimeExtensionTokens     = 4096
)

var uuidPattern = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
var sha256Pattern = regexp.MustCompile("^[0-9a-f]{64}$")

type localizedLabel struct {
	En     string `json:"en"`
	ZhHans string `json:"zh-Hans"`
}

type tokenSpec struct {
	Version           int    `json:"version"`
	MaxTokenASCII     int    `json:"maxTokenASCII"`
	MaxPayloadBytes   int    `json:"maxPayloadBytes"`
	MaxPaths          int    `json:"maxPaths"`
	MaxPathBytes      int    `json:"maxPathBytes"`
	MaxTotalPathBytes int    `json:"maxTotalPathBytes"`
	ParamsCommand     string `json:"paramsCommand"`
	ParamsKey         string `json:"paramsKey"`
	CWD               string `json:"cwd"`
}

type policySpec struct {
	Version                          int      `json:"version"`
	MaxBytes                         int      `json:"maxBytes"`
	Languages                        []string `json:"languages"`
	InitialLegacyExtras              bool     `json:"initialLegacyExtras"`
	LegacyExtrasAppliesToAllSurfaces bool     `json:"legacyExtrasAppliesToAllSurfaces"`
}

type surfaceSpec struct {
	ID                  string `json:"id"`
	LegacyExtrasAllowed bool   `json:"legacyExtrasAllowed"`
}

type activationSpec struct {
	HandlersEnabled    bool   `json:"handlersEnabled"`
	Experimental       bool   `json:"experimental"`
	FailClosed         bool   `json:"failClosed"`
	SystemRegistration bool   `json:"systemRegistration"`
	Evidence           string `json:"evidence"`
}

type groupSpec struct {
	ID              string         `json:"id"`
	Order           int            `json:"order"`
	SeparatorBefore bool           `json:"separatorBefore"`
	Label           localizedLabel `json:"label"`
}

type commandSpec struct {
	ID            string         `json:"id"`
	Group         string         `json:"group"`
	Order         int            `json:"order"`
	LegacyOnly    bool           `json:"legacyOnly"`
	Params        string         `json:"params"`
	Selection     string         `json:"selection"`
	LabelArgument string         `json:"labelArgument"`
	LabelFallback localizedLabel `json:"labelFallback"`
	RuntimeGated  bool           `json:"runtimeGated"`
	Label         localizedLabel `json:"label"`
}

type openTypeSpec struct {
	Value        string         `json:"value"`
	Format       string         `json:"format"`
	Verified     bool           `json:"verified"`
	RuntimeGated bool           `json:"runtimeGated"`
	Label        localizedLabel `json:"label"`
}

type documentTypeSpec struct {
	Format             string                          `json:"format"`
	DocumentTypeName   string                          `json:"documentTypeName"`
	Extensions         []string                        `json:"extensions"`
	UTI                string                          `json:"uti"`
	Role               string                          `json:"role"`
	HandlerRank        string                          `json:"handlerRank"`
	CatalogReadable    bool                            `json:"catalogReadable"`
	RuntimeGated       bool                            `json:"runtimeGated"`
	RegisteredReadable bool                            `json:"registeredReadable"`
	ExecutionGated     bool                            `json:"executionGated"`
	Candidates         []runtimeExtensionCandidateSpec `json:"candidates,omitempty"`
}

type runtimeExtensionCandidateSpec struct {
	Extension        string   `json:"extension"`
	CandidateFormats []string `json:"candidateFormats"`
	StaticOwner      string   `json:"staticOwner"`
}

type associationSpec struct {
	Role                          string             `json:"role"`
	HandlerRank                   string             `json:"handlerRank"`
	ExportedUTIs                  []string           `json:"exportedUTIs"`
	SystemHandlerChanges          string             `json:"systemHandlerChanges"`
	UsesMyGoFileAssociationConfig bool               `json:"usesMyGoFileAssociationConfig"`
	RegistrationEnabled           bool               `json:"registrationEnabled"`
	Experimental                  bool               `json:"experimental"`
	FailClosed                    bool               `json:"failClosed"`
	RuntimeGated                  bool               `json:"runtimeGated"`
	ReadableExtensions            []string           `json:"readableExtensions"`
	DocumentTypes                 []documentTypeSpec `json:"documentTypes"`
	RuntimeDocumentTypes          []documentTypeSpec `json:"runtimeDocumentTypes"`
	SharedDocumentTypes           []documentTypeSpec `json:"sharedDocumentTypes"`
}

type runtimeSnapshotSpec struct {
	Path         string `json:"path"`
	SHA256       string `json:"sha256"`
	Formats      int    `json:"formats"`
	Codecs       int    `json:"codecs"`
	Hashers      int    `json:"hashers"`
	Production   bool   `json:"production"`
	Experimental bool   `json:"experimental"`
}

type runtimePatchPin struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

type runtimeSourceSpec struct {
	ManifestPath         string            `json:"manifestPath"`
	ManifestSHA256       string            `json:"manifestSha256"`
	UpstreamRepository   string            `json:"upstreamRepository"`
	UpstreamTag          string            `json:"upstreamTag"`
	UpstreamTagObject    string            `json:"upstreamTagObject"`
	UpstreamCommit       string            `json:"upstreamCommit"`
	DependencyName       string            `json:"dependencyName"`
	DependencyRepository string            `json:"dependencyRepository"`
	DependencyCommit     string            `json:"dependencyCommit"`
	Patches              []runtimePatchPin `json:"patches"`
}

type runtimeArtifactPin struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type runtimeWorkerSpec struct {
	ProtocolVersion int                  `json:"protocolVersion"`
	ABIVersion      int                  `json:"abiVersion"`
	Artifacts       []runtimeArtifactPin `json:"artifacts"`
}

type runtimeProvenanceSpec struct {
	Schema        string              `json:"schema"`
	SchemaVersion int                 `json:"schemaVersion"`
	Snapshot      runtimeSnapshotSpec `json:"snapshot"`
	Source        runtimeSourceSpec   `json:"source"`
	Worker        runtimeWorkerSpec   `json:"worker"`
}

type runtimeSummarySpec struct {
	TotalFormats        int    `json:"totalFormats"`
	MappedFormats       int    `json:"mappedFormats"`
	ReadableFormats     int    `json:"readableFormats"`
	ExcludedFormats     int    `json:"excludedFormats"`
	AssociationFormats  int    `json:"associationFormats"`
	DocumentTypeFormats int    `json:"documentTypeFormats"`
	SharedDocumentTypes int    `json:"sharedDocumentTypes"`
	IsolatedExtensions  int    `json:"isolatedExtensions"`
	SharedExtensions    int    `json:"sharedExtensions"`
	EligibleExtensions  int    `json:"eligibleExtensions"`
	RejectedExtensions  int    `json:"rejectedExtensions"`
	HandlerProfile      string `json:"handlerProfile"`
}

type runtimeRejectionSpec struct {
	Extension string `json:"extension"`
	Reason    string `json:"reason"`
}

type runtimeFormatSpec struct {
	Name               string                 `json:"name"`
	Format             string                 `json:"format"`
	AssociationFormat  string                 `json:"associationFormat"`
	Readable           bool                   `json:"readable"`
	RegisteredReadable bool                   `json:"registeredReadable"`
	ExecutionGated     bool                   `json:"executionGated"`
	ExtensionEligible  bool                   `json:"extensionEligible"`
	HandlerProfile     string                 `json:"handlerProfile"`
	Extensions         []string               `json:"extensions"`
	SharedExtensions   []string               `json:"sharedExtensions"`
	Rejected           []runtimeRejectionSpec `json:"rejected"`
}

type runtimeSharedSpec struct {
	Extension        string   `json:"extension"`
	CandidateFormats []string `json:"candidateFormats"`
	StaticOwner      string   `json:"staticOwner"`
}

type runtimeSpec struct {
	Provenance runtimeProvenanceSpec `json:"provenance"`
	Summary    runtimeSummarySpec    `json:"summary"`
	Formats    []runtimeFormatSpec   `json:"formats"`
	Shared     []runtimeSharedSpec   `json:"sharedExtensions"`
}

type windowsIdentity struct {
	SchemaVersion              int    `json:"schemaVersion"`
	LegacyContextMenuClsid     string `json:"legacyContextMenuClsid"`
	ModernExplorerCommandClsid string `json:"modernExplorerCommandClsid"`
}

type payload struct {
	SchemaVersion   int             `json:"schemaVersion"`
	Token           tokenSpec       `json:"token"`
	Policy          policySpec      `json:"policy"`
	Surfaces        []surfaceSpec   `json:"surfaces"`
	Activation      activationSpec  `json:"activation"`
	Groups          []groupSpec     `json:"groups"`
	Commands        []commandSpec   `json:"commands"`
	OpenTypes       []openTypeSpec  `json:"openTypes"`
	Associations    associationSpec `json:"associations"`
	Runtime         runtimeSpec     `json:"runtime"`
	WindowsIdentity windowsIdentity `json:"windowsIdentity"`
}

type manifestWrapper struct {
	Schema          string  `json:"schema"`
	V               int     `json:"v"`
	ManifestVersion string  `json:"manifestVersion"`
	Payload         payload `json:"payload"`
}

type associationsWrapper struct {
	Schema          string          `json:"schema"`
	V               int             `json:"v"`
	ManifestVersion string          `json:"manifestVersion"`
	Payload         associationSpec `json:"payload"`
}

// documentTypeNames is presentation metadata only for the statically
// cataloged formats. Runtime-only formats derive a stable document type name
// from their first runtime format name; every name must stay unique.
var documentTypeNames = map[archive.Format]string{
	archive.Format7z:     "MyGoZip 7z Archive",
	archive.FormatZip:    "MyGoZip ZIP Archive",
	archive.FormatGZip:   "MyGoZip GZip Archive",
	archive.FormatBZip2:  "MyGoZip BZip2 Archive",
	archive.FormatXZ:     "MyGoZip xz Archive",
	archive.FormatTar:    "MyGoZip Tar Archive",
	archive.FormatWim:    "MyGoZip WIM Archive",
	archive.FormatRar:    "MyGoZip RAR Archive",
	archive.FormatZstd:   "MyGoZip Zstandard Archive",
	archive.FormatBrotli: "MyGoZip Brotli Archive",
	archive.FormatLZ4:    "MyGoZip LZ4 Archive",
	archive.FormatLZ5:    "MyGoZip LZ5 Archive",
	archive.FormatLizard: "MyGoZip Lizard Archive",
}

// knownSystemUTIs are the six Apple system-declared document types that can
// be used as Open With LSItemContentTypes without exporting or importing a
// UTI. RAR's third-party com.rarlab.rar-archive declaration is not an Apple
// base type and is deliberately not used; RAR uses portable extension
// fallback (rar/r00) like every other format without an Apple system UTI.
var knownSystemUTIs = map[archive.Format]string{
	archive.Format7z:    "org.7-zip.7-zip-archive",
	archive.FormatZip:   "public.zip-archive",
	archive.FormatGZip:  "org.gnu.gnu-zip-archive",
	archive.FormatBZip2: "public.bzip2-archive",
	archive.FormatXZ:    "org.tukaani.xz-archive",
	archive.FormatTar:   "public.tar-archive",
}

var runtimeRequiredArtifacts = []string{
	"bin/engine-worker",
	"bin/NanaZip.Core.so",
	"bin/NanaZip.ZS.Codecs.so",
	"bin/NanaZip.Codecs.so",
}

func loadIdentity(root string) (windowsIdentity, error) {
	pathName := filepath.Join(root, identityRelPath)
	data, err := os.ReadFile(pathName)
	if err != nil {
		return windowsIdentity{}, fmt.Errorf("read Windows identity: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var identity windowsIdentity
	if err := dec.Decode(&identity); err != nil {
		return windowsIdentity{}, fmt.Errorf("parse Windows identity: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return windowsIdentity{}, fmt.Errorf("parse Windows identity: trailing data")
	}
	if identity.SchemaVersion != 1 {
		return windowsIdentity{}, fmt.Errorf("Windows identity: unsupported schemaVersion")
	}
	if !uuidPattern.MatchString(identity.LegacyContextMenuClsid) || !uuidPattern.MatchString(identity.ModernExplorerCommandClsid) {
		return windowsIdentity{}, fmt.Errorf("Windows identity: expected two lowercase hyphenated UUIDs")
	}
	return identity, nil
}

func shellParamName(kind shellbridge.ParamKind) (string, error) {
	switch kind {
	case shellbridge.ParamsNone:
		return string(command.ShellParamNone), nil
	case shellbridge.ParamsOpenType:
		return string(command.ShellParamOpenType), nil
	default:
		return "", fmt.Errorf("shellbridge: unknown parameter kind")
	}
}

func validateShellSources() error {
	records := command.ShellCommands()
	bridge := shellbridge.Commands()
	if len(records) != 20 || len(bridge) != 20 {
		return fmt.Errorf("shell command count: metadata=%d bridge=%d want 20", len(records), len(bridge))
	}
	seen := make(map[command.ID]bool, len(records))
	legacyCount := 0
	for i, record := range records {
		if seen[record.ID] {
			return fmt.Errorf("duplicate shell command ID %q", record.ID)
		}
		seen[record.ID] = true
		if record.Order != i+1 {
			return fmt.Errorf("%s: order=%d want %d", record.ID, record.Order, i+1)
		}
		entry, ok := command.DefaultRegistry().Entry(record.ID)
		if !ok {
			return fmt.Errorf("%s: not in command registry", record.ID)
		}
		if entry.Kind != command.KindArchive {
			return fmt.Errorf("%s: registry kind=%s want archive", record.ID, entry.Kind)
		}
		if i >= len(bridge) {
			return fmt.Errorf("%s: missing shellbridge command", record.ID)
		}
		spec := bridge[i]
		if spec.ID != string(record.ID) {
			return fmt.Errorf("shellbridge order mismatch at %d: %q vs %q", i, spec.ID, record.ID)
		}
		if spec.LegacyOnly != record.LegacyOnly {
			return fmt.Errorf("%s: shellbridge legacy=%v metadata=%v", record.ID, spec.LegacyOnly, record.LegacyOnly)
		}
		paramName, err := shellParamName(spec.Params)
		if err != nil {
			return err
		}
		if paramName != string(record.Params) {
			return fmt.Errorf("%s: shellbridge params=%s metadata=%s", record.ID, paramName, record.Params)
		}
		if record.LegacyOnly {
			legacyCount++
		}
	}
	if legacyCount != 3 {
		return fmt.Errorf("legacy-only shell command count=%d want 3", legacyCount)
	}
	defaultIDs := integration.DefaultPolicyCommandIDs()
	legacyIDs := integration.LegacyPolicyCommandIDs()
	if len(defaultIDs)+len(legacyIDs) != 20 {
		return fmt.Errorf("integration policy IDs: default=%d legacy=%d want 20 total", len(defaultIDs), len(legacyIDs))
	}
	var wantDefault, wantLegacy []string
	for _, record := range records {
		if record.LegacyOnly {
			wantLegacy = append(wantLegacy, string(record.ID))
		} else {
			wantDefault = append(wantDefault, string(record.ID))
		}
	}
	if strings.Join(defaultIDs, "\x00") != strings.Join(wantDefault, "\x00") {
		return fmt.Errorf("integration default command IDs drift from shell metadata")
	}
	if strings.Join(legacyIDs, "\x00") != strings.Join(wantLegacy, "\x00") {
		return fmt.Errorf("integration legacy command IDs drift from shell metadata")
	}
	groups := command.ShellGroups()
	if len(groups) == 0 {
		return fmt.Errorf("shell metadata has no groups")
	}
	groupOrder := make(map[command.ShellGroupID]int, len(groups))
	for i, group := range groups {
		if group.Order != i+1 {
			return fmt.Errorf("group %s order=%d want %d", group.ID, group.Order, i+1)
		}
		groupOrder[group.ID] = group.Order
	}
	lastGroup := 0
	for _, record := range records {
		order, ok := groupOrder[record.Group]
		if !ok {
			return fmt.Errorf("%s: unknown group %q", record.ID, record.Group)
		}
		if order < lastGroup {
			return fmt.Errorf("%s: command order is not grouped", record.ID)
		}
		lastGroup = order
	}
	return nil
}

func validateLabelTemplates(record command.ShellCommand, label localizedLabel, fallback localizedLabel) error {
	if label.En == "" || label.ZhHans == "" {
		return fmt.Errorf("%s: missing localized label", record.ID)
	}
	wantPlaceholders := 0
	if record.LabelArgument != command.ShellLabelArgumentNone {
		wantPlaceholders = 1
		if fallback.En == "" || fallback.ZhHans == "" {
			return fmt.Errorf("%s: missing fallback label", record.ID)
		}
	} else if fallback.En != "" || fallback.ZhHans != "" {
		return fmt.Errorf("%s: unexpected fallback label", record.ID)
	}
	if strings.Count(label.En, "%s") != wantPlaceholders || strings.Count(label.ZhHans, "%s") != wantPlaceholders {
		return fmt.Errorf("%s: placeholder count mismatch: en=%d zh=%d want=%d", record.ID, strings.Count(label.En, "%s"), strings.Count(label.ZhHans, "%s"), wantPlaceholders)
	}
	if strings.Count(label.En, "%") != wantPlaceholders || strings.Count(label.ZhHans, "%") != wantPlaceholders {
		return fmt.Errorf("%s: unsupported percent expression in label", record.ID)
	}
	return nil
}

func buildCommands() ([]groupSpec, []commandSpec, error) {
	commandLabels := appui.ShellCommandLabels()
	groupLabels := appui.ShellGroupLabels()
	fallbackLabels := appui.ShellFallbackLabels()
	groups := command.ShellGroups()
	outGroups := make([]groupSpec, 0, len(groups))
	for _, group := range groups {
		label, ok := groupLabels[string(group.ID)]
		if !ok || label.En == "" || label.ZhHans == "" {
			return nil, nil, fmt.Errorf("group %s: missing localized label", group.ID)
		}
		outGroups = append(outGroups, groupSpec{
			ID: string(group.ID), Order: group.Order, SeparatorBefore: group.SeparatorBefore,
			Label: localizedLabel{En: label.En, ZhHans: label.ZhHans},
		})
	}
	records := command.ShellCommands()
	out := make([]commandSpec, 0, len(records))
	for _, record := range records {
		label, ok := commandLabels[string(record.ID)]
		if !ok {
			return nil, nil, fmt.Errorf("%s: missing UI label entry", record.ID)
		}
		fallback, ok := fallbackLabels[string(record.LabelArgument)]
		if !ok {
			return nil, nil, fmt.Errorf("%s: missing fallback entry for %q", record.ID, record.LabelArgument)
		}
		labelValue := localizedLabel{En: label.En, ZhHans: label.ZhHans}
		fallbackValue := localizedLabel{En: fallback.En, ZhHans: fallback.ZhHans}
		if err := validateLabelTemplates(record, labelValue, fallbackValue); err != nil {
			return nil, nil, err
		}
		out = append(out, commandSpec{
			ID: string(record.ID), Group: string(record.Group), Order: record.Order,
			LegacyOnly: record.LegacyOnly, Params: string(record.Params), Selection: string(record.Selection),
			LabelArgument: string(record.LabelArgument),
			LabelFallback: fallbackValue,
			RuntimeGated:  true,
			Label:         labelValue,
		})
	}
	return outGroups, out, nil
}

func buildOpenTypes() ([]openTypeSpec, error) {
	catalog := archive.OpenTypes()
	bridge := shellbridge.OpenTypes()
	if len(catalog) != 8 || len(bridge) != 8 {
		return nil, fmt.Errorf("open type count: catalog=%d bridge=%d want 8", len(catalog), len(bridge))
	}
	labels := appui.ShellOpenTypeLabels()
	out := make([]openTypeSpec, 0, len(catalog))
	for i, openType := range catalog {
		if bridge[i] != openType.Value {
			return nil, fmt.Errorf("open type order mismatch at %d: catalog=%q bridge=%q", i, openType.Value, bridge[i])
		}
		label, ok := labels[openType.Value]
		if !ok || label.En == "" || label.ZhHans == "" {
			return nil, fmt.Errorf("open type %q: missing localized label", openType.Value)
		}
		out = append(out, openTypeSpec{
			Value: openType.Value, Format: string(openType.Format), Verified: openType.Verified,
			RuntimeGated: true, Label: localizedLabel{En: label.En, ZhHans: label.ZhHans},
		})
	}
	return out, nil
}

func simpleExtension(ext string) bool {
	if ext == "" || strings.ToLower(ext) != ext {
		return false
	}
	for _, r := range ext {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

func runtimeDocumentTypeName(group archive.RuntimeExtensionGroup) (string, error) {
	if group.StaticCatalog {
		name, ok := documentTypeNames[group.Format]
		if !ok || name == "" {
			return "", fmt.Errorf("format %q: missing document type presentation name", group.Format)
		}
		return name, nil
	}
	if len(group.RuntimeNames) == 0 {
		return "", fmt.Errorf("runtime format %q: no runtime name for document type", group.Format)
	}
	return "MyGoZip " + group.RuntimeNames[0], nil
}

func buildAssociations(runtimeCatalog archive.RuntimeExtensionCatalog) (associationSpec, error) {
	catalog := archive.DefaultCatalog()
	profiles := catalog.FormatProfiles()
	readableProfiles := make(map[archive.Format]bool, len(profiles))
	for _, profile := range profiles {
		if profile.Readable {
			readableProfiles[profile.Format] = true
		}
	}
	if len(runtimeCatalog.Groups) == 0 {
		return associationSpec{}, fmt.Errorf("runtime extension catalog exposes no association groups")
	}
	covered := make(map[archive.Format]bool, len(runtimeCatalog.Groups))
	seenExt := make(map[string]bool)
	seenNames := make(map[string]bool)
	docTypes := make([]documentTypeSpec, 0)
	runtimeDocTypes := make([]documentTypeSpec, 0)
	namedStatic := make(map[archive.Format]bool)
	readableExtensions := make([]string, 0, 160)
	staticOrder := archive.ReadableFormatExtensions()
	staticIndex := 0
	for _, group := range runtimeCatalog.Groups {
		if covered[group.Format] {
			return associationSpec{}, fmt.Errorf("runtime extension catalog repeats format %q", group.Format)
		}
		covered[group.Format] = true
		if group.StaticCatalog {
			if staticIndex >= len(staticOrder) || staticOrder[staticIndex].Format != group.Format {
				return associationSpec{}, fmt.Errorf("static extension table order drift at %q", group.Format)
			}
			staticAliases := staticOrder[staticIndex].Extensions
			staticIndex++
			if len(group.Extensions) < len(staticAliases) {
				return associationSpec{}, fmt.Errorf("format %q: static aliases were dropped", group.Format)
			}
			for i, alias := range staticAliases {
				if group.Extensions[i] != alias {
					return associationSpec{}, fmt.Errorf("format %q: static alias %q is not preserved", group.Format, alias)
				}
			}
			profile, ok := catalog.FormatProfile(group.Format)
			if !ok || !profile.Readable {
				return associationSpec{}, fmt.Errorf("extension table format %q is not statically readable", group.Format)
			}
			namedStatic[group.Format] = true
		}
		if len(group.Extensions) == 0 {
			if group.StaticCatalog {
				return associationSpec{}, fmt.Errorf("static format %q: no simple extensions", group.Format)
			}
			continue
		}
		for _, ext := range group.Extensions {
			if !simpleExtension(ext) {
				return associationSpec{}, fmt.Errorf("format %q: invalid simple extension %q", group.Format, ext)
			}
			if seenExt[ext] {
				return associationSpec{}, fmt.Errorf("duplicate simple extension %q", ext)
			}
			seenExt[ext] = true
			readableExtensions = append(readableExtensions, ext)
		}
		name, err := runtimeDocumentTypeName(group)
		if err != nil {
			return associationSpec{}, err
		}
		if seenNames[name] {
			return associationSpec{}, fmt.Errorf("duplicate document type name %q", name)
		}
		seenNames[name] = true
		uti := ""
		if group.StaticCatalog {
			if known, ok := knownSystemUTIs[group.Format]; ok {
				if known == "" {
					return associationSpec{}, fmt.Errorf("format %q: empty known UTI", group.Format)
				}
				uti = known
			}
		}
		doc := documentTypeSpec{
			Format: string(group.Format), DocumentTypeName: name,
			Extensions: append([]string(nil), group.Extensions...), UTI: uti,
			Role: "Viewer", HandlerRank: "Alternate",
			CatalogReadable: group.StaticCatalog, RegisteredReadable: true,
			RuntimeGated: true, ExecutionGated: true,
		}
		if group.StaticCatalog {
			docTypes = append(docTypes, doc)
		} else {
			runtimeDocTypes = append(runtimeDocTypes, doc)
		}
	}
	sharedDocTypes := make([]documentTypeSpec, 0, 1)
	sharedExts := make([]string, 0)
	sharedCandidates := make([]runtimeExtensionCandidateSpec, 0)
	for _, candidate := range runtimeCatalog.Shared {
		if !simpleExtension(candidate.Extension) {
			return associationSpec{}, fmt.Errorf("shared extension candidate %q is not a simple extension", candidate.Extension)
		}
		if len(candidate.CandidateFormats) < 2 {
			return associationSpec{}, fmt.Errorf("shared extension candidate %q has fewer than two candidate formats", candidate.Extension)
		}
		entry := runtimeExtensionCandidateSpec{Extension: candidate.Extension, StaticOwner: string(candidate.StaticOwner)}
		seenCandidateFormats := make(map[archive.Format]bool, len(candidate.CandidateFormats))
		for _, format := range candidate.CandidateFormats {
			if format == "" || seenCandidateFormats[format] {
				return associationSpec{}, fmt.Errorf("shared extension candidate %q has an empty or duplicate candidate format", candidate.Extension)
			}
			seenCandidateFormats[format] = true
			entry.CandidateFormats = append(entry.CandidateFormats, string(format))
		}
		if candidate.StaticOwner != "" {
			// A static alias owner keeps the single registration; the candidate
			// set is still published for every other handler in the report.
			if !seenExt[candidate.Extension] {
				return associationSpec{}, fmt.Errorf("shared extension %q with static owner %q is not registered by the static alias table", candidate.Extension, candidate.StaticOwner)
			}
			continue
		}
		if seenExt[candidate.Extension] {
			return associationSpec{}, fmt.Errorf("duplicate simple extension %q", candidate.Extension)
		}
		seenExt[candidate.Extension] = true
		sharedExts = append(sharedExts, candidate.Extension)
		sharedCandidates = append(sharedCandidates, entry)
	}
	if len(sharedExts) > 0 {
		name := "MyGoZip Shared Archive Extensions"
		if seenNames[name] {
			return associationSpec{}, fmt.Errorf("duplicate document type name %q", name)
		}
		seenNames[name] = true
		sharedDocTypes = append(sharedDocTypes, documentTypeSpec{
			Format: "", DocumentTypeName: name,
			Extensions: append([]string(nil), sharedExts...), UTI: "",
			Role: "Viewer", HandlerRank: "Alternate",
			CatalogReadable: false, RegisteredReadable: true,
			RuntimeGated: true, ExecutionGated: true,
			Candidates: sharedCandidates,
		})
		readableExtensions = append(readableExtensions, sharedExts...)
	}
	if staticIndex != len(staticOrder) {
		return associationSpec{}, fmt.Errorf("static extension table has %d uncovered groups", len(staticOrder)-staticIndex)
	}
	if len(docTypes)+len(runtimeDocTypes) != runtimeCatalog.Summary.DocumentTypeFormats {
		return associationSpec{}, fmt.Errorf("runtime extension summary format documents=%d but built %d", runtimeCatalog.Summary.DocumentTypeFormats, len(docTypes)+len(runtimeDocTypes))
	}
	if len(sharedDocTypes) != runtimeCatalog.Summary.SharedDocumentTypes {
		return associationSpec{}, fmt.Errorf("runtime extension summary shared documents=%d but built %d", runtimeCatalog.Summary.SharedDocumentTypes, len(sharedDocTypes))
	}
	if len(documentTypeNames) != len(namedStatic) {
		return associationSpec{}, fmt.Errorf("document type names cover %d formats but catalog exposes %d", len(documentTypeNames), len(namedStatic))
	}
	if len(readableExtensions) != runtimeCatalog.Summary.EligibleExtensions {
		return associationSpec{}, fmt.Errorf("runtime extension summary eligible=%d but groups expose %d", runtimeCatalog.Summary.EligibleExtensions, len(readableExtensions))
	}
	for format := range readableProfiles {
		if format == archive.FormatRar5 {
			if !covered[archive.FormatRar] || !containsRuntimeDoc(docTypes, archive.FormatRar) {
				return associationSpec{}, fmt.Errorf("readable format %q lacks the shared RAR document type", format)
			}
			continue
		}
		if !covered[format] {
			return associationSpec{}, fmt.Errorf("readable catalog format %q lacks an extension group", format)
		}
		if !containsRuntimeDoc(docTypes, format) && !containsRuntimeDoc(runtimeDocTypes, format) {
			return associationSpec{}, fmt.Errorf("readable catalog format %q lacks an extension document type", format)
		}
	}
	for format := range knownSystemUTIs {
		if !containsRuntimeDoc(docTypes, format) {
			return associationSpec{}, fmt.Errorf("known UTI format %q has no static extension document type", format)
		}
	}
	for _, ext := range appui.ShellOpenFilterExtensions() {
		if !simpleExtension(ext) {
			return associationSpec{}, fmt.Errorf("UI open filter: invalid simple extension %q", ext)
		}
		if !seenExt[ext] {
			return associationSpec{}, fmt.Errorf("UI open filter extension %q is absent from catalog-readable materials", ext)
		}
		format, ok := appui.ShellArchiveFormatForExtension(ext)
		if !ok {
			return associationSpec{}, fmt.Errorf("UI open filter extension %q has no UI format", ext)
		}
		archiveFormat, ok := archive.FormatForReadableExtension(ext)
		if ok {
			if archiveFormat != format {
				return associationSpec{}, fmt.Errorf("UI open filter extension %q format %q disagrees with catalog-readable metadata", ext, format)
			}
			continue
		}
		if !runtimeDocTypesCoverExtension(runtimeDocTypes, ext, format) {
			return associationSpec{}, fmt.Errorf("UI open filter extension %q disagrees with runtime extension metadata", ext)
		}
	}
	return associationSpec{
		Role:                          "Viewer",
		HandlerRank:                   "Alternate",
		ExportedUTIs:                  []string{},
		SystemHandlerChanges:          "none",
		UsesMyGoFileAssociationConfig: false,
		RegistrationEnabled:           false,
		Experimental:                  true,
		FailClosed:                    true,
		RuntimeGated:                  true,
		ReadableExtensions:            readableExtensions,
		DocumentTypes:                 docTypes,
		RuntimeDocumentTypes:          runtimeDocTypes,
		SharedDocumentTypes:           sharedDocTypes,
	}, nil
}

func containsRuntimeDoc(docs []documentTypeSpec, format archive.Format) bool {
	for _, doc := range docs {
		if doc.Format == string(format) {
			return true
		}
	}
	return false
}

func runtimeDocTypesCoverExtension(docs []documentTypeSpec, ext string, format archive.Format) bool {
	for _, doc := range docs {
		if doc.Format != string(format) {
			continue
		}
		for _, candidate := range doc.Extensions {
			if candidate == ext {
				return true
			}
		}
	}
	return false
}

// ---- Pinned runtime capability input ----

type runtimeSnapshotFile struct {
	Formats *[]runtimeFormatFile `json:"formats"`
	Codecs  *[]runtimeCodecFile  `json:"codecs"`
	Hashers *[]runtimeHasherFile `json:"hashers"`
}

type runtimeFormatFile struct {
	Name          *string   `json:"name"`
	Extensions    *[]string `json:"extensions"`
	CanExtract    *bool     `json:"canExtract"`
	CanUpdate     *bool     `json:"canUpdate"`
	IsHashHandler *bool     `json:"isHashHandler"`
	External      *bool     `json:"external"`
}

type runtimeCodecFile struct {
	Name       *string `json:"name"`
	NumStreams *uint32 `json:"numStreams"`
	CanEncode  *bool   `json:"canEncode"`
	CanDecode  *bool   `json:"canDecode"`
	IsFilter   *bool   `json:"isFilter"`
}

type runtimeHasherFile struct {
	Name       *string `json:"name"`
	DigestSize *uint32 `json:"digestSize"`
}

type runtimeProvenanceFile struct {
	Schema        *string             `json:"schema"`
	SchemaVersion *int                `json:"schemaVersion"`
	Snapshot      *runtimeSnapshotPin `json:"snapshot"`
	Source        *runtimeSourcePin   `json:"source"`
	Worker        *runtimeWorkerPin   `json:"worker"`
}

type runtimeSnapshotPin struct {
	Path         *string `json:"path"`
	SHA256       *string `json:"sha256"`
	Formats      *int    `json:"formats"`
	Codecs       *int    `json:"codecs"`
	Hashers      *int    `json:"hashers"`
	Production   *bool   `json:"production"`
	Experimental *bool   `json:"experimental"`
}

type runtimeSourcePin struct {
	ManifestPath         *string                `json:"manifestPath"`
	ManifestSHA256       *string                `json:"manifestSha256"`
	UpstreamRepository   *string                `json:"upstreamRepository"`
	UpstreamTag          *string                `json:"upstreamTag"`
	UpstreamTagObject    *string                `json:"upstreamTagObject"`
	UpstreamCommit       *string                `json:"upstreamCommit"`
	DependencyName       *string                `json:"dependencyName"`
	DependencyRepository *string                `json:"dependencyRepository"`
	DependencyCommit     *string                `json:"dependencyCommit"`
	Patches              *[]runtimePatchPinFile `json:"patches"`
}

type runtimePatchPinFile struct {
	File   *string `json:"file"`
	SHA256 *string `json:"sha256"`
}

type runtimeWorkerPin struct {
	ProtocolVersion *int                      `json:"protocolVersion"`
	ABIVersion      *int                      `json:"abiVersion"`
	Artifacts       *[]runtimeArtifactPinFile `json:"artifacts"`
}

type runtimeArtifactPinFile struct {
	Path   *string `json:"path"`
	SHA256 *string `json:"sha256"`
	Bytes  *int64  `json:"bytes"`
}

type runtimeManifestUpstream struct {
	Repository *string `json:"repository"`
	Tag        *string `json:"tag"`
	TagObject  *string `json:"tagObject"`
	Commit     *string `json:"commit"`
}

type runtimeManifestDependency struct {
	Name       *string `json:"name"`
	Repository *string `json:"repository"`
	Commit     *string `json:"commit"`
}

type runtimeManifestPatch struct {
	File   *string `json:"file"`
	SHA256 *string `json:"sha256"`
}

type runtimeManifestNotYet struct {
	Name   *string `json:"name"`
	Reason *string `json:"reason"`
}

type runtimeManifestRegistration struct {
	FormatsFinalTarget *int                     `json:"formatsFinalTarget"`
	FormatsEnabled     *int                     `json:"formatsEnabled"`
	Enabled            *[]string                `json:"enabled"`
	NotYet             *[]runtimeManifestNotYet `json:"notYet"`
}

type runtimeManifestCodecs struct {
	Registration *runtimeManifestRegistration `json:"registration"`
}

type runtimeSourceManifest struct {
	ProtocolVersion *int                       `json:"protocolVersion"`
	ABIVersion      *int                       `json:"abiVersion"`
	Upstream        *runtimeManifestUpstream   `json:"upstream"`
	Dependency      *runtimeManifestDependency `json:"dependency"`
	Patches         *[]runtimeManifestPatch    `json:"patches"`
	Codecs          *runtimeManifestCodecs     `json:"codecs"`
}

type runtimeInput struct {
	provenance runtimeProvenanceSpec
	catalog    archive.RuntimeExtensionCatalog
}

func validateStrictJSONBytes(data []byte) error {
	if !utf8.Valid(data) {
		return fmt.Errorf("JSON input is not valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := scanStrictJSONValue(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("trailing JSON data")
	}
	return nil
}

func scanStrictJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			keyToken, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return fmt.Errorf("JSON object key is not a string")
			}
			if seen[key] {
				return fmt.Errorf("duplicate JSON object key")
			}
			seen[key] = true
			if err := scanStrictJSONValue(dec); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return err
		}
		if end != json.Delim('}') {
			return fmt.Errorf("malformed JSON object")
		}
	case '[':
		for dec.More() {
			if err := scanStrictJSONValue(dec); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return err
		}
		if end != json.Delim(']') {
			return fmt.Errorf("malformed JSON array")
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter")
	}
	return nil
}

func decodeStrictRuntimeJSON(data []byte, maxBytes int, out any) error {
	if len(data) == 0 {
		return fmt.Errorf("empty JSON input")
	}
	if len(data) > maxBytes {
		return fmt.Errorf("JSON input exceeds size limit")
	}
	if err := validateStrictJSONBytes(data); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("trailing JSON data")
	}
	return nil
}

func printableRuntimeText(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}

func safeRelativeRepoPath(value string) bool {
	if !printableRuntimeText(value) || len(value) > 256 {
		return false
	}
	if strings.HasPrefix(value, "/") || strings.Contains(value, "\\") || strings.Contains(value, ":") {
		return false
	}
	clean := path.Clean(value)
	if clean != value || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return false
	}
	return true
}

func runtimeProtocolInt(p *int) (int, error) {
	if p == nil || *p <= 0 || *p > 1<<16 {
		return 0, fmt.Errorf("missing or invalid runtime protocol integer")
	}
	return *p, nil
}

func decodeRuntimeSnapshot(data []byte) (archive.RuntimeSnapshot, error) {
	var file runtimeSnapshotFile
	if err := decodeStrictRuntimeJSON(data, maxRuntimeCapabilitiesBytes, &file); err != nil {
		return archive.RuntimeSnapshot{}, fmt.Errorf("parse runtime capabilities: %w", err)
	}
	if file.Formats == nil || file.Codecs == nil || file.Hashers == nil {
		return archive.RuntimeSnapshot{}, fmt.Errorf("runtime capabilities: required top-level field missing")
	}
	if len(*file.Formats) > maxRuntimeFormats || len(*file.Codecs) > maxRuntimeCodecs || len(*file.Hashers) > maxRuntimeHashers {
		return archive.RuntimeSnapshot{}, fmt.Errorf("runtime capabilities: array exceeds size limit")
	}
	snapshot := archive.RuntimeSnapshot{
		Formats: make([]archive.RuntimeFormat, 0, len(*file.Formats)),
		Codecs:  make([]archive.RuntimeCodec, 0, len(*file.Codecs)),
		Hashers: make([]archive.RuntimeHasher, 0, len(*file.Hashers)),
	}
	tokenCount := 0
	for _, f := range *file.Formats {
		if f.Name == nil || f.Extensions == nil || f.CanExtract == nil || f.CanUpdate == nil || f.IsHashHandler == nil || f.External == nil {
			return archive.RuntimeSnapshot{}, fmt.Errorf("runtime capabilities: format record field missing")
		}
		if !printableRuntimeText(*f.Name) || strings.TrimSpace(*f.Name) != *f.Name {
			return archive.RuntimeSnapshot{}, fmt.Errorf("runtime capabilities: invalid format name")
		}
		if len(*f.Extensions) > maxRuntimeExtensionsPerFormat {
			return archive.RuntimeSnapshot{}, fmt.Errorf("runtime capabilities: too many extensions on one format")
		}
		for _, ext := range *f.Extensions {
			if len(ext) > 128 || !printableRuntimeText(ext) && ext != "" {
				return archive.RuntimeSnapshot{}, fmt.Errorf("runtime capabilities: invalid extension token")
			}
			tokenCount++
			if tokenCount > maxRuntimeExtensionTokens {
				return archive.RuntimeSnapshot{}, fmt.Errorf("runtime capabilities: extension token count exceeds size limit")
			}
		}
		snapshot.Formats = append(snapshot.Formats, archive.RuntimeFormat{
			Name: *f.Name, Extensions: append([]string(nil), (*f.Extensions)...),
			CanExtract: *f.CanExtract, CanUpdate: *f.CanUpdate,
			IsHashHandler: *f.IsHashHandler, External: *f.External,
		})
	}
	seenCodecs := map[string]bool{}
	for _, c := range *file.Codecs {
		if c.Name == nil || c.NumStreams == nil || c.CanEncode == nil || c.CanDecode == nil || c.IsFilter == nil {
			return archive.RuntimeSnapshot{}, fmt.Errorf("runtime capabilities: codec record field missing")
		}
		if !printableRuntimeText(*c.Name) {
			return archive.RuntimeSnapshot{}, fmt.Errorf("runtime capabilities: invalid codec name")
		}
		key := strings.ToLower(*c.Name)
		if seenCodecs[key] {
			return archive.RuntimeSnapshot{}, fmt.Errorf("runtime capabilities: duplicate codec name")
		}
		seenCodecs[key] = true
		if *c.NumStreams == 0 || *c.NumStreams > 16 {
			return archive.RuntimeSnapshot{}, fmt.Errorf("runtime capabilities: invalid codec stream count")
		}
		snapshot.Codecs = append(snapshot.Codecs, archive.RuntimeCodec{
			Name: *c.Name, NumStreams: *c.NumStreams, CanEncode: *c.CanEncode, CanDecode: *c.CanDecode, IsFilter: *c.IsFilter,
		})
	}
	seenHashers := map[string]bool{}
	for _, h := range *file.Hashers {
		if h.Name == nil || h.DigestSize == nil {
			return archive.RuntimeSnapshot{}, fmt.Errorf("runtime capabilities: hasher record field missing")
		}
		if !printableRuntimeText(*h.Name) || *h.DigestSize == 0 || *h.DigestSize > 128 {
			return archive.RuntimeSnapshot{}, fmt.Errorf("runtime capabilities: invalid hasher record")
		}
		key := strings.ToLower(*h.Name)
		if seenHashers[key] {
			return archive.RuntimeSnapshot{}, fmt.Errorf("runtime capabilities: duplicate hasher name")
		}
		seenHashers[key] = true
		snapshot.Hashers = append(snapshot.Hashers, archive.RuntimeHasher{Name: *h.Name, DigestSize: *h.DigestSize})
	}
	return snapshot, nil
}

func requireRuntimeString(p *string, what string) (string, error) {
	if p == nil || *p == "" {
		return "", fmt.Errorf("runtime provenance: missing %s", what)
	}
	return *p, nil
}

func decodeRuntimeProvenance(data []byte) (runtimeProvenanceSpec, error) {
	var file runtimeProvenanceFile
	if err := decodeStrictRuntimeJSON(data, maxRuntimeProvenanceBytes, &file); err != nil {
		return runtimeProvenanceSpec{}, fmt.Errorf("parse runtime provenance: %w", err)
	}
	if file.Schema == nil || file.SchemaVersion == nil || file.Snapshot == nil || file.Source == nil || file.Worker == nil {
		return runtimeProvenanceSpec{}, fmt.Errorf("runtime provenance: required field missing")
	}
	if *file.Schema != runtimeProvenanceSchema || *file.SchemaVersion != 1 {
		return runtimeProvenanceSpec{}, fmt.Errorf("runtime provenance: unsupported schema")
	}
	sp := file.Snapshot
	if sp.Path == nil || sp.SHA256 == nil || sp.Formats == nil || sp.Codecs == nil || sp.Hashers == nil || sp.Production == nil || sp.Experimental == nil {
		return runtimeProvenanceSpec{}, fmt.Errorf("runtime provenance: snapshot field missing")
	}
	if *sp.Path != runtimeCapabilitiesRel {
		return runtimeProvenanceSpec{}, fmt.Errorf("runtime provenance: snapshot path is not the pinned input")
	}
	if !sha256Pattern.MatchString(*sp.SHA256) {
		return runtimeProvenanceSpec{}, fmt.Errorf("runtime provenance: invalid snapshot sha256")
	}
	if *sp.Formats <= 0 || *sp.Formats > maxRuntimeFormats || *sp.Codecs < 0 || *sp.Codecs > maxRuntimeCodecs || *sp.Hashers < 0 || *sp.Hashers > maxRuntimeHashers {
		return runtimeProvenanceSpec{}, fmt.Errorf("runtime provenance: snapshot counts out of range")
	}
	if !*sp.Production || *sp.Experimental {
		return runtimeProvenanceSpec{}, fmt.Errorf("runtime provenance: snapshot must be production and non-experimental")
	}
	src := file.Source
	manifestPath, err := requireRuntimeString(src.ManifestPath, "manifestPath")
	if err != nil {
		return runtimeProvenanceSpec{}, err
	}
	if manifestPath != runtimeSourceManifestRel {
		return runtimeProvenanceSpec{}, fmt.Errorf("runtime provenance: source manifest path is not the pinned input")
	}
	manifestSHA, err := requireRuntimeString(src.ManifestSHA256, "manifestSha256")
	if err != nil {
		return runtimeProvenanceSpec{}, err
	}
	if !sha256Pattern.MatchString(manifestSHA) {
		return runtimeProvenanceSpec{}, fmt.Errorf("runtime provenance: invalid manifest sha256")
	}
	upstreamRepo, err := requireRuntimeString(src.UpstreamRepository, "upstreamRepository")
	if err != nil {
		return runtimeProvenanceSpec{}, err
	}
	upstreamTag, err := requireRuntimeString(src.UpstreamTag, "upstreamTag")
	if err != nil {
		return runtimeProvenanceSpec{}, err
	}
	upstreamTagObject, err := requireRuntimeString(src.UpstreamTagObject, "upstreamTagObject")
	if err != nil {
		return runtimeProvenanceSpec{}, err
	}
	upstreamCommit, err := requireRuntimeString(src.UpstreamCommit, "upstreamCommit")
	if err != nil {
		return runtimeProvenanceSpec{}, err
	}
	depName, err := requireRuntimeString(src.DependencyName, "dependencyName")
	if err != nil {
		return runtimeProvenanceSpec{}, err
	}
	depRepo, err := requireRuntimeString(src.DependencyRepository, "dependencyRepository")
	if err != nil {
		return runtimeProvenanceSpec{}, err
	}
	depCommit, err := requireRuntimeString(src.DependencyCommit, "dependencyCommit")
	if err != nil {
		return runtimeProvenanceSpec{}, err
	}
	if !printableRuntimeText(upstreamRepo) || !printableRuntimeText(upstreamTag) || !printableRuntimeText(upstreamTagObject) || !printableRuntimeText(upstreamCommit) ||
		!printableRuntimeText(depName) || !printableRuntimeText(depRepo) || !printableRuntimeText(depCommit) {
		return runtimeProvenanceSpec{}, fmt.Errorf("runtime provenance: invalid source pin text")
	}
	if src.Patches == nil || len(*src.Patches) == 0 || len(*src.Patches) > 32 {
		return runtimeProvenanceSpec{}, fmt.Errorf("runtime provenance: invalid patch pin list")
	}
	patches := make([]runtimePatchPin, 0, len(*src.Patches))
	seenPatch := map[string]bool{}
	for _, patch := range *src.Patches {
		filePin, err := requireRuntimeString(patch.File, "patch file")
		if err != nil {
			return runtimeProvenanceSpec{}, err
		}
		sha, err := requireRuntimeString(patch.SHA256, "patch sha256")
		if err != nil {
			return runtimeProvenanceSpec{}, err
		}
		if !strings.HasPrefix(filePin, "patches/") || !strings.HasSuffix(filePin, ".patch") || !safeRelativeRepoPath(filePin) || !sha256Pattern.MatchString(sha) {
			return runtimeProvenanceSpec{}, fmt.Errorf("runtime provenance: invalid patch pin")
		}
		if seenPatch[filePin] {
			return runtimeProvenanceSpec{}, fmt.Errorf("runtime provenance: duplicate patch pin")
		}
		seenPatch[filePin] = true
		patches = append(patches, runtimePatchPin{File: filePin, SHA256: sha})
	}
	if file.Worker.ProtocolVersion == nil || file.Worker.ABIVersion == nil || file.Worker.Artifacts == nil {
		return runtimeProvenanceSpec{}, fmt.Errorf("runtime provenance: worker field missing")
	}
	protocol, err := runtimeProtocolInt(file.Worker.ProtocolVersion)
	if err != nil {
		return runtimeProvenanceSpec{}, err
	}
	abi, err := runtimeProtocolInt(file.Worker.ABIVersion)
	if err != nil {
		return runtimeProvenanceSpec{}, err
	}
	if len(*file.Worker.Artifacts) != len(runtimeRequiredArtifacts) {
		return runtimeProvenanceSpec{}, fmt.Errorf("runtime provenance: unexpected worker artifact set")
	}
	artifacts := make([]runtimeArtifactPin, 0, len(*file.Worker.Artifacts))
	for i, artifact := range *file.Worker.Artifacts {
		if artifact.Path == nil || artifact.SHA256 == nil || artifact.Bytes == nil {
			return runtimeProvenanceSpec{}, fmt.Errorf("runtime provenance: artifact field missing")
		}
		if *artifact.Path != runtimeRequiredArtifacts[i] || !sha256Pattern.MatchString(*artifact.SHA256) || *artifact.Bytes <= 0 || *artifact.Bytes > (1<<30) {
			return runtimeProvenanceSpec{}, fmt.Errorf("runtime provenance: invalid worker artifact pin")
		}
		artifacts = append(artifacts, runtimeArtifactPin{Path: *artifact.Path, SHA256: *artifact.SHA256, Bytes: *artifact.Bytes})
	}
	return runtimeProvenanceSpec{
		Schema: runtimeProvenanceSchema, SchemaVersion: 1,
		Snapshot: runtimeSnapshotSpec{
			Path: *sp.Path, SHA256: *sp.SHA256, Formats: *sp.Formats, Codecs: *sp.Codecs, Hashers: *sp.Hashers,
			Production: *sp.Production, Experimental: *sp.Experimental,
		},
		Source: runtimeSourceSpec{
			ManifestPath: manifestPath, ManifestSHA256: manifestSHA,
			UpstreamRepository: upstreamRepo, UpstreamTag: upstreamTag, UpstreamTagObject: upstreamTagObject, UpstreamCommit: upstreamCommit,
			DependencyName: depName, DependencyRepository: depRepo, DependencyCommit: depCommit,
			Patches: patches,
		},
		Worker: runtimeWorkerSpec{ProtocolVersion: protocol, ABIVersion: abi, Artifacts: artifacts},
	}, nil
}

func decodeRuntimeSourceManifest(data []byte) (runtimeSourceManifest, error) {
	if len(data) == 0 || len(data) > maxRuntimeSourceBytes {
		return runtimeSourceManifest{}, fmt.Errorf("runtime source manifest size is invalid")
	}
	if err := validateStrictJSONBytes(data); err != nil {
		return runtimeSourceManifest{}, fmt.Errorf("parse runtime source manifest: %w", err)
	}
	var manifest runtimeSourceManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return runtimeSourceManifest{}, fmt.Errorf("parse runtime source manifest: %w", err)
	}
	if manifest.ProtocolVersion == nil || manifest.ABIVersion == nil || manifest.Upstream == nil || manifest.Dependency == nil || manifest.Patches == nil || manifest.Codecs == nil {
		return runtimeSourceManifest{}, fmt.Errorf("runtime source manifest: required field missing")
	}
	return manifest, nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func loadRuntimeInput(root string) (runtimeInput, error) {
	capPath := filepath.Join(root, filepath.FromSlash(runtimeCapabilitiesRel))
	capData, err := os.ReadFile(capPath)
	if err != nil {
		return runtimeInput{}, fmt.Errorf("read runtime capabilities: %w", err)
	}
	if len(capData) > maxRuntimeCapabilitiesBytes {
		return runtimeInput{}, fmt.Errorf("runtime capabilities: input exceeds size limit")
	}
	snapshot, err := decodeRuntimeSnapshot(capData)
	if err != nil {
		return runtimeInput{}, err
	}
	provPath := filepath.Join(root, filepath.FromSlash(runtimeProvenanceRel))
	provData, err := os.ReadFile(provPath)
	if err != nil {
		return runtimeInput{}, fmt.Errorf("read runtime provenance: %w", err)
	}
	provenance, err := decodeRuntimeProvenance(provData)
	if err != nil {
		return runtimeInput{}, err
	}
	if provenance.Snapshot.SHA256 != sha256Hex(capData) {
		return runtimeInput{}, fmt.Errorf("runtime provenance: snapshot sha256 mismatch")
	}
	if provenance.Snapshot.Formats != len(snapshot.Formats) || provenance.Snapshot.Codecs != len(snapshot.Codecs) || provenance.Snapshot.Hashers != len(snapshot.Hashers) {
		return runtimeInput{}, fmt.Errorf("runtime provenance: snapshot counts mismatch")
	}
	manifestPath := filepath.Join(root, filepath.FromSlash(runtimeSourceManifestRel))
	manifestData, err := os.ReadFile(manifestPath)
	if err != nil {
		return runtimeInput{}, fmt.Errorf("read runtime source manifest: %w", err)
	}
	manifest, err := decodeRuntimeSourceManifest(manifestData)
	if err != nil {
		return runtimeInput{}, err
	}
	if provenance.Source.ManifestSHA256 != sha256Hex(manifestData) {
		return runtimeInput{}, fmt.Errorf("runtime provenance: source manifest sha256 mismatch")
	}
	manifestProtocol, err := runtimeProtocolInt(manifest.ProtocolVersion)
	if err != nil || manifestProtocol != provenance.Worker.ProtocolVersion {
		return runtimeInput{}, fmt.Errorf("runtime source manifest: protocol version disagrees with provenance")
	}
	manifestABI, err := runtimeProtocolInt(manifest.ABIVersion)
	if err != nil || manifestABI != provenance.Worker.ABIVersion {
		return runtimeInput{}, fmt.Errorf("runtime source manifest: ABI version disagrees with provenance")
	}
	upstreamRepo, err := requireRuntimeString(manifest.Upstream.Repository, "upstream repository")
	if err != nil {
		return runtimeInput{}, err
	}
	upstreamTag, err := requireRuntimeString(manifest.Upstream.Tag, "upstream tag")
	if err != nil {
		return runtimeInput{}, err
	}
	upstreamTagObject, err := requireRuntimeString(manifest.Upstream.TagObject, "upstream tag object")
	if err != nil {
		return runtimeInput{}, err
	}
	upstreamCommit, err := requireRuntimeString(manifest.Upstream.Commit, "upstream commit")
	if err != nil {
		return runtimeInput{}, err
	}
	depName, err := requireRuntimeString(manifest.Dependency.Name, "dependency name")
	if err != nil {
		return runtimeInput{}, err
	}
	depRepo, err := requireRuntimeString(manifest.Dependency.Repository, "dependency repository")
	if err != nil {
		return runtimeInput{}, err
	}
	depCommit, err := requireRuntimeString(manifest.Dependency.Commit, "dependency commit")
	if err != nil {
		return runtimeInput{}, err
	}
	if upstreamRepo != provenance.Source.UpstreamRepository || upstreamTag != provenance.Source.UpstreamTag ||
		upstreamTagObject != provenance.Source.UpstreamTagObject || upstreamCommit != provenance.Source.UpstreamCommit ||
		depName != provenance.Source.DependencyName || depRepo != provenance.Source.DependencyRepository || depCommit != provenance.Source.DependencyCommit {
		return runtimeInput{}, fmt.Errorf("runtime provenance: source pins disagree with native/worker manifest")
	}
	if len(*manifest.Patches) != len(provenance.Source.Patches) || len(*manifest.Patches) == 0 {
		return runtimeInput{}, fmt.Errorf("runtime provenance: patch pin count disagrees with manifest")
	}
	for i, patch := range *manifest.Patches {
		filePin, err := requireRuntimeString(patch.File, "manifest patch file")
		if err != nil {
			return runtimeInput{}, err
		}
		sha, err := requireRuntimeString(patch.SHA256, "manifest patch sha256")
		if err != nil {
			return runtimeInput{}, err
		}
		if filePin != provenance.Source.Patches[i].File || sha != provenance.Source.Patches[i].SHA256 {
			return runtimeInput{}, fmt.Errorf("runtime provenance: patch pins disagree with manifest")
		}
		if !safeRelativeRepoPath(filePin) || !strings.HasPrefix(filePin, "patches/") {
			return runtimeInput{}, fmt.Errorf("runtime source manifest: invalid patch path")
		}
		patchPath := filepath.Join(root, filepath.FromSlash(runtimePatchRootRel), filepath.FromSlash(filePin))
		patchData, err := os.ReadFile(patchPath)
		if err != nil {
			return runtimeInput{}, fmt.Errorf("read pinned source patch %q: %w", filePin, err)
		}
		if len(patchData) > maxRuntimePatchBytes {
			return runtimeInput{}, fmt.Errorf("pinned source patch %q exceeds size limit", filePin)
		}
		if sha256Hex(patchData) != sha {
			return runtimeInput{}, fmt.Errorf("pinned source patch %q sha256 mismatch", filePin)
		}
	}
	registration := manifest.Codecs.Registration
	if registration == nil || registration.Enabled == nil || registration.NotYet == nil {
		return runtimeInput{}, fmt.Errorf("runtime source manifest: registration section missing")
	}
	if len(*registration.Enabled) == 0 || len(*registration.Enabled) > 128 {
		return runtimeInput{}, fmt.Errorf("runtime source manifest: invalid registered format list")
	}
	registered := make(map[string]bool, len(*registration.Enabled))
	for _, name := range *registration.Enabled {
		if !printableRuntimeText(name) || strings.TrimSpace(name) != name || registered[name] {
			return runtimeInput{}, fmt.Errorf("runtime source manifest: invalid registered format name")
		}
		registered[name] = true
	}
	if registration.FormatsEnabled != nil && *registration.FormatsEnabled != len(registered) {
		return runtimeInput{}, fmt.Errorf("runtime source manifest: registered format count mismatch")
	}
	unregistered := make(map[string]bool, len(*registration.NotYet))
	for _, entry := range *registration.NotYet {
		name, err := requireRuntimeString(entry.Name, "not-yet format name")
		if err != nil {
			return runtimeInput{}, err
		}
		if !printableRuntimeText(name) || strings.TrimSpace(name) != name || unregistered[strings.ToLower(name)] {
			return runtimeInput{}, fmt.Errorf("runtime source manifest: invalid not-yet format name")
		}
		unregistered[strings.ToLower(name)] = true
		if registered[name] {
			return runtimeInput{}, fmt.Errorf("runtime source manifest: format is both registered and not-yet")
		}
	}
	catalog, err := archive.BuildRuntimeExtensionCatalog(snapshot)
	if err != nil {
		return runtimeInput{}, fmt.Errorf("normalize runtime extensions: %w", err)
	}
	byName := make(map[string]archive.RuntimeFormatReadExtension, len(catalog.Formats))
	for _, entry := range catalog.Formats {
		if entry.RegistrationExcluded {
			return runtimeInput{}, fmt.Errorf("production runtime snapshot contains a registration-excluded handler")
		}
		byName[entry.RuntimeName] = entry
	}
	for name := range registered {
		entry, ok := byName[name]
		if !ok {
			return runtimeInput{}, fmt.Errorf("registered runtime format %q is absent from the pinned snapshot", name)
		}
		if !entry.Readable {
			return runtimeInput{}, fmt.Errorf("registered runtime format %q is not readable in the pinned snapshot", name)
		}
	}
	for _, entry := range catalog.Formats {
		if unregistered[strings.ToLower(entry.RuntimeName)] {
			return runtimeInput{}, fmt.Errorf("production runtime snapshot contains an unregistered handler")
		}
	}
	return runtimeInput{provenance: provenance, catalog: catalog}, nil
}

func buildRuntimePayload(root string) (runtimeSpec, runtimeInput, error) {
	input, err := loadRuntimeInput(root)
	if err != nil {
		return runtimeSpec{}, runtimeInput{}, err
	}
	summary := input.catalog.Summary
	formats := make([]runtimeFormatSpec, 0, len(input.catalog.Formats))
	for _, entry := range input.catalog.Formats {
		profile := "none"
		if entry.Readable {
			profile = runtimeHandlerProfile
		}
		extensions := append([]string{}, entry.Extensions...)
		if extensions == nil {
			extensions = []string{}
		}
		sharedExtensions := append([]string{}, entry.SharedExtensions...)
		if sharedExtensions == nil {
			sharedExtensions = []string{}
		}
		rejected := make([]runtimeRejectionSpec, 0, len(entry.Rejected))
		for _, rejection := range entry.Rejected {
			rejected = append(rejected, runtimeRejectionSpec{Extension: rejection.Extension, Reason: rejection.Reason})
		}
		formats = append(formats, runtimeFormatSpec{
			Name: entry.RuntimeName, Format: string(entry.Format), AssociationFormat: string(entry.AssociationFormat),
			Readable: entry.Readable, RegisteredReadable: entry.Readable, ExecutionGated: true,
			ExtensionEligible: len(entry.Extensions)+len(entry.SharedExtensions) > 0, HandlerProfile: profile,
			Extensions: extensions, SharedExtensions: sharedExtensions, Rejected: rejected,
		})
	}
	shared := make([]runtimeSharedSpec, 0, len(input.catalog.Shared))
	for _, candidate := range input.catalog.Shared {
		formats := make([]string, 0, len(candidate.CandidateFormats))
		for _, format := range candidate.CandidateFormats {
			formats = append(formats, string(format))
		}
		shared = append(shared, runtimeSharedSpec{
			Extension: candidate.Extension, CandidateFormats: formats, StaticOwner: string(candidate.StaticOwner),
		})
	}
	return runtimeSpec{
		Provenance: input.provenance,
		Summary: runtimeSummarySpec{
			TotalFormats: summary.TotalFormats, MappedFormats: summary.MappedFormats,
			ReadableFormats: summary.ReadableFormats, ExcludedFormats: summary.ExcludedFormats,
			AssociationFormats: summary.AssociationFormats, DocumentTypeFormats: summary.DocumentTypeFormats,
			SharedDocumentTypes: summary.SharedDocumentTypes, IsolatedExtensions: summary.IsolatedExtensions,
			SharedExtensions: summary.SharedExtensions, EligibleExtensions: summary.EligibleExtensions,
			RejectedExtensions: summary.RejectedExtensions,
			HandlerProfile:     runtimeHandlerProfile,
		},
		Formats: formats,
		Shared:  shared,
	}, input, nil
}

func buildPayload(root string) (payload, error) {
	if err := validateShellSources(); err != nil {
		return payload{}, err
	}
	identity, err := loadIdentity(root)
	if err != nil {
		return payload{}, err
	}
	groups, commands, err := buildCommands()
	if err != nil {
		return payload{}, err
	}
	openTypes, err := buildOpenTypes()
	if err != nil {
		return payload{}, err
	}
	runtimePayload, runtimeInput, err := buildRuntimePayload(root)
	if err != nil {
		return payload{}, err
	}
	associations, err := buildAssociations(runtimeInput.catalog)
	if err != nil {
		return payload{}, err
	}
	surfaces := []surfaceSpec{
		{ID: string(shellbridge.SurfaceWin10Legacy), LegacyExtrasAllowed: true},
		{ID: string(shellbridge.SurfaceWin11Modern), LegacyExtrasAllowed: true},
		{ID: string(shellbridge.SurfaceMacFinder), LegacyExtrasAllowed: true},
	}
	return payload{
		SchemaVersion: manifestSchemaV,
		Token: tokenSpec{
			Version: shellbridge.Version, MaxTokenASCII: shellbridge.MaxTokenASCII,
			MaxPayloadBytes: shellbridge.MaxPayloadBytes, MaxPaths: shellbridge.MaxPaths,
			MaxPathBytes: shellbridge.MaxPathBytes, MaxTotalPathBytes: shellbridge.MaxTotalPathBytes,
			ParamsCommand: string(command.IDArchiveOpenWith), ParamsKey: "openType", CWD: "optional-no-inference",
		},
		Policy: policySpec{
			Version: integration.PolicyVersion, MaxBytes: integration.MaxPolicyBytes,
			Languages:           []string{string(integration.LanguageEnglish), string(integration.LanguageChineseSimplified)},
			InitialLegacyExtras: false, LegacyExtrasAppliesToAllSurfaces: true,
		},
		Surfaces: surfaces,
		Activation: activationSpec{
			HandlersEnabled: false, Experimental: true, FailClosed: true, SystemRegistration: false,
			Evidence: "compile-time-generated-materials-only",
		},
		Groups:          groups,
		Commands:        commands,
		OpenTypes:       openTypes,
		Associations:    associations,
		Runtime:         runtimePayload,
		WindowsIdentity: identity,
	}, nil
}

func canonicalJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func hashManifestVersion(payloadBytes []byte) string {
	sum := sha256.Sum256(payloadBytes)
	return "sha256:" + hex.EncodeToString(sum[:])
}
