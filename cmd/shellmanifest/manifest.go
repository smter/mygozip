package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/integration"
	"mygozip/internal/shellbridge"
	appui "mygozip/internal/ui"
)

const (
	generatedDir    = "native/shell/generated"
	identityRelPath = "native/shell/windows/identity.json"
	manifestSchema  = "mygozip.shell-manifest"
	manifestSchemaV = 1
)

var uuidPattern = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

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
	Format           string   `json:"format"`
	DocumentTypeName string   `json:"documentTypeName"`
	Extensions       []string `json:"extensions"`
	UTI              string   `json:"uti"`
	Role             string   `json:"role"`
	HandlerRank      string   `json:"handlerRank"`
	CatalogReadable  bool     `json:"catalogReadable"`
	RuntimeGated     bool     `json:"runtimeGated"`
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

// documentTypeNames is presentation metadata only. The catalog owns the
// extension/format metadata through archive.ReadableFormatExtensions; this
// map must name exactly the formats the catalog reports.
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

// Stable system UTIs verified for the secure macOS "Open With" Alternate
// material. Formats without a stable UTI fall back to simple extensions.
var knownSystemUTIs = map[archive.Format]string{
	archive.Format7z:    "org.7-zip.7-zip-archive",
	archive.FormatZip:   "public.zip-archive",
	archive.FormatGZip:  "org.gnu.gnu-zip-archive",
	archive.FormatBZip2: "public.bzip2-archive",
	archive.FormatXZ:    "org.tukaani.xz-archive",
	archive.FormatTar:   "public.tar-archive",
	archive.FormatRar:   "com.rarlab.rar-archive",
}

func loadIdentity(root string) (windowsIdentity, error) {
	path := filepath.Join(root, identityRelPath)
	data, err := os.ReadFile(path)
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

func buildAssociations() (associationSpec, error) {
	catalog := archive.DefaultCatalog()
	profiles := catalog.FormatProfiles()
	readableProfiles := make(map[archive.Format]bool, len(profiles))
	for _, profile := range profiles {
		if profile.Readable {
			readableProfiles[profile.Format] = true
		}
	}
	extensionGroups := archive.ReadableFormatExtensions()
	if len(extensionGroups) == 0 {
		return associationSpec{}, fmt.Errorf("archive catalog exposes no readable simple extensions")
	}
	covered := make(map[archive.Format]bool, len(extensionGroups))
	seenExt := make(map[string]bool)
	docTypes := make([]documentTypeSpec, 0, len(extensionGroups))
	readableExtensions := make([]string, 0, 24)
	namedFormats := make(map[archive.Format]bool, len(extensionGroups))
	for _, group := range extensionGroups {
		profile, ok := catalog.FormatProfile(group.Format)
		if !ok || !profile.Readable {
			return associationSpec{}, fmt.Errorf("extension table format %q is not statically readable", group.Format)
		}
		if covered[group.Format] {
			return associationSpec{}, fmt.Errorf("extension table repeats format %q", group.Format)
		}
		covered[group.Format] = true
		documentTypeName, ok := documentTypeNames[group.Format]
		if !ok || documentTypeName == "" {
			return associationSpec{}, fmt.Errorf("format %q: missing document type presentation name", group.Format)
		}
		namedFormats[group.Format] = true
		if len(group.Extensions) == 0 {
			return associationSpec{}, fmt.Errorf("format %q: no simple extensions", group.Format)
		}
		for _, ext := range group.Extensions {
			if !simpleExtension(ext) {
				return associationSpec{}, fmt.Errorf("format %q: invalid simple extension %q", group.Format, ext)
			}
			if seenExt[ext] {
				return associationSpec{}, fmt.Errorf("duplicate simple extension %q", ext)
			}
			archiveFormat, ok := archive.FormatForReadableExtension(ext)
			if !ok || archiveFormat != group.Format {
				return associationSpec{}, fmt.Errorf("format %q: extension %q disagrees with catalog lookup", group.Format, ext)
			}
			seenExt[ext] = true
			readableExtensions = append(readableExtensions, ext)
		}
		uti, ok := knownSystemUTIs[group.Format]
		if ok && uti == "" {
			return associationSpec{}, fmt.Errorf("format %q: empty known UTI", group.Format)
		}
		docTypes = append(docTypes, documentTypeSpec{
			Format: string(group.Format), DocumentTypeName: documentTypeName,
			Extensions: append([]string(nil), group.Extensions...), UTI: uti,
			Role: "Viewer", HandlerRank: "Alternate", CatalogReadable: true, RuntimeGated: true,
		})
	}
	if len(documentTypeNames) != len(namedFormats) {
		return associationSpec{}, fmt.Errorf("document type names cover %d formats but catalog exposes %d", len(documentTypeNames), len(namedFormats))
	}
	if flat := archive.ReadableSimpleExtensions(); strings.Join(flat, "\\x00") != strings.Join(readableExtensions, "\\x00") {
		return associationSpec{}, fmt.Errorf("flattened catalog extensions disagree with grouped catalog metadata")
	}
	for format := range readableProfiles {
		if format == archive.FormatRar5 {
			// RAR5 shares the .rar simple extension and com.rarlab.rar-archive UTI with RAR.
			if !covered[archive.FormatRar] {
				return associationSpec{}, fmt.Errorf("readable format %q lacks an extension document type", format)
			}
			continue
		}
		if !covered[format] {
			return associationSpec{}, fmt.Errorf("readable catalog format %q lacks an extension document type", format)
		}
	}
	for format := range knownSystemUTIs {
		if !covered[format] {
			return associationSpec{}, fmt.Errorf("known UTI format %q has no extension record", format)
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
		if !ok || archiveFormat != format {
			return associationSpec{}, fmt.Errorf("UI open filter extension %q format %q disagrees with catalog-readable metadata", ext, format)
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
	}, nil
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
	associations, err := buildAssociations()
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
