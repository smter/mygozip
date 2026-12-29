package enginehost

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/text/encoding/charmap"

	"mygozip/internal/archive"
	"mygozip/internal/resourcebudget"
	"mygozip/internal/safefs"
)

const (
	rawEntryDecodeFeature = "rawEntryDecode"
	rebuildToStageFeature = "rebuildToStage"
	// itemAttrib is advertised only by workers whose backend exposes the raw
	// kpidAttrib getter. The host requests it through itemMetadata
	// includeAttrib and only claims 7z Unix-mode verification when present.
	itemAttribFeature     = "itemAttrib"
	warnAttribUnverified  = "verify.itemAttribUnsupported"
	rebuildSpoolPrefix    = "mygozip-rebuild-spool"
	maxZipCentralDirBytes = 64 << 20
)

func supportsProtocolFeature(features []string, name string) bool {
	for _, f := range features {
		if f == name {
			return true
		}
	}
	return false
}

// --- worker wire DTOs for rawEntryDecode and rebuildToStage -----------------

type rawEntryRefWire struct {
	Index uint32 `json:"index"`
	Path  string `json:"path"`
}

type rawEntryDecodeWire struct {
	Type                string                 `json:"type"`
	ID                  uint64                 `json:"id"`
	StageFD             int                    `json:"stageFd"`
	StageIdentity       string                 `json:"stageIdentity"`
	Source              string                 `json:"source"`
	Format              string                 `json:"format"`
	Entries             []rawEntryRefWire      `json:"entries"`
	NeedsSourcePassword bool                   `json:"needsSourcePassword,omitempty"`
	SourceFingerprint   *updateFingerprintWire `json:"sourceFingerprint"`
	Limits              *StageLimits           `json:"limits,omitempty"`
}

type rebuildCopyWire struct {
	SourceIndex uint32 `json:"sourceIndex"`
	Path        string `json:"path"`
}

type rebuildToStageWire struct {
	Type                string                 `json:"type"`
	ID                  uint64                 `json:"id"`
	StageFD             int                    `json:"stageFd"`
	StageIdentity       string                 `json:"stageIdentity"`
	Archive             string                 `json:"archive"`
	Source              string                 `json:"source"`
	Format              string                 `json:"format"`
	PasswordMode        string                 `json:"passwordMode,omitempty"`
	DeleteIndices       []uint32               `json:"deleteIndices,omitempty"`
	Renames             []updateRenameWire     `json:"renames,omitempty"`
	Copies              []rebuildCopyWire      `json:"copies,omitempty"`
	Properties          []propertyWire         `json:"properties,omitempty"`
	NeedsSourcePassword bool                   `json:"needsSourcePassword,omitempty"`
	SourceFingerprint   *updateFingerprintWire `json:"sourceFingerprint"`
	Limits              *StageLimits           `json:"limits,omitempty"`
}

type rebuildReceiptWire struct {
	Operation          string  `json:"operation"`
	StageIdentity      string  `json:"stageIdentity"`
	StagedArchive      string  `json:"stagedArchive"`
	SourceSize         *int64  `json:"sourceSize"`
	SourceMTimeNano    *int64  `json:"sourceMTimeNano"`
	SourceHeaderSHA256 string  `json:"sourceHeaderSha256"`
	OutputItemCount    *uint32 `json:"outputItemCount"`
	CopyCount          *uint32 `json:"copyCount"`
	PasswordMode       string  `json:"passwordMode"`
	Cipher             string  `json:"cipher"`
	SpoolBytes         *uint64 `json:"spoolBytes"`
}

// RawEntryRef maps one old archive index to a safe regular file inside the
// inherited stage. Raw decode writes payload bytes only; links are never
// created as OS links and old names are never used as output paths.
type RawEntryRef struct {
	Index uint32
	Path  string
}

// RawEntryDecodeInput is the typed input for rawEntryDecode. No password field
// is ever part of it.
type RawEntryDecodeInput struct {
	StageIdentifier     safefs.FileIdentity
	Source              string
	Format              archive.Format
	Entries             []RawEntryRef
	NeedsSourcePassword bool
	SourceFingerprint   UpdateFingerprint
	Limits              *StageLimits
}

// RawEntryDecodeResult is the outcome of one rawEntryDecode request. Raw decode
// has no success receipt; the host binds the decoded payload files itself.
type RawEntryDecodeResult struct {
	Outcome      StageOutcome
	Counts       StageItemCounts
	Stats        StageStats
	ItemFailures []ItemFailure
}

func rawEntryDecodeFailureResult(err *Error) RawEntryDecodeResult {
	out := writeFailureResult(err, "rawEntryDecode", 0)
	return RawEntryDecodeResult{Outcome: out.Outcome, Stats: out.Stats}
}

// RawEntryDecode decodes selected old item payloads into approved regular stage
// files. A failure, cancellation, crash or inconsistent success never returns a
// success outcome.
func (c *Client) RawEntryDecode(ctx context.Context, in RawEntryDecodeInput, onProgress func(Progress)) (RawEntryDecodeResult, error) {
	const op = "rawEntryDecode"
	c.opMu.Lock()
	defer c.opMu.Unlock()

	path := in.Source
	fail := func(err *Error) (RawEntryDecodeResult, *Error) {
		return rawEntryDecodeFailureResult(err), err
	}
	if verr := validateStageLimits(in.Limits); verr != nil {
		return fail(fmtError(CodeInvalidRequest, op, path, verr.Error()))
	}
	if err := c.writePreflightOp(in.StageIdentifier, op, path, op); err != nil {
		return fail(err)
	}
	if !c.rawEntryDecode {
		return fail(fmtError(CodeUnsupported, op, path, "the worker does not advertise rawEntryDecode; no request was sent"))
	}
	if in.Source == "" || !filepath.IsAbs(in.Source) {
		return fail(fmtError(CodeInvalidRequest, op, path, "the raw decode source must be an absolute path"))
	}
	formatName, ok := archive.DefaultCatalog().FormatEngineName(in.Format)
	if !ok || formatName == "" {
		return fail(fmtError(CodeUnsupported, op, path, "the raw decode format is not supported by the engine"))
	}
	if len(in.Entries) == 0 {
		return fail(fmtError(CodeInvalidRequest, op, path, "raw decode needs at least one entry"))
	}
	if in.SourceFingerprint.HeaderSHA256 == "" || in.SourceFingerprint.Size <= 0 {
		return fail(fmtError(CodeInvalidRequest, op, path, "the raw decode source fingerprint is incomplete"))
	}
	entries := make([]rawEntryRefWire, 0, len(in.Entries))
	for _, e := range in.Entries {
		entries = append(entries, rawEntryRefWire{Index: e.Index, Path: e.Path})
	}
	id := c.newID()
	res, rerr := c.roundTrip(ctx, op, id, true, path, onProgress, func() error {
		return c.writeJSON(rawEntryDecodeWire{
			Type: op, ID: id, StageFD: c.stageFD, StageIdentity: c.stageIdentity.String(),
			Source: in.Source, Format: formatName, Entries: entries,
			NeedsSourcePassword: in.NeedsSourcePassword,
			SourceFingerprint:   &updateFingerprintWire{Size: in.SourceFingerprint.Size, MTimeNano: in.SourceFingerprint.MTimeNano, HeaderSHA256: in.SourceFingerprint.HeaderSHA256},
			Limits:              stageLimitsWire(in.Limits),
		})
	})
	if rerr != nil {
		ee := asStageError(rerr)
		out, ee := fail(ee)
		return out, ee
	}
	t := res.term
	if t.kind != termDone {
		ee := c.terminalError(t, op, path, res.answered)
		if ee == nil {
			ee = fmtError(CodeEngineProtocol, op, path, "unexpected raw decode response")
		}
		out, ee := fail(ee)
		out.ItemFailures = res.failures
		return out, ee
	}
	status := RawStatus(*t.done.Status)
	if status != RawOK {
		ee := c.statusError(status, t.done.Message, op, path, res.answered)
		out := rawEntryDecodeFailureResult(ee)
		out.ItemFailures = res.failures
		return out, ee
	}
	counts, closed := doneCounts(t.done)
	if !closed || counts.Failures != 0 || counts.Files != len(in.Entries) || counts.Folders != 0 || len(res.failures) != 0 {
		ee := &Error{Code: CodeEngineProtocol, Stage: op, Path: path, Message: "raw decode reported success without closed clean counts matching the requested entries", ExitCode: -1, RawStatus: RawOK}
		return RawEntryDecodeResult{
			Outcome:      StageOutcomePartialFailure,
			Stats:        StageStats{MapMismatch: true, Code: CodeEngineProtocol, Failure: true, NoArtifact: true},
			ItemFailures: res.failures,
		}, ee
	}
	return RawEntryDecodeResult{Outcome: StageOutcomeSuccess, Counts: counts, ItemFailures: res.failures}, nil
}

// RebuildToStageInput is the typed input for rebuildToStage. Passwords are
// never request fields: the worker asks through role-typed prompt frames.
type RebuildToStageInput struct {
	StageIdentifier     safefs.FileIdentity
	Archive             string
	Source              string
	Format              archive.Format
	PasswordMode        archive.UpdatePasswordMode
	DeleteIndices       []uint32
	Renames             []archive.UpdateRename
	Copies              []archive.UpdateCopy
	Properties          []archive.Property
	NeedsSourcePassword bool
	SourceFingerprint   UpdateFingerprint
	ExpectedOutputItems int
	ExpectedCopies      int
	Limits              *StageLimits
}

// RebuildReceipt is the strict host-side rebuild receipt. It is an operation
// and spool-accounting record, never a content proof.
type RebuildReceipt struct {
	Operation          string
	StageIdentity      string
	StagedArchive      string
	SourceSize         int64
	SourceMTimeNano    int64
	SourceHeaderSHA256 string
	OutputItemCount    uint32
	CopyCount          uint32
	PasswordMode       string
	Cipher             string
	SpoolBytes         uint64
}

// RebuildStageResult is the discriminated outcome of rebuildToStage. Only
// success with a non-nil Receipt allows the Run to continue.
type RebuildStageResult struct {
	Outcome      StageOutcome
	Receipt      *RebuildReceipt
	Counts       StageItemCounts
	Stats        StageStats
	ItemFailures []ItemFailure
}

func rebuildFailureResult(err *Error) RebuildStageResult {
	out := writeFailureResult(err, "rebuildToStage", 0)
	return RebuildStageResult{Outcome: out.Outcome, Stats: out.Stats}
}

func validateRebuildReceipt(w *rebuildReceiptWire, in RebuildToStageInput, stageIdentity string) (*RebuildReceipt, *Error) {
	bad := func(msg string) (*RebuildReceipt, *Error) {
		return nil, verificationError("verify", in.Source, msg)
	}
	if w == nil || w.Operation != "rebuildToStage" || w.StageIdentity == "" || w.StagedArchive == "" ||
		w.SourceSize == nil || w.SourceMTimeNano == nil || w.SourceHeaderSHA256 == "" ||
		w.OutputItemCount == nil || w.CopyCount == nil || w.SpoolBytes == nil || w.PasswordMode == "" || w.Cipher == "" {
		return bad("the rebuild receipt is incomplete")
	}
	mode := string(in.PasswordMode)
	if mode == "" {
		mode = string(archive.UpdatePasswordKeep)
	}
	if w.Operation != "rebuildToStage" || w.StageIdentity != stageIdentity || w.StagedArchive != in.Archive ||
		*w.SourceSize != in.SourceFingerprint.Size || *w.SourceMTimeNano != in.SourceFingerprint.MTimeNano ||
		!strings.EqualFold(w.SourceHeaderSHA256, in.SourceFingerprint.HeaderSHA256) ||
		int(*w.OutputItemCount) != in.ExpectedOutputItems || int(*w.CopyCount) != in.ExpectedCopies ||
		w.PasswordMode != mode {
		return bad("the rebuild receipt does not match the requested rebuild")
	}
	switch w.Cipher {
	case "plain", "ZipCrypto", "AES256", "7zAES":
	default:
		return bad("the rebuild receipt names an unknown cipher")
	}
	return &RebuildReceipt{
		Operation: w.Operation, StageIdentity: w.StageIdentity, StagedArchive: w.StagedArchive,
		SourceSize: *w.SourceSize, SourceMTimeNano: *w.SourceMTimeNano, SourceHeaderSHA256: strings.ToLower(w.SourceHeaderSHA256),
		OutputItemCount: *w.OutputItemCount, CopyCount: *w.CopyCount, PasswordMode: w.PasswordMode,
		Cipher: w.Cipher, SpoolBytes: *w.SpoolBytes,
	}, nil
}

// RebuildToStage rewrites the complete archive into the inherited stage with a
// password mode, delete/rename/copy repair operations and method properties.
func (c *Client) RebuildToStage(ctx context.Context, in RebuildToStageInput, onProgress func(Progress)) (RebuildStageResult, error) {
	const op = "rebuildToStage"
	c.opMu.Lock()
	defer c.opMu.Unlock()

	path := in.Source
	fail := func(err *Error) (RebuildStageResult, *Error) {
		return rebuildFailureResult(err), err
	}
	if verr := validateStageLimits(in.Limits); verr != nil {
		return fail(fmtError(CodeInvalidRequest, op, path, verr.Error()))
	}
	if err := c.writePreflightOp(in.StageIdentifier, op, path, op); err != nil {
		return fail(err)
	}
	if !c.rebuildToStage {
		return fail(fmtError(CodeUnsupported, op, path, "the worker does not advertise rebuildToStage; no request was sent"))
	}
	if in.Source == "" || !filepath.IsAbs(in.Source) {
		return fail(fmtError(CodeInvalidRequest, op, path, "the rebuild source must be an absolute path"))
	}
	formatName, ok := archive.DefaultCatalog().FormatEngineName(in.Format)
	if !ok || formatName == "" {
		return fail(fmtError(CodeUnsupported, op, path, "the rebuild format is not supported by the engine"))
	}
	if in.SourceFingerprint.HeaderSHA256 == "" || in.SourceFingerprint.Size <= 0 {
		return fail(fmtError(CodeInvalidRequest, op, path, "the rebuild source fingerprint is incomplete"))
	}
	mode := string(in.PasswordMode)
	if mode == "" {
		mode = string(archive.UpdatePasswordKeep)
	}
	switch mode {
	case "keep", "none", "set":
	default:
		return fail(fmtError(CodeInvalidRequest, op, path, "the rebuild password mode is invalid"))
	}
	renames := make([]updateRenameWire, 0, len(in.Renames))
	for _, rn := range in.Renames {
		renames = append(renames, updateRenameWire{Index: rn.Index, Path: rn.Path})
	}
	copies := make([]rebuildCopyWire, 0, len(in.Copies))
	for _, cp := range in.Copies {
		copies = append(copies, rebuildCopyWire{SourceIndex: cp.SourceIndex, Path: cp.Path})
	}
	props := make([]propertyWire, 0, len(in.Properties))
	for _, p := range in.Properties {
		props = append(props, propertyWire{Name: p.Key, Value: p.Value})
	}
	id := c.newID()
	res, rerr := c.roundTrip(ctx, op, id, true, path, onProgress, func() error {
		return c.writeJSON(rebuildToStageWire{
			Type: op, ID: id, StageFD: c.stageFD, StageIdentity: c.stageIdentity.String(),
			Archive: in.Archive, Source: in.Source, Format: formatName, PasswordMode: mode,
			DeleteIndices: append([]uint32(nil), in.DeleteIndices...), Renames: renames, Copies: copies,
			Properties: props, NeedsSourcePassword: in.NeedsSourcePassword,
			SourceFingerprint: &updateFingerprintWire{Size: in.SourceFingerprint.Size, MTimeNano: in.SourceFingerprint.MTimeNano, HeaderSHA256: in.SourceFingerprint.HeaderSHA256},
			Limits:            stageLimitsWire(in.Limits),
		})
	})
	if rerr != nil {
		ee := asStageError(rerr)
		out, ee := fail(ee)
		return out, ee
	}
	t := res.term
	if t.kind != termDone {
		ee := c.terminalError(t, op, path, res.answered)
		if ee == nil {
			ee = fmtError(CodeEngineProtocol, op, path, "unexpected rebuild response")
		}
		out, ee := fail(ee)
		out.ItemFailures = res.failures
		return out, ee
	}
	status := RawStatus(*t.done.Status)
	if status != RawOK {
		ee := c.statusError(status, t.done.Message, op, path, res.answered)
		out := rebuildFailureResult(ee)
		out.ItemFailures = res.failures
		return out, ee
	}
	if t.done.RebuildReceipt == nil {
		return fail(fmtError(CodeEngineProtocol, op, path, "rebuild success is missing its receipt"))
	}
	counts, closed := doneCounts(t.done)
	if !closed || counts.Failures != 0 || len(res.failures) != 0 {
		ee := &Error{Code: CodeEngineProtocol, Stage: op, Path: path, Message: "rebuild reported success without closed clean counts", ExitCode: -1, RawStatus: RawOK}
		return RebuildStageResult{
			Outcome:      StageOutcomePartialFailure,
			Stats:        StageStats{MapMismatch: !closed, Code: CodeEngineProtocol, Failure: true, NoArtifact: true},
			ItemFailures: res.failures,
		}, ee
	}
	receipt, rerr2 := validateRebuildReceipt(t.done.RebuildReceipt, in, c.stageIdentity.String())
	if rerr2 != nil {
		out, _ := fail(rerr2)
		out.ItemFailures = res.failures
		return out, rerr2
	}
	return RebuildStageResult{Outcome: StageOutcomeSuccess, Receipt: receipt, Counts: counts, ItemFailures: res.failures}, nil
}

// --- raw ZIP comment verification ------------------------------------------

// zipRawComments is the raw central-directory comment evidence of one ZIP
// archive. The SDK exposes item comments through a BSTR that stops at the first
// NUL; the raw bytes are needed to detect that tail and to bind the root
// comment byte for byte. It is never a content hash proof.
type zipRawComments struct {
	hasRoot bool
	root    []byte
	items   [][]byte
}

func (z *zipRawComments) itemHasNUL(i int) bool {
	if z == nil || i < 0 || i >= len(z.items) {
		return false
	}
	return bytes.IndexByte(z.items[i], 0) >= 0
}

func decodeZipRawName(name []byte, flags uint16) string {
	if flags&0x800 != 0 {
		return string(name)
	}
	if s, err := charmap.CodePage437.NewDecoder().String(string(name)); err == nil {
		return s
	}
	return string(name)
}

func zipRawNameMatches(decoded, itemPath string) bool {
	if decoded == itemPath {
		return true
	}
	if strings.ReplaceAll(decoded, "\\", "/") == itemPath {
		return true
	}
	return strings.TrimSuffix(decoded, "/") == itemPath
}

// parseZipRawComments reads the central directory of a private or verified ZIP
// file and returns every item comment in listing order plus the root comment.
// It fails closed when the end record, the central directory or any raw name
// does not align with the verified listing: the caller then refuses the update
// instead of risking a silent comment change.
func parseZipRawComments(path string, items []rawItem) (*zipRawComments, *Error) {
	bad := func(msg string) (*zipRawComments, *Error) {
		return nil, verificationError("verify", path, msg)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, &Error{Code: CodeIO, Stage: "verify", Path: path, Message: "can't open the ZIP archive for raw comment verification", ExitCode: -1}
	}
	defer f.Close()
	info, serr := f.Stat()
	if serr != nil || !info.Mode().IsRegular() {
		return bad("the ZIP archive for raw comment verification is not a regular file")
	}
	size := info.Size()
	if size < 22 {
		return bad("the ZIP archive is too short to verify raw comments")
	}
	tailLen := int64(22 + 65535)
	if tailLen > size {
		tailLen = size
	}
	tail := make([]byte, tailLen)
	if _, rerr := f.ReadAt(tail, size-tailLen); rerr != nil {
		return nil, &Error{Code: CodeIO, Stage: "verify", Path: path, Message: "can't read the ZIP end record", ExitCode: -1}
	}
	eocd := -1
	for i := len(tail) - 22; i >= 0; i-- {
		if tail[i] == 'P' && tail[i+1] == 'K' && tail[i+2] == 5 && tail[i+3] == 6 {
			commentLen := int(binary.LittleEndian.Uint16(tail[i+20:]))
			if i+22+commentLen == len(tail) {
				eocd = i
				break
			}
		}
	}
	if eocd < 0 {
		return bad("the ZIP end-of-central-directory record is missing or ambiguous")
	}
	eocdAbs := size - tailLen + int64(eocd)
	commentLen := int(binary.LittleEndian.Uint16(tail[eocd+20:]))
	root := append([]byte(nil), tail[eocd+22:eocd+22+commentLen]...)
	entries := binary.LittleEndian.Uint16(tail[eocd+10:])
	cdSize := uint64(binary.LittleEndian.Uint32(tail[eocd+12:]))
	cdOffset := uint64(binary.LittleEndian.Uint32(tail[eocd+16:]))
	totalEntries := uint64(entries)
	if entries == 0xFFFF || cdSize == 0xFFFFFFFF || cdOffset == 0xFFFFFFFF {
		if eocdAbs < 20 {
			return bad("the ZIP64 locator is missing")
		}
		loc := make([]byte, 20)
		if _, rerr := f.ReadAt(loc, eocdAbs-20); rerr != nil {
			return bad("the ZIP64 locator can not be read")
		}
		if !(loc[0] == 'P' && loc[1] == 'K' && loc[2] == 6 && loc[3] == 7) {
			return bad("the ZIP64 locator is missing")
		}
		z64Off := binary.LittleEndian.Uint64(loc[8:])
		if z64Off > uint64(size) || uint64(size)-z64Off < 56 {
			return bad("the ZIP64 end record is out of range")
		}
		z64 := make([]byte, 56)
		if _, rerr := f.ReadAt(z64, int64(z64Off)); rerr != nil {
			return bad("the ZIP64 end record can not be read")
		}
		if !(z64[0] == 'P' && z64[1] == 'K' && z64[2] == 6 && z64[3] == 6) {
			return bad("the ZIP64 end record is missing")
		}
		totalEntries = binary.LittleEndian.Uint64(z64[32:])
		cdSize = binary.LittleEndian.Uint64(z64[40:])
		cdOffset = binary.LittleEndian.Uint64(z64[48:])
	}
	if cdSize > maxZipCentralDirBytes {
		return nil, &Error{Code: CodeUnsupported, Stage: "verify", Path: path, Message: "the ZIP central directory is too large to verify raw comments safely", ExitCode: -1}
	}
	if cdOffset > uint64(size) || cdSize > uint64(size)-cdOffset {
		return bad("the ZIP central directory is out of range")
	}
	if totalEntries != uint64(len(items)) {
		return bad("the ZIP central directory entry count does not match the archive listing")
	}
	out := &zipRawComments{hasRoot: commentLen > 0, root: root, items: make([][]byte, 0, len(items))}
	cur := cdOffset
	end := cdOffset + cdSize
	for idx := 0; idx < int(totalEntries); idx++ {
		if cur+46 > end {
			return bad("the ZIP central directory is truncated")
		}
		hdr := make([]byte, 46)
		if _, rerr := f.ReadAt(hdr, int64(cur)); rerr != nil {
			return bad("the ZIP central directory entry can not be read")
		}
		if !(hdr[0] == 'P' && hdr[1] == 'K' && hdr[2] == 1 && hdr[3] == 2) {
			return bad("the ZIP central directory entry signature is invalid")
		}
		flags := binary.LittleEndian.Uint16(hdr[8:])
		nameLen := int(binary.LittleEndian.Uint16(hdr[28:]))
		extraLen := int(binary.LittleEndian.Uint16(hdr[30:]))
		itemCommentLen := int(binary.LittleEndian.Uint16(hdr[32:]))
		recLen := uint64(46 + nameLen + extraLen + itemCommentLen)
		if recLen > end-cur {
			return bad("the ZIP central directory entry is truncated")
		}
		name := make([]byte, nameLen)
		if nameLen > 0 {
			if _, rerr := f.ReadAt(name, int64(cur+46)); rerr != nil {
				return bad("the ZIP entry name can not be read")
			}
		}
		comment := make([]byte, itemCommentLen)
		if itemCommentLen > 0 {
			if _, rerr := f.ReadAt(comment, int64(cur+46+uint64(nameLen+extraLen))); rerr != nil {
				return bad("the ZIP entry comment can not be read")
			}
		}
		decoded := decodeZipRawName(name, flags)
		itemPath := items[idx].Path
		if !zipRawNameMatches(decoded, itemPath) {
			return nil, verificationError("verify", itemPath, "the ZIP raw entry name does not match the archive listing; raw comments can not be verified safely")
		}
		out.items = append(out.items, comment)
		cur += recLen
	}
	if cur != end {
		return bad("the ZIP central directory has trailing data")
	}
	return out, nil
}

// --- advanced chain plan ----------------------------------------------------

type updateChainKind int

const (
	chainUpdate updateChainKind = iota
	chainRebuild
)

// updateChainStep is one worker round of the advanced update chain. Update
// steps use updateToStage; the final rebuild step uses rebuildToStage.
type updateChainStep struct {
	kind          updateChainKind
	mode          archive.UpdateMode
	inputs        []archive.UpdateInput
	deleteIndices []uint32
	renames       []archive.UpdateRename
	comments      []archive.UpdateComment
	copies        []archive.UpdateCopy
}

func effectiveUpdatePasswordMode(spec *archive.UpdateSpec) archive.UpdatePasswordMode {
	if spec.PasswordMode == "" {
		return archive.UpdatePasswordKeep
	}
	return spec.PasswordMode
}

func updateListingUnsafe(items []rawItem) bool {
	for _, it := range items {
		if archive.ValidateUpdatePath(it.Path) != nil {
			return true
		}
	}
	return false
}

// updateNeedsAdvanced reports whether one modify request uses the advanced
// chain instead of the single 123-Main update path.
func updateNeedsAdvanced(u *archive.UpdateRequest, oldUnsafe bool) bool {
	if u == nil {
		return false
	}
	if len(u.Copies) > 0 {
		return true
	}
	if u.PasswordMode == archive.UpdatePasswordNone || u.PasswordMode == archive.UpdatePasswordSet {
		return true
	}
	if len(u.Comments) > 1 {
		return true
	}
	if oldUnsafe {
		return true
	}
	return false
}

func updateSpecNeedsAdvanced(spec *archive.UpdateSpec, oldUnsafe bool) bool {
	if spec == nil {
		return false
	}
	if len(spec.Copies) > 0 {
		return true
	}
	if spec.PasswordMode == archive.UpdatePasswordNone || spec.PasswordMode == archive.UpdatePasswordSet {
		return true
	}
	if len(spec.Comments) > 1 {
		return true
	}
	if oldUnsafe {
		return true
	}
	return false
}

// updateOldEntriesFromExpected converts one expected tree into an indexed old
// list for the next pure chain resolution. It is only used for structural and
// byte-bound validation at Plan/Run; content digests stay in the expected tree.
func updateOldEntriesFromExpected(expected map[string]archive.UpdateExpectedEntry) []archive.UpdateOldEntry {
	paths := make([]string, 0, len(expected))
	for p := range expected {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	out := make([]archive.UpdateOldEntry, 0, len(paths))
	for i, p := range paths {
		e := expected[p]
		out = append(out, archive.UpdateOldEntry{
			Index: uint32(i), Path: p, Directory: e.Directory, LinkTarget: e.LinkTarget,
			Size: e.Size, HasSize: e.HasSize, CRC32: e.CRC32, HasCRC: e.HasCRC,
			Method: e.Method, Encrypted: e.Encrypted,
			CommentState: e.CommentState, Comment: e.Comment,
			HasMTime: e.HasMTime, MTimeFiletime: e.MTimeFiletime, MTimePrec: e.MTimePrec,
			MTimeNs100: e.MTimeNs100, HasTimeType: e.HasTimeType, TimeType: e.TimeType,
			HasPosixMode: e.HasPosixMode, PosixMode: e.PosixMode,
			HasAttrib: e.HasAttrib, Attrib: e.Attrib,
		})
	}
	return out
}

// mapOriginalIndices maps the indices of one frozen spec (which always refer to
// the original old archive) to positions in the current verified archive by
// path. An action that references an item removed by a previous step is an
// error: old indices are never reused to point at a different item.
func mapOriginalIndices(orig []archive.UpdateOldEntry, cur []archive.UpdateOldEntry, deletes []uint32, renames []archive.UpdateRename, copies []archive.UpdateCopy, comments []archive.UpdateComment) ([]uint32, []archive.UpdateRename, []archive.UpdateCopy, []archive.UpdateComment, error) {
	byPath := make(map[string]uint32, len(cur))
	for _, e := range cur {
		byPath[e.Path] = e.Index
	}
	find := func(origIdx uint32) (uint32, error) {
		if int(origIdx) >= len(orig) {
			return 0, fmt.Errorf("%w: an update index is out of range", archive.ErrInvalid)
		}
		p := orig[origIdx].Path
		idx, ok := byPath[p]
		if !ok {
			return 0, fmt.Errorf("%w: an update action references archive item %q which a previous update step removed", archive.ErrInvalid, p)
		}
		return idx, nil
	}
	var md []uint32
	var mr []archive.UpdateRename
	var mc []archive.UpdateCopy
	var mcm []archive.UpdateComment
	for _, d := range deletes {
		i, err := find(d)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		md = append(md, i)
	}
	for _, rn := range renames {
		i, err := find(rn.Index)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		mr = append(mr, archive.UpdateRename{Index: i, Path: rn.Path})
	}
	for _, cp := range copies {
		i, err := find(cp.SourceIndex)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		mc = append(mc, archive.UpdateCopy{SourceIndex: i, Path: cp.Path})
	}
	for _, cm := range comments {
		i, err := find(cm.Index)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		mcm = append(mcm, archive.UpdateComment{Index: i, Comment: cm.Comment})
	}
	return md, mr, mc, mcm, nil
}

// buildUpdateChain derives the ordered worker rounds from a frozen spec and the
// verified current archive. Every step's structural resolution is validated
// here; indices always refer to the original old archive and are mapped to the
// current archive by path when a previous inputs step may have changed them.
func buildUpdateChain(oldEntries []archive.UpdateOldEntry, inputEntries []archive.UpdateInputEntry, spec archive.UpdateSpec, format archive.Format, oldUnsafe bool) ([]updateChainStep, error) {
	mode := effectiveUpdatePasswordMode(&spec)
	steps := make([]updateChainStep, 0, len(spec.Comments)+2)
	cur := oldEntries
	if len(spec.Inputs) > 0 {
		if oldUnsafe {
			return nil, fmt.Errorf("%w: unsafe old archive paths must be repaired with a delete or rename rebuild before adding inputs", archive.ErrUnsupported)
		}
		resolved, err := archive.ResolveUpdate(oldEntries, inputEntries, archive.UpdateSpec{Mode: spec.Mode, Inputs: spec.Inputs})
		if err != nil {
			return nil, err
		}
		steps = append(steps, updateChainStep{kind: chainUpdate, mode: spec.Mode, inputs: spec.Inputs})
		cur = updateOldEntriesFromExpected(resolved.Expected)
	} else if oldUnsafe && len(spec.Comments) > 0 {
		return nil, fmt.Errorf("%w: unsafe old archive paths must be repaired with a delete or rename rebuild before item comments", archive.ErrUnsupported)
	}
	for _, c := range spec.Comments {
		_, _, _, mcm, merr := mapOriginalIndices(oldEntries, cur, nil, nil, nil, []archive.UpdateComment{c})
		if merr != nil {
			return nil, merr
		}
		if _, err := archive.ResolveUpdate(cur, nil, archive.UpdateSpec{Comments: mcm}); err != nil {
			return nil, err
		}
		steps = append(steps, updateChainStep{kind: chainUpdate, comments: []archive.UpdateComment{c}})
	}
	rebuildNeeded := mode == archive.UpdatePasswordNone || mode == archive.UpdatePasswordSet || len(spec.Copies) > 0 || oldUnsafe
	hasFinal := rebuildNeeded || len(spec.DeleteIndices) > 0 || len(spec.Renames) > 0
	var finalExpected map[string]archive.UpdateExpectedEntry
	if rebuildNeeded {
		md, mr, mc, _, merr := mapOriginalIndices(oldEntries, cur, spec.DeleteIndices, spec.Renames, spec.Copies, nil)
		if merr != nil {
			return nil, merr
		}
		resolved, err := archive.ResolveRebuild(cur, archive.UpdateSpec{DeleteIndices: md, Renames: mr, Copies: mc, PasswordMode: spec.PasswordMode})
		if err != nil {
			return nil, err
		}
		finalExpected = resolved.Expected
		steps = append(steps, updateChainStep{kind: chainRebuild, deleteIndices: spec.DeleteIndices, renames: spec.Renames, copies: spec.Copies})
	} else if len(spec.DeleteIndices) > 0 || len(spec.Renames) > 0 {
		md, mr, _, _, merr := mapOriginalIndices(oldEntries, cur, spec.DeleteIndices, spec.Renames, nil, nil)
		if merr != nil {
			return nil, merr
		}
		resolved, err := archive.ResolveUpdate(cur, nil, archive.UpdateSpec{DeleteIndices: md, Renames: mr})
		if err != nil {
			return nil, err
		}
		finalExpected = resolved.Expected
		steps = append(steps, updateChainStep{kind: chainUpdate, deleteIndices: spec.DeleteIndices, renames: spec.Renames})
	}
	if hasFinal && len(spec.Comments) > 0 {
		for _, c := range spec.Comments {
			_, _, _, mcm, merr := mapOriginalIndices(oldEntries, cur, nil, nil, nil, []archive.UpdateComment{c})
			if merr != nil {
				return nil, merr
			}
			pos := mcm[0].Index
			survives := false
			for _, exp := range finalExpected {
				if exp.FromOldIndex != nil && *exp.FromOldIndex == pos {
					survives = true
					break
				}
			}
			if !survives {
				return nil, fmt.Errorf("%w: a commented archive item is deleted by the same update", archive.ErrInvalid)
			}
		}
	}
	if len(steps) == 0 {
		return nil, fmt.Errorf("%w: an update needs an action", archive.ErrInvalid)
	}
	return steps, nil
}

// updateChainBounds derives the conservative decode and output payload bounds
// of every round from the frozen spec and the verified current archive. Every
// file size must be declared; a missing size refuses the run instead of
// guessing a budget.
func updateChainBounds(oldEntries []archive.UpdateOldEntry, inputEntries []archive.UpdateInputEntry, spec archive.UpdateSpec, steps []updateChainStep) (payload, decode int64, err error) {
	cur := oldEntries
	for _, st := range steps {
		var resolved archive.UpdateResolved
		switch st.kind {
		case chainUpdate:
			md, mr, _, mcm, merr := mapOriginalIndices(oldEntries, cur, st.deleteIndices, st.renames, nil, st.comments)
			if merr != nil {
				return 0, 0, merr
			}
			resolved, err = archive.ResolveUpdate(cur, inputEntries, archive.UpdateSpec{Mode: st.mode, Inputs: st.inputs, DeleteIndices: md, Renames: mr, Comments: mcm})
		case chainRebuild:
			md, mr, mc, _, merr := mapOriginalIndices(oldEntries, cur, st.deleteIndices, st.renames, st.copies, nil)
			if merr != nil {
				return 0, 0, merr
			}
			resolved, err = archive.ResolveRebuild(cur, archive.UpdateSpec{DeleteIndices: md, Renames: mr, Copies: mc, PasswordMode: spec.PasswordMode})
		}
		if err != nil {
			return 0, 0, err
		}
		var roundDecode, roundPayload int64
		for _, idx := range resolved.RetainedOld {
			if int(idx) >= len(cur) {
				return 0, 0, fmt.Errorf("%w: a retained old index is missing from the current archive", archive.ErrInvalid)
			}
			e := cur[idx]
			if e.Directory {
				continue
			}
			if e.LinkTarget != "" {
				roundDecode += int64(len(e.LinkTarget))
				continue
			}
			if !e.HasSize || e.Size < 0 {
				return 0, 0, fmt.Errorf("%w: a retained old file has no declared size; the rebuild budget can not be bounded", archive.ErrUnsupported)
			}
			roundDecode += e.Size
		}
		for _, exp := range resolved.Expected {
			if exp.Directory {
				continue
			}
			if exp.LinkTarget != "" {
				roundPayload += int64(len(exp.LinkTarget))
				continue
			}
			if !exp.HasSize || exp.Size < 0 {
				return 0, 0, fmt.Errorf("%w: an output file has no declared size; the rebuild budget can not be bounded", archive.ErrUnsupported)
			}
			roundPayload += exp.Size
		}
		if roundDecode > decode {
			decode = roundDecode
		}
		if roundPayload > payload {
			payload = roundPayload
		}
		cur = updateOldEntriesFromExpected(resolved.Expected)
	}
	return payload, decode, nil
}

// --- advanced plan ----------------------------------------------------------

func (e *Engine) updateAdvancedFeatures() bool {
	return e.client != nil && e.client.rawEntryDecode && e.client.rebuildToStage
}

// planAdvancedUpdate plans a chained update/rebuild: password policy changes,
// archive-internal copies, multiple ZIP item comments and unsafe old-path
// repair. The frozen spec carries no credential; every password is asked at Run
// through a role-typed prompt.
func (e *Engine) planAdvancedUpdate(ctx context.Context, src FileSource, req archive.Request, overwrite archive.OverwritePolicy, ref archive.ArchiveRef, targetDir, targetName string, root *safefs.Root, rel safefs.RelativePath, targetIdentity, rootID string, raw rawListing, format archive.Format, oldEntries []archive.UpdateOldEntry, encrypted, sourceHeaderEncrypted bool) (archive.OperationPlan, error) {
	u := req.Update
	if u == nil {
		return archive.OperationPlan{}, invalidPlan("modify requires an update request")
	}
	if err := u.Validate(); err != nil {
		return archive.OperationPlan{}, updatePlanError("plan", ref.Path, err)
	}
	if len(u.Comments) > 0 && format != archive.FormatZip {
		return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: ref.Path, Message: "this archive format does not store item comments", ExitCode: -1}
	}
	if format == archive.Format7z && e.client.itemAttrib {
		// Request the raw kpidAttrib only when the worker advertises the
		// itemAttrib feature. This is a negotiated new request; the old
		// itemMetadata request/reply stays unchanged for every other path.
		meta2, merr := e.client.ItemMetadataWithAttrib(ctx, src, e.listingLimits())
		if merr != nil {
			return archive.OperationPlan{}, merr
		}
		if meta2.Summary.Format != string(format) {
			return archive.OperationPlan{}, verificationError("plan", ref.Path, "item metadata format does not match the archive format")
		}
		if alerr := validateUpdateMetadataAlignment(raw, meta2); alerr != nil {
			return archive.OperationPlan{}, alerr
		}
		entries2, oeErr := updateOldEntriesFrom(raw, meta2.Summary, meta2.Items)
		if oeErr != nil {
			return archive.OperationPlan{}, oeErr
		}
		oldEntries = entries2
	}
	mode := u.PasswordMode
	if mode == "" {
		mode = archive.UpdatePasswordKeep
	}
	oldUnsafe := updateListingUnsafe(raw.Items)
	oldProfile := archive.ClassifyUpdateEncryption(format, oldEntries, sourceHeaderEncrypted)
	cipher := archive.EncryptionMode("")
	encryptHeaders := false
	switch mode {
	case archive.UpdatePasswordKeep:
		if len(u.Copies) > 0 || oldUnsafe {
			if err := oldProfile.KeepUnsupported(format); err != nil {
				return archive.OperationPlan{}, updatePlanError("plan", ref.Path, err)
			}
		}
		if format == archive.FormatZip && sourceHeaderEncrypted {
			return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: ref.Path, Message: "an encrypted ZIP central directory is not supported by the update path", ExitCode: -1}
		}
	case archive.UpdatePasswordNone:
		if format == archive.FormatZip && sourceHeaderEncrypted {
			return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: ref.Path, Message: "an encrypted ZIP central directory is not supported by the update path", ExitCode: -1}
		}
	case archive.UpdatePasswordSet:
		cipher = u.Cipher
		if cipher == "" {
			cipher = archive.EncryptionAES256
		}
		if format == archive.Format7z {
			if cipher == archive.EncryptionZipCrypto {
				return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: ref.Path, Message: "7z uses AES-256; ZipCrypto is a ZIP-only compatibility cipher", ExitCode: -1}
			}
			cipher = archive.EncryptionAES256
			encryptHeaders = true
			if u.EncryptHeaders != nil {
				encryptHeaders = *u.EncryptHeaders
			}
		} else {
			if u.EncryptHeaders != nil && *u.EncryptHeaders {
				return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: ref.Path, Message: "ZIP has no header encryption", ExitCode: -1}
			}
			if cipher != archive.EncryptionAES256 && cipher != archive.EncryptionZipCrypto {
				return archive.OperationPlan{}, &Error{Code: CodeInvalidRequest, Stage: "plan", Path: ref.Path, Message: "the ZIP update cipher must be aes256 or zipCrypto", ExitCode: -1}
			}
		}
	}
	rebuildNeeded := mode == archive.UpdatePasswordNone || mode == archive.UpdatePasswordSet || len(u.Copies) > 0 || oldUnsafe
	if rebuildNeeded && !e.updateAdvancedFeatures() {
		return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: ref.Path, Message: "the worker does not advertise rawEntryDecode and rebuildToStage required for whole-archive rebuild", ExitCode: -1}
	}
	spec := archive.UpdateSpec{
		Mode: u.Mode, Inputs: append([]archive.UpdateInput(nil), u.Inputs...),
		DeleteIndices: append([]uint32(nil), u.DeleteIndices...),
		Renames:       append([]archive.UpdateRename(nil), u.Renames...),
		Copies:        append([]archive.UpdateCopy(nil), u.Copies...),
		Comments:      append([]archive.UpdateComment(nil), u.Comments...),
		PasswordMode:  mode, Cipher: cipher, EncryptHeaders: encryptHeaders,
		SourceHeaderEncrypted: sourceHeaderEncrypted,
	}
	var fullInputs []archive.UpdateInputEntry
	if len(spec.Inputs) > 0 {
		full, scanErr := scanUpdateInputs(ctx, spec.Inputs, e.listingLimits(), nil, "plan")
		if scanErr != nil {
			return archive.OperationPlan{}, scanErr
		}
		fullInputs = full
		binding, berr := archive.UpdateInputBindingFromEntries(full)
		if berr != nil {
			return archive.OperationPlan{}, updatePlanError("plan", ref.Path, berr)
		}
		spec.InputBinding = &binding
	}
	steps, cerr := buildUpdateChain(oldEntries, fullInputs, spec, format, oldUnsafe)
	if cerr != nil {
		return archive.OperationPlan{}, updatePlanError("plan", ref.Path, cerr)
	}
	if _, _, berr := updateChainBounds(oldEntries, fullInputs, spec, steps); berr != nil {
		return archive.OperationPlan{}, updatePlanError("plan", ref.Path, berr)
	}
	if format == archive.FormatZip {
		// Plan reads the raw central directory for the same reason Run does:
		// the SDK item comment is a BSTR that stops at the first NUL, so a raw
		// NUL tail is invisible in the metadata listing. Parsing here fails
		// closed on an unreadable/mismatched central directory before any
		// write, and lets a whole-archive rebuild refuse a retained or copied
		// item comment NUL tail early instead of only at Run. A new comment
		// step replaces the item's comment bytes (comment text is validated
		// NUL-free), and a deleted item is not retained, so both stay allowed.
		oldZip, zerr := parseZipRawComments(ref.Path, raw.Items)
		if zerr != nil {
			return archive.OperationPlan{}, asEngineError(zerr, "plan")
		}
		if rebuildNeeded {
			nulByPath := make(map[string]bool, len(raw.Items))
			for i, it := range raw.Items {
				if oldZip.itemHasNUL(i) {
					nulByPath[it.Path] = true
				}
			}
			for _, c := range spec.Comments {
				if int(c.Index) < len(oldEntries) {
					delete(nulByPath, oldEntries[c.Index].Path)
				}
			}
			cur := oldEntries
			if len(spec.Inputs) > 0 {
				resolved, rerr := archive.ResolveUpdate(oldEntries, fullInputs, archive.UpdateSpec{Mode: spec.Mode, Inputs: spec.Inputs})
				if rerr != nil {
					return archive.OperationPlan{}, updatePlanError("plan", ref.Path, rerr)
				}
				cur = updateOldEntriesFromExpected(resolved.Expected)
			}
			md, mr, mc, _, merr := mapOriginalIndices(oldEntries, cur, spec.DeleteIndices, spec.Renames, spec.Copies, nil)
			if merr != nil {
				return archive.OperationPlan{}, updatePlanError("plan", ref.Path, merr)
			}
			resolved, rerr := archive.ResolveRebuild(cur, archive.UpdateSpec{DeleteIndices: md, Renames: mr, Copies: mc, PasswordMode: mode})
			if rerr != nil {
				return archive.OperationPlan{}, updatePlanError("plan", ref.Path, rerr)
			}
			for _, idx := range resolved.RetainedOld {
				if int(idx) >= len(cur) {
					continue
				}
				if nulByPath[cur[idx].Path] {
					return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: ref.Path, Message: fmt.Sprintf("the old item comment of %q contains a NUL tail that the whole-archive rebuild can not preserve; replace that item's comment or delete the item first", cur[idx].Path), ExitCode: -1}
				}
			}
		}
	}
	digest, derr := digestUpdateFile(ctx, ref.Path, "plan")
	if derr != nil {
		return archive.OperationPlan{}, derr
	}
	if existing2, ierr3 := root.Inspect(rel); ierr3 != nil || existing2.Kind != safefs.OutputFile || existing2.Identity.String() != targetIdentity {
		return archive.OperationPlan{}, &Error{Code: CodeSourceChanged, Stage: "plan", Path: ref.Path, Message: "the archive changed while the update was planned; re-plan", ExitCode: -1}
	}
	if digest.Size <= 0 {
		return archive.OperationPlan{}, &Error{Code: CodeCorrupt, Stage: "plan", Path: ref.Path, Message: "the archive to modify is empty", ExitCode: -1}
	}
	spec.SourceSHA256 = digest.SHA256
	spec.SourceSize = digest.Size
	spec.SourceMTimeNano = digest.MTimeNano
	spec.TargetIdentity = targetIdentity
	spec.TargetRootIdentity = rootID
	spec.SourceEncrypted = encrypted
	if err := spec.Validate(); err != nil {
		return archive.OperationPlan{}, updatePlanError("plan", ref.Path, err)
	}
	inputSources := make([]string, 0, len(spec.Inputs))
	for _, in := range spec.Inputs {
		inputSources = append(inputSources, in.Source)
	}
	fp, ferr := buildFingerprint(archive.OperationModify, &ref, inputSources, targetDir, rootID, false)
	if ferr != nil {
		return archive.OperationPlan{}, ferr
	}
	var params *archive.ResolvedParameters
	if req.Codec != "" || !req.Level.IsAuto() || len(req.CustomParameters) > 0 {
		sel, serr := e.archiveCatalog().Resolve(archive.Choice{
			Format: format, Codec: req.Codec, Level: req.Level, Encryption: archive.Encryption{},
			Values: append([]archive.Property(nil), req.CustomParameters...),
		})
		if serr != nil {
			return archive.OperationPlan{}, archivePlanError("plan", ref.Path, serr)
		}
		p := archive.ResolvedParameters{Codec: sel.Codec, Level: sel.Level, Encryption: sel.Encryption, Parameters: append([]archive.ParameterValue(nil), sel.Parameters...)}
		params = &p
	}
	var warnings []archive.Warning
	if format == archive.Format7z && rebuildNeeded && !e.client.itemAttrib {
		// The worker cannot expose the raw kpidAttrib (7z Unix mode lives in its
		// high 16 bits). The native rebuild forwards the old property, but the
		// host does not independently verify that field; say so instead of
		// claiming complete 7z metadata fidelity.
		warnings = append(warnings, archive.Warning{Code: warnAttribUnverified, Message: "the worker does not advertise itemAttrib; the rebuilt 7z Unix mode attribute is forwarded by the native rebuild but was not independently verified by the host"})
	}
	plan := archive.OperationPlan{
		SnapshotID: e.snapshot, Build: e.build, Operation: archive.OperationModify, Format: format,
		Source: archive.Source{Archive: &ref, Inputs: inputSources, Fingerprint: fp.digest()},
		Target: archive.Target{Root: targetDir, Name: targetName}, Parameters: params,
		Overwrite: overwrite, Update: &spec, Warnings: warnings,
	}
	state := &planState{listing: &raw.Listing, fp: fp, update: &updatePlanState{rootID: rootID, targetIdentity: targetIdentity, advanced: true, sourceHeaderEncrypted: sourceHeaderEncrypted}}
	return e.finalizePlan(plan, state, true)
}

// --- advanced run helpers ---------------------------------------------------

// updateReaderPrompter routes the generic "password" prompts of reader/extract
// clients to one explicit update role: the old archive and every intermediate
// archive are read with the source role, while the final set-encrypted archive
// is read with the new role. It never borrows the new key for the old snapshot.
type updateReaderPrompter struct {
	p       *updateRunPrompter
	newRole bool
}

func (r updateReaderPrompter) Password(ctx context.Context, prompt Prompt) (Secret, error) {
	if r.p == nil {
		return Secret{}, errors.New("no update prompter is configured")
	}
	// Worker reader prompts carry the generic "password" kind; rawEntryDecode
	// always asks with the source role even when it decodes the freshly built
	// output archive. When the reader is bound to the new archive, both are
	// aliased to the new role so the old key is never offered for the output.
	if prompt.Kind == "password" || prompt.Kind == updateSourcePasswordPrompt {
		if r.newRole {
			prompt.Kind = updateNewPasswordPrompt
		} else {
			prompt.Kind = updateSourcePasswordPrompt
		}
	}
	return r.p.Password(ctx, prompt)
}

type chainArchiveState struct {
	snap            *updateSourceSnapshot
	raw             rawListing
	meta            UpdateMetadata
	entries         []archive.UpdateOldEntry
	zipComments     *zipRawComments
	headerEncrypted bool
	isOriginal      bool
}

type chainRun struct {
	e             *Engine
	plan          archive.OperationPlan
	opts          archive.RunOptions
	root          *safefs.Root
	finalPath     string
	targetName    string
	targetRel     safefs.RelativePath
	budget        runBudget
	ceilings      UpdateRebuildCeilings
	runLimit      int64
	perFileBytes  int64
	rolePrompter  *updateRunPrompter
	props         []archive.Property
	inputEntries  []archive.UpdateInputEntry
	mode          archive.UpdatePasswordMode
	oldEncrypted  bool
	oldHeaderEnc  bool
	listingLimits *resourcebudget.ListingLimits
	oldEntries    []archive.UpdateOldEntry
	oldRaw        rawListing
	oldZip        *zipRawComments
	writeCodecs   []archive.Codec
}

func (r *chainRun) sourceCtx(ctx context.Context) context.Context {
	if r.rolePrompter == nil {
		return ctx
	}
	return WithPrompter(ctx, updateReaderPrompter{p: r.rolePrompter, newRole: false})
}

func (r *chainRun) outputCtx(ctx context.Context) context.Context {
	if r.rolePrompter == nil {
		return ctx
	}
	return WithPrompter(ctx, updateReaderPrompter{p: r.rolePrompter, newRole: r.mode == archive.UpdatePasswordSet})
}

func (r *chainRun) verifySnapshot(ctx context.Context, snap *updateSourceSnapshot) *Error {
	if snap == nil || snap.path == "" {
		return &Error{Code: CodePlanStale, Stage: "verify", Message: "a private chain snapshot is missing", ExitCode: -1}
	}
	digest, derr := digestPath(ctx, snap.path)
	if derr != nil {
		return asEngineError(derr, "verify")
	}
	if digest.Size != snap.size || !strings.EqualFold(digest.SHA256, snap.sha256) {
		return &Error{Code: CodePlanStale, Stage: "verify", Message: "a private chain snapshot changed during the update", ExitCode: -1}
	}
	return nil
}

func hashFileHeader64k(path string) (string, *Error) {
	f, err := os.Open(path)
	if err != nil {
		return "", &Error{Code: CodeIO, Stage: "verify", Message: "can't open the private archive snapshot", ExitCode: -1}
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 64<<10)
	n, rerr := io.ReadFull(f, buf)
	if rerr != nil && rerr != io.ErrUnexpectedEOF && rerr != io.EOF {
		return "", &Error{Code: CodeIO, Stage: "verify", Message: "can't read the private archive snapshot", ExitCode: -1}
	}
	h.Write(buf[:n])
	return hex.EncodeToString(h.Sum(nil)), nil
}

// snapshotStageOutput copies one staged archive into a private snapshot and
// records its size, mtime, header and full hash for the next round.
func snapshotStageOutput(ctx context.Context, stage *safefs.Stage, rel safefs.RelativePath, maxBytes int64) (*updateSourceSnapshot, *Error) {
	newPath, cleanupFn, digest, err := snapshotStagedArchive(ctx, stage, rel, maxBytes)
	if err != nil {
		return nil, asEngineError(err, "verify")
	}
	snap := &updateSourceSnapshot{path: newPath, dir: filepath.Dir(newPath), size: digest.Size, sha256: digest.SHA256, crc32: digest.CRC32}
	fail := func(e *Error) (*updateSourceSnapshot, *Error) {
		if cerr := cleanupFn(); cerr != nil {
			e = cleanupUpdateSnapshotError(e, cerr, "private new-archive snapshot")
		}
		return nil, e
	}
	again, derr := digestPath(ctx, newPath)
	if derr != nil {
		return fail(asEngineError(derr, "verify"))
	}
	if again != digest {
		return fail(verificationError("verify", "", "the private new-archive snapshot differs from the staged archive"))
	}
	info, ierr := os.Lstat(newPath)
	if ierr != nil || !info.Mode().IsRegular() || info.Size() != digest.Size {
		return fail(&Error{Code: CodeIO, Stage: "verify", Message: "the private new-archive snapshot is inconsistent", ExitCode: -1})
	}
	snap.mtimeNano = info.ModTime().UnixNano()
	header, herr := hashFileHeader64k(newPath)
	if herr != nil {
		return fail(herr)
	}
	snap.headerSHA = header
	return snap, nil
}

// decodeRawToPrivateStage decodes the selected old indices through
// rawEntryDecode into numeric regular spool files of a private verification
// stage and returns their hashes. Old names are never used as OS paths and
// links are never created as OS links.
func (e *Engine) decodeRawToPrivateStage(ctx context.Context, snap *updateSourceSnapshot, format archive.Format, needed []uint32, oldByIndex map[uint32]archive.UpdateOldEntry, needsSourcePassword bool, limit *StageLimits, listingLimits *resourcebudget.ListingLimits) (out map[uint32]archive.UpdateDecodedEntry, err *Error) {
	out = make(map[uint32]archive.UpdateDecodedEntry, len(needed))
	nonDir := make([]uint32, 0, len(needed))
	for _, idx := range needed {
		old, ok := oldByIndex[idx]
		if !ok {
			return nil, &Error{Code: CodeInvalidRequest, Stage: "run", Message: "a raw decode index is missing from the current listing", ExitCode: -1}
		}
		if old.Directory {
			out[idx] = archive.UpdateDecodedEntry{Path: old.Path, Directory: true}
			continue
		}
		nonDir = append(nonDir, idx)
	}
	if len(nonDir) == 0 {
		return out, nil
	}
	sort.Slice(nonDir, func(i, j int) bool { return nonDir[i] < nonDir[j] })
	pv, oerr := openPrivateVerifyRoot()
	if oerr != nil {
		return nil, oerr
	}
	defer func() {
		if cerr := pv.cleanup(); cerr != nil {
			if err == nil {
				err = cerr
			} else {
				err = asEngineError(markCleanupIncomplete(err, "; private verification cleanup failed"), "verify")
			}
		}
	}()
	writer, werr := e.startStageWriter(ctx, pv.stage)
	if werr != nil {
		return nil, werr
	}
	entries := make([]RawEntryRef, 0, len(nonDir))
	for _, idx := range nonDir {
		entries = append(entries, RawEntryRef{Index: idx, Path: fmt.Sprintf("raw/%d.bin", idx)})
	}
	srcPath := snap.path
	var res RawEntryDecodeResult
	var opErr error
	func() {
		defer writer.Close()
		res, opErr = writer.RawEntryDecode(ctx, RawEntryDecodeInput{
			StageIdentifier: pv.stage.Identity(), Source: srcPath, Format: format, Entries: entries,
			NeedsSourcePassword: needsSourcePassword,
			SourceFingerprint:   UpdateFingerprint{Size: snap.size, MTimeNano: snap.mtimeNano, HeaderSHA256: snap.headerSHA},
			Limits:              limit,
		}, nil)
	}()
	if opErr != nil {
		if errors.Is(opErr, context.Canceled) || errors.Is(opErr, context.DeadlineExceeded) {
			return nil, asEngineError(contextError("verify", "", opErr), "verify")
		}
		return nil, asEngineError(opErr, "verify")
	}
	if res.Outcome != StageOutcomeSuccess {
		return nil, verificationError("verify", "", "the private raw decode did not report success")
	}
	tree, _, lerr := listAndDigestStagedTree(ctx, pv.stage, listingLimits)
	if lerr != nil {
		return nil, asEngineError(lerr, "verify")
	}
	if tree.Files != len(entries) {
		return nil, verificationError("verify", "", "the private raw decode produced an unexpected number of payload files")
	}
	for _, idx := range nonDir {
		old := oldByIndex[idx]
		p := fmt.Sprintf("raw/%d.bin", idx)
		ent, ok := tree.Entries[p]
		if !ok || ent.Kind != safefs.OutputFile {
			return nil, verificationError("verify", old.Path, "the private raw decode is missing a requested payload")
		}
		if old.LinkTarget != "" {
			rel, perr := safefs.ParseRelativePath(p)
			if perr != nil {
				return nil, verificationError("verify", old.Path, "the raw payload path is invalid")
			}
			f, ferr := pv.stage.OpenRead(rel)
			if ferr != nil {
				return nil, verificationError("verify", old.Path, "the raw link payload can not be read")
			}
			data, rerr := io.ReadAll(io.LimitReader(f, int64(len(old.LinkTarget))+1))
			_ = f.Close()
			if rerr != nil || string(data) != old.LinkTarget {
				return nil, verificationError("verify", old.Path, "the decoded old link payload does not match the old link target")
			}
			out[idx] = archive.UpdateDecodedEntry{Path: old.Path, LinkTarget: old.LinkTarget}
			continue
		}
		if old.HasSize && ent.Size != old.Size {
			return nil, verificationError("verify", old.Path, "the decoded old payload size differs from the declared size")
		}
		if old.HasCRC && ent.CRC32 != old.CRC32 {
			return nil, verificationError("verify", old.Path, "the decoded old payload CRC differs from the declared CRC")
		}
		if ent.SHA256 == "" {
			return nil, verificationError("verify", old.Path, "the decoded old payload has no content digest")
		}
		out[idx] = archive.UpdateDecodedEntry{Path: old.Path, Size: ent.Size, CRC32: ent.CRC32, SHA256: ent.SHA256}
	}
	if cerr := pv.cleanup(); cerr != nil {
		return nil, cerr
	}
	return out, nil
}

func snapshotDigestOf(s *updateSourceSnapshot) stagedDigest {
	if s == nil {
		return stagedDigest{}
	}
	return stagedDigest{Size: s.size, CRC32: s.crc32, SHA256: s.sha256}
}

func (r *chainRun) oldDecodeLimit(prevActual int64) *StageLimits {
	return &StageLimits{TotalBytes: r.runLimit - r.ceilings.SourceBytes - prevActual, PerFileBytes: r.perFileBytes}
}

// prevSnapshotBytes is the previous *output* snapshot retained during a round.
// The first round's cur.snap is the original archive snapshot counted as O, so
// it is not counted twice; later rounds keep the original snapshot O plus the
// previous round's output snapshot.
func (r *chainRun) prevSnapshotBytes(cur *chainArchiveState) int64 {
	if cur == nil || cur.isOriginal {
		return 0
	}
	return cur.snap.size
}

func (r *chainRun) writerLimit(prevActual int64) *StageLimits {
	return &StageLimits{TotalBytes: r.runLimit - r.ceilings.SourceBytes - prevActual, PerFileBytes: r.perFileBytes}
}

func (r *chainRun) newDecodeLimit() *StageLimits {
	return &StageLimits{TotalBytes: r.ceilings.NewDecodeTotal, PerFileBytes: r.perFileBytes}
}

func (r *chainRun) cleanupStageOn(stage *safefs.Stage, err *Error) *Error {
	if stage == nil {
		return err
	}
	if cerr := cleanupStageForRun(r.root, stage); cerr != nil {
		if err == nil {
			return &Error{Code: CodeIO, Stage: "verify", Path: r.finalPath, Message: "the staging directory could not be removed", ExitCode: -1, CleanupIncomplete: true}
		}
		return asEngineError(markCleanupIncomplete(err, "; staging cleanup failed"), "verify")
	}
	return err
}

func (r *chainRun) cleanupSnapOn(snap *updateSourceSnapshot, err *Error) *Error {
	if snap == nil || snap.cleaned {
		return err
	}
	if cerr := snap.cleanup(); cerr != nil {
		if err == nil {
			return &Error{Code: CodeIO, Stage: "verify", Path: r.finalPath, Message: "a private chain snapshot could not be removed", ExitCode: -1, CleanupIncomplete: true}
		}
		return asEngineError(markCleanupIncomplete(err, "; private chain snapshot cleanup failed"), "verify")
	}
	return err
}

// mapStepIndices maps one step's original-archive indices to the current
// verified archive by path. Old indices are never reused for a different item.
func (r *chainRun) mapStepIndices(step updateChainStep, cur *chainArchiveState) (updateChainStep, error) {
	byPath := make(map[string]uint32, len(cur.entries))
	for _, e := range cur.entries {
		byPath[e.Path] = e.Index
	}
	find := func(origIdx uint32) (uint32, error) {
		if int(origIdx) >= len(r.oldEntries) {
			return 0, fmt.Errorf("%w: an update index is out of range", archive.ErrInvalid)
		}
		p := r.oldEntries[origIdx].Path
		idx, ok := byPath[p]
		if !ok {
			return 0, fmt.Errorf("%w: an update action references archive item %q which a previous update step removed", archive.ErrInvalid, p)
		}
		return idx, nil
	}
	out := step
	out.deleteIndices = nil
	out.renames = nil
	out.copies = nil
	out.comments = nil
	for _, d := range step.deleteIndices {
		i, err := find(d)
		if err != nil {
			return updateChainStep{}, err
		}
		out.deleteIndices = append(out.deleteIndices, i)
	}
	for _, rn := range step.renames {
		i, err := find(rn.Index)
		if err != nil {
			return updateChainStep{}, err
		}
		out.renames = append(out.renames, archive.UpdateRename{Index: i, Path: rn.Path})
	}
	for _, cp := range step.copies {
		i, err := find(cp.SourceIndex)
		if err != nil {
			return updateChainStep{}, err
		}
		out.copies = append(out.copies, archive.UpdateCopy{SourceIndex: i, Path: cp.Path})
	}
	for _, cm := range step.comments {
		i, err := find(cm.Index)
		if err != nil {
			return updateChainStep{}, err
		}
		out.comments = append(out.comments, archive.UpdateComment{Index: i, Comment: cm.Comment})
	}
	return out, nil
}

func (r *chainRun) rebuildEncryptionProps() []archive.Property {
	if r.mode != archive.UpdatePasswordSet {
		return nil
	}
	if r.plan.Format == archive.Format7z {
		he := "off"
		if r.plan.Update.EncryptHeaders {
			he = "on"
		}
		return []archive.Property{{Key: "he", Value: he}}
	}
	em := "AES256"
	if r.plan.Update.Cipher == archive.EncryptionZipCrypto {
		em = "ZipCrypto"
	}
	return []archive.Property{{Key: "em", Value: em}}
}

func rebuildExpectedCipher(format archive.Format, mode archive.UpdatePasswordMode, setCipher archive.EncryptionMode, oldProfile archive.UpdateEncryptionProfile, payloadItems int) (string, bool) {
	switch mode {
	case archive.UpdatePasswordNone:
		return "plain", false
	case archive.UpdatePasswordSet:
		if format == archive.Format7z {
			if payloadItems > 0 || oldProfile.Encrypted || oldProfile.HeaderEncrypted {
				return "7zAES", false
			}
			return "plain", true
		}
		if payloadItems > 0 {
			if setCipher == archive.EncryptionZipCrypto {
				return "ZipCrypto", false
			}
			return "AES256", false
		}
		return "plain", false
	default:
		if oldProfile.Encrypted || oldProfile.HeaderEncrypted {
			if format == archive.Format7z {
				return "7zAES", false
			}
			if oldProfile.ZipCrypto {
				return "ZipCrypto", false
			}
			return "AES256", false
		}
		return "plain", false
	}
}

func expectedRebuildItemEncrypted(format archive.Format, mode archive.UpdatePasswordMode, exp archive.UpdateExpectedEntry) bool {
	switch mode {
	case archive.UpdatePasswordNone:
		return false
	case archive.UpdatePasswordSet:
		if exp.Directory {
			return false
		}
		if format == archive.Format7z {
			size := exp.Size
			if exp.LinkTarget != "" {
				size = int64(len(exp.LinkTarget))
			}
			return size > 0
		}
		return true
	default:
		return exp.Encrypted
	}
}

func expectedRebuildCipherName(format archive.Format, mode archive.UpdatePasswordMode, setCipher archive.EncryptionMode, oldProfile archive.UpdateEncryptionProfile) archive.UpdateCipher {
	if format == archive.Format7z {
		return archive.UpdateCipher7zAES
	}
	if mode == archive.UpdatePasswordSet {
		if setCipher == archive.EncryptionZipCrypto {
			return archive.UpdateCipherZipCrypto
		}
		return archive.UpdateCipherAES256
	}
	if oldProfile.ZipCrypto {
		return archive.UpdateCipherZipCrypto
	}
	return archive.UpdateCipherAES256
}

func (r *chainRun) runUpdateStep(ctx context.Context, cur *chainArchiveState, step updateChainStep, final bool) (*chainArchiveState, *safefs.Stage, stagedDigest, *Error) {
	no := func(e *Error) (*chainArchiveState, *safefs.Stage, stagedDigest, *Error) {
		return nil, nil, stagedDigest{}, e
	}
	mapped, merr := r.mapStepIndices(step, cur)
	if merr != nil {
		return no(updatePlanError("run", r.finalPath, merr))
	}
	stepSpec := archive.UpdateSpec{Mode: mapped.mode, Inputs: mapped.inputs, DeleteIndices: mapped.deleteIndices, Renames: mapped.renames, Comments: mapped.comments}
	resolved, rerr := archive.ResolveUpdate(cur.entries, r.inputEntries, stepSpec)
	if rerr != nil {
		return no(updatePlanError("run", r.finalPath, rerr))
	}
	oldCtx := r.sourceCtx(ctx)
	if len(resolved.RetainedOld) > 0 {
		approved, aerr := updateApprovedEntries(cur.raw, resolved.RetainedOld)
		if aerr != nil {
			return no(aerr)
		}
		oldSrc, nerr := NewFileSource(cur.snap.path)
		if nerr != nil {
			return no(asEngineError(redactUpdatePrivateError(nerr, "verify", cur.snap.path, r.finalPath), "verify"))
		}
		decodedTree, derr := r.e.decodeToPrivateStage(oldCtx, oldSrc, approved, r.oldDecodeLimit(r.prevSnapshotBytes(cur)), r.listingLimits)
		if derr != nil {
			return no(asEngineError(redactUpdatePrivateError(derr, "verify", cur.snap.path, r.finalPath), "verify"))
		}
		decodedMap, dmerr := updateDecodedMap(decodedTree, approved)
		if dmerr != nil {
			return no(dmerr)
		}
		if berr := archive.BindUpdateOldContent(&resolved, decodedMap); berr != nil {
			return no(verificationError("verify", r.finalPath, berr.Error()))
		}
	}
	if verr := r.verifySnapshot(ctx, cur.snap); verr != nil {
		return no(verr)
	}
	stage, sterr := r.root.Stage()
	if sterr != nil {
		return no(&Error{Code: CodeIO, Stage: "run", Path: r.rootPath(), Message: "can't create a private staging directory", ExitCode: -1})
	}
	fail := func(e *Error) (*chainArchiveState, *safefs.Stage, stagedDigest, *Error) {
		e = r.cleanupStageOn(stage, e)
		return nil, nil, stagedDigest{}, e
	}
	writer, werr := r.e.startStageWriter(ctx, stage)
	if werr != nil {
		return fail(werr)
	}
	stageInputs, sierr := updateStageInputs(stepSpec, r.inputEntries)
	if sierr != nil {
		_ = writer.Close()
		return fail(sierr)
	}
	var sres UpdateStageResult
	var opErr error
	func() {
		defer writer.Close()
		sres, opErr = writer.UpdateToStage(ctx, UpdateToStageInput{
			StageIdentifier: stage.Identity(), Archive: r.targetName, Source: cur.snap.path,
			Format: r.plan.Format, Mode: stepSpec.Mode, Inputs: stageInputs,
			DeleteIndices: mapped.deleteIndices, Renames: mapped.renames, Comments: mapped.comments,
			Properties: r.props, NeedsSourcePassword: r.oldEncrypted, NeedsNewPassword: false,
			SourceFingerprint: UpdateFingerprint{Size: cur.snap.size, MTimeNano: cur.snap.mtimeNano, HeaderSHA256: cur.snap.headerSHA},
			Limits:            r.writerLimit(r.prevSnapshotBytes(cur)),
		}, progressEmitter(r.opts))
	}()
	emitItemFailures(r.opts, sres.ItemFailures, r.finalPath)
	if opErr != nil {
		ee := redactUpdatePrivateError(opErr, "run", cur.snap.path, r.finalPath)
		return fail(asEngineError(ee, "run"))
	}
	if sres.Outcome != StageOutcomeSuccess || sres.Receipt == nil {
		return fail(&Error{Code: CodeEngineProtocol, Stage: "run", Path: r.finalPath, Message: "the staged update returned no success receipt", ExitCode: -1})
	}
	if sres.Counts.Failures != 0 || len(sres.ItemFailures) != 0 {
		return fail(verificationError("verify", r.finalPath, "the staged update reported item failures with a success outcome"))
	}
	if ctx.Err() != nil {
		return fail(asEngineError(contextError("run", r.finalPath, ctx.Err()), "run"))
	}
	if verr := verifyUpdateOriginalTarget(ctx, r.root, r.plan); verr != nil {
		return fail(verr)
	}
	if verr := r.verifySnapshot(ctx, cur.snap); verr != nil {
		return fail(verr)
	}
	tree, terr := listStagedTree(ctx, stage, r.listingLimits)
	if terr != nil {
		return fail(asEngineError(terr, "verify"))
	}
	if len(tree.Entries) != 1 || tree.Files != 1 || tree.Dirs != 0 || tree.Links != 0 {
		return fail(verificationError("verify", r.finalPath, "the staging tree does not contain exactly one produced archive file"))
	}
	staged, ok := tree.Entries[r.targetName]
	if !ok || staged.Kind != safefs.OutputFile {
		return fail(verificationError("verify", r.finalPath, "the produced archive is missing from the staging tree"))
	}
	stagedInfo, sierr2 := inspectStagedEntry(stage, r.targetRel)
	if sierr2 != nil {
		return fail(asEngineError(sierr2, "verify"))
	}
	if stagedInfo.Kind != safefs.OutputFile || stagedInfo.Size != staged.Size {
		return fail(verificationError("verify", r.finalPath, "the produced archive entry does not match the staged tree listing"))
	}
	if stagedInfo.Size > r.ceilings.OutputCap {
		return fail(quotaErrorFromBudget("run", r.finalPath, &resourcebudget.BudgetError{Kind: resourcebudget.LimitRunBytes, Limit: r.ceilings.OutputCap, Value: stagedInfo.Size}))
	}
	// The previous verified snapshot must be released before the new snapshot
	// and decode are taken; an unproven cleanup aborts instead of hiding the
	// retained bytes.
	if !cur.isOriginal {
		if cerr := cur.snap.cleanup(); cerr != nil {
			return fail(&Error{Code: CodeIO, Stage: "verify", Path: r.finalPath, Message: "the previous private chain snapshot could not be removed", ExitCode: -1, CleanupIncomplete: true})
		}
		cur.snap.cleaned = true
	}
	outSnap, snapErr := snapshotStageOutput(ctx, stage, r.targetRel, r.ceilings.OutputCap)
	if snapErr != nil {
		return fail(snapErr)
	}
	failSnap := func(e *Error) (*chainArchiveState, *safefs.Stage, stagedDigest, *Error) {
		e = r.cleanupSnapOn(outSnap, e)
		return fail(e)
	}
	if outSnap.size != stagedInfo.Size {
		return failSnap(verificationError("verify", r.finalPath, "the copied new archive snapshot size differs from the staged archive"))
	}
	reader, rerr3 := r.e.startReaderClient(ctx)
	if rerr3 != nil {
		return failSnap(rerr3)
	}
	outCtx := r.outputCtx(ctx)
	outSrc, nerr := NewFileSource(outSnap.path)
	if nerr != nil {
		_ = reader.Close()
		return failSnap(asEngineError(redactPrivatePath(asEngineError(nerr, "verify"), outSnap.path, r.finalPath), "verify"))
	}
	var newRaw rawListing
	var newTest TestResult
	var newMeta UpdateMetadata
	var readErr error
	func() {
		defer reader.Close()
		newRaw, readErr = reader.inspectRawLimited(outCtx, outSrc, r.listingLimits)
		if readErr != nil {
			return
		}
		newTest, readErr = reader.Test(outCtx, outSrc, progressEmitter(r.opts))
		if readErr != nil {
			return
		}
		if r.plan.Format == archive.Format7z && reader.itemAttrib {
			newMeta, readErr = reader.ItemMetadataWithAttrib(outCtx, outSrc, r.listingLimits)
		} else {
			newMeta, readErr = reader.ItemMetadata(outCtx, outSrc, r.listingLimits)
		}
	}()
	if readErr != nil {
		return failSnap(asEngineError(redactPrivatePath(asEngineError(readErr, "verify"), outSnap.path, r.finalPath), "verify"))
	}
	if newMeta.Summary.Format != string(r.plan.Format) {
		return failSnap(verificationError("verify", r.finalPath, "new item metadata format does not match the archive format"))
	}
	if alerr := validateUpdateMetadataAlignment(newRaw, newMeta); alerr != nil {
		return failSnap(alerr)
	}
	oldSummary, newSummary := cur.meta.Summary, newMeta.Summary
	if oldSummary.ArchiveCommentState != newSummary.ArchiveCommentState || oldSummary.ArchiveComment != newSummary.ArchiveComment ||
		oldSummary.HasFileTimeType != newSummary.HasFileTimeType || oldSummary.FileTimeType != newSummary.FileTimeType {
		return failSnap(verificationError("verify", r.finalPath, "archive-level metadata changed during the update"))
	}
	files, dirs, verr := verifyUpdatedArchive(outCtx, r.plan, cur.raw, cur.meta, newRaw, newTest, newMeta, resolved, r.inputEntries, r.writeCodecs)
	if verr != nil {
		return failSnap(verr)
	}
	if cverr := r.e.verifyUpdatedContent(outCtx, outSnap.path, newRaw, resolved, r.newDecodeLimit(), r.listingLimits); cverr != nil {
		return failSnap(asEngineError(redactPrivatePath(asEngineError(cverr, "verify"), outSnap.path, r.finalPath), "verify"))
	}
	afterSnap, hderr := digestPath(ctx, outSnap.path)
	if hderr != nil {
		return failSnap(asEngineError(hderr, "verify"))
	}
	if afterSnap != snapshotDigestOf(outSnap) {
		return failSnap(verificationError("verify", r.finalPath, "the private new-archive snapshot changed during verification"))
	}
	afterStage, sderr := digestStagedFile(ctx, stage, r.targetRel)
	if sderr != nil {
		return failSnap(asEngineError(sderr, "verify"))
	}
	if afterStage != snapshotDigestOf(outSnap) {
		return failSnap(verificationError("verify", r.finalPath, "the staged archive changed during verification"))
	}
	afterEntry, ierr3 := inspectStagedEntry(stage, r.targetRel)
	if ierr3 != nil {
		return failSnap(asEngineError(ierr3, "verify"))
	}
	if afterEntry.Kind != safefs.OutputFile || afterEntry.Identity != stagedInfo.Identity || afterEntry.Size != stagedInfo.Size {
		return failSnap(verificationError("verify", r.finalPath, "the produced archive identity changed during verification"))
	}
	var newZip *zipRawComments
	if r.plan.Format == archive.FormatZip {
		var zerr *Error
		newZip, zerr = parseZipRawComments(outSnap.path, newRaw.Items)
		if zerr != nil {
			return failSnap(asEngineError(redactPrivatePath(zerr, outSnap.path, r.finalPath), "verify"))
		}
	}
	_ = files
	_ = dirs
	newEntries, neErr := updateOldEntriesFrom(newRaw, newMeta.Summary, newMeta.Items)
	if neErr != nil {
		return failSnap(neErr)
	}
	outState := &chainArchiveState{
		snap: outSnap, raw: newRaw, meta: newMeta,
		entries:     newEntries,
		zipComments: newZip, headerEncrypted: r.oldHeaderEnc, isOriginal: false,
	}
	if final {
		return outState, stage, snapshotDigestOf(outSnap), nil
	}
	if cerr := cleanupStageForRun(r.root, stage); cerr != nil {
		return failSnap(&Error{Code: CodeIO, Stage: "verify", Path: r.finalPath, Message: "the staging directory could not be removed", ExitCode: -1, CleanupIncomplete: true})
	}
	return outState, nil, stagedDigest{}, nil
}

func (r *chainRun) rootPath() string { return r.plan.Target.Root }

// verifyRebuiltListing checks the fresh rebuilt archive index, test counts,
// method codecs, uniform encryption/cipher and archive-level comments against
// the expected tree. All-newData re-encoding is expected to change compression
// methods; content and metadata are verified separately.
func verifyRebuiltListing(plan archive.OperationPlan, cur *chainArchiveState, resolved archive.UpdateResolved, newRaw rawListing, newTest TestResult, newMeta UpdateMetadata, newZip *zipRawComments, oldProfile archive.UpdateEncryptionProfile, allowedCodecs []archive.Codec) (int, int, *Error) {
	expected := resolved.Expected
	if newRaw.Listing.Format != plan.Format {
		return 0, 0, verificationError("verify", "", "the produced archive format differs from the plan")
	}
	if len(newRaw.Items) != len(expected) {
		return 0, 0, verificationError("verify", "", fmt.Sprintf("the produced archive has %d entries, want %d", len(newRaw.Items), len(expected)))
	}
	if len(newTest.ItemFailures) != 0 || newTest.Failures != 0 {
		return 0, 0, &Error{Code: CodeCorrupt, Stage: "verify", Message: "the produced archive failed the Core integrity test", ExitCode: -1}
	}
	mode := effectiveUpdatePasswordMode(plan.Update)
	if plan.Format == archive.FormatZip {
		if cur.zipComments == nil || newZip == nil {
			return 0, 0, verificationError("verify", "", "the raw ZIP comment evidence is missing")
		}
		if cur.zipComments.hasRoot != newZip.hasRoot || !bytes.Equal(cur.zipComments.root, newZip.root) {
			return 0, 0, verificationError("verify", "", "the raw ZIP archive comment changed during the rebuild")
		}
	}
	seen := make(map[string]struct{}, len(newRaw.Items))
	rawFiles, rawDirs := 0, 0
	for _, item := range newRaw.Items {
		if _, dup := seen[item.Path]; dup {
			return 0, 0, verificationError("verify", item.Path, "the produced archive contains a duplicate entry path")
		}
		seen[item.Path] = struct{}{}
		exp, ok := expected[item.Path]
		if !ok {
			return 0, 0, verificationError("verify", item.Path, "the produced archive contains an unexpected entry")
		}
		if item.IsDirectory != exp.Directory {
			return 0, 0, verificationError("verify", item.Path, "the produced archive entry kind differs from the expected tree")
		}
		if item.LinkTarget != exp.LinkTarget {
			return 0, 0, verificationError("verify", item.Path, "the produced archive link target differs from the expected tree")
		}
		if item.IsDirectory {
			rawDirs++
			if item.IsEncrypted {
				return 0, 0, verificationError("verify", item.Path, "a directory entry is marked encrypted")
			}
			continue
		}
		rawFiles++
		if exp.HasSize && item.HasSize && int64(item.Size) != exp.Size {
			return 0, 0, verificationError("verify", item.Path, "a rebuilt entry changed its size")
		}
		if exp.LinkTarget == "" && (!item.HasSize || int64(item.Size) != exp.Size) {
			return 0, 0, verificationError("verify", item.Path, "a rebuilt file entry size differs from the expected tree")
		}
		wantEnc := expectedRebuildItemEncrypted(plan.Format, mode, exp)
		if item.IsEncrypted != wantEnc {
			return 0, 0, verificationError("verify", item.Path, "a rebuilt entry has an unexpected encryption state for the requested password mode")
		}
		if item.IsEncrypted {
			wantCipher := expectedRebuildCipherName(plan.Format, mode, plan.Update.Cipher, oldProfile)
			if got := archive.ClassifyUpdateItemCipher(plan.Format, item.Method, true); got != wantCipher {
				return 0, 0, verificationError("verify", item.Path, fmt.Sprintf("a rebuilt entry uses cipher %q, want %q", got, wantCipher))
			}
		}
		if strings.TrimSpace(item.Method) == "" {
			return 0, 0, verificationError("verify", item.Path, "a rebuilt entry has no compression method")
		}
		codec, known := verificationMethodCodec(item.Method)
		if !known {
			return 0, 0, verificationError("verify", item.Path, "a rebuilt entry uses an unrecognized compression method")
		}
		if codec == "" {
			codec = archive.CodecStore
		}
		if len(allowedCodecs) == 0 {
			if codec != archive.CodecStore {
				return 0, 0, verificationError("verify", item.Path, "the rebuilt archive uses a compressed method for a store-only format")
			}
		} else if !slicesContainsCodec(allowedCodecs, codec) {
			return 0, 0, verificationError("verify", item.Path, fmt.Sprintf("the rebuilt archive uses method %q, which is not offered for %s in this build", item.Method, plan.Format))
		}
	}
	if newTest.Files != rawFiles || newTest.Folders != rawDirs {
		return 0, 0, verificationError("verify", "", fmt.Sprintf("the Core test counts (%d files, %d directories) do not match the produced archive tree (%d files, %d directories)", newTest.Files, newTest.Folders, rawFiles, rawDirs))
	}
	oldSummary, newSummary := cur.meta.Summary, newMeta.Summary
	if oldSummary.ArchiveCommentState != newSummary.ArchiveCommentState || oldSummary.ArchiveComment != newSummary.ArchiveComment ||
		oldSummary.HasFileTimeType != newSummary.HasFileTimeType || oldSummary.FileTimeType != newSummary.FileTimeType {
		return 0, 0, verificationError("verify", "", "archive-level metadata changed during the rebuild")
	}
	return rawFiles, rawDirs, nil
}

func slicesContainsCodec(list []archive.Codec, c archive.Codec) bool {
	for _, x := range list {
		if x == c {
			return true
		}
	}
	return false
}

// verifyRebuiltMetadata checks the SDK-observable metadata of every rebuilt
// item: exact FILETIME values (no tolerance), ZIP representation normalization
// to windows/100ns with the same value, link targets, POSIX mode where the
// protocol exposes it and comment state/text. 7z stores Unix mode in the
// attrib high bits, which the current worker protocol does not expose; that
// part is preserved by the native property copy and is not claimed as host
// verified here.
func verifyRebuiltMetadata(cur *chainArchiveState, newRaw rawListing, newMeta UpdateMetadata, resolved archive.UpdateResolved, format archive.Format) *Error {
	oldItems := make(map[uint32]UpdateMetadataItem, len(cur.meta.Items))
	for _, it := range cur.meta.Items {
		oldItems[it.Index] = it
	}
	newItems := make(map[uint32]UpdateMetadataItem, len(newMeta.Items))
	for _, it := range newMeta.Items {
		newItems[it.Index] = it
	}
	for _, item := range newRaw.Items {
		exp, ok := resolved.Expected[item.Path]
		if !ok {
			continue
		}
		if exp.FromOldIndex == nil {
			return verificationError("verify", item.Path, "a rebuilt item has no old source index")
		}
		oldItem, ok := oldItems[*exp.FromOldIndex]
		if !ok {
			return verificationError("verify", item.Path, "the old archive item metadata is missing")
		}
		m, ok := newItems[item.Index]
		if !ok {
			return verificationError("verify", item.Path, "the produced archive item metadata is missing")
		}
		if m.Path != item.Path {
			return verificationError("verify", item.Path, "the produced archive item metadata path does not match the listing")
		}
		if m.HasMTime != oldItem.HasMTime || m.MTimeFiletime != oldItem.MTimeFiletime {
			return verificationError("verify", item.Path, "a rebuilt entry changed its mtime FILETIME value")
		}
		if oldItem.MTimeNs100 != 0 || m.MTimeNs100 != 0 {
			return verificationError("verify", item.Path, "sub-100ns mtime precision can not be preserved by the rebuild")
		}
		if format == archive.Format7z {
			if m.HasTimeType != oldItem.HasTimeType || m.TimeType != oldItem.TimeType || m.MTimePrec != oldItem.MTimePrec {
				return verificationError("verify", item.Path, "a rebuilt 7z entry changed its time representation")
			}
		} else if m.MTimePrec != 23 || !m.HasTimeType || m.TimeType != archive.UpdateTimeTypeWindows {
			return verificationError("verify", item.Path, "a rebuilt ZIP entry is not represented as windows/100ns time")
		}
		oldPosixHas, oldPosix := updateItemPosix(format, oldItem)
		newPosixHas, newPosix := updateItemPosix(format, m)
		if oldPosixHas != newPosixHas || oldPosix != newPosix {
			return verificationError("verify", item.Path, fmt.Sprintf("a rebuilt entry changed its POSIX mode (old %v/%o; new %v/%o)", oldPosixHas, oldPosix, newPosixHas, newPosix))
		}
		if !updateItemAttribMatches(format, oldItem, m) {
			return verificationError("verify", item.Path, fmt.Sprintf("a rebuilt entry changed its raw attribute (old present=%v value=%#x; new present=%v value=%#x)", oldItem.HasAttrib, oldItem.Attrib, m.HasAttrib, m.Attrib))
		}
		if m.CommentState != oldItem.CommentState || (m.CommentState == archive.MetadataCommentPresent && m.Comment != oldItem.Comment) {
			return verificationError("verify", item.Path, "a rebuilt entry changed its item comment")
		}
	}
	return nil
}

// verifyRebuiltContent decodes every produced payload through numeric raw
// decode and binds its SHA-256/size/link bytes to the expected tree filled from
// the independent old decode.
func (r *chainRun) verifyRebuiltContent(ctx context.Context, outSnap *updateSourceSnapshot, newRaw rawListing, resolved archive.UpdateResolved, newZip *zipRawComments) *Error {
	oldByIndex := make(map[uint32]archive.UpdateOldEntry, len(newRaw.Items))
	needed := make([]uint32, 0, len(newRaw.Items))
	for _, it := range newRaw.Items {
		oldByIndex[it.Index] = archive.UpdateOldEntry{
			Index: it.Index, Path: it.Path, Directory: it.IsDirectory, LinkTarget: it.LinkTarget,
			Size: int64(it.Size), HasSize: it.HasSize, CRC32: it.CRC, HasCRC: it.HasCRC,
			Method: it.Method, Encrypted: it.IsEncrypted,
		}
		if !it.IsDirectory {
			needed = append(needed, it.Index)
		}
	}
	outputEncrypted := r.mode == archive.UpdatePasswordSet || (r.mode == archive.UpdatePasswordKeep && (r.oldEncrypted || r.oldHeaderEnc))
	decoded, derr := r.e.decodeRawToPrivateStage(r.outputCtx(ctx), outSnap, r.plan.Format, needed, oldByIndex, outputEncrypted, r.newDecodeLimit(), r.listingLimits)
	if derr != nil {
		return derr
	}
	for _, item := range newRaw.Items {
		exp, ok := resolved.Expected[item.Path]
		if !ok || item.IsDirectory {
			continue
		}
		d, ok := decoded[item.Index]
		if !ok {
			return verificationError("verify", item.Path, "the rebuilt archive payload was not decoded")
		}
		if exp.LinkTarget != "" {
			if d.LinkTarget != exp.LinkTarget {
				return verificationError("verify", item.Path, "the decoded rebuilt link payload differs from the expected link target")
			}
			continue
		}
		if d.Size != exp.Size {
			return verificationError("verify", item.Path, fmt.Sprintf("the decoded rebuilt size %d differs from the expected size %d", d.Size, exp.Size))
		}
		if exp.SHA256 == "" || d.SHA256 == "" || exp.SHA256 != d.SHA256 {
			return verificationError("verify", item.Path, "the decoded rebuilt content does not match the expected content")
		}
		if item.HasCRC {
			if item.CRC != d.CRC32 {
				return verificationError("verify", item.Path, "the rebuilt entry CRC differs from its decoded content")
			}
		} else if !item.IsEncrypted {
			return verificationError("verify", item.Path, "a rebuilt plain entry has no CRC")
		}
	}
	return nil
}

func validateAdvancedPolicyAtRun(format archive.Format, update *archive.UpdateSpec, mode archive.UpdatePasswordMode, profile archive.UpdateEncryptionProfile, headerEncrypted, oldUnsafe bool) *Error {
	rebuildNeeded := mode == archive.UpdatePasswordNone || mode == archive.UpdatePasswordSet || len(update.Copies) > 0 || oldUnsafe
	switch mode {
	case archive.UpdatePasswordKeep:
		if rebuildNeeded {
			if err := profile.KeepUnsupported(format); err != nil {
				return updatePlanError("run", "", err)
			}
		}
		if format == archive.FormatZip && headerEncrypted {
			return &Error{Code: CodeUnsupported, Stage: "run", Message: "an encrypted ZIP central directory is not supported by the update path", ExitCode: -1}
		}
	case archive.UpdatePasswordNone:
		if format == archive.FormatZip && headerEncrypted {
			return &Error{Code: CodeUnsupported, Stage: "run", Message: "an encrypted ZIP central directory is not supported by the update path", ExitCode: -1}
		}
	case archive.UpdatePasswordSet:
		if format == archive.Format7z {
			if update.Cipher != archive.EncryptionAES256 {
				return &Error{Code: CodeInvalidRequest, Stage: "run", Message: "a 7z rebuild needs the AES-256 cipher", ExitCode: -1}
			}
		} else {
			if update.Cipher != archive.EncryptionAES256 && update.Cipher != archive.EncryptionZipCrypto {
				return &Error{Code: CodeInvalidRequest, Stage: "run", Message: "a ZIP rebuild needs the AES-256 or ZipCrypto cipher", ExitCode: -1}
			}
			if update.EncryptHeaders {
				return &Error{Code: CodeUnsupported, Stage: "run", Message: "ZIP has no header encryption", ExitCode: -1}
			}
		}
	}
	return nil
}

func (r *chainRun) runRebuildStep(ctx context.Context, cur *chainArchiveState, step updateChainStep, final bool) (*chainArchiveState, *safefs.Stage, stagedDigest, *Error) {
	no := func(e *Error) (*chainArchiveState, *safefs.Stage, stagedDigest, *Error) {
		return nil, nil, stagedDigest{}, e
	}
	mapped, merr := r.mapStepIndices(step, cur)
	if merr != nil {
		return no(updatePlanError("run", r.finalPath, merr))
	}
	resolved, rerr := archive.ResolveRebuild(cur.entries, archive.UpdateSpec{DeleteIndices: mapped.deleteIndices, Renames: mapped.renames, Copies: mapped.copies, PasswordMode: r.mode})
	if rerr != nil {
		return no(updatePlanError("run", r.finalPath, rerr))
	}
	if r.plan.Format == archive.FormatZip && cur.zipComments != nil {
		for _, idx := range resolved.RetainedOld {
			if cur.zipComments.itemHasNUL(int(idx)) {
				return no(&Error{Code: CodeUnsupported, Stage: "run", Path: r.finalPath, Message: "an old item comment contains a NUL tail that the rebuild can not preserve; replace or delete that item's comment first", ExitCode: -1})
			}
		}
	}
	oldByIndex := make(map[uint32]archive.UpdateOldEntry, len(cur.entries))
	for _, e := range cur.entries {
		oldByIndex[e.Index] = e
	}
	decoded, derr := r.e.decodeRawToPrivateStage(r.sourceCtx(ctx), cur.snap, r.plan.Format, resolved.RetainedOld, oldByIndex, r.oldEncrypted, r.oldDecodeLimit(r.prevSnapshotBytes(cur)), r.listingLimits)
	if derr != nil {
		return no(asEngineError(redactUpdatePrivateError(derr, "verify", cur.snap.path, r.finalPath), "verify"))
	}
	if berr := archive.BindUpdateOldContent(&resolved, decoded); berr != nil {
		return no(verificationError("verify", r.finalPath, berr.Error()))
	}
	if verr := r.verifySnapshot(ctx, cur.snap); verr != nil {
		return no(verr)
	}
	stage, sterr := r.root.Stage()
	if sterr != nil {
		return no(&Error{Code: CodeIO, Stage: "run", Path: r.rootPath(), Message: "can't create a private staging directory", ExitCode: -1})
	}
	fail := func(e *Error) (*chainArchiveState, *safefs.Stage, stagedDigest, *Error) {
		e = r.cleanupStageOn(stage, e)
		return nil, nil, stagedDigest{}, e
	}
	writer, werr := r.e.startStageWriter(ctx, stage)
	if werr != nil {
		return fail(werr)
	}
	props := append([]archive.Property(nil), r.props...)
	props = append(props, r.rebuildEncryptionProps()...)
	var sres RebuildStageResult
	var opErr error
	func() {
		defer writer.Close()
		sres, opErr = writer.RebuildToStage(ctx, RebuildToStageInput{
			StageIdentifier: stage.Identity(), Archive: r.targetName, Source: cur.snap.path,
			Format: r.plan.Format, PasswordMode: r.mode,
			DeleteIndices: mapped.deleteIndices, Renames: mapped.renames, Copies: mapped.copies,
			Properties: props, NeedsSourcePassword: r.oldEncrypted,
			SourceFingerprint:   UpdateFingerprint{Size: cur.snap.size, MTimeNano: cur.snap.mtimeNano, HeaderSHA256: cur.snap.headerSHA},
			ExpectedOutputItems: len(resolved.Expected), ExpectedCopies: len(mapped.copies),
			Limits: r.writerLimit(r.prevSnapshotBytes(cur)),
		}, progressEmitter(r.opts))
	}()
	emitItemFailures(r.opts, sres.ItemFailures, r.finalPath)
	if opErr != nil {
		ee := redactUpdatePrivateError(opErr, "run", cur.snap.path, r.finalPath)
		return fail(asEngineError(ee, "run"))
	}
	if sres.Outcome != StageOutcomeSuccess || sres.Receipt == nil {
		return fail(&Error{Code: CodeEngineProtocol, Stage: "run", Path: r.finalPath, Message: "the staged rebuild returned no success receipt", ExitCode: -1})
	}
	if sres.Counts.Failures != 0 || len(sres.ItemFailures) != 0 {
		return fail(verificationError("verify", r.finalPath, "the staged rebuild reported item failures with a success outcome"))
	}
	if ctx.Err() != nil {
		return fail(asEngineError(contextError("run", r.finalPath, ctx.Err()), "run"))
	}
	if verr := verifyUpdateOriginalTarget(ctx, r.root, r.plan); verr != nil {
		return fail(verr)
	}
	if verr := r.verifySnapshot(ctx, cur.snap); verr != nil {
		return fail(verr)
	}
	oldProfile := archive.ClassifyUpdateEncryption(r.plan.Format, cur.entries, r.oldHeaderEnc)
	payloadItems := 0
	for _, exp := range resolved.Expected {
		if !exp.Directory {
			payloadItems++
		}
	}
	wantCipher, allowPlain := rebuildExpectedCipher(r.plan.Format, r.mode, r.plan.Update.Cipher, oldProfile, payloadItems)
	if sres.Receipt.Cipher != wantCipher && !(allowPlain && sres.Receipt.Cipher == "plain") {
		return fail(verificationError("verify", r.finalPath, fmt.Sprintf("the rebuild receipt cipher %q does not match the requested encryption %q", sres.Receipt.Cipher, wantCipher)))
	}
	if sres.Receipt.SpoolBytes > uint64(r.ceilings.DecodeBytes) {
		return fail(verificationError("verify", r.finalPath, "the native rebuild spool exceeded the bounded old decode bytes"))
	}
	tree, terr := listStagedTree(ctx, stage, r.listingLimits)
	if terr != nil {
		return fail(asEngineError(terr, "verify"))
	}
	if len(tree.Entries) != 1 || tree.Files != 1 || tree.Dirs != 0 || tree.Links != 0 {
		return fail(verificationError("verify", r.finalPath, "the staging tree does not contain exactly one produced archive file after the rebuild"))
	}
	staged, ok := tree.Entries[r.targetName]
	if !ok || staged.Kind != safefs.OutputFile {
		return fail(verificationError("verify", r.finalPath, "the rebuilt archive is missing from the staging tree"))
	}
	stagedInfo, sierr := inspectStagedEntry(stage, r.targetRel)
	if sierr != nil {
		return fail(asEngineError(sierr, "verify"))
	}
	if stagedInfo.Kind != safefs.OutputFile || stagedInfo.Size != staged.Size {
		return fail(verificationError("verify", r.finalPath, "the rebuilt archive entry does not match the staged tree listing"))
	}
	if stagedInfo.Size > r.ceilings.OutputCap {
		return fail(quotaErrorFromBudget("run", r.finalPath, &resourcebudget.BudgetError{Kind: resourcebudget.LimitRunBytes, Limit: r.ceilings.OutputCap, Value: stagedInfo.Size}))
	}
	if r.ceilings.SourceBytes+int64(sres.Receipt.SpoolBytes)+stagedInfo.Size > r.runLimit {
		return fail(verificationError("verify", r.finalPath, "the rebuild worker peak exceeded the run ceiling"))
	}
	if !cur.isOriginal {
		if cerr := cur.snap.cleanup(); cerr != nil {
			return fail(&Error{Code: CodeIO, Stage: "verify", Path: r.finalPath, Message: "the previous private chain snapshot could not be removed", ExitCode: -1, CleanupIncomplete: true})
		}
		cur.snap.cleaned = true
	}
	outSnap, snapErr := snapshotStageOutput(ctx, stage, r.targetRel, r.ceilings.OutputCap)
	if snapErr != nil {
		return fail(snapErr)
	}
	failSnap := func(e *Error) (*chainArchiveState, *safefs.Stage, stagedDigest, *Error) {
		e = r.cleanupSnapOn(outSnap, e)
		return fail(e)
	}
	if outSnap.size != stagedInfo.Size {
		return failSnap(verificationError("verify", r.finalPath, "the copied rebuilt archive snapshot size differs from the staged archive"))
	}
	outCtx := r.outputCtx(ctx)
	// 7z header-encryption state is verified with a no-password probe: an
	// encrypted header refuses to open without a password, a plain header opens
	// (even when item data is encrypted).
	wantHeader := false
	switch r.mode {
	case archive.UpdatePasswordNone:
		wantHeader = false
	case archive.UpdatePasswordSet:
		wantHeader = r.plan.Format == archive.Format7z && r.plan.Update.EncryptHeaders
	case archive.UpdatePasswordKeep:
		wantHeader = r.plan.Format == archive.Format7z && r.oldHeaderEnc
	}
	if r.plan.Format == archive.Format7z {
		probe, perr := r.e.startReaderClient(ctx)
		if perr != nil {
			return failSnap(perr)
		}
		probeSrc, nerr := NewFileSource(outSnap.path)
		if nerr != nil {
			_ = probe.Close()
			return failSnap(asEngineError(redactPrivatePath(asEngineError(nerr, "verify"), outSnap.path, r.finalPath), "verify"))
		}
		// The probe must not see any prompter: it proves that an encrypted header
		// refuses to open without a password, so a prompter would mask the state.
		_, probeErr := probe.inspectRawLimited(WithPrompter(ctx, nil), probeSrc, r.listingLimits)
		_ = probe.Close()
		gotHeader := false
		if probeErr != nil {
			if ee := asEngineError(probeErr, "verify"); ee.Code == CodePasswordRequired {
				gotHeader = true
			} else {
				return failSnap(asEngineError(redactPrivatePath(asEngineError(probeErr, "verify"), outSnap.path, r.finalPath), "verify"))
			}
		}
		if gotHeader != wantHeader {
			return failSnap(verificationError("verify", r.finalPath, "the rebuilt 7z header encryption state does not match the requested password mode"))
		}
	}
	reader, rerr3 := r.e.startReaderClient(ctx)
	if rerr3 != nil {
		return failSnap(rerr3)
	}
	outSrc, nerr := NewFileSource(outSnap.path)
	if nerr != nil {
		_ = reader.Close()
		return failSnap(asEngineError(redactPrivatePath(asEngineError(nerr, "verify"), outSnap.path, r.finalPath), "verify"))
	}
	var newRaw rawListing
	var newTest TestResult
	var newMeta UpdateMetadata
	var readErr error
	func() {
		defer reader.Close()
		newRaw, readErr = reader.inspectRawLimited(outCtx, outSrc, r.listingLimits)
		if readErr != nil {
			return
		}
		newTest, readErr = reader.Test(outCtx, outSrc, progressEmitter(r.opts))
		if readErr != nil {
			return
		}
		if r.plan.Format == archive.Format7z && reader.itemAttrib {
			newMeta, readErr = reader.ItemMetadataWithAttrib(outCtx, outSrc, r.listingLimits)
		} else {
			newMeta, readErr = reader.ItemMetadata(outCtx, outSrc, r.listingLimits)
		}
	}()
	if readErr != nil {
		return failSnap(asEngineError(redactPrivatePath(asEngineError(readErr, "verify"), outSnap.path, r.finalPath), "verify"))
	}
	if newMeta.Summary.Format != string(r.plan.Format) {
		return failSnap(verificationError("verify", r.finalPath, "rebuilt item metadata format does not match the archive format"))
	}
	if alerr := validateUpdateMetadataAlignment(newRaw, newMeta); alerr != nil {
		return failSnap(alerr)
	}
	var newZip *zipRawComments
	if r.plan.Format == archive.FormatZip {
		var zerr *Error
		newZip, zerr = parseZipRawComments(outSnap.path, newRaw.Items)
		if zerr != nil {
			return failSnap(asEngineError(redactPrivatePath(zerr, outSnap.path, r.finalPath), "verify"))
		}
	}
	if _, _, verr := verifyRebuiltListing(r.plan, cur, resolved, newRaw, newTest, newMeta, newZip, oldProfile, r.writeCodecs); verr != nil {
		return failSnap(verr)
	}
	if merr := verifyRebuiltMetadata(cur, newRaw, newMeta, resolved, r.plan.Format); merr != nil {
		return failSnap(merr)
	}
	if cverr := r.verifyRebuiltContent(ctx, outSnap, newRaw, resolved, newZip); cverr != nil {
		return failSnap(asEngineError(redactPrivatePath(cverr, outSnap.path, r.finalPath), "verify"))
	}
	afterSnap, hderr := digestPath(ctx, outSnap.path)
	if hderr != nil {
		return failSnap(asEngineError(hderr, "verify"))
	}
	if afterSnap != snapshotDigestOf(outSnap) {
		return failSnap(verificationError("verify", r.finalPath, "the private new-archive snapshot changed during rebuild verification"))
	}
	afterStage, sderr := digestStagedFile(ctx, stage, r.targetRel)
	if sderr != nil {
		return failSnap(asEngineError(sderr, "verify"))
	}
	if afterStage != snapshotDigestOf(outSnap) {
		return failSnap(verificationError("verify", r.finalPath, "the staged archive changed during rebuild verification"))
	}
	afterEntry, ierr3 := inspectStagedEntry(stage, r.targetRel)
	if ierr3 != nil {
		return failSnap(asEngineError(ierr3, "verify"))
	}
	if afterEntry.Kind != safefs.OutputFile || afterEntry.Identity != stagedInfo.Identity || afterEntry.Size != stagedInfo.Size {
		return failSnap(verificationError("verify", r.finalPath, "the rebuilt archive identity changed during verification"))
	}
	rebuiltEntries, reErr := updateOldEntriesFrom(newRaw, newMeta.Summary, newMeta.Items)
	if reErr != nil {
		return failSnap(reErr)
	}
	outState := &chainArchiveState{
		snap: outSnap, raw: newRaw, meta: newMeta,
		entries:     rebuiltEntries,
		zipComments: newZip, headerEncrypted: wantHeader, isOriginal: false,
	}
	if final {
		return outState, stage, snapshotDigestOf(outSnap), nil
	}
	if cerr := cleanupStageForRun(r.root, stage); cerr != nil {
		return failSnap(&Error{Code: CodeIO, Stage: "verify", Path: r.finalPath, Message: "the staging directory could not be removed", ExitCode: -1, CleanupIncomplete: true})
	}
	return outState, nil, stagedDigest{}, nil
}

// runUpdateAdvanced executes the chained advanced update: input update steps,
// single-comment update steps and one optional whole-archive rebuild, each
// round independently verified against an expected tree and the private
// snapshots, with one atomic publish of the final staged archive.
func (e *Engine) runUpdateAdvanced(ctx context.Context, plan archive.OperationPlan, opts archive.RunOptions, state *planState) (result archive.RunResult, err error) {
	update := plan.Update
	if update == nil {
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: firstSourcePath(plan), Message: "modify plan has no update specification", ExitCode: -1}
	}
	if !updateFormatSupported(plan.Format) || plan.Overwrite != archive.OverwriteReplace {
		return archive.RunResult{}, &Error{Code: CodeUnsupported, Stage: "run", Path: plan.Target.Root, Message: "this update plan requires 7z/ZIP in-place replacement", ExitCode: -1}
	}
	if !e.gates.Verified(archive.GateModify) || e.client == nil || !e.client.updateToStage || !e.client.itemMetadata || !e.stageLimits {
		return archive.RunResult{}, &Error{Code: CodeUnsupported, Stage: "run", Path: plan.Target.Root, Message: "the worker/gates do not advertise the verified update capabilities", ExitCode: -1}
	}
	mode := effectiveUpdatePasswordMode(update)
	if (mode == archive.UpdatePasswordNone || mode == archive.UpdatePasswordSet || len(update.Copies) > 0) && !e.updateAdvancedFeatures() {
		return archive.RunResult{}, &Error{Code: CodeUnsupported, Stage: "run", Path: plan.Target.Root, Message: "the worker does not advertise rawEntryDecode and rebuildToStage required for whole-archive rebuild", ExitCode: -1}
	}
	emitPlanWarnings(opts, plan.Warnings)
	if ctx.Err() != nil {
		return canceledRunResult(plan), nil
	}
	runCtx, rolePrompter := withUpdateRunPrompter(ctx, update.SourceEncrypted, mode == archive.UpdatePasswordSet)
	if rolePrompter != nil {
		defer rolePrompter.wipe()
	}
	rootID, root, rerr := targetRootState(plan.Target.Root, false)
	if rerr != nil {
		return archive.RunResult{}, rerr
	}
	if root == nil {
		return archive.RunResult{}, &Error{Code: CodePlanStale, Stage: "run", Path: plan.Target.Root, Message: "plan is stale: the target directory disappeared; re-plan", ExitCode: -1}
	}
	defer root.Close()
	if rootID != update.TargetRootIdentity {
		return archive.RunResult{}, &Error{Code: CodePlanStale, Stage: "run", Path: plan.Target.Root, Message: "plan is stale: the target directory identity changed; re-plan", ExitCode: -1}
	}
	finalPath := finalTargetPath(plan.Target.Root, plan.Target.Name)
	budget := e.runBudget()
	runLimit := budget.Policy().MaxRunBytes
	if update.SourceSize <= 0 || update.SourceSize >= runLimit {
		return archive.RunResult{}, quotaErrorFromBudget("run", finalPath, &resourcebudget.BudgetError{Kind: resourcebudget.LimitRunBytes, Limit: runLimit, Value: update.SourceSize})
	}
	oldSnap, serr := snapshotUpdateSource(runCtx, root, plan)
	if serr != nil {
		return archive.RunResult{}, serr
	}
	defer func() {
		if oldSnap == nil || oldSnap.cleaned {
			return
		}
		if cerr := oldSnap.cleanup(); cerr != nil {
			if err == nil {
				err = &Error{Code: CodeIO, Stage: "verify", Path: finalPath, Message: "the private old-archive snapshot could not be removed", ExitCode: -1, CleanupIncomplete: true}
				result = archive.RunResult{}
				return
			}
			err = markCleanupIncomplete(err, "; private old-archive snapshot cleanup failed")
		}
	}()
	oldCtx := runCtx
	var promptCount *updatePlanPromptCounter
	if rolePrompter != nil {
		promptCount = &updatePlanPromptCounter{inner: updateReaderPrompter{p: rolePrompter, newRole: false}}
		oldCtx = WithPrompter(runCtx, promptCount)
	}
	oldSrc, nfsErr := NewFileSource(oldSnap.path)
	if nfsErr != nil {
		return archive.RunResult{}, redactUpdatePrivateError(nfsErr, "verify", oldSnap.path, finalPath)
	}
	oldRaw, ierr := e.client.inspectRawLimited(oldCtx, oldSrc, e.listingLimits())
	if ierr != nil {
		return archive.RunResult{}, redactUpdatePrivateError(ierr, "run", oldSnap.path, finalPath)
	}
	if !sameIndexedListing(state.listing, &oldRaw.Listing) {
		return archive.RunResult{}, &Error{Code: CodePlanStale, Stage: "run", Path: finalPath, Message: "plan is stale: the inspected old archive listing changed; re-plan", ExitCode: -1}
	}
	var oldMeta UpdateMetadata
	var merr error
	if plan.Format == archive.Format7z && e.client.itemAttrib {
		oldMeta, merr = e.client.ItemMetadataWithAttrib(oldCtx, oldSrc, e.listingLimits())
	} else {
		oldMeta, merr = e.client.ItemMetadata(oldCtx, oldSrc, e.listingLimits())
	}
	if merr != nil {
		return archive.RunResult{}, redactUpdatePrivateError(merr, "verify", oldSnap.path, finalPath)
	}
	if oldMeta.Summary.Format != string(plan.Format) {
		return archive.RunResult{}, verificationError("run", finalPath, "old item metadata format does not match the archive format")
	}
	if alerr := validateUpdateMetadataAlignment(oldRaw, oldMeta); alerr != nil {
		return archive.RunResult{}, alerr
	}
	oldEntries, oeErr := updateOldEntriesFrom(oldRaw, oldMeta.Summary, oldMeta.Items)
	if oeErr != nil {
		return archive.RunResult{}, oeErr
	}
	prompted := promptCount != nil && promptCount.Calls() > 0
	headerEncrypted := prompted && (plan.Format == archive.Format7z || plan.Format == archive.FormatZip)
	if headerEncrypted != state.update.sourceHeaderEncrypted {
		return archive.RunResult{}, &Error{Code: CodePlanStale, Stage: "run", Path: finalPath, Message: "plan is stale: the old archive header encryption state changed; re-plan", ExitCode: -1}
	}
	oldEncrypted := headerEncrypted
	for _, it := range oldRaw.Items {
		if it.IsEncrypted {
			oldEncrypted = true
		}
	}
	if oldEncrypted != update.SourceEncrypted {
		return archive.RunResult{}, &Error{Code: CodePlanStale, Stage: "run", Path: finalPath, Message: "plan is stale: the old archive encryption state changed; re-plan", ExitCode: -1}
	}
	oldUnsafe := updateListingUnsafe(oldRaw.Items)
	if !updateSpecNeedsAdvanced(update, oldUnsafe) {
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: finalPath, Message: "the update plan does not match the advanced update path", ExitCode: -1}
	}
	oldProfile := archive.ClassifyUpdateEncryption(plan.Format, oldEntries, headerEncrypted)
	if perr := validateAdvancedPolicyAtRun(plan.Format, update, mode, oldProfile, headerEncrypted, oldUnsafe); perr != nil {
		return archive.RunResult{}, perr
	}
	var oldZip *zipRawComments
	if plan.Format == archive.FormatZip {
		oldZip, rerr = parseZipRawComments(oldSnap.path, oldRaw.Items)
		if rerr != nil {
			return archive.RunResult{}, asEngineError(redactPrivatePath(rerr, oldSnap.path, finalPath), "verify")
		}
	}
	var inputEntries []archive.UpdateInputEntry
	if len(update.Inputs) > 0 {
		entries, ierr2 := scanUpdateInputs(runCtx, update.Inputs, e.listingLimits(), update.InputBinding, "run")
		if ierr2 != nil {
			if ee := asEngineError(ierr2, "run"); ee.Code == CodeCancelled {
				return canceledRunResult(plan), nil
			}
			return archive.RunResult{}, asEngineError(ierr2, "run")
		}
		if berr := archive.CheckUpdateInputBinding(update.InputBinding, entries); berr != nil {
			return archive.RunResult{}, &Error{Code: CodePlanStale, Stage: "run", Path: finalPath, Message: "plan is stale: " + berr.Error() + "; re-plan", ExitCode: -1}
		}
		inputEntries = entries
	}
	steps, cerr := buildUpdateChain(oldEntries, inputEntries, *update, plan.Format, oldUnsafe)
	if cerr != nil {
		return archive.RunResult{}, updatePlanError("run", finalPath, cerr)
	}
	payload, decode, berr := updateChainBounds(oldEntries, inputEntries, *update, steps)
	if berr != nil {
		return archive.RunResult{}, updatePlanError("run", finalPath, berr)
	}
	ceilings, cerr2 := budget.UpdateRebuild(update.SourceSize, decode, payload)
	if cerr2 != nil {
		if errors.Is(cerr2, resourcebudget.ErrBudget) {
			return archive.RunResult{}, quotaErrorFromBudget("run", finalPath, cerr2)
		}
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: finalPath, Message: "the configured resource run policy is invalid", ExitCode: -1}
	}
	props, perr := e.updatePropertiesFromPlan(plan)
	if perr != nil {
		return archive.RunResult{}, perr
	}
	fc, fcOK := e.writeCaps.Format(plan.Format)
	if !fcOK || !fc.Write {
		return archive.RunResult{}, &Error{Code: CodeUnsupported, Stage: "verify", Path: finalPath, Message: "the plan format is not writable in the verified capability snapshot", ExitCode: -1}
	}
	rel, relErr := safefs.ParseRelativePath(plan.Target.Name)
	if relErr != nil {
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: finalPath, Message: "the archive name is not a safe path segment", ExitCode: -1}
	}
	cr := &chainRun{
		e: e, plan: plan, opts: opts, root: root, finalPath: finalPath,
		targetName: plan.Target.Name, targetRel: rel, budget: budget, ceilings: ceilings,
		runLimit: runLimit, perFileBytes: budget.Policy().PerFileBytes, rolePrompter: rolePrompter,
		props: props, inputEntries: inputEntries, mode: mode, oldEncrypted: oldEncrypted,
		oldHeaderEnc: headerEncrypted, listingLimits: e.listingLimits(),
		oldEntries: oldEntries, oldRaw: oldRaw, oldZip: oldZip, writeCodecs: fc.WriteCodecs,
	}
	cur := &chainArchiveState{snap: oldSnap, raw: oldRaw, meta: oldMeta, entries: oldEntries, zipComments: oldZip, headerEncrypted: headerEncrypted, isOriginal: true}
	var finalStage *safefs.Stage
	var finalDigest stagedDigest
	var finalState *chainArchiveState
	for i, step := range steps {
		final := i == len(steps)-1
		var outState *chainArchiveState
		var stage *safefs.Stage
		var dig stagedDigest
		var stepErr *Error
		if step.kind == chainUpdate {
			outState, stage, dig, stepErr = cr.runUpdateStep(runCtx, cur, step, final)
		} else {
			outState, stage, dig, stepErr = cr.runRebuildStep(runCtx, cur, step, final)
		}
		if stepErr != nil {
			if asEngineError(stepErr, "run").Code == CodeCancelled {
				return canceledRunResult(plan), nil
			}
			return archive.RunResult{}, stepErr
		}
		if final {
			finalStage = stage
			finalDigest = dig
			finalState = outState
			break
		}
		cur = outState
	}
	if finalStage == nil || finalState == nil {
		return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: finalPath, Message: "the advanced update chain produced no final archive", ExitCode: -1}
	}
	defer func() {
		if finalStage == nil {
			return
		}
		cleanupErr := cleanupStageForRun(root, finalStage)
		finalStage = nil
		if cleanupErr == nil {
			return
		}
		if err == nil {
			result.Warnings = append(result.Warnings, cleanupWarning())
			emitPlanWarnings(opts, []archive.Warning{cleanupWarning()})
			return
		}
		err = markCleanupIncomplete(err, "; staging cleanup failed")
	}()
	if cerr := oldSnap.cleanup(); cerr != nil {
		return archive.RunResult{}, &Error{Code: CodeIO, Stage: "verify", Path: finalPath, Message: "the private old-archive snapshot could not be removed", ExitCode: -1, CleanupIncomplete: true}
	}
	if cerr := finalState.snap.cleanup(); cerr != nil {
		return archive.RunResult{}, &Error{Code: CodeIO, Stage: "verify", Path: finalPath, Message: "the private new-archive snapshot could not be removed", ExitCode: -1, CleanupIncomplete: true}
	}
	if verr := verifyUpdateRootIdentity(plan); verr != nil {
		return archive.RunResult{}, verr
	}
	if verr := verifyUpdateOriginalTarget(runCtx, root, plan); verr != nil {
		return archive.RunResult{}, verr
	}
	if ctx.Err() != nil {
		return canceledRunResult(plan), nil
	}
	overwriteIdentity, parseErr := safefs.ParseFileIdentity(update.TargetIdentity)
	if parseErr != nil {
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: finalPath, Message: "the planned target identity is invalid", ExitCode: -1}
	}
	mapping := []safefs.OutputMappingFile{{Path: rel, Kind: safefs.OutputFile, Overwrite: safefs.OverwriteConfirmed(overwriteIdentity)}}
	files, dirs := 0, 0
	for _, item := range finalState.raw.Items {
		if item.IsDirectory {
			dirs++
		} else {
			files++
		}
	}
	commitResult, commitErr := root.Commit(finalStage, mapping)
	if commitErr != nil {
		ee := commitFailureError(commitErr, commitFailurePath(commitErr, plan.Target.Root))
		published := commitResult.Files > 0
		if !published {
			published = finalFileMatches(ctx, root, plan.Target.Root, plan.Target.Name, finalDigest)
		}
		if !published {
			return archive.RunResult{}, ee
		}
		res := archive.RunResult{
			Status: archive.RunCompletedWithFailures, Files: files, Directories: dirs, Bytes: finalDigest.Size,
			Artifacts: []string{finalPath},
			Failures:  []archive.ItemFailure{{Path: finalPath, Code: string(ee.Code), Message: ee.Message}},
			Warnings:  copyWarnings(plan.Warnings),
		}
		if verr := res.Validate(); verr != nil {
			return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: finalPath, Message: "the partial update result is inconsistent", ExitCode: -1}
		}
		return res, nil
	}
	result = archive.RunResult{
		Status: archive.RunCompleted, Files: files, Directories: dirs, Bytes: finalDigest.Size,
		Artifacts: []string{finalPath}, Warnings: copyWarnings(plan.Warnings),
	}
	if verr := result.Validate(); verr != nil {
		return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: finalPath, Message: "the update result is inconsistent", ExitCode: -1}
	}
	return result, nil
}
