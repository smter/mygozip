package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"mygozip/internal/safefs"
)

// Protocol 1 additive staged update. updateToStage rewrites an existing
// archive into a new archive inside the inherited stage; the old archive is
// opened read-only and is never written. Success is reported with a typed
// updateReceipt inside the done frame; other done frames keep their shape.
const (
	updateToStageFeature = "updateToStage"

	// Role-typed password prompts. Legacy create/extract prompts keep kind
	// "password"; only updateToStage emits these two kinds.
	updateSourcePasswordKind = "sourcePassword"
	updateNewPasswordKind    = "newPassword"

	// The header hash covers the first 64 KiB of the old archive, mirroring the
	// host's plan fingerprint. It is a stale-plan check, not content proof.
	updateHeaderHashBytes = 64 << 10
	updateMaxCommentBytes = 65535
	updateMaxPathBytes    = 4096
	updateMaxInputs       = 100000
	updateMaxOps          = 100000
)

var updateModes = map[string]bool{
	"addAndReplace": true,
	"updateAndAdd":  true,
	"freshen":       true,
	"synchronize":   true,
}

// UpdateInput is one approved filesystem input for updateToStage. Path is the
// safe archive path and must end with the source basename; optional Size and
// MTimeNano are the host-fingerprint values checked when present.
type UpdateInput struct {
	Source    string
	Path      string
	Size      int64
	HasSize   bool
	MTimeNano int64
	HasMTime  bool
}

type UpdateRename struct {
	Index uint32
	Path  string
}

type UpdateComment struct {
	Index   uint32
	Comment string
}

// UpdateOptions is the typed input shared by platform backends.
type UpdateOptions struct {
	SourcePath     string
	Format         string
	UpdateMode     string
	Inputs         []UpdateInput
	DeleteIndices  []uint32
	Renames        []UpdateRename
	Comments       []UpdateComment
	Props          []Property
	SourcePassword *string
	NewPassword    *string
}

// stagedUpdater is the optional platform capability behind updateToStage.
type stagedUpdater interface {
	updateToStage(archiveName string, opts UpdateOptions, bridge Bridge, output OutputBridge) (Result, error)
}

var errStagedUpdaterUnavailable = errors.New("this engine backend does not support staged updates")

func supportsStagedUpdate() bool {
	_, ok := platformBackend.(stagedUpdater)
	return ok
}

// UpdateToStage streams a rewritten archive through the approved output
// callbacks when the platform backend implements the staged update seam.
func UpdateToStage(archiveName string, opts UpdateOptions, bridge Bridge, output OutputBridge) (Result, error) {
	be, ok := platformBackend.(stagedUpdater)
	if !ok {
		return Result{}, errStagedUpdaterUnavailable
	}
	return be.updateToStage(archiveName, opts, bridge, output)
}

// updateExtraLinkCheck lets the Windows adapter reject reparse points that Go
// does not report as symbolic links. It stays nil elsewhere.
var updateExtraLinkCheck func(os.FileInfo) bool

func unsafeUpdateInfo(fi os.FileInfo) bool {
	if fi == nil {
		return true
	}
	if fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return true
	}
	if updateExtraLinkCheck != nil && updateExtraLinkCheck(fi) {
		return true
	}
	return false
}

// updateReject is a request-level, non-fatal error frame code.
type updateReject struct {
	code    string
	message string
}

func (e *updateReject) Error() string { return e.message }

func rejectUpdate(code, format string, args ...any) *updateReject {
	return &updateReject{code: code, message: fmt.Sprintf(format, args...)}
}

func asUpdateReject(err error) *updateReject {
	var r *updateReject
	if errors.As(err, &r) {
		return r
	}
	return nil
}

func validUpdateArchivePath(p string) bool {
	if p == "" || len(p) > updateMaxPathBytes || !utf8.ValidString(p) {
		return false
	}
	if strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return false
	}
	if strings.IndexByte(p, '\\') >= 0 || strings.IndexByte(p, 0) >= 0 {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func updateHexSHA256(s string) (string, bool) {
	if len(s) != 64 {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return "", false
		}
	}
	return strings.ToLower(s), true
}

type updateInputEntry struct {
	path      string
	source    string
	isDir     bool
	size      int64
	mtimeNano int64
	info      os.FileInfo
}

func appendUpdateInputEntry(entries *[]updateInputEntry, seen map[string]bool, archPath, source string, isDir bool, fi os.FileInfo) *updateReject {
	if seen[archPath] {
		return rejectUpdate("invalidRequest", "duplicate update input archive path")
	}
	seen[archPath] = true
	entry := updateInputEntry{path: archPath, source: source, isDir: isDir, size: fi.Size(), mtimeNano: fi.ModTime().UnixNano(), info: fi}
	*entries = append(*entries, entry)
	return nil
}

func walkUpdateInputDir(srcRoot, archRoot string, rootInfo os.FileInfo, entries *[]updateInputEntry, seen map[string]bool) *updateReject {
	if rerr := appendUpdateInputEntry(entries, seen, archRoot, srcRoot, true, rootInfo); rerr != nil {
		return rerr
	}
	children, err := os.ReadDir(srcRoot)
	if err != nil {
		return rejectUpdate("inputChanged", "can't read an update input folder")
	}
	for _, child := range children {
		name := child.Name()
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "\\/\x00") {
			return rejectUpdate("invalidRequest", "an update input name is not a safe archive path")
		}
		src := filepath.Join(srcRoot, name)
		fi, err := os.Lstat(src)
		if err != nil {
			return rejectUpdate("inputChanged", "an update input is unavailable")
		}
		if unsafeUpdateInfo(fi) {
			return rejectUpdate("invalidRequest", "update inputs must not contain symbolic links or reparse points")
		}
		arch := archRoot + "/" + name
		if !validUpdateArchivePath(arch) {
			return rejectUpdate("invalidRequest", "an update input maps to an unsafe archive path")
		}
		switch {
		case fi.IsDir():
			if rerr := walkUpdateInputDir(src, arch, fi, entries, seen); rerr != nil {
				return rerr
			}
		case fi.Mode().IsRegular():
			if rerr := appendUpdateInputEntry(entries, seen, arch, src, false, fi); rerr != nil {
				return rerr
			}
		default:
			return rejectUpdate("invalidRequest", "update inputs must not contain special files")
		}
	}
	return nil
}

// buildUpdateInputSnapshot validates the update inputs and records every
// filesystem entry with its identity so a later check can reject changes.
func buildUpdateInputSnapshot(inputs []UpdateInput) ([]updateInputEntry, *updateReject) {
	entries := make([]updateInputEntry, 0, len(inputs)*2)
	seen := make(map[string]bool, len(inputs)*2)
	for _, in := range inputs {
		if !filepath.IsAbs(in.Source) {
			return nil, rejectUpdate("invalidRequest", "an update input source must be an absolute path")
		}
		if !validUpdateArchivePath(in.Path) {
			return nil, rejectUpdate("invalidRequest", "an update input archive path is not safe")
		}
		clean := filepath.Clean(in.Source)
		base := filepath.Base(clean)
		if base == "" || base == "." || base == ".." || strings.ContainsAny(base, "\\/\x00") {
			return nil, rejectUpdate("invalidRequest", "an update input name is not a safe archive path")
		}
		archBase := in.Path
		if i := strings.LastIndexByte(in.Path, '/'); i >= 0 {
			archBase = in.Path[i+1:]
		}
		if archBase != base {
			return nil, rejectUpdate("invalidRequest", "an update input archive path must end with the source basename")
		}
		fi, err := os.Lstat(in.Source)
		if err != nil {
			return nil, rejectUpdate("inputChanged", "an update input is unavailable")
		}
		if unsafeUpdateInfo(fi) {
			return nil, rejectUpdate("invalidRequest", "update inputs must not be symbolic links or reparse points")
		}
		if in.HasSize && fi.Size() != in.Size {
			return nil, rejectUpdate("inputChanged", "an update input changed size")
		}
		if in.HasMTime && fi.ModTime().UnixNano() != in.MTimeNano {
			return nil, rejectUpdate("inputChanged", "an update input changed modification time")
		}
		switch {
		case fi.IsDir():
			if rerr := walkUpdateInputDir(in.Source, in.Path, fi, &entries, seen); rerr != nil {
				return nil, rerr
			}
		case fi.Mode().IsRegular():
			if rerr := appendUpdateInputEntry(&entries, seen, in.Path, in.Source, false, fi); rerr != nil {
				return nil, rerr
			}
		default:
			return nil, rejectUpdate("invalidRequest", "update inputs must be regular files or folders")
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].path < entries[j].path })
	// A file path cannot also be a parent of another input path.
	for i := range entries {
		p := entries[i].path
		for k := strings.LastIndexByte(p, '/'); k > 0; k = strings.LastIndexByte(p[:k], '/') {
			parent := p[:k]
			for j := range entries {
				if entries[j].path == parent && !entries[j].isDir {
					return nil, rejectUpdate("invalidRequest", "an update input file conflicts with another input path")
				}
			}
		}
	}
	return entries, nil
}

// verifyUpdateInputSnapshot rebuilds the input set and requires every entry's
// path, kind, size, mtime and identity to stay identical.
func verifyUpdateInputSnapshot(base []updateInputEntry, inputs []UpdateInput) *updateReject {
	fresh, rerr := buildUpdateInputSnapshot(inputs)
	if rerr != nil {
		return rejectUpdate("inputChanged", "the update inputs changed after validation")
	}
	if len(fresh) != len(base) {
		return rejectUpdate("inputChanged", "the update inputs changed after validation")
	}
	for i := range base {
		if fresh[i].path != base[i].path || fresh[i].source != base[i].source || fresh[i].isDir != base[i].isDir ||
			fresh[i].size != base[i].size || fresh[i].mtimeNano != base[i].mtimeNano || !os.SameFile(base[i].info, fresh[i].info) {
			return rejectUpdate("inputChanged", "the update inputs changed after validation")
		}
	}
	return nil
}

type updateSourceGuard struct {
	path      string
	file      *os.File
	info      os.FileInfo
	size      int64
	mtimeNano int64
	header    string
}

func updateHeaderHash(f *os.File, size int64) (string, error) {
	limit := int64(updateHeaderHashBytes)
	if size < limit {
		limit = size
	}
	if limit < 0 {
		limit = 0
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.CopyN(h, f, limit); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// openUpdateSource opens the old archive read-only and binds it to the host
// fingerprint before any engine call. The returned handle stays open for the
// whole operation and is re-checked before the staged archive is committed.
func openUpdateSource(path string, fp *updateFingerprintMsg) (*updateSourceGuard, *updateReject) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, rejectUpdate("sourceChanged", "the source archive is unavailable")
	}
	if unsafeUpdateInfo(fi) || !fi.Mode().IsRegular() {
		return nil, rejectUpdate("sourceChanged", "the source archive must be a regular file, not a link")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, rejectUpdate("sourceChanged", "can't open the source archive")
	}
	fail := func() (*updateSourceGuard, *updateReject) {
		_ = f.Close()
		return nil, rejectUpdate("sourceChanged", "the source archive does not match the planned fingerprint")
	}
	ffi, err := f.Stat()
	if err != nil || !os.SameFile(fi, ffi) || !ffi.Mode().IsRegular() {
		return fail()
	}
	lfi, err := os.Lstat(path)
	if err != nil || unsafeUpdateInfo(lfi) || !os.SameFile(fi, lfi) {
		return fail()
	}
	if ffi.Size() != fp.Size || ffi.ModTime().UnixNano() != fp.MTimeNano {
		return fail()
	}
	header, err := updateHeaderHash(f, ffi.Size())
	if err != nil || header != fp.HeaderSHA256 {
		return fail()
	}
	return &updateSourceGuard{path: path, file: f, info: fi, size: ffi.Size(), mtimeNano: ffi.ModTime().UnixNano(), header: header}, nil
}

func (g *updateSourceGuard) verify() *updateReject {
	bad := func() *updateReject {
		return rejectUpdate("sourceChanged", "the source archive changed during the update")
	}
	ffi, err := g.file.Stat()
	if err != nil || !os.SameFile(g.info, ffi) || ffi.Size() != g.size || ffi.ModTime().UnixNano() != g.mtimeNano {
		return bad()
	}
	lfi, err := os.Lstat(g.path)
	if err != nil || unsafeUpdateInfo(lfi) || !lfi.Mode().IsRegular() || !os.SameFile(g.info, lfi) {
		return bad()
	}
	header, err := updateHeaderHash(g.file, g.size)
	if err != nil || header != g.header {
		return bad()
	}
	return nil
}

func (g *updateSourceGuard) Close() {
	if g != nil && g.file != nil {
		_ = g.file.Close()
		g.file = nil
	}
}

// askPasswordRole prompts for one password with an explicit role kind. It
// mirrors session.askPassword (same pending-prompt and cancel semantics) but
// lets updateToStage distinguish the old-archive and new-archive passwords.
func (se *session) askPasswordRole(message, kind string) (string, bool) {
	if se.cancelled() {
		return "", false
	}
	promptID := se.promptSeq.Add(1)
	se.pendingPromptID.Store(promptID)
	if !se.srv.write(promptMsg{
		Type:     "prompt",
		ID:       se.id,
		PromptID: promptID,
		Kind:     kind,
		Message:  message,
	}) {
		se.pendingPromptID.Store(0)
		se.cancel()
		return "", false
	}
	select {
	case ans := <-se.answers:
		se.pendingPromptID.Store(0)
		if se.cancelled() || ans.Value == nil {
			se.cancel()
			return "", false
		}
		return *ans.Value, true
	case <-se.cancelCh:
		se.pendingPromptID.Store(0)
		return "", false
	}
}

// updatePromptBridge is the per-request Bridge. Password() answers the engine's
// old-archive password request with the source role; the new-archive password
// never goes through this callback (it is passed explicitly to the engine).
type updatePromptBridge struct {
	se             *session
	sourcePassword *string
	newPassword    *string
}

func (b *updatePromptBridge) Password() (string, bool) {
	if b.sourcePassword != nil {
		return *b.sourcePassword, true
	}
	pw, ok := b.se.askPasswordRole("The old archive is encrypted. Provide its password to update it.", updateSourcePasswordKind)
	if !ok {
		return "", false
	}
	b.sourcePassword = &pw
	return pw, true
}

func (b *updatePromptBridge) Progress(completed, total uint64, path string) bool {
	return b.se.Progress(completed, total, path)
}

func (b *updatePromptBridge) Overwrite(existingPath string, existing FileStamp, incomingPath string, incoming FileStamp) OverwriteAnswer {
	b.se.overwriteConflict.Store(true)
	return OverwriteCancel
}

func (b *updatePromptBridge) Failure(path, message string) {
	b.se.Failure(path, message)
}

// updateGuardOutput validates the source and input fingerprints again when the
// engine finishes writing. It deliberately does not close the staged archive
// in EndItem: the handler closes it only after its final checks pass, so a
// late fingerprint failure can still abort and unlink the open staged file.
type updateGuardOutput struct {
	inner  *stageArchiveOutput
	check  func() error
	failed error
}

func (o *updateGuardOutput) BeginItem(index uint32, kind OutputKind, linkTarget string) error {
	return o.inner.BeginItem(index, kind, linkTarget)
}

func (o *updateGuardOutput) WriteItem(data []byte) error {
	return o.inner.WriteItem(data)
}

func (o *updateGuardOutput) EndItem(index uint32) error {
	if o.failed != nil {
		o.inner.AbortItem(index)
		return o.failed
	}
	if err := o.check(); err != nil {
		o.failed = err
		o.inner.AbortItem(index)
		return err
	}
	return nil
}

func (o *updateGuardOutput) AbortItem(index uint32) {
	o.inner.AbortItem(index)
}

func (o *updateGuardOutput) SeekItem(offset int64, whence int) (int64, error) {
	return o.inner.SeekItem(offset, whence)
}

func (o *updateGuardOutput) TruncateItem(size int64) error {
	return o.inner.TruncateItem(size)
}

func (s *server) handleUpdateToStage(se *session, m *updateToStageMsg) {
	reject := func(code, message string) { s.reject(m.ID, code, message) }
	if !supportsStagedUpdate() {
		reject("unsupported", "staged update is not available on this platform backend")
		return
	}
	if !validInheritedStageHandle(m.StageFD) {
		reject("invalidRequest", "stageFd must be an inherited descriptor >= 3")
		return
	}
	if m.StageIdentity == "" {
		reject("invalidRequest", "stageIdentity is required")
		return
	}
	rel, err := safefs.ParseRelativePath(m.Archive)
	if err != nil {
		reject("invalidRequest", "archive: "+err.Error())
		return
	}
	if m.Source == "" || !filepath.IsAbs(m.Source) {
		reject("invalidRequest", "source must be an absolute path")
		return
	}
	if m.Format == "" {
		reject("invalidRequest", "format is required")
		return
	}
	if m.SourceFingerprint == nil {
		reject("invalidRequest", "sourceFingerprint is required")
		return
	}
	header, ok := updateHexSHA256(m.SourceFingerprint.HeaderSHA256)
	if !ok || m.SourceFingerprint.Size < 0 {
		reject("invalidRequest", "sourceFingerprint is malformed")
		return
	}
	fp := &updateFingerprintMsg{Size: m.SourceFingerprint.Size, MTimeNano: m.SourceFingerprint.MTimeNano, HeaderSHA256: header}
	hasInputs := len(m.Inputs) > 0
	hasExplicit := len(m.DeleteIndices) > 0 || len(m.Renames) > 0 || len(m.Comments) > 0
	if hasInputs && hasExplicit {
		reject("invalidRequest", "updateToStage cannot mix inputs with delete, rename or comment operations")
		return
	}
	if !hasInputs && !hasExplicit {
		reject("invalidRequest", "updateToStage requires inputs or a delete, rename or comment operation")
		return
	}
	if hasInputs {
		if !updateModes[m.UpdateMode] {
			reject("invalidRequest", "updateMode must be addAndReplace, updateAndAdd, freshen or synchronize")
			return
		}
		if len(m.Inputs) > updateMaxInputs {
			reject("invalidRequest", "too many update inputs")
			return
		}
	} else if m.UpdateMode != "" {
		reject("invalidRequest", "updateMode must be omitted without inputs")
		return
	}
	if len(m.DeleteIndices) > updateMaxOps || len(m.Renames) > updateMaxOps || len(m.Comments) > updateMaxOps {
		reject("invalidRequest", "too many update operations")
		return
	}
	for _, p := range m.Properties {
		if p.Name == "" {
			reject("invalidRequest", "property name is required")
			return
		}
	}
	if len(m.Comments) > 1 {
		reject("invalidRequest", "one item comment per update is supported")
		return
	}
	for _, c := range m.Comments {
		if !utf8.ValidString(c.Comment) || strings.IndexByte(c.Comment, 0) >= 0 {
			reject("invalidRequest", "the item comment is not valid text")
			return
		}
		if len(c.Comment) > updateMaxCommentBytes {
			reject("invalidRequest", "the item comment is too long")
			return
		}
	}
	deleteSet := make(map[uint32]bool, len(m.DeleteIndices))
	for _, idx := range m.DeleteIndices {
		if deleteSet[idx] {
			reject("invalidRequest", "a delete index is duplicated")
			return
		}
		deleteSet[idx] = true
	}
	renameSet := make(map[uint32]bool, len(m.Renames))
	for _, rn := range m.Renames {
		if renameSet[rn.Index] {
			reject("invalidRequest", "a rename index is duplicated")
			return
		}
		if deleteSet[rn.Index] {
			reject("invalidRequest", "a deleted archive item cannot be renamed")
			return
		}
		if !validUpdateArchivePath(rn.Path) {
			reject("invalidRequest", "a rename target archive path is not safe")
			return
		}
		renameSet[rn.Index] = true
	}
	for _, cm := range m.Comments {
		if deleteSet[cm.Index] {
			reject("invalidRequest", "a deleted archive item cannot be commented")
			return
		}
	}
	inputs := make([]UpdateInput, 0, len(m.Inputs))
	for _, in := range m.Inputs {
		if in.Source == "" || in.Path == "" {
			reject("invalidRequest", "an update input is missing its source or archive path")
			return
		}
		input := UpdateInput{Source: in.Source, Path: in.Path}
		if in.Size != nil {
			input.Size = *in.Size
			input.HasSize = true
		}
		if in.MTimeNano != nil {
			input.MTimeNano = *in.MTimeNano
			input.HasMTime = true
		}
		inputs = append(inputs, input)
	}
	var snapshot []updateInputEntry
	if hasInputs {
		rerr := (*updateReject)(nil)
		snapshot, rerr = buildUpdateInputSnapshot(inputs)
		if rerr != nil {
			reject(rerr.code, rerr.message)
			return
		}
	}
	guard, rerr := openUpdateSource(m.Source, fp)
	if rerr != nil {
		reject(rerr.code, rerr.message)
		return
	}
	defer guard.Close()
	if se.cancelled() {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	bridge := &updatePromptBridge{se: se}
	if m.NeedsSourcePassword {
		pw, ok := se.askPasswordRole("The old archive is encrypted. Provide its password to update it.", updateSourcePasswordKind)
		if !ok {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
			return
		}
		bridge.sourcePassword = &pw
	}
	if m.NeedsNewPassword {
		pw, ok := se.askPasswordRole("Provide the password for the new archive.", updateNewPasswordKind)
		if !ok {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
			return
		}
		bridge.newPassword = &pw
	}
	if se.cancelled() {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	stage, err := openInheritedStage(m.StageFD, m.StageIdentity)
	if err != nil {
		reject("stageUnavailable", err.Error())
		return
	}
	defer stage.Close()
	ledger, lerr := newStageLedger(m.Limits)
	if lerr != nil {
		reject("invalidRequest", "stage byte limits are invalid")
		return
	}
	inner := newStageArchiveOutput(stage, rel, ledger)
	guardOut := &updateGuardOutput{inner: inner}
	guardOut.check = func() error {
		if r := guard.verify(); r != nil {
			return r
		}
		if hasInputs {
			if r := verifyUpdateInputSnapshot(snapshot, inputs); r != nil {
				return r
			}
		}
		return nil
	}
	props := make([]Property, len(m.Properties))
	for i, p := range m.Properties {
		props[i] = Property{Name: p.Name, Value: p.Value}
	}
	opts := UpdateOptions{
		SourcePath:     m.Source,
		Format:         m.Format,
		UpdateMode:     m.UpdateMode,
		Inputs:         inputs,
		Props:          props,
		SourcePassword: bridge.sourcePassword,
		NewPassword:    bridge.newPassword,
	}
	for _, idx := range m.DeleteIndices {
		opts.DeleteIndices = append(opts.DeleteIndices, idx)
	}
	for _, rn := range m.Renames {
		opts.Renames = append(opts.Renames, UpdateRename{Index: rn.Index, Path: rn.Path})
	}
	for _, cm := range m.Comments {
		opts.Comments = append(opts.Comments, UpdateComment{Index: cm.Index, Comment: cm.Comment})
	}
	res, uerr := UpdateToStage(rel.String(), opts, bridge, guardOut)
	if rerr := asUpdateReject(guardOut.failed); rerr != nil {
		inner.Abort()
		reject(rerr.code, rerr.message)
		return
	}
	if code, msg := outputFailureCode(inner.Failure()); code != "" {
		inner.Abort()
		reject(code, msg)
		return
	}
	if uerr != nil {
		inner.Abort()
		var oe *OpenError
		if errors.As(uerr, &oe) {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: oe.Status.Name(), Message: oe.Message})
		} else {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "failed", Message: uerr.Error()})
		}
		return
	}
	if res.Status != StatusOK {
		inner.Abort()
		s.finishResult(se, m.ID, res, "", "")
		return
	}
	if rerr := asUpdateReject(guardOut.check()); rerr != nil {
		inner.Abort()
		reject(rerr.code, rerr.message)
		return
	}
	if err := inner.EndItem(0); err != nil {
		inner.Abort()
		reject("io", "the staged archive could not be closed")
		return
	}
	if !inner.Finish() {
		res.Status = StatusFailed
		res.FailureCount++
		se.Failure(rel.String(), "the staged archive was not closed")
		s.finishResult(se, m.ID, res, "", "")
		return
	}
	// The staged file is now closed inside the stage. A late identity change
	// cannot be rolled back by the worker (the host cleans the whole stage),
	// but it still never yields a success receipt.
	if rerr := guard.verify(); rerr != nil {
		se.Failure(m.Source, "the source archive changed during the update")
		res.Status = StatusFailed
		res.FailureCount++
		s.finishResult(se, m.ID, res, "", "")
		return
	}
	if hasInputs {
		if rerr := verifyUpdateInputSnapshot(snapshot, inputs); rerr != nil {
			se.Failure(m.Source, "the update inputs changed during the update")
			res.Status = StatusFailed
			res.FailureCount++
			s.finishResult(se, m.ID, res, "", "")
			return
		}
	}
	fc, dc, xc := res.FileCount, res.FolderCount, res.FailureCount
	receipt := &updateReceiptMsg{
		Operation:          "updateToStage",
		StageIdentity:      m.StageIdentity,
		StagedArchive:      rel.String(),
		SourceSize:         fp.Size,
		SourceMTimeNano:    fp.MTimeNano,
		SourceHeaderSHA256: fp.HeaderSHA256,
		InputCount:         len(inputs),
		UpdateMode:         m.UpdateMode,
	}
	s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "ok", FileCount: &fc, FolderCount: &dc, FailureCount: &xc, UpdateReceipt: receipt})
}
