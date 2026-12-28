package enginehost

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"mygozip/internal/archive"
	"mygozip/internal/safefs"
)

// Additional stable error categories for the staged write and publish path.
const (
	// CodeConflict reports a target that already exists or changed in a way the
	// Ask/Replace policy refuses to overwrite or merge implicitly.
	CodeConflict ErrorCode = "Conflict"
	// CodeVerification reports that the staged output or the produced archive
	// failed the host's independent content verification.
	CodeVerification ErrorCode = "VerificationFailed"
)

const (
	// warnCleanupFailed is added to a successful result when the private
	// staging directory could not be removed after publication.
	warnCleanupFailed = "cleanupFailed"
)

func verificationError(stage, path, msg string) *Error {
	return &Error{Code: CodeVerification, Stage: stage, Path: path, Message: msg, ExitCode: -1}
}

func conflictFailure(path, msg string) *Error {
	return &Error{Code: CodeConflict, Stage: "target", Path: path, Message: msg, ExitCode: -1}
}

// rawItem is one archive index entry with the integrity metadata the worker
// reports on the inspect wire (CRC and has-flags) that archive.Entry does not
// carry. The host uses it to bind staged extraction output and the expected
// create tree to the real source/produced archive index.
type rawItem struct {
	Index       uint32
	Path        string
	Method      string
	LinkTarget  string
	Size        uint64
	PackedSize  uint64
	CRC         uint32
	IsDirectory bool
	IsEncrypted bool
	HasSize     bool
	HasCRC      bool
}

type rawListing struct {
	Listing IndexedListing
	Items   []rawItem
}

// inspectRaw performs the same verified read-only inspect request as
// InspectIndexed but keeps the raw integrity fields (CRC, HasCRC, HasSize) used
// by the host verification. It adds no new protocol frame and never writes.
func (c *Client) inspectRaw(ctx context.Context, src FileSource) (rawListing, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if err := c.ready("inspect"); err != nil {
		return rawListing{}, err
	}
	if c.manifest == nil {
		return rawListing{}, fmtError(CodeNotReady, "inspect", "", "Hello must complete before InspectIndexed")
	}
	if err := src.verify(); err != nil {
		return rawListing{}, err
	}
	id := c.newID()
	res, rerr := c.roundTrip(ctx, "inspect", id, true, src.path, nil, func() error {
		return c.writeJSON(struct {
			Type string `json:"type"`
			ID   uint64 `json:"id"`
			Path string `json:"path"`
		}{"inspect", id, src.path})
	})
	if rerr != nil {
		return rawListing{}, rerr
	}
	t := res.term
	if t.kind != termDone {
		if e := c.terminalError(t, "inspect", src.path, res.answered); e != nil {
			return rawListing{}, e
		}
		return rawListing{}, c.protocolFailure("inspect", src.path, "unexpected inspect response")
	}
	if e := c.statusError(RawStatus(*t.done.Status), t.done.Message, "inspect", src.path, res.answered); e != nil {
		return rawListing{}, e
	}
	if t.done.Archive == nil {
		return rawListing{}, c.protocolFailure("inspect", src.path, "inspect response is missing archive metadata")
	}
	listing, cerr := collectListing(t.done.Archive)
	if cerr != nil {
		return rawListing{}, c.protocolFailure("inspect", src.path, "inspect archive metadata is invalid")
	}
	wireItems := t.done.Archive.Items
	if len(wireItems) != len(listing.Items) {
		return rawListing{}, c.protocolFailure("inspect", src.path, "inspect item list is inconsistent")
	}
	items := make([]rawItem, 0, len(wireItems))
	for i, it := range wireItems {
		items = append(items, rawItem{
			Index: it.Index, Path: it.Path, Method: it.Method, LinkTarget: it.SymlinkTarget,
			Size: it.Size, PackedSize: it.PackedSize, CRC: it.CRC,
			IsDirectory: it.IsDirectory, IsEncrypted: it.IsEncrypted,
			HasSize: it.HasSize, HasCRC: it.HasCRC,
		})
		if it.Index != uint32(i) || it.Index != listing.Items[i].Index {
			return rawListing{}, c.protocolFailure("inspect", src.path, "inspect items have a non-sequential index")
		}
	}
	if err := src.verify(); err != nil {
		return rawListing{}, err
	}
	return rawListing{Listing: listing, Items: items}, nil
}

// sameIndexedListing reports whether a fresh inspect still matches the index a
// plan was built from. Method is compared as the worker text so a changed
// compression method also makes the plan stale.
func sameIndexedListing(a, b *IndexedListing) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Format != b.Format || a.Meta != b.Meta || len(a.Items) != len(b.Items) {
		return false
	}
	for i := range a.Items {
		if a.Items[i] != b.Items[i] {
			return false
		}
	}
	return true
}

// privateBatchPrompter wraps the caller's Prompter for one Run batch. The first
// password answer is kept in an opaque closure-captured box (never a printable
// byte field) and reused only by the remaining worker prompts of the same Run
// (for example create plus the verification inspect/test), so the user is
// asked once. The box is wiped when Run returns; it is never shared across
// Runs or archives and never reaches a plan, result, error, log, argv or disk.
type privateBatchPrompter struct {
	mu     sync.Mutex
	inner  Prompter
	cached *secretBox
}

func (p *privateBatchPrompter) Password(ctx context.Context, prompt Prompt) (Secret, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return Secret{}, err
		}
	}
	p.mu.Lock()
	if p.cached != nil {
		raw := p.cached.read()
		cp := append([]byte(nil), raw...)
		p.mu.Unlock()
		return NewSecret(cp), nil
	}
	p.mu.Unlock()
	if p.inner == nil {
		return Secret{}, errors.New("the password batch is closed")
	}
	secret, err := p.inner.Password(ctx, prompt)
	if err != nil {
		return secret, err
	}
	if secret.box != nil {
		raw := secret.box.read()
		p.mu.Lock()
		if p.cached == nil {
			cp := append([]byte(nil), raw...)
			p.cached = &secretBox{
				read: func() []byte { return cp },
				wipe: func() { clearBytes(cp); cp = nil },
			}
		}
		p.mu.Unlock()
	}
	return secret, nil
}

func (p *privateBatchPrompter) wipe() {
	p.mu.Lock()
	if p.cached != nil {
		p.cached.wipe()
		p.cached = nil
	}
	p.inner = nil
	p.mu.Unlock()
}

// withBatchPrompter installs the private one-password-per-batch prompter only
// when the caller supplied a prompter; without one, password prompts keep
// failing as PasswordRequired.
func withBatchPrompter(ctx context.Context) (context.Context, *privateBatchPrompter) {
	inner := prompterFromContext(ctx)
	if inner == nil {
		return ctx, nil
	}
	p := &privateBatchPrompter{inner: inner}
	return WithPrompter(ctx, p), p
}

// stagedEntry is one privately staged output entry as read relative to the
// stage handle without following links.
type stagedEntry struct {
	Path       string
	Kind       safefs.OutputKind
	Size       int64
	CRC32      uint32
	LinkTarget string
}

type stagedTree struct {
	Entries map[string]stagedEntry
	Files   int
	Links   int
	Dirs    int
}

// mappingLeaf pairs one approved entry with its final root-relative path and
// its path inside the staging tree.
type mappingLeaf struct {
	Final string
	Stage string
	Kind  safefs.OutputKind
}

// stagedApprovedEntries turns the guard entries into the final stage-relative
// paths. When the plan has a container directory the staged paths include that
// first segment so SafeFS commit publishes the same relative path it validates.
func stagedApprovedEntries(guard guardResult, container string) ([]guardedEntry, *Error) {
	out := make([]guardedEntry, 0, len(guard.entries))
	for _, e := range guard.entries {
		p := e.Path.String()
		if container != "" {
			p = container + "/" + p
		}
		rel, err := safefs.ParseRelativePath(p)
		if err != nil {
			return nil, invalidPlan("approved output path is not a safe relative path")
		}
		e.Path = rel
		out = append(out, e)
	}
	return out, nil
}

// extractMapping builds the SafeFS commit mapping from the already
// container-prefixed approved entries. An empty stripped container is the only
// case that needs an explicit directory mapping.
func extractMapping(approved []guardedEntry, container string) ([]safefs.OutputMappingFile, []mappingLeaf, *Error) {
	mapping := make([]safefs.OutputMappingFile, 0, len(approved)+1)
	leaves := make([]mappingLeaf, 0, len(approved))
	for _, e := range approved {
		mapping = append(mapping, safefs.OutputMappingFile{
			Path: e.Path, Kind: e.Kind, LinkTarget: e.LinkTarget, Overwrite: safefs.NoOverwrite(),
		})
		if e.Kind == safefs.OutputFile || e.Kind == safefs.OutputSymlink {
			leaves = append(leaves, mappingLeaf{Final: e.Path.String(), Stage: e.Path.String(), Kind: e.Kind})
		}
	}
	if len(mapping) == 0 && container != "" {
		rel, err := safefs.ParseRelativePath(container)
		if err != nil {
			return nil, nil, invalidPlan("target container name is not a safe path segment")
		}
		mapping = append(mapping, safefs.OutputMappingFile{Path: rel, Kind: safefs.OutputDir, Overwrite: safefs.NoOverwrite()})
	}
	return mapping, leaves, nil
}

// finalTargetPath joins a root-relative path below the absolute target root for
// reporting artifacts and error paths.
func finalTargetPath(root, rel string) string {
	return filepath.Join(root, filepath.FromSlash(rel))
}

// applyExtractOverwrite validates the overwrite policy against the current
// target tree and fills per-file confirmed overwrite intents. Ask refuses any
// existing top-level output node; Replace only replaces a regular file whose
// current identity the caller confirmed at plan time.
func applyExtractOverwrite(root *safefs.Root, rootPath string, policy archive.OverwritePolicy, mapping []safefs.OutputMappingFile, topNames []string) *Error {
	switch policy {
	case archive.OverwriteAsk, archive.OverwriteReplace:
	default:
		return &Error{
			Code: CodeUnsupported, Stage: "run", Path: rootPath, ExitCode: -1,
			Message: fmt.Sprintf("overwrite policy %q is not implemented in this build", policy),
		}
	}
	if policy == archive.OverwriteAsk {
		for _, name := range topNames {
			rel, err := safefs.ParseRelativePath(name)
			if err != nil {
				return conflictFailure(finalTargetPath(rootPath, name), "target entry name is not a safe path segment")
			}
			_, ierr := root.Inspect(rel)
			switch {
			case ierr == nil:
				return conflictFailure(finalTargetPath(rootPath, name), "the target already exists; confirm overwrite or choose a non-conflicting name")
			case errors.Is(ierr, safefs.ErrNotFound):
			default:
				return conflictFailure(finalTargetPath(rootPath, name), "the target path can not be inspected safely")
			}
		}
		return nil
	}
	for i := range mapping {
		m := &mapping[i]
		rel := m.Path.String()
		path := finalTargetPath(rootPath, rel)
		existing, ierr := root.Inspect(m.Path)
		switch {
		case ierr == nil:
			switch m.Kind {
			case safefs.OutputFile:
				if existing.Kind != safefs.OutputFile {
					return conflictFailure(path, "the target exists and is not a regular file; it was not overwritten")
				}
				m.Overwrite = safefs.OverwriteConfirmed(existing.Identity)
			case safefs.OutputDir:
				if existing.Kind != safefs.OutputDir {
					return conflictFailure(path, "the target exists and is not a directory; it was not overwritten")
				}
			case safefs.OutputSymlink:
				return conflictFailure(path, "a symbolic link target already exists; links are never overwritten")
			default:
				return conflictFailure(path, "the target exists with an unsupported kind")
			}
		case errors.Is(ierr, safefs.ErrNotFound):
			// Missing target: publication stays no-replace even under Replace so
			// a concurrently created target is never silently overwritten.
		default:
			return conflictFailure(path, "the target path can not be inspected safely")
		}
	}
	return nil
}

// verifyExtractTree checks the staged tree against the approved mapping and the
// fresh source index. It verifies kinds, link targets, sizes and CRCs and
// refuses unapproved or missing entries. needArchiveTest reports that at least
// one file has no source CRC (TAR), so the caller must also run the real Core
// archive test before publishing. It returns the summed regular-file bytes.
func verifyExtractTree(approved []guardedEntry, raw map[uint32]rawItem, tree *stagedTree) (int64, bool, *Error) {
	allowed := make(map[string]safefs.OutputKind, len(approved)*2)
	for _, e := range approved {
		allowed[e.Path.String()] = e.Kind
	}
	for _, e := range approved {
		comps := strings.Split(e.Path.String(), "/")
		for i := 1; i < len(comps); i++ {
			prefix := strings.Join(comps[:i], "/")
			if kind, ok := allowed[prefix]; ok && kind != safefs.OutputDir {
				return 0, false, verificationError("verify", e.Path.String(), "approved mapping uses a non-directory as a parent path")
			}
			allowed[prefix] = safefs.OutputDir
		}
	}
	var bytes int64
	needArchiveTest := false
	expFiles, expLinks := 0, 0
	for _, e := range approved {
		path := e.Path.String()
		item, ok := raw[e.Index]
		if !ok {
			return 0, false, verificationError("verify", path, "the source index has no approved item index")
		}
		staged, ok := tree.Entries[path]
		if !ok {
			return 0, false, verificationError("verify", path, "the approved output is missing from the staging tree")
		}
		switch e.Kind {
		case safefs.OutputDir:
			if !item.IsDirectory || item.LinkTarget != "" {
				return 0, false, verificationError("verify", path, "the source index item is not a plain directory")
			}
			if staged.Kind != safefs.OutputDir {
				return 0, false, verificationError("verify", path, "the staged entry is not a directory")
			}
		case safefs.OutputSymlink:
			if item.IsDirectory || item.LinkTarget == "" || item.LinkTarget != e.LinkTarget {
				return 0, false, verificationError("verify", path, "the source index link target differs from the approved link")
			}
			if staged.Kind != safefs.OutputSymlink || staged.LinkTarget != e.LinkTarget {
				return 0, false, verificationError("verify", path, "the staged symbolic link target does not match the approved link")
			}
			expLinks++
		case safefs.OutputFile:
			if item.IsDirectory || item.LinkTarget != "" {
				return 0, false, verificationError("verify", path, "the source index item is not a regular file")
			}
			if staged.Kind != safefs.OutputFile {
				return 0, false, verificationError("verify", path, "the staged entry is not a regular file")
			}
			if item.HasSize && staged.Size != int64(item.Size) {
				return 0, false, verificationError("verify", path, fmt.Sprintf("staged size %d differs from the source index size %d", staged.Size, item.Size))
			}
			if item.HasCRC {
				if staged.CRC32 != item.CRC {
					return 0, false, verificationError("verify", path, fmt.Sprintf("staged CRC-32 %08x differs from the source index CRC %08x", staged.CRC32, item.CRC))
				}
			} else {
				needArchiveTest = true
				if !item.HasSize {
					return 0, false, verificationError("verify", path, "the source index exposes neither size nor CRC for this file; the staged content can't be verified")
				}
			}
			bytes += staged.Size
			expFiles++
		default:
			return 0, false, verificationError("verify", path, "the approved mapping has an unsupported output kind")
		}
	}
	for path, staged := range tree.Entries {
		kind, ok := allowed[path]
		if !ok {
			return 0, false, verificationError("verify", path, "the staging tree contains an unapproved entry")
		}
		if kind != staged.Kind {
			return 0, false, verificationError("verify", path, "the staged entry kind differs from the approved mapping")
		}
	}
	if tree.Files != expFiles || tree.Links != expLinks {
		return 0, false, verificationError("verify", "", fmt.Sprintf("the staging tree has %d files and %d links, want %d and %d", tree.Files, tree.Links, expFiles, expLinks))
	}
	return bytes, needArchiveTest, nil
}

// expectedCreateEntry is one entry of the tree the host derives from the real
// create inputs before the worker writes the archive.
type expectedCreateEntry struct {
	Path       string
	Directory  bool
	Size       int64
	CRC32      uint32
	LinkTarget string
}

// buildExpectedCreateTree walks the real create inputs, hashing every regular
// file, to form the tree the produced archive must contain. Symlink or special
// inputs are refused explicitly: this build does not verify them for creation.
func buildExpectedCreateTree(ctx context.Context, inputs []string) (map[string]expectedCreateEntry, *Error) {
	out := make(map[string]expectedCreateEntry)
	for _, input := range inputs {
		linfo, lerr := os.Lstat(input)
		if lerr != nil {
			return nil, &Error{Code: CodePlanStale, Stage: "run", Path: input, Message: "plan is stale: a create input changed or disappeared (SourceChanged); re-plan", ExitCode: -1}
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			return nil, &Error{Code: CodeUnsupported, Stage: "verify", Path: input, Message: "creating an archive from a symbolic-link input is not verified in this build", ExitCode: -1}
		}
		info, err := os.Stat(input)
		if err != nil {
			return nil, &Error{Code: CodePlanStale, Stage: "run", Path: input, Message: "plan is stale: a create input changed or disappeared (SourceChanged); re-plan", ExitCode: -1}
		}
		base := filepath.Base(input)
		switch {
		case info.Mode().IsRegular():
			size, sum, herr := hashInputFile(ctx, input)
			if herr != nil {
				return nil, herr
			}
			if aerr := addExpectedCreateEntry(out, base, false, size, sum, ""); aerr != nil {
				return nil, aerr
			}
		case info.IsDir():
			if aerr := addExpectedCreateEntry(out, base, true, 0, 0, ""); aerr != nil {
				return nil, aerr
			}
			if werr := walkCreateInput(ctx, out, input, base); werr != nil {
				return nil, werr
			}
		default:
			return nil, &Error{Code: CodeUnsupported, Stage: "verify", Path: input, Message: "creating an archive from this input kind is not verified in this build", ExitCode: -1}
		}
	}
	return out, nil
}

func addExpectedCreateEntry(out map[string]expectedCreateEntry, path string, directory bool, size int64, sum uint32, linkTarget string) *Error {
	if _, dup := out[path]; dup {
		return &Error{Code: CodePathConflict, Stage: "verify", Path: path, Message: "two create inputs map to the same archive path", ExitCode: -1}
	}
	if _, err := safefs.ParseRelativePath(path); err != nil {
		return &Error{Code: CodeUnsupported, Stage: "verify", Path: path, Message: "an input name is not an archivable safe relative path in this build", ExitCode: -1}
	}
	out[path] = expectedCreateEntry{Path: path, Directory: directory, Size: size, CRC32: sum, LinkTarget: linkTarget}
	return nil
}

func walkCreateInput(ctx context.Context, out map[string]expectedCreateEntry, root, base string) *Error {
	walkErr := filepath.WalkDir(root, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if p == root {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		arcPath := base + "/" + filepath.ToSlash(rel)
		if d.Type()&os.ModeSymlink != 0 {
			return &Error{Code: CodeUnsupported, Stage: "verify", Path: p, Message: "creating an archive from symbolic-link inputs is not verified in this build", ExitCode: -1}
		}
		if d.IsDir() {
			if aerr := addExpectedCreateEntry(out, arcPath, true, 0, 0, ""); aerr != nil {
				return aerr
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return &Error{Code: CodeUnsupported, Stage: "verify", Path: p, Message: "creating an archive from special-file inputs is not verified in this build", ExitCode: -1}
		}
		finfo, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		size, sum, herr := hashInputFile(ctx, p)
		if herr != nil {
			return herr
		}
		if finfo.Size() != size {
			return &Error{Code: CodePlanStale, Stage: "run", Path: p, Message: "plan is stale: a create input changed while it was read (SourceChanged); re-plan", ExitCode: -1}
		}
		if aerr := addExpectedCreateEntry(out, arcPath, false, size, sum, ""); aerr != nil {
			return aerr
		}
		return nil
	})
	if walkErr == nil {
		return nil
	}
	if errors.Is(walkErr, context.DeadlineExceeded) {
		return &Error{Code: CodeTimeout, Stage: "run", Path: root, Message: "input verification timed out", ExitCode: -1}
	}
	if errors.Is(walkErr, context.Canceled) {
		return contextError("run", root, walkErr)
	}
	if ee, ok := walkErr.(*Error); ok {
		return ee
	}
	return &Error{Code: CodeIO, Stage: "run", Path: root, Message: "can't read a create input", ExitCode: -1}
}

func hashInputFile(ctx context.Context, path string) (int64, uint32, *Error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, &Error{Code: CodeIO, Stage: "run", Path: path, Message: "can't open a create input for verification", ExitCode: -1}
	}
	defer f.Close()
	h := crc32.NewIEEE()
	buf := make([]byte, 64*1024)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return 0, 0, &Error{Code: CodeTimeout, Stage: "run", Path: path, Message: "input verification timed out", ExitCode: -1}
			}
			return 0, 0, contextError("run", path, err)
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			total += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return 0, 0, &Error{Code: CodeIO, Stage: "run", Path: path, Message: "can't read a create input for verification", ExitCode: -1}
		}
	}
	return total, h.Sum32(), nil
}

// verificationMethodCodec parses a worker item method including encryption
// decorators such as "AES-256 Store" or "LZMA2:6k 7zAES:19" into a known
// catalog codec. Unknown names are never guessed.
func verificationMethodCodec(raw string) (archive.Codec, bool) {
	s := strings.TrimSpace(raw)
	for _, prefix := range []string{"AES-256 ", "AES ", "ZipCrypto ", "ZipCrypto"} {
		if len(s) > len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
			s = strings.TrimSpace(s[len(prefix):])
			break
		}
	}
	return codecForEngineMethod(s)
}

// createdArchiveSpec is the trusted expectation against which a freshly
// produced archive is verified with a separate reader client.
type createdArchiveSpec struct {
	Format        archive.Format
	Expected      map[string]expectedCreateEntry
	Receipt       StageItemCounts
	ExplicitCodec archive.Codec
	AllowedCodecs []archive.Codec
	Encrypted     bool
}

// verifyCreatedArchive compares the real Inspect index and Core test result of
// a newly produced archive with the expected create tree, the worker receipt
// counts, the requested methods and the encryption expectation. It returns the
// number of regular files verified.
func verifyCreatedArchive(raw rawListing, test TestResult, spec createdArchiveSpec) (int, *Error) {
	if raw.Listing.Format != spec.Format {
		return 0, verificationError("verify", "", fmt.Sprintf("the produced archive is %q, want %q", raw.Listing.Format, spec.Format))
	}
	if len(raw.Items) != len(spec.Expected) {
		return 0, verificationError("verify", "", fmt.Sprintf("the produced archive has %d entries, want %d", len(raw.Items), len(spec.Expected)))
	}
	if len(test.ItemFailures) != 0 || test.Failures != 0 {
		return 0, &Error{Code: CodeCorrupt, Stage: "verify", Message: "the produced archive failed the Core integrity test", ExitCode: -1}
	}
	seen := make(map[string]struct{}, len(raw.Items))
	rawFiles, rawDirs, rawLinks := 0, 0, 0
	explicitSeen := false
	nonEmptyFiles := 0
	for _, item := range raw.Items {
		if _, dup := seen[item.Path]; dup {
			return 0, verificationError("verify", item.Path, "the produced archive contains a duplicate entry path")
		}
		seen[item.Path] = struct{}{}
		exp, ok := spec.Expected[item.Path]
		if !ok {
			return 0, verificationError("verify", item.Path, "the produced archive contains an unexpected entry")
		}
		if item.IsDirectory != exp.Directory {
			return 0, verificationError("verify", item.Path, "the produced archive entry kind differs from the input tree")
		}
		if item.LinkTarget != exp.LinkTarget {
			return 0, verificationError("verify", item.Path, "the produced archive link target differs from the input tree")
		}
		if exp.Directory {
			rawDirs++
			if item.IsEncrypted {
				return 0, verificationError("verify", item.Path, "a directory entry is marked encrypted")
			}
			continue
		}
		rawFiles++
		if exp.LinkTarget != "" {
			rawLinks++
		}
		if item.HasSize && item.Size != uint64(exp.Size) || !item.HasSize && exp.Size != 0 {
			return 0, verificationError("verify", item.Path, fmt.Sprintf("the produced archive entry size %d differs from the input size %d", item.Size, exp.Size))
		}
		if item.HasCRC {
			if item.CRC != exp.CRC32 {
				return 0, verificationError("verify", item.Path, fmt.Sprintf("the produced archive entry CRC-32 %08x differs from the input CRC %08x", item.CRC, exp.CRC32))
			}
		}
		// Encryption: every non-empty regular file must carry the expected
		// encrypted flag; empty files differ by format (7z leaves them clear,
		// ZIP AES marks them encrypted), so only plain output must be fully clear.
		if spec.Encrypted {
			if item.Size > 0 && !item.IsEncrypted {
				return 0, verificationError("verify", item.Path, "a produced archive file is not encrypted although encryption was requested")
			}
		} else if item.IsEncrypted {
			return 0, verificationError("verify", item.Path, "a produced archive entry is encrypted although no encryption was requested")
		}
		codec, known := verificationMethodCodec(item.Method)
		if !known {
			return 0, verificationError("verify", item.Path, "the produced archive uses an unrecognized compression method")
		}
		if strings.TrimSpace(item.Method) == "" {
			if item.Size > 0 && len(spec.AllowedCodecs) > 0 {
				return 0, verificationError("verify", item.Path, "a compressed file has no method in the produced archive")
			}
			continue
		}
		if len(spec.AllowedCodecs) == 0 {
			if codec != "" && codec != archive.CodecStore {
				return 0, verificationError("verify", item.Path, "the produced archive uses a compressed method for a store-only format")
			}
			continue
		}
		if !slices.Contains(spec.AllowedCodecs, codec) {
			return 0, verificationError("verify", item.Path, fmt.Sprintf("the produced archive uses method %q, which is not offered for %s in this build", item.Method, spec.Format))
		}
		if item.Size > 0 {
			nonEmptyFiles++
			if spec.ExplicitCodec != "" && codec == spec.ExplicitCodec {
				explicitSeen = true
			}
		}
	}
	if rawFiles != spec.Receipt.Files || rawDirs != spec.Receipt.Folders {
		return 0, verificationError("verify", "", fmt.Sprintf("the produced archive tree (%d files, %d directories) does not match the worker receipt counts (%d files, %d directories)", rawFiles, rawDirs, spec.Receipt.Files, spec.Receipt.Folders))
	}
	if rawLinks != 0 {
		return 0, verificationError("verify", "", "the produced archive contains symbolic links although create did not accept link inputs")
	}
	if test.Files != rawFiles || test.Folders != rawDirs {
		return 0, verificationError("verify", "", fmt.Sprintf("the Core test counts (%d files, %d directories) do not match the produced archive tree (%d files, %d directories)", test.Files, test.Folders, rawFiles, rawDirs))
	}
	if spec.ExplicitCodec != "" && nonEmptyFiles > 0 && !explicitSeen {
		return 0, verificationError("verify", "", fmt.Sprintf("the produced archive does not use the requested method %q", spec.ExplicitCodec))
	}
	return rawFiles, nil
}

// walkResultChecks binds the real staged tree read before verification to the
// tree read after it, so the published bytes are the verified bytes.
func sameStagedFile(a, b stagedEntry) bool {
	return a.Path == b.Path && a.Kind == b.Kind && a.Size == b.Size && a.CRC32 == b.CRC32 && a.LinkTarget == b.LinkTarget
}

// cleanupStage removes the private staging directory through the owning root.
// On error the stage handle is closed so no descriptor leaks; the staging name
// is left untouched for the caller to report.
func cleanupStage(root *safefs.Root, stage *safefs.Stage) error {
	if root == nil || stage == nil {
		return nil
	}
	if _, err := root.Cleanup(stage); err != nil {
		_ = stage.Close()
		return err
	}
	return nil
}

func cleanupWarning() archive.Warning {
	return archive.Warning{Code: warnCleanupFailed, Message: "the private staging directory could not be fully removed; it is not part of the published output"}
}
