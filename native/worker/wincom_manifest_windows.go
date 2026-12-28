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
	"path/filepath"
	"runtime"
	"sort"
	"strings"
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

// validateWindowsModule checks engine-build.json, the pinned origin, the DLL
// bytes/versions and the license texts before any DLL is loaded. It is the
// worker-startup gate; the host protocol never sees a partially validated set.
func validateWindowsModule(moduleDir string) (*winModule, error) {
	abs, err := filepath.Abs(moduleDir)
	if err != nil {
		return nil, fmt.Errorf("module directory: %w", err)
	}
	data, err := os.ReadFile(filepath.Join(abs, "engine-build.json"))
	if err != nil {
		return nil, fmt.Errorf("engine-build.json: %w", err)
	}
	var doc winBuildDoc
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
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
	return m, nil
}
