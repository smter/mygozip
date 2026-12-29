package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"mygozip/internal/benchmark"
	"mygozip/internal/resourcebudget"
)

const (
	protocolVersion = 1
	maxFrameBytes   = 8 << 20
)

// Frames are a 4-byte big-endian length followed by one UTF-8 JSON object.
// The length limit applies in both directions and is reported in the handshake.
var errFrameTooLarge = errors.New("frame length out of range")

func frameErrorCode(err error) string {
	switch {
	case errors.Is(err, errFrameTooLarge):
		return "frameTooLarge"
	case err == io.ErrUnexpectedEOF:
		return "truncatedFrame"
	default:
		return "badFrame"
	}
}

func ReadFrame(r io.Reader, max int) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 || int(n) > max {
		return nil, fmt.Errorf("%w: %d bytes", errFrameTooLarge, n)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		if err == io.EOF {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return buf, nil
}

func WriteFrame(w io.Writer, payload []byte) error {
	if len(payload) == 0 || len(payload) > maxFrameBytes {
		return fmt.Errorf("outgoing frame length %d out of range", len(payload))
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

type protoError struct {
	Code    string
	Message string
}

func (e *protoError) Error() string { return e.Code + ": " + e.Message }

type helloMsg struct {
	Type       string `json:"type"`
	Protocol   int    `json:"protocol"`
	Client     string `json:"client,omitempty"`
	AppVersion string `json:"appVersion,omitempty"`
}

type inspectMsg struct {
	Type string `json:"type"`
	ID   uint64 `json:"id"`
	Path string `json:"path"`
}

type testMsg struct {
	Type string `json:"type"`
	ID   uint64 `json:"id"`
	Path string `json:"path"`
}

// hashMsg asks for streaming hashes of regular files. Inputs are absolute
// paths; directories are walked only when recursive is true and symbolic links
// are never followed. Algorithms are runtime hasher names; an empty list or an
// unknown name is rejected instead of selecting a default.
type hashMsg struct {
	Type       string   `json:"type"`
	ID         uint64   `json:"id"`
	Inputs     []string `json:"inputs"`
	Algorithms []string `json:"algorithms"`
	Recursive  bool     `json:"recursive,omitempty"`
}

type extractMsg struct {
	Type        string `json:"type"`
	ID          uint64 `json:"id"`
	Path        string `json:"path"`
	Destination string `json:"destination"`
}

type propertyMsg struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type createMsg struct {
	Type          string        `json:"type"`
	ID            uint64        `json:"id"`
	Archive       string        `json:"archive"`
	Format        string        `json:"format"`
	Inputs        []string      `json:"inputs"`
	Properties    []propertyMsg `json:"properties,omitempty"`
	NeedsPassword bool          `json:"needsPassword,omitempty"`
}

type approvedEntryMsg struct {
	Index      uint32 `json:"index"`
	Path       string `json:"path"`
	Kind       string `json:"kind"`
	LinkTarget string `json:"linkTarget,omitempty"`
}

type extractApprovedMsg struct {
	Type          string                 `json:"type"`
	ID            uint64                 `json:"id"`
	Path          string                 `json:"path"`
	StageFD       int                    `json:"stageFd"`
	StageIdentity string                 `json:"stageIdentity"`
	Entries       []approvedEntryMsg     `json:"entries"`
	Limits        *resourcebudget.Limits `json:"limits,omitempty"`
}

// createToStageMsg asks the worker to create a new archive inside the
// inherited stage. Archive is a relative path inside that stage; the request
// never carries a filesystem destination for the worker to open.
type createToStageMsg struct {
	Type          string                 `json:"type"`
	ID            uint64                 `json:"id"`
	StageFD       int                    `json:"stageFd"`
	StageIdentity string                 `json:"stageIdentity"`
	Archive       string                 `json:"archive"`
	Format        string                 `json:"format"`
	Inputs        []string               `json:"inputs"`
	Properties    []propertyMsg          `json:"properties"`
	NeedsPassword bool                   `json:"needsPassword,omitempty"`
	Limits        *resourcebudget.Limits `json:"limits,omitempty"`
}

// updateToStageMsg updates an existing archive into a new archive inside the
// inherited stage. The old archive is opened read-only from Source; the new
// archive bytes are written only through the approved output callbacks at
// Archive (a safe path relative to the stage). Passwords are never request
// fields: the worker asks through role-typed prompt frames (sourcePassword
// for the old archive, newPassword for the replacement archive).
type updateFingerprintMsg struct {
	Size         int64  `json:"size"`
	MTimeNano    int64  `json:"mtimeNano"`
	HeaderSHA256 string `json:"headerSha256"`
}

type updateInputMsg struct {
	Source    string `json:"source"`
	Path      string `json:"path"`
	Size      *int64 `json:"size,omitempty"`
	MTimeNano *int64 `json:"mtimeNano,omitempty"`
}

type updateRenameMsg struct {
	Index uint32 `json:"index"`
	Path  string `json:"path"`
}

type updateCommentMsg struct {
	Index   uint32 `json:"index"`
	Comment string `json:"comment"`
}

type updateToStageMsg struct {
	Type                string                 `json:"type"`
	ID                  uint64                 `json:"id"`
	StageFD             int                    `json:"stageFd"`
	StageIdentity       string                 `json:"stageIdentity"`
	Archive             string                 `json:"archive"`
	Source              string                 `json:"source"`
	Format              string                 `json:"format"`
	UpdateMode          string                 `json:"updateMode,omitempty"`
	Inputs              []updateInputMsg       `json:"inputs,omitempty"`
	DeleteIndices       []uint32               `json:"deleteIndices,omitempty"`
	Renames             []updateRenameMsg      `json:"renames,omitempty"`
	Comments            []updateCommentMsg     `json:"comments,omitempty"`
	Properties          []propertyMsg          `json:"properties,omitempty"`
	NeedsSourcePassword bool                   `json:"needsSourcePassword,omitempty"`
	NeedsNewPassword    bool                   `json:"needsNewPassword,omitempty"`
	SourceFingerprint   *updateFingerprintMsg  `json:"sourceFingerprint,omitempty"`
	Limits              *resourcebudget.Limits `json:"limits,omitempty"`
}

// rawEntryRefMsg maps one old archive item index to a safe path inside the
// inherited stage. The worker writes a regular file there (never an OS link),
// even when the old item is stored as a symbolic link in 7z/ZIP.
type rawEntryRefMsg struct {
	Index uint32 `json:"index"`
	Path  string `json:"path"`
}

// rawEntryDecodeMsg decodes selected old item payloads into approved regular
// stage files for host-side SHA/metadata binding. The request carries no
// password field: source passwords are asked through role prompts.
type rawEntryDecodeMsg struct {
	Type                string                 `json:"type"`
	ID                  uint64                 `json:"id"`
	StageFD             int                    `json:"stageFd"`
	StageIdentity       string                 `json:"stageIdentity"`
	Source              string                 `json:"source"`
	Format              string                 `json:"format"`
	Entries             []rawEntryRefMsg       `json:"entries"`
	NeedsSourcePassword bool                   `json:"needsSourcePassword,omitempty"`
	SourceFingerprint   *updateFingerprintMsg  `json:"sourceFingerprint"`
	Limits              *resourcebudget.Limits `json:"limits,omitempty"`
}

// rebuildCopyMsg copies an old archive item subtree (one entry for a file or
// symlink, the directory plus all archived descendants for a directory) to a
// new safe archive path. SourceIndex always refers to the old archive index.
type rebuildCopyMsg struct {
	SourceIndex uint32 `json:"sourceIndex"`
	Path        string `json:"path"`
}

// rebuildToStageMsg rewrites the complete old archive (7z or ZIP) into a new
// archive inside the inherited stage with uniform password/encryption mode
// (keep|none|set), optional delete/rename/copy repair operations, and/or
// method properties. Every old payload is decoded to a numeric-index spool
// and re-encoded as all-newData; no old packed data or old key is reused.
type rebuildToStageMsg struct {
	Type                string                 `json:"type"`
	ID                  uint64                 `json:"id"`
	StageFD             int                    `json:"stageFd"`
	StageIdentity       string                 `json:"stageIdentity"`
	Archive             string                 `json:"archive"`
	Source              string                 `json:"source"`
	Format              string                 `json:"format"`
	PasswordMode        string                 `json:"passwordMode,omitempty"`
	DeleteIndices       []uint32               `json:"deleteIndices,omitempty"`
	Renames             []updateRenameMsg      `json:"renames,omitempty"`
	Copies              []rebuildCopyMsg       `json:"copies,omitempty"`
	Properties          []propertyMsg          `json:"properties,omitempty"`
	NeedsSourcePassword bool                   `json:"needsSourcePassword,omitempty"`
	SourceFingerprint   *updateFingerprintMsg  `json:"sourceFingerprint"`
	Limits              *resourcebudget.Limits `json:"limits,omitempty"`
}

type capabilitiesMsg struct {
	Type string `json:"type"`
	ID   uint64 `json:"id"`
}

// benchmarkMsg runs one codec benchmark against the loaded codecs. It mirrors
// the typed benchmark request and carries no path, user data or password.
type benchmarkMsg struct {
	Type string `json:"type"`
	ID   uint64 `json:"id"`
	benchmark.Request
}

type answerMsg struct {
	Type     string  `json:"type"`
	PromptID uint64  `json:"promptId"`
	Value    *string `json:"value"`
}

type cancelMsg struct {
	Type string `json:"type"`
	ID   uint64 `json:"id,omitempty"`
}

type request struct {
	kind string
	msg  any
}

var allowedKeys = map[string]map[string]bool{
	"hello":           {"type": true, "protocol": true, "client": true, "appVersion": true},
	"inspect":         {"type": true, "id": true, "path": true},
	"test":            {"type": true, "id": true, "path": true},
	"extract":         {"type": true, "id": true, "path": true, "destination": true},
	"extractApproved": {"type": true, "id": true, "path": true, "stageFd": true, "stageIdentity": true, "entries": true, "limits": true},
	"createToStage":   {"type": true, "id": true, "stageFd": true, "stageIdentity": true, "archive": true, "format": true, "inputs": true, "properties": true, "needsPassword": true, "limits": true},
	"updateToStage":   {"type": true, "id": true, "stageFd": true, "stageIdentity": true, "archive": true, "source": true, "format": true, "updateMode": true, "inputs": true, "deleteIndices": true, "renames": true, "comments": true, "properties": true, "needsSourcePassword": true, "needsNewPassword": true, "sourceFingerprint": true, "limits": true},
	"rawEntryDecode":  {"type": true, "id": true, "stageFd": true, "stageIdentity": true, "source": true, "format": true, "entries": true, "needsSourcePassword": true, "sourceFingerprint": true, "limits": true},
	"rebuildToStage":  {"type": true, "id": true, "stageFd": true, "stageIdentity": true, "archive": true, "source": true, "format": true, "passwordMode": true, "deleteIndices": true, "renames": true, "copies": true, "properties": true, "needsSourcePassword": true, "sourceFingerprint": true, "limits": true},
	"create":          {"type": true, "id": true, "archive": true, "format": true, "inputs": true, "properties": true, "needsPassword": true},
	"hash":            {"type": true, "id": true, "inputs": true, "algorithms": true, "recursive": true},
	"capabilities":    {"type": true, "id": true},
	"answer":          {"type": true, "promptId": true, "value": true},
	"cancel":          {"type": true, "id": true},
	"inspectPaged":    {"type": true, "id": true, "path": true},
	"itemMetadata":    {"type": true, "id": true, "path": true, "includeAttrib": true},
	"benchmark":       {"type": true, "id": true, "method": true, "level": true, "dictionaryBytes": true, "threads": true, "iterations": true, "warmupSamples": true, "samples": true, "memoryCapBytes": true, "properties": true},
}

// decodeInbound rejects unknown message types, unknown fields, wrong JSON
// types, and trailing data before any handler sees the message. Requests never
// carry a password field; any such field is rejected here.
func decodeInbound(payload []byte) (any, *protoError) {
	var raw map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(payload))
	if err := dec.Decode(&raw); err != nil {
		return nil, &protoError{"badFrame", "invalid JSON object: " + err.Error()}
	}
	if raw == nil {
		return nil, &protoError{"badFrame", "frame must be a JSON object"}
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, &protoError{"badFrame", "trailing data after JSON object"}
	}
	typeRaw, ok := raw["type"]
	if !ok {
		return nil, &protoError{"badFrame", "missing type"}
	}
	var typ string
	if err := json.Unmarshal(typeRaw, &typ); err != nil {
		return nil, &protoError{"badFrame", "type must be a string"}
	}
	keys, ok := allowedKeys[typ]
	if !ok {
		return nil, &protoError{"unknownMessage", fmt.Sprintf("unknown message type %q", typ)}
	}
	for key := range raw {
		if !keys[key] {
			return nil, &protoError{"unknownField", fmt.Sprintf("field %q is not allowed in %s", key, typ)}
		}
	}
	var target any
	switch typ {
	case "hello":
		target = &helloMsg{}
	case "inspect":
		target = &inspectMsg{}
	case "test":
		target = &testMsg{}
	case "extract":
		target = &extractMsg{}
	case "extractApproved":
		target = &extractApprovedMsg{}
	case "createToStage":
		target = &createToStageMsg{}
	case "updateToStage":
		target = &updateToStageMsg{}
	case "rawEntryDecode":
		target = &rawEntryDecodeMsg{}
	case "rebuildToStage":
		target = &rebuildToStageMsg{}
	case "create":
		target = &createMsg{}
	case "hash":
		target = &hashMsg{}
	case "capabilities":
		target = &capabilitiesMsg{}
	case "answer":
		target = &answerMsg{}
	case "cancel":
		target = &cancelMsg{}
	case "inspectPaged":
		target = &inspectPagedMsg{}
	case "itemMetadata":
		target = &itemMetadataMsg{}
	case "benchmark":
		target = &benchmarkMsg{}
	}
	strict := json.NewDecoder(bytes.NewReader(payload))
	strict.DisallowUnknownFields()
	if err := strict.Decode(target); err != nil {
		return nil, &protoError{"badField", "invalid " + typ + " message: " + err.Error()}
	}
	if err := strict.Decode(&trailing); err != io.EOF {
		return nil, &protoError{"badFrame", "trailing data after JSON object"}
	}
	switch m := target.(type) {
	case *answerMsg:
		if m.PromptID == 0 {
			return nil, &protoError{"badField", "answer requires promptId"}
		}
		return m, nil
	case *cancelMsg:
		return m, nil
	case *helloMsg:
		return m, nil
	default:
		if id := requestID(target); id == 0 {
			return nil, &protoError{"badField", "request requires a non-zero id"}
		}
		return target, nil
	}
}

func requestID(m any) uint64 {
	switch v := m.(type) {
	case *inspectMsg:
		return v.ID
	case *testMsg:
		return v.ID
	case *extractMsg:
		return v.ID
	case *extractApprovedMsg:
		return v.ID
	case *createToStageMsg:
		return v.ID
	case *updateToStageMsg:
		return v.ID
	case *rawEntryDecodeMsg:
		return v.ID
	case *rebuildToStageMsg:
		return v.ID
	case *createMsg:
		return v.ID
	case *hashMsg:
		return v.ID
	case *capabilitiesMsg:
		return v.ID
	case *inspectPagedMsg:
		return v.ID
	case *itemMetadataMsg:
		return v.ID
	case *benchmarkMsg:
		return v.ID
	}
	return 0
}

type limitsMsg struct {
	MaxFrameBytes int `json:"maxFrameBytes"`
}

type helloAckMsg struct {
	Type         string          `json:"type"`
	Protocol     int             `json:"protocol"`
	ABIVersion   uint32          `json:"abiVersion"`
	Manifest     json.RawMessage `json:"manifest"`
	Capabilities *engineCaps     `json:"capabilities"`
	Limits       limitsMsg       `json:"limits"`
}

type promptMsg struct {
	Type     string `json:"type"`
	ID       uint64 `json:"id"`
	PromptID uint64 `json:"promptId"`
	Kind     string `json:"kind"`
	Message  string `json:"message"`
}

type progressMsg struct {
	Type      string `json:"type"`
	ID        uint64 `json:"id"`
	Completed uint64 `json:"completed"`
	Total     uint64 `json:"total"`
	Path      string `json:"path,omitempty"`
}

type itemFailureMsg struct {
	Type    string `json:"type"`
	ID      uint64 `json:"id"`
	Path    string `json:"path,omitempty"`
	Message string `json:"message"`
}

type doneMsg struct {
	Type         string       `json:"type"`
	ID           uint64       `json:"id"`
	Status       string       `json:"status"`
	Message      string       `json:"message,omitempty"`
	FileCount    *uint64      `json:"fileCount,omitempty"`
	FolderCount  *uint64      `json:"folderCount,omitempty"`
	FailureCount *uint64      `json:"failureCount,omitempty"`
	Archive      *archiveInfo `json:"archive,omitempty"`
	Capabilities *engineCaps  `json:"capabilities,omitempty"`
	// UpdateReceipt is present only in responses to updateToStage. Legacy
	// create/extract/test/inspect done frames keep their exact shape.
	UpdateReceipt *updateReceiptMsg `json:"updateReceipt,omitempty"`
	// RebuildReceipt is present only in responses to rebuildToStage.
	RebuildReceipt *rebuildReceiptMsg `json:"rebuildReceipt,omitempty"`
	// Hashes and HashFailures are the typed hash result. A per-item failure keeps
	// status ok so partial honest results are not mistaken for a protocol error.
	Hashes       []hashFileResult `json:"hashes,omitempty"`
	HashFailures []hashFailure    `json:"hashFailures,omitempty"`
	// Metadata is present only in responses to itemMetadata. Legacy
	// inspect/inspectPaged/create/extract/hash done frames keep their exact shape.
	Metadata *metadataSummaryMsg `json:"metadata,omitempty"`
	// Benchmark is present only in responses to benchmark. Legacy done frames
	// keep their exact shape.
	Benchmark *benchmark.Result `json:"benchmark,omitempty"`
}

// updateReceiptMsg is the typed success receipt of updateToStage. It names the
// operation, stage identity and staged archive, echoes the old-source
// fingerprint the worker verified before and after the update, and carries the
// closed item counts. It is not a content-acceptance proof: the host binds the
// decoded old content and new inputs to the new archive itself.
type updateReceiptMsg struct {
	Operation          string `json:"operation"`
	StageIdentity      string `json:"stageIdentity"`
	StagedArchive      string `json:"stagedArchive"`
	SourceSize         int64  `json:"sourceSize"`
	SourceMTimeNano    int64  `json:"sourceMTimeNano"`
	SourceHeaderSHA256 string `json:"sourceHeaderSha256"`
	InputCount         int    `json:"inputCount"`
	UpdateMode         string `json:"updateMode,omitempty"`
}

type errorMsg struct {
	Type    string `json:"type"`
	ID      uint64 `json:"id,omitempty"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// rebuildReceiptMsg is the typed success receipt of rebuildToStage. cipher
// names the effective output encryption (plain, ZipCrypto, AES256 or 7zAES);
// spoolBytes is the total decoded old payload written to the internal spool
// before it was unlinked. Neither is a content proof: the host decodes and
// binds old/new content itself.
type rebuildReceiptMsg struct {
	Operation          string `json:"operation"`
	StageIdentity      string `json:"stageIdentity"`
	StagedArchive      string `json:"stagedArchive"`
	SourceSize         int64  `json:"sourceSize"`
	SourceMTimeNano    int64  `json:"sourceMTimeNano"`
	SourceHeaderSHA256 string `json:"sourceHeaderSha256"`
	OutputItemCount    uint32 `json:"outputItemCount"`
	CopyCount          uint32 `json:"copyCount"`
	PasswordMode       string `json:"passwordMode"`
	Cipher             string `json:"cipher"`
	SpoolBytes         uint64 `json:"spoolBytes"`
}

type frameWriter struct {
	w io.Writer
}

func (fw *frameWriter) writeJSON(v any) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return fw.writePayload(payload)
}

func (fw *frameWriter) writePayload(payload []byte) error {
	if err := WriteFrame(fw.w, payload); err != nil {
		return err
	}
	if f, ok := fw.w.(interface{ Flush() error }); ok {
		return f.Flush()
	}
	return nil
}
