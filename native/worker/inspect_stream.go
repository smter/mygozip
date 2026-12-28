package main

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Protocol 1 keeps the legacy single-frame inspect response for existing hosts
// and adds paged inspection as new message types. inspectPaged asks the worker
// to iterate archive entries without materializing the whole listing; the
// worker streams bounded inspectPage frames and then a normal done frame that
// carries archive metadata but no inline items.
const (
	inspectPagedFeature = "inspectPaged"
	// stageLimitsFeature is advertised only when the actual staged extract and
	// create seams are implemented by the platform backend. Both handlers build
	// the logical stage ledger from the request Limits and pass it through every
	// output callback before bytes reach the stage; a backend that only accepts
	// the JSON field without that enforcement must not advertise it. Update,
	// when advertised by its own feature, enforces the same ledger in its
	// handler. Protocol capability and writable capability stay separate.
	stageLimitsFeature = "stageLimits"

	// inspectPageTargetBytes bounds the encoded JSON payload of an ordinary
	// page, leaving ample room below maxFrameBytes. A single entry larger than
	// the target is sent alone when its whole page still fits the frame limit;
	// otherwise paging fails instead of truncating or splitting an entry.
	inspectPageTargetBytes   = 1 << 20
	inspectPageOverheadBytes = 256
)

var errInspectStop = errors.New("inspect stream stopped")

// inspectPagedMsg is the protocol 1 additive paged inspect request.
type inspectPagedMsg struct {
	Type string `json:"type"`
	ID   uint64 `json:"id"`
	Path string `json:"path"`
}

// inspectPageMsg is one bounded page of archive entries. Seq starts at 0 and
// increases by one; Count must equal len(Items); Terminal is true only on the
// last page, which is followed by a done frame with the archive metadata.
type inspectPageMsg struct {
	Type     string        `json:"type"`
	ID       uint64        `json:"id"`
	Seq      uint64        `json:"seq"`
	Count    int           `json:"count"`
	Terminal bool          `json:"terminal"`
	Items    []ArchiveItem `json:"items"`
}

// inspectStreamer is implemented by platform backends that can hand entries to
// a callback one at a time instead of building a whole []ArchiveItem. It is an
// optional extension so the old nativeBackend method set stays unchanged.
type inspectStreamer interface {
	inspectStream(path string, bridge Bridge, meta func(*ArchiveInfo) error, item func(ArchiveItem) error) error
}

func supportsInspectPaging() bool {
	_, ok := platformBackend.(inspectStreamer)
	return ok
}

// protocolFeatures is advertised inside the helloAck manifest (not as a new
// helloAck field). Old hosts ignore unknown manifest keys; old workers lack the
// key and keep receiving only the legacy inspect request from new hosts.
func protocolFeatures() []string {
	var features []string
	if supportsInspectPaging() {
		features = append(features, inspectPagedFeature)
	}
	if supportsStagedUpdate() {
		features = append(features, updateToStageFeature)
	}
	if supportsStageLimits() {
		features = append(features, stageLimitsFeature)
	}
	return features
}

// supportsStageLimits reports whether both staged write seams that can carry
// a limits field are implemented by the current platform backend. Their
// handlers always construct the stage ledger from the request Limits; the
// staged updater, when advertised separately, uses the same ledger.
func supportsStageLimits() bool {
	_, extracts := platformBackend.(approvedExtractor)
	_, creates := platformBackend.(stagedCreator)
	return extracts && creates
}

// handleInspectPaged streams entries page by page and finishes with the normal
// done frame. Any failure after pages were sent omits the terminal page and
// reports a non-ok status so a partial listing is never a successful result.
func (s *server) handleInspectPaged(se *session, m *inspectPagedMsg) {
	if msg := absolutePathError("path", m.Path); msg != "" {
		s.reject(m.ID, "invalidRequest", msg)
		return
	}
	if se.cancelled() {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	streamer, ok := platformBackend.(inspectStreamer)
	if !ok {
		s.reject(m.ID, "unsupported", "inspect paging is not available on this platform backend")
		return
	}
	pw := &inspectPageWriter{s: s, se: se, id: m.ID}
	err := streamer.inspectStream(m.Path, se, pw.begin, pw.add)
	if s.writeFailed.Load() {
		return
	}
	if errors.Is(err, errInspectStop) {
		if se.cancelled() {
			s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
			return
		}
		message := "inspect paging stopped"
		if pw.stop != nil {
			message = pw.stop.Error()
		}
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "failed", Message: message})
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
	if err := pw.finish(); err != nil {
		if s.writeFailed.Load() {
			return
		}
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "failed", Message: err.Error()})
		return
	}
	if se.cancelled() {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "cancelled"})
		return
	}
	if pw.meta == nil {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "failed", Message: "inspect returned no archive metadata"})
		return
	}
	if uint64(pw.total) != uint64(pw.meta.ItemCount) {
		s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "failed", Message: "inspect item count changed while listing"})
		return
	}
	meta := *pw.meta
	meta.Items = nil
	s.respond(se, doneMsg{Type: "done", ID: m.ID, Status: "ok", Archive: &meta})
}

type inspectPageWriter struct {
	s     *server
	se    *session
	id    uint64
	seq   uint64
	items []ArchiveItem
	size  int
	total uint64
	meta  *ArchiveInfo
	stop  error
}

func (w *inspectPageWriter) begin(info *ArchiveInfo) error {
	if w.se.cancelled() {
		return errInspectStop
	}
	if info == nil {
		w.stop = errors.New("inspect returned no archive metadata")
		return errInspectStop
	}
	w.meta = info
	return nil
}

func (w *inspectPageWriter) add(item ArchiveItem) error {
	if w.se.cancelled() {
		return errInspectStop
	}
	raw, err := json.Marshal(item)
	if err != nil {
		w.stop = errors.New("an archive item could not be encoded")
		return errInspectStop
	}
	itemSize := len(raw) + 1
	if len(w.items) > 0 && w.size+itemSize > inspectPageTargetBytes {
		if err := w.flush(false); err != nil {
			w.stop = err
			return errInspectStop
		}
	}
	if len(w.items) == 0 && inspectPageOverheadBytes+itemSize > maxFrameBytes {
		w.stop = errors.New("an archive item is too large for a protocol frame")
		return errInspectStop
	}
	w.items = append(w.items, item)
	w.size += itemSize
	w.total++
	return nil
}

func (w *inspectPageWriter) finish() error {
	return w.flush(true)
}

func (w *inspectPageWriter) flush(terminal bool) error {
	items := w.items
	if items == nil {
		items = []ArchiveItem{}
	}
	page := inspectPageMsg{Type: "inspectPage", ID: w.id, Seq: w.seq, Count: len(items), Terminal: terminal, Items: items}
	payload, err := json.Marshal(page)
	if err != nil {
		return fmt.Errorf("inspect page could not be encoded")
	}
	if len(payload) > maxFrameBytes {
		return fmt.Errorf("inspect page exceeds the frame limit")
	}
	if w.s.writeFailed.Load() {
		return errInspectWrite
	}
	if err := w.s.out.writePayload(payload); err != nil {
		w.s.writeFailed.Store(true)
		return errInspectWrite
	}
	w.seq++
	w.items = nil
	w.size = 0
	return nil
}

var errInspectWrite = errors.New("inspect page write failed")
