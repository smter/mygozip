package benchmark

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"
)

func validRequest() Request {
	return Request{
		Method:          "LZMA2",
		Level:           1,
		DictionaryBytes: 1 << 18,
		Threads:         1,
		Iterations:      1,
		WarmupSamples:   1,
		Samples:         3,
	}
}

func TestRequestValidate(t *testing.T) {
	if err := validRequest().Validate(); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
	if err := (Request{Level: 1, Iterations: 1, Samples: 1}).Validate(); err != nil {
		t.Fatalf("default-method minimal request rejected: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*Request)
	}{
		{"bad method colon", func(r *Request) { r.Method = "LZMA2:mt2" }},
		{"bad method space", func(r *Request) { r.Method = "LZ MA2" }},
		{"bad method empty property", func(r *Request) { r.Method = "A=B" }},
		{"level low", func(r *Request) { r.Level = -2 }},
		{"level high", func(r *Request) { r.Level = 50 }},
		{"dict not power of two", func(r *Request) { r.DictionaryBytes = 300000 }},
		{"dict too small", func(r *Request) { r.DictionaryBytes = 1 << 17 }},
		{"dict too large", func(r *Request) { r.DictionaryBytes = uint64(1) << 40 }},
		{"threads too many", func(r *Request) { r.Threads = 4097 }},
		{"iterations zero", func(r *Request) { r.Iterations = 0 }},
		{"iterations too many", func(r *Request) { r.Iterations = 1 << 25 }},
		{"warmup too many", func(r *Request) { r.WarmupSamples = 65 }},
		{"samples zero", func(r *Request) { r.Samples = 0 }},
		{"samples too many", func(r *Request) { r.Samples = 65 }},
		{"property reserved d", func(r *Request) { r.Properties = []Property{{Name: "d", Value: "1"}} }},
		{"property reserved x", func(r *Request) { r.Properties = []Property{{Name: "x", Value: "1"}} }},
		{"property reserved mt", func(r *Request) { r.Properties = []Property{{Name: "mt", Value: "1"}} }},
		{"property credential p", func(r *Request) { r.Properties = []Property{{Name: "p", Value: "x"}} }},
		{"property credential password", func(r *Request) { r.Properties = []Property{{Name: "password", Value: "x"}} }},
		{"property file", func(r *Request) { r.Properties = []Property{{Name: "file", Value: "x"}} }},
		{"property bad name", func(r *Request) { r.Properties = []Property{{Name: "1bad", Value: "x"}} }},
		{"property bad name hyphen", func(r *Request) { r.Properties = []Property{{Name: "pa-ss", Value: "x"}} }},
		{"property empty value", func(r *Request) { r.Properties = []Property{{Name: "pass", Value: ""}} }},
		{"property control value", func(r *Request) { r.Properties = []Property{{Name: "pass", Value: "1\n"}} }},
		{"property non-ascii", func(r *Request) { r.Properties = []Property{{Name: "pass", Value: "é"}} }},
		{"property duplicate", func(r *Request) {
			r.Properties = []Property{{Name: "pass", Value: "1"}, {Name: "PASS", Value: "2"}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := validRequest()
			tc.mutate(&r)
			err := r.Validate()
			if err == nil {
				t.Fatalf("expected invalid request")
			}
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("error is not ErrInvalid: %v", err)
			}
		})
	}
	// pass is a valid method property, not a credential channel.
	r := validRequest()
	r.Properties = []Property{{Name: "pass", Value: "2"}}
	if err := r.Validate(); err != nil {
		t.Fatalf("pass rejected: %v", err)
	}
	// Property count limit.
	r = validRequest()
	for i := 0; i < 65; i++ {
		r.Properties = append(r.Properties, Property{Name: "lc", Value: "1"})
	}
	if err := r.Validate(); err == nil {
		t.Fatalf("too many properties accepted")
	}
}

func TestValidateForReport(t *testing.T) {
	r := validRequest()
	if err := r.ValidateForReport(); err != nil {
		t.Fatalf("valid report request rejected: %v", err)
	}
	r.WarmupSamples = 0
	if err := r.ValidateForReport(); err == nil {
		t.Fatalf("zero warmup accepted for a performance report")
	}
	r = validRequest()
	r.Samples = 2
	if err := r.ValidateForReport(); err == nil {
		t.Fatalf("two samples accepted for a performance report")
	}
	// Functional unit probes may still use one sample at the native layer.
	probe := validRequest()
	probe.Samples = 1
	probe.WarmupSamples = 0
	if err := probe.Validate(); err != nil {
		t.Fatalf("unit probe rejected: %v", err)
	}
}

func TestDefaultsAndDictionaryReporting(t *testing.T) {
	r := Request{Level: 1, Iterations: 1, Samples: 1}
	if r.EffectiveMethod() != DefaultMethod {
		t.Fatalf("default method = %q", r.EffectiveMethod())
	}
	if DefaultMethod != "LZMA" {
		t.Fatalf("upstream benchmark default changed: %q", DefaultMethod)
	}
	if got := LZMADictionaryDefault(1); got != 1<<18 {
		t.Fatalf("level 1 dict = %d", got)
	}
	if got := LZMADictionaryDefault(0); got != 1<<16 {
		t.Fatalf("level 0 dict = %d", got)
	}
	if got := LZMADictionaryDefault(5); got != 1<<25 {
		t.Fatalf("level 5 dict = %d", got)
	}
	if got := LZMADictionaryDefault(LevelAuto); got != LZMADictionaryDefault(5) {
		t.Fatalf("auto dict = %d", got)
	}
	r = Request{Method: "LZMA2", Level: 1}
	if got := r.ReportedDictionaryBytes(); got != 1<<18 {
		t.Fatalf("LZMA2 reported dict = %d", got)
	}
	r = Request{Method: "PPMd", Level: 1}
	if got := r.ReportedDictionaryBytes(); got != 0 {
		t.Fatalf("PPMd must not report an LZMA dictionary: %d", got)
	}
	if got := r.SizingDictionaryBytes(); got != 1<<18 {
		t.Fatalf("PPMd sizing basis = %d", got)
	}
	if got := r.InputBytes(); got != (1<<18)+InputAdditionalBytes {
		t.Fatalf("input bytes = %d", got)
	}
	r = Request{Method: "PPMd", Level: 1, DictionaryBytes: 1 << 19}
	if got := r.ReportedDictionaryBytes(); got != 1<<19 {
		t.Fatalf("explicit dict not reported: %d", got)
	}
	wantMax := uint64(1) << (22 + (strconv.IntSize/8)/4*5)
	if got := MaxDictionaryBytes(); got != wantMax {
		t.Fatalf("max dict = %d, want %d", got, wantMax)
	}
}

func TestReportedDictionaryCaseInsensitive(t *testing.T) {
	cases := []struct {
		method string
		level  int32
		want   uint64
	}{
		{"LZMA", 1, 1 << 18},
		{"lzma", 1, 1 << 18},
		{"Lzma", 1, 1 << 18},
		{"lZmA", 1, 1 << 18},
		{"LZMA2", 1, 1 << 18},
		{"lzma2", 1, 1 << 18},
		{"LzMa2", 1, 1 << 18},
		{"lZmA2", 1, 1 << 18},
		{"Lzma", 0, 1 << 16},
		{"Lzma", 5, 1 << 25},
		{"Lzma", LevelAuto, 1 << 25},
		{"LZMA2", LevelAuto, 1 << 25},
		{"PPMd", 1, 0},
		{"ppmd", 1, 0},
		{"Deflate", 1, 0},
		{"deflate", 1, 0},
		{"Deflate64", 1, 0},
		{"", 1, 1 << 18},
	}
	for _, tc := range cases {
		r := Request{Method: tc.method, Level: tc.level, Iterations: 1, Samples: 1}
		if err := r.Validate(); err != nil {
			t.Fatalf("method %q rejected: %v", tc.method, err)
		}
		if got := r.ReportedDictionaryBytes(); got != tc.want {
			t.Fatalf("ReportedDictionaryBytes(%q, level %d) = %d, want %d", tc.method, tc.level, got, tc.want)
		}
	}
	// Explicit d wins for every ASCII case and every method.
	for _, method := range []string{"lZmA2", "LzMa", "PpMd", "deflate"} {
		r := Request{Method: method, Level: 1, DictionaryBytes: 1 << 19, Iterations: 1, Samples: 1}
		if got := r.ReportedDictionaryBytes(); got != 1<<19 {
			t.Fatalf("explicit dictionary for %q = %d, want %d", method, got, uint64(1<<19))
		}
	}
	// asciiEqualFold is ASCII-only; it must not accept non-ASCII lookalikes.
	if asciiEqualFold("LZMA", "lzma") != true {
		t.Fatalf("ASCII fold failed")
	}
	if asciiEqualFold("LZMA", "LZM\u00c4") != false {
		t.Fatalf("non-ASCII folded")
	}
}

func TestFormulas(t *testing.T) {
	if got := UsagePercent(65536); got != 100 {
		t.Fatalf("usage percent full = %d", got)
	}
	if got := UsagePercent(32768); got != 50 {
		t.Fatalf("usage percent half = %d", got)
	}
	if got := UsagePercent(0); got != 0 {
		t.Fatalf("usage percent zero = %d", got)
	}
	if got := UsagePercent(math.MaxUint64); got != 28147497671065600 {
		t.Fatalf("usage percent large value = %d", got)
	}
	if got := MIPS(1499999); got != 1 {
		t.Fatalf("MIPS 1499999 = %d", got)
	}
	if got := MIPS(1500000); got != 2 {
		t.Fatalf("MIPS 1500000 = %d", got)
	}
	if got := MIPS(0); got != 0 {
		t.Fatalf("MIPS 0 = %d", got)
	}
	if got := MyMultDiv64(10, 20, 4); got != 50 {
		t.Fatalf("MyMultDiv64 = %d", got)
	}
	if got := MyMultDiv64(10, 20, 0); got != 200 {
		t.Fatalf("MyMultDiv64 d=0 = %d", got)
	}
	if got := GetUInt64FromDouble(math.NaN()); got != 0 {
		t.Fatalf("NaN = %d", got)
	}
	if got := GetUInt64FromDouble(math.Inf(1)); got != uint64(1)<<62 {
		t.Fatalf("Inf cap = %d", got)
	}
	if got := Usage16(100, 100, 100, 100); got != 65536 {
		t.Fatalf("usage16 full = %d", got)
	}
	if got := Usage16(50, 100, 100, 100); got != 32768 {
		t.Fatalf("usage16 half = %d", got)
	}
	if got := Usage16(0, 100, 100, 100); got != 0 {
		t.Fatalf("usage16 zero cpu = %d", got)
	}
	if got := Usage16(100, 100, 0, 100); got != 0 {
		t.Fatalf("usage16 zero wall = %d", got)
	}
	if got := RatingPerUsage(1000, 100, 100, 100, 100); got != 1000 {
		t.Fatalf("rpu full = %d", got)
	}
	if got := RatingPerUsage(1000, 50, 100, 100, 100); got != 2000 {
		t.Fatalf("rpu half cpu = %d", got)
	}
	if got := RatingPerUsage(1000, 0, 100, 100, 100); got != 0 {
		t.Fatalf("rpu zero cpu = %d", got)
	}
	if got := SpeedBytesPerSec(1000, 2, 1000000, 1000000); got != 2000 {
		t.Fatalf("speed = %d", got)
	}
	if got := SpeedBytesPerSec(1000, 2, 0, 1000000); got != 0 {
		t.Fatalf("speed zero wall = %d", got)
	}
	// LZMA-normalized reference rating for dict 256 KiB, 256 KiB of data,
	// 1 second wall: encComplex 870, rating = size * 870.
	if got := RatingLZMAEnc(1<<18, 1000000, 1000000, 1<<18); got != 228065280 {
		t.Fatalf("LZMA enc rating = %d", got)
	}
	if got := MIPS(228065280); got != 228 {
		t.Fatalf("LZMA enc MIPS = %d", got)
	}
	wantDec := uint64((1<<17)*190 + (1<<18)*4)
	if got := RatingLZMADec(1000000, 1000000, 1<<18, 1<<17, 1); got != wantDec {
		t.Fatalf("LZMA dec rating = %d, want %d", got, wantDec)
	}
}

func TestMemoryFormulas(t *testing.T) {
	if got := AutoMemoryCap(1000); got != 800 {
		t.Fatalf("auto cap = %d", got)
	}
	if got := AutoMemoryCap(0); got != 0 {
		t.Fatalf("auto cap zero = %d", got)
	}
	wantHuge := (uint64(math.MaxUint64) / 100) * 80
	if got := AutoMemoryCap(math.MaxUint64); got != wantHuge {
		t.Fatalf("auto cap overflow = %d, want %d", got, wantHuge)
	}
	if !MemoryFits(1<<20, 2<<20) {
		t.Fatalf("2 MiB estimate with 1 MiB margin should fit 2 MiB cap")
	}
	if MemoryFits(1<<20, (2<<20)-1) {
		t.Fatalf("estimate plus margin above cap accepted")
	}
	if MemoryFits(math.MaxUint64-1, math.MaxUint64) {
		t.Fatalf("overflowing estimate accepted")
	}
	if MemoryFits(0, 1<<20) {
		t.Fatalf("zero estimate accepted")
	}
	if got := GUIReferenceMemoryLimit(16 * 1024); got != 15*1024 {
		t.Fatalf("GUI reference limit = %d", got)
	}
	// Upstream GetBenchMemoryUsage(threads=1, level=1, dict=256 KiB, false).
	if got := GetBenchMemoryUsage(1, 1, 1<<18, false); got != 6149120 {
		t.Fatalf("memory estimate = %d", got)
	}
	r := validRequest()
	if got := r.MemoryEstimate(); got != 6149120 {
		t.Fatalf("request estimate = %d", got)
	}
}

func validSample(phase Phase, index uint32) Sample {
	return Sample{
		Phase:            phase,
		Sample:           index,
		Iterations:       1,
		UnpackBytes:      1 << 18,
		PackedBytes:      1 << 17,
		WallTicks:        1000000,
		WallFreq:         1000000,
		CPUTicks:         500000,
		CPUFreq:          1000000,
		Usage16:          32768,
		SpeedBytesPerSec: 262144,
		Rating:           228065280,
		RatingPerUsage:   456130560,
		MIPS:             MIPS(228065280),
		Valid:            true,
		CPUValid:         true,
	}
}

func TestResultValidate(t *testing.T) {
	r := Result{
		Status: StatusOK,
		Info:   Info{Samples: 1, Verified: true, RatingModel: RatingModel},
		Samples: []Sample{
			validSample(PhaseEncode, 0),
			validSample(PhaseDecode, 0),
		},
	}
	if err := r.Validate(); err != nil {
		t.Fatalf("valid result rejected: %v", err)
	}
	bad := r
	bad.Samples = append([]Sample(nil), r.Samples...)
	bad.Samples[0].MIPS = 1
	if err := bad.Validate(); err == nil {
		t.Fatalf("wrong MIPS accepted")
	}
	bad = r
	bad.Samples = append([]Sample(nil), r.Samples...)
	bad.Samples[0].CPUValid = false
	if err := bad.Validate(); err == nil {
		t.Fatalf("CPU usage without CPU ticks accepted")
	}
	bad = r
	bad.Samples = append([]Sample(nil), r.Samples...)
	bad.Samples[0].Valid = false
	bad.Samples[0].SpeedBytesPerSec = 1
	if err := bad.Validate(); err == nil {
		t.Fatalf("invalid sample with speed accepted")
	}
	bad = Result{Status: StatusCancelled, Samples: r.Samples}
	if err := bad.Validate(); err == nil {
		t.Fatalf("cancelled result with samples accepted")
	}
	bad = Result{Status: StatusOK, Info: Info{Samples: 1}}
	if err := bad.Validate(); err == nil {
		t.Fatalf("ok result without samples accepted")
	}
	bad = Result{Status: StatusOK, Info: Info{Samples: 1}, Samples: []Sample{validSample(PhaseEncode, 0), validSample(PhaseEncode, 0)}}
	if err := bad.Validate(); err == nil {
		t.Fatalf("duplicate encode sample accepted")
	}
}

func TestSummarize(t *testing.T) {
	makeSample := func(phase Phase, speed, rating, usage uint64, cpuValid bool) Sample {
		return Sample{
			Phase:            phase,
			Iterations:       1,
			UnpackBytes:      1,
			WallTicks:        1,
			WallFreq:         1,
			SpeedBytesPerSec: speed,
			Rating:           rating,
			MIPS:             MIPS(rating),
			Usage16:          usage,
			RatingPerUsage:   rating,
			Valid:            true,
			CPUValid:         cpuValid,
		}
	}
	samples := []Sample{
		makeSample(PhaseEncode, 100, 1000000, 65536, true),
		makeSample(PhaseEncode, 300, 3000000, 32768, true),
		makeSample(PhaseEncode, 200, 2000000, 0, false),
		{Phase: PhaseEncode, Valid: false},
		makeSample(PhaseDecode, 500, 5000000, 65536, true),
		{Phase: PhaseWarmupEncode, Valid: true},
	}
	sum := Summarize(samples)
	if len(sum) != 2 {
		t.Fatalf("summaries = %d", len(sum))
	}
	enc := sum[0]
	if enc.Phase != PhaseEncode || enc.Samples != 4 || enc.ValidSamples != 3 || enc.CPUSamples != 2 {
		t.Fatalf("encode counts = %+v", enc)
	}
	if enc.SpeedBytesPerSec.Min != 100 || enc.SpeedBytesPerSec.Median != 200 || enc.SpeedBytesPerSec.Mean != 200 {
		t.Fatalf("speed stats = %+v", enc.SpeedBytesPerSec)
	}
	if enc.Usage16.Count != 2 || enc.Usage16.Min != 32768 || enc.Usage16.Mean != 49152 {
		t.Fatalf("usage stats = %+v", enc.Usage16)
	}
	dec := sum[1]
	if dec.Phase != PhaseDecode || dec.Samples != 1 || dec.ValidSamples != 1 || dec.CPUSamples != 1 {
		t.Fatalf("decode counts = %+v", dec)
	}
	if dec.Rating.Median != 5000000 {
		t.Fatalf("decode rating = %+v", dec.Rating)
	}
}

func TestPhaseMapping(t *testing.T) {
	phases := []Phase{PhaseWarmupEncode, PhaseWarmupDecode, PhaseEncode, PhaseDecode}
	for i, p := range phases {
		if p.NativeValue() != uint32(i) {
			t.Fatalf("%s native value = %d", p, p.NativeValue())
		}
		got, ok := PhaseFromNative(uint32(i))
		if !ok || got != p {
			t.Fatalf("phase %d round trip = %q %v", i, got, ok)
		}
	}
	if _, ok := PhaseFromNative(4); ok {
		t.Fatalf("unknown phase accepted")
	}
}

func TestRequestJSONHasNoCredentials(t *testing.T) {
	r := validRequest()
	r.Properties = []Property{{Name: "pass", Value: "2"}}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Contains(text, "password") || strings.Contains(text, "\"p\"") {
		t.Fatalf("request JSON contains credential-like fields: %s", text)
	}
	var decoded Request
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("round-trip request invalid: %v", err)
	}
	if decoded.Properties[0].Name != "pass" || decoded.Properties[0].Value != "2" {
		t.Fatalf("properties not preserved: %+v", decoded.Properties)
	}
}
