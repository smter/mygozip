// Package command defines the unified MyGoZip command catalog: stable ASCII
// command IDs for every menu, context action, follow-up and shell target in the
// architecture appendix, and availability resolution from live capabilities,
// selection, configuration and verified stage gates.
package command

import (
	"errors"
	"fmt"

	"mygozip/internal/archive"
)

// ID is a stable, ASCII, non-localizable command identifier.
type ID string

// Stable command IDs, aligned with architecture appendix A and UI §5.5/§5.8.
const (
	IDArchiveOpen              ID = "archive.open"
	IDArchiveOpenWith          ID = "archive.openWith"
	IDArchiveTest              ID = "archive.test"
	IDArchiveExtract           ID = "archive.extract"
	IDArchiveExtractHere       ID = "archive.extract.here"
	IDArchiveExtractSmart      ID = "archive.extract.smart"
	IDArchiveExtractTo         ID = "archive.extract.to"
	IDArchiveCreate            ID = "archive.create"
	IDArchiveCreate7z          ID = "archive.create.7z"
	IDArchiveCreateZip         ID = "archive.create.zip"
	IDArchiveCreateAndShare    ID = "archive.create.andShare"
	IDArchiveCreate7zAndShare  ID = "archive.create.7z.andShare"
	IDArchiveCreateZipAndShare ID = "archive.create.zip.andShare"
	IDArchiveHashCRC32         ID = "archive.hash.crc32"
	IDArchiveHashCRC64         ID = "archive.hash.crc64"
	IDArchiveHashSHA1          ID = "archive.hash.sha1"
	IDArchiveHashSHA256        ID = "archive.hash.sha256"
	IDArchiveHashAll           ID = "archive.hash.all"
	IDArchiveHashSHA256ToFile  ID = "archive.hash.sha256ToFile"
	IDArchiveTestChecksum      ID = "archive.test.checksum"
	IDArchiveInfo              ID = "archive.info"
	IDArchiveModifyAdd         ID = "archive.modify.add"
	IDArchiveModifyDelete      ID = "archive.modify.delete"
	IDArchiveModifyRename      ID = "archive.modify.rename"
	IDArchiveModifyCopy        ID = "archive.modify.copy"
	IDArchiveModifyMove        ID = "archive.modify.move"
	IDArchiveModifyComment     ID = "archive.modify.comment"

	IDFileOpen                 ID = "file.open"
	IDFileOpenInside           ID = "file.openInside"
	IDFileOpenOutside          ID = "file.openOutside"
	IDFileView                 ID = "file.view"
	IDFileEdit                 ID = "file.edit"
	IDFileRename               ID = "file.rename"
	IDFileCopyTo               ID = "file.copyTo"
	IDFileMoveTo               ID = "file.moveTo"
	IDFileDelete               ID = "file.delete"
	IDFileDeletePermanent      ID = "file.deletePermanent"
	IDFileSplit                ID = "file.split"
	IDFileCombine              ID = "file.combine"
	IDFileProperties           ID = "file.properties"
	IDFileComment              ID = "file.comment"
	IDFileDiff                 ID = "file.diff"
	IDFileCreateFolder         ID = "file.createFolder"
	IDFileCreateFile           ID = "file.createFile"
	IDFileLink                 ID = "file.link"
	IDFileAlternateStreams     ID = "file.alternateStreams"
	IDFileVersionControlEdit   ID = "file.versionControl.edit"
	IDFileVersionControlCommit ID = "file.versionControl.commit"
	IDFileVersionControlRevert ID = "file.versionControl.revert"
	IDFileVersionControlDiff   ID = "file.versionControl.diff"

	IDAppSettings          ID = "app.settings"
	IDAppAbout             ID = "app.about"
	IDAppExit              ID = "app.exit"
	IDAppExportDiagnostics ID = "app.exportDiagnostics"
	IDAppCheckForUpdates   ID = "app.checkForUpdates"
	IDAppBenchmark         ID = "app.benchmark"
	IDHelpFeatures         ID = "help.features"

	IDTaskCancel        ID = "task.cancel"
	IDTaskCancelAll     ID = "task.cancelAll"
	IDTaskRevealOutput  ID = "task.revealOutput"
	IDTaskClearFinished ID = "task.clearFinished"

	IDSharePresent ID = "share.present"

	IDBookmarkAddCurrent ID = "bookmark.addCurrent"
	IDBookmarkOpen       ID = "bookmark.open"

	IDEditSelectAll     ID = "edit.selectAll"
	IDEditDeselectAll   ID = "edit.deselectAll"
	IDEditInvert        ID = "edit.invert"
	IDEditSelectPattern ID = "edit.selectPattern"
	IDEditSelectByType  ID = "edit.selectByType"

	IDViewFlat        ID = "view.flat"
	IDViewDualPane    ID = "view.dualPane"
	IDViewSort        ID = "view.sort"
	IDViewRefresh     ID = "view.refresh"
	IDViewMode        ID = "view.mode"
	IDViewAutoRefresh ID = "view.autoRefresh"

	IDGoBack     ID = "go.back"
	IDGoForward  ID = "go.forward"
	IDGoUp       ID = "go.up"
	IDGoHistory  ID = "go.history"
	IDGoOpenRoot ID = "go.openRoot"
)

// Owner is the module responsible for carrying out a command.
type Owner string

const (
	OwnerArchiveEngine  Owner = "archive-engine"
	OwnerFileOperations Owner = "file-operations"
	OwnerApp            Owner = "app"
	OwnerPlatform       Owner = "platform"
	OwnerUI             Owner = "ui"
	OwnerTaskService    Owner = "task-service"
)

// Kind groups command entries by their domain.
type Kind string

const (
	KindArchive  Kind = "archive"
	KindFile     Kind = "file"
	KindApp      Kind = "app"
	KindTask     Kind = "task"
	KindUI       Kind = "ui"
	KindFollowUp Kind = "followUp"
)

// Reason is a machine-readable availability reason code. The values are the
// architecture's fixed set; no new code is invented for configuration gaps.
type Reason string

const (
	ReasonSelection            Reason = "selection"
	ReasonNoArchive            Reason = "noArchive"
	ReasonReadOnlyFormat       Reason = "readOnlyFormat"
	ReasonCodecNotPorted       Reason = "codecNotPorted"
	ReasonPlatform             Reason = "platform"
	ReasonStageDeferred        Reason = "stageDeferred"
	ReasonWrapperUnverified    Reason = "wrapperUnverified"
	ReasonShareUnavailable     Reason = "shareUnavailable"
	ReasonEngineUnavailable    Reason = "engineUnavailable"
	ReasonSFXUnverified        Reason = "sfxUnverified"
	ReasonComboUnsupported     Reason = "comboUnsupported"
	ReasonBenchmarkUnavailable Reason = "benchmarkUnavailable"
)

// FollowUpKind names a post-run action. share.present is the only replacement
// for the three original email commands; there is no email/MAPI/SMTP kind.
type FollowUpKind string

const (
	FollowUpSharePresent FollowUpKind = "share.present"
	FollowUpReveal       FollowUpKind = "reveal"
	FollowUpOpenFolder   FollowUpKind = "openFolder"
)

// FollowUp is a post-run action. For share.present the task service must fill
// Files with every successful artifact only after a fully successful run
// (AllArtifactsOnFullSuccess); failed or cancelled outputs never enter Files.
// A multi-part archive shares the complete successful volume set in one call.
type FollowUp struct {
	Kind                      FollowUpKind
	Optional                  bool
	Files                     []string
	AllArtifactsOnFullSuccess bool
}

// NewShareFollowUp builds a share.present follow-up carrying the complete list
// of successful artifacts. Callers pass only successful outputs; the function
// copies the slice and never adds an email channel.
func NewShareFollowUp(files []string) FollowUp {
	return FollowUp{Kind: FollowUpSharePresent, Files: append([]string(nil), files...), AllArtifactsOnFullSuccess: true}
}

// WithFiles returns a copy carrying files. For share.present the caller must
// pass the complete successful artifact list.
func (f FollowUp) WithFiles(files []string) FollowUp {
	f.Files = append([]string(nil), files...)
	return f
}

// Location says whether the active panel is a filesystem folder or inside an
// archive.
type Location string

const (
	LocationNone    Location = ""
	LocationFS      Location = "fs"
	LocationArchive Location = "archive"
)

// Selection describes the current panel context and selected items. Archive
// internal commands only treat LocationArchive as an open archive; filesystem
// commands only treat LocationFS as a filesystem folder.
type Selection struct {
	Location      Location
	Count         int
	AllFiles      bool           // every selected item is a regular file
	AllArchives   bool           // every selected item is an archive file
	ArchiveFormat archive.Format // format of the open archive or the single selected archive
	// SingleFile* describe the selected item when Count == 1 on the filesystem;
	// they carry the original version-control / split preconditions.
	SingleFileExists    bool
	SingleFileSize      int64
	SingleFileIsDir     bool
	SingleFileIsArchive bool
}

// Options carries invocation-independent state the catalog cannot derive.
type Options struct {
	HasVolumes                bool // the create selection is intended to split into volumes
	HasSFX                    bool // the create selection is intended to produce an SFX
	HasActiveTask             bool
	HasFinishedTask           bool
	BenchmarkSupported        bool // live engine advertised the benchmark feature (gate is checked separately)
	BookmarkSlotFilled        bool // for bookmark.open with a slot
	AlternateStreamsSupported bool
	WatchUnsupported          bool // platform cannot watch filesystem changes
	ListCount                 int  // items in the active panel list
	CanGoBack                 bool
	CanGoForward              bool
	CanGoUp                   bool
	CanGoToRoot               bool
	HasHistory                bool
}

// Config carries externally configured tools and update state reported by the
// platform integration; the UI never probes the registry itself.
type Config struct {
	ViewerConfigured         bool
	EditorConfigured         bool
	DiffConfigured           bool
	VersionControlConfigured bool // external 7vc program configured
	UpdatesEnabled           bool
	UpdatesSupported         bool
}

// Params holds command-specific arguments. Unknown or malformed arguments are
// rejected with ErrInvalidParams; empty values select documented defaults.
type Params struct {
	Slot          int    // bookmark slot 0..9
	BookmarkPath  string // bookmark.open explicit path alternative to a slot
	OpenType      string // legacy open type ("", "*", "#", "#:e", "7z", "zip", "cab", "rar")
	Pattern       string // edit.selectPattern wildcard
	SelectMode    string // select or deselect
	Type          string // edit.selectByType group key
	SortField     string // name, type, date, size or none
	SortDirection string // asc or desc
	ViewMode      string // details, list, largeIcons or smallIcons
	UpdateMode    archive.UpdateMode
	HashAlgorithm archive.HashAlgorithm
}

// Context is everything Resolve may read: platform, live capability snapshot,
// verified gates, current selection, command params, options and config.
type Context struct {
	Platform     archive.Platform
	Gates        archive.StageGates
	Capabilities *archive.Capabilities
	Selection    Selection
	Params       Params
	Options      Options
	Config       Config
}

// Availability is the resolved availability. Available is true only when Reason
// is empty. Stage names the blocking stage when unavailable, or the target
// stage when available.
type Availability struct {
	Available bool
	Reason    Reason
	Stage     archive.Stage
}

// Entry is the static catalog record for one command. Gates lists the verified
// gates the command requires; FollowUps are post-run actions; Menu is false for
// follow-up-only entries such as share.present.
type Entry struct {
	ID        ID
	Kind      Kind
	Owner     Owner
	Stage     archive.Stage
	Gates     []archive.Gate
	FollowUps []FollowUp
	Menu      bool
	Note      string
}

// Invocation is the resolved command: presence, availability, archive request
// template (when the model can express the intent), normalized params and
// follow-ups. Absent means the entry is conditional and its condition is not
// met, so the UI hides it; Present with Available=false is shown disabled.
type Invocation struct {
	ID           ID
	Kind         Kind
	Present      bool
	Availability Availability
	Operation    archive.Operation
	Request      *archive.Request
	Params       Params
	FollowUps    []FollowUp
}

var (
	// ErrUnknownCommand is returned for an ID that is not in the registry.
	ErrUnknownCommand = errors.New("command: unknown command")
	// ErrInvalidParams is returned for malformed command arguments.
	ErrInvalidParams = errors.New("command: invalid parameters")
)

// Registry is the immutable command catalog.
type Registry struct {
	entries []Entry
	byID    map[ID]Entry
}

// DefaultRegistry returns the shared command registry.
func DefaultRegistry() *Registry { return defaultRegistry }

var defaultRegistry = newRegistry()

func newRegistry() *Registry {
	r := &Registry{entries: append([]Entry(nil), commandTable...), byID: make(map[ID]Entry, len(commandTable))}
	for _, entry := range r.entries {
		r.byID[entry.ID] = entry
	}
	return r
}

// Entries returns a copy of all static entries in table order.
func (r *Registry) Entries() []Entry {
	out := make([]Entry, len(r.entries))
	for i, entry := range r.entries {
		out[i] = cloneEntry(entry)
	}
	return out
}

// Entry returns one static entry.
func (r *Registry) Entry(id ID) (Entry, bool) {
	entry, ok := r.byID[id]
	if !ok {
		return Entry{}, false
	}
	return cloneEntry(entry), true
}

// Resolve resolves id for the given context. Unknown IDs and malformed
// arguments return errors; selection, configuration, engine and stage
// conditions return an Invocation with Present/Availability set.
func (r *Registry) Resolve(id ID, ctx Context) (Invocation, error) {
	entry, ok := r.byID[id]
	if !ok {
		return Invocation{}, fmt.Errorf("%w: %q", ErrUnknownCommand, id)
	}
	params, err := normalizeParams(id, ctx.Params)
	if err != nil {
		return Invocation{}, err
	}
	inv := Invocation{ID: id, Kind: entry.Kind, Present: true, Params: params, FollowUps: cloneFollowUps(entry.FollowUps)}
	inv.Request, inv.Operation = requestFor(id, params)
	resolveAvailability(&inv, entry, ctx)
	return inv, nil
}

func cloneEntry(entry Entry) Entry {
	copyEntry := entry
	copyEntry.Gates = append([]archive.Gate(nil), entry.Gates...)
	copyEntry.FollowUps = cloneFollowUps(entry.FollowUps)
	return copyEntry
}

func cloneFollowUps(in []FollowUp) []FollowUp {
	if len(in) == 0 {
		return nil
	}
	out := make([]FollowUp, len(in))
	for i, followUp := range in {
		out[i] = followUp
		out[i].Files = append([]string(nil), followUp.Files...)
	}
	return out
}

func normalizeParams(id ID, p Params) (Params, error) {
	switch id {
	case IDBookmarkAddCurrent, IDBookmarkOpen:
		if p.Slot < 0 || p.Slot > 9 {
			return p, fmt.Errorf("%w: bookmark slot must be 0..9", ErrInvalidParams)
		}
	case IDArchiveOpenWith:
		if _, ok := findOpenType(p.OpenType); !ok {
			return p, fmt.Errorf("%w: unknown open type %q", ErrInvalidParams, p.OpenType)
		}
	case IDFileOpenInside:
		switch p.OpenType {
		case "", "*", "#":
		default:
			return p, fmt.Errorf("%w: openInside type must be empty, * or #", ErrInvalidParams)
		}
	case IDEditSelectPattern:
		if p.Pattern == "" {
			return p, fmt.Errorf("%w: select pattern is empty", ErrInvalidParams)
		}
		p.SelectMode = defaultString(p.SelectMode, "select")
		if p.SelectMode != "select" && p.SelectMode != "deselect" {
			return p, fmt.Errorf("%w: select mode must be select or deselect", ErrInvalidParams)
		}
	case IDEditSelectByType:
		p.SelectMode = defaultString(p.SelectMode, "select")
		if p.SelectMode != "select" && p.SelectMode != "deselect" {
			return p, fmt.Errorf("%w: select mode must be select or deselect", ErrInvalidParams)
		}
	case IDViewSort:
		p.SortField = defaultString(p.SortField, "name")
		p.SortDirection = defaultString(p.SortDirection, "asc")
		switch p.SortField {
		case "name", "type", "date", "size", "none":
		default:
			return p, fmt.Errorf("%w: sort field %q is not supported", ErrInvalidParams, p.SortField)
		}
		if p.SortDirection != "asc" && p.SortDirection != "desc" {
			return p, fmt.Errorf("%w: sort direction must be asc or desc", ErrInvalidParams)
		}
	case IDViewMode:
		p.ViewMode = defaultString(p.ViewMode, "details")
		switch p.ViewMode {
		case "details", "list", "largeIcons", "smallIcons":
		default:
			return p, fmt.Errorf("%w: view mode %q is not supported", ErrInvalidParams, p.ViewMode)
		}
	case IDArchiveModifyAdd:
		if p.UpdateMode == "" {
			p.UpdateMode = archive.UpdateAddAndReplace
		}
		if !isUpdateMode(p.UpdateMode) {
			return p, fmt.Errorf("%w: unknown update mode %q", ErrInvalidParams, p.UpdateMode)
		}
	case IDArchiveHashCRC32, IDArchiveHashCRC64, IDArchiveHashSHA1, IDArchiveHashSHA256, IDArchiveHashAll, IDArchiveHashSHA256ToFile, IDArchiveTestChecksum:
		algorithm, _ := hashAlgorithmFor(id)
		p.HashAlgorithm = algorithm
	}
	return p, nil
}

func defaultString(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func isUpdateMode(mode archive.UpdateMode) bool {
	for _, candidate := range archive.UpdateModes() {
		if candidate == mode {
			return true
		}
	}
	return false
}

func hashAlgorithmFor(id ID) (archive.HashAlgorithm, bool) {
	switch id {
	case IDArchiveHashCRC32:
		return archive.HashCRC32, true
	case IDArchiveHashCRC64:
		return archive.HashCRC64, true
	case IDArchiveHashSHA1:
		return archive.HashSHA1, true
	case IDArchiveHashSHA256:
		return archive.HashSHA256, true
	case IDArchiveHashAll:
		return archive.HashAll, true
	case IDArchiveHashSHA256ToFile:
		return archive.HashSHA256ToFile, true
	case IDArchiveTestChecksum:
		return archive.HashChecksumTest, true
	}
	return "", false
}

func hashCommandSpec(id ID) (archive.HashSpec, bool) {
	algorithm, ok := hashAlgorithmFor(id)
	if !ok {
		return archive.HashSpec{}, false
	}
	return archive.DefaultCatalog().HashSpec(algorithm)
}

func findOpenType(value string) (archive.OpenType, bool) {
	for _, openType := range archive.OpenTypes() {
		if openType.Value == value {
			return openType, true
		}
	}
	return archive.OpenType{}, false
}

func requestFor(id ID, params Params) (*archive.Request, archive.Operation) {
	if isHashCommand(id) {
		spec, ok := hashCommandSpec(id)
		if !ok {
			return nil, ""
		}
		h := &archive.HashOptions{Mode: spec.Mode}
		switch spec.Mode {
		case archive.HashModeDigest:
			if spec.All {
				h.Algorithms = []archive.HashName{archive.HashAllName}
			} else {
				h.Algorithms = append([]archive.HashName(nil), spec.Algorithms...)
			}
			h.Recursive = true
		case archive.HashModeChecksumFile:
			h.Algorithms = append([]archive.HashName(nil), spec.Algorithms...)
		case archive.HashModeVerifyChecksum:
		}
		return &archive.Request{Operation: archive.OperationHash, Hash: h}, archive.OperationHash
	}
	switch id {
	case IDArchiveOpenWith:
		openType, ok := findOpenType(params.OpenType)
		if !ok || openType.Format == "" {
			return nil, ""
		}
		return &archive.Request{FormatHint: openType.Format}, ""
	case IDArchiveTest:
		return &archive.Request{Operation: archive.OperationTest}, archive.OperationTest
	case IDArchiveExtract:
		return &archive.Request{Operation: archive.OperationExtract, Layout: archive.ExtractSmart}, archive.OperationExtract
	case IDArchiveExtractHere:
		return &archive.Request{Operation: archive.OperationExtract, Layout: archive.ExtractHere}, archive.OperationExtract
	case IDArchiveExtractSmart:
		return &archive.Request{Operation: archive.OperationExtract, Layout: archive.ExtractSmart}, archive.OperationExtract
	case IDArchiveExtractTo:
		return &archive.Request{Operation: archive.OperationExtract, Layout: archive.ExtractTo}, archive.OperationExtract
	case IDArchiveCreate:
		return &archive.Request{Operation: archive.OperationCreate}, archive.OperationCreate
	case IDArchiveCreate7z, IDArchiveCreate7zAndShare:
		return &archive.Request{Operation: archive.OperationCreate, Format: archive.Format7z}, archive.OperationCreate
	case IDArchiveCreateZip, IDArchiveCreateZipAndShare:
		return &archive.Request{Operation: archive.OperationCreate, Format: archive.FormatZip}, archive.OperationCreate
	case IDArchiveCreateAndShare:
		return &archive.Request{Operation: archive.OperationCreate}, archive.OperationCreate
	case IDArchiveModifyAdd:
		return &archive.Request{Operation: archive.OperationModify, Update: &archive.UpdateRequest{Mode: params.UpdateMode}}, archive.OperationModify
	case IDArchiveModifyDelete, IDArchiveModifyRename, IDArchiveModifyCopy, IDArchiveModifyMove, IDArchiveModifyComment:
		return &archive.Request{Operation: archive.OperationModify}, archive.OperationModify
	}
	return nil, ""
}

func availableInv(inv *Invocation, stage archive.Stage) {
	inv.Availability = Availability{Available: true, Stage: stage}
}

func unavailableInv(inv *Invocation, reason Reason, stage archive.Stage) {
	inv.Availability = Availability{Available: false, Reason: reason, Stage: stage}
}

func reasonForGate(gate archive.Gate) Reason {
	switch gate {
	case archive.GateShare, archive.GateSplitShare, archive.GateSFXShare:
		return ReasonWrapperUnverified
	case archive.GateSFX:
		return ReasonSFXUnverified
	case archive.GateBenchmark:
		return ReasonBenchmarkUnavailable
	}
	return ReasonStageDeferred
}

func gatesReady(inv *Invocation, entry Entry, ctx Context) bool {
	for _, gate := range entry.Gates {
		if !ctx.Gates.Verified(gate) {
			unavailableInv(inv, reasonForGate(gate), gate.Stage())
			return false
		}
	}
	return true
}

func engineReady(inv *Invocation, entry Entry, ctx Context) bool {
	if ctx.Capabilities == nil {
		unavailableInv(inv, ReasonEngineUnavailable, entry.Stage)
		return false
	}
	return true
}

func archiveContext(sel Selection) (archive.Format, Reason) {
	switch sel.Location {
	case LocationArchive:
		if sel.ArchiveFormat == "" {
			return "", ReasonNoArchive
		}
		return sel.ArchiveFormat, ""
	case LocationFS:
		if sel.Count == 0 || !sel.AllArchives {
			return "", ReasonNoArchive
		}
		return sel.ArchiveFormat, ""
	default:
		return "", ReasonNoArchive
	}
}

func archiveModifyContext(sel Selection) (archive.Format, Reason) {
	switch sel.Location {
	case LocationArchive:
		if sel.ArchiveFormat == "" {
			return "", ReasonNoArchive
		}
		return sel.ArchiveFormat, ""
	case LocationFS:
		return "", ReasonSelection
	default:
		return "", ReasonNoArchive
	}
}

func readableInCaps(caps *archive.Capabilities, format archive.Format) bool {
	if format == "" {
		return true // batch with different formats: each archive is checked by Plan
	}
	fc, ok := caps.Format(format)
	return ok && fc.Read
}

func writableInCaps(caps *archive.Capabilities, format archive.Format) bool {
	if format == "" {
		return false
	}
	fc, ok := caps.Format(format)
	return ok && fc.Write
}

func anyWritable(caps *archive.Capabilities) bool {
	for _, fc := range caps.Formats {
		if fc.Write {
			return true
		}
	}
	return false
}

func anyReadable(caps *archive.Capabilities) bool {
	for _, fc := range caps.Formats {
		if fc.Read {
			return true
		}
	}
	return false
}

func readOnlyFormat(format archive.Format) bool {
	profile, ok := archive.DefaultCatalog().FormatProfile(format)
	if !ok {
		return true // runtime-only handlers are read-only
	}
	return !profile.Writable
}

func sharePlatform(platform archive.Platform) bool {
	return platform == archive.PlatformWindows || platform == archive.PlatformMacOS
}

func versionControlEligible(ctx Context) bool {
	if !ctx.Config.VersionControlConfigured || !ctx.Config.DiffConfigured {
		return false
	}
	sel := ctx.Selection
	if sel.Location != LocationFS || sel.Count != 1 || !sel.AllFiles {
		return false
	}
	if !sel.SingleFileExists || sel.SingleFileIsDir || sel.SingleFileIsArchive {
		return false
	}
	return sel.SingleFileSize >= 0 && sel.SingleFileSize < 2<<30
}

func isFileFamily(id ID) bool {
	switch id {
	case IDFileOpen, IDFileOpenInside, IDFileOpenOutside, IDFileView, IDFileEdit, IDFileRename,
		IDFileCopyTo, IDFileMoveTo, IDFileDelete, IDFileDeletePermanent, IDFileSplit, IDFileCombine,
		IDFileProperties, IDFileComment, IDFileDiff, IDFileCreateFolder, IDFileCreateFile, IDFileLink,
		IDFileAlternateStreams:
		return true
	}
	return false
}

func isVersionControl(id ID) bool {
	switch id {
	case IDFileVersionControlEdit, IDFileVersionControlCommit, IDFileVersionControlRevert, IDFileVersionControlDiff:
		return true
	}
	return false
}

func isExtractCommand(id ID) bool {
	switch id {
	case IDArchiveExtract, IDArchiveExtractHere, IDArchiveExtractSmart, IDArchiveExtractTo:
		return true
	}
	return false
}

func isCreateCommand(id ID) bool {
	switch id {
	case IDArchiveCreate, IDArchiveCreate7z, IDArchiveCreateZip, IDArchiveCreateAndShare, IDArchiveCreate7zAndShare, IDArchiveCreateZipAndShare:
		return true
	}
	return false
}

func isModifyCommand(id ID) bool {
	switch id {
	case IDArchiveModifyAdd, IDArchiveModifyDelete, IDArchiveModifyRename, IDArchiveModifyCopy, IDArchiveModifyMove, IDArchiveModifyComment:
		return true
	}
	return false
}

func isHashCommand(id ID) bool {
	_, ok := hashAlgorithmFor(id)
	return ok
}

func isAndShare(id ID) bool {
	switch id {
	case IDArchiveCreateAndShare, IDArchiveCreate7zAndShare, IDArchiveCreateZipAndShare:
		return true
	}
	return false
}

func resolveAvailability(inv *Invocation, entry Entry, ctx Context) {
	sel := ctx.Selection
	if isVersionControl(entry.ID) {
		if !versionControlEligible(ctx) {
			inv.Present = false
			unavailableInv(inv, ReasonSelection, archive.StageP3)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
		return
	}
	switch {
	case entry.ID == IDArchiveOpen:
		if !engineReady(inv, entry, ctx) || !gatesReady(inv, entry, ctx) {
			return
		}
		if !anyReadable(ctx.Capabilities) {
			unavailableInv(inv, ReasonCodecNotPorted, entry.Stage)
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDArchiveOpenWith:
		if (sel.Location == LocationFS && sel.Count == 0) || sel.Location == LocationNone {
			unavailableInv(inv, ReasonNoArchive, entry.Stage)
			return
		}
		if sel.Location != LocationFS || sel.Count != 1 || !sel.AllArchives {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !engineReady(inv, entry, ctx) {
			return
		}
		openType, ok := findOpenType(inv.Params.OpenType)
		if !ok {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !openType.Verified {
			unavailableInv(inv, ReasonStageDeferred, openType.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		if openType.Format != "" && !readableInCaps(ctx.Capabilities, openType.Format) {
			unavailableInv(inv, ReasonCodecNotPorted, entry.Stage)
			return
		}
		if openType.Format == "" && !anyReadable(ctx.Capabilities) {
			unavailableInv(inv, ReasonCodecNotPorted, entry.Stage)
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDArchiveTest:
		format, reason := archiveContext(sel)
		if reason != "" {
			unavailableInv(inv, reason, entry.Stage)
			return
		}
		if !engineReady(inv, entry, ctx) || !gatesReady(inv, entry, ctx) {
			return
		}
		if !readableInCaps(ctx.Capabilities, format) {
			unavailableInv(inv, ReasonCodecNotPorted, entry.Stage)
			return
		}
		availableInv(inv, entry.Stage)
	case isExtractCommand(entry.ID):
		format, reason := archiveContext(sel)
		if reason != "" {
			unavailableInv(inv, reason, entry.Stage)
			return
		}
		if entry.ID == IDArchiveExtractHere && sel.Location == LocationFS && sel.Count > 1 {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !engineReady(inv, entry, ctx) || !gatesReady(inv, entry, ctx) {
			return
		}
		if !readableInCaps(ctx.Capabilities, format) {
			unavailableInv(inv, ReasonCodecNotPorted, entry.Stage)
			return
		}
		availableInv(inv, entry.Stage)
	case isCreateCommand(entry.ID):
		if sel.Location != LocationFS || sel.Count == 0 {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !engineReady(inv, entry, ctx) {
			return
		}
		if isAndShare(entry.ID) && !sharePlatform(ctx.Platform) {
			unavailableInv(inv, ReasonPlatform, archive.StageP2)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		if ctx.Options.HasSFX && !ctx.Gates.Verified(archive.GateSFX) {
			unavailableInv(inv, ReasonSFXUnverified, archive.StageP2)
			return
		}
		if ctx.Options.HasVolumes && !ctx.Gates.Verified(archive.GateSplit) {
			unavailableInv(inv, ReasonStageDeferred, archive.StageP2)
			return
		}
		if isAndShare(entry.ID) {
			if ctx.Options.HasVolumes && !ctx.Gates.Verified(archive.GateSplitShare) {
				unavailableInv(inv, ReasonWrapperUnverified, archive.StageP2)
				return
			}
			if ctx.Options.HasSFX && !ctx.Gates.Verified(archive.GateSFXShare) {
				unavailableInv(inv, ReasonWrapperUnverified, archive.StageP2)
				return
			}
		}
		var target archive.Format
		switch entry.ID {
		case IDArchiveCreate7z, IDArchiveCreate7zAndShare:
			target = archive.Format7z
		case IDArchiveCreateZip, IDArchiveCreateZipAndShare:
			target = archive.FormatZip
		}
		if target != "" {
			if !writableInCaps(ctx.Capabilities, target) {
				unavailableInv(inv, ReasonCodecNotPorted, entry.Stage)
				return
			}
		} else if !anyWritable(ctx.Capabilities) {
			unavailableInv(inv, ReasonCodecNotPorted, entry.Stage)
			return
		}
		availableInv(inv, entry.Stage)
	case isModifyCommand(entry.ID):
		format, reason := archiveModifyContext(sel)
		if reason != "" {
			unavailableInv(inv, reason, entry.Stage)
			return
		}
		if entry.ID != IDArchiveModifyAdd && sel.Count == 0 {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !engineReady(inv, entry, ctx) {
			return
		}
		if readOnlyFormat(format) {
			unavailableInv(inv, ReasonReadOnlyFormat, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		if !writableInCaps(ctx.Capabilities, format) {
			unavailableInv(inv, ReasonCodecNotPorted, entry.Stage)
			return
		}
		availableInv(inv, entry.Stage)
	case isHashCommand(entry.ID):
		spec, ok := hashCommandSpec(entry.ID)
		if !ok {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if sel.Location != LocationFS {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		switch spec.Mode {
		case archive.HashModeDigest:
			if sel.Count == 0 {
				unavailableInv(inv, ReasonSelection, entry.Stage)
				return
			}
		case archive.HashModeChecksumFile, archive.HashModeVerifyChecksum:
			if sel.Count != 1 || !sel.AllFiles || sel.SingleFileIsDir {
				unavailableInv(inv, ReasonSelection, entry.Stage)
				return
			}
		default:
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !engineReady(inv, entry, ctx) || !gatesReady(inv, entry, ctx) {
			return
		}
		caps := ctx.Capabilities
		if spec.Mode == archive.HashModeVerifyChecksum || spec.All {
			if len(caps.Hashers) == 0 {
				unavailableInv(inv, ReasonCodecNotPorted, entry.Stage)
				return
			}
		} else {
			for _, name := range spec.Algorithms {
				if !caps.HasHasher(string(name)) {
					unavailableInv(inv, ReasonCodecNotPorted, entry.Stage)
					return
				}
			}
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDArchiveInfo:
		format, reason := archiveContext(sel)
		if reason != "" {
			unavailableInv(inv, reason, entry.Stage)
			return
		}
		if !engineReady(inv, entry, ctx) || !gatesReady(inv, entry, ctx) {
			return
		}
		if !readableInCaps(ctx.Capabilities, format) {
			unavailableInv(inv, ReasonCodecNotPorted, entry.Stage)
			return
		}
		availableInv(inv, entry.Stage)
	case isFileFamily(entry.ID):
		if sel.Location != LocationFS {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if entry.ID == IDFileCreateFolder || entry.ID == IDFileCreateFile {
			// A folder can be created from blank space with zero selected items.
		} else if entry.ID == IDFileOpenInside {
			if sel.Count == 0 || sel.Count != 1 {
				unavailableInv(inv, ReasonSelection, entry.Stage)
				return
			}
			if inv.Params.OpenType == "*" || inv.Params.OpenType == "#" {
				unavailableInv(inv, ReasonStageDeferred, entry.Stage)
				return
			}
		} else if entry.ID == IDFileAlternateStreams {
			if sel.Count == 0 {
				unavailableInv(inv, ReasonSelection, entry.Stage)
				return
			}
			if ctx.Platform != archive.PlatformWindows {
				inv.Present = false
				unavailableInv(inv, ReasonPlatform, entry.Stage)
				return
			}
			if !ctx.Options.AlternateStreamsSupported {
				unavailableInv(inv, ReasonPlatform, entry.Stage)
				return
			}
		} else if entry.ID == IDFileSplit || entry.ID == IDFileCombine {
			if sel.Count != 1 || !sel.AllFiles {
				unavailableInv(inv, ReasonSelection, entry.Stage)
				return
			}
		} else if entry.ID == IDFileRename || entry.ID == IDFileProperties || entry.ID == IDFileLink {
			if sel.Count != 1 {
				unavailableInv(inv, ReasonSelection, entry.Stage)
				return
			}
		} else if sel.Count == 0 {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		switch entry.ID {
		case IDFileView:
			if !ctx.Config.ViewerConfigured {
				unavailableInv(inv, ReasonSelection, entry.Stage)
				return
			}
		case IDFileEdit:
			if !ctx.Config.EditorConfigured {
				unavailableInv(inv, ReasonSelection, entry.Stage)
				return
			}
		case IDFileDiff:
			if !ctx.Config.DiffConfigured {
				unavailableInv(inv, ReasonSelection, entry.Stage)
				return
			}
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDSharePresent:
		if !sharePlatform(ctx.Platform) {
			inv.Present = false
			unavailableInv(inv, ReasonPlatform, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDAppCheckForUpdates:
		if !ctx.Config.UpdatesEnabled || !ctx.Config.UpdatesSupported {
			inv.Present = false
			reason := ReasonSelection
			if !ctx.Config.UpdatesSupported {
				reason = ReasonPlatform
			}
			unavailableInv(inv, reason, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDAppBenchmark:
		if !engineReady(inv, entry, ctx) || !gatesReady(inv, entry, ctx) {
			return
		}
		// The gate alone does not make the command runnable: the live engine
		// worker must also advertise the benchmark feature. A gate-closed
		// build keeps the existing benchmarkUnavailable reason above; an open
		// gate without a real benchmark backend reports engineUnavailable.
		if !ctx.Options.BenchmarkSupported {
			unavailableInv(inv, ReasonEngineUnavailable, entry.Stage)
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDTaskCancel || entry.ID == IDTaskCancelAll:
		if !ctx.Options.HasActiveTask {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDTaskRevealOutput:
		if !ctx.Options.HasActiveTask && !ctx.Options.HasFinishedTask {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDTaskClearFinished:
		if !ctx.Options.HasFinishedTask {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDBookmarkAddCurrent:
		if sel.Location == LocationNone {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDBookmarkOpen:
		if inv.Params.BookmarkPath == "" && !ctx.Options.BookmarkSlotFilled {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDEditSelectAll || entry.ID == IDEditInvert:
		if ctx.Options.ListCount <= 0 {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDEditDeselectAll:
		if sel.Count <= 0 {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDEditSelectPattern:
		if ctx.Options.ListCount <= 0 {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDEditSelectByType:
		if ctx.Options.ListCount <= 0 || inv.Params.Type == "" {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDViewAutoRefresh:
		if ctx.Options.WatchUnsupported {
			unavailableInv(inv, ReasonPlatform, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDGoBack:
		if !ctx.Options.CanGoBack {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDGoForward:
		if !ctx.Options.CanGoForward {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDGoUp:
		if !ctx.Options.CanGoUp {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDGoHistory:
		if !ctx.Options.HasHistory {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	case entry.ID == IDGoOpenRoot:
		if !ctx.Options.CanGoToRoot {
			unavailableInv(inv, ReasonSelection, entry.Stage)
			return
		}
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	default:
		// Remaining app/UI commands (settings, about, exit, diagnostics, help,
		// view.flat/dualPane/sort/refresh/mode) depend only on their stage gate.
		if !gatesReady(inv, entry, ctx) {
			return
		}
		availableInv(inv, entry.Stage)
	}
}

var extractFollowUps = []FollowUp{
	{Kind: FollowUpReveal, Optional: true},
	{Kind: FollowUpOpenFolder, Optional: true},
}

var shareFollowUps = []FollowUp{
	{Kind: FollowUpSharePresent, AllArtifactsOnFullSuccess: true},
}

// commandTable is the complete stable ID registry: archive appendix A.1-A.3
// plus help.features, task actions and the share.present follow-up. Entries
// carry planned stages and gates; they never claim an unverified gate is
// available. share.present is the only replacement for the three email
// commands and is a follow-up action, not a menu command.
var commandTable = []Entry{
	// A.1 Archive operations.
	{ID: IDArchiveOpen, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP1, Gates: []archive.Gate{archive.GateRead}, Menu: true, Note: "Open an archive (dialog); association/drop also resolve here."},
	{ID: IDArchiveOpenWith, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP1, Gates: []archive.Gate{archive.GateRead}, Menu: true, Note: "Legacy Open with type: eight values; unverified * # #:e stay unavailable."},
	{ID: IDArchiveTest, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP1, Gates: []archive.Gate{archive.GateRead}, Menu: true, Note: "Test archive against a readable engine format."},
	{ID: IDArchiveExtract, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP1, Gates: []archive.Gate{archive.GateRead, archive.GateExtractSafe}, FollowUps: extractFollowUps, Menu: true, Note: "Extract dialog; product default target is the archive folder, layout Smart."},
	{ID: IDArchiveExtractHere, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP1, Gates: []archive.Gate{archive.GateRead, archive.GateExtractSafe}, FollowUps: extractFollowUps, Menu: true, Note: "Extract here; single archive only."},
	{ID: IDArchiveExtractSmart, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP1, Gates: []archive.Gate{archive.GateRead, archive.GateExtractSafe}, FollowUps: extractFollowUps, Menu: true, Note: "Smart extract; batch archives are judged independently."},
	{ID: IDArchiveExtractTo, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP1, Gates: []archive.Gate{archive.GateRead, archive.GateExtractSafe}, FollowUps: extractFollowUps, Menu: true, Note: "Fixed target + archive-named subfolder (upstream -spe semantics); not a dialog preset."},
	{ID: IDArchiveCreate, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP2, Gates: []archive.Gate{archive.GateCreate}, Menu: true, Note: "Create dialog for a filesystem selection; archive-internal selections are unavailable(selection)."},
	{ID: IDArchiveCreate7z, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP2, Gates: []archive.Gate{archive.GateCreate}, Menu: true, Note: "Create preset 7z; no share follow-up."},
	{ID: IDArchiveCreateZip, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP2, Gates: []archive.Gate{archive.GateCreate}, Menu: true, Note: "Create preset zip; no share follow-up."},
	{ID: IDArchiveCreateAndShare, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP2, Gates: []archive.Gate{archive.GateCreate, archive.GateShare}, FollowUps: shareFollowUps, Menu: true, Note: "Replaces Compress and email; success shares all successful artifacts through system share only."},
	{ID: IDArchiveCreate7zAndShare, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP2, Gates: []archive.Gate{archive.GateCreate, archive.GateShare}, FollowUps: shareFollowUps, Menu: true, Note: "Replaces Compress to .7z and email; no MAPI/SMTP/account path."},
	{ID: IDArchiveCreateZipAndShare, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP2, Gates: []archive.Gate{archive.GateCreate, archive.GateShare}, FollowUps: shareFollowUps, Menu: true, Note: "Replaces Compress to .zip and email; no MAPI/SMTP/account path."},
	{ID: IDArchiveHashCRC32, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP2, Gates: []archive.Gate{archive.GateHash}, Menu: true},
	{ID: IDArchiveHashCRC64, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP2, Gates: []archive.Gate{archive.GateHash}, Menu: true},
	{ID: IDArchiveHashSHA1, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP2, Gates: []archive.Gate{archive.GateHash}, Menu: true},
	{ID: IDArchiveHashSHA256, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP2, Gates: []archive.Gate{archive.GateHash}, Menu: true},
	{ID: IDArchiveHashAll, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP2, Gates: []archive.Gate{archive.GateHash}, Menu: true, Note: "Original * hash item."},
	{ID: IDArchiveHashSHA256ToFile, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP2, Gates: []archive.Gate{archive.GateHash}, Menu: true, Note: "Legacy SHA-256 to <file>.sha256; filesystem single regular file only."},
	{ID: IDArchiveTestChecksum, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP2, Gates: []archive.Gate{archive.GateHash}, Menu: true, Note: "Legacy Checksum: Test (hash-mode test); filesystem single checksum file only."},
	{ID: IDArchiveInfo, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP1, Gates: []archive.Gate{archive.GateRead}, Menu: true, Note: "Archive info/properties from Inspect; distinct from file.properties."},
	{ID: IDArchiveModifyAdd, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateModify}, Menu: true, Note: "True archive-internal add/update with updateMode addAndReplace/updateAndAdd/freshen/synchronize; not a new-archive create."},
	{ID: IDArchiveModifyDelete, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateModify}, Menu: true, Note: "Archive-internal delete rewrites the archive; not an OS trash operation."},
	{ID: IDArchiveModifyRename, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateModify}, Menu: true},
	{ID: IDArchiveModifyCopy, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateModify}, Menu: true},
	{ID: IDArchiveModifyMove, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateModify}, Menu: true},
	{ID: IDArchiveModifyComment, Kind: KindArchive, Owner: OwnerArchiveEngine, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateModify}, Menu: true},

	// A.2 File operations, version control, app, task and share.
	{ID: IDFileOpen, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true},
	{ID: IDFileOpenInside, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true, Note: "Open inside; * and # variants remain stageDeferred because their semantics are unverified."},
	{ID: IDFileOpenOutside, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true, Note: "Semantics are finalized by the FileOperations contract; it never claims a shell default."},
	{ID: IDFileView, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true, Note: "Explicit external viewer action; requires configured viewer."},
	{ID: IDFileEdit, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true, Note: "Explicit external editor action; requires configured editor."},
	{ID: IDFileRename, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true},
	{ID: IDFileCopyTo, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true},
	{ID: IDFileMoveTo, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true},
	{ID: IDFileDelete, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true, Note: "Default moves to trash with confirmation; never silently permanent."},
	{ID: IDFileDeletePermanent, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true, Note: "Explicit irreversible delete confirmation."},
	{ID: IDFileSplit, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true},
	{ID: IDFileCombine, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true},
	{ID: IDFileProperties, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true},
	{ID: IDFileComment, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true},
	{ID: IDFileDiff, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true, Note: "Requires a configured Diff program."},
	{ID: IDFileCreateFolder, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true},
	{ID: IDFileCreateFile, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true},
	{ID: IDFileLink, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true},
	{ID: IDFileAlternateStreams, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateFileOps}, Menu: true, Note: "Windows and supporting filesystem only; hidden on other platforms."},
	{ID: IDFileVersionControlEdit, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateVersionControl}, Menu: true, Note: "Conditional: external 7vc + diff configured and one existing non-archive FS file <2GiB; default hidden, never auto-run."},
	{ID: IDFileVersionControlCommit, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateVersionControl}, Menu: true, Note: "Same conditional activation as versionControl.edit; external 7vc only on explicit user action."},
	{ID: IDFileVersionControlRevert, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateVersionControl}, Menu: true, Note: "Same conditional activation as versionControl.edit; external 7vc only on explicit user action."},
	{ID: IDFileVersionControlDiff, Kind: KindFile, Owner: OwnerFileOperations, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateVersionControl}, Menu: true, Note: "Same conditional activation as versionControl.edit; separate from file.diff."},
	{ID: IDAppSettings, Kind: KindApp, Owner: OwnerApp, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true},
	{ID: IDAppAbout, Kind: KindApp, Owner: OwnerApp, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true, Note: "Version, provenance, licenses and BOM; development builds are not presented as signed releases."},
	{ID: IDAppExit, Kind: KindApp, Owner: OwnerApp, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true},
	{ID: IDAppExportDiagnostics, Kind: KindApp, Owner: OwnerApp, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true, Note: "Local, user-initiated, redacted; never uploads."},
	{ID: IDAppCheckForUpdates, Kind: KindApp, Owner: OwnerApp, Stage: archive.StageP4, Gates: []archive.Gate{archive.GatePlatform}, Menu: true, Note: "Hidden unless updates are enabled and supported; updates default off."},
	{ID: IDAppBenchmark, Kind: KindApp, Owner: OwnerApp, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateBenchmark}, Menu: true, Note: "Reserved target, owner App + Archive Engine; unavailable benchmarkUnavailable until verified."},
	{ID: IDHelpFeatures, Kind: KindApp, Owner: OwnerApp, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true, Note: "Read-only capability/stage coverage page; does not call the engine or write files."},
	{ID: IDTaskCancel, Kind: KindTask, Owner: OwnerTaskService, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true},
	{ID: IDTaskCancelAll, Kind: KindTask, Owner: OwnerTaskService, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true},
	{ID: IDTaskRevealOutput, Kind: KindTask, Owner: OwnerTaskService, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true},
	{ID: IDTaskClearFinished, Kind: KindTask, Owner: OwnerTaskService, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true, Note: "Clears task records only; never deletes artifacts."},
	{ID: IDSharePresent, Kind: KindFollowUp, Owner: OwnerPlatform, Stage: archive.StageP2, Gates: []archive.Gate{archive.GateShare}, Menu: false, Note: "Follow-up action only; Files carries every successful artifact in one share call; no independent menu command."},

	// A.3 App/UI commands.
	{ID: IDBookmarkAddCurrent, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true, Note: "Slot 0..9; local non-sensitive preference; no bookmark manager."},
	{ID: IDBookmarkOpen, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true, Note: "Slot 0..9 or explicit path; empty slot is unavailable."},
	{ID: IDEditSelectAll, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true},
	{ID: IDEditDeselectAll, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true},
	{ID: IDEditInvert, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true},
	{ID: IDEditSelectPattern, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true, Note: "pattern + mode select/deselect."},
	{ID: IDEditSelectByType, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true, Note: "type + mode select/deselect; requires a focused item type."},
	{ID: IDViewFlat, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true},
	{ID: IDViewDualPane, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true, Note: "Toggle 1/2 panels; default single panel, each panel keeps its state."},
	{ID: IDViewSort, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true, Note: "field name/type/date/size/none, direction asc/desc."},
	{ID: IDViewRefresh, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true},
	{ID: IDViewMode, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true, Note: "details/list/largeIcons/smallIcons."},
	{ID: IDViewAutoRefresh, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true, Note: "Default true; unavailable(platform) when watching is unsupported."},
	{ID: IDGoBack, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true},
	{ID: IDGoForward, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true},
	{ID: IDGoUp, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true},
	{ID: IDGoHistory, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true},
	{ID: IDGoOpenRoot, Kind: KindUI, Owner: OwnerUI, Stage: archive.StageP3, Gates: []archive.Gate{archive.GateAppUI}, Menu: true},
}
