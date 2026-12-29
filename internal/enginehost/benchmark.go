package enginehost

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"mygozip/internal/archive"
	"mygozip/internal/benchmark"
)

// benchmarkFeature is the additive protocol feature a worker advertises only
// when its active platform backend runs a real nzBench implementation. The
// host never sends a benchmark request to a worker that does not advertise it.
const benchmarkFeature = "benchmark"

// BenchmarkPlan is the host-validated, deep-copied benchmark intent. Request is
// the only value sent to the worker; the derived fields report the catalog
// method and the upstream sizing/admission numbers for display.
//
// MemoryEstimateBytes is the upstream GetBenchMemoryUsage estimate, not RSS and
// not an OS sandbox. MemoryCapBytes is the admission cap actually used: an
// explicit request cap or Auto = 80% of the supplied physical RAM. The estimate
// plus the upstream 1 MiB margin must fit it.
//
// GUIReferenceMemoryLimitBytes is the original BenchmarkDialog 15/16 RAM
// reference. It is reported separately for comparison and is never used for
// admission. RAMBytes is the caller-supplied physical RAM; zero means unknown.
type BenchmarkPlan struct {
	Request                      benchmark.Request
	Method                       string
	Codec                        archive.Codec
	Threads                      uint32
	DictionaryBytes              uint64
	InputBytes                   uint64
	MemoryEstimateBytes          uint64
	MemoryCapBytes               uint64
	RAMBytes                     uint64
	GUIReferenceMemoryLimitBytes uint64
	RatingModel                  string
}

// PlanBenchmark validates a typed benchmark intent against the one shared
// archive catalog (method name and extra method parameters) and the memory
// admission rule, then deep-copies it into a BenchmarkPlan. ramBytes is the
// caller-supplied physical RAM in bytes; it is required when the request
// selects Auto (MemoryCapBytes zero) and for the separate 15/16 reference.
// Zero RAM means unknown, so Auto is refused instead of guessed.
//
// The benchmark generates its own fixed-seed input; no user file, path or
// credential is part of the request. PlanBenchmark performs no I/O.
func PlanBenchmark(req benchmark.Request, ramBytes uint64) (BenchmarkPlan, error) {
	if err := req.Validate(); err != nil {
		return BenchmarkPlan{}, fmtError(CodeInvalidRequest, "benchmark", "", err.Error())
	}
	catalog := archive.DefaultCatalog()
	codec, format, ok := benchmarkCatalogMethod(catalog, req.EffectiveMethod())
	if !ok {
		return BenchmarkPlan{}, fmtError(CodeUnsupported, "benchmark", "", "the method is not a benchmarkable catalog codec")
	}
	props, err := benchmarkCatalogProperties(catalog, format, codec, req.Properties)
	if err != nil {
		code := CodeInvalidRequest
		if errors.Is(err, archive.ErrUnsupported) {
			code = CodeUnsupported
		}
		return BenchmarkPlan{}, fmtError(code, "benchmark", "", err.Error())
	}
	planReq := req
	planReq.Properties = props
	estimate := planReq.MemoryEstimate()
	capBytes := planReq.MemoryCapBytes
	if capBytes == 0 {
		if ramBytes == 0 {
			return BenchmarkPlan{}, fmtError(CodeOutOfMemory, "benchmark", "", "physical RAM is unknown; an explicit memory cap is required")
		}
		capBytes = benchmark.AutoMemoryCap(ramBytes)
	}
	if !benchmark.MemoryFits(estimate, capBytes) {
		return BenchmarkPlan{}, fmtError(CodeOutOfMemory, "benchmark", "", "the benchmark memory estimate plus the 1 MiB margin exceeds the memory cap")
	}
	return BenchmarkPlan{
		Request:                      planReq,
		Method:                       planReq.EffectiveMethod(),
		Codec:                        codec,
		Threads:                      planReq.EffectiveThreads(),
		DictionaryBytes:              planReq.ReportedDictionaryBytes(),
		InputBytes:                   planReq.InputBytes(),
		MemoryEstimateBytes:          estimate,
		MemoryCapBytes:               capBytes,
		RAMBytes:                     ramBytes,
		GUIReferenceMemoryLimitBytes: benchmark.GUIReferenceMemoryLimit(ramBytes),
		RatingModel:                  benchmark.RatingModel,
	}, nil
}

// asciiEqualFold matches catalog method names without Unicode folding.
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

// benchmarkCatalogMethod resolves a benchmark method name against the shared
// archive catalog. The representative format is only used to reach the
// catalog's method parameter rules: 7z for its method list, Zip for the
// Deflate family. Store/Copy is not a compression codec and is not offered.
func benchmarkCatalogMethod(catalog *archive.Catalog, method string) (archive.Codec, archive.Format, bool) {
	for _, truth := range catalog.CodecSourceTruths() {
		if truth.Codec == archive.CodecStore {
			continue
		}
		if !asciiEqualFold(truth.MethodName, method) && !asciiEqualFold(truth.EngineName, method) {
			continue
		}
		for _, format := range []archive.Format{archive.Format7z, archive.FormatZip} {
			for _, codec := range catalog.Methods(format) {
				if codec == truth.Codec {
					return truth.Codec, format, true
				}
			}
		}
	}
	return "", "", false
}

// benchmarkCatalogProperties validates extra method parameters against the
// catalog's method-scoped parameter specs for the codec and returns the
// catalog-normalized pairs. Format-level parameters (memuse/mt/s) are not
// benchmark properties: threads is a typed field and the others do not apply.
func benchmarkCatalogProperties(catalog *archive.Catalog, format archive.Format, codec archive.Codec, props []benchmark.Property) ([]benchmark.Property, error) {
	if len(props) == 0 {
		return nil, nil
	}
	specs, err := catalog.ParameterSpecs(format, codec)
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]string)
	for _, spec := range specs {
		if spec.Codec != codec {
			continue
		}
		allowed[strings.ToLower(spec.Key)] = spec.Key
	}
	values := make([]archive.Property, 0, len(props))
	canonical := make([]string, len(props))
	for i, p := range props {
		key, ok := allowed[strings.ToLower(p.Name)]
		if !ok {
			return nil, fmt.Errorf("%w: parameter %q does not apply to benchmark method %q", archive.ErrUnsupported, p.Name, codec)
		}
		canonical[i] = key
		values = append(values, archive.Property{Key: key, Value: p.Value})
	}
	sel, err := catalog.Resolve(archive.Choice{Format: format, Codec: codec, Level: archive.AutoLevel(), Values: values})
	if err != nil {
		return nil, err
	}
	normalized := make(map[string]string, len(values))
	for _, param := range sel.Parameters {
		if param.State == archive.Custom {
			normalized[param.Key] = param.Value
		}
	}
	out := make([]benchmark.Property, 0, len(props))
	for i, p := range props {
		value, ok := normalized[canonical[i]]
		if !ok {
			return nil, fmt.Errorf("%w: parameter %q was not normalized", archive.ErrInvalid, p.Name)
		}
		out = append(out, benchmark.Property{Name: canonical[i], Value: value})
	}
	return out, nil
}

// benchmarkDoneStatus maps the typed benchmark status to the generic done frame
// status. The worker and host use the same mapping to reject inconsistent
// terminals.
func benchmarkDoneStatus(s benchmark.Status) RawStatus {
	switch s {
	case benchmark.StatusOK:
		return RawOK
	case benchmark.StatusCancelled:
		return RawCancelled
	case benchmark.StatusUnsupported:
		return RawUnsupported
	case benchmark.StatusOutOfMemory:
		return RawOutOfMemory
	case benchmark.StatusInvalidArgument, benchmark.StatusFailed:
		return RawFailed
	}
	return ""
}

// benchmarkResultError maps a non-ok typed benchmark result to the stable host
// error code. Benchmark requests carry no credential, so the worker message is
// sanitized text only.
func benchmarkResultError(status benchmark.Status, workerMsg, stage string) *Error {
	if status == benchmark.StatusOK {
		return nil
	}
	code := CodeBenchmarkFailed
	msg := "the benchmark failed"
	switch status {
	case benchmark.StatusCancelled:
		code, msg = CodeCancelled, "the worker cancelled the benchmark"
	case benchmark.StatusInvalidArgument:
		code, msg = CodeInvalidRequest, "the worker rejected the benchmark request"
	case benchmark.StatusUnsupported:
		code, msg = CodeUnsupported, "the worker reported the benchmark method as unsupported"
	case benchmark.StatusOutOfMemory:
		code, msg = CodeOutOfMemory, "the worker refused the benchmark memory estimate"
	case benchmark.StatusFailed:
		code, msg = CodeBenchmarkFailed, "the benchmark failed"
	default:
		code, msg = CodeEngineProtocol, "the worker reported an unknown benchmark status"
	}
	if clean := safeWorkerText(workerMsg); clean != "" {
		msg += ": " + clean
	}
	return &Error{Code: code, Stage: stage, Message: msg, ExitCode: -1}
}

// SupportsBenchmark reports whether the worker advertised the benchmark
// feature in its verified handshake. It is false before Hello and on a worker
// whose platform backend has no real benchmark implementation.
func (c *Client) SupportsBenchmark() bool { return c.benchmark }

// RunBenchmark sends one planned benchmark to the worker and returns the typed
// terminal result. The request is re-validated through PlanBenchmark so a
// fabricated plan cannot bypass the catalog or memory admission. Progress is
// coalesced by the resident reader; cancellation sends cancel first and kills
// the worker only after the cancel grace. A non-ok result is returned together
// with its stable error code and never contains partial samples.
func (c *Client) RunBenchmark(ctx context.Context, plan BenchmarkPlan, onProgress func(Progress)) (benchmark.Result, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	var zero benchmark.Result
	if err := c.ready("benchmark"); err != nil {
		return zero, err
	}
	if c.manifest == nil {
		return zero, fmtError(CodeNotReady, "benchmark", "", "Hello must complete before RunBenchmark")
	}
	if !c.benchmark {
		return zero, fmtError(CodeUnsupported, "benchmark", "", "the worker does not advertise the benchmark feature")
	}
	validated, err := PlanBenchmark(plan.Request, plan.RAMBytes)
	if err != nil {
		return zero, err
	}
	id := c.newID()
	res, rerr := c.roundTrip(ctx, "benchmark", id, false, "", onProgress, func() error {
		return c.writeJSON(struct {
			Type string `json:"type"`
			ID   uint64 `json:"id"`
			benchmark.Request
		}{"benchmark", id, validated.Request})
	})
	if rerr != nil {
		return zero, rerr
	}
	t := res.term
	if t.kind == termDone {
		if t.done.Benchmark == nil {
			return zero, c.protocolFailure("benchmark", "", "benchmark response is missing the result")
		}
		out := *t.done.Benchmark
		if e := benchmarkResultError(out.Status, out.Message, "benchmark"); e != nil {
			return out, e
		}
		return out, nil
	}
	if e := c.terminalError(t, "benchmark", "", false); e != nil {
		return zero, e
	}
	return zero, c.protocolFailure("benchmark", "", "unexpected benchmark response")
}
