package enginehost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"mygozip/internal/archive"
	"mygozip/internal/hashservice"
	"mygozip/internal/safefs"
)

// Wire DTOs for the additive hash result fields in the worker done frame.
type hashDigestWire struct {
	Algorithm  string `json:"algorithm"`
	DigestSize uint32 `json:"digestSize"`
	Hex        string `json:"hex"`
}

type hashFileWire struct {
	Path    string           `json:"path"`
	Size    int64            `json:"size"`
	Digests []hashDigestWire `json:"digests"`
}

type hashFailureWire struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// HashRequest asks the isolated worker for digests of regular files. Inputs are
// absolute paths; directories are walked only when Recursive is true, and
// symbolic links are never followed. Algorithms are runtime hasher names; an
// empty list or an unknown algorithm is rejected, never replaced by a default.
type HashRequest struct {
	Inputs     []string
	Algorithms []string
	Recursive  bool
}

// HashFailure is one input the worker could not hash (for example a symbolic
// link or a file that changed while it was being read).
type HashFailure struct {
	Path    string
	Code    string
	Message string
}

// HashResult is the validated worker hash response. Files are in worker order;
// failures are separate so partial results are honest.
type HashResult struct {
	Files    []archive.FileHash
	Failures []HashFailure
}

func validHashFailureCode(code string) bool {
	switch code {
	case "sourceChanged", "unsafePath", "notRegular", "invalidInput", "io", "unsupportedAlgorithm":
		return true
	}
	return false
}

// Hash computes digests in the isolated worker. The response is validated
// against the verified build snapshot before it is returned; malformed frames
// fail the worker instead of becoming results. No file bytes travel over the
// pipe, only paths and digest hex.
func (c *Client) Hash(ctx context.Context, req HashRequest, onProgress func(Progress)) (HashResult, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	var out HashResult
	if c.mode == engineModeSFX {
		return out, &Error{Code: CodeUnsupported, Stage: "hash", Message: "the SFX extract engine does not support hashing", ExitCode: -1}
	}
	if err := c.ready("hash"); err != nil {
		return out, err
	}
	if c.manifest == nil {
		return out, fmtError(CodeNotReady, "hash", "", "Hello must complete before Hash")
	}
	if len(req.Inputs) == 0 {
		return out, fmtError(CodeInvalidRequest, "hash", "", "hash requires at least one input")
	}
	seenInput := make(map[string]struct{}, len(req.Inputs))
	for _, p := range req.Inputs {
		if p == "" || strings.ContainsRune(p, 0) || !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return out, fmtError(CodeInvalidRequest, "hash", "", "hash inputs must be absolute, clean paths")
		}
		if _, dup := seenInput[p]; dup {
			return out, fmtError(CodeInvalidRequest, "hash", p, "duplicate hash input")
		}
		seenInput[p] = struct{}{}
	}
	if len(req.Algorithms) == 0 {
		return out, fmtError(CodeInvalidRequest, "hash", req.Inputs[0], "hash requires at least one algorithm")
	}
	available := make(map[string]uint32, len(c.manifest.Capabilities.Hashers))
	for _, h := range c.manifest.Capabilities.Hashers {
		available[strings.ToLower(h.Name)] = h.DigestSize
	}
	requested := make(map[string]struct{}, len(req.Algorithms))
	for _, name := range req.Algorithms {
		key := strings.ToLower(name)
		if name == "" || key == "*" {
			return out, fmtError(CodeInvalidRequest, "hash", req.Inputs[0], "hash algorithms must be concrete runtime names")
		}
		if _, dup := requested[key]; dup {
			return out, fmtError(CodeInvalidRequest, "hash", req.Inputs[0], "duplicate hash algorithm")
		}
		requested[key] = struct{}{}
		if _, ok := available[key]; !ok {
			return out, &Error{Code: CodeUnsupported, Stage: "hash", Path: req.Inputs[0], Message: "hash algorithm is not available in this build", ExitCode: -1}
		}
	}
	id := c.newID()
	res, rerr := c.roundTrip(ctx, "hash", id, false, req.Inputs[0], onProgress, func() error {
		return c.writeJSON(struct {
			Type       string   `json:"type"`
			ID         uint64   `json:"id"`
			Inputs     []string `json:"inputs"`
			Algorithms []string `json:"algorithms"`
			Recursive  bool     `json:"recursive,omitempty"`
		}{"hash", id, append([]string(nil), req.Inputs...), append([]string(nil), req.Algorithms...), req.Recursive})
	})
	if rerr != nil {
		return out, rerr
	}
	t := res.term
	if t.kind == termDone {
		if e := c.statusError(RawStatus(*t.done.Status), t.done.Message, "hash", req.Inputs[0], res.answered); e != nil {
			return out, e
		}
		seen := make(map[string]struct{}, len(t.done.Hashes)+len(t.done.HashFailures))
		for _, fw := range t.done.Hashes {
			if fw.Path == "" || strings.ContainsRune(fw.Path, 0) || !filepath.IsAbs(fw.Path) || filepath.Clean(fw.Path) != fw.Path {
				return out, c.protocolFailure("hash", req.Inputs[0], "hash response contains an invalid path")
			}
			if _, dup := seen[fw.Path]; dup {
				return out, c.protocolFailure("hash", req.Inputs[0], "hash response repeats a path")
			}
			seen[fw.Path] = struct{}{}
			if len(fw.Digests) != len(req.Algorithms) {
				return out, c.protocolFailure("hash", req.Inputs[0], "hash response has the wrong algorithm count")
			}
			fileHash := archive.FileHash{Path: fw.Path, Size: fw.Size, Digests: make([]archive.HashDigest, 0, len(fw.Digests))}
			for i, dw := range fw.Digests {
				if !strings.EqualFold(dw.Algorithm, req.Algorithms[i]) {
					return out, c.protocolFailure("hash", req.Inputs[0], "hash response algorithm order is invalid")
				}
				size, ok := available[strings.ToLower(dw.Algorithm)]
				if !ok || size != dw.DigestSize {
					return out, c.protocolFailure("hash", req.Inputs[0], "hash response does not match the verified hashers")
				}
				fileHash.Digests = append(fileHash.Digests, archive.HashDigest{Algorithm: dw.Algorithm, DigestSize: dw.DigestSize, Hex: dw.Hex})
			}
			if err := fileHash.Validate(); err != nil {
				return out, c.protocolFailure("hash", req.Inputs[0], "hash response digests are invalid")
			}
			out.Files = append(out.Files, fileHash)
		}
		for _, fw := range t.done.HashFailures {
			if fw.Path == "" || strings.ContainsRune(fw.Path, 0) || !filepath.IsAbs(fw.Path) || filepath.Clean(fw.Path) != fw.Path {
				return out, c.protocolFailure("hash", req.Inputs[0], "hash failure contains an invalid path")
			}
			if _, dup := seen[fw.Path]; dup {
				return out, c.protocolFailure("hash", req.Inputs[0], "hash response repeats a path")
			}
			seen[fw.Path] = struct{}{}
			if !validHashFailureCode(fw.Code) {
				return out, c.protocolFailure("hash", req.Inputs[0], "hash failure code is invalid")
			}
			out.Failures = append(out.Failures, HashFailure{Path: fw.Path, Code: fw.Code, Message: safeWorkerText(fw.Message)})
		}
		return out, nil
	}
	if e := c.terminalError(t, "hash", req.Inputs[0], res.answered); e != nil {
		return out, e
	}
	return out, c.protocolFailure("hash", req.Inputs[0], "unexpected hash response")
}

// hashRequestSourcePath names the first source of a hash request for error
// paths. It never includes credentials or option values.
func hashRequestSourcePath(req archive.Request) string {
	if req.Archive != nil {
		return req.Archive.Path
	}
	if len(req.Inputs) > 0 {
		return req.Inputs[0]
	}
	return ""
}

// hashInputsOverlap reports whether one input path is the other or lies below
// it. Overlapping inputs would make the worker hash one path twice and the host
// reject the repeated path, so Plan refuses them instead.
func hashInputsOverlap(a, b string) bool {
	if a == b {
		return true
	}
	sep := string(os.PathSeparator)
	return strings.HasPrefix(a, b+sep) || strings.HasPrefix(b, a+sep)
}

func (e *Engine) findHashHasher(name string) (archive.RuntimeHasher, bool) {
	for _, h := range e.caps.Hashers {
		if strings.EqualFold(h.Name, name) {
			return h, true
		}
	}
	return archive.RuntimeHasher{}, false
}

// expandHashAlgorithms resolves the request's algorithm names against the live
// runtime. "*" expands to every hasher in the capability snapshot's
// deterministic order; no static hasher table or fallback algorithm exists.
func (e *Engine) expandHashAlgorithms(in []archive.HashName) ([]archive.HashName, *Error) {
	if len(in) == 1 && in[0] == archive.HashAllName {
		if len(e.caps.Hashers) == 0 {
			return nil, &Error{Code: CodeUnsupported, Stage: "plan", Message: "no hash algorithm is available in this build", ExitCode: -1}
		}
		out := make([]archive.HashName, 0, len(e.caps.Hashers))
		for _, h := range e.caps.Hashers {
			out = append(out, archive.HashName(h.Name))
		}
		return out, nil
	}
	out := make([]archive.HashName, 0, len(in))
	for _, name := range in {
		h, ok := e.findHashHasher(string(name))
		if !ok {
			return nil, &Error{Code: CodeUnsupported, Stage: "plan", Message: fmt.Sprintf("hash algorithm %q is not available in this build", name), ExitCode: -1}
		}
		out = append(out, archive.HashName(h.Name))
	}
	return out, nil
}

// planHash resolves an OperationHash request into a typed, immutable plan.
// The bare legacy hash request (no typed options) stays Unsupported in Plan.
func (e *Engine) planHash(ctx context.Context, req archive.Request, overwrite archive.OverwritePolicy) (archive.OperationPlan, error) {
	if req.Hash == nil {
		return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: hashRequestSourcePath(req), Message: "hash planning requires typed hash options", ExitCode: -1}
	}
	h := req.Hash.Clone()
	if err := h.Validate(); err != nil {
		return archive.OperationPlan{}, archivePlanError("plan", hashRequestSourcePath(req), err)
	}
	if h.Mode != archive.HashModeChecksumFile {
		if req.ExpectedTargetIdentity != "" || req.ExpectedAbsent {
			return archive.OperationPlan{}, invalidPlan("expected target identity or expected absence applies only to checksum file generation")
		}
	} else if overwrite != archive.OverwriteReplace && (req.ExpectedTargetIdentity != "" || req.ExpectedAbsent) {
		return archive.OperationPlan{}, invalidPlan("expected target identity or expected absence requires the replace overwrite policy")
	}
	if req.Format != "" || req.FormatHint != "" || req.Codec != "" || !req.Level.IsAuto() || !noEncryption(req.Encryption) || len(req.CustomParameters) > 0 || req.Layout != "" {
		return archive.OperationPlan{}, invalidPlan("hash takes no format, method, level, encryption, layout or custom parameters")
	}
	if req.OutputName != "" {
		return archive.OperationPlan{}, invalidPlan("hash derives its output name; outputName is not accepted")
	}
	if req.Archive != nil && len(req.Archive.Volumes) > 0 {
		return archive.OperationPlan{}, invalidPlan("hash takes a single archive file; multi-volume sets are not supported")
	}
	switch h.Mode {
	case archive.HashModeDigest:
		if req.TargetDir != "" {
			return archive.OperationPlan{}, invalidPlan("hash digest does not take a target directory")
		}
		return e.planHashDigest(ctx, req, h)
	case archive.HashModeChecksumFile:
		return e.planHashChecksumFile(ctx, req, h, overwrite)
	case archive.HashModeVerifyChecksum:
		if req.TargetDir != "" {
			return archive.OperationPlan{}, invalidPlan("checksum verification does not take a target directory")
		}
		return e.planHashVerify(ctx, req, h)
	}
	return archive.OperationPlan{}, invalidPlan("unknown hash mode")
}

func (e *Engine) planHashDigest(ctx context.Context, req archive.Request, h archive.HashOptions) (archive.OperationPlan, error) {
	var ref *archive.ArchiveRef
	var inputs []string
	var fpInputs []string
	if req.Archive != nil {
		if len(req.Inputs) != 0 {
			return archive.OperationPlan{}, invalidPlan("hash takes an archive file or inputs, not both")
		}
		r := *req.Archive
		if err := r.Validate(); err != nil {
			return archive.OperationPlan{}, archivePlanError("plan", r.Path, err)
		}
		info, lerr := os.Lstat(r.Path)
		if lerr != nil {
			return archive.OperationPlan{}, &Error{Code: CodeSourceUnavailable, Stage: "source", Path: r.Path, Message: "hash input is unavailable", ExitCode: -1}
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return archive.OperationPlan{}, &Error{Code: CodeUnsafePath, Stage: "plan", Path: r.Path, Message: "symbolic links are not hashed", ExitCode: -1}
		}
		if !info.Mode().IsRegular() {
			return archive.OperationPlan{}, invalidPlan("hash archive input must be a regular file")
		}
		ref = &r
		fpInputs = []string{r.Path}
	} else {
		if len(req.Inputs) == 0 {
			return archive.OperationPlan{}, invalidPlan("hash requires at least one input")
		}
		seen := make(map[string]struct{}, len(req.Inputs))
		for _, raw := range req.Inputs {
			p, perr := cleanAbsPath("hash input", raw)
			if perr != nil {
				return archive.OperationPlan{}, perr
			}
			if _, dup := seen[p]; dup {
				return archive.OperationPlan{}, invalidPlan("duplicate hash input")
			}
			seen[p] = struct{}{}
			info, lerr := os.Lstat(p)
			if lerr != nil {
				return archive.OperationPlan{}, &Error{Code: CodeSourceUnavailable, Stage: "source", Path: p, Message: "hash input is unavailable", ExitCode: -1}
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return archive.OperationPlan{}, &Error{Code: CodeUnsafePath, Stage: "plan", Path: p, Message: "symbolic links are not hashed", ExitCode: -1}
			}
			if info.IsDir() {
				if !h.Recursive {
					return archive.OperationPlan{}, invalidPlan("hashing a directory requires recursive mode")
				}
			} else if !info.Mode().IsRegular() {
				return archive.OperationPlan{}, invalidPlan("hash input must be a regular file or a directory")
			}
			inputs = append(inputs, p)
		}
		for i := 0; i < len(inputs); i++ {
			for j := i + 1; j < len(inputs); j++ {
				if hashInputsOverlap(inputs[i], inputs[j]) {
					return archive.OperationPlan{}, invalidPlan("hash inputs must not overlap (a file inside a hashed directory or duplicate directory trees)")
				}
			}
		}
		fpInputs = inputs
	}
	algs, aerr := e.expandHashAlgorithms(h.Algorithms)
	if aerr != nil {
		return archive.OperationPlan{}, aerr
	}
	h.Algorithms = algs
	fp, ferr := buildHashFingerprint(&h, fpInputs, "", "", false)
	if ferr != nil {
		return archive.OperationPlan{}, ferr
	}
	src := archive.Source{Fingerprint: fp.digest()}
	if ref != nil {
		src.Archive = ref
	} else {
		src.Inputs = append([]string(nil), inputs...)
	}
	plan := archive.OperationPlan{
		SnapshotID: e.snapshot, Build: e.build, Operation: archive.OperationHash,
		Source: src, Hash: &h, Overwrite: archive.OverwriteAsk,
	}
	return e.finalizePlan(plan, &planState{fp: fp}, false)
}

func (e *Engine) planHashChecksumFile(ctx context.Context, req archive.Request, h archive.HashOptions, overwrite archive.OverwritePolicy) (archive.OperationPlan, error) {
	if req.Archive != nil {
		return archive.OperationPlan{}, invalidPlan("checksum file generation takes a filesystem file, not an archive reference")
	}
	if len(req.Inputs) != 1 {
		return archive.OperationPlan{}, invalidPlan("checksum file generation requires exactly one input file")
	}
	src, perr := cleanAbsPath("hash input", req.Inputs[0])
	if perr != nil {
		return archive.OperationPlan{}, perr
	}
	info, lerr := os.Lstat(src)
	if lerr != nil {
		return archive.OperationPlan{}, &Error{Code: CodeSourceUnavailable, Stage: "source", Path: src, Message: "hash input is unavailable", ExitCode: -1}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return archive.OperationPlan{}, &Error{Code: CodeUnsafePath, Stage: "plan", Path: src, Message: "symbolic links are not hashed", ExitCode: -1}
	}
	if !info.Mode().IsRegular() {
		return archive.OperationPlan{}, invalidPlan("checksum file generation requires a regular file")
	}
	dir := filepath.Dir(src)
	if req.TargetDir != "" {
		td, terr := cleanAbsPath("target directory", req.TargetDir)
		if terr != nil {
			return archive.OperationPlan{}, terr
		}
		if td != dir {
			return archive.OperationPlan{}, invalidPlan("a generated checksum file is published next to its source; target directory must be the source directory")
		}
	}
	hasher, ok := e.findHashHasher("SHA256")
	if !ok {
		return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: src, Message: "hash algorithm \"SHA256\" is not available in this build", ExitCode: -1}
	}
	h.Mode = archive.HashModeChecksumFile
	h.Algorithms = []archive.HashName{archive.HashName(hasher.Name)}
	h.Recursive = false
	name := filepath.Base(src) + ".sha256"
	if _, nerr := validateOutputName(name); nerr != nil {
		return archive.OperationPlan{}, invalidPlan("the source file name cannot form a safe checksum file name")
	}
	rootID, root, rerr := targetRootState(dir, true)
	if rerr != nil {
		return archive.OperationPlan{}, rerr
	}
	if root != nil {
		defer root.Close()
	}
	if root == nil || rootID == "absent" {
		return archive.OperationPlan{}, &Error{Code: CodeUnsafeTarget, Stage: "target", Path: dir, Message: "target directory does not exist", ExitCode: -1}
	}
	rel, relErr := safefs.ParseRelativePath(name)
	if relErr != nil {
		return archive.OperationPlan{}, invalidPlan("the source file name cannot form a safe checksum file name")
	}
	finalTarget := finalTargetPath(dir, name)
	var warnings []archive.Warning
	var pin string
	existing, inspectErr := root.Inspect(rel)
	switch {
	case inspectErr == nil:
		warnings = append(warnings, targetExistsWarning(name))
		if existing.Kind == safefs.OutputFile {
			switch overwrite {
			case archive.OverwriteAsk:
				pin = existing.Identity.String()
			case archive.OverwriteReplace:
				switch {
				case req.ExpectedAbsent:
					return archive.OperationPlan{}, conflictFailure(finalTarget, "the checksum file target exists; the expected-absent confirmation no longer matches; review the target and confirm replace again")
				case req.ExpectedTargetIdentity == "":
					return archive.OperationPlan{}, conflictFailure(finalTarget, "the existing checksum file identity was not confirmed; review the target and confirm replace again")
				case req.ExpectedTargetIdentity != existing.Identity.String():
					return archive.OperationPlan{}, conflictFailure(finalTarget, "the checksum file target changed since it was shown; review the target and confirm replace again")
				}
				pin = existing.Identity.String()
			}
		} else if overwrite == archive.OverwriteReplace {
			return archive.OperationPlan{}, conflictFailure(finalTarget, "the checksum file target is not a regular file; it can not be replaced")
		}
	case errors.Is(inspectErr, safefs.ErrNotFound):
		if overwrite == archive.OverwriteReplace {
			switch {
			case req.ExpectedTargetIdentity != "":
				return archive.OperationPlan{}, conflictFailure(finalTarget, "the confirmed checksum file target no longer exists; re-plan to review the target")
			case !req.ExpectedAbsent:
				return archive.OperationPlan{}, conflictFailure(finalTarget, "replace requires the existing target identity or an explicit expected-absent confirmation; re-plan")
			}
		}
	default:
		return archive.OperationPlan{}, &Error{Code: CodeUnsafeTarget, Stage: "target", Path: name, Message: "target path can not be inspected safely", ExitCode: -1}
	}
	fp, ferr := buildHashFingerprint(&h, []string{src}, dir, rootID, false)
	if ferr != nil {
		return archive.OperationPlan{}, ferr
	}
	plan := archive.OperationPlan{
		SnapshotID: e.snapshot, Build: e.build, Operation: archive.OperationHash,
		Source: archive.Source{Inputs: []string{src}, Fingerprint: fp.digest()},
		Target: archive.Target{Root: dir, Name: name, ExistingIdentity: pin}, Hash: &h, Overwrite: overwrite, Warnings: warnings,
	}
	return e.finalizePlan(plan, &planState{fp: fp}, false)
}

func (e *Engine) planHashVerify(ctx context.Context, req archive.Request, h archive.HashOptions) (archive.OperationPlan, error) {
	if req.Archive != nil {
		return archive.OperationPlan{}, invalidPlan("checksum verification takes a filesystem checksum file, not an archive reference")
	}
	if len(req.Inputs) != 1 {
		return archive.OperationPlan{}, invalidPlan("checksum verification requires exactly one checksum file")
	}
	path, perr := cleanAbsPath("checksum file", req.Inputs[0])
	if perr != nil {
		return archive.OperationPlan{}, perr
	}
	if _, _, rerr := e.readAndResolveChecksum(path, false); rerr != nil {
		return archive.OperationPlan{}, rerr
	}
	h.Mode = archive.HashModeVerifyChecksum
	h.Algorithms = nil
	h.Recursive = false
	fp, ferr := buildHashFingerprint(&h, []string{path}, "", "", false)
	if ferr != nil {
		return archive.OperationPlan{}, ferr
	}
	plan := archive.OperationPlan{
		SnapshotID: e.snapshot, Build: e.build, Operation: archive.OperationHash,
		Source: archive.Source{Inputs: []string{path}, Fingerprint: fp.digest()},
		Hash:   &h, Overwrite: archive.OverwriteAsk,
	}
	return e.finalizePlan(plan, &planState{fp: fp}, false)
}

// readAndResolveChecksum reads one checksum file with strict bounds and
// identity checks, parses GNU/BSD lines, and resolves every method against the
// live runtime hashers. run=true maps source changes to PlanStale.
func (e *Engine) readAndResolveChecksum(path string, run bool) ([]hashservice.Entry, map[string]uint32, *Error) {
	stage := "plan"
	if run {
		stage = "run"
	}
	sourceFail := func(msg string) *Error {
		if run {
			return &Error{Code: CodePlanStale, Stage: stage, Path: path, Message: "plan is stale: " + msg + "; re-plan", ExitCode: -1}
		}
		return &Error{Code: CodeSourceUnavailable, Stage: stage, Path: path, Message: msg, ExitCode: -1}
	}
	before, err := os.Lstat(path)
	if err != nil {
		return nil, nil, sourceFail("checksum file is unavailable")
	}
	if before.Mode()&os.ModeSymlink != 0 {
		return nil, nil, &Error{Code: CodeUnsafePath, Stage: stage, Path: path, Message: "checksum file must not be a symbolic link", ExitCode: -1}
	}
	if !before.Mode().IsRegular() {
		return nil, nil, &Error{Code: CodeInvalidRequest, Stage: stage, Path: path, Message: "checksum file must be a regular file", ExitCode: -1}
	}
	if before.Size() < 0 || before.Size() > hashservice.MaxChecksumFileBytes {
		return nil, nil, &Error{Code: CodeInvalidRequest, Stage: stage, Path: path, Message: "checksum file exceeds the size limit", ExitCode: -1}
	}
	f, oerr := os.Open(path)
	if oerr != nil {
		return nil, nil, sourceFail("checksum file is unavailable")
	}
	defer f.Close()
	opened, serr := f.Stat()
	if serr != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) || opened.Size() != before.Size() || !opened.ModTime().Equal(before.ModTime()) {
		return nil, nil, sourceFail("checksum file changed while being opened")
	}
	data, rerr := io.ReadAll(io.LimitReader(f, hashservice.MaxChecksumFileBytes+1))
	if rerr != nil {
		return nil, nil, sourceFail("checksum file could not be read")
	}
	if len(data) > hashservice.MaxChecksumFileBytes {
		return nil, nil, &Error{Code: CodeInvalidRequest, Stage: stage, Path: path, Message: "checksum file exceeds the size limit", ExitCode: -1}
	}
	after, aerr := f.Stat()
	if aerr != nil || !os.SameFile(opened, after) || after.Size() != opened.Size() || !after.ModTime().Equal(opened.ModTime()) {
		return nil, nil, sourceFail("checksum file changed while being read")
	}
	now, lerr := os.Lstat(path)
	if lerr != nil || now.Mode()&os.ModeSymlink != 0 || !os.SameFile(opened, now) || now.Size() != opened.Size() || !now.ModTime().Equal(opened.ModTime()) {
		return nil, nil, sourceFail("checksum file changed while being read")
	}
	hint := hashservice.InferAlgorithmFromFilename(path)
	entries, perr := hashservice.Parse(data, hint)
	if perr != nil {
		switch {
		case errors.Is(perr, hashservice.ErrUnsafePath):
			return nil, nil, &Error{Code: CodeUnsafePath, Stage: stage, Path: path, Message: perr.Error(), ExitCode: -1}
		case errors.Is(perr, hashservice.ErrUnknownAlgorithm):
			return nil, nil, &Error{Code: CodeUnsupported, Stage: stage, Path: path, Message: perr.Error(), ExitCode: -1}
		default:
			return nil, nil, &Error{Code: CodeInvalidRequest, Stage: stage, Path: path, Message: perr.Error(), ExitCode: -1}
		}
	}
	sizes := make(map[string]uint32, len(entries))
	for i := range entries {
		canonical, size, ok := hashservice.ResolveAlgorithm(entries[i].Algorithm, e.caps.Hashers)
		if !ok {
			return nil, nil, &Error{Code: CodeUnsupported, Stage: stage, Path: path, Message: fmt.Sprintf("checksum file requires hash algorithm %q, which is not available in this build", entries[i].Algorithm), ExitCode: -1}
		}
		entries[i].Algorithm = canonical
		sizes[canonical] = size
	}
	return entries, sizes, nil
}

// preflightHashPublish resolves overwrite intent for the single checksum file
// target. Ask refuses an existing target; Replace confirms only the identity
// pinned by Plan (never re-authorizing a different current inode), so Commit
// rejects a target swapped after this check.
func preflightHashPublish(root *safefs.Root, plan archive.OperationPlan) (safefs.OverwriteIntent, *Error) {
	rel, err := safefs.ParseRelativePath(plan.Target.Name)
	if err != nil {
		return safefs.NoOverwrite(), &Error{Code: CodeInvalidRequest, Stage: "run", Path: finalTargetPath(plan.Target.Root, plan.Target.Name), Message: "the output name is not a safe path segment", ExitCode: -1}
	}
	finalPath := finalTargetPath(plan.Target.Root, plan.Target.Name)
	switch plan.Overwrite {
	case archive.OverwriteAsk, archive.OverwriteReplace:
	default:
		return safefs.NoOverwrite(), &Error{Code: CodeUnsupported, Stage: "run", Path: finalPath, Message: fmt.Sprintf("overwrite policy %q is not implemented in this build", plan.Overwrite), ExitCode: -1}
	}
	existing, ierr := root.Inspect(rel)
	switch {
	case ierr == nil:
		switch plan.Overwrite {
		case archive.OverwriteAsk:
			return safefs.NoOverwrite(), conflictFailure(finalPath, "the checksum file already exists; confirm overwrite or choose a different name")
		case archive.OverwriteReplace:
			if existing.Kind != safefs.OutputFile {
				return safefs.NoOverwrite(), conflictFailure(finalPath, "the target exists and is not a regular file; it was not overwritten")
			}
			pin := plan.Target.ExistingIdentity
			if pin == "" {
				return safefs.NoOverwrite(), conflictFailure(finalPath, "the target appeared after planning; it was not overwritten; re-plan to review the target")
			}
			if existing.Identity.String() != pin {
				return safefs.NoOverwrite(), conflictFailure(finalPath, "the target changed after confirmation; it was not overwritten; re-plan to review the target")
			}
			expected, perr := safefs.ParseFileIdentity(pin)
			if perr != nil {
				return safefs.NoOverwrite(), conflictFailure(finalPath, "the planned target identity is not valid; re-plan to review the target")
			}
			return safefs.OverwriteConfirmed(expected), nil
		}
	case errors.Is(ierr, safefs.ErrNotFound):
		if plan.Overwrite == archive.OverwriteReplace && plan.Target.ExistingIdentity != "" {
			return safefs.NoOverwrite(), conflictFailure(finalPath, "the confirmed checksum file target no longer exists; it was not overwritten; re-plan to review the target")
		}
		return safefs.NoOverwrite(), nil
	default:
		return safefs.NoOverwrite(), conflictFailure(finalPath, "the target path can not be inspected safely")
	}
	return safefs.NoOverwrite(), nil
}

// openHashTarget opens the checksum target root and rechecks the hash
// fingerprint against the opened root's live identity, closing the gap between
// Run's initial check and publication.
func openHashTarget(plan archive.OperationPlan) (*safefs.Root, *Error) {
	id, root, terr := targetRootState(plan.Target.Root, false)
	if terr != nil {
		return nil, terr
	}
	if root == nil || id == "absent" {
		return nil, &Error{Code: CodePlanStale, Stage: "run", Path: plan.Target.Root, Message: "plan is stale: the target directory disappeared (SourceChanged); re-plan", ExitCode: -1}
	}
	actual, ferr := buildHashFingerprint(plan.Hash, plan.Source.Inputs, plan.Target.Root, id, true)
	if ferr != nil {
		_ = root.Close()
		return nil, ferr
	}
	if actual.digest() != plan.Source.Fingerprint {
		_ = root.Close()
		return nil, &Error{Code: CodePlanStale, Stage: "run", Path: plan.Target.Root, Message: "plan is stale: source or target identity changed before publication (SourceChanged); re-plan", ExitCode: -1}
	}
	return root, nil
}

func emitArchiveItemFailures(opts archive.RunOptions, failures []archive.ItemFailure) {
	if opts.OnEvent == nil {
		return
	}
	for _, f := range failures {
		opts.OnEvent(archive.ItemFailedEvent(f.Path, f.Code, f.Message))
	}
}

func hashRunCanceled(ctx context.Context, err error) bool {
	if errors.Is(err, context.Canceled) {
		return true
	}
	var ee *Error
	if errors.As(err, &ee) && ee != nil && ee.Code == CodeCancelled {
		return true
	}
	return ctx != nil && errors.Is(ctx.Err(), context.Canceled)
}

func hashPathAllowed(path string, inputs []string, recursive bool) bool {
	sep := string(os.PathSeparator)
	for _, in := range inputs {
		if path == in {
			return true
		}
		if recursive {
			prefix := in
			if !strings.HasSuffix(prefix, sep) {
				prefix += sep
			}
			if strings.HasPrefix(path, prefix) {
				return true
			}
		}
	}
	return false
}

// runHash dispatches the three typed hash modes. It never runs when GateHash
// is not verified.
func (e *Engine) runHash(ctx context.Context, plan archive.OperationPlan, opts archive.RunOptions) (archive.RunResult, error) {
	if plan.Hash == nil {
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: firstSourcePath(plan), Message: "hash plan has no typed hash options", ExitCode: -1}
	}
	emitPlanWarnings(opts, plan.Warnings)
	if ctx.Err() != nil {
		return canceledRunResult(plan), nil
	}
	switch plan.Hash.Mode {
	case archive.HashModeDigest:
		return e.runHashDigest(ctx, plan, opts)
	case archive.HashModeChecksumFile:
		return e.runHashChecksumFile(ctx, plan, opts)
	case archive.HashModeVerifyChecksum:
		return e.runHashVerify(ctx, plan, opts)
	}
	return archive.RunResult{}, &Error{Code: CodeUnsupported, Stage: "run", Path: firstSourcePath(plan), Message: "unknown hash mode", ExitCode: -1}
}

func (e *Engine) runHashDigest(ctx context.Context, plan archive.OperationPlan, opts archive.RunOptions) (archive.RunResult, error) {
	inputs := plan.Source.Inputs
	if plan.Source.Archive != nil {
		inputs = []string{plan.Source.Archive.Path}
	}
	if len(inputs) == 0 || plan.Hash == nil {
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: firstSourcePath(plan), Message: "hash digest plan is incomplete", ExitCode: -1}
	}
	algorithms := make([]string, 0, len(plan.Hash.Algorithms))
	for _, a := range plan.Hash.Algorithms {
		algorithms = append(algorithms, string(a))
	}
	hres, herr := e.client.Hash(ctx, HashRequest{Inputs: append([]string(nil), inputs...), Algorithms: algorithms, Recursive: plan.Hash.Recursive}, progressEmitter(opts))
	if herr != nil {
		if hashRunCanceled(ctx, herr) {
			return canceledRunResult(plan), nil
		}
		return archive.RunResult{}, asEngineError(herr, "run")
	}
	seen := make(map[string]bool, len(hres.Files)+len(hres.Failures))
	for _, h := range hres.Files {
		if !hashPathAllowed(h.Path, inputs, plan.Hash.Recursive) {
			return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: h.Path, Message: "worker returned a hash result outside the requested inputs", ExitCode: -1}
		}
		seen[h.Path] = true
	}
	for _, f := range hres.Failures {
		if !hashPathAllowed(f.Path, inputs, plan.Hash.Recursive) {
			return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: f.Path, Message: "worker returned a hash failure outside the requested inputs", ExitCode: -1}
		}
		seen[f.Path] = true
	}
	for _, in := range inputs {
		info, lerr := os.Lstat(in)
		if lerr != nil {
			return archive.RunResult{}, &Error{Code: CodePlanStale, Stage: "run", Path: in, Message: "plan is stale: a hash input changed during the run (SourceChanged); re-plan", ExitCode: -1}
		}
		if info.Mode().IsRegular() && !seen[in] {
			return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: in, Message: "worker omitted a requested hash input", ExitCode: -1}
		}
	}
	var failures []archive.ItemFailure
	for _, f := range hres.Failures {
		msg := f.Message
		if msg == "" {
			msg = "the file could not be hashed"
		}
		failures = append(failures, archive.ItemFailure{Path: f.Path, Code: f.Code, Message: msg})
	}
	var total int64
	for _, h := range hres.Files {
		if h.Size < 0 || h.Size > math.MaxInt64-total {
			return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: h.Path, Message: "worker reported an invalid hash size", ExitCode: -1}
		}
		total += h.Size
	}
	status := archive.RunCompleted
	if len(failures) > 0 {
		status = archive.RunCompletedWithFailures
	}
	result := archive.RunResult{
		Status: status, Files: len(hres.Files), Bytes: total, Hashes: hres.Files,
		Failures: failures, Warnings: copyWarnings(plan.Warnings),
	}
	if verr := result.Validate(); verr != nil {
		return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: inputs[0], Message: "worker hash result is inconsistent", ExitCode: -1}
	}
	emitArchiveItemFailures(opts, failures)
	return result, nil
}

// readStableFile reads one regular file while rechecking that the path still
// names the opened inode. It is used only for the post-rename fallback check.
func readStableFile(path string, limit int64) ([]byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() {
		return nil, false
	}
	now, err := os.Lstat(path)
	if err != nil || now.Mode()&os.ModeSymlink != 0 || !os.SameFile(opened, now) {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, false
	}
	after, err := f.Stat()
	if err != nil || after.Size() != opened.Size() || !after.ModTime().Equal(opened.ModTime()) {
		return nil, false
	}
	return data, true
}

func finalHashFileMatches(root *safefs.Root, rootPath, name string, want []byte) bool {
	rel, err := safefs.ParseRelativePath(name)
	if err != nil {
		return false
	}
	existing, ierr := root.Inspect(rel)
	if ierr != nil || existing.Kind != safefs.OutputFile {
		return false
	}
	got, ok := readStableFile(filepath.Join(rootPath, filepath.FromSlash(name)), int64(len(want)))
	return ok && bytes.Equal(got, want)
}

// runHashChecksumFile computes SHA-256 in the worker, writes the checksum file
// in a private stage, and publishes it through Root.Commit. A source change
// during hashing or before publication aborts without touching the target.
func (e *Engine) runHashChecksumFile(ctx context.Context, plan archive.OperationPlan, opts archive.RunOptions) (result archive.RunResult, err error) {
	if plan.Hash == nil || plan.Source.Archive != nil || len(plan.Source.Inputs) != 1 || plan.Target.Root == "" || plan.Target.Name == "" {
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: firstSourcePath(plan), Message: "checksum file plan is incomplete", ExitCode: -1}
	}
	if !stagedWriteSupported() {
		return archive.RunResult{}, unsupportedRun("checksum file publication", plan)
	}
	root, oerr := openHashTarget(plan)
	if oerr != nil {
		return archive.RunResult{}, oerr
	}
	defer func() { _ = root.Close() }()
	finalPath := finalTargetPath(plan.Target.Root, plan.Target.Name)
	overwrite, oerr := preflightHashPublish(root, plan)
	if oerr != nil {
		return archive.RunResult{}, oerr
	}
	src := plan.Source.Inputs[0]
	if len(plan.Hash.Algorithms) != 1 {
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: src, Message: "checksum file generation requires exactly one hash algorithm", ExitCode: -1}
	}
	algName := string(plan.Hash.Algorithms[0])
	hres, herr := e.client.Hash(ctx, HashRequest{Inputs: []string{src}, Algorithms: []string{algName}, Recursive: false}, progressEmitter(opts))
	if herr != nil {
		if hashRunCanceled(ctx, herr) {
			return canceledRunResult(plan), nil
		}
		return archive.RunResult{}, asEngineError(herr, "run")
	}
	if len(hres.Failures) > 0 || len(hres.Files) != 1 || hres.Files[0].Path != src {
		if len(hres.Files) > 1 {
			return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: src, Message: "worker returned multiple hash results for one file", ExitCode: -1}
		}
		if len(hres.Files) == 1 && len(hres.Failures) == 0 {
			return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: src, Message: "worker returned a hash result for a different path", ExitCode: -1}
		}
		code := CodeIO
		msg := "the source file could not be hashed; no checksum file was published"
		for _, f := range hres.Failures {
			switch f.Code {
			case "sourceChanged":
				code, msg = CodeSourceChanged, "the source file changed while it was being hashed; no checksum file was published"
			case "unsafePath":
				code, msg = CodeUnsafePath, "the source path is unsafe; no checksum file was published"
			case "notRegular", "invalidInput":
				code, msg = CodeInvalidRequest, "the source is not a readable regular file; no checksum file was published"
			}
		}
		return archive.RunResult{}, &Error{Code: code, Stage: "run", Path: src, Message: msg, ExitCode: -1}
	}
	hashFile := hres.Files[0]
	digest := ""
	for _, d := range hashFile.Digests {
		if strings.EqualFold(d.Algorithm, algName) {
			digest = d.Hex
			break
		}
	}
	if digest == "" {
		return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: src, Message: "worker hash result omitted the requested algorithm", ExitCode: -1}
	}
	base := filepath.Base(src)
	if verr := hashservice.ValidateRelativePath(base); verr != nil {
		return archive.RunResult{}, &Error{Code: CodeUnsafePath, Stage: "run", Path: src, Message: "the source file name is not a safe checksum entry path", ExitCode: -1}
	}
	content, gerr := hashservice.Generate([]hashservice.Entry{{Path: base, Algorithm: algName, Digest: digest}})
	if gerr != nil {
		return archive.RunResult{}, archivePlanError("run", src, gerr)
	}
	// Recheck the source and target root after hashing; a change after the
	// worker's own pre/post check must not publish a stale checksum file.
	actual, ferr := buildHashFingerprint(plan.Hash, plan.Source.Inputs, plan.Target.Root, root.Identity().String(), true)
	if ferr != nil {
		return archive.RunResult{}, ferr
	}
	if actual.digest() != plan.Source.Fingerprint {
		return archive.RunResult{}, &Error{Code: CodePlanStale, Stage: "run", Path: src, Message: "plan is stale: source changed while hashing (SourceChanged); no checksum file was published; re-plan", ExitCode: -1}
	}
	rel, perr := safefs.ParseRelativePath(plan.Target.Name)
	if perr != nil {
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: finalPath, Message: "the checksum file name is not a safe path segment", ExitCode: -1}
	}
	stage, serr := root.Stage()
	if serr != nil {
		if errors.Is(serr, safefs.ErrUnsupported) {
			return archive.RunResult{}, unsupportedRun("checksum file publication", plan)
		}
		return archive.RunResult{}, &Error{Code: CodeIO, Stage: "run", Path: plan.Target.Root, Message: "can't create a private staging directory", ExitCode: -1}
	}
	defer func() {
		if stage == nil {
			return
		}
		cerr := cleanupStage(root, stage)
		if cerr == nil {
			return
		}
		warning := cleanupWarning()
		if err == nil {
			result.Warnings = append(result.Warnings, warning)
			emitPlanWarnings(opts, []archive.Warning{warning})
			return
		}
		var ee *Error
		if errors.As(err, &ee) && !strings.Contains(ee.Message, "staging cleanup failed") {
			cp := *ee
			cp.Message += "; staging cleanup failed"
			err = &cp
		}
	}()
	if _, werr := stage.Write(ctx, rel, bytes.NewReader(content)); werr != nil {
		if ctx.Err() != nil {
			return writeInterrupted(ctx, plan, werr)
		}
		return archive.RunResult{}, &Error{Code: CodeIO, Stage: "run", Path: finalPath, Message: "the checksum file could not be written to staging", ExitCode: -1}
	}
	if ctx.Err() != nil {
		return canceledRunResult(plan), nil
	}
	mapping := []safefs.OutputMappingFile{{Path: rel, Kind: safefs.OutputFile, Overwrite: overwrite}}
	cr, cerr := root.Commit(stage, mapping)
	if cerr != nil {
		ee := commitFailureError(cerr, finalPath)
		published := cr.Files > 0
		if !published {
			published = finalHashFileMatches(root, plan.Target.Root, plan.Target.Name, content)
		}
		if !published {
			return archive.RunResult{}, ee
		}
		res := archive.RunResult{
			Status: archive.RunCompletedWithFailures, Files: 1, Bytes: int64(len(content)),
			Artifacts: []string{finalPath}, Hashes: []archive.FileHash{hashFile},
			Failures: []archive.ItemFailure{{Path: finalPath, Code: string(ee.Code), Message: ee.Message}},
			Warnings: copyWarnings(plan.Warnings),
		}
		if verr := res.Validate(); verr != nil {
			return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: finalPath, Message: "the checksum publication result is inconsistent", ExitCode: -1}
		}
		return res, nil
	}
	res := archive.RunResult{
		Status: archive.RunCompleted, Files: 1, Bytes: int64(len(content)),
		Artifacts: []string{finalPath}, Hashes: []archive.FileHash{hashFile},
		Warnings: copyWarnings(plan.Warnings),
	}
	if verr := res.Validate(); verr != nil {
		return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: finalPath, Message: "the checksum result is inconsistent", ExitCode: -1}
	}
	return res, nil
}

// runHashVerify parses the planned checksum file again and verifies every
// recorded target through the worker. Per-entry mismatch/missing/changed/
// unsupported outcomes are structured failures; nothing is written or deleted.
func (e *Engine) runHashVerify(ctx context.Context, plan archive.OperationPlan, opts archive.RunOptions) (archive.RunResult, error) {
	if plan.Hash == nil || plan.Source.Archive != nil || len(plan.Source.Inputs) != 1 {
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: firstSourcePath(plan), Message: "checksum verification plan is incomplete", ExitCode: -1}
	}
	checksumPath := plan.Source.Inputs[0]
	entries, sizes, rerr := e.readAndResolveChecksum(checksumPath, true)
	if rerr != nil {
		return archive.RunResult{}, rerr
	}
	compute := func(c context.Context, paths []string, algorithms []string) ([]hashservice.Computed, error) {
		hres, herr := e.client.Hash(c, HashRequest{Inputs: append([]string(nil), paths...), Algorithms: append([]string(nil), algorithms...), Recursive: false}, progressEmitter(opts))
		if herr != nil {
			return nil, herr
		}
		out := make([]hashservice.Computed, 0, len(hres.Files)+len(hres.Failures))
		for _, f := range hres.Files {
			digests := make(map[string]string, len(f.Digests))
			for _, d := range f.Digests {
				digests[d.Algorithm] = d.Hex
			}
			out = append(out, hashservice.Computed{Path: f.Path, Size: f.Size, Digests: digests})
		}
		for _, f := range hres.Failures {
			out = append(out, hashservice.Computed{Path: f.Path, FailureCode: f.Code})
		}
		return out, nil
	}
	report, verr := hashservice.Verify(ctx, hashservice.VerifyInput{ChecksumFile: checksumPath, Entries: entries, DigestSizes: sizes, Compute: compute})
	if verr != nil {
		if hashRunCanceled(ctx, verr) {
			return canceledRunResult(plan), nil
		}
		var ee *Error
		if errors.As(verr, &ee) && ee != nil {
			return archive.RunResult{}, ee
		}
		return archive.RunResult{}, archivePlanError("run", checksumPath, verr)
	}
	base := filepath.Dir(checksumPath)
	var failures []archive.ItemFailure
	for _, ent := range report.Entries {
		if ent.Status == archive.ChecksumOK {
			continue
		}
		msg := ent.Message
		code := ""
		switch ent.Status {
		case archive.ChecksumMismatch:
			code = "checksumMismatch"
			if msg == "" {
				msg = "the file digest does not match the recorded digest"
			}
		case archive.ChecksumMissing:
			code = "checksumMissing"
			if msg == "" {
				msg = "the checksum target is missing"
			}
		case archive.ChecksumChanged:
			code = "checksumChanged"
			if msg == "" {
				msg = "the checksum target changed or is unsafe"
			}
		case archive.ChecksumUnsupported:
			code = "checksumUnsupported"
			if msg == "" {
				msg = "the recorded digest or algorithm is not supported"
			}
		default:
			continue
		}
		failures = append(failures, archive.ItemFailure{Path: filepath.Join(base, filepath.FromSlash(ent.Path)), Code: code, Message: msg})
	}
	status := archive.RunCompleted
	if len(failures) > 0 {
		status = archive.RunCompletedWithFailures
	}
	result := archive.RunResult{
		Status: status, Files: report.OK, Failures: failures,
		Checksum: &report, Warnings: copyWarnings(plan.Warnings),
	}
	if verr := result.Validate(); verr != nil {
		return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: checksumPath, Message: "the checksum verification result is inconsistent", ExitCode: -1}
	}
	emitArchiveItemFailures(opts, failures)
	return result, nil
}
