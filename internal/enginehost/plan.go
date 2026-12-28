package enginehost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mygozip/internal/archive"
	"mygozip/internal/safefs"
)

// Planner warning codes. They are stable, machine-readable identifiers; UI
// copy is localized from them. Target conflicts are warnings with the default
// Ask policy, never implicit merge or overwrite.
const (
	warnEmptyArchive = "emptyArchive"
	warnTargetExists = "targetExists"
	// warnRawEntryNameDerived tells the caller that a raw single-stream format
	// does not store the input name: the only entry is named from the output
	// archive name and verified by content, not by pretending metadata parity.
	warnRawEntryNameDerived = "rawEntryNameDerived"
)

func invalidPlan(msg string) *Error {
	return &Error{Code: CodeInvalidRequest, Stage: "plan", Message: msg, ExitCode: -1}
}

func noEncryption(enc archive.Encryption) bool {
	return !enc.EncryptHeaders && (enc.Mode == "" || enc.Mode == archive.EncryptionNone)
}

// formatHintUnsupported is the honest boundary for legacy "Open with type":
// protocol 1 has no format-hint field, so any non-empty hint is unavailable.
// Unverified values such as "*", "#" or "#:e" are never cast into a fake
// archive.Format.
func formatHintUnsupported(stage, path string) *Error {
	return &Error{
		Code: CodeUnsupported, Stage: stage, Path: path, ExitCode: -1,
		Message: "legacy open-with format hints are not supported by the read protocol; the format is detected from the archive content",
	}
}

func cleanAbsPath(kind, path string) (string, *Error) {
	if path == "" {
		return "", invalidPlan(kind + " is required")
	}
	if strings.ContainsRune(path, 0) || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", invalidPlan(kind + " must be an absolute, clean path")
	}
	return path, nil
}

// validateOutputName accepts exactly one safe path segment for the output
// archive file name or extraction container directory.
func validateOutputName(name string) (string, *Error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") || strings.ContainsRune(name, 0) {
		return "", invalidPlan("output name must be one path segment")
	}
	if _, err := safefs.ParseRelativePath(name); err != nil {
		return "", invalidPlan("output name is not a safe path segment")
	}
	return name, nil
}

// archiveBaseName derives the archive-named container from the archive file
// name: volume suffixes, a final compression suffix and a tar suffix are
// removed (report.7z, report.tar.gz, report.7z.001 -> report).
func archiveBaseName(path string) string {
	base := filepath.Base(path)
	if i := strings.LastIndexByte(base, '.'); i > 0 {
		suffix := base[i+1:]
		digits := len(suffix) == 3
		for _, r := range suffix {
			if r < '0' || r > '9' {
				digits = false
				break
			}
		}
		if digits {
			base = base[:i]
		}
	}
	for {
		ext := filepath.Ext(base)
		if ext == "" || ext == base {
			break
		}
		switch strings.ToLower(ext) {
		case ".7z", ".zip", ".tar", ".gz", ".tgz", ".bz2", ".tbz2", ".xz", ".txz", ".wim", ".rar", ".zst", ".br", ".lz4", ".lz5", ".liz":
			base = base[:len(base)-len(ext)]
			continue
		}
		break
	}
	if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
		return "archive"
	}
	return base
}

// resolveReadSource validates the archive and its complete ordered volume set
// against the real filesystem and returns the FileSource for the first path
// the worker opens.
func resolveReadSource(ref archive.ArchiveRef) (FileSource, *Error) {
	if err := ref.Validate(); err != nil {
		return FileSource{}, archivePlanError("source", ref.Path, err)
	}
	paths := []string{ref.Path}
	if len(ref.Volumes) > 0 {
		paths = ref.Volumes
	}
	var first FileSource
	for i, path := range paths {
		src, err := NewFileSource(path)
		if err != nil {
			return FileSource{}, archivePlanError("source", path, err)
		}
		if i == 0 {
			first = src
		}
	}
	return first, nil
}

// resolveInputs validates Create inputs as real filesystem roots and returns
// the base name used when OutputName is omitted. Content inside a directory
// input is not hashed or enumerated here.
func resolveInputs(inputs []string) (string, *Error) {
	if len(inputs) == 0 {
		return "", invalidPlan("create requires at least one input")
	}
	seen := make(map[string]struct{}, len(inputs))
	base := ""
	for i, path := range inputs {
		if _, err := cleanAbsPath("input", path); err != nil {
			return "", err
		}
		if _, dup := seen[path]; dup {
			return "", invalidPlan("duplicate input path")
		}
		seen[path] = struct{}{}
		info, err := os.Stat(path)
		if err != nil {
			return "", &Error{Code: CodeSourceUnavailable, Stage: "source", Path: path, Message: "input is unavailable", ExitCode: -1}
		}
		if !info.Mode().IsRegular() && !info.IsDir() {
			return "", &Error{Code: CodeInvalidRequest, Stage: "plan", Path: path, Message: "input must be a regular file or directory", ExitCode: -1}
		}
		if i == 0 {
			base = filepath.Base(path)
			if info.Mode().IsRegular() {
				if ext := filepath.Ext(base); ext != "" && ext != base {
					base = strings.TrimSuffix(base, ext)
				}
			}
		}
	}
	if base == "" || base == "." || base == ".." || strings.ContainsAny(base, "/\\") {
		base = "archive"
	}
	return base, nil
}

func copyWarnings(in []archive.Warning) []archive.Warning {
	if len(in) == 0 {
		return nil
	}
	return append([]archive.Warning(nil), in...)
}

func targetExistsWarning(name string) archive.Warning {
	return archive.Warning{Code: warnTargetExists, Message: fmt.Sprintf("target already contains %q; the default policy asks and never merges or overwrites it", name)}
}

// targetConflicts reports top-level target nodes that already exist. Only the
// top-level output names are probed; an existing directory is itself a
// conflict whose per-entry overwrite answers are a Run-time concern.
func targetConflicts(root *safefs.Root, names []string) ([]archive.Warning, *Error) {
	if root == nil || len(names) == 0 {
		return nil, nil
	}
	var warnings []archive.Warning
	for _, name := range names {
		rel, err := safefs.ParseRelativePath(name)
		if err != nil {
			return nil, &Error{Code: CodeUnsafeTarget, Stage: "target", Path: name, Message: "target entry name is not a safe path segment", ExitCode: -1}
		}
		_, ierr := root.Inspect(rel)
		switch {
		case ierr == nil:
			warnings = append(warnings, targetExistsWarning(name))
		case errors.Is(ierr, safefs.ErrNotFound):
		default:
			return nil, &Error{Code: CodeUnsafeTarget, Stage: "target", Path: name, Message: "target path can not be inspected safely", ExitCode: -1}
		}
	}
	return warnings, nil
}

// planDigest is the deterministic content digest of an OperationPlan. PlanID
// itself is excluded while hashing; no clock or nonce enters it, so the same
// request, source identities, target identity and build yield the same PlanID.
func planDigest(plan archive.OperationPlan) string {
	plan.PlanID = ""
	raw, err := json.Marshal(plan)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return "plan:sha256:" + hex.EncodeToString(sum[:])
}

func (e *Engine) finalizePlan(plan archive.OperationPlan, state *planState, write bool) (archive.OperationPlan, error) {
	plan.PlanID = planDigest(plan)
	path := firstSourcePath(plan)
	if plan.Operation == archive.OperationCreate {
		path = plan.Target.Root
	}
	if err := plan.Validate(); err != nil {
		return archive.OperationPlan{}, archivePlanError("plan", path, err)
	}
	caps := e.caps
	if write {
		caps = e.writeCaps
	}
	if err := plan.ValidateAgainst(caps); err != nil {
		return archive.OperationPlan{}, archivePlanError("plan", path, err)
	}
	e.remember(plan.PlanID, state)
	return plan, nil
}

// Plan resolves a Request into an immutable, serializable OperationPlan. It
// never writes files, never stores a password, credential, handle or callback,
// and is deterministic for the same inputs, target identity and build.
func (e *Engine) Plan(ctx context.Context, req archive.Request) (archive.OperationPlan, error) {
	if err := e.closedError("plan"); err != nil {
		return archive.OperationPlan{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return archive.OperationPlan{}, contextError("plan", "", err)
	}
	overwrite := req.Overwrite
	if overwrite == "" {
		overwrite = archive.OverwriteAsk
	}
	if !overwrite.Valid() {
		return archive.OperationPlan{}, invalidPlan("unknown overwrite policy")
	}
	if req.Operation != archive.OperationHash && req.Hash != nil {
		return archive.OperationPlan{}, invalidPlan("hash options apply only to hash operations")
	}
	switch req.Operation {
	case archive.OperationTest:
		return e.planTest(ctx, req, overwrite)
	case archive.OperationExtract:
		return e.planExtract(ctx, req, overwrite)
	case archive.OperationCreate:
		return e.planCreate(req, overwrite)
	case archive.OperationHash:
		if req.Hash == nil {
			return archive.OperationPlan{}, &Error{
				Code: CodeUnsupported, Stage: "plan", ExitCode: -1,
				Message: "hash planning requires typed hash options; a bare hash request has no algorithm or mode and no legacy bridge exists",
			}
		}
		return e.planHash(ctx, req, overwrite)
	case archive.OperationModify:
		return archive.OperationPlan{}, &Error{
			Code: CodeUnsupported, Stage: "plan", ExitCode: -1,
			Message: fmt.Sprintf("%s planning is not available in this build: the request model has no hash algorithm or update-mode field and no engine bridge exists", req.Operation),
		}
	}
	return archive.OperationPlan{}, invalidPlan("operation is required")
}

func (e *Engine) planTest(ctx context.Context, req archive.Request, overwrite archive.OverwritePolicy) (archive.OperationPlan, error) {
	if req.Archive == nil {
		return archive.OperationPlan{}, invalidPlan("test requires an archive source")
	}
	if len(req.Inputs) > 0 {
		return archive.OperationPlan{}, invalidPlan("test takes only an archive source")
	}
	if req.Format != "" || req.Codec != "" || !req.Level.IsAuto() || !noEncryption(req.Encryption) || len(req.CustomParameters) > 0 || req.Layout != "" {
		return archive.OperationPlan{}, invalidPlan("test takes no create, layout or encryption options")
	}
	if req.FormatHint != "" {
		return archive.OperationPlan{}, formatHintUnsupported("plan", req.Archive.Path)
	}
	ref := *req.Archive
	src, rerr := resolveReadSource(ref)
	if rerr != nil {
		return archive.OperationPlan{}, rerr
	}
	listing, err := e.client.inspectIndexedLimited(ctx, src, "", e.listingLimits())
	if err != nil {
		return archive.OperationPlan{}, err
	}
	fp, ferr := buildFingerprint(archive.OperationTest, &ref, nil, "", "", false)
	if ferr != nil {
		return archive.OperationPlan{}, ferr
	}
	plan := archive.OperationPlan{
		SnapshotID: e.snapshot, Build: e.build, Operation: archive.OperationTest,
		Format: listing.Format, Source: archive.Source{Archive: &ref, Fingerprint: fp.digest()}, Overwrite: overwrite,
	}
	return e.finalizePlan(plan, &planState{listing: &listing, fp: fp}, false)
}

func (e *Engine) planExtract(ctx context.Context, req archive.Request, overwrite archive.OverwritePolicy) (archive.OperationPlan, error) {
	if req.Archive == nil {
		return archive.OperationPlan{}, invalidPlan("extract requires an archive source")
	}
	if len(req.Inputs) > 0 {
		return archive.OperationPlan{}, invalidPlan("extract takes only an archive source")
	}
	if req.Format != "" || req.Codec != "" || !req.Level.IsAuto() || !noEncryption(req.Encryption) || len(req.CustomParameters) > 0 {
		return archive.OperationPlan{}, invalidPlan("extract takes no create or encryption options")
	}
	if req.FormatHint != "" {
		return archive.OperationPlan{}, formatHintUnsupported("plan", req.Archive.Path)
	}
	layout := req.Layout
	if layout == "" {
		layout = archive.ExtractSmart
	}
	if !layout.Valid() {
		return archive.OperationPlan{}, invalidPlan("unknown extract layout")
	}
	ref := *req.Archive
	src, rerr := resolveReadSource(ref)
	if rerr != nil {
		return archive.OperationPlan{}, rerr
	}
	listing, err := e.client.inspectIndexedLimited(ctx, src, "", e.listingLimits())
	if err != nil {
		return archive.OperationPlan{}, err
	}
	guarded, gerr := guardEntries(listing.Items)
	if gerr != nil {
		return archive.OperationPlan{}, gerr
	}
	targetDir := req.TargetDir
	if targetDir == "" {
		targetDir = filepath.Dir(ref.Path)
	}
	targetDir, terr := cleanAbsPath("target directory", targetDir)
	if terr != nil {
		return archive.OperationPlan{}, terr
	}
	rootID, root, rerr := targetRootState(targetDir, true)
	if rerr != nil {
		return archive.OperationPlan{}, rerr
	}
	if root != nil {
		defer root.Close()
	}
	outName := req.OutputName
	if outName != "" {
		var nerr *Error
		if outName, nerr = validateOutputName(outName); nerr != nil {
			return archive.OperationPlan{}, nerr
		}
	}
	wasEmpty := guarded.empty
	container := ""
	switch layout {
	case archive.ExtractHere:
		if outName != "" {
			return archive.OperationPlan{}, invalidPlan("the here layout does not create a container directory")
		}
	case archive.ExtractTo:
		if wasEmpty {
			if outName != "" {
				return archive.OperationPlan{}, invalidPlan("an empty archive does not create a container directory")
			}
		} else {
			if outName == "" {
				outName = archiveBaseName(ref.Path)
			}
			container = outName
		}
	case archive.ExtractSmart:
		switch {
		case wasEmpty:
		case len(guarded.topLevels) == 1:
			if outName != "" {
				return archive.OperationPlan{}, invalidPlan("a single top-level smart extraction does not create a container directory")
			}
		default:
			if outName == "" {
				outName = archiveBaseName(ref.Path)
			}
			container = outName
		}
	}
	if layout == archive.ExtractTo && guarded.singleDir && !wasEmpty {
		// Extract to "<archive name>": strip the single root directory so the
		// archive-named container is not duplicated (-spe semantics).
		guarded = stripTopLevel(guarded, guarded.singleName)
	}
	if container != "" {
		if _, verr := validateOutputName(container); verr != nil {
			return archive.OperationPlan{}, verr
		}
	}
	fp, ferr := buildFingerprint(archive.OperationExtract, &ref, nil, targetDir, rootID, false)
	if ferr != nil {
		return archive.OperationPlan{}, ferr
	}
	var warnings []archive.Warning
	if wasEmpty {
		warnings = append(warnings, archive.Warning{Code: warnEmptyArchive, Message: "the archive has no entries; nothing will be extracted and no directory is created"})
	} else {
		names := guarded.topLevels
		if container != "" {
			names = []string{container}
		}
		conflicts, cerr := targetConflicts(root, names)
		if cerr != nil {
			return archive.OperationPlan{}, cerr
		}
		warnings = append(warnings, conflicts...)
	}
	plan := archive.OperationPlan{
		SnapshotID: e.snapshot, Build: e.build, Operation: archive.OperationExtract,
		Format: listing.Format, Source: archive.Source{Archive: &ref, Fingerprint: fp.digest()},
		Target: archive.Target{Root: targetDir, Name: container}, Overwrite: overwrite, Warnings: warnings,
	}
	return e.finalizePlan(plan, &planState{listing: &listing, guard: guarded, fp: fp}, false)
}

func (e *Engine) planCreate(req archive.Request, overwrite archive.OverwritePolicy) (archive.OperationPlan, error) {
	if req.Archive != nil {
		return archive.OperationPlan{}, invalidPlan("create takes inputs, not an archive source")
	}
	if req.Layout != "" {
		return archive.OperationPlan{}, invalidPlan("create takes no extract layout")
	}
	if req.FormatHint != "" {
		return archive.OperationPlan{}, invalidPlan("create takes no format hint")
	}
	base, ierr := resolveInputs(req.Inputs)
	if ierr != nil {
		return archive.OperationPlan{}, ierr
	}
	format := req.Format
	if format == "" {
		format = archive.Format7z
	}
	if !format.Valid() {
		return archive.OperationPlan{}, invalidPlan("unknown output format")
	}
	targetDir, terr := cleanAbsPath("target directory", req.TargetDir)
	if terr != nil {
		return archive.OperationPlan{}, terr
	}
	catalog := e.catalog
	if catalog == nil {
		catalog = archive.DefaultCatalog()
	}
	sel, rerr := catalog.Resolve(archive.Choice{
		Format: format, Codec: req.Codec, Level: req.Level, Encryption: req.Encryption,
		Values: append([]archive.Property(nil), req.CustomParameters...),
	})
	if rerr != nil {
		return archive.OperationPlan{}, archivePlanError("plan", targetDir, rerr)
	}
	rootID, root, rerr2 := targetRootState(targetDir, true)
	if rerr2 != nil {
		return archive.OperationPlan{}, rerr2
	}
	if root != nil {
		defer root.Close()
	}
	name := req.OutputName
	if name == "" {
		name = base + formatExtension(format)
	}
	if name, terr = validateOutputName(name); terr != nil {
		return archive.OperationPlan{}, terr
	}
	if verr := e.validateSingleStreamCreate(format, req.Inputs, targetDir, "plan"); verr != nil {
		return archive.OperationPlan{}, verr
	}
	if verr := e.validateBrotliOutputName(format, name, "plan"); verr != nil {
		return archive.OperationPlan{}, verr
	}
	fp, ferr := buildFingerprint(archive.OperationCreate, nil, req.Inputs, targetDir, rootID, false)
	if ferr != nil {
		return archive.OperationPlan{}, ferr
	}
	warnings := copyWarnings(sel.Warnings)
	if e.singleStream(format) && !e.singleStreamStoresName(format) {
		derived := rawDerivedEntryName(name)
		warnings = append(warnings, archive.Warning{
			Code:    warnRawEntryNameDerived,
			Message: fmt.Sprintf("%s does not store the input file name; the only archive entry will be named %q from the output name %q and verified by its content", format, derived, name),
		})
	}
	if root != nil {
		conflicts, cerr := targetConflicts(root, []string{name})
		if cerr != nil {
			return archive.OperationPlan{}, cerr
		}
		warnings = append(warnings, conflicts...)
	}
	params := archive.ResolvedParameters{
		Codec: sel.Codec, Level: sel.Level, Encryption: sel.Encryption,
		Parameters: append([]archive.ParameterValue(nil), sel.Parameters...),
	}
	plan := archive.OperationPlan{
		SnapshotID: e.snapshot, Build: e.build, Operation: archive.OperationCreate,
		Format: format, Source: archive.Source{Inputs: append([]string(nil), req.Inputs...), Fingerprint: fp.digest()},
		Target: archive.Target{Root: targetDir, Name: name}, Parameters: &params,
		Overwrite: overwrite, Warnings: warnings,
	}
	return e.finalizePlan(plan, &planState{fp: fp}, true)
}
