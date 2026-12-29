package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// UpdateMaxPathBytes and UpdateMaxCommentBytes mirror the worker's update
// bounds. The host rejects a request before any worker write when it exceeds
// them.
const (
	UpdateMaxPathBytes    = 4096
	UpdateMaxCommentBytes = 65535
)

// Metadata state values shared with the worker itemMetadata wire. A present
// comment is never confused with an absent/unsupported/invalid one.
const (
	MetadataCommentPresent     = "present"
	MetadataCommentAbsent      = "absent"
	MetadataCommentUnsupported = "unsupported"
	MetadataCommentInvalid     = "invalid"
)

// Update time-type names shared with the worker itemMetadata wire.
const (
	UpdateTimeTypeWindows = "windows"
	UpdateTimeTypeUnix    = "unix"
	UpdateTimeTypeDOS     = "dos"
	UpdateTimeType1ns     = "1ns"
	UpdateTimeTypeUnknown = "unknown"
)

// ErrUpdatePathConflict marks an update path/collision/kind conflict. It is a
// stable sentinel so the host can map it to its PathConflict code without
// parsing plugin-side error text.
var ErrUpdatePathConflict = errors.New("archive: update path conflict")

// ErrUpdateInputChanged marks a freshly re-read input tree that no longer
// matches the content binding frozen into the approved plan. The host maps it
// to CodePlanStale: the old archive is not touched and nothing is published.
var ErrUpdateInputChanged = errors.New("archive: update input content changed")

// Valid reports whether m is one of the four supported update modes.
func (m UpdateMode) Valid() bool {
	switch m {
	case UpdateAddAndReplace, UpdateUpdateAndAdd, UpdateFreshen, UpdateSynchronize:
		return true
	}
	return false
}

// UpdateInput maps one host filesystem input to one safe archive path. Source
// is an absolute clean path; Path's last segment must equal Source's basename.
type UpdateInput struct {
	Source string `json:"source"`
	Path   string `json:"path"`
}

// UpdateRename renames one archive index. Directory renames cascade to their
// children in the planner and in the worker.
type UpdateRename struct {
	Index uint32 `json:"index"`
	Path  string `json:"path"`
}

// UpdateComment attaches one item comment. The main 123-Main path accepts one
// comment per request at the host boundary; the model keeps the slice so the
// advanced multi-comment task can build on the same wire without deleting
// fields.
type UpdateComment struct {
	Index   uint32 `json:"index"`
	Comment string `json:"comment"`
}

// UpdatePasswordMode is the whole-archive password/encryption policy of one
// update. The empty value is read as keep for plans written before the policy
// existed. Passwords themselves are never part of any request or spec: the
// engine asks through role-typed prompts only.
type UpdatePasswordMode string

const (
	UpdatePasswordKeep UpdatePasswordMode = "keep"
	UpdatePasswordNone UpdatePasswordMode = "none"
	UpdatePasswordSet  UpdatePasswordMode = "set"
)

// Valid reports whether m is a known password mode.
func (m UpdatePasswordMode) Valid() bool {
	switch m {
	case UpdatePasswordKeep, UpdatePasswordNone, UpdatePasswordSet:
		return true
	}
	return false
}

// UpdateCopy copies one old archive item (a file or link, or a directory with
// every archived descendant) to a new safe archive path. The source item stays
// in the archive unless it is also deleted or renamed. Copies are executed by
// the whole-archive rebuild, not by a single updateToStage request.
type UpdateCopy struct {
	SourceIndex uint32 `json:"sourceIndex"`
	Path        string `json:"path"`
}

// UpdateRequest is the caller's update intent. Inputs and explicit actions are
// mutually exclusive, exactly like the worker's updateToStage request. It
// never carries credentials.
type UpdateRequest struct {
	Mode          UpdateMode      `json:"mode,omitempty"`
	Inputs        []UpdateInput   `json:"inputs,omitempty"`
	DeleteIndices []uint32        `json:"deleteIndices,omitempty"`
	Renames       []UpdateRename  `json:"renames,omitempty"`
	Copies        []UpdateCopy    `json:"copies,omitempty"`
	Comments      []UpdateComment `json:"comments,omitempty"`
	// PasswordMode selects keep/none/set. Keep (and the empty legacy value)
	// preserves the archive's existing encryption state and needs no password
	// policy. None decrypts the whole archive; set re-encrypts it with a new
	// password supplied only through the new-password prompt role.
	PasswordMode UpdatePasswordMode `json:"passwordMode,omitempty"`
	// Cipher is the requested output cipher for PasswordMode set: empty means
	// the format default (AES-256), aes256 is explicit AES-256 and zipCrypto is
	// the explicit weak ZIP compatibility mode. It is never valid with keep or
	// none.
	Cipher EncryptionMode `json:"cipher,omitempty"`
	// EncryptHeaders selects 7z file-name (header) encryption for PasswordMode
	// set. Nil keeps the product default (on for 7z, irrelevant for ZIP); false
	// is the explicit opt-out. It is never valid with keep or none because those
	// preserve the existing header state.
	EncryptHeaders *bool `json:"encryptHeaders,omitempty"`
}

// UpdateSpec is the frozen, serializable update portion of OperationPlan. Every
// field is included in the plan digest. It contains no password or secret.
type UpdateSpec struct {
	Mode          UpdateMode      `json:"mode,omitempty"`
	Inputs        []UpdateInput   `json:"inputs,omitempty"`
	DeleteIndices []uint32        `json:"deleteIndices,omitempty"`
	Renames       []UpdateRename  `json:"renames,omitempty"`
	Copies        []UpdateCopy    `json:"copies,omitempty"`
	Comments      []UpdateComment `json:"comments,omitempty"`
	// PasswordMode is the frozen password policy (empty legacy value means
	// keep). Cipher is the resolved output cipher for set (aes256 or zipCrypto)
	// and empty for keep/none. EncryptHeaders is the resolved 7z header choice
	// for set. SourceHeaderEncrypted records the Plan-time fact that the old
	// archive's header was encrypted; it is part of the plan digest and Run
	// re-derives it from the stable old snapshot.
	PasswordMode          UpdatePasswordMode `json:"passwordMode,omitempty"`
	Cipher                EncryptionMode     `json:"cipher,omitempty"`
	EncryptHeaders        bool               `json:"encryptHeaders,omitempty"`
	SourceHeaderEncrypted bool               `json:"sourceHeaderEncrypted,omitempty"`
	// InputBinding freezes the full approved input tree: canonical source
	// paths, archive mapping paths, kinds, sizes, mtimes and content SHA-256.
	// It is computed by Plan from the real filesystem and is part of the plan
	// digest; Run re-reads the inputs and requires an exact match. It never
	// carries content bytes, passwords or private snapshot paths.
	InputBinding       *UpdateInputBinding `json:"inputBinding,omitempty"`
	SourceSHA256       string              `json:"sourceSha256"`
	SourceSize         int64               `json:"sourceSize"`
	SourceMTimeNano    int64               `json:"sourceMTimeNano"`
	TargetIdentity     string              `json:"targetIdentity"`
	TargetRootIdentity string              `json:"targetRootIdentity"`
	SourceEncrypted    bool                `json:"sourceEncrypted"`
}

// UpdateInputBindingEntry is one frozen member of the approved input tree.
// Files carry Size, CRC32 and SHA256; directories carry no content digest.
type UpdateInputBindingEntry struct {
	Path           string `json:"path"`
	Source         string `json:"source"`
	Directory      bool   `json:"directory,omitempty"`
	Size           int64  `json:"size"`
	MTimeNano      int64  `json:"mtimeNano"`
	CRC32          uint32 `json:"crc32,omitempty"`
	SHA256         string `json:"sha256,omitempty"`
	Identity       string `json:"identity"`
	ParentIdentity string `json:"parentIdentity"`
}

// UpdateInputBinding is the canonical frozen content binding of the approved
// update input tree. Entries are sorted by archive path and SHA256 is the
// SHA-256 of the canonical JSON encoding of Entries.
type UpdateInputBinding struct {
	Entries []UpdateInputBindingEntry `json:"entries"`
	SHA256  string                    `json:"sha256"`
}

// Clone deep-copies the mutable slices of an UpdateSpec. Directories/values
// are otherwise immutable.
func (s UpdateSpec) Clone() UpdateSpec {
	out := s
	out.Inputs = append([]UpdateInput(nil), s.Inputs...)
	out.DeleteIndices = append([]uint32(nil), s.DeleteIndices...)
	out.Renames = append([]UpdateRename(nil), s.Renames...)
	out.Copies = append([]UpdateCopy(nil), s.Copies...)
	out.Comments = append([]UpdateComment(nil), s.Comments...)
	if s.InputBinding != nil {
		binding := *s.InputBinding
		binding.Entries = append([]UpdateInputBindingEntry(nil), s.InputBinding.Entries...)
		out.InputBinding = &binding
	}
	return out
}

// Clone deep-copies the mutable slices of an UpdateRequest.
func (r UpdateRequest) Clone() UpdateRequest {
	out := r
	out.Inputs = append([]UpdateInput(nil), r.Inputs...)
	out.DeleteIndices = append([]uint32(nil), r.DeleteIndices...)
	out.Renames = append([]UpdateRename(nil), r.Renames...)
	out.Copies = append([]UpdateCopy(nil), r.Copies...)
	out.Comments = append([]UpdateComment(nil), r.Comments...)
	if r.EncryptHeaders != nil {
		v := *r.EncryptHeaders
		out.EncryptHeaders = &v
	}
	return out
}

// UpdateOldEntry is one old archive index with the raw inspect fields and the
// itemMetadata values used for exact time/attribute/comment checks. Modified
// is display-only and is never used as the time comparison input.
type UpdateOldEntry struct {
	Index         uint32
	Path          string
	Directory     bool
	LinkTarget    string
	Size          int64
	HasSize       bool
	CRC32         uint32
	HasCRC        bool
	Method        string
	Encrypted     bool
	Modified      float64
	HasModified   bool
	HasMTime      bool
	MTimeFiletime uint64
	MTimePrec     uint32
	MTimeNs100    uint32
	HasTimeType   bool
	TimeType      string
	HasPosixMode  bool
	PosixMode     uint32
	// HasAttrib/Attrib carry the raw kpidAttrib when the worker advertises the
	// itemAttrib feature (requested through itemMetadata includeAttrib). 7z
	// stores Unix st_mode in the high 16 bits with the 0x8000 flag; the host
	// derives HasPosixMode/PosixMode from it for 7z and never invents a mode
	// when the raw attribute is unknown.
	HasAttrib    bool
	Attrib       uint32
	CommentState string
	Comment      string
	// Archive-level file time type repeated on every entry so the pure
	// resolver needs no hidden side channel. All entries must agree.
	HasFileTimeType bool
	FileTimeType    string
}

// UpdateMetadataSummary mirrors the successful itemMetadata done summary. It
// is metadata for verification, never a content hash proof.
type UpdateMetadataSummary struct {
	Format              string
	ItemCount           uint32
	ArchiveCommentState string
	ArchiveComment      string
	HasFileTimeType     bool
	FileTimeType        string
}

// UpdateInputEntry is one entry of the host-expanded input tree. Directory
// entries have Size 0, empty SHA256/CRC32 and Directory true.
type UpdateInputEntry struct {
	Path      string
	Source    string
	Directory bool
	Size      int64
	// StatSize is the host lstat size used for the worker top-level input
	// fingerprint. Directory entries keep Size 0 for content accounting.
	StatSize  int64
	MTimeNano int64
	CRC32     uint32
	SHA256    string
	// Identity is the host stable identity of the entry (safefs.FileIdentity
	// text). ParentIdentity is the identity of the directory that contains it
	// (for a top-level input, the pinned parent directory). Run verifies both
	// before reading any bytes so a replaced path can not redirect reads.
	Identity       string
	ParentIdentity string
}

// UpdateExpectedEntry is one entry of the expected final content tree. FromOld
// entries get their real SHA-256 from BindUpdateOldContent after decoding the
// old archive; FromInput entries already carry the host input hash.
type UpdateExpectedEntry struct {
	Path            string
	Directory       bool
	LinkTarget      string
	FromOldIndex    *uint32
	FromOldPath     string
	FromInputSource string
	Size            int64
	HasSize         bool
	CRC32           uint32
	HasCRC          bool
	SHA256          string
	Encrypted       bool
	Method          string
	CommentState    string
	Comment         string
	HasMTime        bool
	MTimeFiletime   uint64
	MTimePrec       uint32
	MTimeNs100      uint32
	HasTimeType     bool
	TimeType        string
	HasPosixMode    bool
	PosixMode       uint32
	HasAttrib       bool
	Attrib          uint32
}

// UpdateResolved is the pure action-set result. Expected is keyed by final
// archive path; RetainedOld lists old indices that must be decoded from the
// old snapshot; wire fields contain only explicit user actions.
type UpdateResolved struct {
	Expected     map[string]UpdateExpectedEntry
	RetainedOld  []uint32
	WireDelete   []uint32
	WireRenames  []UpdateRename
	WireCopies   []UpdateCopy
	WireComments []UpdateComment
	FinalPaths   []string
}

// UpdateDecodedEntry is one independently decoded old entry used to bind the
// expected old content hashes.
type UpdateDecodedEntry struct {
	Path       string
	Directory  bool
	LinkTarget string
	Size       int64
	CRC32      uint32
	SHA256     string
}

func updateValidComponent(comp string) error {
	switch {
	case comp == "":
		return fmt.Errorf("%w: empty path component", ErrInvalid)
	case comp == "." || comp == "..":
		return fmt.Errorf("%w: dot path component", ErrInvalid)
	case strings.HasSuffix(comp, ".") || strings.HasSuffix(comp, " "):
		return fmt.Errorf("%w: path component has a trailing dot or space", ErrInvalid)
	case strings.ContainsRune(comp, ':'):
		return fmt.Errorf("%w: path component contains a colon", ErrInvalid)
	case updateReservedName(comp):
		return fmt.Errorf("%w: path component is a reserved device name", ErrInvalid)
	}
	return nil
}

func updateReservedName(comp string) bool {
	base := comp
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	base = strings.TrimRight(base, " .")
	if base == "" {
		return false
	}
	upper := strings.ToUpper(base)
	switch upper {
	case "CON", "PRN", "AUX", "NUL", "CLOCK$", "CONIN$", "CONOUT$":
		return true
	}
	if len(upper) == 4 && (strings.HasPrefix(upper, "COM") || strings.HasPrefix(upper, "LPT")) {
		return upper[3] == '0' || (upper[3] >= '1' && upper[3] <= '9')
	}
	return false
}

// ValidateUpdatePath checks a new or renamed archive path. It is deliberately
// stricter than the old-archive guard: backslashes, non-NFC spellings, drive
// prefixes, control characters and unsafe components are rejected.
func ValidateUpdatePath(raw string) error {
	if raw == "" {
		return fmt.Errorf("%w: update path is empty", ErrInvalid)
	}
	if len(raw) > UpdateMaxPathBytes {
		return fmt.Errorf("%w: update path is too long", ErrInvalid)
	}
	if !utf8.ValidString(raw) {
		return fmt.Errorf("%w: update path is not valid UTF-8", ErrInvalid)
	}
	if strings.ContainsAny(raw, "\\") {
		return fmt.Errorf("%w: update path contains a backslash", ErrInvalid)
	}
	if strings.HasPrefix(raw, "/") || (len(raw) >= 2 && raw[1] == ':') {
		return fmt.Errorf("%w: update path is absolute or drive-qualified", ErrInvalid)
	}
	if norm.NFC.String(raw) != raw {
		return fmt.Errorf("%w: update path is not NFC", ErrInvalid)
	}
	for _, r := range raw {
		if r == 0 || unicode.IsControl(r) {
			return fmt.Errorf("%w: update path contains a control character", ErrInvalid)
		}
	}
	for _, comp := range strings.Split(raw, "/") {
		if err := updateValidComponent(comp); err != nil {
			return err
		}
	}
	return nil
}

func updateNeutralComponent(comp string) string {
	return norm.NFC.String(cases.Fold().String(norm.NFC.String(comp)))
}

func updateNeutralPath(p string) string {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = updateNeutralComponent(parts[i])
	}
	return strings.Join(parts, "/")
}

func updateParentPath(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[:i]
	}
	return ""
}

func updateValidComment(comment string) error {
	if !utf8.ValidString(comment) {
		return fmt.Errorf("%w: item comment is not valid UTF-8", ErrInvalid)
	}
	if strings.IndexByte(comment, 0) >= 0 {
		return fmt.Errorf("%w: item comment contains NUL", ErrInvalid)
	}
	if len(comment) > UpdateMaxCommentBytes {
		return fmt.Errorf("%w: item comment is too long", ErrInvalid)
	}
	return nil
}

// validateUpdatePasswordRequest checks the caller's password/encryption policy.
// It never sees a password: only the mode, the requested output cipher and the
// 7z header choice are policy fields.
func validateUpdatePasswordRequest(mode UpdatePasswordMode, cipher EncryptionMode, headers *bool) error {
	if mode == "" {
		mode = UpdatePasswordKeep
	}
	if !mode.Valid() {
		return fmt.Errorf("%w: unknown update password mode %q", ErrInvalid, mode)
	}
	switch mode {
	case UpdatePasswordKeep, UpdatePasswordNone:
		if cipher != "" {
			return fmt.Errorf("%w: a cipher applies only to password mode set", ErrInvalid)
		}
		if headers != nil {
			return fmt.Errorf("%w: header encryption applies only to password mode set", ErrInvalid)
		}
	case UpdatePasswordSet:
		if cipher != "" && cipher != EncryptionAES256 && cipher != EncryptionZipCrypto {
			return fmt.Errorf("%w: the update cipher must be aes256 or zipCrypto", ErrInvalid)
		}
	}
	return nil
}

// validateUpdatePasswordSpec checks the frozen, resolved password policy. A set
// plan always carries its concrete cipher and header choice; keep/none carry
// neither.
func validateUpdatePasswordSpec(mode UpdatePasswordMode, cipher EncryptionMode, headers bool) error {
	if mode == "" {
		mode = UpdatePasswordKeep
	}
	if !mode.Valid() {
		return fmt.Errorf("%w: unknown update password mode %q", ErrInvalid, mode)
	}
	switch mode {
	case UpdatePasswordKeep, UpdatePasswordNone:
		if cipher != "" {
			return fmt.Errorf("%w: a cipher applies only to password mode set", ErrInvalid)
		}
		if headers {
			return fmt.Errorf("%w: header encryption applies only to password mode set", ErrInvalid)
		}
	case UpdatePasswordSet:
		if cipher != EncryptionAES256 && cipher != EncryptionZipCrypto {
			return fmt.Errorf("%w: a set update plan needs its resolved cipher", ErrInvalid)
		}
		if headers && cipher != EncryptionAES256 {
			return fmt.Errorf("%w: header encryption requires aes256", ErrInvalid)
		}
	}
	return nil
}

func updateHasActions(inputs []UpdateInput, deleteIndices []uint32, renames []UpdateRename, copies []UpdateCopy, comments []UpdateComment) bool {
	return len(inputs) > 0 || len(deleteIndices) > 0 || len(renames) > 0 || len(copies) > 0 || len(comments) > 0
}

func validateUpdateActions(mode UpdateMode, inputs []UpdateInput, deleteIndices []uint32, renames []UpdateRename, copies []UpdateCopy, comments []UpdateComment) error {
	return validateUpdateActionsMode(mode, inputs, deleteIndices, renames, copies, comments, false)
}

// validateUpdateActionsMode checks the action shape. allowMixed accepts inputs
// together with explicit actions for the chained host update (each worker step
// still carries either inputs or explicit actions); single-step resolvers keep
// the strict rule.
func validateUpdateActionsMode(mode UpdateMode, inputs []UpdateInput, deleteIndices []uint32, renames []UpdateRename, copies []UpdateCopy, comments []UpdateComment, allowMixed bool) error {
	if len(inputs) > 0 {
		if !mode.Valid() {
			return fmt.Errorf("%w: update mode is required for inputs", ErrInvalid)
		}
		explicit := len(deleteIndices) > 0 || len(renames) > 0 || len(copies) > 0 || len(comments) > 0
		if !allowMixed && explicit {
			return fmt.Errorf("%w: inputs cannot be mixed with delete, rename, copy or comment", ErrInvalid)
		}
		seenPaths := make(map[string]struct{}, len(inputs))
		for _, in := range inputs {
			if err := validateAbsPath("update input", in.Source); err != nil {
				return fmt.Errorf("update input: %w", err)
			}
			if err := ValidateUpdatePath(in.Path); err != nil {
				return err
			}
			base := filepath.Base(in.Source)
			if last := in.Path[strings.LastIndexByte(in.Path, '/')+1:]; last != base {
				return fmt.Errorf("%w: an update input's archive name does not match its source basename", ErrInvalid)
			}
			if _, dup := seenPaths[in.Path]; dup {
				return fmt.Errorf("%w: duplicate update input path", ErrInvalid)
			}
			seenPaths[in.Path] = struct{}{}
		}
		if !explicit {
			return nil
		}
	}
	if len(inputs) == 0 && mode != "" {
		return fmt.Errorf("%w: update mode requires inputs", ErrInvalid)
	}
	if len(deleteIndices) == 0 && len(renames) == 0 && len(copies) == 0 && len(comments) == 0 {
		return fmt.Errorf("%w: an update needs inputs or an explicit delete, rename, copy or comment", ErrInvalid)
	}
	deleted := make(map[uint32]struct{}, len(deleteIndices))
	for _, idx := range deleteIndices {
		if _, dup := deleted[idx]; dup {
			return fmt.Errorf("%w: duplicate delete index", ErrInvalid)
		}
		deleted[idx] = struct{}{}
	}
	renamed := make(map[uint32]struct{}, len(renames))
	for _, rn := range renames {
		if _, dup := renamed[rn.Index]; dup {
			return fmt.Errorf("%w: duplicate rename index", ErrInvalid)
		}
		if _, bad := deleted[rn.Index]; bad {
			return fmt.Errorf("%w: a deleted archive item cannot be renamed", ErrInvalid)
		}
		if err := ValidateUpdatePath(rn.Path); err != nil {
			return err
		}
		renamed[rn.Index] = struct{}{}
	}
	copyTargets := make(map[string]struct{}, len(copies))
	for _, cp := range copies {
		if err := ValidateUpdatePath(cp.Path); err != nil {
			return err
		}
		key := updateNeutralPath(cp.Path)
		if _, dup := copyTargets[key]; dup {
			return fmt.Errorf("%w: duplicate copy target path", ErrInvalid)
		}
		copyTargets[key] = struct{}{}
	}
	commented := make(map[uint32]struct{}, len(comments))
	for _, cm := range comments {
		if _, bad := deleted[cm.Index]; bad {
			return fmt.Errorf("%w: a deleted archive item cannot be commented", ErrInvalid)
		}
		if _, dup := commented[cm.Index]; dup {
			return fmt.Errorf("%w: duplicate comment index", ErrInvalid)
		}
		if err := updateValidComment(cm.Comment); err != nil {
			return err
		}
		commented[cm.Index] = struct{}{}
	}
	return nil
}

// Validate checks the update request's pure invariants. It does not consult
// the filesystem.
func (r UpdateRequest) Validate() error {
	if err := validateUpdatePasswordRequest(r.PasswordMode, r.Cipher, r.EncryptHeaders); err != nil {
		return err
	}
	if !updateHasActions(r.Inputs, r.DeleteIndices, r.Renames, r.Copies, r.Comments) {
		if r.PasswordMode == UpdatePasswordNone || r.PasswordMode == UpdatePasswordSet {
			if r.Mode != "" {
				return fmt.Errorf("%w: update mode requires inputs", ErrInvalid)
			}
			return nil
		}
		return fmt.Errorf("%w: an update needs inputs, an explicit delete, rename, copy or comment, or a password change", ErrInvalid)
	}
	return validateUpdateActionsMode(r.Mode, r.Inputs, r.DeleteIndices, r.Renames, r.Copies, r.Comments, true)
}

func validLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	if strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// validUpdateIdentity checks the stable text form of safefs.FileIdentity
// (v1:<16 hex volume>:<32 hex id>) without importing the filesystem package
// into the pure archive model.
func validUpdateIdentity(s string) bool {
	if len(s) != 3+16+1+32 || !strings.HasPrefix(s, "v1:") || s[19] != ':' || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s[3:19] + s[20:])
	return err == nil
}

func updateInputBindingDigest(entries []UpdateInputBindingEntry) string {
	// Stream one canonical JSON object per entry into the hasher instead of
	// materializing the whole tree as one extra JSON buffer. Entries are
	// sorted, newline-delimited JSON values are unambiguous, and the encoder
	// escapes control characters inside strings.
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, e := range entries {
		if err := enc.Encode(e); err != nil {
			return ""
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// UpdateInputBindingFromEntries canonicalizes a freshly scanned input tree
// into the frozen binding shape: entries sorted by archive path, each pinning
// the canonical source path, the mapping path, the kind, size, mtime and
// content digest. Files must carry a valid SHA-256; directories carry none.
func UpdateInputBindingFromEntries(entries []UpdateInputEntry) (UpdateInputBinding, error) {
	out := UpdateInputBinding{Entries: make([]UpdateInputBindingEntry, 0, len(entries))}
	for _, e := range entries {
		if err := ValidateUpdatePath(e.Path); err != nil {
			return UpdateInputBinding{}, err
		}
		if err := validateAbsPath("update input", e.Source); err != nil {
			return UpdateInputBinding{}, err
		}
		if !validUpdateIdentity(e.Identity) {
			return UpdateInputBinding{}, fmt.Errorf("%w: an update input has no valid stable identity", ErrInvalid)
		}
		if !validUpdateIdentity(e.ParentIdentity) {
			return UpdateInputBinding{}, fmt.Errorf("%w: an update input has no valid parent identity", ErrInvalid)
		}
		be := UpdateInputBindingEntry{
			Path: e.Path, Source: e.Source, Directory: e.Directory, Size: e.Size,
			MTimeNano: e.MTimeNano, CRC32: e.CRC32, SHA256: e.SHA256,
			Identity: e.Identity, ParentIdentity: e.ParentIdentity,
		}
		if e.Directory {
			be.Size, be.CRC32, be.SHA256 = 0, 0, ""
		} else if e.Size < 0 || !validLowerHex64(e.SHA256) {
			return UpdateInputBinding{}, fmt.Errorf("%w: an update input file has no valid content digest", ErrInvalid)
		}
		out.Entries = append(out.Entries, be)
	}
	sort.Slice(out.Entries, func(i, j int) bool { return out.Entries[i].Path < out.Entries[j].Path })
	for i := 1; i < len(out.Entries); i++ {
		if out.Entries[i].Path == out.Entries[i-1].Path {
			return UpdateInputBinding{}, fmt.Errorf("%w: duplicate update input binding path", ErrInvalid)
		}
	}
	out.SHA256 = updateInputBindingDigest(out.Entries)
	return out, nil
}

// CheckUpdateInputBinding re-derives the canonical binding from freshly read
// input entries and requires it to equal the frozen plan binding item by item.
// It never skips hashing: callers must pass entries re-read from the real
// inputs. A mismatch returns ErrUpdateInputChanged.
func CheckUpdateInputBinding(binding *UpdateInputBinding, entries []UpdateInputEntry) error {
	if binding == nil {
		return fmt.Errorf("%w: update input binding is missing", ErrInvalid)
	}
	actual, err := UpdateInputBindingFromEntries(entries)
	if err != nil {
		return err
	}
	if binding.SHA256 != actual.SHA256 || len(binding.Entries) != len(actual.Entries) {
		return fmt.Errorf("%w: update input tree changed after the plan was approved", ErrUpdateInputChanged)
	}
	for i := range actual.Entries {
		if binding.Entries[i] != actual.Entries[i] {
			return fmt.Errorf("%w: update input %q changed after the plan was approved", ErrUpdateInputChanged, actual.Entries[i].Path)
		}
	}
	return nil
}

// validateUpdateInputBinding checks the frozen binding's pure invariants: it
// is required exactly when the spec carries inputs, its digest matches its
// entries, every top-level input is pinned verbatim and every recursive member
// maps under exactly one top-level directory input with the same relative
// suffix in both the source tree and the archive mapping.
func validateUpdateInputBinding(b *UpdateInputBinding, inputs []UpdateInput) error {
	if len(inputs) == 0 {
		if b != nil {
			return fmt.Errorf("%w: an update without inputs must not carry an input binding", ErrInvalid)
		}
		return nil
	}
	if b == nil {
		return fmt.Errorf("%w: update inputs require a frozen input binding", ErrInvalid)
	}
	if len(b.Entries) < len(inputs) {
		return fmt.Errorf("%w: the input binding does not cover every update input", ErrInvalid)
	}
	if !validLowerHex64(b.SHA256) {
		return fmt.Errorf("%w: update input binding digest is invalid", ErrInvalid)
	}
	if updateInputBindingDigest(b.Entries) != b.SHA256 {
		return fmt.Errorf("%w: update input binding digest does not match its entries", ErrInvalid)
	}
	byPath := make(map[string]UpdateInputBindingEntry, len(b.Entries))
	for i, e := range b.Entries {
		if i > 0 && b.Entries[i-1].Path >= e.Path {
			return fmt.Errorf("%w: update input binding entries are not strictly sorted by path", ErrInvalid)
		}
		if err := ValidateUpdatePath(e.Path); err != nil {
			return fmt.Errorf("update input binding: %w", err)
		}
		if err := validateAbsPath("update input", e.Source); err != nil {
			return fmt.Errorf("update input binding: %w", err)
		}
		if !validUpdateIdentity(e.Identity) {
			return fmt.Errorf("%w: an update input binding entry has no valid stable identity", ErrInvalid)
		}
		if !validUpdateIdentity(e.ParentIdentity) {
			return fmt.Errorf("%w: an update input binding entry has no valid parent identity", ErrInvalid)
		}
		if e.Directory {
			if e.Size != 0 || e.CRC32 != 0 || e.SHA256 != "" {
				return fmt.Errorf("%w: a directory input binding entry must not carry content", ErrInvalid)
			}
		} else if e.Size < 0 || !validLowerHex64(e.SHA256) {
			return fmt.Errorf("%w: an update input binding file has an invalid size or digest", ErrInvalid)
		}
		byPath[e.Path] = e
	}
	top := make(map[string]UpdateInputBindingEntry, len(inputs))
	topDirs := make(map[string]UpdateInputBindingEntry, len(inputs))
	for _, in := range inputs {
		e, ok := byPath[in.Path]
		if !ok || e.Source != in.Source {
			return fmt.Errorf("%w: the input binding does not pin the top-level input %q", ErrInvalid, in.Path)
		}
		top[in.Path] = e
		if e.Directory {
			topDirs[in.Path] = e
		}
	}
	// Match each non-top member against the top-level directory inputs that
	// are its ancestors. Walking the path's ancestors (at most its depth) and
	// looking them up in topDirs is O(entries * depth) instead of scanning
	// every top-level input for every member. A member is accepted when any
	// top-level directory ancestor has a matching source prefix and relative
	// suffix; nested/overlapping top inputs are therefore not decided by the
	// first or longest ancestor alone.
	for _, e := range b.Entries {
		if _, isTop := top[e.Path]; isTop {
			continue
		}
		matched := false
		related := false
		for ancestor := updateParentPath(e.Path); ancestor != ""; ancestor = updateParentPath(ancestor) {
			t, ok := topDirs[ancestor]
			if !ok {
				continue
			}
			related = true
			pathPrefix := ancestor + "/"
			srcPrefix := t.Source + string(filepath.Separator)
			if !strings.HasPrefix(e.Source, srcPrefix) {
				continue
			}
			if strings.TrimPrefix(e.Path, pathPrefix) != filepath.ToSlash(strings.TrimPrefix(e.Source, srcPrefix)) {
				continue
			}
			matched = true
			break
		}
		if matched {
			continue
		}
		if related {
			return fmt.Errorf("%w: the input binding maps %q to a different archive member", ErrInvalid, e.Source)
		}
		return fmt.Errorf("%w: the input binding contains a member %q outside the top-level inputs", ErrInvalid, e.Path)
	}
	return nil
}

// Validate checks the frozen update spec's pure invariants. Source and target
// identities are opaque pinned strings validated for basic shape here; the
// enginehost Plan computes and verifies them.
func (s UpdateSpec) Validate() error {
	if err := validateUpdatePasswordSpec(s.PasswordMode, s.Cipher, s.EncryptHeaders); err != nil {
		return err
	}
	if !updateHasActions(s.Inputs, s.DeleteIndices, s.Renames, s.Copies, s.Comments) {
		if s.PasswordMode != UpdatePasswordNone && s.PasswordMode != UpdatePasswordSet {
			return fmt.Errorf("%w: an update needs inputs, an explicit delete, rename, copy or comment, or a password change", ErrInvalid)
		}
		if s.Mode != "" {
			return fmt.Errorf("%w: update mode requires inputs", ErrInvalid)
		}
	} else if err := validateUpdateActionsMode(s.Mode, s.Inputs, s.DeleteIndices, s.Renames, s.Copies, s.Comments, true); err != nil {
		return err
	}
	if err := validateUpdateInputBinding(s.InputBinding, s.Inputs); err != nil {
		return err
	}
	if !validLowerHex64(s.SourceSHA256) {
		return fmt.Errorf("%w: update source SHA-256 is invalid", ErrInvalid)
	}
	if s.SourceSize <= 0 {
		return fmt.Errorf("%w: update source size must be positive", ErrInvalid)
	}
	if s.TargetIdentity == "" || s.TargetIdentity != strings.TrimSpace(s.TargetIdentity) || strings.ContainsAny(s.TargetIdentity, "\x00\r\n") {
		return fmt.Errorf("%w: update target identity is invalid", ErrInvalid)
	}
	if s.TargetRootIdentity == "" || s.TargetRootIdentity != strings.TrimSpace(s.TargetRootIdentity) || strings.ContainsAny(s.TargetRootIdentity, "\x00\r\n") {
		return fmt.Errorf("%w: update target root identity is invalid", ErrInvalid)
	}
	return nil
}

// CompareUpdateTimes mirrors 7-Zip's MyCompareTime and GetItem_MTime for one
// old archive item and one disk input. It returns the SDK sign of
// disk-minus-archive (-1 older, 0 equal, +1 newer). It never uses a millisecond
// or second tolerance; precision comes from the per-item raw values and the
// archive FileTimeType exactly as the Core does.
func CompareUpdateTimes(old UpdateOldEntry, input UpdateInputEntry, summary UpdateMetadataSummary) (int, error) {
	if !old.HasMTime {
		return 0, nil
	}
	if old.MTimePrec > 25 {
		return 0, fmt.Errorf("%w: item mtime precision is out of range", ErrInvalid)
	}
	if old.MTimeNs100 >= 100 {
		return 0, fmt.Errorf("%w: item mtime sub-100ns value is out of range", ErrInvalid)
	}
	if old.MTimePrec == 0 && old.MTimeNs100 != 0 {
		return 0, fmt.Errorf("%w: item mtime precision is zero with sub-100ns value", ErrInvalid)
	}
	if input.MTimeNano < math.MinInt64 || input.MTimeNano > math.MaxInt64 {
		return 0, fmt.Errorf("%w: input mtime is out of range", ErrInvalid)
	}
	prec := uint32(0)
	if summary.HasFileTimeType {
		mapped, err := updateFileTimeTypePrec(summary.FileTimeType)
		if err != nil {
			return 0, err
		}
		prec = mapped
	}
	if old.MTimePrec != 0 {
		prec = old.MTimePrec
	} else if old.HasTimeType {
		mapped, err := updateTimeTypePrec(old.TimeType)
		if err != nil {
			return 0, err
		}
		prec = mapped
	}
	a2 := updateArcTime{ft: old.MTimeFiletime, prec: uint16(minUint32(prec, 0xFFFF)), ns100: uint8(old.MTimeNs100)}
	a1 := updateArcTimeFromUnixNano(input.MTimeNano)
	return updateCompareTimes(prec, a1, a2), nil
}

func minUint32(a, b uint32) uint32 {
	if a < b {
		return a
	}
	return b
}

func updateFileTimeTypePrec(name string) (uint32, error) {
	switch name {
	case UpdateTimeTypeWindows:
		return 0, nil
	case UpdateTimeTypeUnix:
		return 1, nil
	case UpdateTimeTypeDOS:
		return 2, nil
	case UpdateTimeType1ns:
		return 3, nil
	case UpdateTimeTypeUnknown, "":
		return 0xFFFFFFFF, nil
	}
	return 0, fmt.Errorf("%w: invalid archive file time type", ErrInvalid)
}

func updateTimeTypePrec(name string) (uint32, error) {
	switch name {
	case UpdateTimeTypeWindows:
		// OpenArchive::GetItem_MTime maps kWindows to 100ns (prec 23).
		return 23, nil
	case UpdateTimeTypeUnix:
		return 1, nil
	case UpdateTimeTypeDOS:
		return 2, nil
	case UpdateTimeType1ns:
		return 3, nil
	case UpdateTimeTypeUnknown, "":
		// GetItem_MTime stores the raw enum value; -1 (kNotDefined) or a
		// value above 25 is mapped to 100ns by MyCompareTime below.
		return 0xFFFF, nil
	}
	return 0, fmt.Errorf("%w: invalid item time type", ErrInvalid)
}

type updateArcTime struct {
	ft    uint64
	prec  uint16
	ns100 uint8
}

func updateArcTimeFromUnixNano(ns int64) updateArcTime {
	sec := ns / 1_000_000_000
	nsec := ns % 1_000_000_000
	if nsec < 0 {
		nsec += 1_000_000_000
		sec--
	}
	ticks := uint64(sec+unixTimeOffset)*10_000_000 + uint64(nsec/100)
	if runtime.GOOS == "windows" {
		return updateArcTime{ft: ticks, prec: 23}
	}
	return updateArcTime{ft: ticks, prec: 25, ns100: uint8(nsec % 100)}
}

const (
	unixTimeOffset          = int64(11644473600)
	updateDosLowTime        = uint32(0x210000)
	updateDosHighTime       = uint32(0xFF9FBF7D)
	updateFileTimeStartYear = 1601
	updateDosTimeStartYear  = 1980
)

func updateDosTime(a updateArcTime) uint32 {
	ft := a.ft
	if (a.prec == 24 || a.prec == 25) && a.ns100 != 0 && ft%20_000_000 == 0 {
		ft++
	}
	secs := (ft + (20_000_000 - 1)) / 10_000_000
	if secs < uint64(unixTimeOffset+315532800) { // before 1980-01-01 UTC
		return updateDosLowTime
	}
	if secs > uint64(unixTimeOffset+4354819199) { // after 2107-12-31 UTC
		return updateDosHighTime
	}
	t := time.Unix(int64(secs)-unixTimeOffset, 0).UTC()
	year := t.Year()
	if year < updateDosTimeStartYear {
		return updateDosLowTime
	}
	y := year - updateDosTimeStartYear
	if y >= 128 {
		return updateDosHighTime
	}
	sec := t.Second() >> 1
	return uint32(y)<<25 | uint32(t.Month())<<21 | uint32(t.Day())<<16 | uint32(t.Hour())<<11 | uint32(t.Minute())<<5 | uint32(sec)
}

func updateFileTimeToUnix64(ft uint64) int64 {
	return int64(ft/10_000_000) - unixTimeOffset
}

func updateFileTimeToUnix32(ft uint64) uint32 {
	win := ft / 10_000_000
	if win < uint64(unixTimeOffset) {
		return 0
	}
	win -= uint64(unixTimeOffset)
	if win > 0xFFFFFFFF {
		return 0xFFFFFFFF
	}
	return uint32(win)
}

func updateCompareTimes(prec uint32, a1, a2 updateArcTime) int {
	if a2.prec != 0 {
		prec = uint32(a2.prec)
	}
	if prec == 2 { // DOS
		return updateCompareU32(updateDosTime(a1), updateDosTime(a2))
	}
	if prec == 1 { // Unix
		u2 := updateFileTimeToUnix64(a2.ft)
		if u2 == 0 || u2 == int64(0xFFFFFFFF) {
			return updateCompareU32(updateFileTimeToUnix32(a1.ft), uint32(u2))
		}
		return updateCompareI64(updateFileTimeToUnix64(a1.ft), u2)
	}
	switch {
	case prec == 0:
		prec = 16 + 7
	case prec == 3:
		prec = 16 + 9
	case prec < 16:
		prec = 16
	case prec > 16+9:
		prec = 16 + 7
	}
	if prec > uint32(a1.prec) && a1.prec >= 16 {
		prec = uint32(a1.prec)
	}
	numDigits := int(prec - 16)
	if numDigits >= 7 {
		if cmp := updateCompareU64(a1.ft, a2.ft); cmp != 0 || numDigits == 7 {
			return cmp
		}
		return updateCompareU32(uint32(a1.ns100), uint32(a2.ns100))
	}
	d := uint64(1)
	for k := numDigits; k < 7; k++ {
		d *= 10
	}
	v1 := a1.ft / d * d
	v2 := a2.ft / d * d
	return updateCompareU64(v1, v2)
}

func updateCompareU32(a, b uint32) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func updateCompareI64(a, b int64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func updateCompareU64(a, b uint64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func validateOldEntries(old []UpdateOldEntry) error {
	seen := make(map[string]struct{}, len(old))
	neutral := make(map[string]string, len(old))
	for i, e := range old {
		if e.Index != uint32(i) {
			return fmt.Errorf("%w: old archive indices must be sequential", ErrInvalid)
		}
		if err := ValidateUpdatePath(e.Path); err != nil {
			return fmt.Errorf("old entry %d: %w", i, err)
		}
		if e.Directory && e.LinkTarget != "" {
			return fmt.Errorf("%w: directory entry carries a link target", ErrInvalid)
		}
		if _, dup := seen[e.Path]; dup {
			return fmt.Errorf("%w: duplicate old archive path", ErrInvalid)
		}
		seen[e.Path] = struct{}{}
		key := updateNeutralPath(e.Path)
		if prev, dup := neutral[key]; dup {
			return fmt.Errorf("%w: old archive paths collide: %q and %q", ErrInvalid, prev, e.Path)
		}
		neutral[key] = e.Path
		if i > 0 {
			if e.HasFileTimeType != old[0].HasFileTimeType || e.FileTimeType != old[0].FileTimeType {
				return fmt.Errorf("%w: old archive file time type is inconsistent", ErrInvalid)
			}
		}
	}
	return nil
}

func validateInputEntries(inputs []UpdateInputEntry) error {
	neutral := make(map[string]string, len(inputs))
	exact := make(map[string]struct{}, len(inputs))
	for _, in := range inputs {
		if err := ValidateUpdatePath(in.Path); err != nil {
			return err
		}
		if _, dup := exact[in.Path]; dup {
			return fmt.Errorf("%w: duplicate input archive path", ErrInvalid)
		}
		exact[in.Path] = struct{}{}
		key := updateNeutralPath(in.Path)
		if prev, dup := neutral[key]; dup {
			return fmt.Errorf("%w: input archive paths collide: %q and %q", ErrInvalid, prev, in.Path)
		}
		neutral[key] = in.Path
		if !in.Directory {
			if in.Size < 0 || in.SHA256 == "" {
				return fmt.Errorf("%w: an input file has no content digest", ErrInvalid)
			}
		}
	}
	return nil
}

type updatePairState int

const (
	updatePairNotMasked updatePairState = iota
	updatePairOnlyInArchive
	updatePairOnlyOnDisk
	updatePairNewInArchive
	updatePairOldInArchive
	updatePairSameFiles
	updatePairUnknownNewer
)

type updateAction int

const (
	updateActionIgnore updateAction = iota
	updateActionCopy
	updateActionCompress
)

func updateModeAction(mode UpdateMode, state updatePairState) updateAction {
	// Mirror UpdateAction.cpp: state order is NotMasked, OnlyInArchive,
	// OnlyOnDisk, NewInArchive, OldInArchive, SameFiles, UnknowNewerFiles.
	var set [7]updateAction
	switch mode {
	case UpdateAddAndReplace:
		set = [7]updateAction{updateActionCopy, updateActionCopy, updateActionCompress, updateActionCompress, updateActionCompress, updateActionCompress, updateActionCompress}
	case UpdateUpdateAndAdd:
		set = [7]updateAction{updateActionCopy, updateActionCopy, updateActionCompress, updateActionCopy, updateActionCompress, updateActionCopy, updateActionCompress}
	case UpdateFreshen:
		set = [7]updateAction{updateActionCopy, updateActionCopy, updateActionIgnore, updateActionCopy, updateActionCompress, updateActionCopy, updateActionCompress}
	case UpdateSynchronize:
		set = [7]updateAction{updateActionCopy, updateActionIgnore, updateActionCompress, updateActionCopy, updateActionCompress, updateActionCopy, updateActionCompress}
	default:
		return updateActionIgnore
	}
	return set[state]
}

// ResolveUpdate is the pure action-set resolver. It reads only old index
// metadata, the host-expanded input tree and the frozen spec; it never touches
// the filesystem. It mirrors the SDK pair-state table and delete/rename
// cascades. Inputs and explicit actions are mutually exclusive.
func ResolveUpdate(old []UpdateOldEntry, inputs []UpdateInputEntry, spec UpdateSpec) (UpdateResolved, error) {
	if len(spec.Copies) > 0 {
		return UpdateResolved{}, fmt.Errorf("%w: copies are executed by the whole-archive rebuild, not by a single update step", ErrUnsupported)
	}
	if err := validateUpdateActions(spec.Mode, spec.Inputs, spec.DeleteIndices, spec.Renames, nil, spec.Comments); err != nil {
		return UpdateResolved{}, err
	}
	if err := validateOldEntries(old); err != nil {
		return UpdateResolved{}, err
	}
	if err := validateInputEntries(inputs); err != nil {
		return UpdateResolved{}, err
	}
	if len(spec.Inputs) > 0 {
		return resolveUpdateInputs(old, inputs, spec)
	}
	return resolveUpdateExplicit(old, spec)
}

func resolveUpdateInputs(old []UpdateOldEntry, inputs []UpdateInputEntry, spec UpdateSpec) (UpdateResolved, error) {
	oldByPath := make(map[string]UpdateOldEntry, len(old))
	oldByNeutral := make(map[string]string, len(old))
	oldDirs := make(map[string]bool, len(old))
	for _, e := range old {
		oldByPath[e.Path] = e
		oldByNeutral[updateNeutralPath(e.Path)] = e.Path
		if e.Directory {
			oldDirs[e.Path] = true
		}
	}
	inputByPath := make(map[string]UpdateInputEntry, len(inputs))
	inputByNeutral := make(map[string]string, len(inputs))
	inputDirs := make(map[string]bool, len(inputs))
	for _, e := range inputs {
		inputByPath[e.Path] = e
		inputByNeutral[updateNeutralPath(e.Path)] = e.Path
		if e.Directory {
			inputDirs[e.Path] = true
		}
	}
	// Every top-level input must be represented in the expanded tree. The
	// directory bit is obtained from that tree, not guessed from a path.
	type scope struct {
		path  string
		isDir bool
	}
	scopes := make([]scope, 0, len(spec.Inputs))
	for _, in := range spec.Inputs {
		entry, ok := inputByPath[in.Path]
		if !ok {
			return UpdateResolved{}, fmt.Errorf("%w: an update input has no expanded entry", ErrInvalid)
		}
		if entry.Source != in.Source {
			return UpdateResolved{}, fmt.Errorf("%w: an update input source does not match its expanded entry", ErrInvalid)
		}
		scopes = append(scopes, scope{path: in.Path, isDir: entry.Directory})
	}
	// Reject neutral conflicts between old and input trees except an exact
	// same-kind pair. Different spellings are never silently merged.
	for _, in := range inputs {
		key := updateNeutralPath(in.Path)
		if oldPath, ok := oldByNeutral[key]; ok {
			if oldPath != in.Path {
				return UpdateResolved{}, fmt.Errorf("%w: input path %q collides with old path %q", ErrUpdatePathConflict, in.Path, oldPath)
			}
			oldEntry := oldByPath[oldPath]
			if oldEntry.Directory != in.Directory {
				return UpdateResolved{}, fmt.Errorf("%w: input path %q has a different kind from the old entry", ErrUpdatePathConflict, in.Path)
			}
		}
		if other, ok := inputByNeutral[key]; ok && other != in.Path {
			return UpdateResolved{}, fmt.Errorf("%w: input path %q collides with input path %q", ErrUpdatePathConflict, in.Path, other)
		}
	}
	// Parent convention and file-as-parent checks for the input tree.
	for _, in := range inputs {
		parent := updateParentPath(in.Path)
		if parent != "" {
			ok := oldDirs[parent] || inputDirs[parent]
			if !ok {
				return UpdateResolved{}, fmt.Errorf("%w: input %q needs an existing parent directory %q", ErrUnsupported, in.Path, parent)
			}
		}
		if !in.Directory {
			prefix := in.Path + "/"
			for _, o := range old {
				if strings.HasPrefix(o.Path, prefix) {
					return UpdateResolved{}, fmt.Errorf("%w: input file %q is an ancestor of old path %q", ErrUpdatePathConflict, in.Path, o.Path)
				}
			}
			for _, other := range inputs {
				if other.Path != in.Path && strings.HasPrefix(other.Path, prefix) {
					return UpdateResolved{}, fmt.Errorf("%w: input file %q is an ancestor of input path %q", ErrUpdatePathConflict, in.Path, other.Path)
				}
			}
		}
	}
	summary := UpdateMetadataSummary{}
	if len(old) > 0 {
		summary.HasFileTimeType = old[0].HasFileTimeType
		summary.FileTimeType = old[0].FileTimeType
	}
	out := UpdateResolved{Expected: make(map[string]UpdateExpectedEntry, len(old)+len(inputs))}
	addOld := func(oldEntry UpdateOldEntry) {
		idx := oldEntry.Index
		out.Expected[oldEntry.Path] = expectedFromOld(oldEntry, oldEntry.Path, &idx)
	}
	addInput := func(in UpdateInputEntry) {
		out.Expected[in.Path] = expectedFromInput(in)
	}
	// Old entries are processed in archive order. A matched pair uses the
	// exact pair-state table; an old-only entry is censored (or in scope for
	// synchronize) and handled by the mode's action table.
	for _, oldEntry := range old {
		in, matched := inputByPath[oldEntry.Path]
		if matched {
			if in.Directory != oldEntry.Directory {
				return UpdateResolved{}, fmt.Errorf("%w: input path %q has a different kind from the old entry", ErrUpdatePathConflict, oldEntry.Path)
			}
			comp := 0
			if oldEntry.HasMTime {
				var err error
				comp, err = CompareUpdateTimes(oldEntry, in, summary)
				if err != nil {
					return UpdateResolved{}, err
				}
			}
			state := updatePairUnknownNewer
			switch {
			case comp < 0:
				state = updatePairNewInArchive
			case comp > 0:
				state = updatePairOldInArchive
			case oldEntry.HasSize && oldEntry.Size == in.Size:
				state = updatePairSameFiles
			default:
				state = updatePairUnknownNewer
			}
			action := updateModeAction(spec.Mode, state)
			switch action {
			case updateActionCopy:
				addOld(oldEntry)
			case updateActionCompress:
				addInput(in)
			default:
				return UpdateResolved{}, fmt.Errorf("%w: update action set cannot ignore a matched pair", ErrInvalid)
			}
			continue
		}
		inScope := false
		if spec.Mode == UpdateSynchronize {
			for _, s := range scopes {
				if oldEntry.Path == s.path || (s.isDir && strings.HasPrefix(oldEntry.Path, s.path+"/")) {
					inScope = true
					break
				}
			}
		}
		state := updatePairOnlyInArchive
		if spec.Mode == UpdateSynchronize && !inScope {
			state = updatePairNotMasked
		}
		switch updateModeAction(spec.Mode, state) {
		case updateActionCopy:
			addOld(oldEntry)
		case updateActionIgnore:
		default:
			return UpdateResolved{}, fmt.Errorf("%w: update action set cannot compress an old-only entry", ErrInvalid)
		}
	}
	for _, in := range inputs {
		if _, matched := oldByPath[in.Path]; matched {
			continue
		}
		state := updatePairOnlyOnDisk
		switch updateModeAction(spec.Mode, state) {
		case updateActionCompress:
			addInput(in)
		case updateActionIgnore:
		default:
			return UpdateResolved{}, fmt.Errorf("%w: update action set cannot copy an input-only entry", ErrInvalid)
		}
	}
	if err := checkExpectedPathKinds(out.Expected); err != nil {
		return UpdateResolved{}, err
	}
	out.RetainedOld = retainedOldIndices(out.Expected)
	out.FinalPaths = sortedExpectedPaths(out.Expected)
	return out, nil
}

func expectedFromOld(old UpdateOldEntry, path string, idx *uint32) UpdateExpectedEntry {
	return UpdateExpectedEntry{
		Path: path, Directory: old.Directory, LinkTarget: old.LinkTarget,
		FromOldIndex: idx, FromOldPath: old.Path,
		Size: old.Size, HasSize: old.HasSize, CRC32: old.CRC32, HasCRC: old.HasCRC,
		Encrypted: old.Encrypted, Method: old.Method,
		CommentState: old.CommentState, Comment: old.Comment,
		HasMTime: old.HasMTime, MTimeFiletime: old.MTimeFiletime, MTimePrec: old.MTimePrec,
		MTimeNs100: old.MTimeNs100, HasTimeType: old.HasTimeType, TimeType: old.TimeType,
		HasPosixMode: old.HasPosixMode, PosixMode: old.PosixMode,
		HasAttrib: old.HasAttrib, Attrib: old.Attrib,
	}
}

func expectedFromInput(in UpdateInputEntry) UpdateExpectedEntry {
	e := UpdateExpectedEntry{
		Path: in.Path, Directory: in.Directory, FromInputSource: in.Source,
		Size: in.Size, HasSize: !in.Directory, CRC32: in.CRC32, HasCRC: !in.Directory,
		SHA256: in.SHA256,
	}
	if in.Directory {
		e.Size, e.HasSize, e.CRC32, e.HasCRC, e.SHA256 = 0, false, 0, false, ""
	}
	return e
}

func retainedOldIndices(expected map[string]UpdateExpectedEntry) []uint32 {
	out := make([]uint32, 0)
	for _, e := range expected {
		if e.FromOldIndex != nil {
			out = append(out, *e.FromOldIndex)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	// Copies reuse one old index for several final paths; the old index is
	// decoded once, so the retained set is unique.
	uniq := out[:0]
	for i, idx := range out {
		if i == 0 || idx != out[i-1] {
			uniq = append(uniq, idx)
		}
	}
	return uniq
}

func sortedExpectedPaths(expected map[string]UpdateExpectedEntry) []string {
	out := make([]string, 0, len(expected))
	for p := range expected {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// checkExpectedPathKinds rejects a final path whose ancestor is a file or link.
func checkExpectedPathKinds(expected map[string]UpdateExpectedEntry) error {
	for p, e := range expected {
		parent := updateParentPath(p)
		for parent != "" {
			if anc, ok := expected[parent]; ok && !anc.Directory {
				return fmt.Errorf("%w: final path %q is below a file or link %q", ErrUpdatePathConflict, p, parent)
			}
			parent = updateParentPath(parent)
		}
		_ = e
	}
	return nil
}

func resolveUpdateExplicit(old []UpdateOldEntry, spec UpdateSpec) (UpdateResolved, error) {
	n := len(old)
	if len(spec.Comments) > 1 {
		return UpdateResolved{}, fmt.Errorf("%w: multiple item comments are not available in this host path; they are reserved for the advanced update task", ErrUnsupported)
	}
	deleted := make([]bool, n)
	deleteSet := make(map[uint32]bool, len(spec.DeleteIndices))
	for _, idx := range spec.DeleteIndices {
		if idx >= uint32(n) {
			return UpdateResolved{}, fmt.Errorf("%w: delete index is out of range", ErrInvalid)
		}
		if deleted[idx] {
			return UpdateResolved{}, fmt.Errorf("%w: duplicate delete index", ErrInvalid)
		}
		deleted[idx] = true
		deleteSet[idx] = true
	}
	for i := 0; i < n; i++ {
		if !deleted[i] || !old[i].Directory {
			continue
		}
		prefix := old[i].Path + "/"
		for j := 0; j < n; j++ {
			if j != i && strings.HasPrefix(old[j].Path, prefix) {
				deleted[j] = true
			}
		}
	}
	hasTarget := make([]bool, n)
	targetNames := make([]string, n)
	mainRename := make([]bool, n)
	for _, rn := range spec.Renames {
		if rn.Index >= uint32(n) {
			return UpdateResolved{}, fmt.Errorf("%w: rename index is out of range", ErrInvalid)
		}
		if deleted[rn.Index] {
			return UpdateResolved{}, fmt.Errorf("%w: a deleted archive item cannot be renamed", ErrInvalid)
		}
		if hasTarget[rn.Index] {
			return UpdateResolved{}, fmt.Errorf("%w: duplicate rename index", ErrInvalid)
		}
		if err := ValidateUpdatePath(rn.Path); err != nil {
			return UpdateResolved{}, err
		}
		targetNames[rn.Index] = rn.Path
		hasTarget[rn.Index] = true
		mainRename[rn.Index] = true
	}
	for i := 0; i < n; i++ {
		if !mainRename[i] || !old[i].Directory {
			continue
		}
		prefix := old[i].Path + "/"
		for j := 0; j < n; j++ {
			if j == i || deleted[j] || !strings.HasPrefix(old[j].Path, prefix) {
				continue
			}
			if hasTarget[j] {
				return UpdateResolved{}, fmt.Errorf("%w: renaming a folder and one of its children together is ambiguous", ErrUpdatePathConflict)
			}
			expanded := targetNames[i] + strings.TrimPrefix(old[j].Path, old[i].Path)
			if err := ValidateUpdatePath(expanded); err != nil {
				return UpdateResolved{}, fmt.Errorf("expanded rename target: %w", err)
			}
			targetNames[j] = expanded
			hasTarget[j] = true
		}
	}
	commentByIndex := make(map[uint32]string, len(spec.Comments))
	for _, cm := range spec.Comments {
		if cm.Index >= uint32(n) {
			return UpdateResolved{}, fmt.Errorf("%w: comment index is out of range", ErrInvalid)
		}
		if deleted[cm.Index] {
			return UpdateResolved{}, fmt.Errorf("%w: a deleted archive item cannot be commented", ErrInvalid)
		}
		if err := updateValidComment(cm.Comment); err != nil {
			return UpdateResolved{}, err
		}
		commentByIndex[cm.Index] = cm.Comment
	}
	out := UpdateResolved{
		Expected:     make(map[string]UpdateExpectedEntry),
		WireDelete:   append([]uint32(nil), spec.DeleteIndices...),
		WireRenames:  append([]UpdateRename(nil), spec.Renames...),
		WireComments: append([]UpdateComment(nil), spec.Comments...),
	}
	finalKind := make(map[string]struct{}, n)
	for i, oldEntry := range old {
		if deleted[i] {
			continue
		}
		final := oldEntry.Path
		if hasTarget[i] {
			final = targetNames[i]
		}
		if err := ValidateUpdatePath(final); err != nil {
			return UpdateResolved{}, err
		}
		key := updateNeutralPath(final)
		if _, dup := finalKind[key]; dup {
			return UpdateResolved{}, fmt.Errorf("%w: update would create duplicate archive path %q", ErrUpdatePathConflict, final)
		}
		finalKind[key] = struct{}{}
		idx := oldEntry.Index
		exp := expectedFromOld(oldEntry, final, &idx)
		if comment, ok := commentByIndex[oldEntry.Index]; ok {
			exp.CommentState = MetadataCommentPresent
			exp.Comment = comment
		}
		out.Expected[final] = exp
	}
	// The map above is keyed by final spelling; check neutral collisions and
	// ancestor file/link conflicts against the final tree.
	if err := checkExpectedFinalCollisions(out.Expected); err != nil {
		return UpdateResolved{}, err
	}
	out.RetainedOld = retainedOldIndices(out.Expected)
	out.FinalPaths = sortedExpectedPaths(out.Expected)
	return out, nil
}

func checkExpectedFinalCollisions(expected map[string]UpdateExpectedEntry) error {
	seen := make(map[string]string, len(expected))
	for p := range expected {
		key := updateNeutralPath(p)
		if prev, dup := seen[key]; dup {
			return fmt.Errorf("%w: final paths collide: %q and %q", ErrUpdatePathConflict, prev, p)
		}
		seen[key] = p
	}
	return checkExpectedPathKinds(expected)
}

// BindUpdateOldContent fills the old-entry SHA-256/size from the independent
// decode of the old snapshot. It requires the decoded tree to cover exactly
// RetainedOld and to agree with every old entry's path/kind/link/declared
// size/CRC. It does not read any content bytes itself.
func BindUpdateOldContent(res *UpdateResolved, decoded map[uint32]UpdateDecodedEntry) error {
	if res == nil {
		return fmt.Errorf("%w: update resolution is missing", ErrInvalid)
	}
	retained := make(map[uint32]struct{}, len(res.RetainedOld))
	for _, idx := range res.RetainedOld {
		retained[idx] = struct{}{}
	}
	for idx := range decoded {
		if _, ok := retained[idx]; !ok {
			return fmt.Errorf("%w: decoded old entry %d is not retained", ErrInvalid, idx)
		}
	}
	for path, exp := range res.Expected {
		if exp.FromOldIndex == nil {
			continue
		}
		idx := *exp.FromOldIndex
		d, ok := decoded[idx]
		if !ok {
			return fmt.Errorf("%w: old entry %d was not decoded", ErrInvalid, idx)
		}
		if d.Path != exp.FromOldPath || exp.FromOldPath == "" {
			return fmt.Errorf("%w: decoded old entry path does not match the old archive path", ErrInvalid)
		}
		if d.Directory != exp.Directory {
			return fmt.Errorf("%w: decoded old entry kind differs from the old archive", ErrInvalid)
		}
		if exp.Directory {
			if d.LinkTarget != "" {
				return fmt.Errorf("%w: decoded old directory carries a link target", ErrInvalid)
			}
			exp.SHA256 = ""
			res.Expected[path] = exp
			continue
		}
		if exp.LinkTarget != "" {
			if d.LinkTarget != exp.LinkTarget {
				return fmt.Errorf("%w: decoded old link target differs from the old archive", ErrInvalid)
			}
			exp.SHA256 = ""
			res.Expected[path] = exp
			continue
		}
		if exp.HasSize && exp.Size != d.Size {
			return fmt.Errorf("%w: decoded old entry size differs from the declared size", ErrInvalid)
		}
		if exp.HasCRC && exp.CRC32 != d.CRC32 {
			return fmt.Errorf("%w: decoded old entry CRC differs from the declared CRC", ErrInvalid)
		}
		if d.SHA256 == "" {
			return fmt.Errorf("%w: decoded old entry has no content digest", ErrInvalid)
		}
		exp.Size = d.Size
		exp.HasSize = true
		exp.CRC32 = d.CRC32
		exp.HasCRC = true
		exp.SHA256 = d.SHA256
		exp.LinkTarget = d.LinkTarget
		res.Expected[path] = exp
	}
	for _, idx := range res.RetainedOld {
		if _, ok := decoded[idx]; !ok {
			return fmt.Errorf("%w: retained old entry %d was not decoded", ErrInvalid, idx)
		}
	}
	return nil
}

// ValidateUpdatePlan performs the pure Plan-time structural checks. It is the
// same path/collision validation ResolveUpdate uses, but for inputs it only
// sees the top-level entries the host stat'ed at Plan time.
func ValidateUpdatePlan(old []UpdateOldEntry, topInputs []UpdateInputEntry, spec UpdateSpec) error {
	if len(spec.Copies) > 0 {
		return fmt.Errorf("%w: copies are executed by the whole-archive rebuild, not by a single update step", ErrUnsupported)
	}
	if err := validateUpdateActions(spec.Mode, spec.Inputs, spec.DeleteIndices, spec.Renames, spec.Copies, spec.Comments); err != nil {
		return err
	}
	if err := validateOldEntries(old); err != nil {
		return err
	}
	// Top-level Plan inputs do not carry content digests yet; ResolveUpdate's
	// full Run-time input tree is validated by validateInputEntries there.
	if len(spec.Inputs) > 0 {
		if len(topInputs) != len(spec.Inputs) {
			return fmt.Errorf("%w: every update input needs one top-level stat entry", ErrInvalid)
		}
		// Reuse the input-mode structure checks without needing time or hashes:
		// resolve with only top-level inputs and ignore the resulting Expected
		// map. Parent/file-ancestor checks are performed there.
		if _, err := resolveUpdateInputs(old, topInputs, spec); err != nil {
			return err
		}
		return nil
	}
	if _, err := resolveUpdateExplicit(old, spec); err != nil {
		return err
	}
	return nil
}

// --- whole-archive rebuild resolution -------------------------------------

// UpdateCipher names the effective cipher of one archive item as the host can
// observe it from the inspect listing. It is used for keep-mode fidelity gates
// and for output verification; it is never a key.
type UpdateCipher string

const (
	UpdateCipherPlain     UpdateCipher = "plain"
	UpdateCipher7zAES     UpdateCipher = "7zAES"
	UpdateCipherAES128    UpdateCipher = "AES-128"
	UpdateCipherAES192    UpdateCipher = "AES-192"
	UpdateCipherAES256    UpdateCipher = "AES-256"
	UpdateCipherZipCrypto UpdateCipher = "ZipCrypto"
	UpdateCipherUnknown   UpdateCipher = "unknown"
)

// ClassifyUpdateItemCipher maps one item's inspect method and encrypted bit to
// the cipher a rebuild must preserve (keep) or replace (none/set).
func ClassifyUpdateItemCipher(format Format, method string, encrypted bool) UpdateCipher {
	if !encrypted {
		return UpdateCipherPlain
	}
	upper := strings.ToUpper(method)
	switch {
	case strings.Contains(upper, "AES-128"):
		return UpdateCipherAES128
	case strings.Contains(upper, "AES-192"):
		return UpdateCipherAES192
	case strings.Contains(upper, "AES-256"):
		return UpdateCipherAES256
	case strings.Contains(upper, "ZIPCRYPTO"):
		return UpdateCipherZipCrypto
	case format == Format7z && strings.Contains(upper, "7ZAES"):
		return UpdateCipher7zAES
	case format == Format7z && strings.Contains(upper, "AES"):
		// 7z implements AES-256 only; a generic AES method name is still
		// AES-256 for that handler.
		return UpdateCipher7zAES
	}
	return UpdateCipherUnknown
}

// UpdateEncryptionProfile summarizes the old archive's encryption for Plan/Run
// fidelity checks. It carries no key material.
type UpdateEncryptionProfile struct {
	HeaderEncrypted bool
	Encrypted       bool
	Plain           bool
	AES128          bool
	AES192          bool
	AES256          bool
	ZipCrypto       bool
	Unknown         bool
}

// ClassifyUpdateEncryption classifies the whole old archive. For 7z, zero-length
// plain items are an inherent representation (the handler cannot encrypt a
// stream-less item) and do not count as mixed plain content; ZIP keeps the
// strict rule. headerEncrypted is the Plan/Run fact that opening the archive
// required a source password before any item was read (7z header encryption;
// for ZIP it means an unsupported encrypted central directory).
func ClassifyUpdateEncryption(format Format, old []UpdateOldEntry, headerEncrypted bool) UpdateEncryptionProfile {
	p := UpdateEncryptionProfile{HeaderEncrypted: headerEncrypted}
	for _, e := range old {
		if e.Directory {
			if e.Encrypted {
				p.Encrypted, p.Unknown = true, true
			}
			continue
		}
		if e.Encrypted {
			p.Encrypted = true
			switch ClassifyUpdateItemCipher(format, e.Method, true) {
			case UpdateCipherAES128:
				p.AES128 = true
			case UpdateCipherAES192:
				p.AES192 = true
			case UpdateCipherAES256, UpdateCipher7zAES:
				p.AES256 = true
			case UpdateCipherZipCrypto:
				p.ZipCrypto = true
			default:
				p.Unknown = true
			}
			continue
		}
		if format == Format7z && e.HasSize && e.Size == 0 {
			continue
		}
		p.Plain = true
	}
	return p
}

// KeepUnsupported reports why PasswordMode keep cannot faithfully preserve this
// archive's per-item encryption, or nil when it can. It never silently upgrades
// or decrypts.
func (p UpdateEncryptionProfile) KeepUnsupported(format Format) error {
	if p.Unknown {
		return fmt.Errorf("%w: the archive uses an encryption cipher this rebuild can not faithfully preserve; use password mode none or set", ErrUnsupported)
	}
	if p.AES128 || p.AES192 {
		return fmt.Errorf("%w: the archive uses AES-128/AES-192, which the rebuild can not preserve faithfully; use password mode none or set (AES-256)", ErrUnsupported)
	}
	if p.AES256 && p.ZipCrypto {
		return fmt.Errorf("%w: the archive mixes AES and ZipCrypto items, which the rebuild can not preserve faithfully; use password mode none or set", ErrUnsupported)
	}
	if format == FormatZip && p.HeaderEncrypted {
		return fmt.Errorf("%w: an encrypted ZIP central directory can not be preserved by the rebuild", ErrUnsupported)
	}
	if p.Encrypted && p.Plain {
		return fmt.Errorf("%w: the archive mixes plain and encrypted items, which the rebuild can not preserve faithfully; use password mode none or set to make encryption uniform", ErrUnsupported)
	}
	if p.HeaderEncrypted && p.Plain {
		return fmt.Errorf("%w: a header-encrypted archive with plain items can not be preserved faithfully by the rebuild; use password mode none or set", ErrUnsupported)
	}
	return nil
}

// ResolveRebuild resolves the explicit whole-archive rebuild action set: delete
// and rename cascades, archive-internal copies (a file or link copies itself; a
// directory copies every archived descendant, deleted or not, mirroring the
// native rebuild plan) and final safe-path/collision checks. Old archive paths
// are not required to be safe when they are deleted or renamed to safe paths;
// every final path must be safe. Comments are applied by separate update steps
// and new inputs by a separate update step, so this resolver rejects both.
func ResolveRebuild(old []UpdateOldEntry, spec UpdateSpec) (UpdateResolved, error) {
	if len(spec.Inputs) > 0 {
		return UpdateResolved{}, fmt.Errorf("%w: the whole-archive rebuild takes no new inputs; add inputs with an update step", ErrUnsupported)
	}
	if len(spec.Comments) > 0 {
		return UpdateResolved{}, fmt.Errorf("%w: the whole-archive rebuild does not set item comments; apply comments with update steps", ErrUnsupported)
	}
	if len(spec.DeleteIndices) == 0 && len(spec.Renames) == 0 && len(spec.Copies) == 0 {
		// A pure password rebuild has no item actions; only none/set can ask
		// for one (keep alone changes nothing and is not a rebuild).
		if spec.PasswordMode != UpdatePasswordNone && spec.PasswordMode != UpdatePasswordSet {
			return UpdateResolved{}, fmt.Errorf("%w: a rebuild needs delete, rename, copy or a password change", ErrInvalid)
		}
	} else if err := validateUpdateActions("", nil, spec.DeleteIndices, spec.Renames, spec.Copies, nil); err != nil {
		return UpdateResolved{}, err
	}
	n := len(old)
	for i, e := range old {
		if e.Index != uint32(i) {
			return UpdateResolved{}, fmt.Errorf("%w: old archive indices must be sequential", ErrInvalid)
		}
		if e.Directory && e.LinkTarget != "" {
			return UpdateResolved{}, fmt.Errorf("%w: directory entry carries a link target", ErrInvalid)
		}
	}
	deleted := make([]bool, n)
	for _, idx := range spec.DeleteIndices {
		if idx >= uint32(n) {
			return UpdateResolved{}, fmt.Errorf("%w: delete index is out of range", ErrInvalid)
		}
		if deleted[idx] {
			return UpdateResolved{}, fmt.Errorf("%w: duplicate delete index", ErrInvalid)
		}
		deleted[idx] = true
	}
	for i := 0; i < n; i++ {
		if !deleted[i] || !old[i].Directory {
			continue
		}
		prefix := old[i].Path + "/"
		for j := 0; j < n; j++ {
			if j != i && !deleted[j] && strings.HasPrefix(old[j].Path, prefix) {
				deleted[j] = true
			}
		}
	}
	hasTarget := make([]bool, n)
	targetNames := make([]string, n)
	mainRename := make([]bool, n)
	for _, rn := range spec.Renames {
		if rn.Index >= uint32(n) {
			return UpdateResolved{}, fmt.Errorf("%w: rename index is out of range", ErrInvalid)
		}
		if deleted[rn.Index] {
			return UpdateResolved{}, fmt.Errorf("%w: a deleted archive item cannot be renamed", ErrInvalid)
		}
		if hasTarget[rn.Index] {
			return UpdateResolved{}, fmt.Errorf("%w: duplicate rename index", ErrInvalid)
		}
		if err := ValidateUpdatePath(rn.Path); err != nil {
			return UpdateResolved{}, err
		}
		targetNames[rn.Index] = rn.Path
		hasTarget[rn.Index] = true
		mainRename[rn.Index] = true
	}
	for i := 0; i < n; i++ {
		if !mainRename[i] || !old[i].Directory {
			continue
		}
		prefix := old[i].Path + "/"
		for j := 0; j < n; j++ {
			if j == i || deleted[j] || !strings.HasPrefix(old[j].Path, prefix) {
				continue
			}
			if hasTarget[j] {
				return UpdateResolved{}, fmt.Errorf("%w: renaming a folder and one of its children together is ambiguous", ErrUpdatePathConflict)
			}
			expanded := targetNames[i] + strings.TrimPrefix(old[j].Path, old[i].Path)
			if err := ValidateUpdatePath(expanded); err != nil {
				return UpdateResolved{}, fmt.Errorf("expanded rename target: %w", err)
			}
			targetNames[j] = expanded
			hasTarget[j] = true
		}
	}
	type rebuildItem struct {
		src  uint32
		path string
	}
	items := make([]rebuildItem, 0, n)
	for i := 0; i < n; i++ {
		if deleted[i] {
			continue
		}
		final := old[i].Path
		if hasTarget[i] {
			final = targetNames[i]
		}
		if err := ValidateUpdatePath(final); err != nil {
			return UpdateResolved{}, fmt.Errorf("%w: old archive item %q must be deleted or renamed before it can be rebuilt safely", ErrUnsupported, old[i].Path)
		}
		items = append(items, rebuildItem{src: uint32(i), path: final})
	}
	for _, cp := range spec.Copies {
		if cp.SourceIndex >= uint32(n) {
			return UpdateResolved{}, fmt.Errorf("%w: copy source index is out of range", ErrInvalid)
		}
		if err := ValidateUpdatePath(cp.Path); err != nil {
			return UpdateResolved{}, err
		}
		src := old[cp.SourceIndex]
		items = append(items, rebuildItem{src: cp.SourceIndex, path: cp.Path})
		if !src.Directory {
			continue
		}
		prefix := src.Path + "/"
		for j := 0; j < n; j++ {
			if j == int(cp.SourceIndex) || !strings.HasPrefix(old[j].Path, prefix) {
				continue
			}
			expanded := cp.Path + old[j].Path[len(src.Path):]
			if err := ValidateUpdatePath(expanded); err != nil {
				return UpdateResolved{}, fmt.Errorf("expanded copy target: %w", err)
			}
			items = append(items, rebuildItem{src: uint32(j), path: expanded})
		}
	}
	out := UpdateResolved{
		Expected:    make(map[string]UpdateExpectedEntry, len(items)),
		WireDelete:  append([]uint32(nil), spec.DeleteIndices...),
		WireRenames: append([]UpdateRename(nil), spec.Renames...),
		WireCopies:  append([]UpdateCopy(nil), spec.Copies...),
	}
	seen := make(map[string]string, len(items))
	for _, it := range items {
		key := updateNeutralPath(it.path)
		if prev, dup := seen[key]; dup {
			return UpdateResolved{}, fmt.Errorf("%w: rebuild would create duplicate archive paths %q and %q", ErrUpdatePathConflict, prev, it.path)
		}
		seen[key] = it.path
		idx := it.src
		out.Expected[it.path] = expectedFromOld(old[it.src], it.path, &idx)
	}
	if err := checkExpectedFinalCollisions(out.Expected); err != nil {
		return UpdateResolved{}, err
	}
	out.RetainedOld = retainedOldIndices(out.Expected)
	out.FinalPaths = sortedExpectedPaths(out.Expected)
	return out, nil
}
