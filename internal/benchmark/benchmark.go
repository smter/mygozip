// Package benchmark defines the typed codec benchmark request/result model and
// the upstream NanaZip/7-Zip rating, speed, usage and memory calculations.
//
// It is pure Go: the native C ABI (nz_bench_run) is called by the worker
// adapter in a later task. This package never links native code, never reads
// user files and never carries credentials.
package benchmark

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

const (
	// ABIVersion is the native benchmark C ABI version these types mirror.
	ABIVersion = 1
	// DefaultMethod is the upstream benchmark default (BenchmarkDialog default
	// LZMA); it is not the product compression default LZMA2.
	DefaultMethod = "LZMA"
	// LevelAuto omits x so the method default level applies.
	LevelAuto int32 = -1
	// MaxLevel is the model maximum explicit level (native codecs use up to 49).
	MaxLevel int32 = 49
	// MinDictionaryBytes is the upstream benchmark dialog minimum dictionary.
	MinDictionaryBytes uint64 = 1 << 18
	// MaxThreads matches the upstream benchmark thread limit.
	MaxThreads uint32 = 4096
	// MaxIterations bounds the typed iteration target.
	MaxIterations uint32 = 1 << 24
	// MaxSamples bounds measured samples.
	MaxSamples uint32 = 64
	// MaxWarmupSamples bounds warmup samples.
	MaxWarmupSamples uint32 = 64
	// MaxProperties bounds extra method properties.
	MaxProperties uint32 = 64
	// MaxPropertyText bounds one property name/value.
	MaxPropertyText = 4096
	// InputAdditionalBytes is the upstream kAdditionalSize added to the
	// dictionary for generated benchmark data.
	InputAdditionalBytes uint64 = 1 << 16
	// MemoryMarginBytes is the upstream 1 MiB safety margin added to the
	// GetBenchMemoryUsage estimate before comparing with the cap.
	MemoryMarginBytes uint64 = 1 << 20
	// RatingModel names the upstream BenchmarkDialog rating formula. It is
	// LZMA-normalized even when another method is benchmarked; it is not
	// hardware MIPS or a general instruction count.
	RatingModel = "lzma-normalized-reference"
)

// ErrInvalid reports a request or result that violates the typed contract.
var ErrInvalid = errors.New("benchmark: invalid")

// Status is the terminal benchmark status, mirroring NZBenchStatus.
type Status string

const (
	StatusOK              Status = "ok"
	StatusCancelled       Status = "cancelled"
	StatusInvalidArgument Status = "invalidArgument"
	StatusUnsupported     Status = "unsupported"
	StatusOutOfMemory     Status = "outOfMemory"
	StatusFailed          Status = "failed"
)

// Valid reports whether s is a known status.
func (s Status) Valid() bool {
	switch s {
	case StatusOK, StatusCancelled, StatusInvalidArgument, StatusUnsupported, StatusOutOfMemory, StatusFailed:
		return true
	}
	return false
}

// Phase identifies a benchmark phase. Warmup phases are progress-only.
type Phase string

const (
	PhaseWarmupEncode Phase = "warmupEncode"
	PhaseWarmupDecode Phase = "warmupDecode"
	PhaseEncode       Phase = "encode"
	PhaseDecode       Phase = "decode"
)

// Valid reports whether p is a known phase.
func (p Phase) Valid() bool {
	switch p {
	case PhaseWarmupEncode, PhaseWarmupDecode, PhaseEncode, PhaseDecode:
		return true
	}
	return false
}

// NativeValue returns the NZBenchPhase numeric value.
func (p Phase) NativeValue() uint32 {
	switch p {
	case PhaseWarmupEncode:
		return 0
	case PhaseWarmupDecode:
		return 1
	case PhaseEncode:
		return 2
	case PhaseDecode:
		return 3
	default:
		return 0
	}
}

// PhaseFromNative decodes an NZBenchPhase numeric value.
func PhaseFromNative(v uint32) (Phase, bool) {
	switch v {
	case 0:
		return PhaseWarmupEncode, true
	case 1:
		return PhaseWarmupDecode, true
	case 2:
		return PhaseEncode, true
	case 3:
		return PhaseDecode, true
	}
	return "", false
}

// Property is one extra 7z method property (name/value ASCII pair).
type Property struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Request is the typed benchmark intent. Empty Method selects DefaultMethod;
// zero Threads selects the automatic thread count; zero DictionaryBytes
// selects the method/level dictionary default; zero MemoryCapBytes selects
// Auto = 80% of physical RAM. No user input or credential is part of a request.
type Request struct {
	Method          string     `json:"method,omitempty"`
	Level           int32      `json:"level"`
	DictionaryBytes uint64     `json:"dictionaryBytes"`
	Threads         uint32     `json:"threads"`
	Iterations      uint32     `json:"iterations"`
	WarmupSamples   uint32     `json:"warmupSamples"`
	Samples         uint32     `json:"samples"`
	MemoryCapBytes  uint64     `json:"memoryCapBytes,omitempty"`
	Properties      []Property `json:"properties,omitempty"`
}

var reservedProperties = map[string]struct{}{
	"m": {}, "0": {}, "x": {}, "d": {}, "mt": {}, "mts": {}, "af": {},
	"freq": {}, "time": {}, "timems": {}, "tic": {}, "file": {}, "ds": {},
	"df": {}, "p": {}, "password": {},
}

func validMethodName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '+') {
			return false
		}
	}
	return true
}

// asciiEqualFold matches the native StringsAreEqualNoCase_Ascii behavior used
// for the LZMA/LZMA2 dictionary family. Method names are validated ASCII, so
// no Unicode folding is involved.
func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func validPropertyName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
				return false
			}
			continue
		}
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func validPropertyValue(s string) bool {
	if s == "" || len(s) > MaxPropertyText {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// EffectiveMethod returns the method name sent to the native benchmark.
func (r Request) EffectiveMethod() string {
	if r.Method == "" {
		return DefaultMethod
	}
	return r.Method
}

// EffectiveThreads returns the benchmark thread count, using the process CPU
// count when Threads is zero. The native side may resolve affinity slightly
// differently; this value is for validation and estimates only.
func (r Request) EffectiveThreads() uint32 {
	if r.Threads != 0 {
		return r.Threads
	}
	n := runtime.NumCPU()
	if n < 1 {
		n = 1
	}
	if n > int(MaxThreads) {
		n = int(MaxThreads)
	}
	return uint32(n)
}

// Validate checks the typed request before it reaches the native entry point.
func (r Request) Validate() error {
	method := r.EffectiveMethod()
	if !validMethodName(method) {
		return fmt.Errorf("%w: invalid method name", ErrInvalid)
	}
	if r.Level < LevelAuto || r.Level > MaxLevel {
		return fmt.Errorf("%w: level out of range", ErrInvalid)
	}
	if r.DictionaryBytes != 0 {
		if r.DictionaryBytes&(r.DictionaryBytes-1) != 0 || r.DictionaryBytes < MinDictionaryBytes || r.DictionaryBytes > MaxDictionaryBytes() {
			return fmt.Errorf("%w: dictionary bytes out of range", ErrInvalid)
		}
	}
	if r.Threads > MaxThreads {
		return fmt.Errorf("%w: thread count out of range", ErrInvalid)
	}
	if r.Iterations == 0 || r.Iterations > MaxIterations {
		return fmt.Errorf("%w: iterations out of range", ErrInvalid)
	}
	if r.WarmupSamples > MaxWarmupSamples {
		return fmt.Errorf("%w: warmup samples out of range", ErrInvalid)
	}
	if r.Samples == 0 || r.Samples > MaxSamples {
		return fmt.Errorf("%w: samples out of range", ErrInvalid)
	}
	if uint32(len(r.Properties)) > MaxProperties {
		return fmt.Errorf("%w: too many properties", ErrInvalid)
	}
	seen := make(map[string]struct{}, len(r.Properties))
	for i, p := range r.Properties {
		if !validPropertyName(p.Name) {
			return fmt.Errorf("%w: property %d name is invalid", ErrInvalid, i)
		}
		lower := strings.ToLower(p.Name)
		if _, reserved := reservedProperties[lower]; reserved {
			return fmt.Errorf("%w: property %q is reserved or a credential channel", ErrInvalid, p.Name)
		}
		if !validPropertyValue(p.Value) {
			return fmt.Errorf("%w: property %d value is invalid", ErrInvalid, i)
		}
		if _, dup := seen[lower]; dup {
			return fmt.Errorf("%w: duplicate property %q", ErrInvalid, p.Name)
		}
		seen[lower] = struct{}{}
	}
	return nil
}

// ValidateForReport rejects functional-probe settings for external performance
// reports: warmup >= 1 and at least 3 measured samples are required, and the
// caller must choose iterations long enough for a meaningful CPU tick sample.
// The native layer still accepts samples = 1 for functional unit probes.
func (r Request) ValidateForReport() error {
	if err := r.Validate(); err != nil {
		return err
	}
	if r.WarmupSamples < 1 {
		return fmt.Errorf("%w: performance reports require at least one warmup sample", ErrInvalid)
	}
	if r.Samples < 3 {
		return fmt.Errorf("%w: performance reports require at least three measured samples", ErrInvalid)
	}
	return nil
}

// MaxDictionaryBytes mirrors the upstream GUI kMaxDicSize:
// 1 << (22 + sizeof(size_t)/4*5).
func MaxDictionaryBytes() uint64 {
	return uint64(1) << (22 + (strconv.IntSize/8)/4*5)
}

// LZMADictionaryDefault mirrors COneMethodInfo::Get_Lzma_DicSize for a level
// without an explicit d property. LevelAuto selects the upstream default 5.
func LZMADictionaryDefault(level int32) uint64 {
	if level < 0 {
		level = 5
	}
	const sizeOfSizeT = strconv.IntSize / 8
	switch {
	case level <= 4:
		return uint64(1) << uint(level*2+16)
	case int(level) <= sizeOfSizeT/2+4:
		return uint64(1) << uint(level+20)
	default:
		return uint64(1) << uint(sizeOfSizeT/2+24)
	}
}

// SizingDictionaryBytes returns the upstream benchCallback sizing basis:
// explicit d, or COneMethodInfo::Get_Lzma_DicSize for the level. This sizes the
// generated input even for methods that have no dictionary concept.
func (r Request) SizingDictionaryBytes() uint64 {
	if r.DictionaryBytes != 0 {
		return r.DictionaryBytes
	}
	return LZMADictionaryDefault(r.Level)
}

// ReportedDictionaryBytes is the dictionary reported to callers: an explicit d,
// the LZMA/LZMA2 level default, or 0 for methods without a dictionary concept
// (for example PPMd/Deflate).
func (r Request) ReportedDictionaryBytes() uint64 {
	if r.DictionaryBytes != 0 {
		return r.DictionaryBytes
	}
	method := r.EffectiveMethod()
	if asciiEqualFold(method, "LZMA") || asciiEqualFold(method, "LZMA2") {
		return LZMADictionaryDefault(r.Level)
	}
	return 0
}

// InputBytes returns the generated input size per benchmark thread:
// sizing dictionary + 64 KiB (upstream kAdditionalSize).
func (r Request) InputBytes() uint64 {
	return r.SizingDictionaryBytes() + InputAdditionalBytes
}

// AutoMemoryCap returns 80% of ram with overflow-safe arithmetic, matching
// CCommonMethodProps::InitCommon (HandlerOut.h). It is an estimate cap, not RSS
// and not an OS sandbox.
func AutoMemoryCap(ram uint64) uint64 {
	if ram == 0 {
		return 0
	}
	if ram <= math.MaxUint64/80 {
		return ram * 80 / 100
	}
	return ram / 100 * 80
}

// MemoryFits reports whether estimate + 1 MiB margin fits cap (overflow safe).
func MemoryFits(estimate, cap uint64) bool {
	if estimate == 0 || cap == 0 || estimate > math.MaxUint64-MemoryMarginBytes {
		return false
	}
	return estimate+MemoryMarginBytes <= cap
}

// GetLZMAUsage mirrors the upstream GetLZMAUsage memory estimate.
func GetLZMAUsage(multiThread, btMode bool, dict uint64) uint64 {
	if dict == 0 {
		dict = 1
	}
	const maxLzmaDict = uint64(uint32(15) << 28)
	if dict > maxLzmaDict {
		dict = maxLzmaDict
	}
	hs := uint32(dict) - 1
	hs |= hs >> 1
	hs |= hs >> 2
	hs |= hs >> 4
	hs |= hs >> 8
	hs >>= 1
	hs |= 0xFFFF
	if hs > (1 << 24) {
		hs >>= 1
	}
	hs++
	hs += 1 << 16
	const blockSizeMax = uint64(0xFFFF0000) // (UInt32)0 - (UInt32)(1<<16)
	blockSize := dict + (1 << 16)
	if multiThread {
		blockSize += 1 << 20
	}
	if blockSize < (1 << 30) {
		blockSize += blockSize >> 1
	} else {
		blockSize += blockSize >> 2
	}
	if blockSize >= blockSizeMax {
		blockSize = blockSizeMax
	}
	son := dict
	if btMode {
		son *= 2
	}
	v := (uint64(hs)+son)*4 + blockSize + (1 << 20)
	if multiThread {
		v += 6 << 20
	}
	return v
}

// GetBenchMemoryUsage mirrors the upstream GetBenchMemoryUsage estimate.
func GetBenchMemoryUsage(threads uint32, level int32, dictionary uint64, totalBench bool) uint64 {
	bufferSize := dictionary + InputAdditionalBytes
	compressedBufferSize := uint64(1<<10) + bufferSize + bufferSize/16
	if level < 0 {
		level = 5
	}
	btMode := level >= 5
	numBigThreads := uint64(threads)
	lzmaMt := totalBench || (threads > 1 && btMode)
	if btMode && !totalBench && lzmaMt {
		numBigThreads /= 2
	}
	return (bufferSize + compressedBufferSize + GetLZMAUsage(lzmaMt, btMode, dictionary) + (2 << 20)) * numBigThreads
}

// MemoryEstimate returns the upstream estimate for this request.
func (r Request) MemoryEstimate() uint64 {
	return GetBenchMemoryUsage(r.EffectiveThreads(), r.Level, r.SizingDictionaryBytes(), false)
}

// GUIReferenceMemoryLimit returns the original BenchmarkDialog 15/16 RAM
// reference (RamSize/16*15). It is reported for comparison only and is never
// used as the Auto admission cap (Auto is 80% of physical RAM).
func GUIReferenceMemoryLimit(ram uint64) uint64 {
	return ram / 16 * 15
}

// Sample is one measured encode or decode phase from the native callback.
type Sample struct {
	Phase            Phase  `json:"phase"`
	Sample           uint32 `json:"sample"`
	Iterations       uint64 `json:"iterations"`
	UnpackBytes      uint64 `json:"unpackBytes"`
	PackedBytes      uint64 `json:"packedBytes"`
	WallTicks        uint64 `json:"wallTicks"`
	WallFreq         uint64 `json:"wallFreq"`
	CPUTicks         uint64 `json:"cpuTicks"`
	CPUFreq          uint64 `json:"cpuFreq"`
	Usage16          uint64 `json:"usage16"`
	SpeedBytesPerSec uint64 `json:"speedBytesPerSec"`
	Rating           uint64 `json:"rating"`
	RatingPerUsage   uint64 `json:"ratingPerUsage"`
	// MIPS is the upstream PrintRating display unit derived from the
	// LZMA-normalized reference rating; it is not hardware MIPS.
	MIPS     uint64 `json:"mips"`
	Valid    bool   `json:"valid"`
	CPUValid bool   `json:"cpuValid"`
}

// Info is the run-level metadata and verification flag.
type Info struct {
	DictionaryBytes     uint64 `json:"dictionaryBytes"`
	InputBytes          uint64 `json:"inputBytes"`
	PackedBytes         uint64 `json:"packedBytes"`
	MemoryEstimateBytes uint64 `json:"memoryEstimateBytes"`
	MemoryCapBytes      uint64 `json:"memoryCapBytes"`
	RAMBytes            uint64 `json:"ramBytes"`
	Threads             uint32 `json:"threads"`
	EncoderThreads      uint32 `json:"encoderThreads"`
	WarmupSamples       uint32 `json:"warmupSamples"`
	Samples             uint32 `json:"samples"`
	Verified            bool   `json:"verified"`
	LargePagesAvailable bool   `json:"largePagesAvailable"`
	CPUFreqHz           uint64 `json:"cpuFreqHz"`
	// RequestedIterations is the caller's encode target; TicExponent and
	// ComplexInCommands are the upstream mapping actually sent. Per-sample
	// Iterations are raw SDK values and may differ from RequestedIterations.
	RequestedIterations uint32 `json:"requestedIterations"`
	TicExponent         uint32 `json:"ticExponent"`
	ComplexInCommands   uint64 `json:"complexInCommands"`
	DictionaryExplicit  bool   `json:"dictionaryExplicit"`
	RatingModel         string `json:"ratingModel"`
}

// Result is the typed terminal result. Samples is empty unless Status is OK.
type Result struct {
	Status  Status   `json:"status"`
	Info    Info     `json:"info"`
	Samples []Sample `json:"samples,omitempty"`
	Message string   `json:"message,omitempty"`
}

// Validate checks the result invariants without touching native code.
func (r Result) Validate() error {
	if !r.Status.Valid() {
		return fmt.Errorf("%w: unknown status %q", ErrInvalid, r.Status)
	}
	if r.Status != StatusOK {
		if len(r.Samples) != 0 {
			return fmt.Errorf("%w: non-ok result carries samples", ErrInvalid)
		}
		return nil
	}
	if len(r.Samples) == 0 {
		return fmt.Errorf("%w: ok result has no samples", ErrInvalid)
	}
	if r.Info.Samples == 0 || uint32(len(r.Samples)) != r.Info.Samples*2 {
		return fmt.Errorf("%w: sample count does not match the request", ErrInvalid)
	}
	seenEncode := make(map[uint32]bool)
	seenDecode := make(map[uint32]bool)
	for i, s := range r.Samples {
		if !s.Phase.Valid() || s.Phase == PhaseWarmupEncode || s.Phase == PhaseWarmupDecode {
			return fmt.Errorf("%w: sample %d has a non-measured phase", ErrInvalid, i)
		}
		if s.Sample >= r.Info.Samples {
			return fmt.Errorf("%w: sample %d index out of range", ErrInvalid, i)
		}
		if s.Phase == PhaseEncode {
			if seenEncode[s.Sample] {
				return fmt.Errorf("%w: duplicate encode sample %d", ErrInvalid, s.Sample)
			}
			seenEncode[s.Sample] = true
		} else {
			if seenDecode[s.Sample] {
				return fmt.Errorf("%w: duplicate decode sample %d", ErrInvalid, s.Sample)
			}
			seenDecode[s.Sample] = true
		}
		if s.Valid {
			if s.WallTicks == 0 || s.WallFreq == 0 || s.Iterations == 0 || s.UnpackBytes == 0 {
				return fmt.Errorf("%w: valid sample %d has zero clock/size inputs", ErrInvalid, i)
			}
			if s.MIPS != MIPS(s.Rating) {
				return fmt.Errorf("%w: sample %d MIPS does not match upstream rounding", ErrInvalid, i)
			}
			if !s.CPUValid && (s.Usage16 != 0 || s.RatingPerUsage != 0) {
				return fmt.Errorf("%w: sample %d fabricates CPU usage", ErrInvalid, i)
			}
		} else if s.SpeedBytesPerSec != 0 || s.Rating != 0 || s.MIPS != 0 {
			return fmt.Errorf("%w: invalid sample %d fabricates speed/rating", ErrInvalid, i)
		}
	}
	if uint32(len(seenEncode)) != r.Info.Samples || uint32(len(seenDecode)) != r.Info.Samples {
		return fmt.Errorf("%w: missing encode/decode samples", ErrInvalid)
	}
	return nil
}

// GetUInt64FromDouble mirrors the upstream double-to-UInt64 cap.
func GetUInt64FromDouble(v float64) uint64 {
	const maxVal = uint64(1) << 62
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if math.IsInf(v, 0) || v > float64(int64(maxVal)) {
		return maxVal
	}
	return uint64(v)
}

// MyMultDiv64 mirrors the upstream double-based MyMultDiv64 helper.
func MyMultDiv64(m1, m2, d uint64) uint64 {
	if d == 0 {
		d = 1
	}
	v := float64(int64(m1)) * float64(int64(m2)) / float64(int64(d))
	return GetUInt64FromDouble(v)
}

// UsagePercent mirrors Benchmark_GetUsage_Percents: (100*usage+32768)/65536.
func UsagePercent(usage16 uint64) uint64 {
	q := usage16 / 65536
	r := usage16 % 65536
	if q > math.MaxUint64/100 {
		return math.MaxUint64
	}
	return q*100 + (r*100+32768)/65536
}

// MIPS mirrors PrintRating/GetMips: (rating+500000)/1000000.
func MIPS(rating uint64) uint64 {
	if rating > math.MaxUint64-500000 {
		return math.MaxUint64 / 1000000
	}
	return (rating + 500000) / 1000000
}

// Usage16 mirrors CBenchInfo::GetUsage for raw ticks and frequencies.
func Usage16(cpuTicks, cpuFreq, wallTicks, wallFreq uint64) uint64 {
	if cpuTicks == 0 || cpuFreq == 0 || wallTicks == 0 || wallFreq == 0 {
		return 0
	}
	v := (float64(cpuTicks) / float64(cpuFreq)) / (float64(wallTicks) / float64(wallFreq)) * 65536
	return GetUInt64FromDouble(v)
}

// RatingPerUsage mirrors CBenchInfo::GetRatingPerUsage.
func RatingPerUsage(rating, cpuTicks, cpuFreq, wallTicks, wallFreq uint64) uint64 {
	if rating == 0 || cpuTicks == 0 || cpuFreq == 0 || wallTicks == 0 || wallFreq == 0 {
		return 0
	}
	v := (float64(wallTicks) / float64(wallFreq)) * (float64(cpuFreq) / float64(cpuTicks)) * float64(int64(rating))
	return GetUInt64FromDouble(v)
}

// SpeedBytesPerSec mirrors CBenchInfo::GetUnpackSizeSpeed (unpack bytes per
// wall second). It returns 0 for zero clock inputs instead of fabricating NaN.
func SpeedBytesPerSec(unpackBytes, iterations, wallTicks, wallFreq uint64) uint64 {
	if unpackBytes == 0 || iterations == 0 || wallTicks == 0 || wallFreq == 0 {
		return 0
	}
	if unpackBytes <= math.MaxUint64/iterations {
		return MyMultDiv64(unpackBytes*iterations, wallFreq, wallTicks)
	}
	v := float64(unpackBytes) * float64(iterations) * float64(wallFreq) / float64(wallTicks)
	return GetUInt64FromDouble(v)
}

func getLogSize(size uint64) uint32 {
	var i uint32
	for {
		i++
		size >>= 1
		if size == 0 {
			break
		}
	}
	return i
}

func getLogSizeSub(size uint64) uint32 {
	if size <= 1 {
		return 0
	}
	const subBits = 8
	i := getLogSize(size) - 1
	var v uint32
	if i <= subBits {
		v = uint32(size) << (subBits - i)
	} else {
		v = uint32(size >> (i - subBits))
	}
	return (i << subBits) + (v & ((1 << subBits) - 1))
}

// RatingLZMAEnc mirrors CBenchProps::GetRating_Enc with LzmaRatingMode.
func RatingLZMAEnc(dictBytes, wallTicks, wallFreq, size uint64) uint64 {
	if wallTicks == 0 || wallFreq == 0 || size == 0 {
		return 0
	}
	if dictBytes < MinDictionaryBytes {
		dictBytes = MinDictionaryBytes
	}
	const minLog = 18
	t := int64(getLogSizeSub(dictBytes)) - int64(minLog<<8)
	encComplex := int64(870) + (t*t*5)>>(2*8)
	var numCommands uint64
	if encComplex >= 0 {
		if size > math.MaxUint64/uint64(encComplex) {
			return GetUInt64FromDouble(math.Inf(1))
		}
		numCommands = size * uint64(encComplex)
	} else {
		numCommands = size / uint64(-encComplex)
	}
	return MyMultDiv64(numCommands, wallFreq, wallTicks)
}

// RatingLZMADec mirrors CBenchProps::GetRating_Dec with LzmaRatingMode.
func RatingLZMADec(wallTicks, wallFreq, outSize, inSize, numIterations uint64) uint64 {
	if wallTicks == 0 || wallFreq == 0 || numIterations == 0 {
		return 0
	}
	const decComplexCompr = uint64(190)
	const decComplexUnc = uint64(4)
	if inSize > math.MaxUint64/decComplexCompr || outSize > math.MaxUint64/decComplexUnc {
		return GetUInt64FromDouble(math.Inf(1))
	}
	sum := inSize*decComplexCompr + outSize*decComplexUnc
	if sum > math.MaxUint64/numIterations {
		return GetUInt64FromDouble(math.Inf(1))
	}
	numCommands := sum * numIterations
	return MyMultDiv64(numCommands, wallFreq, wallTicks)
}

// Stat summarizes one metric across valid samples.
type Stat struct {
	Count  int     `json:"count"`
	Min    uint64  `json:"min"`
	Median float64 `json:"median"`
	Mean   float64 `json:"mean"`
}

// PhaseSummary summarizes one measured phase.
type PhaseSummary struct {
	Phase            Phase `json:"phase"`
	Samples          int   `json:"samples"`
	ValidSamples     int   `json:"validSamples"`
	CPUSamples       int   `json:"cpuSamples"`
	SpeedBytesPerSec Stat  `json:"speedBytesPerSec"`
	Rating           Stat  `json:"rating"`
	MIPS             Stat  `json:"mips"`
	Usage16          Stat  `json:"usage16"`
	RatingPerUsage   Stat  `json:"ratingPerUsage"`
}

func stat(values []uint64) Stat {
	if len(values) == 0 {
		return Stat{}
	}
	sorted := append([]uint64(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	var sum float64
	for _, v := range sorted {
		sum += float64(v)
	}
	median := float64(sorted[len(sorted)/2])
	if len(sorted)%2 == 0 {
		median = (float64(sorted[len(sorted)/2-1]) + float64(sorted[len(sorted)/2])) / 2
	}
	return Stat{
		Count:  len(sorted),
		Min:    sorted[0],
		Median: median,
		Mean:   sum / float64(len(sorted)),
	}
}

// Summarize computes per-phase min/median/mean statistics from valid samples.
// Warmup phases and invalid samples are ignored; CPU metrics use cpuValid
// samples only. A phase with no valid sample has zero Count.
func Summarize(samples []Sample) []PhaseSummary {
	phases := []Phase{PhaseEncode, PhaseDecode}
	out := make([]PhaseSummary, 0, len(phases))
	for _, phase := range phases {
		ps := PhaseSummary{Phase: phase}
		var speeds, ratings, mips, usage, rpu []uint64
		for _, s := range samples {
			if s.Phase != phase {
				continue
			}
			ps.Samples++
			if !s.Valid {
				continue
			}
			ps.ValidSamples++
			speeds = append(speeds, s.SpeedBytesPerSec)
			ratings = append(ratings, s.Rating)
			mips = append(mips, s.MIPS)
			if s.CPUValid {
				ps.CPUSamples++
				usage = append(usage, s.Usage16)
				rpu = append(rpu, s.RatingPerUsage)
			}
		}
		ps.SpeedBytesPerSec = stat(speeds)
		ps.Rating = stat(ratings)
		ps.MIPS = stat(mips)
		ps.Usage16 = stat(usage)
		ps.RatingPerUsage = stat(rpu)
		out = append(out, ps)
	}
	return out
}
