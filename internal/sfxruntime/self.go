package sfxruntime

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"mygozip/internal/archive"
	"mygozip/internal/safefs"
	"mygozip/internal/sfxformat"
)

const (
	// TemplateBuildID is the fixed build identity written to the container
	// manifest for this host template generation. It is a format/version fact,
	// not a trust claim.
	TemplateBuildID = "mygozip-sfx-host-v1"
	// PlaceholderName is the only file in the source-checkout placeholder
	// embed tree. A template built without runtime assets is rejected.
	PlaceholderName = "PLACEHOLDER"
	// EngineBuildFileName is the worker module metadata file embedded beside
	// the worker/Core resources. It is not a manifest resource; its digest is
	// bound into the runtime build id below.
	EngineBuildFileName = "engine-build.json"
	// RuntimeDirName is the module directory below the private per-run temp
	// root. engine-build.json artifacts keys are relative to the temp root, so
	// they are fixed ("runtime/engine-worker.exe", "runtime/NanaZip.Core.dll",
	// ...) and never contain the random run id.
	RuntimeDirName = "runtime"
	// ExpectedUpstreamTag and ExpectedUpstreamCommit pin the NanaZip stable
	// source of the embedded Windows Core.
	ExpectedUpstreamTag    = "7.0.1935.0"
	ExpectedUpstreamCommit = "b41904d1c7d5ea8401af91b107f8f6c9411d3df5"
	// ExpectedPatchOverallSHA256 is sha256 over the concatenation of the
	// native/worker/manifest_source.json patch files in order (the exact
	// algorithm of native/scripts/write-build-manifest.mjs, verified against
	// the prepared source tree's .mygozip-prepared marker).
	ExpectedPatchOverallSHA256 = "5cf93de72a1fc26b31e565e6425f49bf9f800355c657553099d096035deaf91f"
	// ExpectedMileMobilityCommit pins the Mile.Mobility dependency recorded in
	// manifest_source.json.
	ExpectedMileMobilityCommit = "e4f1c2eb60e902bfe5c8a4f0cbf492656018d3ce"
)

// selfFile is the opened SFX executable and its verified container view.
type selfFile struct {
	path         string
	file         *os.File
	size         int64
	container    *sfxformat.Container
	manifest     sfxformat.Manifest
	manifestJSON []byte
}

func (s *selfFile) Close() error {
	if s == nil || s.file == nil {
		return nil
	}
	return s.file.Close()
}

// openSelf opens the SFX read-only and runs the full A1 structural, layout,
// manifest and hash verification. It then checks the target architecture and
// the fixed template build id. No file is written.
func openSelf(path string) (*selfFile, error) {
	if path == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, newError(CodeSelfInvalid, "can't locate the executable", err)
		}
		path = exe
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, newError(CodeSelfInvalid, "can't resolve the executable path", err)
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, newError(CodeSelfInvalid, "the executable is not readable", err)
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, newError(CodeSelfInvalid, "the executable is not a regular file", err)
	}
	c, err := sfxformat.OpenContainer(f, fi.Size())
	if err != nil {
		_ = f.Close()
		return nil, newError(CodeSelfInvalid, "the SFX container is invalid", err)
	}
	m := c.Manifest()
	if m.Schema != sfxformat.ManifestSchema || m.Format != sfxformat.Format7z {
		_ = f.Close()
		return nil, newError(CodeSelfInvalid, "unsupported SFX manifest schema or format", nil)
	}
	if string(m.TargetArch) != runtime.GOARCH {
		_ = f.Close()
		return nil, errorf(CodeSelfArchMismatch, "the SFX target architecture %s does not match this host %s", m.TargetArch, runtime.GOARCH)
	}
	if m.Template.BuildID != TemplateBuildID {
		_ = f.Close()
		return nil, newError(CodeSelfInvalid, "the SFX template build id does not match this host", nil)
	}
	return &selfFile{path: abs, file: f, size: fi.Size(), container: c, manifest: m, manifestJSON: c.ManifestJSON()}, nil
}

// embeddedFile is one verified embedded runtime resource.
type embeddedFile struct {
	Name   string
	Role   sfxformat.ResourceRole
	Size   uint64
	SHA256 string
}

// embeddedRuntime is the verified embedded runtime tree.
type embeddedRuntime struct {
	files           []embeddedFile
	engineBuildJSON []byte
	workerName      string
	engineBuildID   string
}

// RuntimeBuildID computes the deterministic runtime build identity that binds
// the manifest's createdBy.engineBuildId to the embedded resources and
// engine-build.json. The A6 builder must set createdBy.engineBuildId to this
// value; the host recomputes and rejects a mismatch. It is a factual binding,
// not authentication.
func RuntimeBuildID(resources []sfxformat.Resource, engineBuildJSON []byte) string {
	sorted := append([]sfxformat.Resource(nil), resources...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Role != sorted[j].Role {
			return sorted[i].Role < sorted[j].Role
		}
		return sorted[i].Name < sorted[j].Name
	})
	h := sha256.New()
	_, _ = h.Write([]byte("mygozip.sfx.runtime.v1\n"))
	for _, r := range sorted {
		_, _ = fmt.Fprintf(h, "%s\x00%s\x00%d\x00%s\n", r.Role, r.Name, r.Size, r.SHA256)
	}
	eb := sha256.Sum256(engineBuildJSON)
	_, _ = fmt.Fprintf(h, "%s\x00%d\x00%s\n", EngineBuildFileName, len(engineBuildJSON), hex.EncodeToString(eb[:]))
	return "sfx-runtime-sha256:" + hex.EncodeToString(h.Sum(nil))
}

// verifyEmbedded compares every manifest resource to the actual embedded
// bytes (exact name, role, size and SHA-256), rejects unknown embedded files
// and validates the embedded engine-build.json against the manifest and the
// computed runtime build id.
func verifyEmbedded(fsys fs.FS, m sfxformat.Manifest) (*embeddedRuntime, error) {
	if fsys == nil {
		return nil, newError(CodeResourceMismatch, "no embedded runtime tree is available", nil)
	}
	byName := make(map[string]sfxformat.Resource, len(m.Resources))
	for _, r := range m.Resources {
		if err := validateWindowsRelativePath(r.Name); err != nil {
			return nil, newError(CodeUnsafeName, "a manifest resource name is not a safe Windows name: "+r.Name, err)
		}
		byName[r.Name] = r
	}
	allowed := make(map[string]bool, len(m.Resources)+1)
	for _, r := range m.Resources {
		allowed[r.Name] = true
	}
	allowed[EngineBuildFileName] = true

	seen := make(map[string]bool)
	placeholder := false
	walkErr := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if p == PlaceholderName {
			placeholder = true
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("embedded entry %q is not a regular file", p)
		}
		if !allowed[p] {
			return fmt.Errorf("unexpected embedded file %q", p)
		}
		if seen[p] {
			return fmt.Errorf("duplicate embedded file %q", p)
		}
		seen[p] = true
		return nil
	})
	if walkErr != nil {
		return nil, newError(CodeResourceMismatch, "the embedded runtime tree is invalid", walkErr)
	}
	if placeholder {
		if len(seen) == 0 {
			return nil, newError(CodeResourceMismatch, "this host template has no embedded runtime (source placeholder); rebuild the SFX host template", nil)
		}
		return nil, newError(CodeResourceMismatch, "unexpected placeholder beside embedded runtime files", nil)
	}
	rt := &embeddedRuntime{}
	for _, r := range m.Resources {
		f, err := fsys.Open(r.Name)
		if err != nil {
			return nil, newError(CodeResourceMismatch, "an embedded runtime resource is missing: "+r.Name, err)
		}
		size, sum, herr := hashFSFile(f)
		_ = f.Close()
		if herr != nil {
			return nil, newError(CodeResourceMismatch, "can't read embedded resource: "+r.Name, herr)
		}
		if size != r.Size || sum != strings.ToLower(r.SHA256) {
			return nil, newError(CodeResourceMismatch, "embedded resource does not match the manifest: "+r.Name, nil)
		}
		rt.files = append(rt.files, embeddedFile{Name: r.Name, Role: r.Role, Size: r.Size, SHA256: strings.ToLower(r.SHA256)})
		if r.Role == sfxformat.RoleWorker {
			rt.workerName = r.Name
		}
	}
	if rt.workerName == "" {
		return nil, newError(CodeResourceMismatch, "the manifest has no worker resource", nil)
	}
	ebFile, err := fsys.Open(EngineBuildFileName)
	if err != nil {
		return nil, newError(CodeResourceMismatch, "engine-build.json is missing from the embedded runtime", err)
	}
	ebData, rerr := io.ReadAll(io.LimitReader(ebFile, 1<<20+1))
	_ = ebFile.Close()
	if rerr != nil || len(ebData) > 1<<20 {
		return nil, newError(CodeResourceMismatch, "engine-build.json is unreadable or too large", rerr)
	}
	if err := verifyEngineBuild(ebData, m, byName); err != nil {
		return nil, err
	}
	rt.engineBuildJSON = ebData
	rt.engineBuildID = RuntimeBuildID(m.Resources, ebData)
	if rt.engineBuildID != m.CreatedBy.EngineBuildID {
		return nil, newError(CodeRuntimeMismatch, "the embedded runtime build id does not match the SFX manifest", nil)
	}
	sort.Slice(rt.files, func(i, j int) bool { return rt.files[i].Name < rt.files[j].Name })
	return rt, nil
}

func hashFSFile(f fs.File) (uint64, string, error) {
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return uint64(n), hex.EncodeToString(h.Sum(nil)), nil
}

type engineBuildDoc struct {
	Schema          int    `json:"schema"`
	BuiltAt         string `json:"builtAt"`
	ProtocolVersion int    `json:"protocolVersion"`
	ABIVersion      int    `json:"abiVersion"`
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
	Origin struct {
		Kind          string            `json:"kind"`
		Arch          string            `json:"arch"`
		ManifestSHA   string            `json:"manifestSha256"`
		ReleasePin    string            `json:"releasePin"`
		Version       string            `json:"version"`
		VersionSource string            `json:"versionSource"`
		Files         []engineBuildFile `json:"files"`
		Source        json.RawMessage   `json:"source"`
		LicenseKeys   []string          `json:"licenseKeys"`
	} `json:"origin"`
	// Full-manifest fields required by the host Hello validation. They are
	// optional here so a basic manifest can still be used for pure runtime
	// tests; when any is present, all are required and validated.
	Source       *engineBuildSource             `json:"source,omitempty"`
	Patches      []engineBuildPatch             `json:"patches,omitempty"`
	Artifacts    map[string]engineBuildArtifact `json:"artifacts,omitempty"`
	Capabilities json.RawMessage                `json:"capabilities,omitempty"`
	Licenses     map[string]struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
		Bytes  int64  `json:"bytes"`
	} `json:"licenses"`
	Adapter struct {
		Name           string   `json:"name"`
		ReadOnly       bool     `json:"readOnly"`
		ImplementedOps []string `json:"implementedOps"`
		WriteOps       []string `json:"writeOps"`
		Notes          string   `json:"notes"`
	} `json:"adapter"`
}

type engineBuildSource struct {
	PreparedTreeCommit string `json:"preparedTreeCommit"`
	FileCount          int    `json:"fileCount"`
	PatchOverallSHA256 string `json:"patchOverallSha256"`
	MileMobilityCommit string `json:"mileMobilityCommit"`
}

type engineBuildPatch struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

type engineBuildArtifact struct {
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type engineBuildFile struct {
	Name          string `json:"name"`
	Role          string `json:"role"`
	SHA256        string `json:"sha256"`
	Bytes         int64  `json:"bytes"`
	Version       string `json:"version"`
	VersionSource string `json:"versionSource"`
}

// verifyEngineBuild cross-checks engine-build.json against the manifest
// resources so the worker's startup gate and the SFX manifest describe the
// same Core/support/license bytes and a write-enabled extractApproved adapter.
func verifyEngineBuild(data []byte, m sfxformat.Manifest, byName map[string]sfxformat.Resource) error {
	var doc engineBuildDoc
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return newError(CodeResourceMismatch, "engine-build.json is invalid", err)
	}
	if dec.More() {
		return newError(CodeResourceMismatch, "engine-build.json has trailing data", nil)
	}
	if doc.Schema != 1 || strings.TrimSpace(doc.BuiltAt) == "" || doc.ProtocolVersion <= 0 || doc.ABIVersion <= 0 {
		return newError(CodeResourceMismatch, "engine-build.json has an unsupported schema or version", nil)
	}
	if doc.Platform.OS != "windows" || doc.Platform.Arch != string(m.TargetArch) {
		return newError(CodeResourceMismatch, "engine-build.json platform does not match the manifest target", nil)
	}
	if doc.Upstream.Tag != ExpectedUpstreamTag || doc.Upstream.Commit != ExpectedUpstreamCommit {
		return newError(CodeResourceMismatch, "engine-build.json upstream does not match the pinned NanaZip source", nil)
	}
	if doc.Origin.Arch != string(m.TargetArch) || doc.Origin.ReleasePin != "native/windows/release-pin.json" {
		return newError(CodeResourceMismatch, "engine-build.json origin does not match the target architecture or pin", nil)
	}
	if doc.Adapter.Name != "wincom" || doc.Adapter.ReadOnly || !containsString(doc.Adapter.ImplementedOps, "extractApproved") || !containsString(doc.Adapter.WriteOps, "extractApproved") {
		return newError(CodeResourceMismatch, "engine-build.json does not describe a write-enabled extractApproved adapter", nil)
	}
	if len(doc.Origin.Files) == 0 || len(doc.Origin.LicenseKeys) == 0 || len(doc.Licenses) != len(doc.Origin.LicenseKeys) {
		return newError(CodeResourceMismatch, "engine-build.json origin files or licenses are incomplete", nil)
	}
	covered := make(map[string]bool, len(m.Resources))
	for _, f := range doc.Origin.Files {
		r, ok := byName[f.Name]
		if !ok || r.Role == sfxformat.RoleLicense || r.Role == sfxformat.RoleWorker {
			return newError(CodeResourceMismatch, "engine-build.json lists an origin file that is not a manifest core/support resource: "+f.Name, nil)
		}
		if f.Bytes < 0 || uint64(f.Bytes) != r.Size || !strings.EqualFold(f.SHA256, r.SHA256) {
			return newError(CodeResourceMismatch, "engine-build.json origin file does not match the manifest: "+f.Name, nil)
		}
		if covered[f.Name] {
			return newError(CodeResourceMismatch, "engine-build.json lists a duplicate origin file: "+f.Name, nil)
		}
		covered[f.Name] = true
	}
	for _, key := range doc.Origin.LicenseKeys {
		lic, ok := doc.Licenses[key]
		if !ok {
			return newError(CodeResourceMismatch, "engine-build.json is missing a license entry", nil)
		}
		r, ok := byName[lic.Path]
		if !ok || r.Role != sfxformat.RoleLicense {
			return newError(CodeResourceMismatch, "engine-build.json license is not a manifest license resource: "+lic.Path, nil)
		}
		if lic.Bytes < 0 || uint64(lic.Bytes) != r.Size || !strings.EqualFold(lic.SHA256, r.SHA256) {
			return newError(CodeResourceMismatch, "engine-build.json license does not match the manifest: "+lic.Path, nil)
		}
		if covered[lic.Path] {
			return newError(CodeResourceMismatch, "engine-build.json lists a duplicate license: "+lic.Path, nil)
		}
		covered[lic.Path] = true
	}
	for _, r := range m.Resources {
		if r.Role == sfxformat.RoleWorker {
			if covered[r.Name] {
				return newError(CodeResourceMismatch, "the worker resource is also listed in engine-build.json", nil)
			}
			continue
		}
		if !covered[r.Name] {
			return newError(CodeResourceMismatch, "manifest resource is not covered by engine-build.json: "+r.Name, nil)
		}
	}
	return verifyFullEngineBuild(doc, m, byName)
}

// verifyFullEngineBuild validates the host-Hello fields (capabilities, source,
// patches, artifacts) when the manifest carries them. They must be all present
// or all absent; the basic form is accepted only for local pure-runtime tests
// and is rejected by the enginehost Hello.
func verifyFullEngineBuild(doc engineBuildDoc, m sfxformat.Manifest, byName map[string]sfxformat.Resource) error {
	present := 0
	if doc.Source != nil {
		present++
	}
	if len(doc.Patches) > 0 {
		present++
	}
	if len(doc.Artifacts) > 0 {
		present++
	}
	if len(doc.Capabilities) > 0 {
		present++
	}
	if present != 4 {
		return newError(CodeResourceMismatch, "engine-build.json must carry the complete full manifest (capabilities/source/patches/artifacts); partial or basic manifests are not accepted", nil)
	}
	if doc.Source.PreparedTreeCommit != ExpectedUpstreamCommit || doc.Source.FileCount <= 0 ||
		doc.Source.PatchOverallSHA256 != ExpectedPatchOverallSHA256 ||
		doc.Source.MileMobilityCommit != ExpectedMileMobilityCommit {
		return newError(CodeResourceMismatch, "engine-build.json source provenance is invalid", nil)
	}
	for _, p := range doc.Patches {
		if p.File == "" || !isHexString(p.SHA256, 64) {
			return newError(CodeResourceMismatch, "engine-build.json patch list is invalid", nil)
		}
	}
	var caps engineBuildCapabilities
	cdec := json.NewDecoder(bytes.NewReader(doc.Capabilities))
	cdec.DisallowUnknownFields()
	if err := cdec.Decode(&caps); err != nil {
		return newError(CodeResourceMismatch, "engine-build.json capabilities are invalid", err)
	}
	if cdec.More() {
		return newError(CodeResourceMismatch, "engine-build.json capabilities have trailing data", nil)
	}
	if cerr := validateEngineBuildCapabilities(caps); cerr != nil {
		return newError(CodeResourceMismatch, "engine-build.json capabilities are invalid", cerr)
	}
	want := make(map[string]sfxformat.Resource, len(m.Resources))
	for _, res := range m.Resources {
		key := RuntimeDirName + "/" + res.Name
		want[key] = res
		art, ok := doc.Artifacts[key]
		if !ok {
			return newError(CodeResourceMismatch, "engine-build.json artifacts are missing a manifest resource: "+key, nil)
		}
		if art.Bytes < 0 || uint64(art.Bytes) != res.Size || !strings.EqualFold(art.SHA256, res.SHA256) {
			return newError(CodeResourceMismatch, "engine-build.json artifact does not match the manifest: "+key, nil)
		}
	}
	for key := range doc.Artifacts {
		if _, ok := want[key]; !ok {
			return newError(CodeResourceMismatch, "engine-build.json lists an unexpected artifact: "+key, nil)
		}
	}
	return nil
}

// engineBuildCapabilities mirrors the typed worker capability snapshot that
// the host validateHandshake requires. Every real field is accepted and
// unknown fields are rejected, matching the strict full-manifest contract.
type engineBuildCapabilities struct {
	Formats []engineBuildFormat `json:"formats"`
	Codecs  []engineBuildCodec  `json:"codecs"`
	Hashers []engineBuildHasher `json:"hashers"`
}

type engineBuildFormat struct {
	Name          string   `json:"name"`
	Extensions    []string `json:"extensions"`
	CanExtract    bool     `json:"canExtract"`
	CanUpdate     bool     `json:"canUpdate"`
	IsHashHandler bool     `json:"isHashHandler"`
	External      bool     `json:"external"`
}

type engineBuildCodec struct {
	Name       string `json:"name"`
	NumStreams uint32 `json:"numStreams"`
	CanEncode  bool   `json:"canEncode"`
	CanDecode  bool   `json:"canDecode"`
	IsFilter   bool   `json:"isFilter"`
}

type engineBuildHasher struct {
	Name       string `json:"name"`
	DigestSize uint32 `json:"digestSize"`
}

// validateEngineBuildCapabilities requires a non-empty, duplicate-free
// capability snapshot with the readable 7z format the SFX host needs.
func validateEngineBuildCapabilities(caps engineBuildCapabilities) error {
	if len(caps.Formats) == 0 {
		return errors.New("capabilities have no formats")
	}
	seen := make(map[string]bool, len(caps.Formats))
	has7z := false
	for _, f := range caps.Formats {
		if f.Name == "" || seen[f.Name] {
			return errors.New("capabilities have an empty or duplicate format name")
		}
		seen[f.Name] = true
		for _, ext := range f.Extensions {
			if ext == "" {
				return errors.New("capabilities have an empty format extension")
			}
		}
		if f.Name == "7z" {
			has7z = true
			if !f.CanExtract {
				return errors.New("capabilities do not declare 7z extraction")
			}
		}
	}
	if !has7z {
		return errors.New("capabilities do not include the 7z format")
	}
	seen = make(map[string]bool, len(caps.Codecs))
	for _, c := range caps.Codecs {
		if c.Name == "" || seen[c.Name] {
			return errors.New("capabilities have an empty or duplicate codec name")
		}
		seen[c.Name] = true
	}
	seen = make(map[string]bool, len(caps.Hashers))
	for _, h := range caps.Hashers {
		if h.Name == "" || seen[h.Name] {
			return errors.New("capabilities have an empty or duplicate hasher name")
		}
		seen[h.Name] = true
	}
	return nil
}

func isHexString(s string, n int) bool {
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

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// safeStem derives the single safe path segment used as the payload temp file
// name and Smart container name from the SFX file name. An unsafe stem is an
// error (the user is asked to rename), never silently rewritten.
func safeStem(selfPath string) (string, error) {
	base := filepath.Base(selfPath)
	stem := base
	if strings.HasSuffix(strings.ToLower(stem), ".exe") {
		stem = stem[:len(stem)-4]
	}
	if stem == "" || stem == "." || stem == ".." || strings.ContainsAny(stem, "/\\") {
		return "", newError(CodeUnsafeStem, "the SFX file name has no safe stem", nil)
	}
	rel, err := safefs.ParseRelativePath(stem)
	if err != nil || rel.String() != stem {
		return "", newError(CodeUnsafeStem, "the SFX file name stem is not a safe path segment", err)
	}
	if err := validateWindowsComponent(stem); err != nil {
		return "", newError(CodeUnsafeStem, "the SFX file name stem is a Windows reserved or unsafe name", err)
	}
	return stem, nil
}

func format7zReadable(caps archive.Capabilities) bool {
	fc, ok := caps.Format(archive.Format7z)
	return ok && fc.Read
}

// isErrCode is a small helper used by tests and session logic.
func isErrCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}
