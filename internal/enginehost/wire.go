package enginehost

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"mygozip/internal/archive"
)

// runtimeSnapshot normalizes the worker's actual raw capability DTO for the
// catalog projection. It copies the reported records and sorts them by name so
// the snapshot digest never depends on report order; no count, handler index or
// static format table is assumed.
func runtimeSnapshot(raw RawCapabilities) archive.RuntimeSnapshot {
	out := archive.RuntimeSnapshot{
		Formats: make([]archive.RuntimeFormat, 0, len(raw.Formats)),
		Codecs:  make([]archive.RuntimeCodec, 0, len(raw.Codecs)),
		Hashers: make([]archive.RuntimeHasher, 0, len(raw.Hashers)),
	}
	for _, f := range raw.Formats {
		out.Formats = append(out.Formats, archive.RuntimeFormat{
			Name: f.Name, Extensions: append([]string(nil), f.Extensions...),
			CanExtract: f.CanExtract, CanUpdate: f.CanUpdate, IsHashHandler: f.IsHashHandler, External: f.External,
		})
	}
	for _, c := range raw.Codecs {
		out.Codecs = append(out.Codecs, archive.RuntimeCodec{
			Name: c.Name, NumStreams: c.NumStreams, CanEncode: c.CanEncode, CanDecode: c.CanDecode, IsFilter: c.IsFilter,
		})
	}
	for _, h := range raw.Hashers {
		out.Hashers = append(out.Hashers, archive.RuntimeHasher{Name: h.Name, DigestSize: h.DigestSize})
	}
	sort.Slice(out.Formats, func(i, j int) bool {
		a, b := strings.ToLower(out.Formats[i].Name), strings.ToLower(out.Formats[j].Name)
		if a != b {
			return a < b
		}
		return out.Formats[i].Name < out.Formats[j].Name
	})
	sort.Slice(out.Codecs, func(i, j int) bool {
		a, b := strings.ToLower(out.Codecs[i].Name), strings.ToLower(out.Codecs[j].Name)
		if a != b {
			return a < b
		}
		return out.Codecs[i].Name < out.Codecs[j].Name
	})
	sort.Slice(out.Hashers, func(i, j int) bool {
		a, b := strings.ToLower(out.Hashers[i].Name), strings.ToLower(out.Hashers[j].Name)
		if a != b {
			return a < b
		}
		return out.Hashers[i].Name < out.Hashers[j].Name
	})
	return out
}

// buildIdentity is the canonical subset of the verified worker manifest that
// identifies an engine build. builtAt is deliberately excluded so the same
// source, patch set and artifacts yield the same identity across rebuilds.
type buildIdentity struct {
	ABIVersion  uint32                  `json:"abiVersion"`
	BuildSchema int                     `json:"buildSchema"`
	Platform    PlatformInfo            `json:"platform"`
	Upstream    UpstreamInfo            `json:"upstream"`
	Patches     []PatchInfo             `json:"patches"`
	Source      SourceInfo              `json:"source"`
	Artifacts   map[string]ArtifactInfo `json:"artifacts"`
}

// manifestBuildInfo derives the model BuildInfo from the verified manifest.
// Patch is a deterministic digest of source, patches, artifacts and platform.
func manifestBuildInfo(m EngineManifest) (archive.BuildInfo, error) {
	if m.Upstream.Tag == "" || m.Upstream.Commit == "" || m.Protocol <= 0 {
		return archive.BuildInfo{}, fmtError(CodeEngineProtocol, "capabilities", "", "worker manifest has no build provenance")
	}
	id := buildIdentity{
		ABIVersion: m.ABIVersion, BuildSchema: m.BuildSchema, Platform: m.Platform,
		Upstream: m.Upstream, Patches: append([]PatchInfo(nil), m.Patches...), Source: m.Source,
		Artifacts: make(map[string]ArtifactInfo, len(m.Artifacts)),
	}
	for name, art := range m.Artifacts {
		id.Artifacts[name] = art
	}
	raw, err := json.Marshal(id)
	if err != nil {
		return archive.BuildInfo{}, fmtError(CodeEngineProtocol, "capabilities", "", "worker build identity can't be encoded")
	}
	sum := sha256.Sum256(raw)
	info := archive.BuildInfo{
		UpstreamTag: m.Upstream.Tag, UpstreamCommit: m.Upstream.Commit,
		Patch: "sha256:" + hex.EncodeToString(sum[:]), Protocol: m.Protocol,
	}
	if err := info.Validate(); err != nil {
		return archive.BuildInfo{}, archivePlanError("capabilities", "", err)
	}
	return info, nil
}

type capabilityIdentity struct {
	Build   archive.BuildInfo       `json:"build"`
	Runtime archive.RuntimeSnapshot `json:"runtime"`
}

// capabilitySnapshotID is a deterministic identity over the verified build and
// the actual live runtime snapshot. It contains no clock or nonce, so repeated
// Plans against the same engine get the same SnapshotID. Stage gates are not
// part of the identity: the published projection and plan validation still
// check them explicitly.
func capabilitySnapshotID(build archive.BuildInfo, raw RawCapabilities) (string, error) {
	rawID, err := json.Marshal(capabilityIdentity{Build: build, Runtime: runtimeSnapshot(raw)})
	if err != nil {
		return "", fmtError(CodeEngineProtocol, "capabilities", "", "capability snapshot can't be encoded")
	}
	sum := sha256.Sum256(rawID)
	return "snapshot:sha256:" + hex.EncodeToString(sum[:]), nil
}

func platformForOS(osName string) (archive.Platform, bool) {
	switch osName {
	case "darwin":
		return archive.PlatformMacOS, true
	case "windows":
		return archive.PlatformWindows, true
	}
	return "", false
}

// projectCapabilities intersects the live runtime snapshot with the catalog,
// the host platform and the given stage gates.
func projectCapabilities(m EngineManifest, build archive.BuildInfo, snapshotID string, gates archive.StageGates) (archive.Capabilities, error) {
	platform, ok := platformForOS(m.Platform.OS)
	if !ok {
		return archive.Capabilities{}, fmtError(CodeUnsupported, "capabilities", "", "engine platform is not a verified product platform")
	}
	caps, err := archive.ProjectCapabilities(archive.ProjectInput{
		SnapshotID: snapshotID, Build: build, Platform: platform,
		Runtime: runtimeSnapshot(m.Capabilities), Gates: gates,
	})
	if err != nil {
		return archive.Capabilities{}, archivePlanError("capabilities", "", err)
	}
	return caps, nil
}

// archivePlanError converts model errors into the structured host error used
// across the Engine surface. Messages never carry a password or credential
// value because the model's own validation never echoes parameter values.
func archivePlanError(stage, path string, err error) *Error {
	if err == nil {
		return nil
	}
	var ee *Error
	if errors.As(err, &ee) {
		return ee
	}
	code := CodeInvalidRequest
	switch {
	case errors.Is(err, archive.ErrUnsupported):
		code = CodeUnsupported
	case errors.Is(err, archive.ErrInvalid), errors.Is(err, archive.ErrCredentialParameter):
		code = CodeInvalidRequest
	}
	return &Error{Code: code, Stage: stage, Path: path, Message: err.Error(), ExitCode: -1}
}

// codecForEngineMethod maps a worker-reported item method such as
// "LZMA2:12" or "PPMD:o16:mem16" to a canonical model Codec through the
// catalog's codec truth table. Unknown names are not guessed: they map to
// ("", false). A nil/None method maps to ("", true) because directories and
// Store-like handlers report no compression method.
func codecForEngineMethod(raw string) (archive.Codec, bool) {
	name := strings.TrimSpace(raw)
	if i := strings.IndexByte(name, ':'); i >= 0 {
		name = strings.TrimSpace(name[:i])
	}
	if name == "" || strings.EqualFold(name, "none") {
		return "", true
	}
	for _, truth := range archive.DefaultCatalog().CodecSourceTruths() {
		if strings.EqualFold(name, truth.EngineName) || strings.EqualFold(name, truth.MethodName) || strings.EqualFold(name, string(truth.Codec)) {
			return truth.Codec, true
		}
	}
	switch strings.ToLower(name) {
	case "store", "copy":
		return archive.CodecStore, true
	}
	return "", false
}

// formatExtension returns the default output extension for a create format.
func formatExtension(format archive.Format) string {
	switch format {
	case archive.FormatGZip:
		return ".gz"
	case archive.FormatBZip2:
		return ".bz2"
	case archive.FormatZstd:
		return ".zst"
	case archive.FormatBrotli:
		return ".br"
	case archive.FormatLizard:
		return ".liz"
	}
	return "." + string(format)
}

// planChoice reconstructs the catalog Choice a create plan describes. Only
// custom parameters are explicit overrides; AutoOmit and AutoSendDefault stay
// automatic so the catalog re-derives them from the schema.
func planChoice(plan archive.OperationPlan) (archive.Choice, error) {
	if plan.Operation != archive.OperationCreate || plan.Parameters == nil {
		return archive.Choice{}, fmt.Errorf("%w: only create plans carry compression parameters", archive.ErrInvalid)
	}
	p := plan.Parameters
	choice := archive.Choice{
		Format: plan.Format, Codec: p.Codec, Level: p.Level, Encryption: p.Encryption,
	}
	for _, param := range p.Parameters {
		if param.State == archive.Custom {
			choice.Values = append(choice.Values, archive.Property{Key: param.Key, Value: param.Value})
		}
	}
	return choice, nil
}

// enginePropertiesFromPlan re-resolves a create plan through the catalog and
// verifies that the stored parameter states are exactly the catalog
// resolution. The catalog is the single truth for engine-ready property names
// and values (x, 7z 0/0d, Zip m/d, Auto omit/sendDefault, encryption).
func enginePropertiesFromPlan(cat *archive.Catalog, plan archive.OperationPlan) (archive.ResolvedSelection, error) {
	if cat == nil {
		cat = archive.DefaultCatalog()
	}
	choice, err := planChoice(plan)
	if err != nil {
		return archive.ResolvedSelection{}, err
	}
	sel, err := cat.Resolve(choice)
	if err != nil {
		return archive.ResolvedSelection{}, err
	}
	if sel.Format != plan.Format || sel.Codec != plan.Parameters.Codec || sel.Level != plan.Parameters.Level ||
		sel.Encryption != plan.Parameters.Encryption || !reflect.DeepEqual(sel.Parameters, plan.Parameters.Parameters) {
		return archive.ResolvedSelection{}, fmt.Errorf("%w: create plan parameters do not match the catalog resolution", archive.ErrInvalid)
	}
	return sel, nil
}
