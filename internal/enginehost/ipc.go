package enginehost

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"

	"mygozip/internal/benchmark"
)

// Frames are a 4-byte big-endian length followed by one UTF-8 JSON object.
// Both directions enforce the same limit and reject zero-length, oversized,
// truncated, trailing or unknown-shape frames.
var (
	errFrameTooLarge  = errors.New("frame length out of range")
	errTruncatedFrame = errors.New("truncated frame")
)

func readFrame(r io.Reader, max int) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		if err == io.EOF {
			return nil, io.EOF
		}
		if err == io.ErrUnexpectedEOF {
			return nil, errTruncatedFrame
		}
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 || uint64(n) > uint64(max) {
		return nil, errFrameTooLarge
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil, errTruncatedFrame
		}
		return nil, err
	}
	return buf, nil
}

func writeFrame(w io.Writer, payload []byte, max int) error {
	if len(payload) == 0 || len(payload) > max {
		return errFrameTooLarge
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(payload)))
	if err := writeAll(w, hdr[:]); err != nil {
		return err
	}
	return writeAll(w, payload)
}

func writeAll(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}

func clearBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

func requireEOF(d *json.Decoder) error {
	var extra json.RawMessage
	if err := d.Decode(&extra); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}

type frameKind int

const (
	frameHelloAck frameKind = iota + 1
	frameDone
	frameWorkerError
	framePrompt
	frameProgress
	frameItemFailure
	frameInspectPage
	frameItemMetadataPage
	frameBenchmarkProgress
)

type inboundFrame struct {
	kind      frameKind
	helloAck  *helloAckWire
	done      *doneWire
	workerErr *errorWire
	prompt    *promptWire
	progress  *progressWire
	failure   *itemFailureWire
	page      *inspectPageWire
	metaPage  *itemMetadataPageWire
	benchProg *benchmarkProgressWire
}

type limitsWire struct {
	MaxFrameBytes *int `json:"maxFrameBytes"`
}

type helloAckWire struct {
	Type         string           `json:"type"`
	Protocol     *int             `json:"protocol"`
	ABIVersion   *uint32          `json:"abiVersion"`
	Manifest     json.RawMessage  `json:"manifest"`
	Capabilities *RawCapabilities `json:"capabilities"`
	Limits       *limitsWire      `json:"limits"`
}

type doneWire struct {
	Type           string               `json:"type"`
	ID             *uint64              `json:"id"`
	Status         *string              `json:"status"`
	Message        string               `json:"message"`
	FileCount      *uint64              `json:"fileCount"`
	FolderCount    *uint64              `json:"folderCount"`
	FailureCount   *uint64              `json:"failureCount"`
	Archive        *archiveWire         `json:"archive"`
	Capabilities   *RawCapabilities     `json:"capabilities"`
	Hashes         []hashFileWire       `json:"hashes"`
	HashFailures   []hashFailureWire    `json:"hashFailures"`
	UpdateReceipt  *updateReceiptWire   `json:"updateReceipt"`
	RebuildReceipt *rebuildReceiptWire  `json:"rebuildReceipt"`
	Metadata       *metadataSummaryWire `json:"metadata"`
	Benchmark      *benchmark.Result    `json:"benchmark"`
}

type errorWire struct {
	Type    string  `json:"type"`
	ID      *uint64 `json:"id"`
	Code    *string `json:"code"`
	Message string  `json:"message"`
}

type promptWire struct {
	Type     string  `json:"type"`
	ID       *uint64 `json:"id"`
	PromptID *uint64 `json:"promptId"`
	Kind     *string `json:"kind"`
	Message  string  `json:"message"`
}

type progressWire struct {
	Type      string  `json:"type"`
	ID        *uint64 `json:"id"`
	Completed *uint64 `json:"completed"`
	Total     *uint64 `json:"total"`
	Path      string  `json:"path"`
}

type itemFailureWire struct {
	Type    string  `json:"type"`
	ID      *uint64 `json:"id"`
	Path    string  `json:"path"`
	Message string  `json:"message"`
}

// benchmarkProgressWire is the additive benchmark progress frame. It is a
// separate frame type so the legacy progress frame keeps its exact shape.
type benchmarkProgressWire struct {
	Type      string  `json:"type"`
	ID        *uint64 `json:"id"`
	Phase     *string `json:"phase"`
	Sample    *uint32 `json:"sample"`
	Completed *uint64 `json:"completed"`
	Total     *uint64 `json:"total"`
}

type archiveWire struct {
	Format       string            `json:"format"`
	Method       string            `json:"method"`
	PhysicalSize uint64            `json:"physicalSize"`
	HeadersSize  uint64            `json:"headersSize"`
	BlockCount   uint64            `json:"blockCount"`
	ItemCount    uint32            `json:"itemCount"`
	IsSolid      bool              `json:"isSolid"`
	Items        []archiveItemWire `json:"items"`
}

type archiveItemWire struct {
	Index         uint32  `json:"index"`
	Path          string  `json:"path"`
	Method        string  `json:"method"`
	SymlinkTarget string  `json:"symlinkTarget"`
	Size          uint64  `json:"size"`
	PackedSize    uint64  `json:"packedSize"`
	Modified      float64 `json:"modified"`
	CRC           uint32  `json:"crc"`
	PosixMode     uint32  `json:"posixMode"`
	IsDirectory   bool    `json:"isDirectory"`
	IsEncrypted   bool    `json:"isEncrypted"`
	HasSize       bool    `json:"hasSize"`
	HasPackedSize bool    `json:"hasPackedSize"`
	HasModified   bool    `json:"hasModified"`
	HasCRC        bool    `json:"hasCRC"`
}

func validRawStatus(s RawStatus) bool {
	switch s {
	case RawOK, RawCancelled, RawWrongPassword, RawNotAnArchive, RawUnsupported, RawOutOfMemory, RawIO, RawFailed:
		return true
	}
	return false
}

var frameFields = map[string]map[string]bool{
	"helloAck":          {"type": true, "protocol": true, "abiVersion": true, "manifest": true, "capabilities": true, "limits": true},
	"done":              {"type": true, "id": true, "status": true, "message": true, "fileCount": true, "folderCount": true, "failureCount": true, "archive": true, "capabilities": true, "hashes": true, "hashFailures": true, "updateReceipt": true, "rebuildReceipt": true, "metadata": true, "benchmark": true},
	"error":             {"type": true, "id": true, "code": true, "message": true},
	"prompt":            {"type": true, "id": true, "promptId": true, "kind": true, "message": true},
	"progress":          {"type": true, "id": true, "completed": true, "total": true, "path": true},
	"itemFailure":       {"type": true, "id": true, "path": true, "message": true},
	"inspectPage":       {"type": true, "id": true, "seq": true, "count": true, "terminal": true, "items": true},
	"itemMetadataPage":  {"type": true, "id": true, "seq": true, "count": true, "total": true, "terminal": true, "items": true},
	"benchmarkProgress": {"type": true, "id": true, "phase": true, "sample": true, "completed": true, "total": true},
}

// decodeFrame validates one worker frame without echoing rejected types,
// field names or values. Values that happen to be a password in a malformed
// frame therefore never reach an error message or log.
func decodeFrame(payload []byte) (*inboundFrame, *Error) {
	bad := func(msg string) (*inboundFrame, *Error) {
		return nil, &Error{Code: CodeEngineProtocol, Stage: "frame", Message: msg, ExitCode: -1}
	}
	var raw map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(payload))
	if err := dec.Decode(&raw); err != nil || raw == nil {
		return bad("frame is not a JSON object")
	}
	if err := requireEOF(dec); err != nil {
		return bad("frame has trailing data")
	}
	typeRaw, ok := raw["type"]
	if !ok {
		return bad("frame has no type")
	}
	var typ string
	if err := json.Unmarshal(typeRaw, &typ); err != nil || typ == "" {
		return bad("frame type is invalid")
	}
	fields, ok := frameFields[typ]
	if !ok {
		return bad("frame type is not supported by protocol 1")
	}
	for k := range raw {
		if !fields[k] {
			return bad("frame contains an unsupported field")
		}
	}
	strict := func(v any) *Error {
		d := json.NewDecoder(bytes.NewReader(payload))
		d.DisallowUnknownFields()
		if err := d.Decode(v); err != nil {
			return &Error{Code: CodeEngineProtocol, Stage: "frame", Message: "frame field types are invalid", ExitCode: -1}
		}
		if err := requireEOF(d); err != nil {
			return &Error{Code: CodeEngineProtocol, Stage: "frame", Message: "frame has trailing data", ExitCode: -1}
		}
		return nil
	}
	switch typ {
	case "helloAck":
		w := &helloAckWire{}
		if e := strict(w); e != nil {
			return nil, e
		}
		if w.Protocol == nil || w.ABIVersion == nil || len(w.Manifest) == 0 || w.Capabilities == nil || w.Limits == nil || w.Limits.MaxFrameBytes == nil {
			return bad("helloAck is missing a required field")
		}
		return &inboundFrame{kind: frameHelloAck, helloAck: w}, nil
	case "done":
		w := &doneWire{}
		if e := strict(w); e != nil {
			return nil, e
		}
		if w.ID == nil || *w.ID == 0 || w.Status == nil || !validRawStatus(RawStatus(*w.Status)) {
			return bad("done frame has invalid identity or status")
		}
		return &inboundFrame{kind: frameDone, done: w}, nil
	case "error":
		w := &errorWire{}
		if e := strict(w); e != nil {
			return nil, e
		}
		if w.Code == nil || *w.Code == "" {
			return bad("error frame is missing a code")
		}
		return &inboundFrame{kind: frameWorkerError, workerErr: w}, nil
	case "prompt":
		w := &promptWire{}
		if e := strict(w); e != nil {
			return nil, e
		}
		if w.ID == nil || *w.ID == 0 || w.PromptID == nil || *w.PromptID == 0 || w.Kind == nil || *w.Kind == "" {
			return bad("prompt frame is missing a required field")
		}
		return &inboundFrame{kind: framePrompt, prompt: w}, nil
	case "progress":
		w := &progressWire{}
		if e := strict(w); e != nil {
			return nil, e
		}
		if w.ID == nil || *w.ID == 0 || w.Completed == nil || w.Total == nil {
			return bad("progress frame is missing a required field")
		}
		return &inboundFrame{kind: frameProgress, progress: w}, nil
	case "itemFailure":
		w := &itemFailureWire{}
		if e := strict(w); e != nil {
			return nil, e
		}
		if w.ID == nil || *w.ID == 0 {
			return bad("itemFailure frame is missing a required field")
		}
		return &inboundFrame{kind: frameItemFailure, failure: w}, nil
	case "inspectPage":
		w := &inspectPageWire{}
		if e := strict(w); e != nil {
			return nil, e
		}
		if w.ID == nil || *w.ID == 0 || w.Seq == nil || w.Count == nil || *w.Count < 0 || w.Terminal == nil {
			return bad("inspectPage frame is missing a required field")
		}
		rawItems, ok := raw["items"]
		if !ok || len(bytes.TrimSpace(rawItems)) == 0 || bytes.TrimSpace(rawItems)[0] != '[' {
			return bad("inspectPage frame is missing its items array")
		}
		return &inboundFrame{kind: frameInspectPage, page: w}, nil
	case "itemMetadataPage":
		w := &itemMetadataPageWire{}
		if e := strict(w); e != nil {
			return nil, e
		}
		if w.ID == nil || *w.ID == 0 || w.Seq == nil || w.Count == nil || *w.Count < 0 || w.Total == nil || w.Terminal == nil {
			return bad("itemMetadataPage frame is missing a required field")
		}
		rawItems, ok := raw["items"]
		if !ok || len(bytes.TrimSpace(rawItems)) == 0 || bytes.TrimSpace(rawItems)[0] != '[' {
			return bad("itemMetadataPage frame is missing its items array")
		}
		return &inboundFrame{kind: frameItemMetadataPage, metaPage: w}, nil
	case "benchmarkProgress":
		w := &benchmarkProgressWire{}
		if e := strict(w); e != nil {
			return nil, e
		}
		if w.ID == nil || *w.ID == 0 || w.Phase == nil || w.Sample == nil || w.Completed == nil || w.Total == nil {
			return bad("benchmarkProgress frame is missing a required field")
		}
		if !benchmark.Phase(*w.Phase).Valid() {
			return bad("benchmarkProgress frame has an invalid phase")
		}
		return &inboundFrame{kind: frameBenchmarkProgress, benchProg: w}, nil
	}
	return bad("frame type is not supported by protocol 1")
}
