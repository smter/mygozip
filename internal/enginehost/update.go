package enginehost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"golang.org/x/text/unicode/norm"

	"mygozip/internal/archive"
	"mygozip/internal/resourcebudget"
	"mygozip/internal/safefs"
)

const (
	updateSourcePasswordPrompt = "sourcePassword"
	updateNewPasswordPrompt    = "newPassword"
	updateMaxInputs            = 100000
	updateMaxOps               = 100000
	updateTextLimitBytes       = 1 << 20
)

var errUpdateMetadataQuota = errors.New("item metadata exceeds the host listing budget")

// --- Worker wire DTOs for updateToStage and itemMetadata --------------------

type updateReceiptWire struct {
	Operation          string `json:"operation"`
	StageIdentity      string `json:"stageIdentity"`
	StagedArchive      string `json:"stagedArchive"`
	SourceSize         *int64 `json:"sourceSize"`
	SourceMTimeNano    *int64 `json:"sourceMTimeNano"`
	SourceHeaderSHA256 string `json:"sourceHeaderSha256"`
	InputCount         *int   `json:"inputCount"`
	UpdateMode         string `json:"updateMode,omitempty"`
}

type metadataSummaryWire struct {
	Format              string  `json:"format"`
	ItemCount           *uint32 `json:"itemCount"`
	ArchiveCommentState string  `json:"archiveCommentState"`
	ArchiveComment      *string `json:"archiveComment,omitempty"`
	HasFileTimeType     *bool   `json:"hasFileTimeType"`
	FileTimeType        string  `json:"fileTimeType"`
}

type itemMetadataItemWire struct {
	Index         *uint32 `json:"index"`
	Path          *string `json:"path"`
	HasMTime      *bool   `json:"hasMTime"`
	MTimeFiletime *uint64 `json:"mtimeFiletime"`
	MTimePrec     *uint32 `json:"mtimePrec"`
	MTimeNs100    *uint32 `json:"mtimeNs100"`
	HasTimeType   *bool   `json:"hasTimeType"`
	TimeType      *string `json:"timeType"`
	HasPosixMode  *bool   `json:"hasPosixMode"`
	PosixMode     *uint32 `json:"posixMode"`
	CommentState  *string `json:"commentState"`
	Comment       *string `json:"comment,omitempty"`
	// HasAttrib/Attrib are present only when the request asked for includeAttrib
	// and the worker advertises the itemAttrib feature. Old replies never carry
	// them and old requests never ask for them.
	HasAttrib *bool   `json:"hasAttrib,omitempty"`
	Attrib    *uint32 `json:"attrib,omitempty"`
}

type itemMetadataPageWire struct {
	Type     string                 `json:"type"`
	ID       *uint64                `json:"id"`
	Seq      *uint64                `json:"seq"`
	Count    *int                   `json:"count"`
	Total    *uint32                `json:"total"`
	Terminal *bool                  `json:"terminal"`
	Items    []itemMetadataItemWire `json:"items"`
}

// UpdateMetadataItem is one validated host-side metadata item. It mirrors the
// worker itemMetadata item and contains no content bytes.
type UpdateMetadataItem struct {
	Index         uint32
	Path          string
	HasMTime      bool
	MTimeFiletime uint64
	MTimePrec     uint32
	MTimeNs100    uint32
	HasTimeType   bool
	TimeType      string
	HasPosixMode  bool
	PosixMode     uint32
	HasAttrib     bool
	Attrib        uint32
	CommentState  string
	Comment       string
}

// UpdateMetadata is the complete itemMetadata result: bounded pages plus the
// completed done summary. It is metadata for verification, never a hash proof.
type UpdateMetadata struct {
	Items   []UpdateMetadataItem
	Summary archive.UpdateMetadataSummary
}

// UpdateFingerprint is the old-snapshot fingerprint sent to updateToStage.
type UpdateFingerprint struct {
	Size         int64
	MTimeNano    int64
	HeaderSHA256 string
}

// UpdateStageInput is one approved top-level update input.
type UpdateStageInput struct {
	Source    string
	Path      string
	Size      int64
	HasSize   bool
	MTimeNano int64
	HasMTime  bool
}

// UpdateToStageInput is the typed input for updateToStage. No password field
// is ever part of this input or the request frame.
type UpdateToStageInput struct {
	StageIdentifier     safefs.FileIdentity
	Archive             string
	Source              string
	Format              archive.Format
	Mode                archive.UpdateMode
	Inputs              []UpdateStageInput
	DeleteIndices       []uint32
	Renames             []archive.UpdateRename
	Comments            []archive.UpdateComment
	Properties          []archive.Property
	NeedsSourcePassword bool
	NeedsNewPassword    bool
	SourceFingerprint   UpdateFingerprint
	Limits              *StageLimits
}

// UpdateReceipt is the strict host-side update receipt. It is only an
// operation/request consistency record; content is verified independently.
type UpdateReceipt struct {
	Operation          string
	StageIdentity      string
	StagedArchive      string
	SourceSize         int64
	SourceMTimeNano    int64
	SourceHeaderSHA256 string
	InputCount         int
	UpdateMode         string
}

// UpdateStageResult is the discriminated outcome of updateToStage. Only
// success with a non-nil Receipt allows the Run to continue.
type UpdateStageResult struct {
	Outcome      StageOutcome
	Receipt      *UpdateReceipt
	Counts       StageItemCounts
	Stats        StageStats
	ItemFailures []ItemFailure
}

type updateToStageInputWire struct {
	Source    string `json:"source"`
	Path      string `json:"path"`
	Size      *int64 `json:"size,omitempty"`
	MTimeNano *int64 `json:"mtimeNano,omitempty"`
}

type updateRenameWire struct {
	Index uint32 `json:"index"`
	Path  string `json:"path"`
}

type updateCommentWire struct {
	Index   uint32 `json:"index"`
	Comment string `json:"comment"`
}

type updateFingerprintWire struct {
	Size         int64  `json:"size"`
	MTimeNano    int64  `json:"mtimeNano"`
	HeaderSHA256 string `json:"headerSha256"`
}

type updateToStageWire struct {
	Type                string                   `json:"type"`
	ID                  uint64                   `json:"id"`
	StageFD             int                      `json:"stageFd"`
	StageIdentity       string                   `json:"stageIdentity"`
	Archive             string                   `json:"archive"`
	Source              string                   `json:"source"`
	Format              string                   `json:"format"`
	UpdateMode          string                   `json:"updateMode,omitempty"`
	Inputs              []updateToStageInputWire `json:"inputs,omitempty"`
	DeleteIndices       []uint32                 `json:"deleteIndices,omitempty"`
	Renames             []updateRenameWire       `json:"renames,omitempty"`
	Comments            []updateCommentWire      `json:"comments,omitempty"`
	Properties          []propertyWire           `json:"properties,omitempty"`
	NeedsSourcePassword bool                     `json:"needsSourcePassword,omitempty"`
	NeedsNewPassword    bool                     `json:"needsNewPassword,omitempty"`
	SourceFingerprint   *updateFingerprintWire   `json:"sourceFingerprint,omitempty"`
	Limits              *StageLimits             `json:"limits,omitempty"`
}

func supportsUpdateToStageFeature(features []string) bool {
	for _, f := range features {
		if f == "updateToStage" {
			return true
		}
	}
	return false
}

func supportsItemMetadataFeature(features []string) bool {
	for _, f := range features {
		if f == "itemMetadata" {
			return true
		}
	}
	return false
}

func validMetadataCommentState(state string) bool {
	switch state {
	case archive.MetadataCommentPresent, archive.MetadataCommentAbsent,
		archive.MetadataCommentUnsupported, archive.MetadataCommentInvalid:
		return true
	}
	return false
}

func validMetadataTimeType(name string) bool {
	switch name {
	case archive.UpdateTimeTypeWindows, archive.UpdateTimeTypeUnix,
		archive.UpdateTimeTypeDOS, archive.UpdateTimeType1ns, archive.UpdateTimeTypeUnknown:
		return true
	}
	return false
}

// UpdateToStage sends one staged update request. Passwords are never request
// fields; the worker asks through role-typed prompt frames and the host sends
// answers only through the private answer path. A failure, cancellation,
// crash or inconsistent success never returns a receipt.
func (c *Client) UpdateToStage(ctx context.Context, in UpdateToStageInput, onProgress func(Progress)) (UpdateStageResult, error) {
	const op = "updateToStage"
	c.opMu.Lock()
	defer c.opMu.Unlock()

	path := in.Archive
	fail := func(err *Error) (UpdateStageResult, *Error) {
		return updateFailureResult(err), err
	}
	if verr := validateStageLimits(in.Limits); verr != nil {
		return fail(fmtError(CodeInvalidRequest, op, path, verr.Error()))
	}
	if err := c.writePreflight(in.StageIdentifier, op, path); err != nil {
		return fail(err)
	}
	if !c.updateToStage {
		return fail(fmtError(CodeUnsupported, op, path, "the worker does not advertise updateToStage; no request was sent"))
	}
	if in.Source == "" || !filepath.IsAbs(in.Source) {
		return fail(fmtError(CodeInvalidRequest, op, path, "the update source must be an absolute path"))
	}
	formatName, ok := archive.DefaultCatalog().FormatEngineName(in.Format)
	if !ok || formatName == "" {
		return fail(fmtError(CodeUnsupported, op, path, "the update format is not supported by the engine"))
	}
	if in.SourceFingerprint.HeaderSHA256 == "" || in.SourceFingerprint.Size <= 0 {
		return fail(fmtError(CodeInvalidRequest, op, path, "the update source fingerprint is incomplete"))
	}
	inputs := make([]updateToStageInputWire, 0, len(in.Inputs))
	for _, input := range in.Inputs {
		wire := updateToStageInputWire{Source: input.Source, Path: input.Path}
		if input.HasSize {
			size := input.Size
			wire.Size = &size
		}
		if input.HasMTime {
			mtime := input.MTimeNano
			wire.MTimeNano = &mtime
		}
		inputs = append(inputs, wire)
	}
	renames := make([]updateRenameWire, 0, len(in.Renames))
	for _, rn := range in.Renames {
		renames = append(renames, updateRenameWire{Index: rn.Index, Path: rn.Path})
	}
	comments := make([]updateCommentWire, 0, len(in.Comments))
	for _, cm := range in.Comments {
		comments = append(comments, updateCommentWire{Index: cm.Index, Comment: cm.Comment})
	}
	props := make([]propertyWire, 0, len(in.Properties))
	for _, p := range in.Properties {
		props = append(props, propertyWire{Name: p.Key, Value: p.Value})
	}
	id := c.newID()
	res, rerr := c.roundTrip(ctx, op, id, true, in.Source, onProgress, func() error {
		return c.writeJSON(updateToStageWire{
			Type: op, ID: id, StageFD: c.stageFD, StageIdentity: c.stageIdentity.String(),
			Archive: in.Archive, Source: in.Source, Format: formatName, UpdateMode: string(in.Mode),
			Inputs: inputs, DeleteIndices: append([]uint32(nil), in.DeleteIndices...), Renames: renames, Comments: comments,
			Properties: props, NeedsSourcePassword: in.NeedsSourcePassword, NeedsNewPassword: in.NeedsNewPassword,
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
		ee := c.terminalError(t, op, in.Source, res.answered)
		if ee == nil {
			ee = fmtError(CodeEngineProtocol, op, in.Source, "unexpected staged update response")
		}
		out, ee := fail(ee)
		out.ItemFailures = res.failures
		return out, ee
	}
	status := RawStatus(*t.done.Status)
	if status != RawOK {
		ee := c.statusError(status, t.done.Message, op, in.Source, res.answered)
		out := updateFailureResult(ee)
		out.ItemFailures = res.failures
		if anyDoneCount(t.done) {
			if _, counted := doneCounts(t.done); !counted {
				out.Stats.Code = CodeEngineProtocol
				out.Stats.Failure = true
				out.Outcome = StageOutcomePartialFailure
				ee = &Error{Code: CodeEngineProtocol, Stage: op, Path: in.Source, Message: "staged update returned malformed item counts", ExitCode: -1}
			}
		}
		return out, ee
	}
	if t.done.UpdateReceipt == nil {
		return fail(fmtError(CodeEngineProtocol, op, in.Source, "staged update success is missing its receipt"))
	}
	counts, closed := doneCounts(t.done)
	if !closed || counts.Failures != 0 || len(res.failures) != 0 {
		ee := &Error{Code: CodeEngineProtocol, Stage: op, Path: in.Source, Message: "staged update reported success without closed clean counts", ExitCode: -1, RawStatus: RawOK}
		return UpdateStageResult{
			Outcome:      StageOutcomePartialFailure,
			Stats:        StageStats{MapMismatch: !closed, Code: CodeEngineProtocol, Failure: true, NoArtifact: true},
			ItemFailures: res.failures,
		}, ee
	}
	receipt, rerr2 := validateUpdateReceipt(t.done.UpdateReceipt, in, c.stageIdentity.String())
	if rerr2 != nil {
		out, _ := fail(rerr2)
		out.ItemFailures = res.failures
		return out, rerr2
	}
	return UpdateStageResult{Outcome: StageOutcomeSuccess, Receipt: receipt, Counts: counts, ItemFailures: res.failures}, nil
}

func updateFailureResult(err *Error) UpdateStageResult {
	out := writeFailureResult(err, "updateToStage", 0)
	return UpdateStageResult{Outcome: out.Outcome, Stats: out.Stats}
}

func validateUpdateReceipt(w *updateReceiptWire, in UpdateToStageInput, stageIdentity string) (*UpdateReceipt, *Error) {
	if w == nil || w.Operation != "updateToStage" || w.StageIdentity == "" || w.StagedArchive == "" ||
		w.SourceSize == nil || w.SourceMTimeNano == nil || w.SourceHeaderSHA256 == "" || w.InputCount == nil {
		return nil, verificationError("verify", in.Source, "the staged update receipt is incomplete")
	}
	if w.Operation != "updateToStage" || w.StageIdentity != stageIdentity || w.StagedArchive != in.Archive ||
		*w.SourceSize != in.SourceFingerprint.Size || *w.SourceMTimeNano != in.SourceFingerprint.MTimeNano ||
		!strings.EqualFold(w.SourceHeaderSHA256, in.SourceFingerprint.HeaderSHA256) || *w.InputCount != len(in.Inputs) {
		return nil, verificationError("verify", in.Source, "the staged update receipt does not match the requested update")
	}
	if len(in.Inputs) > 0 {
		if w.UpdateMode != string(in.Mode) {
			return nil, verificationError("verify", in.Source, "the staged update receipt does not echo the requested update mode")
		}
	} else if w.UpdateMode != "" {
		return nil, verificationError("verify", in.Source, "the staged update receipt names a mode without inputs")
	}
	return &UpdateReceipt{
		Operation: w.Operation, StageIdentity: w.StageIdentity, StagedArchive: w.StagedArchive,
		SourceSize: *w.SourceSize, SourceMTimeNano: *w.SourceMTimeNano, SourceHeaderSHA256: strings.ToLower(w.SourceHeaderSHA256),
		InputCount: *w.InputCount, UpdateMode: w.UpdateMode,
	}, nil
}

// --- itemMetadata client and bounded frame collector ----------------------

type updateMetadataPages struct {
	limits *resourcebudget.ListingLimits
	// includeAttrib records whether this request asked the worker for the
	// itemAttrib fields; the reply must carry them exactly when requested.
	includeAttrib bool
	entries       int
	bytes         int64
	items         []UpdateMetadataItem
	nextSeq       uint64
	total         uint32
	haveTot       bool
	terminal      bool
	quota         *resourcebudget.BudgetError
}

func newUpdateMetadataPages(limits *resourcebudget.ListingLimits) *updateMetadataPages {
	return &updateMetadataPages{limits: limits}
}

func updateMetadataPageMode(limits *resourcebudget.ListingLimits, includeAttrib bool) exchangeOption {
	return func(e *exchange) {
		p := newUpdateMetadataPages(limits)
		p.includeAttrib = includeAttrib
		e.metaPages = p
	}
}

func (p *updateMetadataPages) add(page *itemMetadataPageWire) error {
	if p.quota != nil {
		return errUpdateMetadataQuota
	}
	if p.terminal {
		return errors.New("worker sent a metadata page after the terminal page")
	}
	if page.Seq == nil || page.Count == nil || page.Total == nil || page.Terminal == nil || page.ID == nil {
		return errors.New("worker sent a metadata page with missing fields")
	}
	if *page.Seq != p.nextSeq {
		return errors.New("worker sent a metadata page with an unexpected sequence number")
	}
	if *page.Count != len(page.Items) {
		return errors.New("worker sent a metadata page whose count does not match its entries")
	}
	if !p.haveTot {
		p.total = *page.Total
		p.haveTot = true
	} else if p.total != *page.Total {
		return errors.New("worker changed the metadata total between pages")
	}
	for i, it := range page.Items {
		item, err := validateMetadataItemWire(it, uint32(len(p.items)), p.includeAttrib)
		if err != nil {
			return err
		}
		if item.Index != uint32(len(p.items)) {
			return errors.New("worker sent metadata items with non-sequential indices")
		}
		_ = i
		estimate := resourcebudget.ListingEntryOverheadBytes + int64(len(item.Path)) + int64(len(item.Comment))
		if p.limits != nil {
			nextEntries := p.entries + 1
			if nextEntries > p.limits.MaxEntries {
				p.quota = &resourcebudget.BudgetError{Kind: resourcebudget.LimitListingEntries, Limit: int64(p.limits.MaxEntries), Value: int64(nextEntries)}
				return errUpdateMetadataQuota
			}
			if p.bytes > p.limits.MaxBytes-estimate {
				p.quota = &resourcebudget.BudgetError{Kind: resourcebudget.LimitListingBytes, Limit: p.limits.MaxBytes, Value: p.bytes + estimate}
				return errUpdateMetadataQuota
			}
		}
		p.entries++
		p.bytes += estimate
		p.items = append(p.items, item)
	}
	p.nextSeq++
	if *page.Terminal {
		p.terminal = true
	}
	return nil
}

func validateMetadataItemWire(w itemMetadataItemWire, expectedIndex uint32, includeAttrib bool) (UpdateMetadataItem, error) {
	bad := func(msg string) (UpdateMetadataItem, error) { return UpdateMetadataItem{}, errors.New(msg) }
	if includeAttrib {
		if w.HasAttrib == nil || w.Attrib == nil {
			return bad("worker metadata item is missing the requested item attributes")
		}
		if !*w.HasAttrib && *w.Attrib != 0 {
			return bad("worker metadata item carries an attribute value without its presence flag")
		}
	} else if w.HasAttrib != nil || w.Attrib != nil {
		return bad("worker metadata item carries item attributes that were not requested")
	}
	if w.Index == nil || w.Path == nil || w.HasMTime == nil || w.MTimeFiletime == nil || w.MTimePrec == nil ||
		w.MTimeNs100 == nil || w.HasTimeType == nil || w.TimeType == nil || w.HasPosixMode == nil ||
		w.PosixMode == nil || w.CommentState == nil {
		return bad("worker metadata item is missing a required field")
	}
	if *w.Index != expectedIndex {
		return bad("worker metadata item has a non-sequential index")
	}
	if len(*w.Path) > updateTextLimitBytes {
		return bad("worker metadata path exceeds the text limit")
	}
	if *w.MTimePrec > 25 || *w.MTimeNs100 >= 100 || (*w.MTimePrec == 0 && *w.MTimeNs100 != 0) {
		return bad("worker metadata time precision is invalid")
	}
	if *w.HasTimeType {
		if !validMetadataTimeType(*w.TimeType) {
			return bad("worker metadata time type is invalid")
		}
	} else if *w.TimeType != "" {
		return bad("worker metadata carries a time type without its flag")
	}
	if !validMetadataCommentState(*w.CommentState) {
		return bad("worker metadata comment state is invalid")
	}
	item := UpdateMetadataItem{
		Index: *w.Index, Path: *w.Path, HasMTime: *w.HasMTime, MTimeFiletime: *w.MTimeFiletime,
		MTimePrec: *w.MTimePrec, MTimeNs100: *w.MTimeNs100, HasTimeType: *w.HasTimeType, TimeType: *w.TimeType,
		HasPosixMode: *w.HasPosixMode, PosixMode: *w.PosixMode, CommentState: *w.CommentState,
	}
	if includeAttrib {
		item.HasAttrib = *w.HasAttrib
		item.Attrib = *w.Attrib
	}
	if *w.CommentState == archive.MetadataCommentPresent {
		if w.Comment == nil {
			return bad("worker metadata present comment is missing its value")
		}
		if len(*w.Comment) > updateTextLimitBytes {
			return bad("worker metadata comment exceeds the text limit")
		}
		item.Comment = *w.Comment
	} else if w.Comment != nil {
		return bad("worker metadata non-present comment carries a value")
	}
	return item, nil
}

func validateMetadataSummaryWire(w *metadataSummaryWire) (archive.UpdateMetadataSummary, error) {
	if w == nil || w.ItemCount == nil || w.HasFileTimeType == nil || w.Format == "" {
		return archive.UpdateMetadataSummary{}, errors.New("metadata summary is incomplete")
	}
	if !validMetadataCommentState(w.ArchiveCommentState) {
		return archive.UpdateMetadataSummary{}, errors.New("metadata summary archive comment state is invalid")
	}
	if *w.HasFileTimeType {
		if !validMetadataTimeType(w.FileTimeType) {
			return archive.UpdateMetadataSummary{}, errors.New("metadata summary file time type is invalid")
		}
	} else if w.FileTimeType != "" {
		return archive.UpdateMetadataSummary{}, errors.New("metadata summary has a file time type without its flag")
	}
	summary := archive.UpdateMetadataSummary{
		Format: w.Format, ItemCount: *w.ItemCount, ArchiveCommentState: w.ArchiveCommentState,
		HasFileTimeType: *w.HasFileTimeType, FileTimeType: w.FileTimeType,
	}
	if w.ArchiveCommentState == archive.MetadataCommentPresent {
		if w.ArchiveComment == nil || len(*w.ArchiveComment) > updateTextLimitBytes {
			return archive.UpdateMetadataSummary{}, errors.New("metadata summary archive comment is invalid")
		}
		summary.ArchiveComment = *w.ArchiveComment
	} else if w.ArchiveComment != nil {
		return archive.UpdateMetadataSummary{}, errors.New("metadata summary non-present archive comment carries a value")
	}
	return summary, nil
}

// ItemMetadata performs the independent read-only itemMetadata RPC. It gates
// on the negotiated feature, validates every page and the completed summary,
// and never returns partial metadata after a failure or cancellation.
func (c *Client) ItemMetadata(ctx context.Context, src FileSource, limits *resourcebudget.ListingLimits) (UpdateMetadata, error) {
	return c.itemMetadataRequest(ctx, src, limits, false)
}

// ItemMetadataWithAttrib is the negotiated itemMetadata variant that asks the
// worker for the raw kpidAttrib of every item (includeAttrib). It requires the
// itemAttrib feature; without it no request is sent. The reply must carry
// hasAttrib/attrib on every item, and a reply to the old request must not.
func (c *Client) ItemMetadataWithAttrib(ctx context.Context, src FileSource, limits *resourcebudget.ListingLimits) (UpdateMetadata, error) {
	return c.itemMetadataRequest(ctx, src, limits, true)
}

func (c *Client) itemMetadataRequest(ctx context.Context, src FileSource, limits *resourcebudget.ListingLimits, includeAttrib bool) (UpdateMetadata, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if err := c.ready("itemMetadata"); err != nil {
		return UpdateMetadata{}, err
	}
	if c.manifest == nil {
		return UpdateMetadata{}, fmtError(CodeNotReady, "itemMetadata", "", "Hello must complete before itemMetadata")
	}
	if !c.itemMetadata {
		return UpdateMetadata{}, fmtError(CodeUnsupported, "itemMetadata", src.path, "the worker does not advertise itemMetadata; no request was sent")
	}
	if includeAttrib && !c.itemAttrib {
		return UpdateMetadata{}, fmtError(CodeUnsupported, "itemMetadata", src.path, "the worker does not advertise itemAttrib; no request was sent")
	}
	if err := src.verify(); err != nil {
		return UpdateMetadata{}, err
	}
	id := c.newID()
	res, rerr := c.roundTrip(ctx, "itemMetadata", id, true, src.path, nil, func() error {
		if includeAttrib {
			return c.writeJSON(struct {
				Type          string `json:"type"`
				ID            uint64 `json:"id"`
				Path          string `json:"path"`
				IncludeAttrib bool   `json:"includeAttrib"`
			}{Type: "itemMetadata", ID: id, Path: src.path, IncludeAttrib: true})
		}
		return c.writeJSON(struct {
			Type string `json:"type"`
			ID   uint64 `json:"id"`
			Path string `json:"path"`
		}{Type: "itemMetadata", ID: id, Path: src.path})
	}, updateMetadataPageMode(limits, includeAttrib))
	if rerr != nil {
		return UpdateMetadata{}, rerr
	}
	t := res.term
	if t.kind != termDone {
		if e := c.terminalError(t, "itemMetadata", src.path, res.answered); e != nil {
			return UpdateMetadata{}, e
		}
		return UpdateMetadata{}, c.protocolFailure("itemMetadata", src.path, "unexpected itemMetadata response")
	}
	if e := c.statusError(RawStatus(*t.done.Status), t.done.Message, "itemMetadata", src.path, res.answered); e != nil {
		return UpdateMetadata{}, e
	}
	if t.done.Metadata == nil {
		return UpdateMetadata{}, c.protocolFailure("itemMetadata", src.path, "itemMetadata success is missing its summary")
	}
	summary, serr := validateMetadataSummaryWire(t.done.Metadata)
	if serr != nil {
		return UpdateMetadata{}, c.protocolFailure("itemMetadata", src.path, "itemMetadata summary is invalid")
	}
	pages := res.metaPages
	if pages == nil || !pages.terminal {
		return UpdateMetadata{}, c.protocolFailure("itemMetadata", src.path, "itemMetadata ended without a terminal page")
	}
	if !pages.haveTot || pages.total != summary.ItemCount || len(pages.items) != int(summary.ItemCount) {
		return UpdateMetadata{}, c.protocolFailure("itemMetadata", src.path, "itemMetadata item count does not match its summary")
	}
	if err := src.verify(); err != nil {
		return UpdateMetadata{}, err
	}
	return UpdateMetadata{Items: pages.items, Summary: summary}, nil
}

// --- prompt role isolation -------------------------------------------------

// updateRunPrompter keeps source and new credentials in separate closure
// boxes. The main path allows only the source role; reader/extract/metadata
// worker prompts carrying the generic "password" kind are aliased to the
// source role for this same old/new archive pair. It is never serialized,
// logged or shared across Runs, and is wiped when the Run returns.
type updateRunPrompter struct {
	inner       Prompter
	allowSource bool
	allowNew    bool

	mu     sync.Mutex
	source *secretBox
	newpw  *secretBox
}

func (p *updateRunPrompter) Password(ctx context.Context, prompt Prompt) (Secret, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return Secret{}, err
		}
	}
	role := prompt.Kind
	switch role {
	case "password", updateSourcePasswordPrompt:
		if !p.allowSource {
			return Secret{}, errors.New("the update run was not configured for a source password")
		}
		role = updateSourcePasswordPrompt
	case updateNewPasswordPrompt:
		if !p.allowNew {
			return Secret{}, errors.New("the update run was not configured for a new password")
		}
	default:
		return Secret{}, errors.New("unsupported update prompt kind")
	}
	p.mu.Lock()
	var cached *secretBox
	if role == updateNewPasswordPrompt {
		cached = p.newpw
	} else {
		cached = p.source
	}
	if cached != nil {
		raw := cached.read()
		cp := append([]byte(nil), raw...)
		p.mu.Unlock()
		return NewSecret(cp), nil
	}
	inner := p.inner
	p.mu.Unlock()
	if inner == nil {
		return Secret{}, errors.New("no update prompter is configured")
	}
	secret, err := inner.Password(ctx, Prompt{Kind: role, Message: prompt.Message})
	if err != nil {
		return Secret{}, err
	}
	if secret.box != nil {
		raw := secret.box.read()
		cp := append([]byte(nil), raw...)
		box := &secretBox{read: func() []byte { return cp }, wipe: func() { clearBytes(cp); cp = nil }}
		p.mu.Lock()
		if role == updateNewPasswordPrompt {
			if p.newpw == nil {
				p.newpw = box
			}
		} else if p.source == nil {
			p.source = box
		}
		p.mu.Unlock()
	}
	return secret, nil
}

func (p *updateRunPrompter) wipe() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.source != nil {
		p.source.wipe()
		p.source = nil
	}
	if p.newpw != nil {
		p.newpw.wipe()
		p.newpw = nil
	}
	p.inner = nil
	p.mu.Unlock()
}

func withUpdateRunPrompter(ctx context.Context, allowSource, allowNew bool) (context.Context, *updateRunPrompter) {
	inner := prompterFromContext(ctx)
	if inner == nil {
		return ctx, nil
	}
	p := &updateRunPrompter{inner: inner, allowSource: allowSource, allowNew: allowNew}
	return WithPrompter(ctx, p), p
}

type updatePlanPromptCounter struct {
	inner Prompter
	mu    sync.Mutex
	calls int
}

func (c *updatePlanPromptCounter) Password(ctx context.Context, prompt Prompt) (Secret, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	if c.inner == nil {
		return Secret{}, errors.New("no prompter is configured")
	}
	return c.inner.Password(ctx, prompt)
}

func (c *updatePlanPromptCounter) Calls() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func withUpdatePlanPrompter(ctx context.Context) (context.Context, *updatePlanPromptCounter, func()) {
	inner := prompterFromContext(ctx)
	if inner == nil {
		return ctx, nil, func() {}
	}
	counter := &updatePlanPromptCounter{inner: inner}
	cctx := WithPrompter(ctx, counter)
	cctx, batch := withBatchPrompter(cctx)
	return cctx, counter, func() {
		if batch != nil {
			batch.wipe()
		}
	}
}

// --- update plan helpers ---------------------------------------------------

type updatePlanState struct {
	rootID         string
	targetIdentity string
	// advanced marks a plan that runs the chained update/rebuild path (password
	// policy, copies, multiple comments or unsafe-path repair) instead of the
	// single updateToStage path.
	advanced              bool
	sourceHeaderEncrypted bool
}

type updateFileDigest struct {
	Size         int64
	MTimeNano    int64
	SHA256       string
	CRC32        uint32
	HeaderSHA256 string
}

func updatePlanError(stage, path string, err error) *Error {
	if err == nil {
		return nil
	}
	var ee *Error
	if errors.As(err, &ee) && ee != nil {
		return ee
	}
	code := CodeInvalidRequest
	msg := err.Error()
	switch {
	case errors.Is(err, archive.ErrUpdatePathConflict):
		code = CodePathConflict
	case errors.Is(err, archive.ErrUnsupported):
		code = CodeUnsupported
	case errors.Is(err, archive.ErrCredentialParameter):
		code = CodeInvalidRequest
	}
	return &Error{Code: code, Stage: stage, Path: path, Message: msg, ExitCode: -1}
}

func updateFormatSupported(format archive.Format) bool {
	return format == archive.Format7z || format == archive.FormatZip
}

// validateUpdateSourcePath rejects a symlink/non-regular update source using
// Lstat before any worker reads it. The caller still verifies identity, size,
// mtime and the full content hash.
func validateUpdateSourcePath(path string) *Error {
	info, err := os.Lstat(path)
	if err != nil {
		return &Error{Code: CodeSourceUnavailable, Stage: "source", Path: path, Message: "the update source archive is unavailable", ExitCode: -1}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return &Error{Code: CodeUnsupported, Stage: "source", Path: path, Message: "the update source archive must be a regular file, not a symbolic link", ExitCode: -1}
	}
	if !info.Mode().IsRegular() {
		return &Error{Code: CodeInvalidRequest, Stage: "source", Path: path, Message: "the update source must be a regular file", ExitCode: -1}
	}
	return nil
}

// digestUpdateFile reads one real regular file without following a final
// symlink, computing the full SHA-256, CRC-32 and first-64KiB SHA-256. It
// checks Lstat/Open/Fstat identity, size and mtime before and after the read.
func digestUpdateFile(ctx context.Context, path, stage string) (updateFileDigest, *Error) {
	changed := func() *Error {
		return &Error{Code: CodeSourceChanged, Stage: stage, Path: path, Message: "the update source changed while it was read; re-plan", ExitCode: -1}
	}
	before, err := os.Lstat(path)
	if err != nil || before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return updateFileDigest{}, changed()
	}
	f, err := os.Open(path)
	if err != nil {
		return updateFileDigest{}, changed()
	}
	defer f.Close()
	opened, serr := f.Stat()
	if serr != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) || opened.Size() != before.Size() || !opened.ModTime().Equal(before.ModTime()) {
		return updateFileDigest{}, changed()
	}
	hSHA := sha256.New()
	hCRC := crc32.NewIEEE()
	hHeader := sha256.New()
	headerRemaining := int64(64 << 10)
	buf := make([]byte, 64*1024)
	var size int64
	for {
		if err := ctx.Err(); err != nil {
			return updateFileDigest{}, contextError(stage, path, err)
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			hSHA.Write(buf[:n])
			hCRC.Write(buf[:n])
			if headerRemaining > 0 {
				k := n
				if int64(k) > headerRemaining {
					k = int(headerRemaining)
				}
				hHeader.Write(buf[:k])
				headerRemaining -= int64(k)
			}
			size += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return updateFileDigest{}, &Error{Code: CodeIO, Stage: stage, Path: path, Message: "can't read the update source archive", ExitCode: -1}
		}
	}
	after, aerr := f.Stat()
	if aerr != nil || !os.SameFile(opened, after) || after.Size() != opened.Size() || !after.ModTime().Equal(opened.ModTime()) {
		return updateFileDigest{}, changed()
	}
	post, perr := os.Lstat(path)
	if perr != nil || post.Mode()&os.ModeSymlink != 0 || !os.SameFile(before, post) || post.Size() != before.Size() || !post.ModTime().Equal(before.ModTime()) {
		return updateFileDigest{}, changed()
	}
	if size != before.Size() {
		return updateFileDigest{}, changed()
	}
	return updateFileDigest{
		Size: size, MTimeNano: before.ModTime().UnixNano(), SHA256: hex.EncodeToString(hSHA.Sum(nil)),
		CRC32: hCRC.Sum32(), HeaderSHA256: hex.EncodeToString(hHeader.Sum(nil)),
	}, nil
}

func validateUpdateMetadataAlignment(raw rawListing, meta UpdateMetadata) *Error {
	if meta.Summary.ItemCount != uint32(len(raw.Items)) || len(meta.Items) != len(raw.Items) {
		return verificationError("plan", "", "item metadata item count does not match the archive listing")
	}
	for i, item := range meta.Items {
		if item.Index != raw.Items[i].Index || item.Path != raw.Items[i].Path {
			return verificationError("plan", raw.Items[i].Path, "item metadata index or path does not match the archive listing")
		}
	}
	return nil
}

func updateOldEntriesFrom(raw rawListing, summary archive.UpdateMetadataSummary, meta []UpdateMetadataItem) ([]archive.UpdateOldEntry, *Error) {
	out := make([]archive.UpdateOldEntry, 0, len(raw.Items))
	byIndex := make(map[uint32]UpdateMetadataItem, len(meta))
	for _, item := range meta {
		byIndex[item.Index] = item
	}
	for _, it := range raw.Items {
		m, ok := byIndex[it.Index]
		if !ok {
			continue
		}
		if it.Size > uint64(1<<63-1) {
			return nil, verificationError("plan", it.Path, "the old archive item size is out of range")
		}
		out = append(out, archive.UpdateOldEntry{
			Index: it.Index, Path: it.Path, Directory: it.IsDirectory, LinkTarget: it.LinkTarget,
			Size: int64(it.Size), HasSize: it.HasSize, CRC32: it.CRC, HasCRC: it.HasCRC,
			Method: it.Method, Encrypted: it.IsEncrypted,
			HasMTime: m.HasMTime, MTimeFiletime: m.MTimeFiletime, MTimePrec: m.MTimePrec, MTimeNs100: m.MTimeNs100,
			HasTimeType: m.HasTimeType, TimeType: m.TimeType,
			HasPosixMode: m.HasPosixMode, PosixMode: m.PosixMode,
			HasAttrib: m.HasAttrib, Attrib: m.Attrib,
			CommentState: m.CommentState, Comment: m.Comment,
			HasFileTimeType: summary.HasFileTimeType, FileTimeType: summary.FileTimeType,
		})
		// 7z stores Unix st_mode in the high 16 bits of kpidAttrib with the
		// 0x8000 flag. The worker returns the raw attribute only when the
		// itemAttrib feature was negotiated; when the raw attribute is unknown
		// no mode is invented.
		if summary.Format == string(archive.Format7z) && m.HasAttrib && m.Attrib&0x8000 != 0 {
			out[len(out)-1].HasPosixMode = true
			out[len(out)-1].PosixMode = m.Attrib >> 16
		}
	}
	return out, nil
}

func (e *Engine) planUpdate(ctx context.Context, req archive.Request, overwrite archive.OverwritePolicy) (archive.OperationPlan, error) {
	if req.Archive == nil {
		return archive.OperationPlan{}, invalidPlan("modify requires an archive source")
	}
	if len(req.Archive.Volumes) > 0 {
		return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: req.Archive.Path, Message: "update of multi-volume archives is not supported in this build", ExitCode: -1}
	}
	if len(req.Inputs) > 0 {
		return archive.OperationPlan{}, invalidPlan("modify takes its inputs through the typed update request")
	}
	if req.Layout != "" {
		return archive.OperationPlan{}, invalidPlan("modify takes no extract layout")
	}
	if req.FormatHint != "" {
		return archive.OperationPlan{}, invalidPlan("modify takes no format hint")
	}
	if req.Update == nil {
		return archive.OperationPlan{}, invalidPlan("modify requires an update request")
	}
	if err := req.Update.Validate(); err != nil {
		return archive.OperationPlan{}, updatePlanError("plan", req.Archive.Path, err)
	}
	if len(req.Update.Inputs) > updateMaxInputs || len(req.Update.DeleteIndices) > updateMaxOps || len(req.Update.Renames) > updateMaxOps || len(req.Update.Comments) > updateMaxOps {
		return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: req.Archive.Path, Message: "the update request contains too many items", ExitCode: -1}
	}
	if !noEncryption(req.Encryption) {
		return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: req.Archive.Path, Message: "changing or adding archive encryption requires a whole-archive rebuild and is not available in this update path", ExitCode: -1}
	}
	targetDir := filepath.Dir(req.Archive.Path)
	targetName := filepath.Base(req.Archive.Path)
	cleanedTargetDir, terr := cleanAbsPath("target directory", targetDir)
	if terr != nil {
		return archive.OperationPlan{}, terr
	}
	targetDir = cleanedTargetDir
	if req.TargetDir != "" {
		if cleaned, err := cleanAbsPath("target directory", req.TargetDir); err != nil {
			return archive.OperationPlan{}, err
		} else if cleaned != targetDir {
			return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: req.TargetDir, Message: "archive modification only supports in-place replacement of the same archive", ExitCode: -1}
		}
	}
	if req.OutputName != "" && req.OutputName != targetName {
		return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: req.Archive.Path, Message: "archive modification only supports in-place replacement of the same archive", ExitCode: -1}
	}
	if _, nerr := validateOutputName(targetName); nerr != nil {
		return archive.OperationPlan{}, nerr
	}
	switch overwrite {
	case archive.OverwriteAsk, archive.OverwriteReplace:
		overwrite = archive.OverwriteReplace
	default:
		return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "run", Path: req.Archive.Path, Message: fmt.Sprintf("overwrite policy %q is not implemented for archive modification", overwrite), ExitCode: -1}
	}
	if !e.gates.Verified(archive.GateModify) {
		return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: req.Archive.Path, Message: "archive modification is not verified/enabled in this build", ExitCode: -1}
	}
	if e.client == nil || !e.client.updateToStage || !e.client.itemMetadata || !e.stageLimits {
		return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: req.Archive.Path, Message: "the worker does not advertise the updateToStage, itemMetadata and stageLimits features required for verified archive modification", ExitCode: -1}
	}
	ref := *req.Archive
	src, rerr := resolveReadSource(ref)
	if rerr != nil {
		return archive.OperationPlan{}, rerr
	}
	if lerr := validateUpdateSourcePath(ref.Path); lerr != nil {
		return archive.OperationPlan{}, lerr
	}
	rootID, root, rerr2 := targetRootState(targetDir, true)
	if rerr2 != nil {
		return archive.OperationPlan{}, rerr2
	}
	if root == nil {
		return archive.OperationPlan{}, &Error{Code: CodeSourceUnavailable, Stage: "target", Path: ref.Path, Message: "the archive to modify does not exist", ExitCode: -1}
	}
	defer root.Close()
	rel, perr := safefs.ParseRelativePath(targetName)
	if perr != nil {
		return archive.OperationPlan{}, &Error{Code: CodeInvalidRequest, Stage: "target", Path: ref.Path, Message: "the archive name is not a safe path segment", ExitCode: -1}
	}
	existing, ierr := root.Inspect(rel)
	if ierr != nil || existing.Kind != safefs.OutputFile {
		return archive.OperationPlan{}, &Error{Code: CodeInvalidRequest, Stage: "target", Path: ref.Path, Message: "archive modification requires an existing regular archive file", ExitCode: -1}
	}
	targetIdentity := existing.Identity.String()
	planCtx, promptCounter, wipePrompts := withUpdatePlanPrompter(ctx)
	defer wipePrompts()
	raw, ierr2 := e.client.inspectRawLimited(planCtx, src, e.listingLimits())
	if ierr2 != nil {
		return archive.OperationPlan{}, ierr2
	}
	format := raw.Listing.Format
	if !updateFormatSupported(format) {
		return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: ref.Path, Message: "archive modification is only available for 7z and ZIP in this build", ExitCode: -1}
	}
	if req.Format != "" && req.Format != format {
		return archive.OperationPlan{}, &Error{Code: CodeInvalidRequest, Stage: "plan", Path: ref.Path, Message: "the requested format does not match the detected archive format", ExitCode: -1}
	}
	if fc, ok := e.writeCaps.Format(format); !ok || !fc.Write {
		return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: ref.Path, Message: "the detected archive format is not writable in the verified capability snapshot", ExitCode: -1}
	}
	meta, merr := e.client.ItemMetadata(planCtx, src, e.listingLimits())
	if merr != nil {
		return archive.OperationPlan{}, merr
	}
	if meta.Summary.Format != string(format) {
		return archive.OperationPlan{}, verificationError("plan", ref.Path, "item metadata format does not match the archive format")
	}
	if alerr := validateUpdateMetadataAlignment(raw, meta); alerr != nil {
		return archive.OperationPlan{}, alerr
	}
	oldEntries, oeErr := updateOldEntriesFrom(raw, meta.Summary, meta.Items)
	if oeErr != nil {
		return archive.OperationPlan{}, oeErr
	}
	encrypted := promptCounter.Calls() > 0
	for _, item := range raw.Items {
		if item.IsEncrypted {
			encrypted = true
		}
	}
	oldUnsafe := updateListingUnsafe(raw.Items)
	if updateNeedsAdvanced(req.Update, oldUnsafe) {
		return e.planAdvancedUpdate(planCtx, src, req, overwrite, ref, targetDir, targetName, root, rel, targetIdentity, rootID, raw, format, oldEntries, encrypted, format == archive.Format7z && promptCounter.Calls() > 0)
	}
	if len(req.Update.Comments) > 1 {
		return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: req.Archive.Path, Message: "multiple item comments need the advanced update task; this host path supports one ZIP item comment", ExitCode: -1}
	}
	guarded, gerr := guardEntries(raw.Listing.Items)
	if gerr != nil {
		return archive.OperationPlan{}, gerr
	}
	if len(guarded.entries) != len(raw.Items) {
		return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: ref.Path, Message: "the old archive contains entries the path guard cannot represent for update", ExitCode: -1}
	}
	for _, item := range raw.Items {
		normPath, rootMarker, nerr := normalizeArchivePath(item.Path)
		if nerr != nil {
			return archive.OperationPlan{}, nerr
		}
		if rootMarker || normPath != item.Path || norm.NFC.String(item.Path) != item.Path {
			return archive.OperationPlan{}, &Error{Code: CodeUnsupported, Stage: "plan", Path: item.Path, Message: "old archive entry paths must be canonical NFC relative paths for update", ExitCode: -1}
		}
	}
	spec := archive.UpdateSpec{
		Mode: req.Update.Mode, Inputs: append([]archive.UpdateInput(nil), req.Update.Inputs...),
		DeleteIndices: append([]uint32(nil), req.Update.DeleteIndices...),
		Renames:       append([]archive.UpdateRename(nil), req.Update.Renames...),
		Comments:      append([]archive.UpdateComment(nil), req.Update.Comments...),
	}
	var topInputs []archive.UpdateInputEntry
	if len(spec.Inputs) > 0 {
		// Freeze the approved input content: the same handle-pinned, no-follow,
		// streaming scan Run uses reads every file and member now, and the
		// canonical binding enters UpdateSpec (and therefore the PlanID digest).
		fullInputs, scanErr := scanUpdateInputs(ctx, spec.Inputs, e.listingLimits(), nil, "plan")
		if scanErr != nil {
			return archive.OperationPlan{}, scanErr
		}
		topInputs = updateTopInputEntries(spec.Inputs, fullInputs)
		binding, berr := archive.UpdateInputBindingFromEntries(fullInputs)
		if berr != nil {
			return archive.OperationPlan{}, updatePlanError("plan", ref.Path, berr)
		}
		spec.InputBinding = &binding
	}
	if verr := archive.ValidateUpdatePlan(oldEntries, topInputs, spec); verr != nil {
		return archive.OperationPlan{}, updatePlanError("plan", ref.Path, verr)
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
	plan := archive.OperationPlan{
		SnapshotID: e.snapshot, Build: e.build, Operation: archive.OperationModify, Format: format,
		Source: archive.Source{Archive: &ref, Inputs: inputSources, Fingerprint: fp.digest()},
		Target: archive.Target{Root: targetDir, Name: targetName}, Parameters: params,
		Overwrite: overwrite, Update: &spec,
	}
	state := &planState{listing: &raw.Listing, guard: guarded, fp: fp, update: &updatePlanState{rootID: rootID, targetIdentity: targetIdentity}}
	return e.finalizePlan(plan, state, true)
}

// --- run implementation ----------------------------------------------------

type updateSourceSnapshot struct {
	path      string
	dir       string
	size      int64
	mtimeNano int64
	sha256    string
	crc32     uint32
	headerSHA string
	cleaned   bool
}

func (s *updateSourceSnapshot) cleanup() error {
	if s == nil || s.cleaned || s.dir == "" {
		return nil
	}
	if err := cleanupUpdateSnapshotDir(s.dir); err != nil {
		return err
	}
	s.cleaned = true
	return nil
}

// updateSnapshotCleanupHook is nil in production. Tests replace it to inject a
// private snapshot cleanup failure; a failed cleanup is never treated as a
// released snapshot and must surface as CleanupIncomplete.
var updateSnapshotCleanupHook func(dir string) error

func cleanupUpdateSnapshotDir(dir string) error {
	if updateSnapshotCleanupHook != nil {
		return updateSnapshotCleanupHook(dir)
	}
	return removeSnapshotDir(dir)
}

// redactUpdatePrivateError replaces a private snapshot path in a user-facing
// error with the public target path (or a generic private-verification text if
// the error is not an engine error).
func redactUpdatePrivateError(err error, stage, privatePath, publicPath string) error {
	if err == nil {
		return nil
	}
	return redactPrivatePath(asEngineError(err, stage), privatePath, publicPath)
}

func cleanupUpdateSnapshotError(err *Error, cleanupErr error, what string) *Error {
	if cleanupErr == nil {
		return err
	}
	if err == nil {
		return &Error{Code: CodeIO, Stage: "verify", Message: what + " cleanup failed", ExitCode: -1, CleanupIncomplete: true}
	}
	e := *err
	e.CleanupIncomplete = true
	e.Message = appendCleanupSuffix(e.Message, "; "+what+" cleanup failed")
	return &e
}

// verifyUpdateOriginalTarget re-opens the user's old archive by path without
// following a final symlink and binds it to the plan's full SHA-256, size,
// mtime and target identity. It is used after the worker and before commit.
func verifyUpdateOriginalTarget(ctx context.Context, root *safefs.Root, plan archive.OperationPlan) *Error {
	update := plan.Update
	if root == nil || update == nil {
		return &Error{Code: CodeInvalidRequest, Stage: "verify", Path: plan.Target.Root, Message: "update verification has no target", ExitCode: -1}
	}
	rel, err := safefs.ParseRelativePath(plan.Target.Name)
	if err != nil {
		return &Error{Code: CodeInvalidRequest, Stage: "target", Path: plan.Target.Root, Message: "the archive name is not a safe path segment", ExitCode: -1}
	}
	existing, ierr := root.Inspect(rel)
	if ierr != nil || existing.Kind != safefs.OutputFile || existing.Identity.String() != update.TargetIdentity {
		return &Error{Code: CodePlanStale, Stage: "run", Path: finalTargetPath(plan.Target.Root, plan.Target.Name), Message: "plan is stale: the target archive identity changed; re-plan", ExitCode: -1}
	}
	path := finalTargetPath(plan.Target.Root, plan.Target.Name)
	digest, derr := digestUpdateFile(ctx, path, "verify")
	if derr != nil {
		if derr.Code == CodeSourceChanged {
			return &Error{Code: CodePlanStale, Stage: "run", Path: path, Message: "plan is stale: the target archive changed during the update; re-plan", ExitCode: -1}
		}
		return derr
	}
	if digest.Size != update.SourceSize || digest.MTimeNano != update.SourceMTimeNano || !strings.EqualFold(digest.SHA256, update.SourceSHA256) {
		return &Error{Code: CodePlanStale, Stage: "run", Path: path, Message: "plan is stale: the target archive content or identity changed; re-plan", ExitCode: -1}
	}
	return nil
}

func verifyUpdateRootIdentity(plan archive.OperationPlan) *Error {
	update := plan.Update
	if update == nil {
		return &Error{Code: CodeInvalidRequest, Stage: "run", Path: plan.Target.Root, Message: "update plan has no pinned target root", ExitCode: -1}
	}
	id, handle, terr := targetRootState(plan.Target.Root, false)
	if handle != nil {
		_ = handle.Close()
	}
	if terr != nil {
		return terr
	}
	if id != update.TargetRootIdentity {
		return &Error{Code: CodePlanStale, Stage: "run", Path: plan.Target.Root, Message: "plan is stale: the target directory identity changed; re-plan", ExitCode: -1}
	}
	return nil
}

// snapshotUpdateSource copies the real old archive into a private 0600 file
// while hashing every byte. The original path is never handed to the worker.
func snapshotUpdateSource(ctx context.Context, root *safefs.Root, plan archive.OperationPlan) (*updateSourceSnapshot, *Error) {
	update := plan.Update
	path := finalTargetPath(plan.Target.Root, plan.Target.Name)
	rel, perr := safefs.ParseRelativePath(plan.Target.Name)
	if perr != nil {
		return nil, &Error{Code: CodeInvalidRequest, Stage: "target", Path: path, Message: "the archive name is not a safe path segment", ExitCode: -1}
	}
	existing, ierr := root.Inspect(rel)
	if ierr != nil || existing.Kind != safefs.OutputFile || existing.Identity.String() != update.TargetIdentity {
		return nil, &Error{Code: CodePlanStale, Stage: "run", Path: path, Message: "plan is stale: the target archive identity changed; re-plan", ExitCode: -1}
	}
	before, lerr := os.Lstat(path)
	if lerr != nil || before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return nil, &Error{Code: CodePlanStale, Stage: "run", Path: path, Message: "plan is stale: the target archive is unavailable or not a regular file", ExitCode: -1}
	}
	if before.Size() != update.SourceSize || before.ModTime().UnixNano() != update.SourceMTimeNano {
		return nil, &Error{Code: CodePlanStale, Stage: "run", Path: path, Message: "plan is stale: the target archive size or mtime changed; re-plan", ExitCode: -1}
	}
	src, oerr := os.Open(path)
	if oerr != nil {
		return nil, &Error{Code: CodePlanStale, Stage: "run", Path: path, Message: "plan is stale: the target archive can not be opened", ExitCode: -1}
	}
	defer src.Close()
	opened, serr := src.Stat()
	if serr != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) || opened.Size() != before.Size() || !opened.ModTime().Equal(before.ModTime()) {
		return nil, &Error{Code: CodePlanStale, Stage: "run", Path: path, Message: "plan is stale: the target archive was replaced while it was opened", ExitCode: -1}
	}
	dir, derr := os.MkdirTemp("", "mygozip-update-old-")
	if derr != nil {
		return nil, &Error{Code: CodeIO, Stage: "run", Path: path, Message: "can't create a private old-archive snapshot directory", ExitCode: -1}
	}
	snap := &updateSourceSnapshot{dir: dir}
	dstPath := filepath.Join(dir, plan.Target.Name)
	dst, cerr := os.OpenFile(dstPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if cerr != nil {
		e := &Error{Code: CodeIO, Stage: "run", Path: path, Message: "can't create the private old-archive snapshot", ExitCode: -1}
		return nil, cleanupUpdateSnapshotError(e, removeSnapshotDir(dir), "private old-archive snapshot")
	}
	maxInt64Value := int64(1<<63 - 1)
	hSHA := sha256.New()
	hCRC := crc32.NewIEEE()
	hHeader := sha256.New()
	headerRemaining := int64(64 << 10)
	buf := make([]byte, 64*1024)
	var size int64
	fail := func(e *Error) (*updateSourceSnapshot, *Error) {
		_ = dst.Close()
		return nil, cleanupUpdateSnapshotError(e, removeSnapshotDir(dir), "private old-archive snapshot")
	}
	for {
		if cerr := ctx.Err(); cerr != nil {
			return fail(contextError("run", path, cerr))
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			if size > maxInt64Value-int64(n) {
				return fail(&Error{Code: CodeIO, Stage: "run", Path: path, Message: "the old archive size overflowed the host accounting", ExitCode: -1})
			}
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return fail(&Error{Code: CodeIO, Stage: "run", Path: path, Message: "can't write the private old-archive snapshot", ExitCode: -1})
			}
			hSHA.Write(buf[:n])
			hCRC.Write(buf[:n])
			if headerRemaining > 0 {
				k := n
				if int64(k) > headerRemaining {
					k = int(headerRemaining)
				}
				hHeader.Write(buf[:k])
				headerRemaining -= int64(k)
			}
			size += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fail(&Error{Code: CodeIO, Stage: "run", Path: path, Message: "can't read the old archive into its private snapshot", ExitCode: -1})
		}
	}
	after, aerr := src.Stat()
	if aerr != nil || !os.SameFile(opened, after) || after.Size() != opened.Size() || !after.ModTime().Equal(opened.ModTime()) {
		return fail(&Error{Code: CodePlanStale, Stage: "run", Path: path, Message: "plan is stale: the target archive changed while it was copied", ExitCode: -1})
	}
	post, perr2 := os.Lstat(path)
	if perr2 != nil || post.Mode()&os.ModeSymlink != 0 || !os.SameFile(before, post) || post.Size() != before.Size() || !post.ModTime().Equal(before.ModTime()) {
		return fail(&Error{Code: CodePlanStale, Stage: "run", Path: path, Message: "plan is stale: the target archive changed while it was copied", ExitCode: -1})
	}
	if err := dst.Close(); err != nil {
		return fail(&Error{Code: CodeIO, Stage: "run", Path: path, Message: "can't close the private old-archive snapshot", ExitCode: -1})
	}
	_ = os.Chtimes(dstPath, before.ModTime(), before.ModTime())
	snapInfo, sinfoErr := os.Lstat(dstPath)
	if sinfoErr != nil || !snapInfo.Mode().IsRegular() || snapInfo.Size() != size {
		return fail(&Error{Code: CodeIO, Stage: "run", Path: path, Message: "the private old-archive snapshot is inconsistent", ExitCode: -1})
	}
	sha := hex.EncodeToString(hSHA.Sum(nil))
	if size != update.SourceSize || !strings.EqualFold(sha, update.SourceSHA256) {
		return fail(&Error{Code: CodePlanStale, Stage: "run", Path: path, Message: "plan is stale: the old archive full SHA-256 does not match the plan", ExitCode: -1})
	}
	snap.path = dstPath
	snap.size = size
	snap.mtimeNano = snapInfo.ModTime().UnixNano()
	snap.sha256 = sha
	snap.crc32 = hCRC.Sum32()
	snap.headerSHA = hex.EncodeToString(hHeader.Sum(nil))
	return snap, nil
}

func verifyUpdateSnapshot(ctx context.Context, snap *updateSourceSnapshot, wantSHA string, wantSize int64) *Error {
	if snap == nil || snap.path == "" {
		return &Error{Code: CodePlanStale, Stage: "verify", Message: "the private old-archive snapshot is missing", ExitCode: -1}
	}
	digest, err := digestPath(ctx, snap.path)
	if err != nil {
		return asEngineError(err, "verify")
	}
	if digest.Size != wantSize || !strings.EqualFold(digest.SHA256, wantSHA) {
		return &Error{Code: CodePlanStale, Stage: "verify", Path: snap.path, Message: "the private old-archive snapshot changed during the update", ExitCode: -1}
	}
	return nil
}

func (e *Engine) updatePropertiesFromPlan(plan archive.OperationPlan) ([]archive.Property, *Error) {
	if plan.Parameters == nil {
		return nil, nil
	}
	if plan.Parameters.Encryption.Mode != "" && plan.Parameters.Encryption.Mode != archive.EncryptionNone {
		return nil, &Error{Code: CodeUnsupported, Stage: "run", Path: plan.Target.Root, Message: "changing archive encryption is not available in this update path", ExitCode: -1}
	}
	cat := e.catalog
	if cat == nil {
		cat = archive.DefaultCatalog()
	}
	choice := archive.Choice{Format: plan.Format, Codec: plan.Parameters.Codec, Level: plan.Parameters.Level, Encryption: plan.Parameters.Encryption}
	for _, p := range plan.Parameters.Parameters {
		if p.State == archive.Custom {
			choice.Values = append(choice.Values, archive.Property{Key: p.Key, Value: p.Value})
		}
	}
	sel, err := cat.Resolve(choice)
	if err != nil {
		return nil, archivePlanError("run", plan.Target.Root, err)
	}
	if sel.Format != plan.Format || sel.Codec != plan.Parameters.Codec || sel.Level != plan.Parameters.Level || sel.Encryption != plan.Parameters.Encryption || len(sel.Parameters) != len(plan.Parameters.Parameters) {
		return nil, &Error{Code: CodeInvalidRequest, Stage: "run", Path: plan.Target.Root, Message: "update plan parameters do not match the catalog resolution", ExitCode: -1}
	}
	for i := range sel.Parameters {
		if sel.Parameters[i] != plan.Parameters.Parameters[i] {
			return nil, &Error{Code: CodeInvalidRequest, Stage: "run", Path: plan.Target.Root, Message: "update plan parameters do not match the catalog resolution", ExitCode: -1}
		}
	}
	properties := append([]archive.Property(nil), sel.Properties...)
	if plan.Parameters.Codec == "" && sel.Method != archive.CodecStore {
		profile, ok := cat.FormatProfile(plan.Format)
		if !ok {
			return nil, &Error{Code: CodeUnsupported, Stage: "run", Path: plan.Target.Root, Message: "the update format has no verified profile", ExitCode: -1}
		}
		if profile.MethodKey != "" && !hasPropertyKey(properties, profile.MethodKey) {
			prop, perr := cat.MethodProperty(plan.Format, sel.Method)
			if perr != nil {
				return nil, &Error{Code: CodeUnsupported, Stage: "run", Path: plan.Target.Root, Message: "the resolved write method has no engine property in this build", ExitCode: -1}
			}
			properties = append(properties, prop)
		}
	}
	return properties, nil
}

// --- input tree scan --------------------------------------------------------

// updateInputScan reads the approved update inputs without following links.
// Every directory is pinned through safefs handles (OpenRoot + an inherited
// stage handle) and every entry is inspected relative to its pinned parent
// handle. A file is opened and read through Stage.OpenRead only after the
// opened handle identity equals the identity observed in the pinned parent, so
// a replaced path can never redirect a read to another directory. Plan uses
// the scan to freeze the binding; Run uses it to re-verify the binding before
// reading any bytes.
type updateInputScan struct {
	ctx      context.Context
	stage    string
	meter    *resourcebudget.ListingMeter
	expected map[string]archive.UpdateInputBindingEntry
	out      []archive.UpdateInputEntry
	// readDir optionally injects the batch reader for this scan instance only.
	// Production scans leave it nil and read through the borrowed directory
	// handle; tests use a private counting reader without any shared global
	// state, so concurrent engines never share or corrupt a test seam.
	readDir func(f *os.File, n int) ([]os.DirEntry, error)
}

func (s *updateInputScan) changed(path, why string) *Error {
	if s.stage == "plan" {
		return &Error{Code: CodeSourceChanged, Stage: "plan", Path: path, Message: "an update input changed while the plan was computed (" + why + "); re-plan", ExitCode: -1}
	}
	return &Error{Code: CodePlanStale, Stage: "run", Path: path, Message: "plan is stale: an update input changed after the plan was approved (" + why + "); re-plan", ExitCode: -1}
}

func (s *updateInputScan) unavailable(path string, err error) *Error {
	if s.stage == "run" {
		return s.changed(path, "the input is unavailable or its parent is no longer a real directory")
	}
	if errors.Is(err, safefs.ErrPathChanged) || errors.Is(err, safefs.ErrInvalidPath) {
		return &Error{Code: CodeUnsupported, Stage: "source", Path: path, Message: "an update input path contains a symbolic link or a non-directory parent", ExitCode: -1}
	}
	return &Error{Code: CodeSourceUnavailable, Stage: "source", Path: path, Message: "an update input is unavailable", ExitCode: -1}
}

func (s *updateInputScan) kindError(path string, kind safefs.OutputKind) *Error {
	if s.stage == "run" {
		return s.changed(path, "the input entry kind changed")
	}
	message := "update inputs must be regular files or directories"
	switch kind {
	case safefs.OutputSymlink:
		message = "update inputs must not be symbolic links"
	case safefs.OutputOther:
		message = "update inputs must not contain special files"
	}
	return &Error{Code: CodeUnsupported, Stage: "source", Path: path, Message: message, ExitCode: -1}
}

// updateInputReadDirBatchSize bounds how many directory entries one ReadDir
// batch may materialize before ctx and the listing meter are checked. A small
// configured limit therefore rejects a huge directory without reading its
// whole metadata first.
const updateInputReadDirBatchSize = 128

// readDirBatch reads up to n names from the borrowed directory handle. The
// optional per-scan injection exists only for private tests; production always
// uses the handle-relative os.File.ReadDir.
func (s *updateInputScan) readDirBatch(f *os.File, n int) ([]os.DirEntry, error) {
	if s.readDir != nil {
		return s.readDir(f, n)
	}
	return f.ReadDir(n)
}

func (s *updateInputScan) checkPath(arcPath, source string) *Error {
	if err := archive.ValidateUpdatePath(arcPath); err != nil {
		if s.stage == "run" {
			return s.changed(source, "an input name is not a safe archive path")
		}
		return &Error{Code: CodeUnsupported, Stage: "source", Path: source, Message: err.Error(), ExitCode: -1}
	}
	return nil
}

// chargeEntry accounts one inspected entry against the shared listing meter
// before any content bytes are read or a directory is descended. The shared
// meter already charges its 640-byte per-entry overhead (which covers the
// fixed numeric and digest fields); this adds the archive path, the canonical
// source path and the two identity strings. safefs.FileIdentity.String() is
// "v1:" + 16 hex volume + ":" + 32 hex id = 52 bytes, and the archive model
// enforces that exact shape, so the identity contribution is 104 bytes per
// entry. It is a logical listing estimate, not an OS RSS measurement or a hard
// quota, and source content bytes are never charged as staging usage.
func (s *updateInputScan) chargeEntry(arcPath, source string, entry safefs.StageEntry, parentID string) *Error {
	if s.meter == nil {
		return nil
	}
	if err := s.meter.Add(arcPath, source, entry.Identity.String()+parentID); err != nil {
		return quotaErrorFromBudget(s.stage, source, err)
	}
	return nil
}

func (s *updateInputScan) checkExpected(arcPath, source string, entry safefs.StageEntry, parentID string) *Error {
	if s.expected == nil {
		return nil
	}
	exp, ok := s.expected[arcPath]
	if !ok {
		return s.changed(source, "a new input member appeared")
	}
	if exp.Source != source || exp.Directory != (entry.Kind == safefs.OutputDir) ||
		exp.Identity != entry.Identity.String() || exp.ParentIdentity != parentID {
		return s.changed(source, "an input member was replaced")
	}
	return nil
}

// pinUpdateInputDir opens a real directory without following a final link and
// returns a stage handle over the same directory inode plus its identity text.
func pinUpdateInputDir(path string) (*safefs.Stage, string, error) {
	root, err := safefs.OpenRoot(path, safefs.RootOptions{})
	if err != nil {
		return nil, "", err
	}
	id := root.Identity()
	handle, herr := root.InheritHandle()
	if herr != nil {
		_ = root.Close()
		return nil, "", herr
	}
	stage, serr := safefs.StageFromInheritedHandle(handle.Fd(), id)
	_ = handle.Close()
	_ = root.Close()
	if serr != nil {
		return nil, "", serr
	}
	return stage, id.String(), nil
}

func (s *updateInputScan) verifyParentPath(source, parentID string) *Error {
	check, checkID, err := pinUpdateInputDir(filepath.Dir(source))
	if err != nil || checkID != parentID {
		if check != nil {
			check.Close()
		}
		return s.changed(source, "the input parent directory was replaced")
	}
	check.Close()
	return nil
}

func (s *updateInputScan) scanTop(in archive.UpdateInput) *Error {
	parent := filepath.Dir(in.Source)
	base := filepath.Base(in.Source)
	rel, rerr := safefs.ParseRelativePath(base)
	if rerr != nil {
		if s.stage == "run" {
			return s.changed(in.Source, "the input name is not a safe path segment")
		}
		return &Error{Code: CodeUnsupported, Stage: "source", Path: in.Source, Message: "an update input name is not a safe path segment", ExitCode: -1}
	}
	if err := s.checkPath(in.Path, in.Source); err != nil {
		return err
	}
	parentStage, parentID, perr := pinUpdateInputDir(parent)
	if perr != nil {
		return s.unavailable(in.Source, perr)
	}
	defer parentStage.Close()
	entry, ierr := parentStage.Inspect(rel)
	if ierr != nil {
		if errors.Is(ierr, safefs.ErrNotFound) {
			return s.unavailable(in.Source, ierr)
		}
		if s.stage == "run" {
			return s.changed(in.Source, "the input entry is unavailable")
		}
		return &Error{Code: CodeSourceChanged, Stage: "plan", Path: in.Source, Message: "an update input changed while the plan was computed; re-plan", ExitCode: -1}
	}
	if err := s.checkExpected(in.Path, in.Source, entry, parentID); err != nil {
		return err
	}
	if err := s.chargeEntry(in.Path, in.Source, entry, parentID); err != nil {
		return err
	}
	switch entry.Kind {
	case safefs.OutputFile:
		return s.scanFile(parentStage, rel, in.Path, in.Source, entry, parentID)
	case safefs.OutputDir:
		return s.scanDir(rel, in.Path, in.Source, entry, parentID)
	default:
		return s.kindError(in.Source, entry.Kind)
	}
}

func (s *updateInputScan) scanFile(parentStage *safefs.Stage, rel safefs.RelativePath, arcPath, source string, inspected safefs.StageEntry, parentID string) *Error {
	info, lerr := os.Lstat(source)
	if lerr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() != inspected.Size {
		return s.changed(source, "the input file metadata changed")
	}
	if perr := s.verifyParentPath(source, parentID); perr != nil {
		return perr
	}
	readFile, oerr := parentStage.OpenRead(rel)
	if oerr != nil {
		if errors.Is(oerr, safefs.ErrPathChanged) || errors.Is(oerr, safefs.ErrNotFound) {
			return s.changed(source, "the input file was replaced")
		}
		if s.stage == "run" {
			return s.changed(source, "the input file is unavailable")
		}
		return &Error{Code: CodeIO, Stage: "source", Path: source, Message: "can't open an update input file", ExitCode: -1}
	}
	defer readFile.Close()
	if readFile.Identity() != inspected.Identity || readFile.Size() != inspected.Size {
		return s.changed(source, "the input file identity changed")
	}
	digest, derr := digestUpdateInputReader(s.ctx, readFile, source, s.stage)
	if derr != nil {
		return derr
	}
	info2, lerr2 := os.Lstat(source)
	if lerr2 != nil || info2.Mode()&os.ModeSymlink != 0 || !info2.Mode().IsRegular() || !os.SameFile(info, info2) ||
		info2.Size() != info.Size() || !info2.ModTime().Equal(info.ModTime()) {
		return s.changed(source, "the input file changed while it was read")
	}
	if digest.Size != inspected.Size {
		return s.changed(source, "the input file size changed while it was read")
	}
	if perr := s.verifyParentPath(source, parentID); perr != nil {
		return perr
	}
	s.out = append(s.out, archive.UpdateInputEntry{
		Path: arcPath, Source: source, Directory: false, Size: digest.Size, StatSize: info.Size(),
		MTimeNano: info.ModTime().UnixNano(), CRC32: digest.CRC32, SHA256: digest.SHA256,
		Identity: inspected.Identity.String(), ParentIdentity: parentID,
	})
	return nil
}

func (s *updateInputScan) scanDir(rel safefs.RelativePath, arcPath, source string, inspected safefs.StageEntry, parentID string) *Error {
	info, lerr := os.Lstat(source)
	if lerr != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return s.changed(source, "the input directory metadata changed")
	}
	if perr := s.verifyParentPath(source, parentID); perr != nil {
		return perr
	}
	dirStage, dirID, derr := pinUpdateInputDir(source)
	if derr != nil {
		return s.changed(source, "the input directory can not be opened")
	}
	defer dirStage.Close()
	if dirID != inspected.Identity.String() {
		return s.changed(source, "the input directory identity changed")
	}
	s.out = append(s.out, archive.UpdateInputEntry{
		Path: arcPath, Source: source, Directory: true, StatSize: info.Size(),
		MTimeNano: info.ModTime().UnixNano(), Identity: dirID, ParentIdentity: parentID,
	})
	handle, herr := dirStage.InheritHandle()
	if herr != nil {
		return s.changed(source, "the input directory handle is unavailable")
	}
	defer handle.Close()
	// Read the directory in bounded batches. The binding is canonicalized and
	// sorted once at the end (UpdateInputBindingFromEntries), so filesystem
	// read order does not affect the binding SHA or the PlanID.
	for {
		if err := s.ctx.Err(); err != nil {
			return contextError(s.stage, source, err)
		}
		children, rerr := s.readDirBatch(handle, updateInputReadDirBatchSize)
		for _, child := range children {
			if err := s.ctx.Err(); err != nil {
				return contextError(s.stage, source, err)
			}
			name := child.Name()
			childArc := arcPath + "/" + name
			childPath := filepath.Join(source, name)
			if aerr := s.checkPath(childArc, childPath); aerr != nil {
				return aerr
			}
			childRel, perr := safefs.ParseRelativePath(name)
			if perr != nil {
				return s.kindError(childPath, safefs.OutputOther)
			}
			childEntry, ierr := dirStage.Inspect(childRel)
			if ierr != nil {
				if s.stage == "run" {
					return s.changed(childPath, "the input member is unavailable")
				}
				return &Error{Code: CodeSourceChanged, Stage: "plan", Path: childPath, Message: "an update input changed while the plan was computed; re-plan", ExitCode: -1}
			}
			if err := s.checkExpected(childArc, childPath, childEntry, dirID); err != nil {
				return err
			}
			if err := s.chargeEntry(childArc, childPath, childEntry, dirID); err != nil {
				return err
			}
			switch childEntry.Kind {
			case safefs.OutputFile:
				if err := s.scanFile(dirStage, childRel, childArc, childPath, childEntry, dirID); err != nil {
					return err
				}
			case safefs.OutputDir:
				if err := s.scanDir(childRel, childArc, childPath, childEntry, dirID); err != nil {
					return err
				}
			default:
				return s.kindError(childPath, childEntry.Kind)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if s.stage == "run" {
				return s.changed(source, "the input directory is unreadable")
			}
			return &Error{Code: CodeIO, Stage: "source", Path: source, Message: "can't read an update input directory", ExitCode: -1}
		}
		if len(children) == 0 {
			break
		}
	}
	infoAfter, aerr := os.Lstat(source)
	if aerr != nil || infoAfter.Mode()&os.ModeSymlink != 0 || !infoAfter.IsDir() || !os.SameFile(info, infoAfter) || !infoAfter.ModTime().Equal(info.ModTime()) {
		return s.changed(source, "the input directory changed while it was scanned")
	}
	if perr := s.verifyParentPath(source, parentID); perr != nil {
		return perr
	}
	check, checkID, cerr := pinUpdateInputDir(source)
	if cerr != nil || checkID != dirID {
		if check != nil {
			check.Close()
		}
		return s.changed(source, "the input directory was replaced while it was scanned")
	}
	check.Close()
	return nil
}

// digestUpdateInputReader streams one already-verified input handle with the
// shared constant-buffer reader; context cancellation and timeouts keep their
// own codes instead of being reported as a stale plan.
func digestUpdateInputReader(ctx context.Context, r io.Reader, path, stage string) (stagedDigest, *Error) {
	digest, err := digestReader(ctx, r, "an update input")
	if err == nil {
		return digest, nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return stagedDigest{}, &Error{Code: CodeTimeout, Stage: stage, Path: path, Message: "update input verification timed out", ExitCode: -1}
	}
	if errors.Is(err, context.Canceled) {
		return stagedDigest{}, contextError(stage, path, err)
	}
	return stagedDigest{}, &Error{Code: CodeIO, Stage: stage, Path: path, Message: "can't read an update input", ExitCode: -1}
}

// scanUpdateInputs expands and hashes the update input tree. Plan passes a nil
// expected binding to compute and freeze one; Run passes the frozen binding so
// each member is verified before its bytes are read. stage selects Plan
// (SourceChanged) or Run (PlanStale) change errors; ctx and quota errors keep
// their own codes.
func scanUpdateInputs(ctx context.Context, inputs []archive.UpdateInput, limits *resourcebudget.ListingLimits, expected *archive.UpdateInputBinding, stage string) ([]archive.UpdateInputEntry, *Error) {
	return scanUpdateInputsWith(ctx, inputs, limits, expected, stage, nil)
}

// scanUpdateInputsWith is scanUpdateInputs with an optional per-instance batch
// reader for private tests. A nil reader uses the borrowed handle's ReadDir.
func scanUpdateInputsWith(ctx context.Context, inputs []archive.UpdateInput, limits *resourcebudget.ListingLimits, expected *archive.UpdateInputBinding, stage string, readDir func(f *os.File, n int) ([]os.DirEntry, error)) ([]archive.UpdateInputEntry, *Error) {
	meter, merr := newListingMeter(limits)
	if merr != nil {
		return nil, quotaErrorFromBudget(stage, "", merr)
	}
	scan := &updateInputScan{ctx: ctx, stage: stage, meter: meter, out: make([]archive.UpdateInputEntry, 0, len(inputs)*2), readDir: readDir}
	if expected != nil {
		scan.expected = make(map[string]archive.UpdateInputBindingEntry, len(expected.Entries))
		for _, e := range expected.Entries {
			scan.expected[e.Path] = e
		}
	}
	for _, in := range inputs {
		if err := ctx.Err(); err != nil {
			return nil, contextError(stage, in.Source, err)
		}
		if err := scan.scanTop(in); err != nil {
			return nil, err
		}
	}
	return scan.out, nil
}

// updateTopInputEntries picks the top-level entries for the pure plan-time
// structural validation.
func updateTopInputEntries(inputs []archive.UpdateInput, entries []archive.UpdateInputEntry) []archive.UpdateInputEntry {
	byPath := make(map[string]archive.UpdateInputEntry, len(entries))
	for _, e := range entries {
		byPath[e.Path] = e
	}
	out := make([]archive.UpdateInputEntry, 0, len(inputs))
	for _, in := range inputs {
		if e, ok := byPath[in.Path]; ok && e.Source == in.Source {
			out = append(out, e)
		}
	}
	return out
}

func updateStageInputs(spec archive.UpdateSpec, entries []archive.UpdateInputEntry) ([]UpdateStageInput, *Error) {
	byPath := make(map[string]archive.UpdateInputEntry, len(entries))
	for _, e := range entries {
		byPath[e.Path] = e
	}
	out := make([]UpdateStageInput, 0, len(spec.Inputs))
	for _, in := range spec.Inputs {
		e, ok := byPath[in.Path]
		if !ok {
			return nil, &Error{Code: CodeInvalidRequest, Stage: "run", Path: in.Path, Message: "an update input has no expanded entry", ExitCode: -1}
		}
		out = append(out, UpdateStageInput{
			Source: in.Source, Path: in.Path, Size: e.StatSize, HasSize: true,
			MTimeNano: e.MTimeNano, HasMTime: true,
		})
	}
	return out, nil
}

func updateApprovedEntries(raw rawListing, indices []uint32) ([]ApprovedEntry, *Error) {
	byIndex := make(map[uint32]rawItem, len(raw.Items))
	for _, it := range raw.Items {
		byIndex[it.Index] = it
	}
	out := make([]ApprovedEntry, 0, len(indices))
	for _, idx := range indices {
		it, ok := byIndex[idx]
		if !ok {
			return nil, verificationError("verify", "", "a retained old archive index is missing from the inspected listing")
		}
		rel, err := safefs.ParseRelativePath(it.Path)
		if err != nil {
			return nil, verificationError("verify", it.Path, "an old archive entry path is not a safe relative path")
		}
		kind := safefs.OutputFile
		switch {
		case it.IsDirectory:
			kind = safefs.OutputDir
		case it.LinkTarget != "":
			kind = safefs.OutputSymlink
		}
		out = append(out, ApprovedEntry{Index: idx, Path: rel, Kind: kind, LinkTarget: it.LinkTarget})
	}
	return out, nil
}

func updateDecodedMap(tree *stagedTree, approved []ApprovedEntry) (map[uint32]archive.UpdateDecodedEntry, *Error) {
	out := make(map[uint32]archive.UpdateDecodedEntry, len(approved))
	for _, a := range approved {
		e, ok := tree.Entries[a.Path.String()]
		if !ok {
			return nil, verificationError("verify", a.Path.String(), "the old archive decode is missing a retained entry")
		}
		d := archive.UpdateDecodedEntry{Path: a.Path.String()}
		switch e.Kind {
		case safefs.OutputDir:
			d.Directory = true
		case safefs.OutputSymlink:
			d.LinkTarget = e.LinkTarget
		case safefs.OutputFile:
			d.Size = e.Size
			d.CRC32 = e.CRC32
			d.SHA256 = e.SHA256
		default:
			return nil, verificationError("verify", a.Path.String(), "the old archive decode has an unsupported entry kind")
		}
		out[a.Index] = d
	}
	return out, nil
}

func updateOldByIndex(old []archive.UpdateOldEntry) map[uint32]archive.UpdateOldEntry {
	out := make(map[uint32]archive.UpdateOldEntry, len(old))
	for _, e := range old {
		out[e.Index] = e
	}
	return out
}

func updateRetainedBytes(old []archive.UpdateOldEntry, indices []uint32) (int64, *Error) {
	byIndex := updateOldByIndex(old)
	sizes := make([]int64, 0, len(indices))
	for _, idx := range indices {
		e, ok := byIndex[idx]
		if !ok {
			return 0, &Error{Code: CodeInvalidRequest, Stage: "run", Message: "a retained old index is missing from the listing", ExitCode: -1}
		}
		if e.HasSize {
			if e.Size < 0 {
				return 0, &Error{Code: CodeInvalidRequest, Stage: "run", Message: "a retained old entry has a negative size", ExitCode: -1}
			}
			sizes = append(sizes, e.Size)
			continue
		}
		if !e.Directory && e.LinkTarget == "" {
			return 0, &Error{Code: CodeUnsupported, Stage: "run", Path: e.Path, Message: "a retained old file has no declared size; the update budget can not be derived without a bounded decode", ExitCode: -1}
		}
	}
	total, err := resourcebudget.SumInputBytes(sizes)
	if err != nil {
		return 0, &Error{Code: CodeInvalidRequest, Stage: "run", Message: "retained old sizes are invalid", ExitCode: -1}
	}
	return total, nil
}

func updateInputBytes(entries []archive.UpdateInputEntry) (int64, *Error) {
	sizes := make([]int64, 0, len(entries))
	for _, e := range entries {
		if !e.Directory {
			sizes = append(sizes, e.Size)
		}
	}
	total, err := resourcebudget.SumInputBytes(sizes)
	if err != nil {
		return 0, &Error{Code: CodeInvalidRequest, Stage: "run", Message: "update input sizes are invalid", ExitCode: -1}
	}
	return total, nil
}

func (e *Engine) runUpdate(ctx context.Context, plan archive.OperationPlan, opts archive.RunOptions) (result archive.RunResult, err error) {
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
	state := e.planState(plan.PlanID)
	if state == nil || state.listing == nil || state.update == nil {
		return archive.RunResult{}, &Error{Code: CodePlanStale, Stage: "run", Path: firstSourcePath(plan), Message: "plan is stale: its runtime update state is unavailable; re-plan", ExitCode: -1}
	}
	if state.update.advanced {
		return e.runUpdateAdvanced(ctx, plan, opts, state)
	}
	emitPlanWarnings(opts, plan.Warnings)
	if ctx.Err() != nil {
		return canceledRunResult(plan), nil
	}
	runCtx, rolePrompter := withUpdateRunPrompter(ctx, update.SourceEncrypted, false)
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
	r := budget.Policy().MaxRunBytes
	if update.SourceSize <= 0 || update.SourceSize >= r {
		return archive.RunResult{}, quotaErrorFromBudget("run", finalPath, &resourcebudget.BudgetError{Kind: resourcebudget.LimitRunBytes, Limit: r, Value: update.SourceSize})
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
	oldSrc, nfsErr := NewFileSource(oldSnap.path)
	if nfsErr != nil {
		return archive.RunResult{}, redactUpdatePrivateError(nfsErr, "verify", oldSnap.path, finalPath)
	}
	oldRaw, ierr := e.client.inspectRawLimited(runCtx, oldSrc, e.listingLimits())
	if ierr != nil {
		return archive.RunResult{}, redactUpdatePrivateError(ierr, "run", oldSnap.path, finalPath)
	}
	if !sameIndexedListing(state.listing, &oldRaw.Listing) {
		return archive.RunResult{}, &Error{Code: CodePlanStale, Stage: "run", Path: finalPath, Message: "plan is stale: the inspected old archive listing changed; re-plan", ExitCode: -1}
	}
	oldMeta, merr := e.client.ItemMetadata(runCtx, oldSrc, e.listingLimits())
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
	inputEntries, ierr2 := scanUpdateInputs(runCtx, update.Inputs, e.listingLimits(), update.InputBinding, "run")
	if ierr2 != nil {
		if ee := asEngineError(ierr2, "run"); ee.Code == CodeCancelled {
			return canceledRunResult(plan), nil
		}
		return archive.RunResult{}, asEngineError(ierr2, "run")
	}
	if len(update.Inputs) > 0 {
		// Re-verify the freshly hashed real input tree item by item against the
		// frozen plan binding. The frozen binding is never accepted as proof: a
		// mismatch is PlanStale and nothing is staged or published.
		if berr := archive.CheckUpdateInputBinding(update.InputBinding, inputEntries); berr != nil {
			return archive.RunResult{}, &Error{Code: CodePlanStale, Stage: "run", Path: finalPath, Message: "plan is stale: " + berr.Error() + "; re-plan", ExitCode: -1}
		}
	}
	resolved, rerr2 := archive.ResolveUpdate(oldEntries, inputEntries, *update)
	if rerr2 != nil {
		return archive.RunResult{}, updatePlanError("run", finalPath, rerr2)
	}
	retainedBytes, rberr := updateRetainedBytes(oldEntries, resolved.RetainedOld)
	if rberr != nil {
		return archive.RunResult{}, rberr
	}
	inputBytes, iberr := updateInputBytes(inputEntries)
	if iberr != nil {
		return archive.RunResult{}, iberr
	}
	ceilings, cerr := budget.Update(update.SourceSize, retainedBytes, inputBytes)
	if cerr != nil {
		if errors.Is(cerr, resourcebudget.ErrBudget) {
			return archive.RunResult{}, quotaErrorFromBudget("run", finalPath, cerr)
		}
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: finalPath, Message: "the configured resource run policy is invalid", ExitCode: -1}
	}
	// Old decode: the old snapshot O plus the private decode D_old must fit.
	if len(resolved.RetainedOld) > 0 {
		approved, aerr := updateApprovedEntries(oldRaw, resolved.RetainedOld)
		if aerr != nil {
			return archive.RunResult{}, aerr
		}
		decodedTree, derr := e.decodeToPrivateStage(runCtx, oldSrc, approved, &ceilings.OldDecode, e.listingLimits())
		if derr != nil {
			derr = redactUpdatePrivateError(derr, "verify", oldSnap.path, finalPath)
			if errors.Is(derr, context.Canceled) || errors.Is(derr, context.DeadlineExceeded) {
				return writeInterrupted(ctx, plan, derr)
			}
			return archive.RunResult{}, asEngineError(derr, "verify")
		}
		decodedMap, dmerr := updateDecodedMap(decodedTree, approved)
		if dmerr != nil {
			return archive.RunResult{}, dmerr
		}
		if berr := archive.BindUpdateOldContent(&resolved, decodedMap); berr != nil {
			return archive.RunResult{}, verificationError("verify", finalPath, berr.Error())
		}
	}
	if verr := verifyUpdateSnapshot(runCtx, oldSnap, update.SourceSHA256, update.SourceSize); verr != nil {
		return archive.RunResult{}, redactUpdatePrivateError(verr, "verify", oldSnap.path, finalPath)
	}
	properties, perr := e.updatePropertiesFromPlan(plan)
	if perr != nil {
		return archive.RunResult{}, perr
	}
	rel, relErr := safefs.ParseRelativePath(plan.Target.Name)
	if relErr != nil {
		return archive.RunResult{}, &Error{Code: CodeInvalidRequest, Stage: "run", Path: finalPath, Message: "the archive name is not a safe path segment", ExitCode: -1}
	}
	stage, sterr := root.Stage()
	if sterr != nil {
		return archive.RunResult{}, &Error{Code: CodeIO, Stage: "run", Path: plan.Target.Root, Message: "can't create a private staging directory", ExitCode: -1}
	}
	defer func() {
		if stage == nil {
			return
		}
		cleanupErr := cleanupStageForRun(root, stage)
		if cleanupErr == nil {
			return
		}
		warning := cleanupWarning()
		if err == nil {
			result.Warnings = append(result.Warnings, warning)
			emitPlanWarnings(opts, []archive.Warning{warning})
			return
		}
		err = markCleanupIncomplete(err, "; staging cleanup failed")
	}()
	writer, werr := e.startStageWriter(runCtx, stage)
	if werr != nil {
		return writeInterrupted(ctx, plan, werr)
	}
	if !writer.updateToStage {
		_ = writer.Close()
		return archive.RunResult{}, &Error{Code: CodeUnsupported, Stage: "run", Path: finalPath, Message: "the staged update worker does not advertise updateToStage", ExitCode: -1}
	}
	stageInputs, sierr := updateStageInputs(*update, inputEntries)
	if sierr != nil {
		_ = writer.Close()
		return archive.RunResult{}, sierr
	}
	var sres UpdateStageResult
	var opErr error
	func() {
		defer writer.Close()
		sres, opErr = writer.UpdateToStage(runCtx, UpdateToStageInput{
			StageIdentifier: stage.Identity(), Archive: plan.Target.Name, Source: oldSnap.path,
			Format: plan.Format, Mode: update.Mode, Inputs: stageInputs,
			DeleteIndices: append([]uint32(nil), update.DeleteIndices...),
			Renames:       append([]archive.UpdateRename(nil), update.Renames...),
			Comments:      append([]archive.UpdateComment(nil), update.Comments...),
			Properties:    properties, NeedsSourcePassword: update.SourceEncrypted, NeedsNewPassword: false,
			SourceFingerprint: UpdateFingerprint{Size: oldSnap.size, MTimeNano: oldSnap.mtimeNano, HeaderSHA256: oldSnap.headerSHA},
			Limits:            &ceilings.Main,
		}, progressEmitter(opts))
	}()
	emitItemFailures(opts, sres.ItemFailures, finalPath)
	if opErr != nil {
		ee := redactUpdatePrivateError(opErr, "run", oldSnap.path, finalPath)
		if asEngineError(ee, "run").Code == CodeCancelled || sres.Outcome == StageOutcomeCancelled {
			return canceledRunResult(plan), nil
		}
		return archive.RunResult{}, ee
	}
	if sres.Outcome != StageOutcomeSuccess || sres.Receipt == nil {
		return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: finalPath, Message: "the staged update returned no success receipt", ExitCode: -1}
	}
	if sres.Counts.Failures != 0 || len(sres.ItemFailures) != 0 {
		return archive.RunResult{}, verificationError("verify", finalPath, "the staged update reported item failures with a success outcome")
	}
	if ctxErr := runCtx.Err(); ctxErr != nil {
		return writeInterrupted(ctx, plan, ctxErr)
	}
	if verr := verifyUpdateOriginalTarget(runCtx, root, plan); verr != nil {
		return archive.RunResult{}, verr
	}
	if verr := verifyUpdateSnapshot(runCtx, oldSnap, update.SourceSHA256, update.SourceSize); verr != nil {
		return archive.RunResult{}, redactUpdatePrivateError(verr, "verify", oldSnap.path, finalPath)
	}
	tree, terr := listStagedTree(runCtx, stage, e.listingLimits())
	if terr != nil {
		return writeInterrupted(ctx, plan, terr)
	}
	if len(tree.Entries) != 1 || tree.Files != 1 || tree.Dirs != 0 || tree.Links != 0 {
		return archive.RunResult{}, verificationError("verify", finalPath, "the staging tree does not contain exactly one produced archive file")
	}
	staged, ok := tree.Entries[plan.Target.Name]
	if !ok || staged.Kind != safefs.OutputFile {
		return archive.RunResult{}, verificationError("verify", finalPath, "the produced archive is missing from the staging tree")
	}
	stagedEntryInfo, sierr2 := inspectStagedEntry(stage, rel)
	if sierr2 != nil {
		return writeInterrupted(ctx, plan, sierr2)
	}
	if stagedEntryInfo.Kind != safefs.OutputFile || stagedEntryInfo.Size != staged.Size {
		return archive.RunResult{}, verificationError("verify", finalPath, "the produced archive entry does not match the staged tree listing")
	}
	newSnapPath, cleanupNewSnap, snapshotDigest, snapErr := snapshotStagedArchive(runCtx, stage, rel, ceilings.NewSnapshot.TotalBytes)
	if snapErr != nil {
		return writeInterrupted(ctx, plan, snapErr)
	}
	newSnapCleaned := false
	cleanupNewSnapshot := func() error {
		if newSnapCleaned {
			return nil
		}
		if cerr := cleanupNewSnap(); cerr != nil {
			return cerr
		}
		newSnapCleaned = true
		return nil
	}
	defer func() {
		if newSnapCleaned {
			return
		}
		if cerr := cleanupNewSnapshot(); cerr != nil {
			if err == nil {
				err = &Error{Code: CodeIO, Stage: "verify", Path: finalPath, Message: "the private new-archive snapshot could not be removed", ExitCode: -1, CleanupIncomplete: true}
				result = archive.RunResult{}
				return
			}
			err = markCleanupIncomplete(err, "; private new-archive snapshot cleanup failed")
		}
	}()
	if snapshotDigest.Size != stagedEntryInfo.Size {
		return archive.RunResult{}, verificationError("verify", finalPath, "the copied new archive snapshot size differs from the staged archive")
	}
	snapDigest, hderr := digestPath(runCtx, newSnapPath)
	if hderr != nil {
		return writeInterrupted(ctx, plan, hderr)
	}
	if snapDigest != snapshotDigest {
		return archive.RunResult{}, verificationError("verify", finalPath, "the private new-archive snapshot differs from the staged archive")
	}
	reader, rerr3 := e.startReaderClient(runCtx)
	if rerr3 != nil {
		return writeInterrupted(ctx, plan, rerr3)
	}
	if !reader.itemMetadata {
		_ = reader.Close()
		return archive.RunResult{}, &Error{Code: CodeUnsupported, Stage: "verify", Path: finalPath, Message: "the fresh reader worker does not advertise itemMetadata", ExitCode: -1}
	}
	newSrc, nerr := NewFileSource(newSnapPath)
	if nerr != nil {
		_ = reader.Close()
		return archive.RunResult{}, redactPrivatePath(asEngineError(nerr, "verify"), newSnapPath, finalPath)
	}
	var newRaw rawListing
	var newTest TestResult
	var newMeta UpdateMetadata
	var readErr error
	func() {
		defer reader.Close()
		newRaw, readErr = reader.inspectRawLimited(runCtx, newSrc, e.listingLimits())
		if readErr != nil {
			return
		}
		newTest, readErr = reader.Test(runCtx, newSrc, progressEmitter(opts))
		if readErr != nil {
			return
		}
		newMeta, readErr = reader.ItemMetadata(runCtx, newSrc, e.listingLimits())
	}()
	if readErr != nil {
		return writeInterrupted(ctx, plan, redactPrivatePath(asEngineError(readErr, "verify"), newSnapPath, finalPath))
	}
	if newMeta.Summary.Format != string(plan.Format) {
		return archive.RunResult{}, verificationError("verify", finalPath, "new item metadata format does not match the archive format")
	}
	if alerr := validateUpdateMetadataAlignment(newRaw, newMeta); alerr != nil {
		return archive.RunResult{}, alerr
	}
	oldSummary, newSummary := oldMeta.Summary, newMeta.Summary
	if oldSummary.ArchiveCommentState != newSummary.ArchiveCommentState || oldSummary.ArchiveComment != newSummary.ArchiveComment ||
		oldSummary.HasFileTimeType != newSummary.HasFileTimeType || oldSummary.FileTimeType != newSummary.FileTimeType {
		return archive.RunResult{}, verificationError("verify", finalPath, "archive-level metadata changed during the update")
	}
	fc, fcOK := e.writeCaps.Format(plan.Format)
	if !fcOK || !fc.Write {
		return archive.RunResult{}, &Error{Code: CodeUnsupported, Stage: "verify", Path: finalPath, Message: "the plan format is not writable in the verified capability snapshot", ExitCode: -1}
	}
	files, dirs, verr := verifyUpdatedArchive(runCtx, plan, oldRaw, oldMeta, newRaw, newTest, newMeta, resolved, inputEntries, fc.WriteCodecs)
	if verr != nil {
		return archive.RunResult{}, verr
	}
	if cverr := e.verifyUpdatedContent(runCtx, newSnapPath, newRaw, resolved, &ceilings.NewDecode, e.listingLimits()); cverr != nil {
		return archive.RunResult{}, redactPrivatePath(asEngineError(cverr, "verify"), newSnapPath, finalPath)
	}
	afterSnap, hderr2 := digestPath(runCtx, newSnapPath)
	if hderr2 != nil {
		return writeInterrupted(ctx, plan, hderr2)
	}
	if afterSnap != snapshotDigest {
		return archive.RunResult{}, verificationError("verify", finalPath, "the private new-archive snapshot changed during verification")
	}
	afterStage, sderr := digestStagedFile(runCtx, stage, rel)
	if sderr != nil {
		return writeInterrupted(ctx, plan, sderr)
	}
	if afterStage != snapshotDigest {
		return archive.RunResult{}, verificationError("verify", finalPath, "the staged archive changed during verification")
	}
	afterEntry, ierr3 := inspectStagedEntry(stage, rel)
	if ierr3 != nil {
		return writeInterrupted(ctx, plan, ierr3)
	}
	if afterEntry.Kind != safefs.OutputFile || afterEntry.Identity != stagedEntryInfo.Identity || afterEntry.Size != stagedEntryInfo.Size {
		return archive.RunResult{}, verificationError("verify", finalPath, "the produced archive identity changed during verification")
	}
	// Source snapshot cleanup is proven before the commit; both snapshots are
	// released before publishing so no private residue is hidden.
	if cerr := oldSnap.cleanup(); cerr != nil {
		return archive.RunResult{}, &Error{Code: CodeIO, Stage: "verify", Path: finalPath, Message: "the private old-archive snapshot could not be removed", ExitCode: -1, CleanupIncomplete: true}
	}
	if cerr := cleanupNewSnapshot(); cerr != nil {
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
	cr, commitErr := root.Commit(stage, mapping)
	if commitErr != nil {
		ee := commitFailureError(commitErr, commitFailurePath(commitErr, plan.Target.Root))
		published := cr.Files > 0
		if !published {
			published = finalFileMatches(ctx, root, plan.Target.Root, plan.Target.Name, snapshotDigest)
		}
		if !published {
			return archive.RunResult{}, ee
		}
		res := archive.RunResult{
			Status: archive.RunCompletedWithFailures, Files: files, Directories: dirs, Bytes: snapshotDigest.Size,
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
		Status: archive.RunCompleted, Files: files, Directories: dirs, Bytes: snapshotDigest.Size,
		Artifacts: []string{finalPath}, Warnings: copyWarnings(plan.Warnings),
	}
	if verr := result.Validate(); verr != nil {
		return archive.RunResult{}, &Error{Code: CodeEngineProtocol, Stage: "run", Path: finalPath, Message: "the update result is inconsistent", ExitCode: -1}
	}
	return result, nil
}

// updateImplicitDirs returns the strict ancestor directories of the expected
// paths that are not themselves expected entries. The 7z/ZIP output handlers
// materialize these canonical directory entries when an old archive stored a
// nested path without explicit parent records (and when a rename or new input
// creates a parent). They carry no content or user-visible file state, so the
// verifier requires them to be plain, comment-free directories instead of
// treating them as unexpected entries.
func updateImplicitDirs(expected map[string]archive.UpdateExpectedEntry) map[string]struct{} {
	out := make(map[string]struct{})
	for p := range expected {
		for parent := updatePathParent(p); parent != ""; parent = updatePathParent(parent) {
			if _, ok := expected[parent]; ok {
				continue
			}
			out[parent] = struct{}{}
		}
	}
	return out
}

func updatePathParent(p string) string {
	i := strings.LastIndexByte(p, '/')
	if i <= 0 {
		return ""
	}
	return p[:i]
}

// verifyUpdatedArchive checks the fresh new-archive listing, test result and
// item metadata against the expected tree. The worker receipt is only checked
// for operation consistency and never proves content.
func verifyUpdatedArchive(ctx context.Context, plan archive.OperationPlan, oldRaw rawListing, oldMeta UpdateMetadata, newRaw rawListing, newTest TestResult, newMeta UpdateMetadata, resolved archive.UpdateResolved, inputs []archive.UpdateInputEntry, allowedCodecs []archive.Codec) (int, int, *Error) {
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
	seen := make(map[string]struct{}, len(newRaw.Items))
	rawFiles, rawDirs := 0, 0
	explicitSeen := false
	nonEmptyNew := 0
	var explicit archive.Codec
	if plan.Parameters != nil {
		explicit = plan.Parameters.Codec
	}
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
		} else {
			rawFiles++
		}
		if exp.FromOldIndex != nil {
			if item.IsEncrypted != exp.Encrypted {
				return 0, 0, verificationError("verify", item.Path, "a retained old entry changed its encryption state")
			}
			if item.Method != exp.Method {
				return 0, 0, verificationError("verify", item.Path, "a retained old entry changed its compression method")
			}
			if exp.HasSize {
				if !item.HasSize || int64(item.Size) != exp.Size {
					return 0, 0, verificationError("verify", item.Path, "a retained old entry changed its size")
				}
			}
			if exp.HasCRC {
				switch {
				case item.HasCRC:
					if item.CRC != exp.CRC32 {
						return 0, 0, verificationError("verify", item.Path, "a retained old entry changed its CRC")
					}
				case !item.IsEncrypted:
					// Plain encrypted-format indexes may omit a CRC only when
					// the entry is encrypted (for example ZIP AES); a plain
					// entry must keep its CRC. Content is still bound by the
					// independent old/new decodes.
					return 0, 0, verificationError("verify", item.Path, "a retained old entry lost its CRC")
				}
			}
			continue
		}
		if item.IsDirectory || exp.LinkTarget != "" {
			continue
		}
		if !item.HasSize || int64(item.Size) != exp.Size {
			return 0, 0, verificationError("verify", item.Path, "a new archive entry size differs from its input")
		}
		if item.HasCRC {
			if item.CRC != exp.CRC32 {
				return 0, 0, verificationError("verify", item.Path, "a new archive entry CRC differs from its input")
			}
		} else if !item.IsEncrypted {
			return 0, 0, verificationError("verify", item.Path, "a new archive entry has no CRC and is not encrypted")
		}
		if plan.Update.SourceEncrypted {
			if exp.Size > 0 && !item.IsEncrypted {
				return 0, 0, verificationError("verify", item.Path, "a new archive entry is not encrypted although the old archive was encrypted")
			}
		} else if item.IsEncrypted {
			return 0, 0, verificationError("verify", item.Path, "a new archive entry is encrypted although the old archive was not encrypted")
		}
		if strings.TrimSpace(item.Method) == "" {
			return 0, 0, verificationError("verify", item.Path, "a new archive entry has no compression method")
		}
		codec, known := verificationMethodCodec(item.Method)
		if !known {
			return 0, 0, verificationError("verify", item.Path, "a new archive entry uses an unrecognized compression method")
		}
		if codec == "" {
			codec = archive.CodecStore
		}
		if len(allowedCodecs) == 0 {
			if codec != archive.CodecStore {
				return 0, 0, verificationError("verify", item.Path, "the produced archive uses a compressed method for a store-only format")
			}
		} else if !slices.Contains(allowedCodecs, codec) {
			return 0, 0, verificationError("verify", item.Path, fmt.Sprintf("the produced archive uses method %q, which is not offered for %s in this build", item.Method, plan.Format))
		}
		if exp.Size > 0 {
			nonEmptyNew++
			if explicit != "" && codec == explicit {
				explicitSeen = true
			}
		}
	}
	if explicit != "" && nonEmptyNew > 0 && !explicitSeen {
		return 0, 0, verificationError("verify", "", fmt.Sprintf("the produced archive does not use the requested method %q", explicit))
	}
	if newTest.Files != rawFiles || newTest.Folders != rawDirs {
		return 0, 0, verificationError("verify", "", fmt.Sprintf("the Core test counts (%d files, %d directories) do not match the produced archive tree (%d files, %d directories)", newTest.Files, newTest.Folders, rawFiles, rawDirs))
	}
	if verr := verifyUpdatedMetadata(plan, oldRaw, oldMeta, newRaw, newMeta, resolved, inputs); verr != nil {
		return 0, 0, verr
	}
	return rawFiles, rawDirs, nil
}

func verifyUpdatedMetadata(plan archive.OperationPlan, oldRaw rawListing, oldMeta UpdateMetadata, newRaw rawListing, newMeta UpdateMetadata, resolved archive.UpdateResolved, inputs []archive.UpdateInputEntry) *Error {
	_ = oldRaw
	inputByPath := make(map[string]archive.UpdateInputEntry, len(inputs))
	for _, in := range inputs {
		inputByPath[in.Path] = in
	}
	oldItems := make(map[uint32]UpdateMetadataItem, len(oldMeta.Items))
	for _, it := range oldMeta.Items {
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
		m, ok := newItems[item.Index]
		if !ok {
			return verificationError("verify", item.Path, "the produced archive item metadata is missing")
		}
		if m.Path != item.Path {
			return verificationError("verify", item.Path, "the produced archive item metadata path does not match the listing")
		}
		if exp.FromOldIndex != nil {
			oldItem, ok := oldItems[*exp.FromOldIndex]
			if !ok {
				return verificationError("verify", item.Path, "the old archive item metadata is missing")
			}
			// The exact FILETIME value and sub-100ns part never change (no
			// tolerance). Only a proven SDK representation normalization is
			// allowed: a rewritten ZIP entry whose old DOS (2 s) or Unix (1 s)
			// tag is regenerated as windows/100ns with the same value.
			if m.HasMTime != oldItem.HasMTime || m.MTimeFiletime != oldItem.MTimeFiletime || m.MTimeNs100 != oldItem.MTimeNs100 {
				return verificationError("verify", item.Path, fmt.Sprintf("a retained old entry changed its mtime value (old mtime=%d ns100=%d has=%v; new mtime=%d ns100=%d has=%v)", oldItem.MTimeFiletime, oldItem.MTimeNs100, oldItem.HasMTime, m.MTimeFiletime, m.MTimeNs100, m.HasMTime))
			}
			if m.HasTimeType != oldItem.HasTimeType || m.TimeType != oldItem.TimeType || m.MTimePrec != oldItem.MTimePrec {
				if !updateTimeRepresentationNormalized(plan.Format, oldItem, m) {
					return verificationError("verify", item.Path, fmt.Sprintf("a retained old entry changed its time representation (old prec=%d type=%q/%v; new prec=%d type=%q/%v; mtime=%d)", oldItem.MTimePrec, oldItem.TimeType, oldItem.HasTimeType, m.MTimePrec, m.TimeType, m.HasTimeType, m.MTimeFiletime))
				}
			}
			oldPosixHas, oldPosix := updateItemPosix(plan.Format, oldItem)
			newPosixHas, newPosix := updateItemPosix(plan.Format, m)
			if oldPosixHas != newPosixHas || oldPosix != newPosix {
				return verificationError("verify", item.Path, fmt.Sprintf("a retained old entry changed its POSIX mode (old %v/%o; new %v/%o)", oldPosixHas, oldPosix, newPosixHas, newPosix))
			}
			if !updateItemAttribMatches(plan.Format, oldItem, m) {
				return verificationError("verify", item.Path, fmt.Sprintf("a retained old entry changed its raw attribute (old present=%v value=%#x; new present=%v value=%#x)", oldItem.HasAttrib, oldItem.Attrib, m.HasAttrib, m.Attrib))
			}
			if m.CommentState != exp.CommentState || (m.CommentState == archive.MetadataCommentPresent && m.Comment != exp.Comment) {
				return verificationError("verify", item.Path, "a retained old entry comment does not match the expected comment")
			}
			continue
		}
		if m.CommentState != archive.MetadataCommentAbsent && m.CommentState != archive.MetadataCommentUnsupported {
			return verificationError("verify", item.Path, "a new entry unexpectedly carries an item comment")
		}
		if !m.HasMTime {
			return verificationError("verify", item.Path, "a new entry has no mtime metadata")
		}
		inp, ok := inputByPath[exp.Path]
		if !ok {
			return verificationError("verify", item.Path, "a new entry has no matching host input")
		}
		oldTmp := archive.UpdateOldEntry{
			HasMTime: m.HasMTime, MTimeFiletime: m.MTimeFiletime, MTimePrec: m.MTimePrec, MTimeNs100: m.MTimeNs100,
			HasTimeType: m.HasTimeType, TimeType: m.TimeType,
		}
		comp, cerr := archive.CompareUpdateTimes(oldTmp, inp, newMeta.Summary)
		if cerr != nil {
			return verificationError("verify", item.Path, "can't compare the new entry time metadata with its input")
		}
		if comp != 0 {
			return verificationError("verify", item.Path, "the new entry time metadata does not match its input at the handler precision")
		}
	}
	return nil
}

// verifyUpdatedContent decodes the complete produced archive into a private
// verification stage and compares every entry with the expected tree.
func (e *Engine) verifyUpdatedContent(ctx context.Context, snapshotPath string, raw rawListing, resolved archive.UpdateResolved, verifyLimit *StageLimits, listingLimits *resourcebudget.ListingLimits) error {
	expected := resolved.Expected
	implicitDirs := updateImplicitDirs(expected)
	if len(expected) == 0 && len(implicitDirs) == 0 {
		if len(raw.Items) != 0 {
			return verificationError("verify", snapshotPath, "the produced archive has entries although the expected tree is empty")
		}
		return nil
	}
	entries, eerr := approvedEntriesFromRaw(raw)
	if eerr != nil {
		return eerr
	}
	src, ferr := NewFileSource(snapshotPath)
	if ferr != nil {
		return &Error{Code: CodeIO, Stage: "verify", Path: snapshotPath, Message: "the private verification snapshot is unavailable", ExitCode: -1}
	}
	decoded, derr := e.decodeToPrivateStage(ctx, src, entries, verifyLimit, listingLimits)
	if derr != nil {
		return derr
	}
	if decoded == nil {
		return verificationError("verify", "", "the produced archive could not be decoded for content verification")
	}
	if decoded.Links != 0 {
		// Links are allowed for retained old entries, so this check is handled
		// per entry below instead of rejecting them globally.
	}
	paths := make([]string, 0, len(expected)+len(implicitDirs))
	for p := range expected {
		paths = append(paths, p)
	}
	for p := range implicitDirs {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	wantFiles, wantDirs, wantLinks := 0, 0, 0
	for _, p := range paths {
		exp, expectedEntry := expected[p]
		got, ok := decoded.Entries[p]
		if !ok {
			return verificationError("verify", p, "the produced archive is missing an entry from the expected tree")
		}
		if !expectedEntry {
			wantDirs++
			if got.Kind != safefs.OutputDir {
				return verificationError("verify", p, "the decoded archive synthesized parent does not match the expected directory")
			}
			continue
		}
		switch {
		case exp.Directory:
			wantDirs++
			if got.Kind != safefs.OutputDir {
				return verificationError("verify", p, "the decoded archive entry kind differs from the expected directory")
			}
		case exp.LinkTarget != "":
			wantLinks++
			if got.Kind != safefs.OutputSymlink || got.LinkTarget != exp.LinkTarget {
				return verificationError("verify", p, "the decoded archive symbolic link differs from the expected link")
			}
		default:
			wantFiles++
			if got.Kind != safefs.OutputFile {
				return verificationError("verify", p, "the decoded archive entry kind differs from the expected file")
			}
			if got.Size != exp.Size {
				return verificationError("verify", p, fmt.Sprintf("the decoded archive size %d differs from the expected size %d", got.Size, exp.Size))
			}
			if exp.SHA256 == "" || got.SHA256 == "" || exp.SHA256 != got.SHA256 {
				return verificationError("verify", p, "the decoded archive content does not match the expected content")
			}
		}
	}
	for p := range decoded.Entries {
		if _, ok := expected[p]; ok {
			continue
		}
		if _, implicit := implicitDirs[p]; implicit && decoded.Entries[p].Kind == safefs.OutputDir {
			continue
		}
		return verificationError("verify", p, "the produced archive decoded an entry that is not in the expected tree")
	}
	if decoded.Files != wantFiles || decoded.Dirs != wantDirs || decoded.Links != wantLinks {
		return verificationError("verify", "", fmt.Sprintf("the decoded archive tree (%d files, %d links, %d directories) does not match the expected tree (%d files, %d links, %d directories)", decoded.Files, decoded.Links, decoded.Dirs, wantFiles, wantLinks, wantDirs))
	}
	return nil
}

// updateTimeRepresentationNormalized reports whether a rewritten ZIP entry's
// time metadata is the SDK's allowed representation normalization of its old
// item: the exact FILETIME instant is identical (no tolerance), both ns100
// parts are zero, and a DOS (2 s, prec 2) or Unix (1 s, prec 1) tag was
// regenerated as windows/100ns (prec 23) because the entry was rewritten for a
// comment or rename. Only the representation tag and precision move; any
// other type, precision or a different FILETIME is not covered and stays a
// verification failure. 7z keeps its representation and never uses this.
func updateTimeRepresentationNormalized(format archive.Format, oldItem, newItem UpdateMetadataItem) bool {
	if format != archive.FormatZip {
		return false
	}
	if !oldItem.HasMTime || !newItem.HasMTime || oldItem.MTimeFiletime != newItem.MTimeFiletime {
		return false
	}
	if oldItem.MTimeNs100 != 0 || newItem.MTimeNs100 != 0 {
		return false
	}
	if !newItem.HasTimeType || newItem.TimeType != archive.UpdateTimeTypeWindows || newItem.MTimePrec != 23 {
		return false
	}
	if !oldItem.HasTimeType {
		return false
	}
	switch oldItem.TimeType {
	case archive.UpdateTimeTypeDOS:
		return oldItem.MTimePrec == 2
	case archive.UpdateTimeTypeUnix:
		return oldItem.MTimePrec == 1
	}
	return false
}

// updateItemPosix returns the item POSIX mode as the host can verify it. 7z
// metadata has no kpidPosixAttrib; when the negotiated itemAttrib raw value
// carries the 0x8000 Unix-mode flag, st_mode is the high 16 bits. When the raw
// attribute is unknown (worker without itemAttrib, or the property is missing)
// no mode is invented and the metadata own HasPosixMode (false for 7z) stays.
func updateItemPosix(format archive.Format, it UpdateMetadataItem) (bool, uint32) {
	if format == archive.Format7z && it.HasAttrib {
		if it.Attrib&0x8000 != 0 {
			return true, it.Attrib >> 16
		}
		return it.HasPosixMode, it.PosixMode
	}
	return it.HasPosixMode, it.PosixMode
}

// updateItemAttribMatches reports whether the produced 7z item raw kpidAttrib
// is exactly the old item raw attribute: presence must agree and, when both
// are present, the uint32 value must be identical. When neither side carries
// the raw attribute (worker without itemAttrib or property missing) this
// returns true but proves nothing about attributes; callers must not claim
// attribute verification in that case.
func updateItemAttribMatches(format archive.Format, oldItem, newItem UpdateMetadataItem) bool {
	if format != archive.Format7z {
		return true
	}
	if oldItem.HasAttrib != newItem.HasAttrib {
		return false
	}
	if oldItem.HasAttrib && oldItem.Attrib != newItem.Attrib {
		return false
	}
	return true
}
