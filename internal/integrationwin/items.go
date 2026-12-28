package integrationwin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"mygozip/internal/integration"
)

const (
	// PlatformName is the ownership namespace reported to the core.
	PlatformName = "windows"

	// Component modes reported in ComponentInfo.Mode.
	ModeOpenWith          = "perUserOpenWith"
	ModeLegacyContextMenu = "legacyContextMenu"
	ModeSignedSparseMSIX  = "signedSparseMSIX"
	ModeUnavailable       = "unavailable"

	// Stable blocker/reason codes reported by Info.
	ReasonOSBuildUnavailable       = "osVersionUnavailable"
	ReasonNativeArchUnavailable    = "nativeArchitectureUnavailable"
	ReasonShellDLLMissing          = "shellDllMissing"
	ReasonShellDLLUnreadable       = "shellDllUnreadable"
	ReasonShellDLLInvalid          = "shellDllInvalid"
	ReasonShellDLLArchMismatch     = "shellDllArchitectureMismatch"
	ReasonMSIXMissing              = "signedSparseMSIXMissing"
	ReasonMSIXSignatureUnavailable = "signedSparseMSIXSignatureUnavailable"
	ReasonMSIXSignatureNotTrusted  = "signedSparseMSIXSignatureNotTrusted"
	ReasonMSIXPublisherMismatch    = "signedSparseMSIXPublisherMismatch"

	minWin11Build        = 22000
	maxManifestBytes     = 4 << 20
	maxManifestExtension = 4096
	maxRegValueBytes     = 16 << 10
	maxInstallDirLen     = 240
	maxItemIDLen         = 512
	indexExtensionsID    = "OpenWithIndex"
	policyValueName      = "Policy"
	displayName          = "MyGoZip"
	exeName              = "MyGoZip.exe"
	shellDLLName         = "MyGoZipShell.dll"
	msixName             = "MyGoZipShell.msix"
	regItemPrefix        = "reg:"
	msixItemPrefix       = "msix:"
	defaultValueMarker   = "@"
	regValuePrefix       = "regv1;"
	msixValuePrefix      = "msixv1;"
	integrationKeyPath   = "Software\\MyGoZip\\Integration"
	classesKeyPrefix     = "Software\\Classes\\"
	progIDPrefix         = "com.mygozip.app."
	shellHandlerName     = "MyGoZip"
	legacyHandlerDirSub  = "Directory\\shellex\\ContextMenuHandlers\\" + shellHandlerName
	legacyHandlerFileSub = "*\\shellex\\ContextMenuHandlers\\" + shellHandlerName
	threadingModelValue  = "Apartment"
)

// Registry value type numbers used by the adapter.
const (
	RegistryNone uint32 = 0
	RegistrySZ   uint32 = 1
)

// PE COFF Machine values for the supported native Windows architectures.
const (
	peMachineAMD64 uint16 = 0x8664
	peMachineARM64 uint16 = 0xAA64
)

// Arch identifies the native Windows architecture whose Explorer loads the
// shell DLL. It is intentionally distinct from Go's runtime.GOARCH: on ARM64
// Windows an x64 process must still see the native ARM64 architecture and must
// never present an x64 DLL as if it matched.
type Arch string

const (
	ArchAMD64 Arch = "amd64"
	ArchARM64 Arch = "arm64"
)

// GeneratedManifest is the validated subset of the committed generated shell
// manifest (native/shell/generated/shell-menu.json) consumed by this adapter.
// The adapter does not carry a second copy of the command labels, open types,
// or format tables: manifestVersion, the two stable CLSIDs, and the runtime
// readable extensions all come from the generated artifact.
type GeneratedManifest struct {
	ManifestVersion    string
	ReadableExtensions []string // sorted, unique, valid simple extensions
	LegacyCLSID        string   // lowercase UUIDv4 without braces
	ModernCLSID        string   // lowercase UUIDv4 without braces
}

var (
	sha256Pattern = regexp.MustCompile("^sha256:[0-9a-f]{64}$")
	uuidV4Pattern = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$")
	extPattern    = regexp.MustCompile("^[a-z0-9]{1,16}$")
	packageNameRE = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]{2,49}$")
	versionRE     = regexp.MustCompile("^(0|[1-9][0-9]{0,4})\\.(0|[1-9][0-9]{0,4})\\.(0|[1-9][0-9]{0,4})\\.(0|[1-9][0-9]{0,4})$")
)

func validExtension(ext string) bool { return extPattern.MatchString(ext) }

// rejectDuplicateJSONKeys rejects duplicate object keys at any depth. The
// generated manifest is compact JSON emitted from one Go value, so duplicates
// are never legitimate.
func rejectDuplicateJSONKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := scanDuplicateKeys(dec, 0); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("trailing data")
	}
	return nil
}

func scanDuplicateKeys(dec *json.Decoder, depth int) error {
	if depth > 64 {
		return fmt.Errorf("JSON is too deep")
	}
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("malformed JSON")
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]bool)
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return fmt.Errorf("malformed JSON")
			}
			key, ok := kt.(string)
			if !ok {
				return fmt.Errorf("malformed JSON")
			}
			if seen[key] {
				return fmt.Errorf("duplicate key")
			}
			seen[key] = true
			if err := scanDuplicateKeys(dec, depth+1); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return fmt.Errorf("malformed JSON")
		}
		if d, ok := end.(json.Delim); !ok || d != '}' {
			return fmt.Errorf("malformed JSON")
		}
	case '[':
		for dec.More() {
			if err := scanDuplicateKeys(dec, depth+1); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return fmt.Errorf("malformed JSON")
		}
		if d, ok := end.(json.Delim); !ok || d != ']' {
			return fmt.Errorf("malformed JSON")
		}
	default:
		return fmt.Errorf("malformed JSON")
	}
	return nil
}

// compactJSONOutsideStrings reports whether data has no insignificant JSON
// whitespace outside string literals. The generator emits compact JSON, so a
// pretty-printed or whitespace-padded payload is not the canonical artifact.
func compactJSONOutsideStrings(data []byte) bool {
	inString := false
	escaped := false
	for _, c := range data {
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case ' ', '\t', '\n', '\r':
			return false
		}
	}
	return !inString
}

// manifestVersionForPayload recomputes the generator's manifest version:
// "sha256:" + hex(sha256(canonical payload bytes)).
func manifestVersionForPayload(payload []byte) string {
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ParseGeneratedManifest strictly validates the generated shell-menu.json
// wrapper fields the adapter depends on. Fields the adapter does not consume
// (labels, open types, format reports, document-type tables) are deliberately
// ignored so the generator remains the single source for them; unknown
// payload fields can never contribute registry paths because every path is
// built only from the fixed own prefixes and validated simple extensions.
//
// The manifestVersion string is not trusted on its own: the parser requires a
// compact, duplicate-key-free, UTF-8 JSON artifact and recomputes
// "sha256:<hex>" over the exact payload bytes, requiring equality with the
// wrapper manifestVersion. Consumed fields are required and type-checked:
// schema, version, the two stable CLSIDs (lowercase UUIDv4), and the runtime
// readable extension list (safe simple extensions, unique, bounded).
func ParseGeneratedManifest(data []byte) (GeneratedManifest, error) {
	if len(data) == 0 || len(data) > maxManifestBytes {
		return GeneratedManifest{}, fmt.Errorf("%w: generated manifest size is out of range", ErrInvalidConfig)
	}
	if !utf8.Valid(data) {
		return GeneratedManifest{}, fmt.Errorf("%w: generated manifest is not UTF-8", ErrInvalidConfig)
	}
	if bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}) {
		return GeneratedManifest{}, fmt.Errorf("%w: generated manifest has a UTF-8 BOM", ErrInvalidConfig)
	}
	trimmed := bytes.TrimRight(data, "\r\n")
	if len(trimmed) == 0 || !compactJSONOutsideStrings(trimmed) {
		return GeneratedManifest{}, fmt.Errorf("%w: generated manifest is not compact JSON", ErrInvalidConfig)
	}
	if err := rejectDuplicateJSONKeys(data); err != nil {
		return GeneratedManifest{}, fmt.Errorf("%w: %s", ErrInvalidConfig, err.Error())
	}
	type identity struct {
		SchemaVersion              *int    `json:"schemaVersion"`
		LegacyContextMenuCLSID     *string `json:"legacyContextMenuClsid"`
		ModernExplorerCommandCLSID *string `json:"modernExplorerCommandClsid"`
	}
	type associations struct {
		ReadableExtensions *[]string `json:"readableExtensions"`
	}
	type payload struct {
		WindowsIdentity *identity     `json:"windowsIdentity"`
		Associations    *associations `json:"associations"`
	}
	type wrapper struct {
		Schema          *string         `json:"schema"`
		V               *int            `json:"v"`
		ManifestVersion *string         `json:"manifestVersion"`
		Payload         json.RawMessage `json:"payload"`
	}
	var w wrapper
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return GeneratedManifest{}, fmt.Errorf("%w: malformed generated manifest", ErrInvalidConfig)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return GeneratedManifest{}, fmt.Errorf("%w: trailing generated manifest data", ErrInvalidConfig)
	}
	if w.Schema == nil || *w.Schema != "mygozip.shell-manifest" {
		return GeneratedManifest{}, fmt.Errorf("%w: unexpected generated manifest schema", ErrInvalidConfig)
	}
	if w.V == nil || *w.V != 1 {
		return GeneratedManifest{}, fmt.Errorf("%w: unsupported generated manifest version", ErrInvalidConfig)
	}
	if w.ManifestVersion == nil || !sha256Pattern.MatchString(*w.ManifestVersion) {
		return GeneratedManifest{}, fmt.Errorf("%w: invalid generated manifestVersion", ErrInvalidConfig)
	}
	if len(w.Payload) == 0 || w.Payload[0] != '{' {
		return GeneratedManifest{}, fmt.Errorf("%w: generated manifest is missing its payload", ErrInvalidConfig)
	}
	if !compactJSONOutsideStrings(w.Payload) {
		return GeneratedManifest{}, fmt.Errorf("%w: generated manifest payload is not compact JSON", ErrInvalidConfig)
	}
	if got := manifestVersionForPayload(w.Payload); got != *w.ManifestVersion {
		return GeneratedManifest{}, fmt.Errorf("%w: generated manifestVersion does not match the payload digest", ErrInvalidConfig)
	}
	var pl payload
	pdec := json.NewDecoder(bytes.NewReader(w.Payload))
	if err := pdec.Decode(&pl); err != nil {
		return GeneratedManifest{}, fmt.Errorf("%w: malformed generated manifest payload", ErrInvalidConfig)
	}
	if pl.WindowsIdentity == nil || pl.Associations == nil {
		return GeneratedManifest{}, fmt.Errorf("%w: generated manifest is missing required sections", ErrInvalidConfig)
	}
	id := pl.WindowsIdentity
	if id.SchemaVersion == nil || *id.SchemaVersion != 1 {
		return GeneratedManifest{}, fmt.Errorf("%w: unsupported shell identity schema", ErrInvalidConfig)
	}
	if id.LegacyContextMenuCLSID == nil || id.ModernExplorerCommandCLSID == nil ||
		!uuidV4Pattern.MatchString(*id.LegacyContextMenuCLSID) || !uuidV4Pattern.MatchString(*id.ModernExplorerCommandCLSID) ||
		*id.LegacyContextMenuCLSID == *id.ModernExplorerCommandCLSID {
		return GeneratedManifest{}, fmt.Errorf("%w: invalid shell class identities", ErrInvalidConfig)
	}
	exts := pl.Associations.ReadableExtensions
	if exts == nil || len(*exts) == 0 || len(*exts) > maxManifestExtension {
		return GeneratedManifest{}, fmt.Errorf("%w: invalid readable extension list", ErrInvalidConfig)
	}
	seen := make(map[string]struct{}, len(*exts))
	out := make([]string, 0, len(*exts))
	for _, ext := range *exts {
		if !validExtension(ext) {
			return GeneratedManifest{}, fmt.Errorf("%w: invalid readable extension", ErrInvalidConfig)
		}
		if _, dup := seen[ext]; dup {
			return GeneratedManifest{}, fmt.Errorf("%w: duplicate readable extension", ErrInvalidConfig)
		}
		seen[ext] = struct{}{}
		out = append(out, ext)
	}
	sort.Strings(out)
	return GeneratedManifest{
		ManifestVersion:    *w.ManifestVersion,
		ReadableExtensions: out,
		LegacyCLSID:        *id.LegacyContextMenuCLSID,
		ModernCLSID:        *id.ModernExplorerCommandCLSID,
	}, nil
}

// PackageConfig identifies the signed sparse MSIX used for the Windows 11
// modern IExplorerCommand. IdentityName, Publisher, and Version must equal the
// values baked into the signed package manifest; Publisher must equal the
// certificate Subject. MSIXPath defaults to <InstallDir>shellMyGoZipShell.msix
// and ExternalLocation defaults to InstallDir; both are validated so no caller
// string can escape the install directory.
type PackageConfig struct {
	IdentityName     string
	Publisher        string
	Version          string
	MSIXPath         string // optional; must be empty or the fixed path
	ExternalLocation string // optional; must be empty or equal to InstallDir
}

type packageSpec struct {
	Name             string `json:"name"`
	Publisher        string `json:"publisher"`
	Version          string `json:"version"`
	ExternalLocation string `json:"externalLocation"`
}

// Registry path helpers (all relative to HKEY_CURRENT_USER).
func progIDForExtension(ext string) string { return progIDPrefix + ext }
func progIDKey(ext string) string          { return classesKeyPrefix + progIDForExtension(ext) }
func progIDIconKey(ext string) string      { return progIDKey(ext) + `\DefaultIcon` }
func progIDCommandKey(ext string) string   { return progIDKey(ext) + `\shell\open\command` }
func openWithProgIDsKey(ext string) string {
	return classesKeyPrefix + "." + ext + `\OpenWithProgids`
}
func (c *config) legacyCLSIDKey() string {
	return classesKeyPrefix + `CLSID\` + "{" + c.legacyCLSID + "}"
}
func (c *config) legacyInprocKey() string   { return c.legacyCLSIDKey() + `\InprocServer32` }
func (c *config) handlerFileKey() string    { return classesKeyPrefix + legacyHandlerFileSub }
func (c *config) handlerDirKey() string     { return classesKeyPrefix + legacyHandlerDirSub }
func (c *config) handlerCLSIDValue() string { return "{" + c.legacyCLSID + "}" }

// itemKind enumerates the adapter's own item shapes. Every allowed item ID and
// every allowed registry path/value is one of these; nothing else can be
// fetched, written, or deleted.
type itemKind int

const (
	kindInvalid itemKind = iota
	kindProgID
	kindProgIDIcon
	kindProgIDCommand
	kindOpenWithCandidate
	kindPolicy
	kindLegacyInproc
	kindLegacyThreading
	kindLegacyHandlerFile
	kindLegacyHandlerDir
	kindMSIXPackage
)

type parsedItem struct {
	kind      itemKind
	key       string
	valueName string
	ext       string
	reg       RegistryValue
	pkg       packageSpec
}

// regItemID encodes the registry item identity: "reg:<key>|<value>", where a
// default value is written as "@". The key paths are fixed ASCII strings and
// never contain "|".
func regItemID(key, valueName string) string {
	if valueName == "" {
		valueName = defaultValueMarker
	}
	return regItemPrefix + key + "|" + valueName
}

func parseRegItemID(id string) (key, valueName string, ok bool) {
	if !strings.HasPrefix(id, regItemPrefix) {
		return "", "", false
	}
	rest := id[len(regItemPrefix):]
	i := strings.LastIndexByte(rest, '|')
	if i <= 0 || i == len(rest)-1 {
		return "", "", false
	}
	key, name := rest[:i], rest[i+1:]
	if strings.Contains(key, "|") || strings.ContainsAny(name, "|\x00") {
		return "", "", false
	}
	if name == defaultValueMarker {
		name = ""
	}
	return key, name, true
}

func encodeRegValue(v RegistryValue) string {
	return regValuePrefix + regTypeName(v.Type) + ";" + base64.StdEncoding.EncodeToString(v.Data)
}

func regTypeName(t uint32) string {
	switch t {
	case RegistryNone:
		return "REG_NONE"
	case RegistrySZ:
		return "REG_SZ"
	default:
		return "REG_" + strconv.FormatUint(uint64(t), 10)
	}
}

func decodeRegValue(s string) (RegistryValue, error) {
	if !strings.HasPrefix(s, regValuePrefix) {
		return RegistryValue{}, fmt.Errorf("%w: registry item value prefix", ErrInvalidItem)
	}
	rest := s[len(regValuePrefix):]
	parts := strings.SplitN(rest, ";", 2)
	if len(parts) != 2 {
		return RegistryValue{}, fmt.Errorf("%w: registry item value shape", ErrInvalidItem)
	}
	var typ uint32
	switch parts[0] {
	case "REG_NONE":
		typ = RegistryNone
	case "REG_SZ":
		typ = RegistrySZ
	default:
		if !strings.HasPrefix(parts[0], "REG_") {
			return RegistryValue{}, fmt.Errorf("%w: registry item type", ErrInvalidItem)
		}
		n, err := strconv.ParseUint(strings.TrimPrefix(parts[0], "REG_"), 10, 32)
		if err != nil {
			return RegistryValue{}, fmt.Errorf("%w: registry item type", ErrInvalidItem)
		}
		typ = uint32(n)
	}
	data, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil {
		return RegistryValue{}, fmt.Errorf("%w: registry item data", ErrInvalidItem)
	}
	if len(data) > maxRegValueBytes {
		return RegistryValue{}, fmt.Errorf("%w: registry item data is too large", ErrInvalidItem)
	}
	return RegistryValue{Type: typ, Data: data}, nil
}

// utf16LE encodes s the way a REG_SZ value stores text on Windows: UTF-16LE
// code units followed by one terminating NUL.
func utf16LE(s string) []byte {
	units := utf16.Encode([]rune(s))
	out := make([]byte, 0, (len(units)+1)*2)
	var b [2]byte
	for _, u := range units {
		binary.LittleEndian.PutUint16(b[:], u)
		out = append(out, b[0], b[1])
	}
	out = append(out, 0, 0)
	return out
}

// decodeCanonicalSZ accepts only the exact canonical representation produced by
// utf16LE: UTF-16LE, exactly one terminating NUL, no embedded NUL, and no lone
// surrogates. Any other REG_SZ payload is treated as a foreign value.
func decodeCanonicalSZ(data []byte) (string, error) {
	if len(data) < 2 || len(data)%2 != 0 {
		return "", fmt.Errorf("%w: malformed REG_SZ data", ErrInvalidItem)
	}
	if len(data) > maxRegValueBytes {
		return "", fmt.Errorf("%w: REG_SZ data is too large", ErrInvalidItem)
	}
	units := make([]uint16, len(data)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(data[i*2 : i*2+2])
	}
	if units[len(units)-1] != 0 {
		return "", fmt.Errorf("%w: REG_SZ is not NUL terminated", ErrInvalidItem)
	}
	units = units[:len(units)-1]
	for i := 0; i < len(units); i++ {
		u := units[i]
		if u == 0 {
			return "", fmt.Errorf("%w: REG_SZ contains an embedded NUL", ErrInvalidItem)
		}
		if u >= 0xD800 && u <= 0xDBFF {
			if i+1 >= len(units) || units[i+1] < 0xDC00 || units[i+1] > 0xDFFF {
				return "", fmt.Errorf("%w: REG_SZ has a lone surrogate", ErrInvalidItem)
			}
			i++
			continue
		}
		if u >= 0xDC00 && u <= 0xDFFF {
			return "", fmt.Errorf("%w: REG_SZ has a lone surrogate", ErrInvalidItem)
		}
	}
	s := string(utf16.Decode(units))
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return "", fmt.Errorf("%w: REG_SZ text is invalid", ErrInvalidItem)
	}
	return s, nil
}

func szValue(s string) RegistryValue { return RegistryValue{Type: RegistrySZ, Data: utf16LE(s)} }

// windowsPathError validates an absolute drive-letter Windows path without
// relying on the host OS. UNC paths, relative paths, alternate data streams,
// traversal segments, trailing dots/spaces, wildcards, quotes, and control
// characters are rejected so a configured value can never be reinterpreted by
// a Windows API or script.
func validateWindowsAbsPath(p string, maxLen int, allowRoot bool) error {
	if len(p) < 3 || len(p) > maxLen {
		return fmt.Errorf("%w: path length", ErrInvalidConfig)
	}
	if !((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) || p[1] != ':' || p[2] != '\\' {
		return fmt.Errorf("%w: path must be an absolute drive path", ErrInvalidConfig)
	}
	if !utf8.ValidString(p) {
		return fmt.Errorf("%w: path is not UTF-8", ErrInvalidConfig)
	}
	rest := p[3:]
	if rest == "" {
		if !allowRoot {
			return fmt.Errorf("%w: path must not be a drive root", ErrInvalidConfig)
		}
		return nil
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f || r == '/' || strings.ContainsRune("<>\"|?*", r) {
			return fmt.Errorf("%w: path contains an invalid character", ErrInvalidConfig)
		}
	}
	for _, seg := range strings.Split(rest, "\\") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: path contains an empty or traversal segment", ErrInvalidConfig)
		}
		if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
			return fmt.Errorf("%w: path segment ends with a dot or space", ErrInvalidConfig)
		}
		upper := strings.ToUpper(seg)
		base := upper
		if i := strings.IndexByte(base, '.'); i >= 0 {
			base = base[:i]
		}
		switch base {
		case "CON", "PRN", "AUX", "NUL", "CLOCK$":
			return fmt.Errorf("%w: path uses a reserved device name", ErrInvalidConfig)
		}
		if len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) &&
			base[3] >= '0' && base[3] <= '9' {
			return fmt.Errorf("%w: path uses a reserved device name", ErrInvalidConfig)
		}
	}
	return nil
}

func validatePackageVersion(version string) error {
	m := versionRE.FindStringSubmatch(version)
	if m == nil {
		return fmt.Errorf("%w: package version must be four numeric parts", ErrInvalidConfig)
	}
	for _, part := range m[1:] {
		n, err := strconv.Atoi(part)
		if err != nil || n > 65535 {
			return fmt.Errorf("%w: package version part is out of range", ErrInvalidConfig)
		}
	}
	return nil
}

func validPublisher(p string) bool {
	if !strings.HasPrefix(p, "CN=") || len(p) <= 3 || len(p) > 256 || p != strings.TrimSpace(p) {
		return false
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// canonicalWindowsPath lowercases a Windows path and removes trailing
// backslashes. It is used only for comparing or encoding the installed
// package's external location, which is case-insensitive on Windows.
func canonicalWindowsPath(p string) string {
	return strings.ToLower(strings.TrimRight(p, "\\"))
}

func windowsPathsEqual(a, b string) bool {
	return canonicalWindowsPath(a) == canonicalWindowsPath(b)
}

func normalizePackageSpec(cfg PackageConfig, installDir string) (packageSpec, string, error) {
	if !packageNameRE.MatchString(cfg.IdentityName) {
		return packageSpec{}, "", fmt.Errorf("%w: invalid package identity name", ErrInvalidConfig)
	}
	if !validPublisher(cfg.Publisher) {
		return packageSpec{}, "", fmt.Errorf("%w: invalid package publisher", ErrInvalidConfig)
	}
	if err := validatePackageVersion(cfg.Version); err != nil {
		return packageSpec{}, "", err
	}
	msixPath := installDir + `\shell\` + msixName
	if cfg.MSIXPath != "" && cfg.MSIXPath != msixPath {
		return packageSpec{}, "", fmt.Errorf("%w: package MSIX path must be the fixed path under the install directory", ErrInvalidConfig)
	}
	if cfg.ExternalLocation != "" && !windowsPathsEqual(cfg.ExternalLocation, installDir) {
		return packageSpec{}, "", fmt.Errorf("%w: package external location must equal the install directory", ErrInvalidConfig)
	}
	spec := packageSpec{
		Name:             cfg.IdentityName,
		Publisher:        cfg.Publisher,
		Version:          cfg.Version,
		ExternalLocation: canonicalWindowsPath(installDir),
	}
	return spec, msixPath, nil
}

func encodePackageItem(spec packageSpec) (string, error) {
	if !packageNameRE.MatchString(spec.Name) || !validPublisher(spec.Publisher) {
		return "", fmt.Errorf("%w: invalid package item identity", ErrInvalidItem)
	}
	if err := validatePackageVersion(spec.Version); err != nil {
		return "", fmt.Errorf("%w: invalid package item version", ErrInvalidItem)
	}
	if err := validateWindowsAbsPath(spec.ExternalLocation, 240, false); err != nil {
		return "", fmt.Errorf("%w: invalid package external location", ErrInvalidItem)
	}
	data, err := json.Marshal(spec)
	if err != nil {
		return "", fmt.Errorf("%w: cannot encode package item", ErrInvalidItem)
	}
	out := msixValuePrefix + string(data)
	if len(out) > 65536 {
		return "", fmt.Errorf("%w: package item is too large", ErrInvalidItem)
	}
	return out, nil
}

func decodePackageItem(value string) (packageSpec, error) {
	if !strings.HasPrefix(value, msixValuePrefix) {
		return packageSpec{}, fmt.Errorf("%w: package item value prefix", ErrInvalidItem)
	}
	raw := []byte(strings.TrimPrefix(value, msixValuePrefix))
	if len(raw) == 0 || len(raw) > 4096 {
		return packageSpec{}, fmt.Errorf("%w: package item size", ErrInvalidItem)
	}
	var spec packageSpec
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil {
		return packageSpec{}, fmt.Errorf("%w: malformed package item", ErrInvalidItem)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return packageSpec{}, fmt.Errorf("%w: trailing package item data", ErrInvalidItem)
	}
	if !packageNameRE.MatchString(spec.Name) || !validPublisher(spec.Publisher) || spec.ExternalLocation == "" {
		return packageSpec{}, fmt.Errorf("%w: package item fields", ErrInvalidItem)
	}
	if err := validatePackageVersion(spec.Version); err != nil {
		return packageSpec{}, fmt.Errorf("%w: package item version", ErrInvalidItem)
	}
	if err := validateWindowsAbsPath(spec.ExternalLocation, 240, false); err != nil {
		return packageSpec{}, fmt.Errorf("%w: package item location", ErrInvalidItem)
	}
	if spec.ExternalLocation != canonicalWindowsPath(spec.ExternalLocation) {
		return packageSpec{}, fmt.Errorf("%w: package item location is not canonical", ErrInvalidItem)
	}
	return spec, nil
}

type packageRow struct {
	Name            string `json:"name"`
	Publisher       string `json:"publisher"`
	Version         string `json:"version"`
	Architecture    string `json:"architecture"`
	InstallLocation string `json:"installLocation"`
	Status          string `json:"status"`
	SignatureKind   string `json:"signatureKind"`
	PackageFullName string `json:"packageFullName"`
}

func (r packageRow) packageSpec() packageSpec {
	return packageSpec{
		Name:             r.Name,
		Publisher:        r.Publisher,
		Version:          r.Version,
		ExternalLocation: canonicalWindowsPath(r.InstallLocation),
	}
}

// decodePackageRows strictly decodes the fixed query script output. The script
// always emits a JSON array (possibly empty); a single object, null, unknown
// field, missing field, or trailing data is rejected.
func decodePackageRows(data []byte) ([]packageRow, error) {
	if len(data) > 256<<10 {
		return nil, fmt.Errorf("%w: package query output is too large", ErrUnexpectedState)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, fmt.Errorf("%w: malformed package query output", ErrUnexpectedState)
	}
	var rows []packageRow
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rows); err != nil {
		return nil, fmt.Errorf("%w: malformed package query output", ErrUnexpectedState)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("%w: trailing package query output", ErrUnexpectedState)
	}
	if rows == nil {
		return nil, fmt.Errorf("%w: package query output is null", ErrUnexpectedState)
	}
	for _, row := range rows {
		if !packageNameRE.MatchString(row.Name) {
			return nil, fmt.Errorf("%w: unexpected package name in query output", ErrUnexpectedState)
		}
		if row.PackageFullName == "" {
			return nil, fmt.Errorf("%w: incomplete package query output", ErrUnexpectedState)
		}
	}
	return rows, nil
}

type signatureResult struct {
	Status  string `json:"status"`
	Subject string `json:"subject"`
}

func decodeSignatureResult(data []byte) (signatureResult, error) {
	if len(data) > 4096 {
		return signatureResult{}, fmt.Errorf("%w: signature query output is too large", ErrUnexpectedState)
	}
	var res signatureResult
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&res); err != nil {
		return signatureResult{}, fmt.Errorf("%w: malformed signature query output", ErrUnexpectedState)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return signatureResult{}, fmt.Errorf("%w: trailing signature query output", ErrUnexpectedState)
	}
	if res.Status == "" || len(res.Status) > 64 || len(res.Subject) > 512 {
		return signatureResult{}, fmt.Errorf("%w: incomplete signature query output", ErrUnexpectedState)
	}
	return res, nil
}

// indexExtensions parses the canonical sorted extension list stored in the
// append-only OpenWith index. An empty index is not canonical (once OpenWith
// has been applied the manifest contributes at least one extension).
func parseIndexValue(v RegistryValue) ([]string, error) {
	if v.Type != RegistrySZ {
		return nil, fmt.Errorf("%w: OpenWith index is not REG_SZ", ErrInvalidItem)
	}
	text, err := decodeCanonicalSZ(v.Data)
	if err != nil {
		return nil, err
	}
	return parseIndexText(text)
}

func parseIndexText(text string) ([]string, error) {
	if text == "" || len(text) > maxRegValueBytes {
		return nil, fmt.Errorf("%w: OpenWith index size", ErrInvalidItem)
	}
	var exts []string
	dec := json.NewDecoder(strings.NewReader(text))
	if err := dec.Decode(&exts); err != nil {
		return nil, fmt.Errorf("%w: malformed OpenWith index", ErrInvalidItem)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("%w: trailing OpenWith index data", ErrInvalidItem)
	}
	if exts == nil || len(exts) == 0 || len(exts) > maxManifestExtension {
		return nil, fmt.Errorf("%w: invalid OpenWith index list", ErrInvalidItem)
	}
	for i, ext := range exts {
		if !validExtension(ext) {
			return nil, fmt.Errorf("%w: invalid OpenWith index extension", ErrInvalidItem)
		}
		if i > 0 && exts[i-1] >= ext {
			return nil, fmt.Errorf("%w: OpenWith index is not sorted and unique", ErrInvalidItem)
		}
	}
	return exts, nil
}

func encodeIndexValue(exts []string) (RegistryValue, error) {
	if len(exts) == 0 || len(exts) > maxManifestExtension {
		return RegistryValue{}, fmt.Errorf("%w: invalid OpenWith index extensions", ErrInvalidItem)
	}
	seen := make(map[string]struct{}, len(exts))
	out := make([]string, 0, len(exts))
	for _, ext := range exts {
		if !validExtension(ext) {
			return RegistryValue{}, fmt.Errorf("%w: invalid OpenWith index extension", ErrInvalidItem)
		}
		if _, dup := seen[ext]; dup {
			continue
		}
		seen[ext] = struct{}{}
		out = append(out, ext)
	}
	sort.Strings(out)
	data, err := json.Marshal(out)
	if err != nil {
		return RegistryValue{}, fmt.Errorf("%w: cannot encode OpenWith index", ErrInvalidItem)
	}
	return szValue(string(data)), nil
}

func unionExtensions(manifest []string, index []string) []string {
	seen := make(map[string]struct{}, len(manifest)+len(index))
	out := make([]string, 0, len(manifest)+len(index))
	for _, ext := range manifest {
		if _, ok := seen[ext]; !ok {
			seen[ext] = struct{}{}
			out = append(out, ext)
		}
	}
	for _, ext := range index {
		if validExtension(ext) {
			if _, ok := seen[ext]; !ok {
				seen[ext] = struct{}{}
				out = append(out, ext)
			}
		}
	}
	sort.Strings(out)
	return out
}

// parseItem identifies one of the adapter's own items from its exported
// identity. It never accepts arbitrary registry paths or value names.
func parseItem(item integration.Item, cfg *config) (parsedItem, error) {
	if len(item.ID) == 0 || len(item.ID) > maxItemIDLen {
		return parsedItem{}, fmt.Errorf("%w: item id length", ErrInvalidItem)
	}
	if strings.HasPrefix(string(item.ID), msixItemPrefix) {
		name := strings.TrimPrefix(string(item.ID), msixItemPrefix)
		if name != cfg.packageSpec.Name || item.Component != integration.ComponentContextMenu {
			return parsedItem{}, fmt.Errorf("%w: package item identity", ErrInvalidItem)
		}
		spec, err := decodePackageItem(item.Value)
		if err != nil {
			return parsedItem{}, err
		}
		if spec.Name != cfg.packageSpec.Name {
			return parsedItem{}, fmt.Errorf("%w: package item name", ErrInvalidItem)
		}
		return parsedItem{kind: kindMSIXPackage, ext: "", pkg: spec}, nil
	}
	key, valueName, ok := parseRegItemID(string(item.ID))
	if !ok {
		return parsedItem{}, fmt.Errorf("%w: item id shape", ErrInvalidItem)
	}
	rv, err := decodeRegValue(item.Value)
	if err != nil {
		return parsedItem{}, err
	}
	p := parsedItem{key: key, valueName: valueName, reg: rv}
	requireComp := func(c integration.Component) error {
		if item.Component != c {
			return fmt.Errorf("%w: item component does not match its path", ErrInvalidItem)
		}
		return nil
	}
	switch {
	case key == integrationKeyPath && valueName == indexExtensionsID:
		// The discovery index is adapter-owned metadata maintained by Mutate;
		// it is never an integration Item and can never be targeted directly.
		return parsedItem{}, fmt.Errorf("%w: the OpenWith discovery index is not an integration item", ErrInvalidItem)
	case key == integrationKeyPath && valueName == policyValueName:
		if err := requireComp(integration.ComponentContextMenu); err != nil {
			return parsedItem{}, err
		}
		p.kind = kindPolicy
		return p, nil
	case key == cfg.legacyInprocKey() && valueName == "":
		if err := requireComp(integration.ComponentContextMenu); err != nil {
			return parsedItem{}, err
		}
		p.kind = kindLegacyInproc
		return p, nil
	case key == cfg.legacyInprocKey() && valueName == "ThreadingModel":
		if err := requireComp(integration.ComponentContextMenu); err != nil {
			return parsedItem{}, err
		}
		p.kind = kindLegacyThreading
		return p, nil
	case key == cfg.handlerFileKey() && valueName == "":
		if err := requireComp(integration.ComponentContextMenu); err != nil {
			return parsedItem{}, err
		}
		p.kind = kindLegacyHandlerFile
		return p, nil
	case key == cfg.handlerDirKey() && valueName == "":
		if err := requireComp(integration.ComponentContextMenu); err != nil {
			return parsedItem{}, err
		}
		p.kind = kindLegacyHandlerDir
		return p, nil
	}
	if strings.HasPrefix(key, classesKeyPrefix+".") {
		if err := requireComp(integration.ComponentOpenWith); err != nil {
			return parsedItem{}, err
		}
		rest := strings.TrimPrefix(key, classesKeyPrefix+".")
		parts := strings.Split(rest, "\\")
		if len(parts) != 2 || parts[1] != "OpenWithProgids" || !validExtension(parts[0]) {
			return parsedItem{}, fmt.Errorf("%w: OpenWithProgids path", ErrInvalidItem)
		}
		ext := parts[0]
		if valueName != progIDForExtension(ext) {
			return parsedItem{}, fmt.Errorf("%w: OpenWithProgids value name", ErrInvalidItem)
		}
		p.kind = kindOpenWithCandidate
		p.ext = ext
		return p, nil
	}
	if strings.HasPrefix(key, classesKeyPrefix+progIDPrefix) {
		if err := requireComp(integration.ComponentOpenWith); err != nil {
			return parsedItem{}, err
		}
		rest := strings.TrimPrefix(key, classesKeyPrefix+progIDPrefix)
		parts := strings.Split(rest, "\\")
		switch {
		case len(parts) == 1 && parts[0] != "" && validExtension(parts[0]) && valueName == "":
			p.kind = kindProgID
			p.ext = parts[0]
			return p, nil
		case len(parts) == 2 && validExtension(parts[0]) && parts[1] == "DefaultIcon" && valueName == "":
			p.kind = kindProgIDIcon
			p.ext = parts[0]
			return p, nil
		case len(parts) == 4 && validExtension(parts[0]) && parts[1] == "shell" && parts[2] == "open" && parts[3] == "command" && valueName == "":
			p.kind = kindProgIDCommand
			p.ext = parts[0]
			return p, nil
		}
		return parsedItem{}, fmt.Errorf("%w: ProgID path", ErrInvalidItem)
	}
	return parsedItem{}, fmt.Errorf("%w: item path is not self-scoped", ErrInvalidItem)
}

// expectedRegistryValue returns the single value the adapter would create for
// this parsed item given its configuration. It is used for create/update
// target validation and by Compile. The bool is false for non-registry kinds.
func (c *config) expectedRegistryValue(p parsedItem) (RegistryValue, bool, error) {
	switch p.kind {
	case kindProgID:
		return szValue(displayName), true, nil
	case kindProgIDIcon:
		return szValue(c.exePath + ",0"), true, nil
	case kindProgIDCommand:
		return szValue("\"" + c.exePath + "\" \"%1\""), true, nil
	case kindOpenWithCandidate:
		return RegistryValue{Type: RegistryNone, Data: nil}, true, nil
	case kindLegacyInproc:
		return szValue(c.shellDLLPath), true, nil
	case kindLegacyThreading:
		return szValue(threadingModelValue), true, nil
	case kindLegacyHandlerFile, kindLegacyHandlerDir:
		return szValue(c.handlerCLSIDValue()), true, nil
	default:
		return RegistryValue{}, false, nil
	}
}

// validateTargetValue checks that a create/update item names exactly the value
// this adapter must write for the current configuration. It prevents a
// corrupted or crafted plan/mutation from writing arbitrary registry data
// through a self-scoped path.
func (c *config) validateTargetValue(p parsedItem) error {
	switch p.kind {
	case kindMSIXPackage:
		if p.pkg != c.packageSpec {
			return fmt.Errorf("%w: package item does not match the configured package", ErrInvalidItem)
		}
		return nil
	case kindPolicy:
		if p.reg.Type != RegistrySZ {
			return fmt.Errorf("%w: policy type", ErrInvalidItem)
		}
		text, err := decodeCanonicalSZ(p.reg.Data)
		if err != nil {
			return err
		}
		policy, err := integration.ParsePolicy([]byte(text))
		if err != nil {
			return fmt.Errorf("%w: policy JSON is invalid", ErrInvalidItem)
		}
		canonical, err := integration.MarshalPolicy(policy)
		if err != nil || string(canonical) != text {
			return fmt.Errorf("%w: policy JSON is not canonical", ErrInvalidItem)
		}
		if policy.ManifestVersion != c.manifest.ManifestVersion {
			return fmt.Errorf("%w: policy manifest version does not match the generated manifest", ErrInvalidItem)
		}
		return nil
	default:
		expected, ok, err := c.expectedRegistryValue(p)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: unknown item kind", ErrInvalidItem)
		}
		if p.reg.Type != expected.Type || !bytes.Equal(p.reg.Data, expected.Data) {
			return fmt.Errorf("%w: item value does not match its self-scoped target", ErrInvalidItem)
		}
		return nil
	}
}

// validateDeleteValue checks the structure of a value that is being removed.
// Delete must accept a value recorded by an older manifest/install directory
// (for example an old policy manifestVersion or old install path) while still
// refusing malformed data and any non-self-scoped shape.
func (c *config) validateDeleteValue(p parsedItem) error {
	switch p.kind {
	case kindMSIXPackage:
		if p.pkg.Name != c.packageSpec.Name || p.pkg.Publisher != c.packageSpec.Publisher {
			return fmt.Errorf("%w: package item does not belong to this product", ErrInvalidItem)
		}
		if err := validatePackageVersion(p.pkg.Version); err != nil {
			return fmt.Errorf("%w: package item version", ErrInvalidItem)
		}
		if err := validateWindowsAbsPath(p.pkg.ExternalLocation, 240, false); err != nil {
			return fmt.Errorf("%w: package item location", ErrInvalidItem)
		}
		if p.pkg.ExternalLocation != canonicalWindowsPath(p.pkg.ExternalLocation) {
			return fmt.Errorf("%w: package item location is not canonical", ErrInvalidItem)
		}
		return nil
	case kindOpenWithCandidate:
		if p.reg.Type != RegistryNone || len(p.reg.Data) != 0 {
			return fmt.Errorf("%w: OpenWithProgids value must be zero-length REG_NONE", ErrInvalidItem)
		}
		return nil
	case kindPolicy:
		if p.reg.Type != RegistrySZ {
			return fmt.Errorf("%w: policy type", ErrInvalidItem)
		}
		text, err := decodeCanonicalSZ(p.reg.Data)
		if err != nil {
			return err
		}
		policy, err := integration.ParsePolicy([]byte(text))
		if err != nil {
			return fmt.Errorf("%w: policy JSON is invalid", ErrInvalidItem)
		}
		canonical, err := integration.MarshalPolicy(policy)
		if err != nil || string(canonical) != text {
			return fmt.Errorf("%w: policy JSON is not canonical", ErrInvalidItem)
		}
		return nil
	default:
		if p.reg.Type != RegistrySZ {
			return fmt.Errorf("%w: registry value type is not REG_SZ", ErrInvalidItem)
		}
		if _, err := decodeCanonicalSZ(p.reg.Data); err != nil {
			return err
		}
		return nil
	}
}

func (p parsedItem) component() integration.Component {
	switch p.kind {
	case kindMSIXPackage, kindPolicy, kindLegacyInproc, kindLegacyThreading, kindLegacyHandlerFile, kindLegacyHandlerDir:
		return integration.ComponentContextMenu
	default:
		return integration.ComponentOpenWith
	}
}

func (p parsedItem) keyID() (integration.ItemID, bool) {
	if p.kind == kindMSIXPackage {
		return "", false
	}
	return integration.ItemID(regItemID(p.key, p.valueName)), true
}

func (p parsedItem) isModernPackage() bool { return p.kind == kindMSIXPackage }
func (p parsedItem) isPolicy() bool        { return p.kind == kindPolicy }
func (p parsedItem) isLegacyCOM() bool {
	switch p.kind {
	case kindLegacyInproc, kindLegacyThreading, kindLegacyHandlerFile, kindLegacyHandlerDir:
		return true
	}
	return false
}

// pruneKeys returns the own keys to delete-if-empty, deepest first, after a
// registry value was removed. Shared parents (.<ext>, OpenWithProgids,
// ContextMenuHandlers, \*, \Directory, Software\Classes, Software) are never
// included.
func (p parsedItem) pruneKeys() []string {
	switch p.kind {
	case kindProgID:
		return []string{progIDKey(p.ext)}
	case kindProgIDIcon:
		return []string{progIDIconKey(p.ext), progIDKey(p.ext)}
	case kindProgIDCommand:
		return []string{progIDCommandKey(p.ext), progIDKey(p.ext) + `\shell\open`, progIDKey(p.ext) + `\shell`, progIDKey(p.ext)}
	case kindLegacyInproc, kindLegacyThreading:
		return nil // resolved by pruneKeysForConfig with the legacy CLSID keys
	case kindLegacyHandlerFile:
		return []string{classesKeyPrefix + legacyHandlerFileSub}
	case kindLegacyHandlerDir:
		return []string{classesKeyPrefix + legacyHandlerDirSub}
	case kindPolicy:
		return []string{integrationKeyPath}
	default:
		return nil
	}
}

// pruneKeysForConfig resolves the config-dependent legacy CLSID keys.
func (p parsedItem) pruneKeysForConfig(c *config) []string {
	if p.kind == kindLegacyInproc || p.kind == kindLegacyThreading {
		return []string{c.legacyInprocKey(), c.legacyCLSIDKey()}
	}
	return p.pruneKeys()
}

// peMachine reads the COFF Machine field from a PE file through the read-only
// Files abstraction. It never follows links (the production Files layer opens
// the path read-only) and bounds every read.
func peMachine(ctx context.Context, files Files, path string) (uint16, error) {
	dos := make([]byte, 64)
	if err := readAtExact(ctx, files, path, 0, dos); err != nil {
		return 0, err
	}
	if dos[0] != 'M' || dos[1] != 'Z' {
		return 0, fmt.Errorf("%w: missing MZ header", ErrInvalidItem)
	}
	off := binary.LittleEndian.Uint32(dos[0x3c:0x40])
	if off < 64 || off > 1<<20 {
		return 0, fmt.Errorf("%w: invalid PE header offset", ErrInvalidItem)
	}
	hdr := make([]byte, 6)
	if err := readAtExact(ctx, files, path, int64(off), hdr); err != nil {
		return 0, err
	}
	if hdr[0] != 'P' || hdr[1] != 'E' || hdr[2] != 0 || hdr[3] != 0 {
		return 0, fmt.Errorf("%w: missing PE signature", ErrInvalidItem)
	}
	return binary.LittleEndian.Uint16(hdr[4:6]), nil
}

func readAtExact(ctx context.Context, files Files, path string, offset int64, buf []byte) error {
	data, err := files.ReadAt(ctx, path, offset, len(buf))
	if err != nil {
		return err
	}
	if len(data) != len(buf) {
		return fmt.Errorf("%w: short read", ErrInvalidItem)
	}
	copy(buf, data)
	return nil
}

func machineForArch(a Arch) (uint16, bool) {
	switch a {
	case ArchAMD64:
		return peMachineAMD64, true
	case ArchARM64:
		return peMachineARM64, true
	default:
		return 0, false
	}
}

func archNameForMachine(m uint16) string {
	switch m {
	case peMachineAMD64:
		return "x64"
	case peMachineARM64:
		return "arm64"
	case 0x014c:
		return "x86"
	default:
		return fmt.Sprintf("0x%04x", m)
	}
}

// Discovery metadata is adapter-owned and never an integration Item. It has
// two redundant sources in the product's own HKCU key:
//
//   - Software\MyGoZip\Integration\OpenWith: one REG_SZ marker value per
//     extension (value name is the extension, data is markerToken). Markers are
//     the primary discovery source and are written before the first own value
//     for an extension. Only value names are enumerated, and only on this
//     fixed own key (never Software\Classes).
//   - Software\MyGoZip\Integration\OpenWithIndex: the canonical sorted JSON
//     extension list. It is a secondary/redundant hint; a corrupt or missing
//     index is preserved/ignored while markers remain authoritative.
//
// This redundancy is what keeps obsolete own values discoverable after the
// index value is missing, partial, or corrupt. If own OpenWith values are
// visible but their marker metadata is missing/corrupt, observation is
// incomplete: Inspect returns ErrObservation and Info reports a blocker
// instead of presenting an incomplete snapshot that could make the core
// release ownership claims for real keys it cannot see.
const (
	markerValuesKey     = integrationKeyPath + `\OpenWith`
	markerToken         = "1"
	maxDiscoveryMarkers = 4096
)

// Reason codes for discovery metadata notes/blockers.
const (
	ReasonOpenWithIndexCorruptPreserved = "openWithIndexCorruptPreserved"
	ReasonOpenWithOrphanMetadata        = "openWithOrphanDiscoveryMetadata"
	ReasonOpenWithMetadataIncomplete    = "openWithMetadataIncomplete"
)

func markerValue() RegistryValue { return szValue(markerToken) }

type discoveryState struct {
	indexPresent bool
	indexValid   bool
	indexRaw     RegistryValue
	indexExts    []string
	markerExts   []string
	claimedExts  []string
	otherMeta    int
}

func (d discoveryState) metaExts() []string {
	var out []string
	if d.indexValid {
		out = append(out, d.indexExts...)
	}
	out = append(out, d.markerExts...)
	sort.Strings(out)
	dedup := out[:0]
	for i, e := range out {
		if i == 0 || out[i-1] != e {
			dedup = append(dedup, e)
		}
	}
	return dedup
}

func (d discoveryState) markerSet() map[string]struct{} {
	out := make(map[string]struct{}, len(d.markerExts))
	for _, e := range d.markerExts {
		out[e] = struct{}{}
	}
	return out
}

// extraExts returns the extensions known from adapter metadata and from the
// core-supplied ownership claims (which cover total metadata loss).
func (d discoveryState) extraExts() []string {
	out := append([]string(nil), d.metaExts()...)
	out = append(out, d.claimedExts...)
	return out
}

// coveredSet is the set of extensions whose own values may be inspected/
// written without treating the metadata as incomplete: valid markers plus
// core-supplied claims.
func (d discoveryState) coveredSet() map[string]struct{} {
	out := d.markerSet()
	for _, e := range d.claimedExts {
		out[e] = struct{}{}
	}
	return out
}

// ownOpenWithExtForKey maps a self-scoped OpenWith registry key/value to its
// extension. Foreign paths return ok=false.
func ownOpenWithExtForKey(key, valueName string) (string, bool) {
	if strings.HasPrefix(key, classesKeyPrefix+progIDPrefix) {
		rest := strings.TrimPrefix(key, classesKeyPrefix+progIDPrefix)
		parts := strings.Split(rest, "\\")
		if len(parts) == 0 || !validExtension(parts[0]) {
			return "", false
		}
		ext := parts[0]
		switch {
		case len(parts) == 1 && valueName == "":
			return ext, true
		case len(parts) == 2 && parts[1] == "DefaultIcon" && valueName == "":
			return ext, true
		case len(parts) == 4 && parts[1] == "shell" && parts[2] == "open" && parts[3] == "command" && valueName == "":
			return ext, true
		}
		return "", false
	}
	if strings.HasPrefix(key, classesKeyPrefix+".") {
		rest := strings.TrimPrefix(key, classesKeyPrefix+".")
		parts := strings.Split(rest, "\\")
		if len(parts) == 2 && parts[1] == "OpenWithProgids" && validExtension(parts[0]) && valueName == progIDForExtension(parts[0]) {
			return parts[0], true
		}
	}
	return "", false
}

// claimedOpenWithExts derives extensions from core-supplied claims. It never
// expands the adapter's own path scope: only the four own OpenWith value
// shapes are accepted; other IDs are ignored.
func claimedOpenWithExts(ids []integration.ItemID) []string {
	if len(ids) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		key, name, ok := parseRegItemID(string(id))
		if !ok {
			continue
		}
		if ext, ok := ownOpenWithExtForKey(key, name); ok {
			set[ext] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for e := range set {
		out = append(out, e)
	}
	sort.Strings(out)
	return out
}

func (a *Adapter) readDiscovery(ctx context.Context, claimedExts []string) (discoveryState, error) {
	var d discoveryState
	rv, present, err := a.deps.Registry.Get(ctx, integrationKeyPath, indexExtensionsID)
	if err != nil {
		return d, fmt.Errorf("integrationwin: read OpenWith discovery index: %w", err)
	}
	d.indexPresent = present
	if present {
		d.indexRaw = rv
		if exts, perr := parseIndexValue(rv); perr == nil {
			d.indexExts = exts
			d.indexValid = true
		}
	}
	names, err := a.deps.Registry.ListValues(ctx, markerValuesKey)
	if err != nil {
		return d, fmt.Errorf("integrationwin: list own OpenWith discovery markers: %w", err)
	}
	if len(names) > maxDiscoveryMarkers {
		return d, fmt.Errorf("%w: too many OpenWith discovery markers", ErrObservation)
	}
	seen := make(map[string]struct{}, len(names))
	markers := make([]string, 0, len(names))
	for _, name := range names {
		if name == "" || !validExtension(name) {
			d.otherMeta++
			continue
		}
		if _, dup := seen[name]; dup {
			d.otherMeta++
			continue
		}
		seen[name] = struct{}{}
		mv, present, err := a.deps.Registry.Get(ctx, markerValuesKey, name)
		if err != nil {
			return d, fmt.Errorf("integrationwin: read own OpenWith discovery marker: %w", err)
		}
		if !present {
			continue
		}
		want := markerValue()
		if mv.Type == want.Type && bytes.Equal(mv.Data, want.Data) {
			markers = append(markers, name)
		} else {
			d.otherMeta++
		}
	}
	sort.Strings(markers)
	d.markerExts = markers
	d.claimedExts = append([]string(nil), claimedExts...)
	return d, nil
}

type openWithScan struct {
	items    []integration.Item
	liveExts map[string]bool
}

// scanOpenWith reads only self paths for the generated manifest extensions and
// the discovery metadata extensions. It reports which extensions have at least
// one live own value.
func (a *Adapter) scanOpenWith(ctx context.Context, d discoveryState) (openWithScan, error) {
	scan := openWithScan{liveExts: map[string]bool{}}
	for _, ext := range unionExtensions(a.cfg.manifest.ReadableExtensions, d.extraExts()) {
		live := false
		for _, spec := range openWithSpecs(ext) {
			rv, present, err := a.deps.Registry.Get(ctx, spec.key, spec.valueName)
			if err != nil {
				return openWithScan{}, fmt.Errorf("integrationwin: inspect own OpenWith value: %w", err)
			}
			if !present {
				continue
			}
			live = true
			scan.items = append(scan.items, integration.Item{
				Component: spec.component,
				ID:        integration.ItemID(regItemID(spec.key, spec.valueName)),
				Value:     encodeRegValue(rv),
			})
		}
		if live {
			scan.liveExts[ext] = true
		}
	}
	return scan, nil
}

// uncoveredLiveExts returns live extensions that have no valid marker. Such a
// state cannot be reliably observed: old extensions may be hidden, so the
// adapter fails closed instead of handing the core an incomplete snapshot.
func uncoveredLiveExts(d discoveryState, scan openWithScan) []string {
	set := d.coveredSet()
	var out []string
	for ext := range scan.liveExts {
		if _, ok := set[ext]; !ok {
			out = append(out, ext)
		}
	}
	sort.Strings(out)
	return out
}

func observationIncompleteError(exts []string) error {
	return fmt.Errorf("%w: own OpenWith values exist without complete discovery metadata (extensions: %v); metadata is preserved and requires inspection", ErrObservation, exts)
}

func (a *Adapter) openWithInfo(ctx context.Context) (integration.ComponentInfo, error) {
	ci := integration.ComponentInfo{Supported: true, Mode: ModeOpenWith}
	d, err := a.readDiscovery(ctx, nil)
	if err != nil {
		return integration.ComponentInfo{}, err
	}
	scan, err := a.scanOpenWith(ctx, d)
	if err != nil {
		return integration.ComponentInfo{}, err
	}
	if uncovered := uncoveredLiveExts(d, scan); len(uncovered) > 0 {
		ci.Blocked = &integration.Reason{
			Code:    ReasonOpenWithMetadataIncomplete,
			Message: fmt.Sprintf("own OpenWith values exist without complete discovery metadata (extensions: %v); observation is incomplete and writes are blocked", uncovered),
		}
		return ci, nil
	}
	if d.indexPresent && !d.indexValid {
		ci.Notes = append(ci.Notes, integration.Reason{
			Code:    ReasonOpenWithIndexCorruptPreserved,
			Message: "the OpenWith discovery index is unreadable; it is preserved and not overwritten, while extension markers provide discovery",
		})
	}
	if len(d.metaExts()) > 0 && len(scan.liveExts) == 0 {
		ci.Notes = append(ci.Notes, integration.Reason{
			Code:    ReasonOpenWithOrphanMetadata,
			Message: "OpenWith discovery metadata remains without live OpenWith values; re-apply OpenWith and clean up to remove the metadata",
		})
	}
	return ci, nil
}

type discoveryWrites struct {
	markersAdded   []string
	indexWritten   *RegistryValue
	prevIndex      bool
	prevIndexValid bool
	prevIndexRaw   RegistryValue
}

// ensureDiscoveryForWrite records the extension and every manifest/metadata
// extension in markers and the index before an own value is written. Markers
// are written first; the index is written next and only when absent or valid.
// A corrupt index and foreign/corrupt marker values are preserved and fail
// closed. On any error the caller rolls back using the returned writes.
func (a *Adapter) ensureDiscoveryForWrite(ctx context.Context, ext string) (discoveryWrites, error) {
	var w discoveryWrites
	d, err := a.readDiscovery(ctx, nil)
	if err != nil {
		return w, err
	}
	// Coverage precondition: never add a new value while visible own values
	// lack marker metadata; old extensions could already be hidden.
	candidate := unionExtensions(a.cfg.manifest.ReadableExtensions, append(d.extraExts(), ext))
	covered := d.coveredSet()
	for _, e := range candidate {
		live, err := a.hasAnyOpenWithValue(ctx, e)
		if err != nil {
			return w, err
		}
		if live {
			if _, ok := covered[e]; !ok {
				return w, observationIncompleteError([]string{e})
			}
		}
	}
	desired := candidate
	markerSet := d.markerSet()
	for _, e := range desired {
		if _, ok := markerSet[e]; ok {
			continue
		}
		mv, present, err := a.deps.Registry.Get(ctx, markerValuesKey, e)
		if err != nil {
			return w, fmt.Errorf("integrationwin: read own OpenWith discovery marker: %w", err)
		}
		if present {
			want := markerValue()
			if mv.Type == want.Type && bytes.Equal(mv.Data, want.Data) {
				// Re-read in readDiscovery did not see this; treat as a
				// concurrent valid marker. Do not overwrite it.
				continue
			}
			return w, fmt.Errorf("%w: the OpenWith marker for %q is occupied by foreign data; it is preserved", ErrObservation, e)
		}
		if err := ctx.Err(); err != nil {
			return w, fmt.Errorf("integrationwin: %w", err)
		}
		if err := a.deps.Registry.Set(ctx, markerValuesKey, e, markerValue()); err != nil {
			return w, fmt.Errorf("integrationwin: write OpenWith discovery marker: %w", err)
		}
		w.markersAdded = append(w.markersAdded, e)
	}
	desiredIndex, err := encodeIndexValue(desired)
	if err != nil {
		return w, err
	}
	switch {
	case !d.indexPresent:
		if err := ctx.Err(); err != nil {
			return w, fmt.Errorf("integrationwin: %w", err)
		}
		if err := a.deps.Registry.Set(ctx, integrationKeyPath, indexExtensionsID, desiredIndex); err != nil {
			return w, fmt.Errorf("integrationwin: write OpenWith discovery index: %w", err)
		}
		written := desiredIndex
		w.indexWritten = &written
	case d.indexValid:
		if !equalStringSlices(d.indexExts, desired) {
			if err := ctx.Err(); err != nil {
				return w, fmt.Errorf("integrationwin: %w", err)
			}
			if err := a.deps.Registry.Set(ctx, integrationKeyPath, indexExtensionsID, desiredIndex); err != nil {
				return w, fmt.Errorf("integrationwin: write OpenWith discovery index: %w", err)
			}
			written := desiredIndex
			w.indexWritten = &written
			w.prevIndex = true
			w.prevIndexValid = true
			w.prevIndexRaw = d.indexRaw
		}
	default:
		// Corrupt index: preserve it, never overwrite. Markers cover discovery.
	}
	return w, nil
}

// rollbackDiscoveryWrites is best-effort metadata cleanup after a failed value
// write. It never masks the value error and never overwrites foreign metadata.
// Metadata is kept if any own OpenWith value is live (so discovery stays
// complete); otherwise markers/index written by this call are restored if
// they still equal exactly what this call wrote.
func (a *Adapter) rollbackDiscoveryWrites(ctx context.Context, w discoveryWrites, ext string) {
	if len(w.markersAdded) == 0 && w.indexWritten == nil {
		return
	}
	d, err := a.readDiscovery(ctx, nil)
	if err != nil {
		return
	}
	exts := unionExtensions(a.cfg.manifest.ReadableExtensions, append(d.extraExts(), ext))
	any, err := a.anyOpenWithValues(ctx, exts)
	if err != nil || any {
		return
	}
	token := markerValue()
	for _, e := range w.markersAdded {
		mv, present, err := a.deps.Registry.Get(ctx, markerValuesKey, e)
		if err != nil || !present {
			continue
		}
		if mv.Type != token.Type || !bytes.Equal(mv.Data, token.Data) {
			continue // foreign/corrupt marker: preserve
		}
		_ = a.deps.Registry.Delete(ctx, markerValuesKey, e)
	}
	_ = a.deps.Registry.DeleteKeyIfEmpty(ctx, markerValuesKey)
	if w.indexWritten != nil {
		cur, present, err := a.deps.Registry.Get(ctx, integrationKeyPath, indexExtensionsID)
		if err == nil && present && encodeRegValue(cur) == encodeRegValue(*w.indexWritten) {
			switch {
			case w.prevIndex && w.prevIndexValid:
				_ = a.deps.Registry.Set(ctx, integrationKeyPath, indexExtensionsID, w.prevIndexRaw)
			case !w.prevIndex:
				_ = a.deps.Registry.Delete(ctx, integrationKeyPath, indexExtensionsID)
			default:
				// previous index was corrupt/present; we never overwrote it
			}
		}
	}
	_ = a.deps.Registry.DeleteKeyIfEmpty(ctx, integrationKeyPath)
}

// cleanupDiscoveryIfNoValues removes valid marker metadata and a valid index
// only after no own OpenWith value remains live. Foreign/corrupt markers and a
// corrupt index are preserved. Metadata deletion failures are returned (never
// silently ignored); deletion is idempotent and can be retried by the next
// apply/cleanup cycle.
func (a *Adapter) cleanupDiscoveryIfNoValues(ctx context.Context) error {
	d, err := a.readDiscovery(ctx, nil)
	if err != nil {
		return err
	}
	exts := unionExtensions(a.cfg.manifest.ReadableExtensions, d.extraExts())
	any, err := a.anyOpenWithValues(ctx, exts)
	if err != nil {
		return err
	}
	if any {
		return nil
	}
	token := markerValue()
	for _, e := range d.markerExts {
		mv, present, err := a.deps.Registry.Get(ctx, markerValuesKey, e)
		if err != nil {
			return fmt.Errorf("integrationwin: re-read OpenWith discovery marker: %w", err)
		}
		if !present {
			continue
		}
		if mv.Type != token.Type || !bytes.Equal(mv.Data, token.Data) {
			continue // foreign/corrupt marker: preserve
		}
		if err := a.deps.Registry.Delete(ctx, markerValuesKey, e); err != nil {
			return fmt.Errorf("integrationwin: delete OpenWith discovery marker: %w", err)
		}
	}
	if err := a.deps.Registry.DeleteKeyIfEmpty(ctx, markerValuesKey); err != nil {
		return fmt.Errorf("integrationwin: prune own OpenWith marker key: %w", err)
	}
	if d.indexPresent && d.indexValid {
		cur, present, err := a.deps.Registry.Get(ctx, integrationKeyPath, indexExtensionsID)
		if err != nil {
			return fmt.Errorf("integrationwin: re-read OpenWith discovery index: %w", err)
		}
		if !present {
			return nil
		}
		if encodeRegValue(cur) != encodeRegValue(d.indexRaw) {
			return fmt.Errorf("%w: the OpenWith discovery index changed concurrently; it is preserved", ErrObservation)
		}
		if err := a.deps.Registry.Delete(ctx, integrationKeyPath, indexExtensionsID); err != nil {
			return fmt.Errorf("integrationwin: delete OpenWith discovery index: %w", err)
		}
	}
	if err := a.deps.Registry.DeleteKeyIfEmpty(ctx, integrationKeyPath); err != nil {
		return fmt.Errorf("integrationwin: prune own empty integration key: %w", err)
	}
	return nil
}
