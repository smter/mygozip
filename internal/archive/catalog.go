package archive

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Platform identifies the host operating system a capability snapshot is
// projected for. The product verifies only Windows and macOS; Linux is not a
// verified target and is rejected rather than projected as available.
type Platform string

const (
	PlatformWindows Platform = "windows"
	PlatformMacOS   Platform = "darwin"
)

// Valid reports whether p is one of the verified product platforms.
func (p Platform) Valid() bool { return p == PlatformWindows || p == PlatformMacOS }

// Stage names an engineering verification stage from the product spec.
type Stage string

const (
	StageP0 Stage = "P0"
	StageP1 Stage = "P1"
	StageP2 Stage = "P2"
	StageP3 Stage = "P3"
	StageP4 Stage = "P4"
)

// Valid reports whether s is one of P0..P4.
func (s Stage) Valid() bool {
	switch s {
	case StageP0, StageP1, StageP2, StageP3, StageP4:
		return true
	}
	return false
}

// Gate names one independently verified product gate. A capability or command
// is available only when every gate it requires is verified; the zero
// StageGates verifies nothing, so an unverified build cannot advertise work
// as available by default.
type Gate string

const (
	// GateRead is the P1 read side: a real compiled engine can inspect and test
	// archives (verified against the independent oracle).
	GateRead Gate = "read"
	// GateExtractSafe is the P1 production extraction path. It is separate from
	// GateRead because an engine read spike does not verify SafeFS staging and
	// commit; extraction must stay unavailable until that path passes.
	GateExtractSafe Gate = "extractSafe"
	// GateCreate is the P2 creation path for the original GUI formats.
	GateCreate Gate = "create"
	// GateNativeExtension is the P3 write path for the five extended native
	// handlers (.zst/.br/.lz4/.lz5/.liz) after build, platform and interop
	// verification.
	GateNativeExtension Gate = "nativeExtension"
	// GateHash is the P2 hash/checksum path.
	GateHash Gate = "hash"
	// GateShare is the P2 system-share path on the current platform.
	GateShare Gate = "share"
	// GateSplit is the P2 split-volume creation/read path.
	GateSplit Gate = "split"
	// GateSFX is the P2 SFX generation path (Windows PE target).
	GateSFX Gate = "sfx"
	// GateSplitShare is the P2 split-volume set system-share path. The
	// original E_NOTIMPL applies only to volumes plus email; split output must
	// share the complete successful volume set once verified.
	GateSplitShare Gate = "splitShare"
	// GateSFXShare is the P2 SFX plus system-share path.
	GateSFXShare Gate = "sfxShare"
	// GateModify is the P3 archive-internal modification path.
	GateModify Gate = "modify"
	// GateFileOps is the P3 FileOperations path.
	GateFileOps Gate = "fileOps"
	// GateAppUI is the P3 App/UI command path (menus, bookmarks, views,
	// navigation, task center, settings/help pages).
	GateAppUI Gate = "appUI"
	// GateBenchmark is the P3 app.benchmark path.
	GateBenchmark Gate = "benchmark"
	// GatePlatform is the P4 platform-integration path.
	GatePlatform Gate = "platform"
	// GateVersionControl is the P3 conditional version-control path calling
	// the externally configured 7vc and diff programs.
	GateVersionControl Gate = "versionControl"
)

// Stage returns the engineering stage that verifies g.
func (g Gate) Stage() Stage {
	switch g {
	case GateRead, GateExtractSafe:
		return StageP1
	case GateCreate, GateHash, GateShare, GateSplit, GateSFX, GateSplitShare, GateSFXShare:
		return StageP2
	case GateNativeExtension, GateModify, GateFileOps, GateAppUI, GateBenchmark, GateVersionControl:
		return StageP3
	case GatePlatform:
		return StageP4
	}
	return StageP4
}

// StageGates records which gates are verified for the current build. The zero
// value verifies nothing.
type StageGates map[Gate]bool

// Verified reports whether gate has passed. A nil map verifies nothing.
func (g StageGates) Verified(gate Gate) bool { return g[gate] }

// Source/spec references used by catalog records. Paths are relative to the
// mygozip repository; upstream line numbers refer to NanaZip 7.0.1935.0 as
// recorded in the 04/08 fact tickets.
const (
	srcGUI       = "04 §1/§4; CompressDialog.cpp:115-127,276-361; UpdateGUI.cpp:208-276"
	srcCodecs    = "04 §1-§4; MethodProps.cpp:405-455"
	srcExtension = "04 §3/§4; lead A22; spec §3.1"
	srcRar       = "04 §4; spec §3.1 (RAR/RAR5 read-only)"
)

// FormatGroup separates the dimensions the product must not conflate: the
// original GUI creation formats, the extended native single-file handlers kept
// as validated targets, and read-only handlers.
type FormatGroup string

const (
	FormatGroupGUI       FormatGroup = "gui"
	FormatGroupExtension FormatGroup = "extension"
	FormatGroupReadOnly  FormatGroup = "readOnly"
)

// FormatSourceTruth is the static 04/08 source record for one format. GUI
// exposure, native handler capability and 7z method eligibility are separate
// dimensions: a GUI format is not automatically a 7z method list, and a codec
// registered in the engine does not become an archive format.
type FormatSourceTruth struct {
	Format          Format
	GUIFormat       bool     // listed by the original CompressDialog g_Formats
	GUILevels       LevelSet // original level mask for GUI formats
	GUIMethods      []Codec  // original GUI method choices (ordered)
	ExternalMethods []Codec  // codec candidates appended to the 7z method list
	NativeHandler   bool     // engine source set has a handler for this format
	NativeRead      bool     // handler can read/extract
	NativeWrite     bool     // handler can create/update
	ReadOnly        bool     // product rule: read-only format
	HandlerName     string   // handler name reported by the engine runtime
	// SingleStream marks a raw single-file handler: one stream with exactly one
	// regular-file entry. Container handlers (7z, Zip, Tar, WIM) are false even
	// when they expose no or one selectable method. Read-only formats are false.
	SingleStream bool
	// SingleStreamStoresName marks a raw handler that records the original
	// input basename in the archive itself (gzip FNAME). Other single-stream
	// handlers derive the only entry path from the output archive name; they do
	// not preserve the input name as metadata.
	SingleStreamStoresName bool
	Source                 string // fact citation
}

// CodecSourceTruth is the static source record for one codec. MethodName is
// the value sent in the method property; EngineName is the codec registration
// name reported by the worker runtime. NativeFormat is empty for codecs that
// have no archive handler (Kanzi is a 7z codec candidate only).
type CodecSourceTruth struct {
	Codec         Codec
	EngineName    string
	MethodName    string
	SevenZipGUI   bool     // selectable in the 7z method list (built-in or external)
	SevenZipBuilt bool     // built-in 7z method (not an external codec)
	NativeFormat  Format   // handler format handled by this codec; empty = none
	NativeModule  string   // engine module carrying the codec/handler
	NativeWrite   bool     // native handler supports create/update
	NativeLevels  LevelSet // native handler level domain (empty = not applicable)
	Source        string
}

// Additive codec identifiers used by the source tables. The model's canonical
// codec constants remain the primary names.
const (
	CodecDeflate64 Codec = "Deflate64"
	CodecKanzi     Codec = "Kanzi"
)

func levelSetOf(levels ...CompressionLevel) LevelSet {
	var set LevelSet
	for _, level := range levels {
		set |= LevelSet(1) << level
	}
	return set
}

func levelRange(lo, hi CompressionLevel) LevelSet {
	var set LevelSet
	for level := lo; level <= hi; level++ {
		set |= LevelSet(1) << level
	}
	return set
}

var formatSourceTruths = []FormatSourceTruth{
	{Format: Format7z, GUIFormat: true, GUILevels: levelRange(0, 9), GUIMethods: []Codec{CodecLZMA2, CodecLZMA, CodecPPMd, CodecBZip2}, ExternalMethods: []Codec{CodecZstd, CodecBrotli, CodecLZ4, CodecLZ5, CodecLizard, CodecKanzi}, NativeHandler: true, NativeRead: true, NativeWrite: true, HandlerName: "7z", Source: srcGUI},
	{Format: FormatZip, GUIFormat: true, GUILevels: levelSetOf(0, 1, 3, 5, 7, 9), GUIMethods: []Codec{CodecDeflate, CodecDeflate64, CodecBZip2, CodecLZMA, CodecPPMd}, NativeHandler: true, NativeRead: true, NativeWrite: true, HandlerName: "zip", Source: srcGUI},
	{Format: FormatGZip, GUIFormat: true, GUILevels: levelSetOf(1, 5, 7, 9), GUIMethods: []Codec{CodecDeflate}, NativeHandler: true, NativeRead: true, NativeWrite: true, HandlerName: "gzip", SingleStream: true, SingleStreamStoresName: true, Source: srcGUI + "; GzHandler.cpp kName/FNAME"},
	{Format: FormatBZip2, GUIFormat: true, GUILevels: levelSetOf(1, 3, 5, 7, 9), GUIMethods: []Codec{CodecBZip2}, NativeHandler: true, NativeRead: true, NativeWrite: true, HandlerName: "bzip2", SingleStream: true, Source: srcGUI},
	{Format: FormatXZ, GUIFormat: true, GUILevels: levelRange(1, 9), GUIMethods: []Codec{CodecLZMA2}, NativeHandler: true, NativeRead: true, NativeWrite: true, HandlerName: "xz", SingleStream: true, Source: srcGUI},
	{Format: FormatTar, GUIFormat: true, GUILevels: levelSetOf(0), NativeHandler: true, NativeRead: true, NativeWrite: true, HandlerName: "tar", Source: srcGUI},
	{Format: FormatWim, GUIFormat: true, GUILevels: levelSetOf(0), NativeHandler: true, NativeRead: true, NativeWrite: true, HandlerName: "wim", Source: srcGUI},
	{Format: FormatRar, NativeHandler: true, NativeRead: true, ReadOnly: true, HandlerName: "Rar", Source: srcRar},
	{Format: FormatRar5, NativeHandler: true, NativeRead: true, ReadOnly: true, HandlerName: "Rar5", Source: srcRar},
	{Format: FormatZstd, NativeHandler: true, NativeRead: true, NativeWrite: true, HandlerName: "zstd", SingleStream: true, Source: srcExtension},
	{Format: FormatBrotli, NativeHandler: true, NativeRead: true, NativeWrite: true, HandlerName: "brotli", SingleStream: true, Source: srcExtension + "; brotli raw stream has no magic; Core opens .br/.brotli/.tbr by extension"},
	{Format: FormatLZ4, NativeHandler: true, NativeRead: true, NativeWrite: true, HandlerName: "lz4", SingleStream: true, Source: srcExtension},
	{Format: FormatLZ5, NativeHandler: true, NativeRead: true, NativeWrite: true, HandlerName: "lz5", SingleStream: true, Source: srcExtension},
	{Format: FormatLizard, NativeHandler: true, NativeRead: true, NativeWrite: true, HandlerName: "lizard", SingleStream: true, Source: srcExtension},
}

var codecSourceTruths = []CodecSourceTruth{
	{Codec: CodecStore, EngineName: "Copy", MethodName: "Copy", Source: "04 §1/§2; UpdateGUI.cpp is7z ? 0 : m; Zip Copy aliases Store"},
	{Codec: CodecLZMA, EngineName: "LZMA", MethodName: "LZMA", SevenZipGUI: true, SevenZipBuilt: true, Source: srcCodecs},
	{Codec: CodecLZMA2, EngineName: "LZMA2", MethodName: "LZMA2", SevenZipGUI: true, SevenZipBuilt: true, Source: srcCodecs},
	{Codec: CodecPPMd, EngineName: "PPMD", MethodName: "PPMd", SevenZipGUI: true, SevenZipBuilt: true, Source: srcCodecs},
	{Codec: CodecBZip2, EngineName: "BZip2", MethodName: "BZip2", SevenZipGUI: true, SevenZipBuilt: true, Source: srcCodecs},
	{Codec: CodecDeflate, EngineName: "Deflate", MethodName: "Deflate", Source: srcCodecs + "; SetMethod2 skips Deflate for 7z"},
	{Codec: CodecDeflate64, EngineName: "Deflate64", MethodName: "Deflate64", Source: srcCodecs + "; SetMethod2 skips Deflate64 for 7z"},
	{Codec: CodecZstd, EngineName: "ZSTD", MethodName: "ZSTD", SevenZipGUI: true, NativeFormat: FormatZstd, NativeModule: "NanaZip.Core", NativeWrite: true, NativeLevels: levelRange(0, 9), Source: "04 §3/§4; ZstdEncoder.cpp:79-105; ZstdHandler.cpp"},
	{Codec: CodecBrotli, EngineName: "BROTLI", MethodName: "BROTLI", SevenZipGUI: true, NativeFormat: FormatBrotli, NativeModule: "NanaZip.ZS.Codecs", NativeWrite: true, NativeLevels: levelRange(0, 11), Source: "04 §3/§4; NanaZip.ZS.Codecs Brotli handler; level 0..11"},
	{Codec: CodecLZ4, EngineName: "LZ4", MethodName: "LZ4", SevenZipGUI: true, NativeFormat: FormatLZ4, NativeModule: "NanaZip.ZS.Codecs", NativeWrite: true, NativeLevels: levelRange(1, 12), Source: "04 §3/§4; NanaZip.ZS.Codecs LZ4 handler; level 1..12"},
	{Codec: CodecLZ5, EngineName: "LZ5", MethodName: "LZ5", SevenZipGUI: true, NativeFormat: FormatLZ5, NativeModule: "NanaZip.ZS.Codecs", NativeWrite: true, NativeLevels: levelRange(1, 15), Source: "04 §3/§4; NanaZip.ZS.Codecs LZ5 handler; level 1..15"},
	{Codec: CodecLizard, EngineName: "LIZARD", MethodName: "LIZARD", SevenZipGUI: true, NativeFormat: FormatLizard, NativeModule: "NanaZip.ZS.Codecs", NativeWrite: true, NativeLevels: levelRange(10, 49), Source: "04 §3/§4; NanaZip.ZS.Codecs Lizard handler; level 10..49, level 7 clamped to 10"},
	{Codec: CodecKanzi, EngineName: "KANZI", MethodName: "KANZI", SevenZipGUI: true, NativeModule: "NanaZip.ZS.Codecs", NativeLevels: levelRange(0, 9), Source: "04 §3; lead A22: Kanzi is a 7z codec candidate with no native archive handler"},
}

// FormatProfile is the product-facing format entry. It records which dimensions
// the app offers (GUI baseline plus extension targets), the write gate, the
// methods and encryption it can select, and its product/original defaults.
// Levels are not duplicated here: GUI levels come from FormatSourceTruth and
// extension levels from the native codec record.
type FormatProfile struct {
	Format                    Format
	Group                     FormatGroup
	HandlerName               string
	Readable                  bool
	Writable                  bool
	WriteGate                 Gate
	Methods                   []Codec // selectable write methods in product order; empty = no method choice
	MethodKey                 string  // engine property carrying the selected method (7z: 0; zip etc: m)
	AutoMethod                Codec   // method used when Codec is empty; Store for Tar/Wim
	Encryption                []EncryptionSupport
	EncryptionModeProperty    string     // engine property carrying the encryption mode (zip: em)
	HeaderEncryptionProperty  string     // engine property carrying filename encryption (7z: he)
	ProductDefaultEncryption  Encryption // product default when a password is set (Q13)
	OriginalDefaultEncryption Encryption // NanaZip original default when a password is set
	SplitVolumes              bool       // split-volume creation target; verified by GateSplit
	SFX                       bool       // SFX target; only 7z; verified by GateSFX
	ReadOnly                  bool
	Note                      string
}

var formatProfiles = []FormatProfile{
	{
		Format: Format7z, Group: FormatGroupGUI, HandlerName: "7z", Readable: true, Writable: true, WriteGate: GateCreate,
		Methods:   []Codec{CodecLZMA2, CodecLZMA, CodecPPMd, CodecBZip2, CodecZstd, CodecBrotli, CodecLZ4, CodecLZ5, CodecLizard, CodecKanzi, CodecStore},
		MethodKey: "0", AutoMethod: CodecLZMA2,
		Encryption:                []EncryptionSupport{{Mode: EncryptionAES256, HeaderEncryption: true}},
		HeaderEncryptionProperty:  "he",
		ProductDefaultEncryption:  Encryption{Mode: EncryptionAES256, EncryptHeaders: true},
		OriginalDefaultEncryption: Encryption{Mode: EncryptionAES256},
		SplitVolumes:              true, SFX: true,
		Note: "GUI baseline methods plus external codec candidates; Copy/Store is a level-0-only choice (Auto at Store uses the handler's Copy default).",
	},
	{
		Format: FormatZip, Group: FormatGroupGUI, HandlerName: "zip", Readable: true, Writable: true, WriteGate: GateCreate,
		Methods:   []Codec{CodecDeflate, CodecDeflate64, CodecBZip2, CodecLZMA, CodecPPMd, CodecStore},
		MethodKey: "m", AutoMethod: CodecDeflate,
		Encryption:                []EncryptionSupport{{Mode: EncryptionAES256}, {Mode: EncryptionZipCrypto}},
		EncryptionModeProperty:    "em",
		ProductDefaultEncryption:  Encryption{Mode: EncryptionAES256},
		OriginalDefaultEncryption: Encryption{Mode: EncryptionZipCrypto},
		SplitVolumes:              true,
		Note:                      "Original GUI Zip methods omit ZSTD; ZIP+ZSTD remains an unverified engine path, not advertised as a GUI method.",
	},
	{Format: FormatGZip, Group: FormatGroupGUI, HandlerName: "gzip", Readable: true, Writable: true, WriteGate: GateCreate, Methods: []Codec{CodecDeflate}, MethodKey: "m", AutoMethod: CodecDeflate, Note: "Deflate only; levels 1/5/7/9 include Ultra 9 (no Store)."},
	{Format: FormatBZip2, Group: FormatGroupGUI, HandlerName: "bzip2", Readable: true, Writable: true, WriteGate: GateCreate, Methods: []Codec{CodecBZip2}, MethodKey: "m", AutoMethod: CodecBZip2, Note: "BZip2 only; levels 1/3/5/7/9 include Ultra 9; dictionary is a byte block size."},
	{Format: FormatXZ, Group: FormatGroupGUI, HandlerName: "xz", Readable: true, Writable: true, WriteGate: GateCreate, Methods: []Codec{CodecLZMA2}, MethodKey: "m", AutoMethod: CodecLZMA2, SplitVolumes: false, Note: "LZMA2 only; levels 1..9; no Store(0)."},
	{Format: FormatTar, Group: FormatGroupGUI, HandlerName: "tar", Readable: true, Writable: true, WriteGate: GateCreate, AutoMethod: CodecStore, Note: "Store-only (level 0), no method choice, no compression parameters."},
	{Format: FormatWim, Group: FormatGroupGUI, HandlerName: "wim", Readable: true, Writable: true, WriteGate: GateCreate, AutoMethod: CodecStore, Note: "Store-only (level 0), no method choice, no compression parameters."},
	{Format: FormatRar, Group: FormatGroupReadOnly, HandlerName: "Rar", Readable: true, ReadOnly: true, Note: "Read-only: create/modify unavailable(readOnlyFormat)."},
	{Format: FormatRar5, Group: FormatGroupReadOnly, HandlerName: "Rar5", Readable: true, ReadOnly: true, Note: "Read-only: create/modify unavailable(readOnlyFormat)."},
	{Format: FormatZstd, Group: FormatGroupExtension, HandlerName: "zstd", Readable: true, Writable: true, WriteGate: GateNativeExtension, AutoMethod: CodecZstd, Note: "Extended native handler (.zst); write requires build + platform + interop gate."},
	{Format: FormatBrotli, Group: FormatGroupExtension, HandlerName: "brotli", Readable: true, Writable: true, WriteGate: GateNativeExtension, AutoMethod: CodecBrotli, Note: "Extended native handler (.br); write requires build + platform + interop gate."},
	{Format: FormatLZ4, Group: FormatGroupExtension, HandlerName: "lz4", Readable: true, Writable: true, WriteGate: GateNativeExtension, AutoMethod: CodecLZ4, Note: "Extended native handler (.lz4); write requires build + platform + interop gate."},
	{Format: FormatLZ5, Group: FormatGroupExtension, HandlerName: "lz5", Readable: true, Writable: true, WriteGate: GateNativeExtension, AutoMethod: CodecLZ5, Note: "Extended native handler (.lz5); write requires build + platform + interop gate."},
	{Format: FormatLizard, Group: FormatGroupExtension, HandlerName: "lizard", Readable: true, Writable: true, WriteGate: GateNativeExtension, AutoMethod: CodecLizard, Note: "Extended native handler (.liz); write requires build + platform + interop gate."},
}

// ParameterTier separates original dedicated controls from expert keys that
// the original GUI exposes only through the free-form Parameters box.
type ParameterTier string

const (
	ParameterDedicated ParameterTier = "dedicated"
	ParameterExpert    ParameterTier = "expert"
)

// ParameterValueKind is the typed domain of a parameter value.
type ParameterValueKind string

const (
	ParameterUint          ParameterValueKind = "uint"
	ParameterSize          ParameterValueKind = "size"
	ParameterSizeOrPercent ParameterValueKind = "sizeOrPercent"
	ParameterEnum          ParameterValueKind = "enum"
)

// ParameterUnit is the unit of the engine value. Sizes are always normalized
// to a byte count with a trailing 'b' (for example BZip2 block 900000 ->
// "900000b" and LZMA2 dictionary 64 MiB -> "67108864b"); percent values end
// in '%'. A BZip2 block value and an LZMA2 dictionary are never expressed in
// each other's unit.
type ParameterUnit string

const (
	UnitCount   ParameterUnit = "count"
	UnitBytes   ParameterUnit = "bytes"
	UnitPercent ParameterUnit = "percent"
)

// ParameterSpec describes one compression parameter applicable to a format
// and method. Auto is what happens when the value stays automatic; it is
// per-parameter and never generalized. Min/Max/Step are in engine units and 0
// means unbounded.
type ParameterSpec struct {
	Key          string
	Format       Format
	Codec        Codec // method the parameter applies to; empty = format-level
	Kind         ParameterValueKind
	Unit         ParameterUnit
	Min          int64
	Max          int64
	Step         int64
	Enum         []string
	Auto         AutoState
	DefaultValue string // engine-ready value sent when AutoSendDefault
	Tier         ParameterTier
	Source       string
	Note         string
}

// ParameterPropertyKey maps a canonical parameter key to the engine property
// name for the format and effective method. 7z method-scoped parameters use
// the leading 0 (0d, 0fb, 0pass); Zip and the other single-method formats use
// the bare key (d, fb, pass). Format-level parameters such as memuse, mt and s
// keep their bare key.
func (c *Catalog) ParameterPropertyKey(format Format, key string, method Codec) (string, error) {
	profile, ok := c.FormatProfile(format)
	if !ok {
		return "", fmt.Errorf("%w: unknown format %q", ErrUnsupported, format)
	}
	if method == "" {
		method = profile.AutoMethod
	}
	specs, err := c.ParameterSpecs(format, method)
	if err != nil {
		return "", err
	}
	for _, spec := range specs {
		if spec.Key != key {
			continue
		}
		if spec.Codec != "" && profile.MethodKey == "0" {
			return "0" + key, nil
		}
		return key, nil
	}
	return "", fmt.Errorf("%w: parameter %q does not apply to %s/%s", ErrUnsupported, key, format, method)
}

// MethodProperty returns the engine property selecting codec for format. 7z
// sends 0=<method> (0=LZMA2); Zip and other formats with a method choice send
// m=<method>. Formats without a method property return ErrUnsupported.
func (c *Catalog) MethodProperty(format Format, codec Codec) (Property, error) {
	profile, ok := c.FormatProfile(format)
	if !ok {
		return Property{}, fmt.Errorf("%w: unknown format %q", ErrUnsupported, format)
	}
	if profile.MethodKey == "" {
		return Property{}, fmt.Errorf("%w: format %q has no method property", ErrUnsupported, format)
	}
	truth, ok := c.CodecSourceTruth(codec)
	if !ok {
		return Property{}, fmt.Errorf("%w: unknown method %q", ErrUnsupported, codec)
	}
	return Property{Key: profile.MethodKey, Value: truth.MethodName}, nil
}

// OpenType is one legacy "Open with type" value. The eight values are the
// original kOpenTypes list; the semantics of "*", "#" and "#:e" were not
// verified in the fact tickets, so they stay unverified and unavailable rather
// than being guessed.
type OpenType struct {
	Value    string
	Format   Format
	Verified bool
	Stage    Stage
	Note     string
}

// OpenTypes returns the eight original Open with type values in source order.
func OpenTypes() []OpenType {
	return []OpenType{
		{Value: "", Verified: true, Stage: StageP1, Note: "automatic archive open"},
		{Value: "*", Verified: false, Stage: StageP1, Note: "semantics not verified in 04/08; kept as a target"},
		{Value: "#", Verified: false, Stage: StageP1, Note: "semantics not verified in 04/08; kept as a target"},
		{Value: "#:e", Verified: false, Stage: StageP1, Note: "semantics not verified in 04/08; kept as a target"},
		{Value: "7z", Format: Format7z, Verified: true, Stage: StageP1},
		{Value: "zip", Format: FormatZip, Verified: true, Stage: StageP1},
		{Value: "cab", Format: Format("cab"), Verified: true, Stage: StageP1},
		{Value: "rar", Format: FormatRar, Verified: true, Stage: StageP1},
	}
}

// HashAlgorithm names a hash or checksum command target. The original shell
// exposes seven legacy hash entries; runtime hasher availability comes from
// the engine snapshot, not from this static list.
type HashAlgorithm string

const (
	HashCRC32        HashAlgorithm = "crc32"
	HashCRC64        HashAlgorithm = "crc64"
	HashSHA1         HashAlgorithm = "sha1"
	HashSHA256       HashAlgorithm = "sha256"
	HashAll          HashAlgorithm = "all"
	HashSHA256ToFile HashAlgorithm = "sha256ToFile"
	HashChecksumTest HashAlgorithm = "checksumTest"
)

// Valid reports whether a is one of the seven legacy hash command targets.
func (a HashAlgorithm) Valid() bool {
	_, ok := hashCommandSpecs[a]
	return ok
}

// HashSpec is the catalog's single mapping from a legacy hash command to its
// typed hash mode and runtime hasher names. Hashers are never hard-coded: the
// names below are the runtime names that must exist in the live snapshot.
type HashSpec struct {
	Algorithm  HashAlgorithm
	Mode       HashMode
	Algorithms []HashName // explicit runtime names; empty for All or verification
	All        bool       // digest every hasher present in the live snapshot
}

var hashCommandSpecs = map[HashAlgorithm]HashSpec{
	HashCRC32:        {Algorithm: HashCRC32, Mode: HashModeDigest, Algorithms: []HashName{"CRC32"}},
	HashCRC64:        {Algorithm: HashCRC64, Mode: HashModeDigest, Algorithms: []HashName{"CRC64"}},
	HashSHA1:         {Algorithm: HashSHA1, Mode: HashModeDigest, Algorithms: []HashName{"SHA1"}},
	HashSHA256:       {Algorithm: HashSHA256, Mode: HashModeDigest, Algorithms: []HashName{"SHA256"}},
	HashAll:          {Algorithm: HashAll, Mode: HashModeDigest, All: true},
	HashSHA256ToFile: {Algorithm: HashSHA256ToFile, Mode: HashModeChecksumFile, Algorithms: []HashName{"SHA256"}},
	HashChecksumTest: {Algorithm: HashChecksumTest, Mode: HashModeVerifyChecksum},
}

// HashSpec returns the catalog mapping for one legacy hash command target.
// The returned slice is a copy; callers cannot mutate catalog data.
func (c *Catalog) HashSpec(algorithm HashAlgorithm) (HashSpec, bool) {
	spec, ok := hashCommandSpecs[algorithm]
	if !ok {
		return HashSpec{}, false
	}
	spec.Algorithms = append([]HashName(nil), spec.Algorithms...)
	return spec, true
}

// UpdateMode is one of the original four archive update modes.
type UpdateMode string

const (
	UpdateAddAndReplace UpdateMode = "addAndReplace"
	UpdateUpdateAndAdd  UpdateMode = "updateAndAdd"
	UpdateFreshen       UpdateMode = "freshen"
	UpdateSynchronize   UpdateMode = "synchronize"
)

// UpdateModes returns the four original update modes in source order.
func UpdateModes() []UpdateMode {
	return []UpdateMode{UpdateAddAndReplace, UpdateUpdateAndAdd, UpdateFreshen, UpdateSynchronize}
}

// UpdateMode names the original create/update dialog default.
type UpdateDefault struct {
	Mode     UpdateMode
	PathMode string // relative, full or absolute
}

// ProductDefaults records the confirmed product defaults on the create side.
// They are not engine hard-coded presets: the first-run format/method/level
// come from Q15, ZIP/7z encryption defaults from Q13, and the update/path
// modes are the original defaults (facts/defaults, not Q15 wording).
type ProductDefaults struct {
	FirstFormat               Format
	FirstCodec                Codec
	FirstLevel                CompressionLevel
	UpdateMode                UpdateMode
	PathMode                  string
	ZipEncryption             EncryptionMode // Q13 product default; original is ZipCrypto
	SevenZipEncryptHeaders    bool           // Q13 product default; original is false
	ClaimsDefaultAssociations bool           // Q16: never claims default file associations
}

// ProductDefaults returns the create-side product defaults.
func ProductDefaultsValue() ProductDefaults {
	return ProductDefaults{
		FirstFormat:               Format7z,
		FirstCodec:                CodecLZMA2,
		FirstLevel:                LevelNormal,
		UpdateMode:                UpdateAddAndReplace,
		PathMode:                  "relative",
		ZipEncryption:             EncryptionAES256,
		SevenZipEncryptHeaders:    true,
		ClaimsDefaultAssociations: false,
	}
}

// SFXSupport describes the SFX rule for a format: only 7z may produce an SFX
// archive, the target is a Windows PE executable, and the allowed methods are
// Copy, LZMA, LZMA2 and PPMd.
type SFXSupport struct {
	Supported      bool
	TargetPlatform Platform
	Methods        []Codec
}

// SFXSupportFor returns the SFX rule for format.
func (c *Catalog) SFXSupportFor(format Format) SFXSupport {
	profile, ok := c.FormatProfile(format)
	if !ok || !profile.SFX {
		return SFXSupport{}
	}
	return SFXSupport{Supported: true, TargetPlatform: PlatformWindows, Methods: []Codec{CodecStore, CodecLZMA, CodecLZMA2, CodecPPMd}}
}

// KnownDefault is an informational, source-derived default for an automatic
// parameter at one level. It is display-only: selecting Auto never turns it
// into an explicit value, and it is not a measured result or a contract.
type KnownDefault struct {
	Format   Format
	Codec    Codec // effective method; empty for format-level defaults
	Level    CompressionLevel
	Key      string
	Value    string // engine-ready value
	Unit     ParameterUnit
	Settable bool // false: informational fixed default with no schema parameter
	Basis    string
}

const knownBasis = "source-derived from NanaZip 7.0.1935.0 (04 §2); not benchmarked, display only"

var knownDefaults = []KnownDefault{
	{Format: Format7z, Codec: CodecLZMA2, Level: 5, Key: "d", Value: "33554432b", Unit: UnitBytes, Settable: true, Basis: knownBasis},
	{Format: Format7z, Codec: CodecLZMA2, Level: 5, Key: "fb", Value: "32", Unit: UnitCount, Settable: true, Basis: knownBasis},
	{Format: Format7z, Codec: CodecLZMA2, Level: 5, Key: "s", Value: "8589934592b", Unit: UnitBytes, Settable: true, Basis: knownBasis},
	{Format: Format7z, Codec: CodecLZMA2, Level: 7, Key: "d", Value: "134217728b", Unit: UnitBytes, Settable: true, Basis: knownBasis},
	{Format: Format7z, Codec: CodecLZMA2, Level: 7, Key: "fb", Value: "64", Unit: UnitCount, Settable: true, Basis: knownBasis},
	{Format: Format7z, Codec: CodecLZMA2, Level: 7, Key: "s", Value: "17179869184b", Unit: UnitBytes, Settable: true, Basis: knownBasis},
	{Format: Format7z, Codec: CodecLZMA2, Level: 9, Key: "d", Value: "268435456b", Unit: UnitBytes, Settable: true, Basis: knownBasis},
	{Format: Format7z, Codec: CodecLZMA2, Level: 9, Key: "fb", Value: "64", Unit: UnitCount, Settable: true, Basis: knownBasis},
	{Format: Format7z, Codec: CodecLZMA2, Level: 9, Key: "s", Value: "17179869184b", Unit: UnitBytes, Settable: true, Basis: knownBasis},
	{Format: Format7z, Codec: CodecLZMA, Level: 7, Key: "d", Value: "134217728b", Unit: UnitBytes, Settable: true, Basis: knownBasis},
	{Format: Format7z, Codec: CodecLZMA, Level: 7, Key: "fb", Value: "64", Unit: UnitCount, Settable: true, Basis: knownBasis},
	{Format: Format7z, Codec: CodecLZMA, Level: 7, Key: "s", Value: "4294967296b", Unit: UnitBytes, Settable: true, Basis: knownBasis},
	{Format: Format7z, Codec: CodecPPMd, Level: 7, Key: "mem", Value: "67108864b", Unit: UnitBytes, Settable: true, Basis: knownBasis},
	{Format: Format7z, Codec: CodecPPMd, Level: 7, Key: "o", Value: "16", Unit: UnitCount, Settable: true, Basis: knownBasis},
	{Format: Format7z, Codec: CodecPPMd, Level: 7, Key: "s", Value: "4294967296b", Unit: UnitBytes, Settable: true, Basis: knownBasis},
	{Format: Format7z, Codec: CodecBZip2, Level: 7, Key: "d", Value: "900000b", Unit: UnitBytes, Settable: true, Basis: knownBasis},
	{Format: Format7z, Codec: CodecBZip2, Level: 7, Key: "pass", Value: "2", Unit: UnitCount, Settable: true, Basis: knownBasis},
	{Format: FormatZip, Codec: CodecDeflate, Level: 7, Key: "d", Value: "32768b", Unit: UnitBytes, Settable: false, Basis: knownBasis + "; Deflate window is fixed at 32 KiB"},
	{Format: FormatZip, Codec: CodecDeflate, Level: 7, Key: "fb", Value: "64", Unit: UnitCount, Settable: true, Basis: knownBasis},
	{Format: FormatGZip, Codec: CodecDeflate, Level: 7, Key: "d", Value: "32768b", Unit: UnitBytes, Settable: false, Basis: knownBasis + "; Deflate window is fixed at 32 KiB"},
	{Format: FormatGZip, Codec: CodecDeflate, Level: 7, Key: "fb", Value: "64", Unit: UnitCount, Settable: true, Basis: knownBasis},
	{Format: FormatBZip2, Codec: CodecBZip2, Level: 7, Key: "d", Value: "900000b", Unit: UnitBytes, Settable: true, Basis: knownBasis},
	{Format: FormatBZip2, Codec: CodecBZip2, Level: 7, Key: "pass", Value: "2", Unit: UnitCount, Settable: true, Basis: knownBasis},
	{Format: FormatXZ, Codec: CodecLZMA2, Level: 7, Key: "d", Value: "134217728b", Unit: UnitBytes, Settable: true, Basis: knownBasis},
	{Format: FormatXZ, Codec: CodecLZMA2, Level: 7, Key: "fb", Value: "64", Unit: UnitCount, Settable: true, Basis: knownBasis},
	{Format: FormatXZ, Codec: CodecLZMA2, Level: 7, Key: "s", Value: "268435456b", Unit: UnitBytes, Settable: true, Basis: knownBasis + "; UI display value"},
}

// RuntimeFormat mirrors one format record reported by the engine worker.
type RuntimeFormat struct {
	Name          string   `json:"name"`
	Extensions    []string `json:"extensions,omitempty"`
	CanExtract    bool     `json:"canExtract"`
	CanUpdate     bool     `json:"canUpdate"`
	IsHashHandler bool     `json:"isHashHandler"`
	External      bool     `json:"external"`
}

// RuntimeCodec mirrors one codec record reported by the engine worker.
type RuntimeCodec struct {
	Name       string `json:"name"`
	NumStreams uint32 `json:"numStreams"`
	CanEncode  bool   `json:"canEncode"`
	CanDecode  bool   `json:"canDecode"`
	IsFilter   bool   `json:"isFilter"`
}

// RuntimeHasher mirrors one hasher record reported by the engine worker.
type RuntimeHasher struct {
	Name       string `json:"name"`
	DigestSize uint32 `json:"digestSize"`
}

// RuntimeSnapshot is the live capability metadata reported by a compiled
// engine worker. Counts and names are never hard-coded: the catalog intersects
// this snapshot with its source profiles and gates.
type RuntimeSnapshot struct {
	Formats []RuntimeFormat `json:"formats"`
	Codecs  []RuntimeCodec  `json:"codecs"`
	Hashers []RuntimeHasher `json:"hashers"`
}

// HasHasher reports whether the compiled runtime includes the named hasher
// (case-insensitive).
func (r RuntimeSnapshot) HasHasher(name string) bool {
	for _, hasher := range r.Hashers {
		if strings.EqualFold(hasher.Name, name) {
			return true
		}
	}
	return false
}

// FormatForRuntimeName maps an engine-reported format name to the model's
// stable lowercase format identifier. Runtime handler names are capitalized
// (Rar, Rar5) or extension-oriented (zstd -> zst), and some extra read-only
// handlers report friendly names with spaces or parentheses (for example
// ".NET Single File Application"); the mapping is explicit so unknown friendly
// names fail closed instead of being guessed. A well-formed raw token that is
// not aliased keeps its lowercase spelling.
func FormatForRuntimeName(name string) (Format, bool) {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return "", false
	}
	switch lower {
	case "zstd", "zst":
		return FormatZstd, true
	case "brotli", "br":
		return FormatBrotli, true
	case "lizard", "liz":
		return FormatLizard, true
	case "lz4":
		return FormatLZ4, true
	case "lz5":
		return FormatLZ5, true
	case "rar":
		return FormatRar, true
	case "rar5":
		return FormatRar5, true
	case ".electron archive (asar)", "asar":
		return Format("asar"), true
	case ".net single file application", "dotnet":
		return Format("dotnet"), true
	case "linear executable (le)", "le":
		return Format("le"), true
	case "new executable (ne)", "ne":
		return Format("ne"), true
	case "package resource index (pri)", "pri":
		return Format("pri"), true
	case "webassembly (wasm)", "wasm":
		return Format("wasm"), true
	case "windows registry hive", "registry":
		return Format("registry"), true
	}
	format := Format(lower)
	if !format.Valid() {
		return "", false
	}
	return format, true
}

// ProjectInput is the runtime input used to project the static catalog into a
// live capability snapshot: the compiled engine runtime, the build identity,
// the host platform and the verified stage gates.
type ProjectInput struct {
	SnapshotID string
	Build      BuildInfo
	Platform   Platform
	Runtime    RuntimeSnapshot
	Gates      StageGates
}

// ProjectCapabilities intersects the static catalog with the compiled runtime
// metadata, platform and verified gates. A format, method or level that is not
// both in the catalog and present in the compiled runtime is omitted; a write
// also needs its stage gate. Unknown runtime formats appear as read-only when
// GateRead is verified. Formats absent from the runtime are never advertised.
// SupportsSafeExtract is projected from the same runtime extractability plus
// the verified read and safe-extraction gates; it is independent of write or
// create capability.
func ProjectCapabilities(in ProjectInput) (Capabilities, error) {
	build := in.Build
	if build.Protocol == 0 {
		build.Protocol = 1
	}
	if err := build.Validate(); err != nil {
		return Capabilities{}, fmt.Errorf("project capabilities: %w", err)
	}
	if in.SnapshotID == "" {
		return Capabilities{}, fmt.Errorf("%w: capability snapshot id is empty", ErrInvalid)
	}
	if !in.Platform.Valid() {
		return Capabilities{}, fmt.Errorf("%w: platform %q is not a verified product platform", ErrUnsupported, in.Platform)
	}
	capByFormat := map[Format]*FormatCapability{}
	add := func(fc FormatCapability) {
		if existing, ok := capByFormat[fc.Format]; ok {
			existing.Read = existing.Read || fc.Read
			existing.Write = existing.Write || fc.Write
			existing.WriteLevels |= fc.WriteLevels
			for _, codec := range fc.WriteCodecs {
				if !containsCodec(existing.WriteCodecs, codec) {
					existing.WriteCodecs = append(existing.WriteCodecs, codec)
				}
			}
			for _, enc := range fc.WriteEncryption {
				if _, found := findEncryptionSupport(existing.WriteEncryption, enc.Mode); !found {
					existing.WriteEncryption = append(existing.WriteEncryption, enc)
				}
			}
			return
		}
		copyFC := fc
		copyFC.WriteCodecs = append([]Codec(nil), fc.WriteCodecs...)
		copyFC.WriteEncryption = append([]EncryptionSupport(nil), fc.WriteEncryption...)
		capByFormat[fc.Format] = &copyFC
	}
	runtimeFormats := map[Format]RuntimeFormat{}
	supportsSafeExtract := false
	for _, rf := range in.Runtime.Formats {
		if rf.IsHashHandler {
			continue
		}
		f, ok := FormatForRuntimeName(rf.Name)
		if !ok {
			continue
		}
		if _, dup := runtimeFormats[f]; dup {
			continue
		}
		runtimeFormats[f] = rf
	}
	for f, rf := range runtimeFormats {
		profile, hasProfile := catalogFormatProfile(f)
		fc := FormatCapability{Format: f}
		if in.Gates.Verified(GateRead) && rf.CanExtract {
			fc.Read = true
			if in.Gates.Verified(GateExtractSafe) {
				supportsSafeExtract = true
			}
		}
		if hasProfile && profile.Writable && rf.CanUpdate && in.Gates.Verified(profile.WriteGate) {
			if writeMethods := compiledMethods(profile, in.Runtime); writeMethods != nil {
				levels, _ := catalogWriteLevels(f)
				fc.Write = true
				fc.WriteLevels = levels
				fc.WriteCodecs = writeMethods
				fc.WriteEncryption = append([]EncryptionSupport(nil), profile.Encryption...)
			}
		}
		if fc.Read || fc.Write {
			add(fc)
		}
	}
	formats := make([]FormatCapability, 0, len(capByFormat))
	for _, fc := range capByFormat {
		formats = append(formats, *fc)
	}
	sort.Slice(formats, func(i, j int) bool { return formats[i].Format < formats[j].Format })
	// Hashers are the live runtime's compiled hashers, projected without a static
	// table. Extra modules can raise the count later, so no 17/47 constant is
	// assumed here; malformed or duplicate records are ignored rather than
	// fabricating support.
	hashers := make([]RuntimeHasher, 0, len(in.Runtime.Hashers))
	seenHashers := make(map[string]struct{}, len(in.Runtime.Hashers))
	for _, h := range in.Runtime.Hashers {
		if !HashName(h.Name).Valid() || h.DigestSize == 0 || h.DigestSize > 128 {
			continue
		}
		key := strings.ToLower(h.Name)
		if _, dup := seenHashers[key]; dup {
			continue
		}
		seenHashers[key] = struct{}{}
		hashers = append(hashers, RuntimeHasher{Name: h.Name, DigestSize: h.DigestSize})
	}
	sort.Slice(hashers, func(i, j int) bool {
		a, b := strings.ToLower(hashers[i].Name), strings.ToLower(hashers[j].Name)
		if a != b {
			return a < b
		}
		return hashers[i].Name < hashers[j].Name
	})
	result := Capabilities{SnapshotID: in.SnapshotID, Build: build, Formats: formats, Hashers: hashers, SupportsSafeExtract: supportsSafeExtract}
	if err := result.Validate(); err != nil {
		return Capabilities{}, fmt.Errorf("project capabilities: %w", err)
	}
	return result, nil
}

// compiledMethods returns the selectable write methods for a format whose
// encoders are present in the runtime, or nil when the format cannot write in
// this build. Formats without a method choice return an empty non-nil slice
// after checking their implicit codec.
func compiledMethods(profile FormatProfile, runtime RuntimeSnapshot) []Codec {
	runtimeHasEncode := func(codec Codec) bool {
		truth, ok := catalogCodecSourceTruth(codec)
		if !ok {
			return false
		}
		for _, rc := range runtime.Codecs {
			if strings.EqualFold(rc.Name, truth.EngineName) {
				return rc.CanEncode && !rc.IsFilter && rc.NumStreams == 1
			}
		}
		return false
	}
	if len(profile.Methods) == 0 {
		if profile.AutoMethod == CodecStore {
			return []Codec{}
		}
		if runtimeHasEncode(profile.AutoMethod) {
			return []Codec{}
		}
		return nil
	}
	if !runtimeHasEncode(profile.AutoMethod) {
		return nil
	}
	methods := make([]Codec, 0, len(profile.Methods))
	for _, codec := range profile.Methods {
		if runtimeHasEncode(codec) {
			methods = append(methods, codec)
		}
	}
	if len(methods) == 0 {
		return nil
	}
	return methods
}

func containsCodec(list []Codec, codec Codec) bool {
	for _, item := range list {
		if item == codec {
			return true
		}
	}
	return false
}

// Choice is one create-side selection to resolve: the format, optional
// explicit method, level, typed encryption and explicit parameter overrides.
// Empty Codec means automatic method, and AutoLevel() means automatic level.
type Choice struct {
	Format     Format
	Codec      Codec
	Level      LevelSelection
	Encryption Encryption
	Values     []Property // explicit parameter overrides keyed by canonical base key
}

// ResolvedSelection is the validated, resolved create-side result. Properties
// is the engine-ready list in deterministic order (x, method, parameters,
// encryption); Parameters lists every applicable schema parameter with its
// resolved state; Method is the effective method (Auto resolved, or Copy for
// Store); Omitted lists deliberately unsent canonical keys.
type ResolvedSelection struct {
	Format     Format
	Codec      Codec // explicit codec; empty means automatic
	Method     Codec // effective method after Auto/Store resolution
	Level      LevelSelection
	Encryption Encryption
	Parameters []ParameterValue
	Properties []Property
	Omitted    []string
	Warnings   []Warning
}

// Catalog is the immutable read-only view of the format, method, parameter and
// default tables. All methods return copies; callers cannot mutate the
// shared tables.
type Catalog struct{}

// DefaultCatalog returns the shared catalog.
func DefaultCatalog() *Catalog { return &Catalog{} }

func catalogFormatProfile(format Format) (FormatProfile, bool) {
	for _, profile := range formatProfiles {
		if profile.Format == format {
			copyProfile := profile
			copyProfile.Methods = append([]Codec(nil), profile.Methods...)
			copyProfile.Encryption = append([]EncryptionSupport(nil), profile.Encryption...)
			return copyProfile, true
		}
	}
	return FormatProfile{}, false
}

func catalogFormatSourceTruth(format Format) (FormatSourceTruth, bool) {
	for _, truth := range formatSourceTruths {
		if truth.Format == format {
			copyTruth := truth
			copyTruth.GUIMethods = append([]Codec(nil), truth.GUIMethods...)
			copyTruth.ExternalMethods = append([]Codec(nil), truth.ExternalMethods...)
			return copyTruth, true
		}
	}
	return FormatSourceTruth{}, false
}

func catalogCodecSourceTruth(codec Codec) (CodecSourceTruth, bool) {
	for _, truth := range codecSourceTruths {
		if truth.Codec == codec {
			return truth, true
		}
	}
	return CodecSourceTruth{}, false
}

// FormatProfiles returns the product-facing format profiles.
func (c *Catalog) FormatProfiles() []FormatProfile {
	out := make([]FormatProfile, 0, len(formatProfiles))
	for _, profile := range formatProfiles {
		copyProfile, _ := catalogFormatProfile(profile.Format)
		out = append(out, copyProfile)
	}
	return out
}

// FormatProfile returns one product-facing format profile.
func (c *Catalog) FormatProfile(format Format) (FormatProfile, bool) {
	return catalogFormatProfile(format)
}

// SourceTruth returns one format's static source record.
func (c *Catalog) SourceTruth(format Format) (FormatSourceTruth, bool) {
	return catalogFormatSourceTruth(format)
}

// SingleStream reports whether format is a raw single-file handler: one
// stream, exactly one regular-file entry. Container formats (7z, Zip, Tar,
// WIM) and read-only formats are always false; shape is never derived from the
// number of selectable methods.
func (c *Catalog) SingleStream(format Format) bool {
	truth, ok := catalogFormatSourceTruth(format)
	return ok && truth.SingleStream
}

// SingleStreamStoresName reports whether a raw single-stream handler records
// the original input basename inside the archive itself (gzip FNAME). Raw
// handlers that return false derive the only entry path from the output
// archive name and do not preserve the input name as metadata.
func (c *Catalog) SingleStreamStoresName(format Format) bool {
	truth, ok := catalogFormatSourceTruth(format)
	return ok && truth.SingleStreamStoresName
}

// FormatSourceTruths returns all format source records.
func (c *Catalog) FormatSourceTruths() []FormatSourceTruth {
	out := make([]FormatSourceTruth, 0, len(formatSourceTruths))
	for _, truth := range formatSourceTruths {
		copyTruth, _ := catalogFormatSourceTruth(truth.Format)
		out = append(out, copyTruth)
	}
	return out
}

// CodecSourceTruth returns one codec's static source record.
func (c *Catalog) CodecSourceTruth(codec Codec) (CodecSourceTruth, bool) {
	return catalogCodecSourceTruth(codec)
}

// CodecSourceTruths returns all codec source records.
func (c *Catalog) CodecSourceTruths() []CodecSourceTruth {
	return append([]CodecSourceTruth(nil), codecSourceTruths...)
}

// Methods returns the candidate write methods for a format in product order,
// including Store-only Copy last where applicable. Compiled availability comes
// from Capabilities, not from this static list.
func (c *Catalog) Methods(format Format) []Codec {
	profile, ok := c.FormatProfile(format)
	if !ok {
		return nil
	}
	return append([]Codec(nil), profile.Methods...)
}

// Method returns the source record for a format's method.
func (c *Catalog) Method(format Format, codec Codec) (CodecSourceTruth, bool) {
	profile, ok := c.FormatProfile(format)
	if !ok {
		return CodecSourceTruth{}, false
	}
	found := false
	for _, candidate := range profile.Methods {
		if candidate == codec {
			found = true
			break
		}
	}
	if !found {
		return CodecSourceTruth{}, false
	}
	return c.CodecSourceTruth(codec)
}

// WriteLevels returns the allowed explicit levels for writing format.
func (c *Catalog) WriteLevels(format Format) (LevelSet, bool) {
	return catalogWriteLevels(format)
}

func catalogWriteLevels(format Format) (LevelSet, bool) {
	profile, ok := catalogFormatProfile(format)
	if !ok || !profile.Writable {
		return 0, false
	}
	if profile.Group == FormatGroupExtension {
		truth, ok := catalogCodecSourceTruth(profile.AutoMethod)
		if !ok {
			return 0, false
		}
		return truth.NativeLevels, true
	}
	truth, ok := catalogFormatSourceTruth(format)
	if !ok {
		return 0, false
	}
	return truth.GUILevels, true
}

// LevelOption is one selectable level with its original label when the format
// is an original GUI format. Non-standard source levels (2, 4, 6, 8) have no
// label; extended native handlers use numeric levels without Maximum/Ultra
// labels because the original g_Levels labels were never verified for them.
type LevelOption struct {
	Level CompressionLevel
	Name  string
}

var originalLevelNames = map[CompressionLevel]string{
	LevelStore:   "Store",
	LevelFastest: "Fastest",
	3:            "Fast",
	LevelNormal:  "Normal",
	LevelMaximum: "Maximum",
	LevelUltra:   "Ultra",
}

// LevelOptions returns the selectable levels for format in ascending order.
func (c *Catalog) LevelOptions(format Format) ([]LevelOption, bool) {
	levels, ok := c.WriteLevels(format)
	if !ok {
		return nil, false
	}
	profile, _ := c.FormatProfile(format)
	options := make([]LevelOption, 0)
	for _, level := range levels.Levels() {
		name := ""
		if profile.Group == FormatGroupGUI {
			name = originalLevelNames[level]
		}
		options = append(options, LevelOption{Level: level, Name: name})
	}
	return options, true
}

// IsStoreLevel reports whether the explicit selection means raw Store for a
// format whose level 0 is Store (7z, Zip, Tar, WIM). Extended native handlers
// are not Store formats even when they accept x=0.
func (c *Catalog) IsStoreLevel(format Format, level LevelSelection) bool {
	profile, ok := c.FormatProfile(format)
	if !ok || profile.Group != FormatGroupGUI {
		return false
	}
	levels, ok := c.WriteLevels(format)
	if !ok || !levels.Contains(LevelStore) {
		return false
	}
	explicit, ok := level.Level()
	return ok && explicit == LevelStore
}

// LevelAcceptsParameters reports whether compression parameters apply at the
// selected level. Store (0) is raw storage: no compression parameter applies
// and AutoSendDefault values are not sent. Auto level always accepts the
// schema parameters of the effective method.
func (c *Catalog) LevelAcceptsParameters(format Format, level LevelSelection) bool {
	if explicit, ok := level.Level(); ok && explicit == LevelStore && c.IsStoreLevel(format, level) {
		return false
	}
	return true
}

// StoreMethod returns the Copy/Store method for a format whose level 0 means
// raw storage (7z, Zip, Tar, WIM). Native single-file handlers and formats
// without level 0 return false: their level 0 is a compression level, not Store.
func (c *Catalog) StoreMethod(format Format) (Codec, bool) {
	if !c.IsStoreLevel(format, mustExplicitLevel(LevelStore)) {
		return "", false
	}
	return CodecStore, true
}

// IsStoreOnlyMethod reports whether codec is selectable only as the level-0
// Store/Copy method for format. It is true for Copy on 7z/Zip/Tar/WIM only.
func (c *Catalog) IsStoreOnlyMethod(format Format, codec Codec) bool {
	if codec != CodecStore {
		return false
	}
	_, ok := c.StoreMethod(format)
	return ok
}

func mustExplicitLevel(level CompressionLevel) LevelSelection {
	selection, err := ExplicitLevel(level)
	if err != nil {
		panic(err)
	}
	return selection
}

// KnownDefaults returns the informational per-level defaults for format and
// method at level. Empty codec selects the current Auto method.
func (c *Catalog) KnownDefaults(format Format, codec Codec, level CompressionLevel) []KnownDefault {
	profile, ok := c.FormatProfile(format)
	if !ok {
		return nil
	}
	if codec == "" {
		codec = profile.AutoMethod
	}
	out := make([]KnownDefault, 0)
	for _, known := range knownDefaults {
		if known.Format == format && known.Codec == codec && known.Level == level {
			out = append(out, known)
		}
	}
	return out
}

// EncryptionProfile returns the encryption choices and defaults for format.
func (c *Catalog) EncryptionProfile(format Format) ([]EncryptionSupport, Encryption, Encryption, bool) {
	profile, ok := c.FormatProfile(format)
	if !ok {
		return nil, Encryption{Mode: EncryptionNone}, Encryption{Mode: EncryptionNone}, false
	}
	return append([]EncryptionSupport(nil), profile.Encryption...), profile.ProductDefaultEncryption, profile.OriginalDefaultEncryption, true
}

// DefaultEncryption returns the encryption choice the product should apply
// when a password is set: Q13 defaults for 7z (AES-256 with header
// encryption) and ZIP (AES-256, original ZipCrypto), and none for formats
// without encryption.
func (c *Catalog) DefaultEncryption(format Format, passwordSet bool) (Encryption, bool) {
	profile, ok := c.FormatProfile(format)
	if !ok {
		return Encryption{}, false
	}
	if !passwordSet || len(profile.Encryption) == 0 {
		return Encryption{Mode: EncryptionNone}, true
	}
	return profile.ProductDefaultEncryption, true
}

func findParameterSpec(specs []ParameterSpec, key string) (ParameterSpec, bool) {
	for _, spec := range specs {
		if spec.Key == key {
			return spec, true
		}
	}
	return ParameterSpec{}, false
}

// ParameterSpecs returns the applicable parameters for format and method in
// schema order: format-level parameters first, then method parameters. An
// empty method selects the Auto method. Store/Copy has no parameters.
func (c *Catalog) ParameterSpecs(format Format, codec Codec) ([]ParameterSpec, error) {
	profile, ok := c.FormatProfile(format)
	if !ok {
		return nil, fmt.Errorf("%w: unknown format %q", ErrUnsupported, format)
	}
	if !profile.Writable {
		return nil, fmt.Errorf("%w: format %q is read-only", ErrUnsupported, format)
	}
	if codec == "" {
		codec = profile.AutoMethod
	}
	if codec == CodecStore {
		return []ParameterSpec{}, nil
	}
	if len(profile.Methods) > 0 && !containsCodec(profile.Methods, codec) {
		return nil, fmt.Errorf("%w: method %q is not offered for %q", ErrUnsupported, codec, format)
	}
	if len(profile.Methods) == 0 && codec != profile.AutoMethod {
		return nil, fmt.Errorf("%w: format %q has no selectable method %q", ErrUnsupported, format, codec)
	}
	specs := make([]ParameterSpec, 0)
	for _, rule := range formatParameterRules {
		if containsFormat(rule.formats, format) {
			spec := rule.spec
			spec.Format = format
			spec.Enum = append([]string(nil), rule.spec.Enum...)
			specs = append(specs, spec)
		}
	}
	if profile.Group != FormatGroupExtension && profile.Group != FormatGroupReadOnly {
		for _, spec := range methodParameterRules[methodFamily(codec)] {
			copySpec := spec
			copySpec.Format = format
			copySpec.Codec = codec
			copySpec.Enum = append([]string(nil), spec.Enum...)
			specs = append(specs, copySpec)
		}
	}
	return specs, nil
}

func containsFormat(list []Format, format Format) bool {
	for _, item := range list {
		if item == format {
			return true
		}
	}
	return false
}

func methodFamily(codec Codec) string {
	switch codec {
	case CodecLZMA, CodecLZMA2:
		return "lzma"
	case CodecPPMd:
		return "ppmd"
	case CodecBZip2:
		return "bzip2"
	case CodecDeflate, CodecDeflate64:
		return "deflate"
	case CodecZstd:
		return "zstd"
	}
	return ""
}

type formatParameterRule struct {
	spec    ParameterSpec
	formats []Format
}

var formatParameterRules = []formatParameterRule{
	{
		spec:    ParameterSpec{Key: "memuse", Kind: ParameterSizeOrPercent, Unit: UnitPercent, Min: 1, Max: 100, Auto: AutoSendDefault, DefaultValue: "80%", Tier: ParameterDedicated, Source: "04 §1; UpdateGUI.cpp:268-273; Auto memuse default sends 80%", Note: "Auto sends the original 80% default while staying automatic; an explicit value may be a percent or a byte size."},
		formats: []Format{Format7z, FormatZip, FormatGZip, FormatBZip2, FormatXZ},
	},
	{
		spec:    ParameterSpec{Key: "mt", Kind: ParameterUint, Unit: UnitCount, Min: 1, Auto: AutoOmit, Tier: ParameterDedicated, Source: "04 §1; UpdateGUI.cpp:258-261; kFF_MultiThread", Note: "Threads; Zip caps at 128 and BZip2 at 64; xz uses an even count."},
		formats: []Format{Format7z, FormatZip, FormatBZip2, FormatXZ},
	},
	{
		spec:    ParameterSpec{Key: "s", Kind: ParameterSize, Unit: UnitBytes, Min: 16 << 20, Max: 32 << 30, Auto: AutoOmit, Tier: ParameterDedicated, Source: "04 §1; 7zHandlerOut.cpp:114-115; UpdateGUI.cpp:255", Note: "Solid block size; 7z and xz only."},
		formats: []Format{Format7z, FormatXZ},
	},
}

var methodParameterRules = map[string][]ParameterSpec{
	"lzma": {
		{Key: "d", Kind: ParameterSize, Unit: UnitBytes, Min: 4096, Max: 1536 << 20, Auto: AutoOmit, Tier: ParameterDedicated, Source: "04 §1/§2; UpdateGUI.cpp:222-228; LzmaEnc.c:70-81", Note: "Dictionary size; per-level source-derived default is informational."},
		{Key: "fb", Kind: ParameterUint, Unit: UnitCount, Min: 3, Max: 273, Auto: AutoOmit, Tier: ParameterDedicated, Source: "04 §1; UpdateGUI.cpp:239-245; LzmaEnc.c:98", Note: "Word/fast-bytes; per-level default is informational."},
		{Key: "lc", Kind: ParameterUint, Unit: UnitCount, Min: 0, Max: 8, Auto: AutoOmit, Tier: ParameterExpert, Source: "04 §1; MethodProps.cpp:405-455", Note: "Literal context bits."},
		{Key: "lp", Kind: ParameterUint, Unit: UnitCount, Min: 0, Max: 4, Auto: AutoOmit, Tier: ParameterExpert, Source: "04 §1; MethodProps.cpp:405-455", Note: "Literal position bits."},
		{Key: "pb", Kind: ParameterUint, Unit: UnitCount, Min: 0, Max: 4, Auto: AutoOmit, Tier: ParameterExpert, Source: "04 §1; MethodProps.cpp:405-455", Note: "Position bits."},
		{Key: "mf", Kind: ParameterEnum, Unit: UnitCount, Enum: []string{"bt2", "bt3", "bt4", "hc3", "hc4"}, Auto: AutoOmit, Tier: ParameterExpert, Source: "04 §1; MethodProps.cpp:405-455", Note: "Match finder."},
		{Key: "mc", Kind: ParameterUint, Unit: UnitCount, Min: 0, Max: 1000, Auto: AutoOmit, Tier: ParameterExpert, Source: "04 §1; MethodProps.cpp:405-455", Note: "Match finder cycles."},
		{Key: "a", Kind: ParameterEnum, Unit: UnitCount, Enum: []string{"0", "1"}, Auto: AutoOmit, Tier: ParameterExpert, Source: "04 §1; MethodProps.cpp:405-455", Note: "Algorithm selector (0 fast, 1 normal)."},
		{Key: "eos", Kind: ParameterEnum, Unit: UnitCount, Enum: []string{"on", "off"}, Auto: AutoOmit, Tier: ParameterExpert, Source: "04 §1; MethodProps.cpp:405-455", Note: "End-of-stream marker."},
	},
	"ppmd": {
		{Key: "mem", Kind: ParameterSize, Unit: UnitBytes, Min: 1 << 16, Max: 1 << 30, Step: 4, Auto: AutoOmit, Tier: ParameterDedicated, Source: "04 §1; MethodProps.cpp:405-455; PpmdEncoder.cpp:22-25,95-106; UpdateGUI.cpp:2112", Note: "PPMd memory; PPMd uses mem and o, not d or fb. Per-level source default is informational."},
		{Key: "o", Kind: ParameterUint, Unit: UnitCount, Min: 2, Max: 32, Auto: AutoOmit, Tier: ParameterDedicated, Source: "04 §1; PpmdEncoder.cpp:16,115-120", Note: "PPMd order; per-level source default is informational."},
	},
	"bzip2": {
		{Key: "d", Kind: ParameterSize, Unit: UnitBytes, Min: 100000, Max: 900000, Step: 100000, Auto: AutoOmit, Tier: ParameterDedicated, Source: "04 §2; BZip2Const.h:42-46; BZip2Encoder.cpp:1087-1088", Note: "BZip2 block size in bytes: 100000..900000 step 100000; never mixed with MiB dictionary units."},
		{Key: "pass", Kind: ParameterUint, Unit: UnitCount, Min: 1, Max: 10, Auto: AutoOmit, Tier: ParameterExpert, Source: "04 §1/§3; BZip2Encoder.cpp:147,1087; BZip2Encoder.h:25", Note: "Number of passes, a legitimate method parameter and not a credential."},
	},
	"deflate": {
		{Key: "fb", Kind: ParameterUint, Unit: UnitCount, Min: 3, Max: 258, Auto: AutoOmit, Tier: ParameterDedicated, Source: "04 §2; DeflateEncoder.cpp:109-110,234-239", Note: "Fast bytes; Deflate's 32 KiB window is fixed and is not a writable d parameter."},
		{Key: "pass", Kind: ParameterUint, Unit: UnitCount, Min: 1, Max: 10, Auto: AutoOmit, Tier: ParameterExpert, Source: "04 §1/§2; DeflateEncoder.cpp:111,234", Note: "Deflate pass count; the value is a pass count, not a password."},
		{Key: "a", Kind: ParameterEnum, Unit: UnitCount, Enum: []string{"0", "1"}, Auto: AutoOmit, Tier: ParameterExpert, Source: "04 §2; DeflateEncoder.cpp:107,237", Note: "Algorithm selector."},
		{Key: "mc", Kind: ParameterUint, Unit: UnitCount, Min: 0, Max: 1000, Auto: AutoOmit, Tier: ParameterExpert, Source: "04 §2; DeflateEncoder.cpp:110,236", Note: "Match finder cycles."},
	},
	"zstd": {
		{Key: "d", Kind: ParameterSize, Unit: UnitBytes, Min: 1 << 10, Max: 1 << 27, Auto: AutoOmit, Tier: ParameterExpert, Source: "04 §3; ZstdEncoder.cpp:79-105", Note: "External Zstd method window size mapped to windowLog 10..27; the 7z-Maximum-7 internal level 16 is not a writable property."},
		{Key: "b", Kind: ParameterSize, Unit: UnitBytes, Min: 1 << 10, Max: 1 << 30, Auto: AutoOmit, Tier: ParameterExpert, Source: "04 §3; lead 2026-12-28", Note: "External Zstd job size; expert only, no dedicated GUI control."},
	},
}

// Resolve validates a Choice and resolves Auto, Store, parameters and
// encryption into engine properties. It performs no I/O and never constructs
// the engine. Errors name the offending safe key or format, never parameter
// values or credential channels.
func (c *Catalog) Resolve(choice Choice) (ResolvedSelection, error) {
	profile, ok := c.FormatProfile(choice.Format)
	if !ok {
		return ResolvedSelection{}, fmt.Errorf("%w: format %q is not in the catalog", ErrUnsupported, choice.Format)
	}
	if !profile.Writable {
		return ResolvedSelection{}, fmt.Errorf("%w: format %q is read-only", ErrUnsupported, choice.Format)
	}
	res := ResolvedSelection{Format: choice.Format, Codec: choice.Codec, Level: choice.Level}
	enc := choice.Encryption
	if enc.Mode == "" {
		enc.Mode = EncryptionNone
	}
	if err := enc.Validate(); err != nil {
		return ResolvedSelection{}, err
	}
	encProps, encWarnings, err := validateEncryptionChoice(profile, enc)
	if err != nil {
		return ResolvedSelection{}, err
	}
	res.Encryption = enc
	if choice.Codec != "" && !containsCodec(profile.Methods, choice.Codec) {
		return ResolvedSelection{}, fmt.Errorf("%w: method %q is not offered for %q", ErrUnsupported, choice.Codec, choice.Format)
	}
	storeLevel := c.IsStoreLevel(choice.Format, choice.Level)
	storeMode := storeLevel || choice.Codec == CodecStore || (choice.Codec == "" && profile.AutoMethod == CodecStore)
	if storeMode {
		if explicit, ok := choice.Level.Level(); ok && explicit != LevelStore {
			if levels, ok := c.WriteLevels(choice.Format); ok && !levels.Contains(explicit) {
				return ResolvedSelection{}, fmt.Errorf("%w: compression level %d is not allowed for %s", ErrUnsupported, uint8(explicit), choice.Format)
			}
			return ResolvedSelection{}, fmt.Errorf("%w: Copy/Store cannot be combined with compression level %d", ErrInvalid, uint8(explicit))
		}
		if choice.Codec != "" && choice.Codec != CodecStore {
			return ResolvedSelection{}, fmt.Errorf("%w: Store level requires Copy or Auto, not method %q", ErrUnsupported, choice.Codec)
		}
		if len(choice.Values) > 0 {
			return ResolvedSelection{}, fmt.Errorf("%w: compression parameters do not apply to Store/Copy", ErrInvalid)
		}
		res.Method = CodecStore
		if prop, ok := choice.Level.Property(); ok {
			res.Properties = append(res.Properties, prop)
		}
		if choice.Codec != "" {
			prop, err := c.MethodProperty(choice.Format, choice.Codec)
			if err != nil {
				return ResolvedSelection{}, err
			}
			res.Properties = append(res.Properties, prop)
		}
	} else {
		method := choice.Codec
		if method == "" {
			method = profile.AutoMethod
		}
		if method == "" || method == CodecStore {
			return ResolvedSelection{}, fmt.Errorf("%w: format %q has no compression method", ErrUnsupported, choice.Format)
		}
		if method != profile.AutoMethod && !containsCodec(profile.Methods, method) {
			return ResolvedSelection{}, fmt.Errorf("%w: method %q is not offered for %q", ErrUnsupported, method, choice.Format)
		}
		levels, ok := c.WriteLevels(choice.Format)
		if !ok {
			return ResolvedSelection{}, fmt.Errorf("%w: format %q has no writable level set", ErrUnsupported, choice.Format)
		}
		if err := choice.Level.Validate(levels); err != nil {
			return ResolvedSelection{}, err
		}
		res.Method = method
		if prop, ok := choice.Level.Property(); ok {
			res.Properties = append(res.Properties, prop)
		}
		if choice.Codec != "" {
			prop, err := c.MethodProperty(choice.Format, choice.Codec)
			if err != nil {
				return ResolvedSelection{}, err
			}
			res.Properties = append(res.Properties, prop)
		}
		specs, err := c.ParameterSpecs(choice.Format, method)
		if err != nil {
			return ResolvedSelection{}, err
		}
		custom := make(map[string]string, len(choice.Values))
		for _, value := range choice.Values {
			if err := validateParameterKey(value.Key); err != nil {
				return ResolvedSelection{}, err
			}
			switch value.Key {
			case "em", "he":
				return ResolvedSelection{}, fmt.Errorf("%w: %q is a typed encryption field, not a compression parameter", ErrInvalid, value.Key)
			}
			if _, dup := custom[value.Key]; dup {
				return ResolvedSelection{}, fmt.Errorf("%w: duplicate parameter %q", ErrInvalid, value.Key)
			}
			spec, ok := findParameterSpec(specs, value.Key)
			if !ok {
				return ResolvedSelection{}, fmt.Errorf("%w: parameter %q does not apply to %s/%s", ErrUnsupported, value.Key, choice.Format, method)
			}
			normalized, err := normalizeParameterValue(spec, value.Value)
			if err != nil {
				return ResolvedSelection{}, err
			}
			custom[value.Key] = normalized
		}
		for _, spec := range specs {
			parameter := ParameterValue{Key: spec.Key}
			if normalized, ok := custom[spec.Key]; ok {
				parameter.State = Custom
				parameter.Value = normalized
			} else if spec.Auto == AutoSendDefault {
				parameter.State = AutoSendDefault
				parameter.Value = spec.DefaultValue
			} else {
				parameter.State = AutoOmit
			}
			if err := parameter.Validate(); err != nil {
				return ResolvedSelection{}, err
			}
			res.Parameters = append(res.Parameters, parameter)
			if property, ok := parameter.Property(); ok {
				key, err := c.ParameterPropertyKey(choice.Format, spec.Key, method)
				if err != nil {
					return ResolvedSelection{}, err
				}
				res.Properties = append(res.Properties, Property{Key: key, Value: property.Value})
			}
		}
	}
	if choice.Level.IsAuto() {
		res.Omitted = append(res.Omitted, "x")
	}
	if choice.Codec == "" {
		res.Omitted = append(res.Omitted, "m")
	}
	for _, parameter := range res.Parameters {
		if parameter.State == AutoOmit {
			res.Omitted = append(res.Omitted, parameter.Key)
		}
	}
	res.Properties = append(res.Properties, encProps...)
	res.Warnings = dedupeWarnings(append(encWarnings, c.compatibilityWarnings(profile, res.Method)...))
	return res, nil
}

func validateEncryptionChoice(profile FormatProfile, enc Encryption) ([]Property, []Warning, error) {
	if enc.Mode == EncryptionNone {
		return nil, nil, nil
	}
	support, ok := findEncryptionSupport(profile.Encryption, enc.Mode)
	if !ok {
		return nil, nil, fmt.Errorf("%w: format %q does not support %s encryption", ErrUnsupported, profile.Format, enc.Mode)
	}
	if enc.EncryptHeaders && !support.HeaderEncryption {
		return nil, nil, fmt.Errorf("%w: format %q cannot encrypt file names with %s", ErrUnsupported, profile.Format, enc.Mode)
	}
	properties := make([]Property, 0, 2)
	if profile.EncryptionModeProperty != "" {
		properties = append(properties, Property{Key: profile.EncryptionModeProperty, Value: encryptionEngineValue(enc.Mode)})
	}
	if profile.HeaderEncryptionProperty != "" && support.HeaderEncryption {
		value := "off"
		if enc.EncryptHeaders {
			value = "on"
		}
		properties = append(properties, Property{Key: profile.HeaderEncryptionProperty, Value: value})
	}
	warnings := []Warning{{Code: WarningReceiverEncryption, Message: "Receivers need support for the selected encryption; system tools are not guaranteed to open the archive."}}
	if enc.Mode == EncryptionZipCrypto {
		warnings = append(warnings, Warning{Code: WarningWeakEncryption, Message: "ZipCrypto is a weak legacy scheme; prefer AES-256."})
	}
	if support.HeaderEncryption && !enc.EncryptHeaders {
		warnings = append(warnings, Warning{Code: WarningHeaderEncryptionOff, Message: "Folder and file names are not encrypted and remain visible."})
	}
	return properties, warnings, nil
}

func encryptionEngineValue(mode EncryptionMode) string {
	switch mode {
	case EncryptionAES256:
		return "AES256"
	case EncryptionZipCrypto:
		return "ZipCrypto"
	}
	return "none"
}

func (c *Catalog) compatibilityWarnings(profile FormatProfile, method Codec) []Warning {
	warnings := make([]Warning, 0, 2)
	if profile.Group == FormatGroupExtension {
		warnings = append(warnings, Warning{Code: WarningNonstandardFormat, Message: "Extended format: receivers need a matching handler; other tools may not open it."})
	}
	if method != "" {
		if truth, ok := c.CodecSourceTruth(method); ok && truth.SevenZipGUI && !truth.SevenZipBuilt && profile.Group == FormatGroupGUI {
			warnings = append(warnings, Warning{Code: WarningNonstandardMethod, Message: "Non-standard method: receivers need the matching codec; archives may not open in other tools."})
		}
	}
	return warnings
}

func dedupeWarnings(warnings []Warning) []Warning {
	seen := make(map[string]struct{}, len(warnings))
	out := make([]Warning, 0, len(warnings))
	for _, warning := range warnings {
		if _, ok := seen[warning.Code]; ok {
			continue
		}
		seen[warning.Code] = struct{}{}
		out = append(out, warning)
	}
	return out
}

func normalizeParameterValue(spec ParameterSpec, raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("%w: parameter %q has an empty value", ErrInvalid, spec.Key)
	}
	switch spec.Kind {
	case ParameterUint:
		value, err := strconv.ParseUint(raw, 10, 63)
		if err != nil {
			return "", fmt.Errorf("%w: parameter %q must be a non-negative integer", ErrInvalid, spec.Key)
		}
		if err := checkRange(spec, int64(value)); err != nil {
			return "", err
		}
		return strconv.FormatUint(value, 10), nil
	case ParameterSize:
		value, err := parseSize(raw)
		if err != nil {
			return "", fmt.Errorf("parameter %q: %w", spec.Key, err)
		}
		if err := checkRange(spec, value); err != nil {
			return "", err
		}
		return strconv.FormatInt(value, 10) + "b", nil
	case ParameterSizeOrPercent:
		if strings.HasSuffix(raw, "%") {
			percent, err := strconv.ParseUint(strings.TrimSuffix(raw, "%"), 10, 63)
			if err != nil || percent < 1 || percent > 100 {
				return "", fmt.Errorf("%w: parameter %q percent must be 1..100", ErrInvalid, spec.Key)
			}
			return strconv.FormatUint(percent, 10) + "%", nil
		}
		value, err := parseSize(raw)
		if err != nil {
			return "", fmt.Errorf("parameter %q: %w", spec.Key, err)
		}
		if value < 1<<20 {
			return "", fmt.Errorf("%w: parameter %q size must be at least 1MiB or a percentage", ErrInvalid, spec.Key)
		}
		return strconv.FormatInt(value, 10) + "b", nil
	case ParameterEnum:
		for _, allowed := range spec.Enum {
			if strings.EqualFold(raw, allowed) {
				return allowed, nil
			}
		}
		return "", fmt.Errorf("%w: parameter %q must be one of %v", ErrInvalid, spec.Key, spec.Enum)
	default:
		return "", fmt.Errorf("%w: parameter %q has unsupported kind", ErrInvalid, spec.Key)
	}
}

func checkRange(spec ParameterSpec, value int64) error {
	if value < spec.Min {
		return fmt.Errorf("%w: parameter %q is below its minimum", ErrInvalid, spec.Key)
	}
	if spec.Max > 0 && value > spec.Max {
		return fmt.Errorf("%w: parameter %q is above its maximum", ErrInvalid, spec.Key)
	}
	if spec.Step > 0 && (value-spec.Min)%spec.Step != 0 {
		return fmt.Errorf("%w: parameter %q must be a multiple of its step from the minimum", ErrInvalid, spec.Key)
	}
	return nil
}

// parseSize parses a decimal byte count with an optional binary unit suffix
// (b, k/kb/kib, m/mb/mib, g/gb/gib, t/tb/tib). A bare number is bytes. The
// returned value is always bytes; unit suffixes are never guessed as another
// parameter's display unit.
func parseSize(raw string) (int64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed != raw {
		return 0, fmt.Errorf("%w: size has surrounding whitespace", ErrInvalid)
	}
	index := 0
	for index < len(trimmed) && trimmed[index] >= '0' && trimmed[index] <= '9' {
		index++
	}
	if index == 0 {
		return 0, fmt.Errorf("%w: size must start with digits", ErrInvalid)
	}
	number, err := strconv.ParseInt(trimmed[:index], 10, 63)
	if err != nil {
		return 0, fmt.Errorf("%w: size is out of range", ErrInvalid)
	}
	suffix := strings.ToLower(trimmed[index:])
	var shift uint
	switch suffix {
	case "", "b":
		shift = 0
	case "k", "kb", "kib":
		shift = 10
	case "m", "mb", "mib":
		shift = 20
	case "g", "gb", "gib":
		shift = 30
	case "t", "tb", "tib":
		shift = 40
	default:
		return 0, fmt.Errorf("%w: size unit is not supported", ErrInvalid)
	}
	if shift > 0 {
		if number > (1<<62)>>shift {
			return 0, fmt.Errorf("%w: size is out of range", ErrInvalid)
		}
		number <<= shift
	}
	return number, nil
}

// Warning codes produced by catalog resolution. UI copy is localized by code;
// messages are safe fallback text and never contain a password.
const (
	WarningNonstandardMethod   = "nonstandardMethod"
	WarningNonstandardFormat   = "nonstandardFormat"
	WarningWeakEncryption      = "weakEncryption"
	WarningHeaderEncryptionOff = "headerEncryptionOff"
	WarningReceiverEncryption  = "receiverEncryptionSupport"
	WarningSFXWindowsTarget    = "sfxWindowsTarget"
	WarningReadOnlyFormat      = "readOnlyFormat"
	WarningShareNoPassword     = "shareEncryptedNoPassword"
	WarningSplitUnverified     = "splitVolumesUnverified"
)

// FormatEngineName returns the handler name the worker runtime reports for a
// catalog format.
func (c *Catalog) FormatEngineName(format Format) (string, bool) {
	truth, ok := c.SourceTruth(format)
	if !ok || truth.HandlerName == "" {
		return "", false
	}
	return truth.HandlerName, true
}

// CodecEngineName returns the codec registration name the worker runtime
// reports for a model codec.
func (c *Catalog) CodecEngineName(codec Codec) (string, bool) {
	truth, ok := c.CodecSourceTruth(codec)
	if !ok || truth.EngineName == "" {
		return "", false
	}
	return truth.EngineName, true
}

// CompatibleReports lists the info-only notes for catalog entries. It is used
// by help/features and UI tooltips; it performs no I/O and claims nothing
// about measured behavior.
func (c *Catalog) CompatibleReports() []string {
	return []string{
		"Maximum is level 7 (x=7); Ultra is level 9 (x=9); they are separate choices.",
		"Maximum is not a fixed parameter pack: other applicable options follow their own Auto/explicit rules; Auto memuse sends the original 80% default.",
		"7z maps the method to 0=<method> (for example 0=LZMA2) and method parameters to 0d/0fb/0pass; Zip maps them to m/d/fb/pass.",
		"7z external Zstd at Maximum sends x=7; internal zstd level 16 is informational and is never sent as a property.",
		"Extended native handlers and 7z external methods are separate dimensions; Kanzi is a 7z codec candidate and has no native archive handler.",
		"pass for Deflate/BZip2 is a pass count, not a password; password/secret/-p channels are rejected as parameters.",
		"BZip2 block size is a byte count (100000..900000 step 100000); it is never mixed with MiB dictionary units.",
		"RAR/RAR5 are read-only; split+system-share shares the complete successful volume set once verified and is not the original volumes+email E_NOTIMPL.",
		"MyGoZip registers association candidates but never claims default file associations.",
	}
}
