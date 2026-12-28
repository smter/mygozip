package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"unicode/utf8"
)

// Protocol 1 additive item metadata reading. itemMetadata is an independent
// request from legacy inspect and inspectPaged so no existing item frame gains
// a field that an older strict host would reject. The feature is advertised in
// the helloAck manifest protocolFeatures only when the platform backend
// implements the real GetProperty reader below.
const (
	itemMetadataFeature = "itemMetadata"

	// Comment state values shared with the C ABI and the wire. ABSENT means
	// the handler advertises kpidComment but this item has no comment value;
	// UNSUPPORTED means the handler does not advertise it or the value exceeds
	// the text bound; INVALID means the handler advertises it but GetProperty
	// failed, returned an unexpected type, or returned unencodable Unicode. A
	// non-present value is never reported as an empty comment.
	metadataCommentPresent     = "present"
	metadataCommentAbsent      = "absent"
	metadataCommentUnsupported = "unsupported"
	metadataCommentInvalid     = "invalid"

	// itemMetadataMaxTextBytes mirrors NZ_METADATA_MAX_TEXT_BYTES. A path
	// longer than this fails the request; a comment that long or unencodable
	// is reported with state unsupported.
	itemMetadataMaxTextBytes = 1 << 20

	// Keep metadata page JSON (including its wrapper) below the 1 MiB target,
	// while a single entry larger than the target is still sent alone up to
	// the 8 MiB frame hard limit.
	itemMetadataPageTargetBytes   = inspectPageTargetBytes
	itemMetadataPageOverheadBytes = 512
)

// itemMetadataMsg asks for bounded, read-only metadata of every archive item.
type itemMetadataMsg struct {
	Type string `json:"type"`
	ID   uint64 `json:"id"`
	Path string `json:"path"`
}

// itemMetadataItemMsg is one item's raw SDK property values. mtimeFiletime is
// the raw kpidMTime FILETIME tick value; posixMode is kpidPosixAttrib. Comment
// is present only when commentState is "present" (an empty present comment is
// still encoded as an empty JSON string by the pointer field).
type itemMetadataItemMsg struct {
	Index         uint32  `json:"index"`
	Path          string  `json:"path"`
	HasMTime      bool    `json:"hasMTime"`
	MTimeFiletime uint64  `json:"mtimeFiletime"`
	MTimePrec     uint32  `json:"mtimePrec"`
	MTimeNs100    uint32  `json:"mtimeNs100"`
	HasTimeType   bool    `json:"hasTimeType"`
	TimeType      string  `json:"timeType"`
	HasPosixMode  bool    `json:"hasPosixMode"`
	PosixMode     uint32  `json:"posixMode"`
	CommentState  string  `json:"commentState"`
	Comment       *string `json:"comment,omitempty"`
}

// itemMetadataPageMsg is one bounded page. Seq starts at 0 and increases by
// one, Total is the archive item count and must stay constant, Count equals
// len(Items), and Terminal is true only on the last page, which is followed by
// a done frame carrying the metadata summary.
type itemMetadataPageMsg struct {
	Type     string                `json:"type"`
	ID       uint64                `json:"id"`
	Seq      uint64                `json:"seq"`
	Count    int                   `json:"count"`
	Total    uint32                `json:"total"`
	Terminal bool                  `json:"terminal"`
	Items    []itemMetadataItemMsg `json:"items"`
}

// metadataSummaryMsg is attached to a successful itemMetadata done frame only.
type metadataSummaryMsg struct {
	Format              string  `json:"format"`
	ItemCount           uint32  `json:"itemCount"`
	ArchiveCommentState string  `json:"archiveCommentState"`
	ArchiveComment      *string `json:"archiveComment,omitempty"`
	HasFileTimeType     bool    `json:"hasFileTimeType"`
	FileTimeType        string  `json:"fileTimeType"`
}

// ItemMetadata is the backend-neutral per-item result.
type ItemMetadata struct {
	Index         uint32
	Path          string
	MTimeFiletime uint64
	HasMTime      bool
	MTimePrec     uint32
	MTimeNs100    uint32
	HasTimeType   bool
	TimeType      string
	PosixMode     uint32
	HasPosixMode  bool
	CommentState  string
	Comment       string
}

// ArchiveMetadata is the backend-neutral archive result.
type ArchiveMetadata struct {
	Format              string
	ItemCount           uint32
	ArchiveCommentState string
	ArchiveComment      string
	HasFileTimeType     bool
	FileTimeType        string
}

// itemMetadataReader is the optional platform seam behind itemMetadata. A
// backend that implements it must open the archive read-only, call meta once
// before any item, and return items in index order 0..ItemCount-1.
type itemMetadataReader interface {
	itemMetadataStream(path string, bridge Bridge, meta func(*ArchiveMetadata) error, item func(ItemMetadata) error) error
}

var errItemMetadataStop = errors.New("item metadata stream stopped")

// metadataUnsupportedError marks a text or frame bound that cannot be
// represented without truncation. The request fails closed with done status
// "unsupported" and no terminal page.
type metadataUnsupportedError struct{ message string }

func (e *metadataUnsupportedError) Error() string { return e.message }

func metadataUnsupported(format string, args ...any) error {
	return &metadataUnsupportedError{message: fmt.Sprintf(format, args...)}
}

func supportsItemMetadata() bool {
	_, ok := platformBackend.(itemMetadataReader)
	return ok
}

// advertisedProtocolFeatures is the additive feature list used in the helloAck
// manifest. It composes the existing protocolFeatures body so the current
// inspect/update/stage features and their tests are untouched; itemMetadata is
// appended only when the active backend really implements the getter reader.
func advertisedProtocolFeatures() []string {
	features := protocolFeatures()
	if supportsItemMetadata() {
		features = append(features, itemMetadataFeature)
	}
	return features
}

func validMetadataCommentState(state string) bool {
	switch state {
	case metadataCommentPresent, metadataCommentAbsent, metadataCommentUnsupported, metadataCommentInvalid:
		return true
	default:
		return false
	}
}

// metadataTimeTypeName maps NFileTimeType enum values from the SDK
// (kNotDefined=-1, kWindows=0, kUnix=1, kDOS=2, k1ns=3) to stable wire names.
func metadataTimeTypeName(code uint32) string {
	switch code {
	case 0:
		return "windows"
	case 1:
		return "unix"
	case 2:
		return "dos"
	case 3:
		return "1ns"
	default:
		return "unknown"
	}
}

func validMetadataTimeTypeName(name string) bool {
	switch name {
	case "windows", "unix", "dos", "1ns", "unknown":
		return true
	default:
		return false
	}
}

// itemMetadataToMsg validates one backend result against the running index and
// the protocol text rules before it can enter a page. Any violation stops the
// stream without a terminal page.
func itemMetadataToMsg(it ItemMetadata, wantIndex uint32) (itemMetadataItemMsg, error) {
	if it.Index != wantIndex {
		return itemMetadataItemMsg{}, fmt.Errorf("metadata index %d out of order (want %d)", it.Index, wantIndex)
	}
	if !utf8.ValidString(it.Path) {
		return itemMetadataItemMsg{}, errors.New("metadata path is not valid UTF-8")
	}
	if len(it.Path) > itemMetadataMaxTextBytes {
		return itemMetadataItemMsg{}, metadataUnsupported("metadata path exceeds the text limit")
	}
	if it.MTimePrec > 25 {
		return itemMetadataItemMsg{}, fmt.Errorf("metadata mtime precision %d is invalid", it.MTimePrec)
	}
	if it.MTimeNs100 >= 100 {
		return itemMetadataItemMsg{}, fmt.Errorf("metadata mtime sub-100ns value %d is invalid", it.MTimeNs100)
	}
	if it.MTimePrec == 0 && it.MTimeNs100 != 0 {
		return itemMetadataItemMsg{}, errors.New("metadata mtime sub-100ns value requires a precision")
	}
	if it.HasTimeType {
		if !validMetadataTimeTypeName(it.TimeType) {
			return itemMetadataItemMsg{}, fmt.Errorf("metadata time type %q is invalid", it.TimeType)
		}
	} else if it.TimeType != "" {
		return itemMetadataItemMsg{}, errors.New("metadata time type is present without hasTimeType")
	}
	if !validMetadataCommentState(it.CommentState) {
		return itemMetadataItemMsg{}, fmt.Errorf("metadata comment state %q is invalid", it.CommentState)
	}
	msg := itemMetadataItemMsg{
		Index:         it.Index,
		Path:          it.Path,
		HasMTime:      it.HasMTime,
		MTimeFiletime: it.MTimeFiletime,
		MTimePrec:     it.MTimePrec,
		MTimeNs100:    it.MTimeNs100,
		HasTimeType:   it.HasTimeType,
		TimeType:      it.TimeType,
		HasPosixMode:  it.HasPosixMode,
		PosixMode:     it.PosixMode,
		CommentState:  it.CommentState,
	}
	if it.CommentState == metadataCommentPresent {
		if !utf8.ValidString(it.Comment) {
			return itemMetadataItemMsg{}, errors.New("metadata comment is not valid UTF-8")
		}
		if len(it.Comment) > itemMetadataMaxTextBytes {
			return itemMetadataItemMsg{}, metadataUnsupported("metadata comment exceeds the text limit")
		}
		value := it.Comment
		msg.Comment = &value
	} else if it.Comment != "" {
		return itemMetadataItemMsg{}, fmt.Errorf("metadata comment state %q carries a value", it.CommentState)
	}
	return msg, nil
}

func itemMetadataSummary(am *ArchiveMetadata) (*metadataSummaryMsg, error) {
	if am == nil {
		return nil, errors.New("item metadata returned no archive metadata")
	}
	if !validMetadataCommentState(am.ArchiveCommentState) {
		return nil, fmt.Errorf("archive comment state %q is invalid", am.ArchiveCommentState)
	}
	if am.HasFileTimeType {
		if !validMetadataTimeTypeName(am.FileTimeType) {
			return nil, fmt.Errorf("archive file time type %q is invalid", am.FileTimeType)
		}
	} else if am.FileTimeType != "" {
		return nil, errors.New("archive file time type is present without hasFileTimeType")
	}
	summary := &metadataSummaryMsg{
		Format:              am.Format,
		ItemCount:           am.ItemCount,
		ArchiveCommentState: am.ArchiveCommentState,
		HasFileTimeType:     am.HasFileTimeType,
		FileTimeType:        am.FileTimeType,
	}
	if am.ArchiveCommentState == metadataCommentPresent {
		if !utf8.ValidString(am.ArchiveComment) {
			return nil, errors.New("archive comment is not valid UTF-8")
		}
		if len(am.ArchiveComment) > itemMetadataMaxTextBytes {
			return nil, metadataUnsupported("archive comment exceeds the text limit")
		}
		value := am.ArchiveComment
		summary.ArchiveComment = &value
	} else if am.ArchiveComment != "" {
		return nil, fmt.Errorf("archive comment state %q carries a value", am.ArchiveCommentState)
	}
	return summary, nil
}

// handleItemMetadata streams bounded itemMetadataPage frames and finishes with
// a done frame carrying the metadata summary. Any failure or cancellation after
// pages were sent omits the terminal page and reports a non-ok status, so a
// partial listing can never look like a successful result.
func (s *server) handleItemMetadata(se *session, m *itemMetadataMsg) {
	if msg := absolutePathError("path", m.Path); msg != "" {
		s.reject(m.ID, "invalidRequest", msg)
		return
	}
	if se.cancelled() {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	before, lerr := os.Lstat(m.Path)
	if lerr != nil {
		s.reject(m.ID, "invalidRequest", "metadata source can't be read")
		return
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		s.reject(m.ID, "invalidRequest", "metadata source must be a regular file")
		return
	}
	reader, ok := platformBackend.(itemMetadataReader)
	if !ok {
		s.reject(m.ID, "unsupported", "item metadata is not available on this platform backend")
		return
	}
	w := &itemMetadataPageWriter{s: s, se: se, id: m.ID}
	var archiveMeta *ArchiveMetadata
	meta := func(am *ArchiveMetadata) error {
		if se.cancelled() {
			return errItemMetadataStop
		}
		if w.sawMeta {
			w.stop = errors.New("item metadata returned archive metadata twice")
			return errItemMetadataStop
		}
		if am == nil {
			w.stop = errors.New("item metadata returned no archive metadata")
			return errItemMetadataStop
		}
		w.sawMeta = true
		w.total = am.ItemCount
		archiveMeta = am
		return nil
	}
	item := func(it ItemMetadata) error {
		if se.cancelled() {
			return errItemMetadataStop
		}
		if !w.sawMeta {
			w.stop = errors.New("item metadata arrived before archive metadata")
			return errItemMetadataStop
		}
		msg, err := itemMetadataToMsg(it, w.emitted)
		if err != nil {
			w.stop = err
			return errItemMetadataStop
		}
		if err := w.add(msg); err != nil {
			return errItemMetadataStop
		}
		w.emitted++
		return nil
	}
	err := reader.itemMetadataStream(m.Path, se, meta, item)
	if s.writeFailed.Load() {
		return
	}
	if errors.Is(err, errItemMetadataStop) {
		if se.cancelled() {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
			return
		}
		message := "item metadata stopped"
		if w.stop != nil {
			message = w.stop.Error()
		}
		status := "failed"
		var unsupported *metadataUnsupportedError
		if errors.As(w.stop, &unsupported) {
			status = "unsupported"
		}
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: status, Message: message})
		return
	}
	if err != nil {
		var oe *OpenError
		if errors.As(err, &oe) {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: oe.Status.Name(), Message: oe.Message})
		} else {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "failed", Message: err.Error()})
		}
		return
	}
	if se.cancelled() {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	if !w.sawMeta || archiveMeta == nil {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "failed", Message: "item metadata returned no archive metadata"})
		return
	}
	if w.total != archiveMeta.ItemCount {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "failed", Message: "item metadata total changed while listing"})
		return
	}
	if w.emitted != archiveMeta.ItemCount {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "failed", Message: "item metadata count changed while listing"})
		return
	}
	after, aerr := os.Lstat(m.Path)
	if aerr != nil || after.Mode()&os.ModeSymlink != 0 || !after.Mode().IsRegular() ||
		!os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "failed", Message: "metadata source changed while reading"})
		return
	}
	summary, err := itemMetadataSummary(archiveMeta)
	if err != nil {
		// Text-bound failures are a negotiated limitation, not a read error:
		// report unsupported, with no terminal page and no metadata summary.
		status := "failed"
		var unsupported *metadataUnsupportedError
		if errors.As(err, &unsupported) {
			status = "unsupported"
		}
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: status, Message: err.Error()})
		return
	}
	if err := w.flush(true); err != nil {
		if s.writeFailed.Load() {
			return
		}
		status := "failed"
		var unsupported *metadataUnsupportedError
		if errors.As(err, &unsupported) {
			status = "unsupported"
		}
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: status, Message: err.Error()})
		return
	}
	if se.cancelled() {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "ok", Metadata: summary})
}

type itemMetadataPageWriter struct {
	s       *server
	se      *session
	id      uint64
	seq     uint64
	total   uint32
	emitted uint32
	sawMeta bool
	items   []itemMetadataItemMsg
	size    int
	stop    error
}

func (w *itemMetadataPageWriter) add(msg itemMetadataItemMsg) error {
	raw, err := json.Marshal(msg)
	if err != nil {
		w.stop = errors.New("an archive metadata item could not be encoded")
		return errItemMetadataStop
	}
	itemSize := len(raw) + 1
	if len(w.items) > 0 && w.size+itemSize > itemMetadataPageTargetBytes-itemMetadataPageOverheadBytes {
		if err := w.flush(false); err != nil {
			w.stop = err
			return errItemMetadataStop
		}
	}
	if len(w.items) == 0 && itemMetadataPageOverheadBytes+itemSize > maxFrameBytes {
		w.stop = metadataUnsupported("an archive metadata item is too large for a protocol frame")
		return errItemMetadataStop
	}
	w.items = append(w.items, msg)
	w.size += itemSize
	return nil
}

func (w *itemMetadataPageWriter) flush(terminal bool) error {
	items := w.items
	if items == nil {
		items = []itemMetadataItemMsg{}
	}
	page := itemMetadataPageMsg{
		Type:     "itemMetadataPage",
		ID:       w.id,
		Seq:      w.seq,
		Count:    len(items),
		Total:    w.total,
		Terminal: terminal,
		Items:    items,
	}
	payload, err := json.Marshal(page)
	if err != nil {
		return errors.New("item metadata page could not be encoded")
	}
	if len(payload) > maxFrameBytes {
		return metadataUnsupported("item metadata page exceeds the frame limit")
	}
	if w.s.writeFailed.Load() {
		return errors.New("item metadata page write failed")
	}
	// A synchronous write applies host backpressure to the producer.
	if err := w.s.out.writePayload(payload); err != nil {
		w.s.writeFailed.Store(true)
		return errors.New("item metadata page write failed")
	}
	w.seq++
	w.items = nil
	w.size = 0
	return nil
}
