package app

import (
	"fmt"

	"mygozip/internal/archive"
	"mygozip/internal/benchmark"
	"mygozip/internal/command"
	"mygozip/internal/enginehost"
	"mygozip/internal/task"
	"mygozip/internal/taskservice"
)

// BenchmarkSupported reports whether a benchmark command can run right now:
// the independently verified GateBenchmark is open and the live engine worker
// advertised the benchmark protocol feature. A closed service, a missing gate,
// an engine without the feature or an engine adapter that does not implement
// the benchmark runner all report false; nothing is probed and no worker is
// started here.
func (s *Service) BenchmarkSupported() bool {
	if s.closed.Load() || s.benchmark == nil || !s.gates.Verified(archive.GateBenchmark) {
		return false
	}
	return s.benchmark.SupportsBenchmark()
}

// PlanBenchmark validates a typed benchmark request against the shared archive
// catalog and the memory admission rule using the caller-supplied physical RAM
// from Options.BenchmarkRAMBytes. Zero RAM means unknown: an Auto memory cap
// (Request.MemoryCapBytes zero) is refused, while an explicit cap still works.
// It performs no I/O and never reads system memory.
func (s *Service) PlanBenchmark(req benchmark.Request) (enginehost.BenchmarkPlan, error) {
	if s.closed.Load() {
		return enginehost.BenchmarkPlan{}, ErrClosed
	}
	return enginehost.PlanBenchmark(req, s.benchmarkRAM)
}

// SubmitBenchmark queues one planned benchmark as its own task. The plan must
// be supported by this service's engine and gate; Submit never re-plans the
// request (the task service re-validates the typed plan at admission). A fresh
// batch id is generated so a benchmark never shares a batch with archive or
// file tasks.
func (s *Service) SubmitBenchmark(plan enginehost.BenchmarkPlan) (TaskView, error) {
	if s.closed.Load() {
		return TaskView{}, ErrClosed
	}
	if !s.BenchmarkSupported() {
		return TaskView{}, fmt.Errorf("%w: benchmark is not supported by this engine", ErrInvalidIntent)
	}
	batch, err := task.NewBatchID(fmt.Sprintf("app-benchmark-%d", s.benchmarkSeq.Add(1)))
	if err != nil {
		return TaskView{}, fmt.Errorf("%w: %v", ErrInvalidIntent, err)
	}
	return s.tasks.SubmitBenchmark(taskservice.BenchmarkIntent{
		BatchID:   batch,
		CommandID: command.IDAppBenchmark,
		Plan:      plan,
	})
}

// BenchmarkMethod is one selectable benchmark codec derived from the shared
// archive catalog: the catalog method name, its catalog level options and its
// method-scoped parameter specs. The typed dictionary property "d" is excluded
// because benchmark.Request carries DictionaryBytes separately.
type BenchmarkMethod struct {
	Codec      archive.Codec
	Name       string
	Levels     []archive.CompressionLevel
	Parameters []archive.ParameterSpec
}

// BenchmarkMethods returns the catalog's benchmarkable codecs. Store/Copy is
// not a compression codec and is not offered. The level set and parameters are
// the catalog's own values; this is not a second table.
func (s *Service) BenchmarkMethods() []BenchmarkMethod {
	catalog := archive.DefaultCatalog()
	methods := make([]BenchmarkMethod, 0)
	for _, truth := range catalog.CodecSourceTruths() {
		if truth.Codec == archive.CodecStore {
			continue
		}
		codec, format, ok := benchmarkCatalogFormat(catalog, truth.MethodName)
		if !ok {
			continue
		}
		var levels []archive.CompressionLevel
		if options, ok := catalog.LevelOptions(format); ok {
			for _, option := range options {
				levels = append(levels, option.Level)
			}
		}
		specs, err := catalog.ParameterSpecs(format, codec)
		if err != nil {
			continue
		}
		params := make([]archive.ParameterSpec, 0, len(specs))
		for _, spec := range specs {
			if spec.Codec != codec || spec.Key == "d" {
				continue
			}
			params = append(params, spec)
		}
		methods = append(methods, BenchmarkMethod{Codec: truth.Codec, Name: truth.MethodName, Levels: levels, Parameters: params})
	}
	return methods
}

func benchmarkCatalogFormat(catalog *archive.Catalog, method string) (archive.Codec, archive.Format, bool) {
	for _, truth := range catalog.CodecSourceTruths() {
		if truth.Codec == archive.CodecStore {
			continue
		}
		if !asciiFoldEqual(truth.MethodName, method) && !asciiFoldEqual(truth.EngineName, method) {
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

func asciiFoldEqual(a, b string) bool {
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
