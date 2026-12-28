package main

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"mygozip/internal/resourcebudget"
	"mygozip/internal/safefs"
)

const (
	rebuildToStageFeature = "rebuildToStage"
	rawEntryDecodeFeature = "rawEntryDecode"

	rebuildSpoolPrefix  = "mygozip-rebuild-spool"
	rebuildPasswordKeep = "keep"
	rebuildPasswordNone = "none"
	rebuildPasswordSet  = "set"
)

// RebuildPlanItem is one planned output item. SourceIndex always refers to the
// old archive item whose payload and properties are reused; Path is the safe
// archive path in the new archive.
type RebuildPlanItem struct {
	SourceIndex uint32
	Path        string
	IsDir       bool
}

type RebuildPlan struct {
	OldItemCount uint32
	Items        []RebuildPlanItem
}

// RebuildOptions is the platform-neutral rebuild request after the worker has
// validated paths and built the plan from the old listing.
type RebuildOptions struct {
	SourcePath     string
	Format         string
	PasswordMode   string
	SourcePassword *string
	NewPassword    *string
	Plan           RebuildPlan
	Props          []Property
	OldSolid       bool
}

// RawEntryDecoder decodes selected old payloads to approved regular outputs.
type RawEntryDecoder interface {
	decodeRawEntries(sourcePath, format string, indices []uint32, bridge Bridge, output OutputBridge) (Result, error)
}

// StagedRebuilder writes a complete rebuilt archive through approved output
// callbacks, using the worker-owned spool for decoded old payloads.
type StagedRebuilder interface {
	rebuildToStage(archiveName string, opts RebuildOptions, bridge Bridge, spool *rebuildSpool, output OutputBridge) (Result, error)
}

func supportsRawEntryDecode() bool {
	_, ok := platformBackend.(RawEntryDecoder)
	return ok
}

func supportsRebuildToStage() bool {
	_, ok := platformBackend.(StagedRebuilder)
	return ok
}

// rebuildProtocolFeatures is appended in manifest.go only when the active
// platform backend really implements the operation. Existing
// advertisedProtocolFeatures() stays untouched for old feature tests.
func rebuildProtocolFeatures() []string {
	var features []string
	if supportsRawEntryDecode() {
		features = append(features, rawEntryDecodeFeature)
	}
	if supportsRebuildToStage() {
		features = append(features, rebuildToStageFeature)
	}
	return features
}

// RebuildToStage / DecodeRawEntries dispatch through the optional backend seams.
func RebuildToStage(archiveName string, opts RebuildOptions, bridge Bridge, spool *rebuildSpool, output OutputBridge) (Result, error) {
	be, ok := platformBackend.(StagedRebuilder)
	if !ok {
		return Result{}, &OpenError{Status: StatusUnsupported, Message: "this engine backend does not support staged rebuild"}
	}
	return be.rebuildToStage(archiveName, opts, bridge, spool, output)
}

func DecodeRawEntries(sourcePath, format string, indices []uint32, bridge Bridge, output OutputBridge) (Result, error) {
	be, ok := platformBackend.(RawEntryDecoder)
	if !ok {
		return Result{}, &OpenError{Status: StatusUnsupported, Message: "this engine backend does not support raw entry decoding"}
	}
	return be.decodeRawEntries(sourcePath, format, indices, bridge, output)
}

// rebuildBridge is the per-request Bridge for rebuild/raw decode. sourcePassword
// answers the engine's old-archive password request with the sourcePassword
// role; newPassword is passed explicitly to the output side and is never
// returned through this callback.
type rebuildBridge struct {
	se             *session
	sourcePassword *string
	newPassword    *string
	aborted        bool
	usedPassword   bool
}

func (b *rebuildBridge) Password() (string, bool) {
	b.usedPassword = true
	if b.sourcePassword != nil {
		return *b.sourcePassword, true
	}
	pw, ok := b.se.askPasswordRole("The old archive is encrypted. Provide its password to rebuild it.", updateSourcePasswordKind)
	if !ok {
		b.aborted = true
		return "", false
	}
	b.sourcePassword = &pw
	return pw, true
}

func (b *rebuildBridge) Progress(completed, total uint64, p string) bool {
	return b.se.Progress(completed, total, p)
}

func (b *rebuildBridge) Overwrite(existingPath string, existing FileStamp, incomingPath string, incoming FileStamp) OverwriteAnswer {
	b.se.overwriteConflict.Store(true)
	return OverwriteCancel
}

func (b *rebuildBridge) Failure(p, message string) { b.se.Failure(p, message) }

// rebuildSpool owns numeric-index regular spool files inside the inherited
// stage. Old payloads are decoded into these files in phase 1 and read back in
// phase 2; after the new archive is finished the worker unlinks every spool
// file and releases its ledger reservation. Spool files are never OS links and
// are never named after untrusted old archive paths.
type rebuildSpool struct {
	mu       sync.Mutex
	stage    *safefs.Stage
	ledger   *resourcebudget.Ledger
	entries  map[uint32]*rebuildSpoolEntry
	current  uint32
	active   bool
	reads    map[uint64]*safefs.StageReadFile
	nextRead uint64
	bytes    uint64
	failed   error
}

type rebuildSpoolEntry struct {
	index      uint32
	path       safefs.RelativePath
	file       *safefs.StageFile
	ledgerFile *resourcebudget.File
	done       bool
	removed    bool
}

func rebuildSpoolPath(index uint32) string {
	return fmt.Sprintf("%s-%d", rebuildSpoolPrefix, index)
}

var activeRebuildSpool atomic.Pointer[rebuildSpool]

func setActiveRebuildSpool(s *rebuildSpool) { activeRebuildSpool.Store(s) }
func loadRebuildSpool() *rebuildSpool       { return activeRebuildSpool.Load() }

func newRebuildSpool(stage *safefs.Stage, ledger *resourcebudget.Ledger) *rebuildSpool {
	return &rebuildSpool{stage: stage, ledger: ledger, entries: map[uint32]*rebuildSpoolEntry{}, reads: map[uint64]*safefs.StageReadFile{}}
}

func (s *rebuildSpool) fail(err error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failLocked(err)
}

func (s *rebuildSpool) failLocked(err error) error {
	if err == nil {
		err = errors.New("rebuild spool failed")
	}
	if s.failed == nil {
		s.failed = err
	}
	return err
}

func (s *rebuildSpool) sticky() error {
	if s.failed != nil {
		return s.failed
	}
	if s.ledger != nil {
		return s.ledger.Err()
	}
	return nil
}

// BeginItem implements OutputBridge for the spool extraction phase. Only
// regular-file spool entries are accepted; symlink payloads are ordinary file
// bytes (linkTarget must be empty).
func (s *rebuildSpool) BeginItem(index uint32, kind OutputKind, linkTarget string) error {
	s.mu.Lock()
	if err := s.sticky(); err != nil {
		s.mu.Unlock()
		return err
	}
	if s.active {
		s.mu.Unlock()
		return s.fail(fmt.Errorf("spool item %d started while item %d is still open", index, s.current))
	}
	if kind != OutputKindFile || linkTarget != "" {
		s.mu.Unlock()
		return s.fail(fmt.Errorf("spool item %d must be a regular file", index))
	}
	if _, exists := s.entries[index]; exists {
		s.mu.Unlock()
		return s.fail(fmt.Errorf("spool item %d was opened twice", index))
	}
	rel, err := safefs.ParseRelativePath(rebuildSpoolPath(index))
	if err != nil {
		s.mu.Unlock()
		return s.fail(err)
	}
	var lf *resourcebudget.File
	if s.ledger != nil {
		lf, err = s.ledger.Open(rel.String())
		if err != nil {
			s.mu.Unlock()
			return s.fail(err)
		}
	}
	// The stage open/write runs outside the spool lock; the Stage has its own
	// lock and no other goroutine touches this spool concurrently.
	s.mu.Unlock()
	f, oerr := s.stage.OpenWrite(rel)
	s.mu.Lock()
	defer s.mu.Unlock()
	if oerr != nil {
		if s.ledger != nil && lf != nil {
			s.ledger.Fail(oerr)
		}
		if s.failed == nil {
			s.failed = oerr
		}
		return oerr
	}
	s.entries[index] = &rebuildSpoolEntry{index: index, path: rel, file: f, ledgerFile: lf}
	s.current = index
	s.active = true
	return nil
}

func (s *rebuildSpool) WriteItem(data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sticky(); err != nil {
		return err
	}
	e := s.entries[s.current]
	if !s.active || e == nil || e.file == nil {
		return s.failLocked(errors.New("no spool file is open for writing"))
	}
	if e.ledgerFile != nil {
		if err := e.ledgerFile.Write(int64(len(data))); err != nil {
			return s.failLocked(err)
		}
	}
	n, err := e.file.Write(data)
	if err != nil {
		if s.ledger != nil {
			s.ledger.Fail(err)
		}
		return s.failLocked(err)
	}
	if n != len(data) {
		err := io.ErrShortWrite
		if s.ledger != nil {
			s.ledger.Fail(err)
		}
		return s.failLocked(err)
	}
	s.bytes += uint64(n)
	return nil
}

// EndItem marks the spool entry complete but keeps its write handle open so
// cleanup can unlink it after phase 2 and release the ledger reservation.
func (s *rebuildSpool) EndItem(index uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sticky(); err != nil {
		return err
	}
	if !s.active || s.current != index {
		return s.failLocked(fmt.Errorf("spool end_item %d does not match the open item", index))
	}
	e := s.entries[index]
	if e == nil || e.file == nil {
		return s.failLocked(fmt.Errorf("spool item %d has no file", index))
	}
	e.done = true
	s.active = false
	return nil
}

func (s *rebuildSpool) AbortItem(index uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active && s.current == index {
		s.abortCurrentLocked()
	}
}

func (s *rebuildSpool) abortCurrentLocked() {
	e := s.entries[s.current]
	s.active = false
	if e == nil || e.removed {
		return
	}
	e.removed = true
	if e.file != nil {
		if err := e.file.Abort(); err != nil {
			if s.failed == nil {
				s.failed = err
			}
			if s.ledger != nil {
				s.ledger.Fail(err)
			}
			return
		}
		e.file = nil
	}
	if e.ledgerFile != nil {
		if err := e.ledgerFile.Release(); err != nil {
			if s.failed == nil {
				s.failed = err
			}
		}
		e.ledgerFile = nil
	}
}

// Open/read/close are used by the update callback in platform backends.
func (s *rebuildSpool) openRead(index uint32) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sticky(); err != nil {
		return 0, err
	}
	e := s.entries[index]
	if e == nil || e.removed {
		return 0, s.failLocked(fmt.Errorf("spool payload %d is not available", index))
	}
	rf, err := s.stage.OpenRead(e.path)
	if err != nil {
		if s.failed == nil {
			s.failed = err
		}
		if s.ledger != nil {
			s.ledger.Fail(err)
		}
		return 0, err
	}
	s.nextRead++
	h := s.nextRead
	s.reads[h] = rf
	return h, nil
}

func (s *rebuildSpool) readHandle(h uint64, buf []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rf := s.reads[h]
	if rf == nil {
		return 0, s.failLocked(errors.New("spool read handle is not open"))
	}
	n, err := rf.Read(buf)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		return n, s.failLocked(err)
	}
	return n, nil
}

func (s *rebuildSpool) closeHandle(h uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rf := s.reads[h]; rf != nil {
		_ = rf.Close()
		delete(s.reads, h)
	}
}

// seekHandle moves an open spool read handle. whence uses 0=start, 1=current,
// 2=end (matching IInStream::Seek).
func (s *rebuildSpool) seekHandle(h uint64, offset int64, whence int) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sticky(); err != nil {
		return 0, err
	}
	rf := s.reads[h]
	if rf == nil {
		return 0, s.failLocked(errors.New("spool read handle is not open"))
	}
	if whence < 0 || whence > 2 {
		return 0, s.failLocked(fmt.Errorf("invalid spool seek origin %d", whence))
	}
	pos, err := rf.Seek(offset, whence)
	if err != nil {
		return 0, err
	}
	return pos, nil
}

func (s *rebuildSpool) Bytes() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bytes
}

func (s *rebuildSpool) Failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed != nil {
		return s.failed
	}
	if s.ledger != nil {
		return s.ledger.Err()
	}
	return nil
}

// Cleanup closes any read handles and unlinks every spool file that is still
// open, releasing its ledger reservation only after a successful unlink.
func (s *rebuildSpool) Cleanup() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var firstErr error
	for h, rf := range s.reads {
		if err := rf.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		delete(s.reads, h)
	}
	for _, e := range s.entries {
		if e.removed {
			continue
		}
		e.removed = true
		if e.file != nil {
			if err := e.file.Abort(); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				e.file = nil
				continue
			}
			e.file = nil
		}
		if e.ledgerFile != nil {
			if err := e.ledgerFile.Release(); err != nil {
				if firstErr == nil {
					firstErr = err
				}
			}
			e.ledgerFile = nil
		}
	}
	s.active = false
	return firstErr
}

// buildRebuildPlan validates delete/rename/copy operations against the old
// listing and returns the complete output item list. Old paths are untrusted:
// every surviving or copied path must be a safe relative archive path, no
// duplicate old names are merged, and final paths must be unique.
func buildRebuildPlan(oldItems []ArchiveItem, deletes []uint32, renames []updateRenameMsg, copies []rebuildCopyMsg) (RebuildPlan, *updateReject) {
	plan := RebuildPlan{OldItemCount: uint32(len(oldItems))}
	n := len(oldItems)
	deleted := make([]bool, n)
	for _, idx := range deletes {
		if int(idx) >= n {
			return plan, rejectUpdate("invalidRequest", "a delete index is out of range")
		}
		if deleted[idx] {
			return plan, rejectUpdate("invalidRequest", "a delete index is duplicated")
		}
		deleted[idx] = true
	}
	for i := 0; i < n; i++ {
		if !deleted[i] || !oldItems[i].IsDirectory {
			continue
		}
		for j := 0; j < n; j++ {
			if j != i && !deleted[j] && rebuildPathUnder(oldItems[j].Path, oldItems[i].Path) {
				deleted[j] = true
			}
		}
	}
	hasTarget := make([]bool, n)
	mainRename := make([]bool, n)
	target := make([]string, n)
	for _, rn := range renames {
		if int(rn.Index) >= n {
			return plan, rejectUpdate("invalidRequest", "a rename index is out of range")
		}
		if deleted[rn.Index] {
			return plan, rejectUpdate("invalidRequest", "a deleted archive item cannot be renamed")
		}
		if hasTarget[rn.Index] {
			return plan, rejectUpdate("invalidRequest", "a rename index is duplicated")
		}
		if !validUpdateArchivePath(rn.Path) {
			return plan, rejectUpdate("invalidRequest", "a rename target archive path is not safe")
		}
		target[rn.Index] = rn.Path
		hasTarget[rn.Index] = true
		mainRename[rn.Index] = true
	}
	for i := 0; i < n; i++ {
		if !mainRename[i] || !oldItems[i].IsDirectory {
			continue
		}
		for j := 0; j < n; j++ {
			if j == i || deleted[j] || !rebuildPathUnder(oldItems[j].Path, oldItems[i].Path) {
				continue
			}
			if hasTarget[j] {
				return plan, rejectUpdate("invalidRequest", "renaming a folder and one of its children together is ambiguous")
			}
			expanded := target[i] + oldItems[j].Path[len(oldItems[i].Path):]
			if !validUpdateArchivePath(expanded) {
				return plan, rejectUpdate("invalidRequest", "an expanded rename target has an unsafe archive path")
			}
			target[j] = expanded
			hasTarget[j] = true
		}
	}
	// Old items that remain and are not renamed must already have safe paths.
	for i := 0; i < n; i++ {
		if deleted[i] {
			continue
		}
		final := oldItems[i].Path
		if hasTarget[i] {
			final = target[i]
		}
		if !validUpdateArchivePath(final) {
			return plan, rejectUpdate("invalidRequest", "an old archive item has an unsafe path; delete or rename it before rebuilding")
		}
	}
	for i := 0; i < n; i++ {
		if deleted[i] {
			continue
		}
		p := oldItems[i].Path
		if hasTarget[i] {
			p = target[i]
		}
		plan.Items = append(plan.Items, RebuildPlanItem{SourceIndex: uint32(i), Path: p, IsDir: oldItems[i].IsDirectory})
	}
	for _, cp := range copies {
		if int(cp.SourceIndex) >= n {
			return plan, rejectUpdate("invalidRequest", "a copy source index is out of range")
		}
		if !validUpdateArchivePath(cp.Path) {
			return plan, rejectUpdate("invalidRequest", "a copy target archive path is not safe")
		}
		src := oldItems[cp.SourceIndex]
		if !src.IsDirectory {
			plan.Items = append(plan.Items, RebuildPlanItem{SourceIndex: cp.SourceIndex, Path: cp.Path, IsDir: false})
			continue
		}
		plan.Items = append(plan.Items, RebuildPlanItem{SourceIndex: cp.SourceIndex, Path: cp.Path, IsDir: true})
		for j := 0; j < n; j++ {
			if j == int(cp.SourceIndex) || !rebuildPathUnder(oldItems[j].Path, src.Path) {
				continue
			}
			expanded := cp.Path + oldItems[j].Path[len(src.Path):]
			if !validUpdateArchivePath(expanded) {
				return plan, rejectUpdate("invalidRequest", "an expanded copy target has an unsafe archive path")
			}
			plan.Items = append(plan.Items, RebuildPlanItem{SourceIndex: uint32(j), Path: expanded, IsDir: oldItems[j].IsDirectory})
		}
	}
	// Final names must be unique (case-insensitive) and no file may also be a
	// parent directory of another item.
	byName := make(map[string]bool, len(plan.Items))
	for _, it := range plan.Items {
		if !validUpdateArchivePath(it.Path) {
			return plan, rejectUpdate("invalidRequest", "a rebuild output path is unsafe")
		}
		key := strings.ToLower(it.Path)
		if _, dup := byName[key]; dup {
			return plan, rejectUpdate("invalidRequest", "the rebuild would create duplicate archive paths")
		}
		byName[key] = it.IsDir
	}
	for _, it := range plan.Items {
		parts := strings.Split(it.Path, "/")
		for k := 1; k < len(parts); k++ {
			parent := strings.ToLower(strings.Join(parts[:k], "/"))
			if isDir, ok := byName[parent]; ok && !isDir {
				return plan, rejectUpdate("invalidRequest", "a rebuild item conflicts with a file at the same path prefix")
			}
		}
	}
	return plan, nil
}

func rebuildPathUnder(p, prefix string) bool {
	return len(p) > len(prefix)+1 && p[len(prefix)] == '/' && strings.HasPrefix(p, prefix)
}

func (s *server) respondOpenError(se *session, id uint64, err error) {
	var oe *OpenError
	if errors.As(err, &oe) {
		s.respond(se, doneMsg{Type: "done", ID: id, Status: oe.Status.Name(), Message: oe.Message})
		return
	}
	s.respond(se, doneMsg{Type: "done", ID: id, Status: "failed", Message: err.Error()})
}

func rebuildFormatName(v string) (string, bool) {
	switch {
	case strings.EqualFold(v, "7z"):
		return "7z", true
	case strings.EqualFold(v, "zip"):
		return "zip", true
	}
	return "", false
}

func rebuildHasProp(props []propertyMsg, name string) bool {
	for _, p := range props {
		if strings.EqualFold(p.Name, name) {
			return true
		}
	}
	return false
}

func rebuildPropValue(props []propertyMsg, name string) (string, bool) {
	for _, p := range props {
		if strings.EqualFold(p.Name, name) {
			return p.Value, true
		}
	}
	return "", false
}

// rebuildCipherFor determines the effective ZIP cipher and adds the default
// AES256 property when a new/plain archive is encrypted or the old archive
// contained AES. Old ZipCrypto-only archives keep ZipCrypto unless the host
// explicitly sets em. It returns the receipt cipher name.
func rebuildCipherFor(format, passwordMode string, outputEncrypted, oldAnyEnc, oldZipAES bool, props []propertyMsg) ([]propertyMsg, string) {
	if !outputEncrypted {
		return props, "plain"
	}
	if format == "7z" {
		return props, "7zAES"
	}
	if em, ok := rebuildPropValue(props, "em"); ok {
		up := strings.ToUpper(em)
		if strings.Contains(up, "AES") {
			return props, "AES256"
		}
		if strings.Contains(up, "ZIPCRYPTO") {
			return props, "ZipCrypto"
		}
		return props, em
	}
	if oldZipAES || !oldAnyEnc {
		props = append(props, propertyMsg{Name: "em", Value: "AES256"})
		return props, "AES256"
	}
	return props, "ZipCrypto"
}

func (s *server) handleRebuildToStage(se *session, m *rebuildToStageMsg) {
	reject := func(code, message string) { s.reject(m.ID, code, message) }
	if !supportsRebuildToStage() {
		reject("unsupported", "staged rebuild is not available on this platform backend")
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
	if strings.HasPrefix(strings.ToLower(rel.String()), rebuildSpoolPrefix+"-") {
		reject("invalidRequest", "archive must not use the internal rebuild spool prefix")
		return
	}
	if m.Source == "" || !filepath.IsAbs(m.Source) {
		reject("invalidRequest", "source must be an absolute path")
		return
	}
	format, ok := rebuildFormatName(m.Format)
	if !ok {
		reject("invalidRequest", "format must be 7z or zip")
		return
	}
	mode := m.PasswordMode
	if mode == "" {
		mode = rebuildPasswordKeep
	}
	if mode != rebuildPasswordKeep && mode != rebuildPasswordNone && mode != rebuildPasswordSet {
		reject("invalidRequest", "passwordMode must be keep, none or set")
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
	if len(m.DeleteIndices) > updateMaxOps || len(m.Renames) > updateMaxOps || len(m.Copies) > updateMaxOps {
		reject("invalidRequest", "too many rebuild operations")
		return
	}
	for _, p := range m.Properties {
		if p.Name == "" {
			reject("invalidRequest", "property name is required")
			return
		}
	}
	if len(m.Properties) > 64 {
		reject("invalidRequest", "too many rebuild properties")
		return
	}
	ledger, lerr := newStageLedger(m.Limits)
	if lerr != nil {
		reject("invalidRequest", "stage byte limits are invalid")
		return
	}
	guard, rerr := openUpdateSource(m.Source, fp)
	if rerr != nil {
		reject(rerr.code, rerr.message)
		return
	}
	defer guard.Close()
	bridge := &rebuildBridge{se: se}
	if m.NeedsSourcePassword {
		pw, ok := se.askPasswordRole("The old archive is encrypted. Provide its password to rebuild it.", updateSourcePasswordKind)
		if !ok {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
			return
		}
		bridge.sourcePassword = &pw
	}
	if se.cancelled() {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	info, ierr := platformBackend.inspect(m.Source, bridge)
	if ierr != nil {
		if bridge.aborted {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
			return
		}
		s.respondOpenError(se, m.ID, ierr)
		return
	}
	if !strings.EqualFold(info.Format, format) {
		reject("unsupported", "the source archive format does not match the requested format")
		return
	}
	if len(info.Items) != int(info.ItemCount) {
		reject("invalidRequest", "the old archive listing is incomplete")
		return
	}
	oldAnyEnc, anyPlain, oldZipAES := false, false, false
	for _, it := range info.Items {
		if it.IsDirectory {
			continue
		}
		if it.IsEncrypted {
			oldAnyEnc = true
			if format == "zip" && strings.Contains(strings.ToUpper(it.Method), "AES") {
				oldZipAES = true
			}
		} else if !(format == "7z" && it.HasSize && it.Size == 0) {
			// 7z never encrypts zero-length entries (there is no stream), so an
			// empty plain 7z item is representation, not a mixed encryption bit.
			anyPlain = true
		}
	}
	oldEncrypted := oldAnyEnc || bridge.usedPassword
	if mode == rebuildPasswordKeep && oldAnyEnc && anyPlain {
		reject("unsupported", "preserving per-item encryption bits in a rebuilt archive is not supported; use password mode none or set to make encryption uniform")
		return
	}
	if oldEncrypted && bridge.sourcePassword == nil {
		pw, ok := se.askPasswordRole("The old archive is encrypted. Provide its password to rebuild it.", updateSourcePasswordKind)
		if !ok {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
			return
		}
		bridge.sourcePassword = &pw
	}
	plan, perr := buildRebuildPlan(info.Items, m.DeleteIndices, m.Renames, m.Copies)
	if perr != nil {
		reject(perr.code, perr.message)
		return
	}
	var newPassword *string
	if mode == rebuildPasswordSet {
		pw, ok := se.askPasswordRole("Provide the password for the new archive.", updateNewPasswordKind)
		if !ok {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
			return
		}
		if pw == "" {
			reject("invalidRequest", "a new password is required to encrypt the rebuilt archive")
			return
		}
		newPassword = &pw
	}
	props := make([]propertyMsg, len(m.Properties))
	copy(props, m.Properties)
	hasPayload := false
	for _, it := range plan.Items {
		if !it.IsDir {
			hasPayload = true
			break
		}
	}
	// A zero-item ZIP (or a plain 7z output with only directories) has no
	// encrypted payload; do not claim a cipher that is not actually present.
	// A header-encrypted old 7z keeps its encrypted header in keep/set mode.
	headerEncryptedOut := format == "7z" && bridge.usedPassword && mode != rebuildPasswordNone
	outputEncrypted := (hasPayload && (mode == rebuildPasswordSet || (mode == rebuildPasswordKeep && oldEncrypted))) || headerEncryptedOut
	props, cipher := rebuildCipherFor(format, mode, outputEncrypted, oldAnyEnc, oldZipAES, props)
	if rerr := guard.verify(); rerr != nil {
		reject(rerr.code, rerr.message)
		return
	}
	if se.cancelled() {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	stage, serr := openInheritedStage(m.StageFD, m.StageIdentity)
	if serr != nil {
		reject("stageUnavailable", serr.Error())
		return
	}
	defer stage.Close()
	inner := newStageArchiveOutput(stage, rel, ledger)
	guardOut := &updateGuardOutput{inner: inner}
	guardOut.check = func() error {
		if r := guard.verify(); r != nil {
			return r
		}
		return nil
	}
	spool := newRebuildSpool(stage, ledger)
	allProps := make([]Property, len(props))
	for i, p := range props {
		allProps[i] = Property{Name: p.Name, Value: p.Value}
	}
	opts := RebuildOptions{
		SourcePath:     m.Source,
		Format:         format,
		PasswordMode:   mode,
		SourcePassword: bridge.sourcePassword,
		NewPassword:    newPassword,
		Plan:           plan,
		Props:          allProps,
		OldSolid:       info.IsSolid,
	}
	res, oerr := RebuildToStage(rel.String(), opts, bridge, spool, guardOut)
	spoolBytes := spool.Bytes()
	cleanupErr := spool.Cleanup()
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
	if e := spool.Failure(); e != nil {
		inner.Abort()
		if code, msg := outputFailureCode(e); code != "" {
			reject(code, msg)
			return
		}
		reject("io", "the rebuild spool failed")
		return
	}
	if cleanupErr != nil {
		inner.Abort()
		reject("io", "the rebuild spool could not be cleaned up")
		return
	}
	if oerr != nil {
		inner.Abort()
		if bridge.aborted {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
			return
		}
		s.respondOpenError(se, m.ID, oerr)
		return
	}
	if res.Status != StatusOK {
		inner.Abort()
		if bridge.aborted {
			res.Status = StatusCancelled
		}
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
	// Late source change after the archive was closed cannot be rolled back by
	// the worker; the host cleans the stage. No success receipt is produced.
	if rerr := guard.verify(); rerr != nil {
		se.Failure(m.Source, "the source archive changed during the rebuild")
		res.Status = StatusFailed
		res.FailureCount++
		s.finishResult(se, m.ID, res, "", "")
		return
	}
	fc, dc, xc := res.FileCount, res.FolderCount, res.FailureCount
	receipt := &rebuildReceiptMsg{
		Operation:          "rebuildToStage",
		StageIdentity:      m.StageIdentity,
		StagedArchive:      rel.String(),
		SourceSize:         fp.Size,
		SourceMTimeNano:    fp.MTimeNano,
		SourceHeaderSHA256: fp.HeaderSHA256,
		OutputItemCount:    uint32(len(plan.Items)),
		CopyCount:          uint32(len(m.Copies)),
		PasswordMode:       mode,
		Cipher:             cipher,
		SpoolBytes:         spoolBytes,
	}
	s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "ok", FileCount: &fc, FolderCount: &dc, FailureCount: &xc, RebuildReceipt: receipt})
}
