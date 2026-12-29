//go:build darwin && cgo

package main

/*
#cgo CFLAGS: -I${SRCDIR}/../engine
#include <stdlib.h>
#include <string.h>
#include "NanaZipEngine.h"

extern int goNzBenchProgress(void *context, uint32_t phase, uint32_t sample,
                             uint64_t done, uint64_t total);
extern int goNzBenchCancelled(void *context);

static bool mygo_bench_progress(void *context, uint32_t phase, uint32_t sample,
                                uint64_t done, uint64_t total)
{
    return goNzBenchProgress(context, phase, sample, done, total) != 0;
}

static bool mygo_bench_cancelled(void *context)
{
    return goNzBenchCancelled(context) != 0;
}

static void mygo_fill_bench_callbacks(NZBenchCallbacks *callbacks, void *context)
{
    callbacks->structSize = (uint32_t)sizeof(NZBenchCallbacks);
    callbacks->version = NZ_BENCH_ABI_VERSION;
    callbacks->context = context;
    callbacks->progress = mygo_bench_progress;
    callbacks->cancelled = mygo_bench_cancelled;
}
*/
import "C"

import (
	"sync/atomic"
	"unsafe"

	"mygozip/internal/benchmark"
)

// benchmarkBridgeHolder keeps the per-request bridge reachable from the
// exported C callback shims. A benchmark request is the only active operation,
// so one atomic slot is enough; it is cleared when the call returns.
type benchmarkBridgeHolder struct{ bridge benchmarkBridge }

var activeBenchmark atomic.Pointer[benchmarkBridgeHolder]

func setActiveBenchmark(b benchmarkBridge) {
	if b == nil {
		activeBenchmark.Store(nil)
		return
	}
	activeBenchmark.Store(&benchmarkBridgeHolder{bridge: b})
}

func loadBenchmarkBridge() benchmarkBridge {
	h := activeBenchmark.Load()
	if h == nil {
		return nil
	}
	return h.bridge
}

func benchmarkStatusFromC(st C.NZBenchStatus) benchmark.Status {
	switch st {
	case C.NZBenchOK:
		return benchmark.StatusOK
	case C.NZBenchCancelled:
		return benchmark.StatusCancelled
	case C.NZBenchInvalidArgument:
		return benchmark.StatusInvalidArgument
	case C.NZBenchUnsupported:
		return benchmark.StatusUnsupported
	case C.NZBenchOutOfMemory:
		return benchmark.StatusOutOfMemory
	default:
		return benchmark.StatusFailed
	}
}

// benchmark runs one real nzBench request through the cgo C ABI. It maps the
// typed request to NZBenchRequest, converts the raw samples and info back into
// the typed result and leaves validation to the shared benchmark.Result.
func (cgoBackend) benchmark(req benchmark.Request, bridge benchmarkBridge) benchmark.Result {
	if req.Samples == 0 || req.Samples > benchmark.MaxSamples {
		return benchmark.Result{Status: benchmark.StatusInvalidArgument, Message: "benchmark sample count is invalid"}
	}
	setActiveBenchmark(bridge)
	defer setActiveBenchmark(nil)

	cmethod := C.CString(req.EffectiveMethod())
	defer C.free(unsafe.Pointer(cmethod))

	var creq C.NZBenchRequest
	creq.structSize = C.uint32_t(C.sizeof_NZBenchRequest)
	creq.version = C.uint32_t(C.NZ_BENCH_ABI_VERSION)
	creq.method = cmethod
	creq.level = C.int32_t(req.Level)
	creq.dictionaryBytes = C.uint64_t(req.DictionaryBytes)
	creq.threads = C.uint32_t(req.Threads)
	creq.iterations = C.uint32_t(req.Iterations)
	creq.warmupSamples = C.uint32_t(req.WarmupSamples)
	creq.samples = C.uint32_t(req.Samples)
	creq.memoryCapBytes = C.uint64_t(req.MemoryCapBytes)

	if n := len(req.Properties); n > 0 {
		names := C.calloc(C.size_t(n), C.size_t(unsafe.Sizeof((*C.char)(nil))))
		defer C.free(names)
		values := C.calloc(C.size_t(n), C.size_t(unsafe.Sizeof((*C.char)(nil))))
		defer C.free(values)
		nameArr := unsafe.Slice((**C.char)(names), n)
		valueArr := unsafe.Slice((**C.char)(values), n)
		for i, p := range req.Properties {
			nameArr[i] = C.CString(p.Name)
			valueArr[i] = C.CString(p.Value)
			defer C.free(unsafe.Pointer(nameArr[i]))
			defer C.free(unsafe.Pointer(valueArr[i]))
		}
		creq.propertyNames = (**C.char)(names)
		creq.propertyValues = (**C.char)(values)
		creq.propertyCount = C.uint32_t(n)
	}

	capacity := int(req.Samples) * 2
	samples := make([]C.NZBenchSample, capacity)
	var ccbs C.NZBenchCallbacks
	C.mygo_fill_bench_callbacks(&ccbs, nil)
	var cres C.NZBenchResult
	C.nz_bench_run(&creq, &ccbs, &cres, &samples[0], C.uint32_t(capacity))

	res := benchmark.Result{
		Status:  benchmarkStatusFromC(cres.status),
		Message: C.GoString(&cres.message[0]),
		Info: benchmark.Info{
			DictionaryBytes:     uint64(cres.info.dictionaryBytes),
			InputBytes:          uint64(cres.info.inputBytes),
			PackedBytes:         uint64(cres.info.packedBytes),
			MemoryEstimateBytes: uint64(cres.info.memoryEstimateBytes),
			MemoryCapBytes:      uint64(cres.info.memoryCapBytes),
			RAMBytes:            uint64(cres.info.ramBytes),
			Threads:             uint32(cres.info.threads),
			EncoderThreads:      uint32(cres.info.encoderThreads),
			WarmupSamples:       uint32(cres.info.warmupSamples),
			Samples:             uint32(cres.info.samples),
			Verified:            cres.info.verified != 0,
			LargePagesAvailable: cres.info.largePagesAvailable != 0,
			CPUFreqHz:           uint64(cres.info.cpuFreqHz),
			RequestedIterations: uint32(cres.info.requestedIterations),
			TicExponent:         uint32(cres.info.ticExponent),
			ComplexInCommands:   uint64(cres.info.complexInCommands),
			DictionaryExplicit:  cres.info.dictionaryExplicit != 0,
			RatingModel:         C.GoString(C.nz_bench_rating_model()),
		},
	}
	if res.Status != benchmark.StatusOK {
		return res
	}
	count := int(cres.sampleCount)
	if count > capacity {
		count = capacity
	}
	res.Samples = make([]benchmark.Sample, 0, count)
	for i := 0; i < count; i++ {
		s := samples[i]
		phase, _ := benchmark.PhaseFromNative(uint32(s.phase))
		res.Samples = append(res.Samples, benchmark.Sample{
			Phase:            phase,
			Sample:           uint32(s.sample),
			Iterations:       uint64(s.iterations),
			UnpackBytes:      uint64(s.unpackBytes),
			PackedBytes:      uint64(s.packedBytes),
			WallTicks:        uint64(s.wallTicks),
			WallFreq:         uint64(s.wallFreq),
			CPUTicks:         uint64(s.cpuTicks),
			CPUFreq:          uint64(s.cpuFreq),
			Usage16:          uint64(s.usage16),
			SpeedBytesPerSec: uint64(s.speedBytesPerSec),
			Rating:           uint64(s.rating),
			RatingPerUsage:   uint64(s.ratingPerUsage),
			MIPS:             uint64(s.mips),
			Valid:            s.valid != 0,
			CPUValid:         s.cpuValid != 0,
		})
	}
	return res
}
