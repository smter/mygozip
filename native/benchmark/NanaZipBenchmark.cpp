// Codec benchmark C ABI backed by the pinned NanaZip codecs.
//
// This file intentionally wraps the upstream benchmark implementation already
// compiled into libNanaZipEngine.a (7zip/UI/Common/Bench.cpp) instead of
// reimplementing its data generator, CRC validation, coder setup or timing.
// It calls Bench() through the non-total GUI path (IBenchCallback) exactly as
// NanaZip's BenchmarkDialog does. The benchmark entry loads the external codec
// list once, validates the typed request, applies the memory admission rule and
// records the raw CBenchInfo values plus upstream rating/MIPS formulas.

#include "Common/Common.h"
#include "Common/MyCom.h"
#include "Common/MyException.h"
#include "Common/StringConvert.h"
#include "Common/StringToInt.h"
#include "Common/IntToString.h"
#include "Windows/System.h"
#include "7zip/Common/CreateCoder.h"
#include "7zip/Common/MethodProps.h"
#include "7zip/UI/Common/Bench.h"
#include "7zip/UI/Common/Property.h"
#include "NanaZipEngine.h"

#include <atomic>
#include <chrono>
#include <cstdio>
#include <cstring>
#include <mutex>
#include <string>
#include <vector>

using namespace NWindows;

extern const CExternalCodecs *g_ExternalCodecs_Ptr;

namespace {

const UInt32 kNumThreadsMax = 1u << 12;
const UInt32 kMaxSamples = 64;
const UInt32 kMaxWarmupSamples = 64;
const UInt32 kMaxIterations = 1u << 24;
const UInt32 kMaxProperties = 64;
const size_t kMaxPropertyText = 4096;
const UInt64 kAdditionalSize = (UInt64)1 << 16;
const UInt64 kLzmaEncComplexity = 1200;
const UInt64 kMaxComplexCommands = (UInt64)1 << 62;

void SetMessage(NZBenchResult *result, const char *text)
{
    if (!result)
        return;
    if (!text)
        text = "";
    std::strncpy(result->message, text, sizeof(result->message) - 1);
    result->message[sizeof(result->message) - 1] = 0;
}

NZBenchStatus StatusFromHRESULT(HRESULT hr)
{
    switch (hr) {
    case S_OK: return NZBenchOK;
    case E_ABORT: return NZBenchCancelled;
    case E_NOTIMPL: return NZBenchUnsupported;
    case E_OUTOFMEMORY: return NZBenchOutOfMemory;
    case E_INVALIDARG: return NZBenchInvalidArgument;
    default: return NZBenchFailed;
    }
}

const char *MessageForStatus(NZBenchStatus status, HRESULT hr)
{
    switch (status) {
    case NZBenchOK: return "";
    case NZBenchCancelled: return "benchmark was cancelled";
    case NZBenchInvalidArgument: return "invalid benchmark request or unsupported method property";
    case NZBenchUnsupported: return "the loaded codecs do not support this benchmark method";
    case NZBenchOutOfMemory: return "benchmark memory estimate exceeds the allowed cap";
    default:
        (void)hr;
        return "benchmark failed";
    }
}

bool IsPowerOfTwo(UInt64 v) { return v != 0 && (v & (v - 1)) == 0; }

UInt64 MaxDictionaryBytes()
{
    return (UInt64)1 << (22 + sizeof(size_t) / 4 * 5);
}

UInt64 AutoMemoryCap(UInt64 ram)
{
    // Same 80% default as CCommonMethodProps::InitCommon (HandlerOut.h), with
    // an overflow-safe multiply.
    if (ram == 0)
        return 0;
    if (ram <= (~(UInt64)0) / 80)
        return ram * 80 / 100;
    return ram / 100 * 80;
}

bool AsciiLetter(char c) { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'); }
bool AsciiDigit(char c) { return c >= '0' && c <= '9'; }

bool ValidMethodName(const char *s)
{
    if (!s || !*s)
        return false;
    size_t n = 0;
    for (; s[n]; n++) {
        if (n >= 64)
            return false;
        const char c = s[n];
        if (!AsciiLetter(c) && !AsciiDigit(c) && c != '_' && c != '-' && c != '+')
            return false;
    }
    return true;
}

bool ValidPropertyName(const char *s)
{
    if (!s || !*s)
        return false;
    size_t n = 0;
    for (; s[n]; n++) {
        if (n >= 64)
            return false;
        const char c = s[n];
        if (n == 0) {
            if (!AsciiLetter(c))
                return false;
        } else if (!AsciiLetter(c) && !AsciiDigit(c) && c != '_') {
            return false;
        }
    }
    return true;
}

bool ValidPropertyValue(const char *s)
{
    if (!s || !*s)
        return false;
    size_t n = 0;
    for (; s[n]; n++) {
        if (n >= kMaxPropertyText)
            return false;
        const unsigned char c = (unsigned char)s[n];
        if (c < 0x20 || c > 0x7e)
            return false;
    }
    return true;
}

bool IsReservedProperty(const char *name)
{
    static const char *const reserved[] = {
        "m", "0", "x", "d", "mt", "mts", "af", "freq", "time", "timems",
        "tic", "file", "ds", "df", "p", "password"
    };
    for (size_t i = 0; i < sizeof(reserved) / sizeof(reserved[0]); i++)
        if (StringsAreEqualNoCase_Ascii(name, reserved[i]))
            return true;
    return false;
}

HRESULT EnsureExternalCodecsLoaded(const CExternalCodecs **loadedOut)
{
    if (loadedOut)
        *loadedOut = nullptr;
    // Lock scope: every access to the mutable CExternalCodecs::Codecs/Hashers
    // vectors and every Load() call happens under this mutex. There is no
    // lock-free Size() fast path. nz_initialize (old API) must have completed
    // before any benchmark call; this function does not change that contract.
    // loadedExt records a successful load for the current external codec
    // object. A failed or throwing Load leaves it unset, so the next call
    // retries; CExternalCodecs::Load clears its vectors before repopulating.
    static std::mutex loadMutex;
    static const CExternalCodecs *loadedExt = nullptr;
    std::lock_guard<std::mutex> lock(loadMutex);
    const CExternalCodecs *ext = g_ExternalCodecs_Ptr;
    if (!ext || !ext->IsSet())
        return E_FAIL;
    if (loadedExt == ext) {
        if (loadedOut)
            *loadedOut = ext;
        return S_OK;
    }
    try {
        const HRESULT hr = const_cast<CExternalCodecs *>(ext)->Load();
        if (hr != S_OK)
            return hr;
        if (ext->Codecs.Size() == 0)
            return E_FAIL;
    } catch (...) {
        return E_FAIL;
    }
    loadedExt = ext;
    if (loadedOut)
        *loadedOut = ext;
    return S_OK;
}

struct BenchRun {
    const NZBenchRequest *req = nullptr;
    const NZBenchCallbacks *cb = nullptr;
    NZBenchResult *result = nullptr;
    NZBenchSample *samples = nullptr;
    uint32_t sampleCapacity = 0;
    uint32_t sampleCount = 0;
    uint32_t phase = NZBenchPhaseEncode;
    uint32_t sampleIndex = 0;
    bool warmup = true;
    UInt64 dictionaryBytes = 0;
    UInt64 inputBytes = 0;
    UInt64 encodeTotalBytes = 0;
    bool finalEncodeSeen = false;
    bool finalDecodeSeen = false;
    std::atomic<bool> cancel{false};
    std::chrono::steady_clock::time_point lastReport{};
    bool haveReported = false;

    bool CheckCancel()
    {
        if (cancel.load(std::memory_order_relaxed))
            return true;
        if (cb && cb->cancelled && cb->cancelled(cb->context)) {
            cancel.store(true, std::memory_order_relaxed);
            return true;
        }
        return false;
    }

    bool ReportProgress(uint32_t currentPhase, uint32_t sample, UInt64 done, UInt64 total)
    {
        if (CheckCancel())
            return false;
        if (!cb || !cb->progress)
            return true;
        const auto now = std::chrono::steady_clock::now();
        if (haveReported && now - lastReport < std::chrono::milliseconds(50))
            return true;
        lastReport = now;
        haveReported = true;
        if (!cb->progress(cb->context, currentPhase, sample, done, total)) {
            cancel.store(true, std::memory_order_relaxed);
            return false;
        }
        return true;
    }

    HRESULT OnResult(const CBenchInfo &info, bool final, bool encode)
    {
        if (CheckCancel())
            return E_ABORT;
        const uint32_t phaseValue = encode
            ? (warmup ? NZBenchPhaseWarmupEncode : NZBenchPhaseEncode)
            : (warmup ? NZBenchPhaseWarmupDecode : NZBenchPhaseDecode);
        if (!final) {
            const UInt64 total = encode ? encodeTotalBytes : 0;
            if (!ReportProgress(phaseValue, sampleIndex, info.UnpackSize, total))
                return E_ABORT;
            return S_OK;
        }
        if (encode)
            finalEncodeSeen = true;
        else
            finalDecodeSeen = true;
        if (warmup)
            return S_OK;
        if (sampleCount >= sampleCapacity) {
            SetMessage(result, "benchmark sample buffer is too small");
            return E_FAIL;
        }
        NZBenchSample &s = samples[sampleCount++];
        std::memset(&s, 0, sizeof(s));
        s.phase = encode ? (uint32_t)NZBenchPhaseEncode : (uint32_t)NZBenchPhaseDecode;
        s.sample = sampleIndex;
        s.iterations = info.NumIterations;
        s.unpackBytes = info.UnpackSize;
        s.packedBytes = info.PackSize;
        s.wallTicks = info.GlobalTime;
        s.wallFreq = info.GlobalFreq;
        s.cpuTicks = info.UserTime;
        s.cpuFreq = info.UserFreq;
        const bool valid = info.GlobalTime != 0 && info.GlobalFreq != 0 &&
                           info.NumIterations != 0 && info.UnpackSize != 0;
        const bool cpuValid = info.UserFreq != 0 && info.UserTime != 0;
        s.valid = valid ? 1u : 0u;
        s.cpuValid = cpuValid ? 1u : 0u;
        if (valid) {
            s.usage16 = cpuValid ? info.GetUsage() : 0;
            s.speedBytesPerSec = info.GetUnpackSizeSpeed();
            const UInt64 rating = encode
                ? info.GetRating_LzmaEnc(dictionaryBytes)
                : info.GetRating_LzmaDec();
            s.rating = rating;
            s.ratingPerUsage = cpuValid ? info.GetRatingPerUsage(rating) : 0;
            s.mips = (rating + 500000) / 1000000;
        }
        return S_OK;
    }
};

class BenchCallback Z7_final : public IBenchCallback
{
public:
    BenchRun *run = nullptr;
    HRESULT SetEncodeResult(const CBenchInfo &info, bool final) Z7_override
    {
        return run ? run->OnResult(info, final, true) : E_FAIL;
    }
    HRESULT SetDecodeResult(const CBenchInfo &info, bool final) Z7_override
    {
        return run ? run->OnResult(info, final, false) : E_FAIL;
    }
};

struct ParsedRequest {
    std::string method;
    CObjectVector<CProperty> props;
    UInt64 dictionaryBytes = 0; // reported dictionary (0 when not a dictionary method)
    UInt64 dictForSize = 0;     // upstream Get_Lzma_DicSize sizing basis
    UInt64 inputBytes = 0;      // dictForSize + 64 KiB
    UInt32 threads = 0;
    UInt32 tic = 0;
    UInt64 complexInCommands = 0;
    UInt32 dictionaryExplicit = 0;
    UInt32 requestedIterations = 0;
};

HRESULT ParseRequest(const NZBenchRequest *req, ParsedRequest &out)
{
    if (req->flags != 0)
        return E_INVALIDARG;
    if (req->level < -1 || req->level > 49)
        return E_INVALIDARG;
    if (req->threads > kNumThreadsMax)
        return E_INVALIDARG;
    if (req->iterations == 0 || req->iterations > kMaxIterations)
        return E_INVALIDARG;
    if (req->warmupSamples > kMaxWarmupSamples)
        return E_INVALIDARG;
    if (req->samples == 0 || req->samples > kMaxSamples)
        return E_INVALIDARG;
    if (req->propertyCount > kMaxProperties)
        return E_INVALIDARG;
    if (req->propertyCount != 0 && (!req->propertyNames || !req->propertyValues))
        return E_INVALIDARG;
    const char *methodName = (req->method && req->method[0]) ? req->method : "LZMA";
    if (!ValidMethodName(methodName))
        return E_INVALIDARG;
    out.method = methodName;

    UInt64 dict = req->dictionaryBytes;
    if (dict != 0) {
        if (!IsPowerOfTwo(dict) || dict < ((UInt64)1 << 18) || dict > MaxDictionaryBytes())
            return E_INVALIDARG;
    }

    COneMethodInfo method;
    method.MethodName = out.method.c_str();
    if (req->level >= 0)
        method.AddProp_Level((UInt32)req->level);
    if (dict != 0) {
        UString value = GetUnicodeString((std::to_string((unsigned long long)dict) + "b").c_str());
        NCOM::CPropVariant pv;
        pv = value;
        RINOK(method.ParseMethodFromPROPVARIANT(UString("d"), pv))
    }
    out.dictForSize = method.Get_Lzma_DicSize();
    if (out.dictForSize == 0 || out.dictForSize > MaxDictionaryBytes())
        return E_INVALIDARG;
    if (out.dictForSize > (~(UInt64)0) - kAdditionalSize)
        return E_INVALIDARG;
    out.inputBytes = out.dictForSize + kAdditionalSize;
    out.dictionaryExplicit = dict != 0 ? 1u : 0u;
    const bool lzmaFamily = StringsAreEqualNoCase_Ascii(methodName, "LZMA") ||
                            StringsAreEqualNoCase_Ascii(methodName, "LZMA2");
    // PPMd/Deflate etc. have no dictionary concept here; do not report the
    // LZMA sizing default as their dictionary. The sizing basis is still used
    // for the generated input size (upstream benchCallback path).
    out.dictionaryBytes = dict != 0 ? dict : (lzmaFamily ? out.dictForSize : 0);

    // Validate and collect extra method properties (names/values are ASCII).
    std::vector<std::string> seen;
    for (UInt32 i = 0; i < req->propertyCount; i++) {
        const char *name = req->propertyNames[i];
        const char *value = req->propertyValues[i];
        if (!ValidPropertyName(name) || IsReservedProperty(name) || !ValidPropertyValue(value))
            return E_INVALIDARG;
        std::string lower(name);
        for (char &c : lower)
            if (c >= 'A' && c <= 'Z')
                c = (char)(c - 'A' + 'a');
        for (const std::string &prior : seen)
            if (prior == lower)
                return E_INVALIDARG;
        seen.push_back(lower);

        NCOM::CPropVariant pv;
        const wchar_t *end = nullptr;
        const UString us = GetUnicodeString(value);
        const UInt64 number = ConvertStringToUInt64(us, &end);
        if (end && *end == 0 && !us.IsEmpty() && number <= 0xFFFFFFFFu)
            pv = (UInt32)number;
        else if (end && *end == 0 && !us.IsEmpty())
            pv = number;
        else
            pv = us;
        RINOK(method.ParseMethodFromPROPVARIANT(GetUnicodeString(name), pv))
        CProperty prop;
        prop.Name = GetUnicodeString(name);
        prop.Value = us;
        out.props.Add(prop);
    }

    // Build the upstream property list. Typed fields are authoritative.
    {
        CProperty prop;
        prop.Name = "m";
        prop.Value = GetUnicodeString(out.method.c_str());
        out.props.Insert(0, prop);
    }
    if (req->level >= 0) {
        CProperty prop;
        prop.Name = "x";
        prop.Value = GetUnicodeString(std::to_string((long long)req->level).c_str());
        out.props.Add(prop);
    }
    if (req->threads != 0) {
        CProperty prop;
        prop.Name = "mt";
        prop.Value = GetUnicodeString(std::to_string((unsigned long long)req->threads).c_str());
        out.props.Add(prop);
    }
    if (dict != 0) {
        CProperty prop;
        prop.Name = "d";
        prop.Value = GetUnicodeString((std::to_string((unsigned long long)dict) + "b").c_str());
        out.props.Add(prop);
    }

    // Map the requested encode iterations to the upstream tic budget:
    // complexInCommands = 1<<v, encode iterations = complexInCommands /
    // (inputBytes * 1200), clamped to at least 1. Choose the smallest v whose
    // budget is at least the requested target.
    if (out.inputBytes > (~(UInt64)0) / kLzmaEncComplexity)
        return E_INVALIDARG;
    const UInt64 numCommands = out.inputBytes * kLzmaEncComplexity;
    if ((UInt64)req->iterations > (~(UInt64)0) / numCommands)
        return E_INVALIDARG;
    const UInt64 target = numCommands * (UInt64)req->iterations;
    if (target == 0 || target > kMaxComplexCommands)
        return E_INVALIDARG;
    UInt32 v = 0;
    while (v < 63 && ((UInt64)1 << v) < target)
        v++;
    if (v >= 63)
        return E_INVALIDARG;
    out.tic = v;
    out.complexInCommands = (UInt64)1 << v;
    out.requestedIterations = req->iterations;
    {
        CProperty prop;
        prop.Name = "tic";
        prop.Value = GetUnicodeString(std::to_string((unsigned long long)v).c_str());
        out.props.Add(prop);
    }

    out.threads = req->threads;
    if (out.threads == 0) {
        out.threads = NWindows::NSystem::GetNumberOfProcessors();
        if (out.threads == 0 || out.threads > kNumThreadsMax)
            return E_INVALIDARG;
    }
    return S_OK;
}

} // namespace

extern "C" {

uint64_t nz_bench_memory_estimate(uint32_t threads, int32_t level,
                                  uint64_t dictionaryBytes, uint32_t totalBench)
{
    return GetBenchMemoryUsage(threads, (int)level, dictionaryBytes, totalBench != 0);
}

bool nz_bench_large_pages_available(void)
{
    // Z7_LARGE_PAGES is not defined for this build. Never claim large pages or
    // attempt to elevate privileges; the platform permission path is absent.
    return false;
}

const char *nz_bench_clock_source(void)
{
    return "upstream gettimeofday+times (POSIX) / QueryPerformanceCounter+GetProcessTimes (Windows)";
}

const char *nz_bench_rating_model(void)
{
    return "lzma-normalized-reference";
}

NZBenchStatus nz_bench_run(const NZBenchRequest *request, const NZBenchCallbacks *callbacks,
                           NZBenchResult *result, NZBenchSample *samples,
                           uint32_t sampleCapacity)
{
    if (!result)
        return NZBenchInvalidArgument;
    std::memset(result, 0, sizeof(*result));
    result->status = NZBenchInvalidArgument;
    if (!request || request->structSize < sizeof(NZBenchRequest) ||
        request->version != NZ_BENCH_ABI_VERSION) {
        SetMessage(result, "invalid benchmark request layout");
        return NZBenchInvalidArgument;
    }
    if (callbacks && (callbacks->structSize < sizeof(NZBenchCallbacks) ||
                      callbacks->version != NZ_BENCH_ABI_VERSION)) {
        SetMessage(result, "invalid benchmark callbacks layout");
        return NZBenchInvalidArgument;
    }
    if (request->samples == 0 || request->samples > kMaxSamples ||
        sampleCapacity / 2u < request->samples) {
        SetMessage(result, "benchmark sample buffer is too small or sample count is invalid");
        return NZBenchInvalidArgument;
    }
    if (!samples) {
        SetMessage(result, "benchmark sample buffer is too small");
        return NZBenchInvalidArgument;
    }
    if (callbacks && callbacks->cancelled && callbacks->cancelled(callbacks->context)) {
        result->status = NZBenchCancelled;
        SetMessage(result, "benchmark was cancelled");
        return NZBenchCancelled;
    }

    const CExternalCodecs *externalCodecs = nullptr;
    HRESULT hr = EnsureExternalCodecsLoaded(&externalCodecs);
    if (hr != S_OK) {
        result->status = StatusFromHRESULT(hr);
        SetMessage(result, "engine codec list is not available; initialize the engine first");
        return result->status;
    }

    ParsedRequest parsed;
    hr = ParseRequest(request, parsed);
    if (hr != S_OK) {
        result->status = StatusFromHRESULT(hr);
        SetMessage(result, MessageForStatus(result->status, hr));
        return result->status;
    }

    // Memory admission: GetBenchMemoryUsage + 1 MiB margin must fit the
    // explicit cap or Auto = 80% physical RAM. The estimate is not RSS and the
    // worker is not an OS sandbox.
    size_t ramSize = 0;
    const bool ramDefined = NWindows::NSystem::GetRamSize(ramSize);
    const UInt64 ramBytes = ramDefined ? (UInt64)ramSize : 0;
    UInt64 cap = request->memoryCapBytes;
    if (cap == 0) {
        if (!ramDefined || ramBytes == 0) {
            result->status = NZBenchOutOfMemory;
            SetMessage(result, "physical RAM is unavailable; an explicit memory cap is required");
            return result->status;
        }
        cap = AutoMemoryCap(ramBytes);
    }
    const UInt64 estimate = GetBenchMemoryUsage(parsed.threads, (int)request->level,
                                                parsed.dictForSize, false);
    if (estimate == 0 || estimate > (~(UInt64)0) - (1u << 20) ||
        estimate + (1u << 20) > cap) {
        result->status = NZBenchOutOfMemory;
        SetMessage(result, "benchmark memory estimate exceeds the allowed cap");
        return result->status;
    }

    result->info.dictionaryBytes = parsed.dictionaryBytes;
    result->info.dictionaryExplicit = parsed.dictionaryExplicit;
    result->info.inputBytes = parsed.inputBytes;
    result->info.memoryEstimateBytes = estimate;
    result->info.memoryCapBytes = cap;
    result->info.ramBytes = ramBytes;
    result->info.threads = parsed.threads;
    result->info.warmupSamples = request->warmupSamples;
    result->info.samples = request->samples;
    result->info.largePagesAvailable = nz_bench_large_pages_available() ? 1u : 0u;
    result->info.cpuFreqHz = 0;
    result->info.requestedIterations = parsed.requestedIterations;
    result->info.ticExponent = parsed.tic;
    result->info.complexInCommands = parsed.complexInCommands;

    BenchRun run;
    run.req = request;
    run.cb = callbacks;
    run.result = result;
    run.samples = samples;
    run.sampleCapacity = sampleCapacity;
    run.dictionaryBytes = parsed.dictForSize;
    run.inputBytes = parsed.inputBytes;
    {
        const UInt64 complexInCommands = (UInt64)1 << parsed.tic;
        const UInt64 numCommands = parsed.inputBytes * kLzmaEncComplexity;
        UInt64 encodeIterations = complexInCommands / numCommands;
        if (encodeIterations == 0)
            encodeIterations = 1;
        if (parsed.inputBytes <= (~(UInt64)0) / encodeIterations)
            run.encodeTotalBytes = parsed.inputBytes * encodeIterations;
    }

    BenchCallback callback;
    callback.run = &run;
    const UInt32 totalCalls = request->warmupSamples + request->samples;
    for (UInt32 i = 0; i < totalCalls; i++) {
        if (run.CheckCancel()) {
            result->status = NZBenchCancelled;
            result->sampleCount = 0;
            result->info.verified = 0;
            SetMessage(result, "benchmark was cancelled");
            return NZBenchCancelled;
        }
        run.warmup = i < request->warmupSamples;
        run.sampleIndex = run.warmup ? i : (i - request->warmupSamples);
        run.finalEncodeSeen = false;
        run.finalDecodeSeen = false;
        const uint32_t samplesBefore = run.sampleCount;
        hr = S_OK;
        try {
            hr = Bench(externalCodecs, nullptr, &callback, parsed.props, 1, false, nullptr);
        } catch (const CSystemException &e) {
            hr = e.ErrorCode;
        } catch (...) {
            hr = E_FAIL;
        }
        if (hr == S_OK) {
            const bool measured = !run.warmup;
            const bool complete = run.finalEncodeSeen && run.finalDecodeSeen &&
                (!measured || run.sampleCount == samplesBefore + 2u);
            if (!complete) {
                result->status = NZBenchFailed;
                result->sampleCount = 0;
                result->info.verified = 0;
                SetMessage(result, "benchmark did not deliver complete encode/decode final results");
                return NZBenchFailed;
            }
        }
        if (hr != S_OK) {
            result->status = StatusFromHRESULT(hr);
            result->sampleCount = 0;
            result->info.verified = 0;
            if (result->status == NZBenchFailed) {
                char text[96];
                std::snprintf(text, sizeof(text), "benchmark failed (hr=0x%08x)", (unsigned)hr);
                SetMessage(result, text);
            } else {
                SetMessage(result, MessageForStatus(result->status, hr));
            }
            return result->status;
        }
    }
    if (run.sampleCount != request->samples * 2u) {
        result->status = NZBenchFailed;
        result->sampleCount = 0;
        result->info.verified = 0;
        SetMessage(result, "benchmark did not produce the expected sample count");
        return NZBenchFailed;
    }
    result->sampleCount = run.sampleCount;
    result->info.verified = 1;
    result->info.encoderThreads = 0;
    for (UInt32 i = 0; i < run.sampleCount; i++) {
        if (samples[i].phase == (uint32_t)NZBenchPhaseEncode) {
            result->info.packedBytes = samples[i].packedBytes;
            // CBenchInfo final encode UnpackSize is the sum of kBufferSize over
            // encoder threads; NumIterations is the separate iteration count
            // (Bench.cpp:2059-2065, Bench.h:23-30). Divide only when exact.
            if (parsed.inputBytes != 0 && samples[i].unpackBytes % parsed.inputBytes == 0) {
                const UInt64 threads = samples[i].unpackBytes / parsed.inputBytes;
                if (threads <= 0xFFFFFFFFu)
                    result->info.encoderThreads = (UInt32)threads;
            }
            break;
        }
    }
    result->status = NZBenchOK;
    SetMessage(result, "");
    return NZBenchOK;
}

} // extern "C"
