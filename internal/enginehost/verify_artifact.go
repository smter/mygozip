package enginehost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"mygozip/internal/archive"
	"mygozip/internal/resourcebudget"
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
	return c.inspectRawLimited(ctx, src, nil)
}

// inspectRawLimited is inspectRaw with the policy's listing meter applied.
// Paged and legacy paths both meter incrementally before assembling the raw
// and IndexedListing copies; an over-limit listing returns no partial state.
func (c *Client) inspectRawLimited(ctx context.Context, src FileSource, limits *resourcebudget.ListingLimits) (rawListing, error) {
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
	paged := c.inspectPaged
	reqType := "inspect"
	if paged {
		reqType = "inspectPaged"
	}
	res, rerr := c.roundTrip(ctx, "inspect", id, true, src.path, nil, func() error {
		return c.writeJSON(inspectPagedRequest{Type: reqType, ID: id, Path: src.path})
	}, pagedInspectMode(paged, limits))
	if rerr != nil {
		return rawListing{}, rerr
	}
	if paged {
		_, wireItems, listing, perr := c.finishPagedInspect(src, "inspect", res)
		if perr != nil {
			return rawListing{}, perr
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
	if err := meterLegacyListing(limits, t.done.Archive.Items); err != nil {
		return rawListing{}, quotaErrorFromBudget("inspect", src.path, err)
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
	SHA256     string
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
// fresh source index. It verifies kinds, link targets, sizes and any source CRC
// and refuses unapproved or missing entries. Source index metadata is an index
// consistency check only: no content is trusted from it when the format carries
// no CRC, and decoded-content binding is done separately against the actual
// source. It returns the summed regular-file bytes.
func verifyExtractTree(approved []guardedEntry, raw map[uint32]rawItem, tree *stagedTree) (int64, *Error) {
	return verifyExtractTreeMode(approved, raw, tree, false)
}

// verifyExtractTreeContentBound is the production extraction check. Raw
// single-stream formats and some image handlers expose neither a source size
// nor a CRC in the index; for those entries the per-entry metadata check only
// enforces kind and any metadata that is present, and the mandatory decoded
// content binding (kind, size and SHA-256 against an independent decode of the
// source) proves the actual bytes. It never weakens kind, link or path checks.
func verifyExtractTreeContentBound(approved []guardedEntry, raw map[uint32]rawItem, tree *stagedTree) (int64, *Error) {
	return verifyExtractTreeMode(approved, raw, tree, true)
}

func verifyExtractTreeMode(approved []guardedEntry, raw map[uint32]rawItem, tree *stagedTree, allowMissingMetadata bool) (int64, *Error) {
	allowed := make(map[string]safefs.OutputKind, len(approved)*2)
	for _, e := range approved {
		allowed[e.Path.String()] = e.Kind
	}
	for _, e := range approved {
		comps := strings.Split(e.Path.String(), "/")
		for i := 1; i < len(comps); i++ {
			prefix := strings.Join(comps[:i], "/")
			if kind, ok := allowed[prefix]; ok && kind != safefs.OutputDir {
				return 0, verificationError("verify", e.Path.String(), "approved mapping uses a non-directory as a parent path")
			}
			allowed[prefix] = safefs.OutputDir
		}
	}
	var bytes int64
	expFiles, expLinks := 0, 0
	for _, e := range approved {
		path := e.Path.String()
		item, ok := raw[e.Index]
		if !ok {
			return 0, verificationError("verify", path, "the source index has no approved item index")
		}
		staged, ok := tree.Entries[path]
		if !ok {
			return 0, verificationError("verify", path, "the approved output is missing from the staging tree")
		}
		switch e.Kind {
		case safefs.OutputDir:
			if !item.IsDirectory || item.LinkTarget != "" {
				return 0, verificationError("verify", path, "the source index item is not a plain directory")
			}
			if staged.Kind != safefs.OutputDir {
				return 0, verificationError("verify", path, "the staged entry is not a directory")
			}
		case safefs.OutputSymlink:
			if item.IsDirectory || item.LinkTarget == "" || item.LinkTarget != e.LinkTarget {
				return 0, verificationError("verify", path, "the source index link target differs from the approved link")
			}
			if staged.Kind != safefs.OutputSymlink || staged.LinkTarget != e.LinkTarget {
				return 0, verificationError("verify", path, "the staged symbolic link target does not match the approved link")
			}
			expLinks++
		case safefs.OutputFile:
			if item.IsDirectory || item.LinkTarget != "" {
				return 0, verificationError("verify", path, "the source index item is not a regular file")
			}
			if staged.Kind != safefs.OutputFile {
				return 0, verificationError("verify", path, "the staged entry is not a regular file")
			}
			if item.HasSize && staged.Size != int64(item.Size) {
				return 0, verificationError("verify", path, fmt.Sprintf("staged size %d differs from the source index size %d", staged.Size, item.Size))
			}
			if item.HasCRC {
				if staged.CRC32 != item.CRC {
					return 0, verificationError("verify", path, fmt.Sprintf("staged CRC-32 %08x differs from the source index CRC %08x", staged.CRC32, item.CRC))
				}
			} else if !item.HasSize && !allowMissingMetadata {
				return 0, verificationError("verify", path, "the source index exposes neither size nor CRC for this file; the staged content can't be verified")
			}
			bytes += staged.Size
			expFiles++
		default:
			return 0, verificationError("verify", path, "the approved mapping has an unsupported output kind")
		}
	}
	for path, staged := range tree.Entries {
		kind, ok := allowed[path]
		if !ok {
			return 0, verificationError("verify", path, "the staging tree contains an unapproved entry")
		}
		if kind != staged.Kind {
			return 0, verificationError("verify", path, "the staged entry kind differs from the approved mapping")
		}
	}
	if tree.Files != expFiles || tree.Links != expLinks {
		return 0, verificationError("verify", "", fmt.Sprintf("the staging tree has %d files and %d links, want %d and %d", tree.Files, tree.Links, expFiles, expLinks))
	}
	return bytes, nil
}

// expectedCreateEntry is one entry of the tree the host derives from the real
// create inputs before the worker writes the archive.
type expectedCreateEntry struct {
	Path       string
	Directory  bool
	Size       int64
	CRC32      uint32
	SHA256     string
	LinkTarget string
}

// buildExpectedCreateTree walks the real create inputs, hashing every regular
// file, to form the tree the produced archive must contain. Symlink or special
// inputs are refused explicitly: this build does not verify them for creation.
func buildExpectedCreateTree(ctx context.Context, inputs []string, limits *resourcebudget.ListingLimits) (map[string]expectedCreateEntry, *Error) {
	meter, merr := newListingMeter(limits)
	if merr != nil {
		return nil, quotaErrorFromBudget("run", "", merr)
	}
	out := make(map[string]expectedCreateEntry)
	for _, input := range inputs {
		linfo, lerr := os.Lstat(input)
		if lerr != nil {
			return nil, &Error{Code: CodePlanStale, Stage: "run", Path: input, Message: "plan is stale: a create input changed or disappeared (SourceChanged); re-plan", ExitCode: -1}
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			return nil, &Error{Code: CodeUnsupported, Stage: "verify", Path: input, Message: "creating an archive from a symbolic-link input is not verified in this build", ExitCode: -1}
		}
		base := filepath.Base(input)
		switch {
		case linfo.Mode().IsRegular():
			if meter != nil {
				if err := meter.Add(base, "", ""); err != nil {
					return nil, quotaErrorFromBudget("run", input, err)
				}
			}
			digest, herr := hashInputFile(ctx, input, linfo)
			if herr != nil {
				return nil, herr
			}
			if aerr := addExpectedCreateEntry(out, base, false, digest, ""); aerr != nil {
				return nil, aerr
			}
		case linfo.IsDir():
			if meter != nil {
				if err := meter.Add(base, "", ""); err != nil {
					return nil, quotaErrorFromBudget("run", input, err)
				}
			}
			if aerr := addExpectedCreateEntry(out, base, true, stagedDigest{}, ""); aerr != nil {
				return nil, aerr
			}
			if werr := walkCreateInput(ctx, out, input, base, meter); werr != nil {
				return nil, werr
			}
			after, aerr := os.Lstat(input)
			if aerr != nil || after.Mode()&os.ModeSymlink != 0 || !after.IsDir() || !os.SameFile(linfo, after) || !after.ModTime().Equal(linfo.ModTime()) {
				return nil, &Error{Code: CodePlanStale, Stage: "run", Path: input, Message: "plan is stale: a create input directory changed while it was read (SourceChanged); re-plan", ExitCode: -1}
			}
		default:
			return nil, &Error{Code: CodeUnsupported, Stage: "verify", Path: input, Message: "creating an archive from this input kind is not verified in this build", ExitCode: -1}
		}
	}
	return out, nil
}

func addExpectedCreateEntry(out map[string]expectedCreateEntry, path string, directory bool, digest stagedDigest, linkTarget string) *Error {
	if _, dup := out[path]; dup {
		return &Error{Code: CodePathConflict, Stage: "verify", Path: path, Message: "two create inputs map to the same archive path", ExitCode: -1}
	}
	if _, err := safefs.ParseRelativePath(path); err != nil {
		return &Error{Code: CodeUnsupported, Stage: "verify", Path: path, Message: "an input name is not an archivable safe relative path in this build", ExitCode: -1}
	}
	out[path] = expectedCreateEntry{Path: path, Directory: directory, Size: digest.Size, CRC32: digest.CRC32, SHA256: digest.SHA256, LinkTarget: linkTarget}
	return nil
}

func walkCreateInput(ctx context.Context, out map[string]expectedCreateEntry, root, base string, meter *resourcebudget.ListingMeter) *Error {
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
		if meter != nil {
			if err := meter.Add(arcPath, "", ""); err != nil {
				return quotaErrorFromBudget("run", p, err)
			}
		}
		if d.IsDir() {
			if aerr := addExpectedCreateEntry(out, arcPath, true, stagedDigest{}, ""); aerr != nil {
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
		digest, herr := hashInputFile(ctx, p, finfo)
		if herr != nil {
			return herr
		}
		if aerr := addExpectedCreateEntry(out, arcPath, false, digest, ""); aerr != nil {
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

// hashInputFile reads one real regular create input without following a final
// symlink and returns its content digest. The input is checked by identity,
// size and modification time before opening, on the opened handle, after the
// read and again through Lstat, so a substitution or in-place change while it
// is hashed is rejected as a stale plan instead of binding the wrong bytes.
func hashInputFile(ctx context.Context, path string, expected os.FileInfo) (stagedDigest, *Error) {
	changed := func() *Error {
		return &Error{Code: CodePlanStale, Stage: "run", Path: path, Message: "plan is stale: a create input changed while it was read (SourceChanged); re-plan", ExitCode: -1}
	}
	if expected == nil || expected.Mode()&os.ModeSymlink != 0 || !expected.Mode().IsRegular() {
		return stagedDigest{}, changed()
	}
	f, err := os.Open(path)
	if err != nil {
		return stagedDigest{}, changed()
	}
	defer f.Close()
	opened, serr := f.Stat()
	if serr != nil || !opened.Mode().IsRegular() || !os.SameFile(expected, opened) || opened.Size() != expected.Size() || !opened.ModTime().Equal(expected.ModTime()) {
		return stagedDigest{}, changed()
	}
	digest, derr := digestReader(ctx, f, "a create input")
	if derr != nil {
		if errors.Is(derr, context.DeadlineExceeded) {
			return stagedDigest{}, &Error{Code: CodeTimeout, Stage: "run", Path: path, Message: "input verification timed out", ExitCode: -1}
		}
		if errors.Is(derr, context.Canceled) {
			return stagedDigest{}, contextError("run", path, derr)
		}
		return stagedDigest{}, &Error{Code: CodeIO, Stage: "run", Path: path, Message: "can't read a create input for verification", ExitCode: -1}
	}
	after, aerr := f.Stat()
	if aerr != nil || !os.SameFile(opened, after) || after.Size() != opened.Size() || !after.ModTime().Equal(opened.ModTime()) {
		return stagedDigest{}, changed()
	}
	post, perr := os.Lstat(path)
	if perr != nil || post.Mode()&os.ModeSymlink != 0 || !os.SameFile(expected, post) || post.Size() != expected.Size() || !post.ModTime().Equal(expected.ModTime()) {
		return stagedDigest{}, changed()
	}
	if digest.Size != expected.Size() {
		return stagedDigest{}, changed()
	}
	return digest, nil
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
	// SingleStream marks the raw single-file handlers: they expose neither a
	// stored entry name nor (for most of them) a size or method in the produced
	// archive index, so those metadata checks are replaced by the mandatory
	// decoded-content binding against the real input; the expected path is
	// derived from the actual output name (or stored input name where the
	// handler records it). Container formats keep every metadata check strict.
	SingleStream bool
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
		if item.HasSize {
			if item.Size != uint64(exp.Size) {
				return 0, verificationError("verify", item.Path, fmt.Sprintf("the produced archive entry size %d differs from the input size %d", item.Size, exp.Size))
			}
		} else if !spec.SingleStream && exp.Size != 0 {
			return 0, verificationError("verify", item.Path, fmt.Sprintf("the produced archive entry has no size; want %d bytes", exp.Size))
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
			if !spec.SingleStream && item.Size > 0 && len(spec.AllowedCodecs) > 0 {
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
	if spec.ExplicitCodec != "" && nonEmptyFiles > 0 && !explicitSeen && !spec.SingleStream {
		return 0, verificationError("verify", "", fmt.Sprintf("the produced archive does not use the requested method %q", spec.ExplicitCodec))
	}
	return rawFiles, nil
}

// walkResultChecks binds the real staged tree read before verification to the
// tree read after it, so the published bytes are the verified bytes.
func sameStagedFile(a, b stagedEntry) bool {
	return a.Path == b.Path && a.Kind == b.Kind && a.Size == b.Size && a.CRC32 == b.CRC32 && a.SHA256 == b.SHA256 && a.LinkTarget == b.LinkTarget
}

// sameStagedTrees reports whether two captured trees have the same entries and
// the same content identity for every entry.
func sameStagedTrees(a, b *stagedTree) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Files != b.Files || a.Links != b.Links || a.Dirs != b.Dirs || len(a.Entries) != len(b.Entries) {
		return false
	}
	for path, ea := range a.Entries {
		eb, ok := b.Entries[path]
		if !ok || !sameStagedFile(ea, eb) {
			return false
		}
	}
	return true
}

// approvedEntriesFromRaw converts a fresh produced-archive index into the
// approved map used to decode it into a private verification stage. Paths must
// already be safe relative paths; unsafe entries fail closed.
func approvedEntriesFromRaw(raw rawListing) ([]ApprovedEntry, *Error) {
	entries := make([]ApprovedEntry, 0, len(raw.Items))
	for _, item := range raw.Items {
		rel, err := safefs.ParseRelativePath(item.Path)
		if err != nil {
			return nil, verificationError("verify", item.Path, "the produced archive entry path is not a safe relative path")
		}
		kind := safefs.OutputFile
		switch {
		case item.IsDirectory:
			kind = safefs.OutputDir
		case item.LinkTarget != "":
			kind = safefs.OutputSymlink
		}
		entries = append(entries, ApprovedEntry{Index: item.Index, Path: rel, Kind: kind, LinkTarget: item.LinkTarget})
	}
	return entries, nil
}

// checkVerificationExtractReceipt requires the private decode to report clean
// closed counts matching the approved map.
func checkVerificationExtractReceipt(receipt *StageReceipt, stageID safefs.FileIdentity, entries []ApprovedEntry) *Error {
	exp := expectedStageCounts(entries)
	if !exp.valid || receipt.Operation != "extractApproved" || receipt.StageIdentity != stageID ||
		receipt.Counts.Failures != 0 || receipt.Counts.Files != exp.files+exp.symlinks ||
		receipt.Counts.Folders != exp.folders || receipt.ApprovedItems != exp.total ||
		receipt.ApprovedFiles != exp.files || receipt.ApprovedFolders != exp.folders ||
		receipt.ApprovedSymlinks != exp.symlinks {
		return verificationError("verify", "", "the private verification decode receipt does not match the approved map")
	}
	return nil
}

// decodeToPrivateStage decodes the given entries from the real source into a
// private staging root outside the target and returns the content tree read
// from that decode. It is the anchor for content binding: hashes come from
// decoding the actual source or produced archive, never from the stage that
// may be published. The private root is removed before this returns, and a
// cleanup failure is reported rather than hidden.
func (e *Engine) decodeToPrivateStage(ctx context.Context, src FileSource, entries []ApprovedEntry, verifyLimit *StageLimits, listingLimits *resourcebudget.ListingLimits) (tree *stagedTree, err error) {
	pv, oerr := openPrivateVerifyRoot()
	if oerr != nil {
		return nil, oerr
	}
	defer func() {
		if cerr := pv.cleanup(); cerr != nil {
			if err == nil {
				err = cerr
			} else {
				err = markCleanupIncomplete(err, "; private verification cleanup failed")
			}
		}
	}()
	writer, werr := e.startStageWriter(ctx, pv.stage)
	if werr != nil {
		return nil, werr
	}
	var sres StageResult
	var opErr error
	func() {
		defer writer.Close()
		sres, opErr = writer.ExtractApproved(ctx, ExtractApprovedInput{
			Source: src, StageIdentifier: pv.stage.Identity(), Map: entries, Limits: verifyLimit,
		}, nil)
	}()
	if opErr != nil {
		if errors.Is(opErr, context.Canceled) || errors.Is(opErr, context.DeadlineExceeded) {
			return nil, contextError("verify", "", opErr)
		}
		return nil, asEngineError(opErr, "verify")
	}
	if sres.Outcome != StageOutcomeSuccess || sres.Receipt == nil {
		return nil, verificationError("verify", "", "the private verification decode did not produce a success receipt")
	}
	if rerr := checkVerificationExtractReceipt(sres.Receipt, pv.stage.Identity(), entries); rerr != nil {
		return nil, rerr
	}
	if cerr := ctx.Err(); cerr != nil {
		return nil, cerr
	}
	decoded, _, lerr := listAndDigestStagedTree(ctx, pv.stage, listingLimits)
	if lerr != nil {
		return nil, lerr
	}
	if cerr := pv.cleanup(); cerr != nil {
		return nil, cerr
	}
	return decoded, nil
}

// compareDecodedEntry compares one decoded entry against another captured
// entry. Only captured metadata and hashes are read; links are never followed.
func compareDecodedEntry(path string, origin string, want, got stagedEntry) *Error {
	if want.Kind != got.Kind {
		return verificationError("verify", path, fmt.Sprintf("the staged entry kind differs from the decoded %s entry", origin))
	}
	switch want.Kind {
	case safefs.OutputDir:
		return nil
	case safefs.OutputSymlink:
		if want.LinkTarget != got.LinkTarget {
			return verificationError("verify", path, "the staged symbolic link target differs from the decoded source link")
		}
		return nil
	case safefs.OutputFile:
		if want.Size != got.Size {
			return verificationError("verify", path, fmt.Sprintf("the staged size %d differs from the decoded content size %d", got.Size, want.Size))
		}
		if want.SHA256 == "" || got.SHA256 == "" || want.SHA256 != got.SHA256 {
			return verificationError("verify", path, "the staged content does not match the decoded content")
		}
		return nil
	default:
		return verificationError("verify", path, "the decoded entry has an unsupported kind")
	}
}

// compareDecodedExtract requires the captured staged output to equal the fresh
// decode of the actual source archive.
func compareDecodedExtract(decoded, publish *stagedTree) *Error {
	if decoded == nil || publish == nil {
		return verificationError("verify", "", "the source decode or the staged output is missing")
	}
	if decoded.Files != publish.Files || decoded.Links != publish.Links || decoded.Dirs != publish.Dirs || len(decoded.Entries) != len(publish.Entries) {
		return verificationError("verify", "", fmt.Sprintf("the staged output tree (%d files, %d links, %d directories) does not match the decoded source tree (%d files, %d links, %d directories)", publish.Files, publish.Links, publish.Dirs, decoded.Files, decoded.Links, decoded.Dirs))
	}
	paths := make([]string, 0, len(decoded.Entries))
	for path := range decoded.Entries {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		want := decoded.Entries[path]
		got, ok := publish.Entries[path]
		if !ok {
			return verificationError("verify", path, "the staged output is missing an entry decoded from the source")
		}
		if err := compareDecodedEntry(path, "source", want, got); err != nil {
			return err
		}
	}
	for path := range publish.Entries {
		if _, ok := decoded.Entries[path]; !ok {
			return verificationError("verify", path, "the staged output contains an entry absent from the decoded source")
		}
	}
	return nil
}

// verifyExtractContent decodes the approved entries from the actual source
// archive into a private verification stage and requires the captured publish
// stage to match that decode by kind, link target, size and SHA-256. Entries
// without a per-entry CRC get the same content binding as any other entry.
func (e *Engine) verifyExtractContent(ctx context.Context, ref *archive.ArchiveRef, entries []ApprovedEntry, publish *stagedTree, verifyLimit *StageLimits, listingLimits *resourcebudget.ListingLimits) error {
	sourcePath := ref.Path
	if len(ref.Volumes) > 0 {
		sourcePath = ref.Volumes[0]
	}
	src, ferr := NewFileSource(sourcePath)
	if ferr != nil {
		return &Error{Code: CodePlanStale, Stage: "run", Path: sourcePath, Message: "plan is stale: the archive source is no longer readable (SourceChanged); re-plan", ExitCode: -1}
	}
	decoded, derr := e.decodeToPrivateStage(ctx, src, entries, verifyLimit, listingLimits)
	if derr != nil {
		return derr
	}
	if verr := compareDecodedExtract(decoded, publish); verr != nil {
		return verr
	}
	return nil
}

// compareCreatedContent requires the decoded produced archive to equal the
// input tree hashed from the real input files. Directory kinds, file sizes and
// SHA-256 values all have to match; the expected hashes never come from the
// archive snapshot.
func compareCreatedContent(expected map[string]expectedCreateEntry, decoded *stagedTree) *Error {
	if decoded == nil {
		return verificationError("verify", "", "the produced archive could not be decoded for content verification")
	}
	if decoded.Links != 0 {
		return verificationError("verify", "", "the produced archive decoded symbolic links although create does not accept link inputs")
	}
	paths := make([]string, 0, len(expected))
	for path := range expected {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	wantFiles, wantDirs := 0, 0
	for _, path := range paths {
		exp := expected[path]
		got, ok := decoded.Entries[path]
		if !ok {
			return verificationError("verify", path, "the produced archive is missing an entry from the input tree")
		}
		if exp.Directory {
			wantDirs++
			if got.Kind != safefs.OutputDir {
				return verificationError("verify", path, "the decoded archive entry kind differs from the input directory")
			}
			continue
		}
		wantFiles++
		if got.Kind != safefs.OutputFile {
			return verificationError("verify", path, "the decoded archive entry kind differs from the input file")
		}
		if got.Size != exp.Size {
			return verificationError("verify", path, fmt.Sprintf("the decoded archive size %d differs from the input size %d", got.Size, exp.Size))
		}
		if exp.SHA256 == "" || got.SHA256 == "" || got.SHA256 != exp.SHA256 {
			return verificationError("verify", path, "the decoded archive content does not match the input content")
		}
	}
	for path := range decoded.Entries {
		if _, ok := expected[path]; !ok {
			return verificationError("verify", path, "the produced archive decoded an entry that is not in the input tree")
		}
	}
	if decoded.Files != wantFiles || decoded.Dirs != wantDirs || decoded.Links != 0 {
		return verificationError("verify", "", fmt.Sprintf("the decoded archive tree (%d files, %d directories) does not match the input tree (%d files, %d directories)", decoded.Files, decoded.Dirs, wantFiles, wantDirs))
	}
	return nil
}

// verifyCreatedContent decodes the produced archive from the private snapshot
// into a private verification stage and requires the decoded entries to equal
// the actual input tree. The expected hashes come from the real input files,
// not from the archive snapshot.
func (e *Engine) verifyCreatedContent(ctx context.Context, snapshotPath string, raw rawListing, expected map[string]expectedCreateEntry, finalPath string, verifyLimit *StageLimits, listingLimits *resourcebudget.ListingLimits) error {
	entries, eerr := approvedEntriesFromRaw(raw)
	if eerr != nil {
		return eerr
	}
	if len(entries) == 0 {
		return verificationError("verify", finalPath, "the produced archive has no entries to verify")
	}
	src, ferr := NewFileSource(snapshotPath)
	if ferr != nil {
		return redactPrivatePath(&Error{Code: CodeIO, Stage: "verify", Path: finalPath, Message: "the private verification snapshot is unavailable", ExitCode: -1}, snapshotPath, finalPath)
	}
	decoded, derr := e.decodeToPrivateStage(ctx, src, entries, verifyLimit, listingLimits)
	if derr != nil {
		return redactPrivatePath(derr, snapshotPath, finalPath)
	}
	if verr := compareCreatedContent(expected, decoded); verr != nil {
		return verr
	}
	return nil
}

// redactPrivatePath rewrites an error that may name the private verification
// snapshot so callers and logs only see the public target path. The snapshot
// path and its directory must never be exposed outside the host.
func redactPrivatePath(err error, privatePath, publicPath string) error {
	if err == nil || privatePath == "" {
		return err
	}
	privateDir := filepath.Dir(privatePath)
	var ee *Error
	if !errors.As(err, &ee) || ee == nil {
		text := err.Error()
		if privateDir != "" && (strings.Contains(text, privatePath) || strings.Contains(text, privateDir)) {
			return &Error{Code: CodeIO, Stage: "verify", Path: publicPath, Message: "the private verification failed", ExitCode: -1}
		}
		return err
	}
	cp := *ee
	if cp.Path == privatePath || (privateDir != "" && strings.HasPrefix(cp.Path, privateDir+string(filepath.Separator))) {
		cp.Path = publicPath
	}
	if cp.Message != "" {
		cp.Message = strings.ReplaceAll(cp.Message, privatePath, publicPath)
		if privateDir != "" {
			cp.Message = strings.ReplaceAll(cp.Message, privateDir, filepath.Dir(publicPath))
		}
	}
	return &cp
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
