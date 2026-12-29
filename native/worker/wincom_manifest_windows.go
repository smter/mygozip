//go:build windows

package main

// Startup validation of the pinned Windows Core assets. The values below mirror
// native/windows/release-pin.json; the JSON document is public provenance, and
// this table is the trust anchor the worker checks before loading any DLL.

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
	"reflect"
	"runtime"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	winComABIVersion       = 2
	winUpstreamTag         = "7.0.1935.0"
	winUpstreamTagObject   = "5a02ab42a74cd9feb9fd25f23f0bf4d8b449447b"
	winUpstreamCommit      = "b41904d1c7d5ea8401af91b107f8f6c9411d3df5"
	winUpstreamRepository  = "https://github.com/M2Team/NanaZip.git"
	winReleasePinSHA256    = "445abf3037a6a08a43974b862b5a59890940e012899b25c74cfd2349017b7bed"
	winReleasePinRelPath   = "native/windows/release-pin.json"
	winAdapterName         = "wincom"
	winBundleSHA256        = "7b1944649655e0d1ca908d5793410afd56755ff702718b8f87142f1fad839ca1"
	winX64PackageSHA256    = "629389aeae4deeb830e8c27ce234033622ecfcf2ff5c8a1e4dec2dcf2377ffe6"
	winArm64PackageSHA256  = "6a0f9800979ed82d70399c804a53b22cfaeb971b256e683a157a8eaf8cd9a813"
	winSourceBuiltBuildSHA = "124cb9882eeef2b58b5ef460de83720463277c0eaf0faf3802c1500922e15dd1"
	winPEFileVersionSource = "pe-fileversion"
	winNoFileVersionSource = "none"

	winReadOnlyOpsCSV  = "init,capabilities,inspect,test"
	winWriteOpsCSV     = "extractApproved,createToStage"
	winReadWriteOpsCSV = "init,capabilities,inspect,test,extractApproved,createToStage"

	// The full Windows manifest embeds the live capabilities snapshot and is
	// carried inside the helloAck manifest frame (host/worker frame limit is
	// 8 MiB). The SFX runtime reads engine-build.json with a 1 MiB bound, so
	// this gate uses the same explicit 1 MiB limit: large enough for the real
	// capability payload plus future registered modules, and bounded well
	// below the frame limit. Duplicate/unknown/trailing field rejection and
	// UTF-8 validation follow the strict SFX JSON model.
	winEngineBuildMaxBytes          = 1 << 20
	winEngineBuildMaxJSONDepth      = 32
	winEngineBuildMaxJSONKeys       = 4096
	winEngineBuildMaxJSONArrayItems = 4096

	// These constants are the pinned source provenance of the embedded
	// manifest_source.json patches and dependency, computed with the exact
	// algorithms in native/scripts/write-build-manifest.mjs:
	// patchOverallSha256 = sha256(concat patch files in manifest order),
	// mileMobilityCommit = dependency.commit. wincom_manifest_full_windows_test.go
	// re-reads the real patch files and checks this constant against them.
	winExpectedPatchOverallSHA256 = "5cf93de72a1fc26b31e565e6425f49bf9f800355c657553099d096035deaf91f"
	winExpectedMileMobilityCommit = "e4f1c2eb60e902bfe5c8a4f0cbf492656018d3ce"
)

type winPinnedFile struct {
	name          string
	role          string
	sha256        string
	bytes         int64
	version       string
	versionSource string
}

type winPinnedOrigin struct {
	kind          string
	arch          string
	version       string
	versionSource string
	bundleSHA256  string
	msixSHA256    string
	winBuildSHA   string
	files         []winPinnedFile
	licenseKeys   []string
}

type winPinnedLicense struct {
	path   string
	sha256 string
	bytes  int64
}

var winPinnedLicenses = map[string]winPinnedLicense{
	"nanazip": {
		path:   "licenses/NanaZip-License.md",
		sha256: "4123a8c6561828c4303d9bd7991189075f238461b216ce58aac5dd40a6fe0dbe",
		bytes:  27452,
	},
	"readme": {
		path:   "licenses/NanaZip-ReadMe.md",
		sha256: "2448c7e1fdd3116766b2125fbb99cb66165fcfe012a67729810cb7c2e26a50ff",
		bytes:  19375,
	},
	"mileMobility": {
		path:   "licenses/Mile.Mobility-License.md",
		sha256: "64fe7c7656d85f4efbcafa1ebbdc1e07e39d9657f9e3ddd041dd7e78d1572f7c",
		bytes:  1085,
	},
}

var winPinnedOrigins = map[string]winPinnedOrigin{
	"source-built-amd64": {
		kind:          "source-built",
		arch:          "amd64",
		version:       "",
		versionSource: winNoFileVersionSource,
		winBuildSHA:   winSourceBuiltBuildSHA,
		files: []winPinnedFile{
			{name: "NanaZip.Core.dll", role: "core", sha256: "0af77d6b2b9c973979a9d6446e1f896bcfedbb42a5796867c94dcb438631dfd4", bytes: 6448209, version: "", versionSource: winNoFileVersionSource},
		},
		licenseKeys: []string{"nanazip", "readme", "mileMobility"},
	},
	"official-msix-amd64": {
		kind:          "official-msix",
		arch:          "amd64",
		version:       "7.0.1935.0",
		versionSource: winPEFileVersionSource,
		bundleSHA256:  winBundleSHA256,
		msixSHA256:    winX64PackageSHA256,
		files: []winPinnedFile{
			{name: "NanaZip.Core.dll", role: "core", sha256: "2db267f3bd03b502c660e00b3cf4618aaf42a7bcd79fa637b2eb21cb47dcfa25", bytes: 2083328, version: "7.0.1935.0", versionSource: winPEFileVersionSource},
			{name: "NanaZip.Codecs.dll", role: "codecs", sha256: "37f976dbb211bd6f1c1c3b16a647baba1cee75611a3042c2d096db18fd2ee19f", bytes: 1442304, version: "7.0.1935.0", versionSource: winPEFileVersionSource},
			{name: "K7Base.dll", role: "base", sha256: "e6a7f2314d715fce9cf53b474412999a32ca488097db8e8e12a1205844bb84e7", bytes: 64000, version: "7.0.1935.0", versionSource: winPEFileVersionSource},
		},
		licenseKeys: []string{"nanazip", "readme"},
	},
	"official-msix-arm64": {
		kind:          "official-msix",
		arch:          "arm64",
		version:       "7.0.1935.0",
		versionSource: winPEFileVersionSource,
		bundleSHA256:  winBundleSHA256,
		msixSHA256:    winArm64PackageSHA256,
		files: []winPinnedFile{
			{name: "NanaZip.Core.dll", role: "core", sha256: "34e7c0d6adfcacf13bcfdfdd6ecee5173d71b65f1e32a7e8d87d32d723b14e53", bytes: 2510848, version: "7.0.1935.0", versionSource: winPEFileVersionSource},
			{name: "NanaZip.Codecs.dll", role: "codecs", sha256: "9ac8a82f55dc856f7d4861b6dee1c46a20f6ac59d20b5d01b03a4939c0f403e2", bytes: 1418752, version: "7.0.1935.0", versionSource: winPEFileVersionSource},
			{name: "K7Base.dll", role: "base", sha256: "45424682958eac5a4c015818d7c97779106ff535d0e572e421fce9a98ce97bcc", bytes: 56832, version: "7.0.1935.0", versionSource: winPEFileVersionSource},
		},
		licenseKeys: []string{"nanazip", "readme"},
	},
}

type winBuildSource struct {
	WinBuildSHA256 string `json:"winBuildSha256,omitempty"`
	BundleSHA256   string `json:"bundleSha256,omitempty"`
	MSIXSHA256     string `json:"msixSha256,omitempty"`
}

type winBuildFile struct {
	Name          string `json:"name"`
	Role          string `json:"role"`
	SHA256        string `json:"sha256"`
	Bytes         int64  `json:"bytes"`
	Version       string `json:"version"`
	VersionSource string `json:"versionSource"`
}

type winBuildOrigin struct {
	Kind           string         `json:"kind"`
	Arch           string         `json:"arch"`
	ManifestSHA256 string         `json:"manifestSha256"`
	ReleasePin     string         `json:"releasePin"`
	Version        string         `json:"version"`
	VersionSource  string         `json:"versionSource"`
	Files          []winBuildFile `json:"files"`
	Source         winBuildSource `json:"source"`
	LicenseKeys    []string       `json:"licenseKeys"`
}

type winBuildLicense struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type winBuildAdapter struct {
	Name           string   `json:"name"`
	ReadOnly       bool     `json:"readOnly"`
	ImplementedOps []string `json:"implementedOps"`
	WriteOps       []string `json:"writeOps"`
	Notes          string   `json:"notes,omitempty"`
}

type winBuildDoc struct {
	Schema          int    `json:"schema"`
	BuiltAt         string `json:"builtAt"`
	ProtocolVersion int    `json:"protocolVersion"`
	ABIVersion      uint32 `json:"abiVersion"`
	Platform        struct {
		OS   string `json:"os"`
		Arch string `json:"arch"`
	} `json:"platform"`
	Upstream struct {
		Repository string `json:"repository"`
		Tag        string `json:"tag"`
		TagObject  string `json:"tagObject"`
		Commit     string `json:"commit"`
		Version    string `json:"version"`
	} `json:"upstream"`
	Origin   winBuildOrigin             `json:"origin"`
	Licenses map[string]winBuildLicense `json:"licenses"`
	Adapter  winBuildAdapter            `json:"adapter"`

	// Full-manifest fields required by the host Hello validation. RawMessage
	// distinguishes an absent field from a present null/partial field so the
	// four fields can only be accepted as a complete group.
	Source       json.RawMessage `json:"source"`
	Patches      json.RawMessage `json:"patches"`
	Artifacts    json.RawMessage `json:"artifacts"`
	Capabilities json.RawMessage `json:"capabilities"`
}

type winBuildProvenance struct {
	PreparedTreeCommit string `json:"preparedTreeCommit"`
	FileCount          int    `json:"fileCount"`
	PatchOverallSHA256 string `json:"patchOverallSha256"`
	MileMobilityCommit string `json:"mileMobilityCommit"`
}

type winBuildPatch struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

type winBuildArtifact struct {
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type winModuleFile struct {
	name          string
	role          string
	sha256        string
	version       string
	versionSource string
}

// winModule is a validated private resource directory.
type winModule struct {
	dir          string
	originKind   string
	arch         string
	files        []winModuleFile
	licenses     []string
	writeEnabled bool
	fullManifest bool
	declaredCaps *Capabilities
}

func winSHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func winRegularFile(path string) (int64, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return 0, fmt.Errorf("refusing symlink: %s", filepath.Base(path))
	}
	if !fi.Mode().IsRegular() {
		return 0, fmt.Errorf("not a regular file: %s", filepath.Base(path))
	}
	return fi.Size(), nil
}

func winHashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func winSameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x := append([]string(nil), a...)
	y := append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

// winSameStringSet compares two operation lists as exact sets, rejecting
// duplicates and unknown extras.
func winSameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]bool, len(a))
	for _, s := range a {
		if seen[s] {
			return false
		}
		seen[s] = true
	}
	for _, s := range b {
		if !seen[s] {
			return false
		}
		delete(seen, s)
	}
	return len(seen) == 0
}

func winIsLowerHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// winValidateEngineBuildJSON applies the same strict JSON model as the SFX
// manifest parser: bounded size, valid UTF-8, duplicate-field rejection at any
// nesting depth, bounded nesting/keys/items, and no trailing data.
func winValidateEngineBuildJSON(data []byte) error {
	if len(data) == 0 {
		return fmt.Errorf("engine-build.json is empty")
	}
	if len(data) > winEngineBuildMaxBytes {
		return fmt.Errorf("engine-build.json exceeds %d bytes", winEngineBuildMaxBytes)
	}
	if !utf8.Valid(data) {
		return fmt.Errorf("engine-build.json is not valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := winScanEngineBuildJSON(dec, 0); err != nil {
		return err
	}
	tok, err := dec.Token()
	if err == io.EOF {
		return nil
	}
	if err != nil {
		return fmt.Errorf("engine-build.json: malformed JSON")
	}
	_ = tok
	return fmt.Errorf("engine-build.json: trailing data")
}

func winScanEngineBuildJSON(dec *json.Decoder, depth int) error {
	if depth > winEngineBuildMaxJSONDepth {
		return fmt.Errorf("engine-build.json: JSON nesting too deep")
	}
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("engine-build.json: malformed JSON")
	}
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			seen := make(map[string]struct{}, 8)
			for dec.More() {
				ktok, err := dec.Token()
				if err != nil {
					return fmt.Errorf("engine-build.json: malformed JSON")
				}
				key, ok := ktok.(string)
				if !ok {
					return fmt.Errorf("engine-build.json: malformed JSON object key")
				}
				if _, dup := seen[key]; dup {
					return fmt.Errorf("engine-build.json: duplicate JSON field")
				}
				if len(seen) >= winEngineBuildMaxJSONKeys {
					return fmt.Errorf("engine-build.json: too many JSON fields")
				}
				seen[key] = struct{}{}
				if err := winScanEngineBuildJSON(dec, depth+1); err != nil {
					return err
				}
			}
			end, err := dec.Token()
			if err != nil {
				return fmt.Errorf("engine-build.json: malformed JSON")
			}
			if d, ok := end.(json.Delim); !ok || d != '}' {
				return fmt.Errorf("engine-build.json: malformed JSON object")
			}
		case '[':
			count := 0
			for dec.More() {
				count++
				if count > winEngineBuildMaxJSONArrayItems {
					return fmt.Errorf("engine-build.json: too many JSON array items")
				}
				if err := winScanEngineBuildJSON(dec, depth+1); err != nil {
					return err
				}
			}
			end, err := dec.Token()
			if err != nil {
				return fmt.Errorf("engine-build.json: malformed JSON")
			}
			if d, ok := end.(json.Delim); !ok || d != ']' {
				return fmt.Errorf("engine-build.json: malformed JSON array")
			}
		default:
			return fmt.Errorf("engine-build.json: unexpected JSON delimiter")
		}
	}
	return nil
}

// winDecodeStrictField decodes one full-manifest field after the top-level
// strict scan. Nested unknown fields, null values and trailing data are
// rejected; the field name is safe to include in the error, values are not.
func winDecodeStrictField(raw json.RawMessage, name string, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return fmt.Errorf("engine-build.json: %s must not be null or empty", name)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("engine-build.json: %s is invalid", name)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("engine-build.json: %s has trailing data", name)
	}
	return nil
}

func winSafeArtifactSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." {
		return false
	}
	if strings.TrimSpace(seg) != seg || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
		return false
	}
	if strings.ContainsAny(seg, "\\:/*?\"<>|") {
		return false
	}
	for _, r := range seg {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	base := seg
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9",
		// Windows also reserves the superscript-digit aliases and the console
		// device names; reject them rather than treating them as ordinary files.
		"COM¹", "COM²", "COM³", "LPT¹", "LPT²", "LPT³",
		"CONIN$", "CONOUT$":
		return false
	}
	return true
}

// winSafeArtifactKey accepts only canonical forward-slash relative keys under
// the module build root. Backslashes, drive/ADS colons, absolute paths,
// traversal/empty/dot segments, trailing dots/spaces and reserved Windows
// device names are rejected so one file cannot be addressed by two keys.
func winSafeArtifactKey(key string) bool {
	if key == "" || strings.TrimSpace(key) != key {
		return false
	}
	if strings.Contains(key, "\\") || strings.HasPrefix(key, "/") || strings.HasSuffix(key, "/") {
		return false
	}
	if path.IsAbs(key) || path.Clean(key) != key {
		return false
	}
	for _, seg := range strings.Split(key, "/") {
		if !winSafeArtifactSegment(seg) {
			return false
		}
	}
	return true
}

// winValidateFullSource checks the full-manifest source and patch provenance
// against the embedded manifest_source.json. The patch overall digest is a
// pinned constant because the worker embeds only the patch metadata, not the
// patch bytes; the Windows test re-computes it from the real patch files.
func winValidateFullSource(src winBuildProvenance, patches []winBuildPatch) error {
	var source struct {
		Upstream struct {
			Commit string `json:"commit"`
		} `json:"upstream"`
		Dependency struct {
			Commit string `json:"commit"`
		} `json:"dependency"`
		Patches []struct {
			File   string `json:"file"`
			SHA256 string `json:"sha256"`
		} `json:"patches"`
	}
	if err := json.Unmarshal(sourceManifestJSON, &source); err != nil {
		return fmt.Errorf("embedded source manifest is invalid")
	}
	if src.PreparedTreeCommit != winUpstreamCommit || src.PreparedTreeCommit != source.Upstream.Commit {
		return fmt.Errorf("engine-build.json: source preparedTreeCommit does not match the pinned upstream")
	}
	if src.MileMobilityCommit != winExpectedMileMobilityCommit || src.MileMobilityCommit != source.Dependency.Commit {
		return fmt.Errorf("engine-build.json: source mileMobilityCommit does not match the pinned dependency")
	}
	if !winIsLowerHex(src.PatchOverallSHA256, 64) || src.PatchOverallSHA256 != winExpectedPatchOverallSHA256 {
		return fmt.Errorf("engine-build.json: source patchOverallSha256 does not match the pinned patches")
	}
	if src.FileCount <= 0 {
		return fmt.Errorf("engine-build.json: source fileCount must be positive")
	}
	if len(source.Patches) == 0 || len(patches) != len(source.Patches) {
		return fmt.Errorf("engine-build.json: patches do not match the pinned source patch list")
	}
	for i, p := range patches {
		want := source.Patches[i]
		if p.File == "" || p.File != want.File || !winIsLowerHex(p.SHA256, 64) || p.SHA256 != want.SHA256 {
			return fmt.Errorf("engine-build.json: patches do not match the pinned source patch list")
		}
	}
	return nil
}

func winValidateDeclaredCapabilities(caps Capabilities) error {
	if len(caps.Formats) == 0 {
		return fmt.Errorf("engine-build.json: capabilities have no formats")
	}
	seen := make(map[string]struct{}, len(caps.Formats))
	for _, f := range caps.Formats {
		if f.Name == "" {
			return fmt.Errorf("engine-build.json: capabilities contain an empty format name")
		}
		if _, dup := seen[f.Name]; dup {
			return fmt.Errorf("engine-build.json: capabilities contain a duplicate format")
		}
		seen[f.Name] = struct{}{}
		for _, ext := range f.Extensions {
			if ext == "" {
				return fmt.Errorf("engine-build.json: capabilities contain an empty extension")
			}
		}
	}
	seen = make(map[string]struct{}, len(caps.Codecs))
	for _, c := range caps.Codecs {
		if c.Name == "" {
			return fmt.Errorf("engine-build.json: capabilities contain an empty codec name")
		}
		if _, dup := seen[c.Name]; dup {
			return fmt.Errorf("engine-build.json: capabilities contain a duplicate codec")
		}
		seen[c.Name] = struct{}{}
	}
	seen = make(map[string]struct{}, len(caps.Hashers))
	for _, h := range caps.Hashers {
		if h.Name == "" {
			return fmt.Errorf("engine-build.json: capabilities contain an empty hasher name")
		}
		if _, dup := seen[h.Name]; dup {
			return fmt.Errorf("engine-build.json: capabilities contain a duplicate hasher")
		}
		seen[h.Name] = struct{}{}
	}
	return nil
}

// winValidateFullArtifacts requires the artifact set to be exactly the worker
// executable plus the pinned origin files and licenses, addressed relative to
// filepath.Dir(moduleDir). Origin/license files were already hashed against
// their pins above; the worker executable is hashed here. No extra, missing,
// aliased or unsafe key is accepted.
func winValidateFullArtifacts(artifacts map[string]winBuildArtifact, pin winPinnedOrigin, abs, workerPath string) error {
	moduleBase := filepath.Base(abs)
	if !winSafeArtifactSegment(moduleBase) {
		return fmt.Errorf("engine-build.json: module directory name is not usable for artifact keys")
	}
	buildRoot := filepath.Dir(abs)
	if workerPath == "" {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("engine-build.json: can't locate the worker executable")
		}
		workerPath = exe
	}
	workerAbs, err := filepath.Abs(workerPath)
	if err != nil {
		return fmt.Errorf("engine-build.json: can't resolve the worker executable")
	}
	workerRel, err := filepath.Rel(buildRoot, workerAbs)
	if err != nil || workerRel == "." || workerRel == ".." || strings.HasPrefix(workerRel, ".."+string(filepath.Separator)) || filepath.IsAbs(workerRel) {
		return fmt.Errorf("engine-build.json: worker executable is outside the module build root")
	}
	workerKey := filepath.ToSlash(workerRel)
	if !winSafeArtifactKey(workerKey) {
		return fmt.Errorf("engine-build.json: worker executable path is not a safe artifact key")
	}
	size, err := winRegularFile(workerAbs)
	if err != nil {
		return fmt.Errorf("worker executable: %w", err)
	}
	sum, n, err := winHashFile(workerAbs)
	if err != nil {
		return fmt.Errorf("worker executable: %w", err)
	}
	if n != size {
		return fmt.Errorf("worker executable: size changed while hashing")
	}
	expected := make(map[string]winBuildArtifact, 1+len(pin.files)+len(pin.licenseKeys))
	expected[workerKey] = winBuildArtifact{SHA256: sum, Bytes: n}
	for _, f := range pin.files {
		key := moduleBase + "/" + f.name
		if _, dup := expected[key]; dup {
			return fmt.Errorf("engine-build.json: artifact keys collide")
		}
		expected[key] = winBuildArtifact{SHA256: f.sha256, Bytes: f.bytes}
	}
	for _, lk := range pin.licenseKeys {
		pl := winPinnedLicenses[lk]
		key := moduleBase + "/" + pl.path
		if _, dup := expected[key]; dup {
			return fmt.Errorf("engine-build.json: artifact keys collide")
		}
		expected[key] = winBuildArtifact{SHA256: pl.sha256, Bytes: pl.bytes}
	}
	if len(artifacts) != len(expected) {
		return fmt.Errorf("engine-build.json: artifacts do not match the pinned module resources")
	}
	for key, art := range artifacts {
		if !winSafeArtifactKey(key) {
			return fmt.Errorf("engine-build.json: unsafe artifact path")
		}
		want, ok := expected[key]
		if !ok {
			return fmt.Errorf("engine-build.json: unexpected artifact path")
		}
		if art.Bytes <= 0 || !winIsLowerHex(art.SHA256, 64) || art.Bytes != want.Bytes || art.SHA256 != want.SHA256 {
			return fmt.Errorf("engine-build.json: artifact does not match the pinned module resource")
		}
	}
	for key := range expected {
		if _, ok := artifacts[key]; !ok {
			return fmt.Errorf("engine-build.json: artifacts are missing a pinned module resource")
		}
	}
	return nil
}

// winApplyFullManifest validates the full group as a unit. Any present field
// requires all four; all absent keeps the legacy basic manifest accepted.
func winApplyFullManifest(doc winBuildDoc, m *winModule, pin winPinnedOrigin, abs, workerPath string) error {
	present := 0
	if len(bytes.TrimSpace(doc.Source)) > 0 {
		present++
	}
	if len(bytes.TrimSpace(doc.Patches)) > 0 {
		present++
	}
	if len(bytes.TrimSpace(doc.Artifacts)) > 0 {
		present++
	}
	if len(bytes.TrimSpace(doc.Capabilities)) > 0 {
		present++
	}
	if present == 0 {
		return nil
	}
	if present != 4 {
		return fmt.Errorf("engine-build.json: source, patches, artifacts and capabilities must all be present")
	}
	var src winBuildProvenance
	if err := winDecodeStrictField(doc.Source, "source", &src); err != nil {
		return err
	}
	var patches []winBuildPatch
	if err := winDecodeStrictField(doc.Patches, "patches", &patches); err != nil {
		return err
	}
	var artifacts map[string]winBuildArtifact
	if err := winDecodeStrictField(doc.Artifacts, "artifacts", &artifacts); err != nil {
		return err
	}
	var caps Capabilities
	if err := winDecodeStrictField(doc.Capabilities, "capabilities", &caps); err != nil {
		return err
	}
	if err := winValidateFullSource(src, patches); err != nil {
		return err
	}
	if err := winValidateDeclaredCapabilities(caps); err != nil {
		return err
	}
	if err := winValidateFullArtifacts(artifacts, pin, abs, workerPath); err != nil {
		return err
	}
	m.declaredCaps = &caps
	m.fullManifest = true
	return nil
}

var procFreeLibrary = kernel32.NewProc("FreeLibrary")

func winFreeLibrary(h uintptr) {
	if h != 0 {
		procFreeLibrary.Call(h)
	}
}

// verifyLiveCapabilities enforces that a full manifest's declared capability
// snapshot is exactly what the loaded Core reports. Legacy basic manifests
// have no declaration and keep their existing behavior.
func (m *winModule) verifyLiveCapabilities(live Capabilities) error {
	if m == nil || m.declaredCaps == nil {
		return nil
	}
	// Normalize the live snapshot through the same wire shape the host sees in
	// helloAck before comparing. This keeps nil/empty slice semantics identical
	// to the host DeepEqual without masking any value or order difference.
	raw, err := json.Marshal(live)
	if err != nil {
		return fmt.Errorf("engine-build.json capabilities can't be compared")
	}
	var liveWire Capabilities
	if err := json.Unmarshal(raw, &liveWire); err != nil {
		return fmt.Errorf("engine-build.json capabilities can't be compared")
	}
	if !reflect.DeepEqual(*m.declaredCaps, liveWire) {
		return fmt.Errorf("engine-build.json capabilities do not match the loaded engine")
	}
	return nil
}

// validateWindowsModule checks engine-build.json, the pinned origin, the DLL
// bytes/versions and the license texts before any DLL is loaded. It is the
// worker-startup gate; the host protocol never sees a partially validated set.
func validateWindowsModule(moduleDir string) (*winModule, error) {
	return validateWindowsModuleAt(moduleDir, "")
}

// validateWindowsModuleAt is validateWindowsModule with an explicit worker
// executable path. Production passes "" and resolves os.Executable(); tests use
// a synthetic worker file so full-manifest artifact keys can be exercised
// without running the real worker binary.
func validateWindowsModuleAt(moduleDir, workerPath string) (*winModule, error) {
	abs, err := filepath.Abs(moduleDir)
	if err != nil {
		return nil, fmt.Errorf("module directory: %w", err)
	}
	data, err := os.ReadFile(filepath.Join(abs, "engine-build.json"))
	if err != nil {
		return nil, fmt.Errorf("engine-build.json: %w", err)
	}
	if err := winValidateEngineBuildJSON(data); err != nil {
		return nil, err
	}
	var doc winBuildDoc
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("engine-build.json: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("engine-build.json: trailing data")
	}
	if doc.Schema != 1 {
		return nil, fmt.Errorf("engine-build.json: unsupported schema %d", doc.Schema)
	}
	if strings.TrimSpace(doc.BuiltAt) == "" {
		return nil, fmt.Errorf("engine-build.json: builtAt is missing")
	}
	if doc.ProtocolVersion != protocolVersion {
		return nil, fmt.Errorf("engine-build.json: protocol %d does not match worker protocol %d", doc.ProtocolVersion, protocolVersion)
	}
	if doc.ABIVersion != winComABIVersion {
		return nil, fmt.Errorf("engine-build.json: ABI %d does not match Windows COM adapter ABI %d", doc.ABIVersion, winComABIVersion)
	}
	if doc.Platform.OS != "windows" {
		return nil, fmt.Errorf("engine-build.json: platform %q is not windows", doc.Platform.OS)
	}
	if doc.Platform.Arch != runtime.GOARCH {
		return nil, fmt.Errorf("engine-build.json: platform arch %q does not match this worker (%s)", doc.Platform.Arch, runtime.GOARCH)
	}
	up := doc.Upstream
	if up.Repository != winUpstreamRepository || up.Tag != winUpstreamTag || up.TagObject != winUpstreamTagObject || up.Commit != winUpstreamCommit || up.Version != winUpstreamTag {
		return nil, fmt.Errorf("engine-build.json: upstream provenance does not match pinned NanaZip %s", winUpstreamTag)
	}
	key := doc.Origin.Kind + "-" + doc.Origin.Arch
	pin, ok := winPinnedOrigins[key]
	if !ok {
		return nil, fmt.Errorf("engine-build.json: unknown or unsupported origin %q", key)
	}
	if doc.Origin.Kind != pin.kind || doc.Origin.Arch != pin.arch {
		return nil, fmt.Errorf("engine-build.json: origin %q does not match pin", key)
	}
	if doc.Origin.Arch != runtime.GOARCH {
		return nil, fmt.Errorf("engine-build.json: origin arch %q is not runnable on %s", doc.Origin.Arch, runtime.GOARCH)
	}
	if doc.Origin.ManifestSHA256 != winReleasePinSHA256 {
		return nil, fmt.Errorf("engine-build.json: origin manifestSha256 does not match the pinned release manifest")
	}
	if doc.Origin.ReleasePin != winReleasePinRelPath {
		return nil, fmt.Errorf("engine-build.json: origin releasePin %q is not %q", doc.Origin.ReleasePin, winReleasePinRelPath)
	}
	if doc.Origin.Version != pin.version || doc.Origin.VersionSource != pin.versionSource {
		return nil, fmt.Errorf("engine-build.json: origin version %q/%q does not match pin %q/%q", doc.Origin.Version, doc.Origin.VersionSource, pin.version, pin.versionSource)
	}
	switch pin.kind {
	case "source-built":
		if doc.Origin.Source.WinBuildSHA256 != pin.winBuildSHA || doc.Origin.Source.BundleSHA256 != "" || doc.Origin.Source.MSIXSHA256 != "" {
			return nil, fmt.Errorf("engine-build.json: source-built origin has wrong source hashes")
		}
	case "official-msix":
		if doc.Origin.Source.BundleSHA256 != winBundleSHA256 || doc.Origin.Source.MSIXSHA256 != pin.msixSHA256 || doc.Origin.Source.WinBuildSHA256 != "" {
			return nil, fmt.Errorf("engine-build.json: official origin has wrong source hashes")
		}
	}
	if !winSameStrings(doc.Origin.LicenseKeys, pin.licenseKeys) {
		return nil, fmt.Errorf("engine-build.json: origin licenseKeys do not match pin")
	}
	// Files: exactly the pinned set, each byte/version identical to the pin and to disk.
	if len(doc.Origin.Files) != len(pin.files) {
		return nil, fmt.Errorf("engine-build.json: origin lists %d files, pin requires %d", len(doc.Origin.Files), len(pin.files))
	}
	pinByName := make(map[string]winPinnedFile, len(pin.files))
	for _, f := range pin.files {
		pinByName[f.name] = f
	}
	seen := make(map[string]bool, len(pin.files))
	for _, f := range doc.Origin.Files {
		if f.Name == "" || filepath.Base(f.Name) != f.Name || strings.ContainsAny(f.Name, `\/`) || f.Name == "." || f.Name == ".." {
			return nil, fmt.Errorf("engine-build.json: unsafe file name %q", f.Name)
		}
		if seen[f.Name] {
			return nil, fmt.Errorf("engine-build.json: duplicate file %q", f.Name)
		}
		seen[f.Name] = true
		pf, ok := pinByName[f.Name]
		if !ok {
			return nil, fmt.Errorf("engine-build.json: unpinned origin file %q", f.Name)
		}
		if f.Role != pf.role || f.SHA256 != pf.sha256 || f.Bytes != pf.bytes || f.Version != pf.version || f.VersionSource != pf.versionSource {
			return nil, fmt.Errorf("engine-build.json: file %q does not match pin", f.Name)
		}
		path := filepath.Join(abs, f.Name)
		size, err := winRegularFile(path)
		if err != nil {
			return nil, fmt.Errorf("origin file %s: %w", f.Name, err)
		}
		if size != pf.bytes {
			return nil, fmt.Errorf("origin file %s: size %d does not match pin %d", f.Name, size, pf.bytes)
		}
		got, n, err := winHashFile(path)
		if err != nil {
			return nil, fmt.Errorf("origin file %s: %w", f.Name, err)
		}
		if n != pf.bytes || got != pf.sha256 {
			return nil, fmt.Errorf("origin file %s: sha256 %s does not match pin %s", f.Name, got, pf.sha256)
		}
		version, verr := winReadFileVersion(path)
		switch pf.versionSource {
		case winPEFileVersionSource:
			if verr != nil || version != pf.version {
				return nil, fmt.Errorf("origin file %s: PE version does not match pinned %s (got %q, %v)", f.Name, pf.version, version, verr)
			}
		case winNoFileVersionSource:
			// The source-built DLL has no PE version resource; the manifest must not fake one.
			if pf.version != "" {
				return nil, fmt.Errorf("origin file %s: pinned source-built version must be empty", f.Name)
			}
			if verr == nil && version != "" {
				return nil, fmt.Errorf("origin file %s: PE version %q appears though the source-built pin has none", f.Name, version)
			}
		default:
			return nil, fmt.Errorf("origin file %s: unknown version source %q", f.Name, pf.versionSource)
		}
	}
	if len(seen) != len(pin.files) {
		return nil, fmt.Errorf("engine-build.json: origin is missing required files")
	}
	// Licenses: exactly the pinned set, present on disk with pinned bytes.
	if len(doc.Licenses) != len(pin.licenseKeys) {
		return nil, fmt.Errorf("engine-build.json: %d licenses listed, pin requires %d", len(doc.Licenses), len(pin.licenseKeys))
	}
	licenses := make([]string, 0, len(pin.licenseKeys))
	for _, key := range pin.licenseKeys {
		lic, ok := doc.Licenses[key]
		if !ok {
			return nil, fmt.Errorf("engine-build.json: missing license %q", key)
		}
		pl, ok := winPinnedLicenses[key]
		if !ok {
			return nil, fmt.Errorf("engine-build.json: unpinned license key %q", key)
		}
		if lic.Path != pl.path || lic.SHA256 != pl.sha256 || lic.Bytes != pl.bytes {
			return nil, fmt.Errorf("engine-build.json: license %q does not match pin", key)
		}
		path := filepath.Join(abs, filepath.FromSlash(pl.path))
		size, err := winRegularFile(path)
		if err != nil {
			return nil, fmt.Errorf("license %s: %w", key, err)
		}
		got, n, err := winHashFile(path)
		if err != nil {
			return nil, fmt.Errorf("license %s: %w", key, err)
		}
		if size != pl.bytes || n != pl.bytes || got != pl.sha256 {
			return nil, fmt.Errorf("license %s: content does not match pin", key)
		}
		licenses = append(licenses, pl.path)
	}
	// The adapter declares one of two exact profiles: legacy read-only or
	// explicit read-write. A read-only manifest never enables writes at
	// runtime; a write manifest must name the two safe output operations.
	if doc.Adapter.Name != winAdapterName {
		return nil, fmt.Errorf("engine-build.json: adapter %q is not %q", doc.Adapter.Name, winAdapterName)
	}
	readOnlyOps := strings.Split(winReadOnlyOpsCSV, ",")
	writeOps := strings.Split(winWriteOpsCSV, ",")
	readWriteOps := strings.Split(winReadWriteOpsCSV, ",")
	writeEnabled := false
	if doc.Adapter.ReadOnly {
		if len(doc.Adapter.WriteOps) != 0 {
			return nil, fmt.Errorf("engine-build.json: read-only adapter must not declare writeOps")
		}
		if !winSameStringSet(doc.Adapter.ImplementedOps, readOnlyOps) {
			return nil, fmt.Errorf("engine-build.json: read-only adapter implementedOps must be %s", winReadOnlyOpsCSV)
		}
	} else {
		if !winSameStringSet(doc.Adapter.WriteOps, writeOps) {
			return nil, fmt.Errorf("engine-build.json: write adapter writeOps must be %s", winWriteOpsCSV)
		}
		if !winSameStringSet(doc.Adapter.ImplementedOps, readWriteOps) {
			return nil, fmt.Errorf("engine-build.json: write adapter implementedOps must be %s", winReadWriteOpsCSV)
		}
		writeEnabled = true
	}
	m := &winModule{dir: abs, originKind: pin.kind, arch: pin.arch, licenses: licenses, writeEnabled: writeEnabled}
	for _, pf := range pin.files {
		m.files = append(m.files, winModuleFile{name: pf.name, role: pf.role, sha256: pf.sha256, version: pf.version, versionSource: pf.versionSource})
	}
	if err := winApplyFullManifest(doc, m, pin, abs, workerPath); err != nil {
		return nil, err
	}
	return m, nil
}
