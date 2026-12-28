package main

import "sync/atomic"

// Status mirrors NZStatus in NanaZipEngine.h.
type Status int

const (
	StatusOK Status = iota
	StatusCancelled
	StatusNotAnArchive
	StatusWrongPassword
	StatusUnsupported
	StatusOutOfMemory
	StatusIO
	StatusFailed
)

func (s Status) Name() string {
	switch s {
	case StatusOK:
		return "ok"
	case StatusCancelled:
		return "cancelled"
	case StatusNotAnArchive:
		return "notAnArchive"
	case StatusWrongPassword:
		return "wrongPassword"
	case StatusUnsupported:
		return "unsupported"
	case StatusOutOfMemory:
		return "outOfMemory"
	case StatusIO:
		return "io"
	default:
		return "failed"
	}
}

// OverwriteAnswer mirrors NZOverwriteAnswer.
type OverwriteAnswer int

const (
	OverwriteYes OverwriteAnswer = iota
	OverwriteYesToAll
	OverwriteNo
	OverwriteNoToAll
	OverwriteAutoRename
	OverwriteCancel
)

type FileStamp struct {
	Size     uint64
	Modified float64
}

// Bridge receives engine callbacks on the thread that called into the engine.
// Password returns ok=false to cancel. Progress returns false to cancel.
type Bridge interface {
	Password() (string, bool)
	Progress(completed, total uint64, path string) bool
	Overwrite(existingPath string, existing FileStamp, incomingPath string, incoming FileStamp) OverwriteAnswer
	Failure(path, message string)
}

type bridgeHolder struct{ Bridge Bridge }

var activeBridge atomic.Pointer[bridgeHolder]

func setActiveBridge(b Bridge) {
	if b == nil {
		activeBridge.Store(nil)
		return
	}
	activeBridge.Store(&bridgeHolder{Bridge: b})
}

func loadBridge() Bridge {
	h := activeBridge.Load()
	if h == nil {
		return nil
	}
	return h.Bridge
}

type OpenError struct {
	Status  Status
	Message string
}

func (e *OpenError) Error() string {
	if e.Message == "" {
		return "engine status " + e.Status.Name()
	}
	return e.Message
}

type Result struct {
	Status       Status
	FileCount    uint64
	FolderCount  uint64
	FailureCount uint64
}

type Property struct {
	Name  string
	Value string
}

type CreateOptions struct {
	Archive  string
	Format   string
	Inputs   []string
	Props    []Property
	Password *string
}

type formatInfo struct {
	Name          string   `json:"name"`
	Extensions    []string `json:"extensions"`
	CanExtract    bool     `json:"canExtract"`
	CanUpdate     bool     `json:"canUpdate"`
	IsHashHandler bool     `json:"isHashHandler"`
	External      bool     `json:"external"`
}

type codecInfo struct {
	Name       string `json:"name"`
	NumStreams uint32 `json:"numStreams"`
	CanEncode  bool   `json:"canEncode"`
	CanDecode  bool   `json:"canDecode"`
	IsFilter   bool   `json:"isFilter"`
}

type hasherInfo struct {
	Name       string `json:"name"`
	DigestSize uint32 `json:"digestSize"`
}

type Capabilities struct {
	Formats []formatInfo `json:"formats"`
	Codecs  []codecInfo  `json:"codecs"`
	Hashers []hasherInfo `json:"hashers"`
}

type engineCaps = Capabilities

type ArchiveItem struct {
	Index         uint32  `json:"index"`
	Path          string  `json:"path"`
	Method        string  `json:"method,omitempty"`
	SymlinkTarget string  `json:"symlinkTarget,omitempty"`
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

type ArchiveInfo struct {
	Format       string        `json:"format"`
	Method       string        `json:"method"`
	PhysicalSize uint64        `json:"physicalSize"`
	HeadersSize  uint64        `json:"headersSize"`
	BlockCount   uint64        `json:"blockCount"`
	ItemCount    uint32        `json:"itemCount"`
	IsSolid      bool          `json:"isSolid"`
	Items        []ArchiveItem `json:"items"`
}

type archiveInfo = ArchiveInfo
