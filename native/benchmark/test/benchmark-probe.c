/* Private C ABI probe for the MyGoZip codec benchmark. */
#include "NanaZipEngine.h"
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static int failures = 0;
static void check(bool cond, const char *what)
{
    if (!cond) {
        printf("FAIL: %s\n", what);
        failures++;
    } else {
        printf("PASS: %s\n", what);
    }
}

typedef struct {
    int progressCalls;
    int cancelAfter; /* >0: cancel on that progress call; -1: immediate */
    uint32_t lastPhase;
    uint64_t lastDone;
    uint64_t lastTotal;
} ProbeCtx;

static bool progress_cb(void *ctx, uint32_t phase, uint32_t sample, uint64_t done, uint64_t total)
{
    ProbeCtx *p = (ProbeCtx *)ctx;
    (void)sample;
    p->progressCalls++;
    p->lastPhase = phase;
    p->lastDone = done;
    p->lastTotal = total;
    if (p->cancelAfter > 0 && p->progressCalls >= p->cancelAfter)
        return false;
    return true;
}

static bool cancelled_cb(void *ctx)
{
    ProbeCtx *p = (ProbeCtx *)ctx;
    return p->cancelAfter == -1;
}

static NZBenchRequest make_request(const char *method)
{
    NZBenchRequest r;
    memset(&r, 0, sizeof(r));
    r.structSize = (uint32_t)sizeof(r);
    r.version = NZ_BENCH_ABI_VERSION;
    r.method = method;
    r.level = 1;
    r.dictionaryBytes = (uint64_t)1 << 18;
    r.threads = 1;
    r.iterations = 1;
    r.warmupSamples = 1;
    r.samples = 3;
    r.memoryCapBytes = 0;
    return r;
}

static NZBenchCallbacks make_callbacks(ProbeCtx *ctx)
{
    NZBenchCallbacks cb;
    memset(&cb, 0, sizeof(cb));
    cb.structSize = (uint32_t)sizeof(cb);
    cb.version = NZ_BENCH_ABI_VERSION;
    cb.context = ctx;
    cb.progress = progress_cb;
    cb.cancelled = cancelled_cb;
    return cb;
}

int main(int argc, char **argv)
{
    if (argc < 2) {
        fprintf(stderr, "usage: %s <module-dir>\n", argv[0]);
        return 2;
    }
    char *msg = NULL;
    NZStatus init = nz_initialize(argv[1], &msg);
    if (init != NZStatusOK) {
        fprintf(stderr, "nz_initialize failed: %d %s\n", (int)init, msg ? msg : "");
        return 1;
    }
    if (msg) free(msg);

    NZBenchSample samples[16];
    NZBenchResult res;
    ProbeCtx ctx;
    NZBenchCallbacks cb;
    NZBenchStatus st;
    NZBenchRequest r;

    check(nz_bench_large_pages_available() == false, "large pages unavailable in this build");
    check(nz_bench_clock_source() != NULL && nz_bench_clock_source()[0] != 0, "clock source is reported");
    check(strcmp(nz_bench_rating_model(), "lzma-normalized-reference") == 0, "rating model is labeled as LZMA-normalized reference");
    check(nz_bench_memory_estimate(1, 1, (uint64_t)1 << 18, 0) > 0, "memory estimate is positive");

    /* Real LZMA2 encode/decode, warmup + 3 measured samples, upstream raw clocks. */
    memset(&ctx, 0, sizeof(ctx));
    cb = make_callbacks(&ctx);
    r = make_request("LZMA2");
    memset(samples, 0, sizeof(samples));
    memset(&res, 0, sizeof(res));
    st = nz_bench_run(&r, &cb, &res, samples, 16);
    check(st == NZBenchOK, "LZMA2 run succeeds");
    check(res.status == NZBenchOK, "LZMA2 result status OK");
    check(res.sampleCount == 6, "LZMA2 yields 2 samples per measured sample");
    check(res.info.verified == 1, "LZMA2 upstream CRC verification passed");
    check(res.info.dictionaryBytes == ((uint64_t)1 << 18), "dictionary bytes reported");
    check(res.info.dictionaryExplicit == 1, "explicit dictionary flag reported");
    check(res.info.inputBytes == ((uint64_t)1 << 18) + 65536u, "input bytes = dictionary + 64KiB");
    check(res.info.requestedIterations == 1, "requested iterations recorded");
    check(res.info.ticExponent > 0 && res.info.complexInCommands == ((uint64_t)1 << res.info.ticExponent), "tic/complex command mapping recorded");
    check(res.info.memoryEstimateBytes == nz_bench_memory_estimate(1, 1, (uint64_t)1 << 18, 0), "memory estimate matches native helper");
    check(res.info.memoryCapBytes == res.info.ramBytes * 80 / 100, "Auto cap is 80% of reported RAM");
    check(res.info.memoryEstimateBytes > 0, "memory estimate reported");
    check(res.info.memoryCapBytes > 0 && res.info.ramBytes > 0, "Auto memory cap and RAM reported");
    check(res.info.threads == 1, "thread count reported");
    check(res.info.encoderThreads >= 1, "encoder threads derived");
    check(res.info.largePagesAvailable == 0, "large pages false in result");
    check(res.info.cpuFreqHz == 0, "CPU MHz not fabricated");
    check(ctx.progressCalls > 0, "progress callback observed");
    check(samples[0].phase == NZBenchPhaseEncode && samples[0].sample == 0, "encode sample 0");
    check(samples[1].phase == NZBenchPhaseDecode && samples[1].sample == 0, "decode sample 0");
    check(samples[4].phase == NZBenchPhaseEncode && samples[4].sample == 2, "encode sample 2");
    check(samples[5].phase == NZBenchPhaseDecode && samples[5].sample == 2, "decode sample 2");
    check(samples[1].iterations != (uint64_t)res.info.requestedIterations, "decode iterations are raw SDK values, not requested iterations");
    {
        int i;
        int cpuValidCount = 0;
        int validCount = 0;
        for (i = 0; i < 6; i++) {
            NZBenchSample *s = &samples[i];
            if (s->valid) {
                validCount++;
                check(s->wallTicks > 0 && s->wallFreq > 0, "valid sample has raw wall clock");
                check(s->iterations > 0, "valid sample has iterations");
                check(s->unpackBytes > 0, "valid sample has unpack bytes");
                check(s->speedBytesPerSec > 0, "valid sample has speed");
                check(s->rating > 0, "valid sample has rating");
                check(s->mips == (s->rating + 500000u) / 1000000u, "MIPS rounding matches upstream");
                if (s->cpuValid) {
                    cpuValidCount++;
                    check(s->cpuTicks > 0 && s->cpuFreq > 0, "cpuValid sample has CPU ticks/freq");
                    check(s->usage16 > 0, "cpuValid sample has usage");
                    check(s->ratingPerUsage > 0, "cpuValid sample has rating per usage");
                } else {
                    check(s->usage16 == 0 && s->ratingPerUsage == 0, "zero CPU ticks do not fabricate usage");
                }
            }
        }
        check(validCount == 6, "all six samples have valid statistics");
        check(cpuValidCount > 0, "at least one sample has nonzero CPU ticks");
    }

    /* Default method is upstream LZMA. */
    memset(&ctx, 0, sizeof(ctx));
    cb = make_callbacks(&ctx);
    r = make_request(NULL);
    r.dictionaryBytes = 0;
    st = nz_bench_run(&r, &cb, &res, samples, 16);
    check(st == NZBenchOK && res.sampleCount == 6 && res.info.verified == 1, "default method LZMA succeeds");
    check(res.info.dictionaryBytes == ((uint64_t)1 << 18) && res.info.dictionaryExplicit == 0, "default LZMA dictionary is reported from level");

    /* Unknown codec must be unsupported, not a fake success. */
    memset(&ctx, 0, sizeof(ctx));
    cb = make_callbacks(&ctx);
    r = make_request("NO_SUCH_CODEC");
    st = nz_bench_run(&r, &cb, &res, samples, 16);
    check(st == NZBenchUnsupported && res.sampleCount == 0, "unknown method is unsupported");

    /* Invalid arguments. */
    memset(&ctx, 0, sizeof(ctx));
    cb = make_callbacks(&ctx);
    r = make_request("LZMA2");
    r.dictionaryBytes = 300000;
    st = nz_bench_run(&r, &cb, &res, samples, 16);
    check(st == NZBenchInvalidArgument, "non-power-of-two dictionary rejected");
    r = make_request("LZMA2");
    r.threads = 5000;
    st = nz_bench_run(&r, &cb, &res, samples, 16);
    check(st == NZBenchInvalidArgument, "too many threads rejected");
    r = make_request("LZMA2");
    r.iterations = 0;
    st = nz_bench_run(&r, &cb, &res, samples, 16);
    check(st == NZBenchInvalidArgument, "zero iterations rejected");
    r = make_request("LZMA2");
    r.samples = 0;
    st = nz_bench_run(&r, &cb, &res, samples, 16);
    check(st == NZBenchInvalidArgument, "zero samples rejected");
    r = make_request("LZMA2");
    st = nz_bench_run(&r, &cb, &res, samples, 2);
    check(st == NZBenchInvalidArgument, "small sample buffer rejected");
    r = make_request("LZMA2");
    r.version = 99;
    st = nz_bench_run(&r, &cb, &res, samples, 16);
    check(st == NZBenchInvalidArgument, "bad request version rejected");
    r = make_request("LZMA2");
    cb.version = 99;
    st = nz_bench_run(&r, &cb, &res, samples, 16);
    check(st == NZBenchInvalidArgument, "bad callbacks version rejected");
    {
        const char *names[1] = { "password" };
        const char *values[1] = { "x" };
        memset(&ctx, 0, sizeof(ctx));
        cb = make_callbacks(&ctx);
        r = make_request("LZMA2");
        r.propertyNames = names;
        r.propertyValues = values;
        r.propertyCount = 1;
        st = nz_bench_run(&r, &cb, &res, samples, 16);
        check(st == NZBenchInvalidArgument, "credential property rejected");
    }
    {
        const char *names[1] = { "d" };
        const char *values[1] = { "262144" };
        r = make_request("LZMA2");
        r.propertyNames = names;
        r.propertyValues = values;
        r.propertyCount = 1;
        st = nz_bench_run(&r, &cb, &res, samples, 16);
        check(st == NZBenchInvalidArgument, "typed dictionary property rejected");
    }
    {
        const char *names[1] = { "pass" };
        const char *values[1] = { "1" };
        r = make_request("BZip2");
        r.warmupSamples = 0;
        r.samples = 1;
        r.propertyNames = names;
        r.propertyValues = values;
        r.propertyCount = 1;
        memset(&ctx, 0, sizeof(ctx));
        cb = make_callbacks(&ctx);
        st = nz_bench_run(&r, &cb, &res, samples, 16);
        check(st == NZBenchOK && res.sampleCount == 2 && res.info.verified == 1, "pass is a valid method property (BZip2)");
    }
    {
        r = make_request("Deflate");
        r.dictionaryBytes = 0;
        r.warmupSamples = 0;
        r.samples = 1;
        memset(&ctx, 0, sizeof(ctx));
        cb = make_callbacks(&ctx);
        st = nz_bench_run(&r, &cb, &res, samples, 16);
        check(st == NZBenchOK && res.sampleCount == 2 && res.info.verified == 1, "Deflate runs with its method default dictionary");
        check(res.info.dictionaryBytes == 0 && res.info.dictionaryExplicit == 0, "Deflate does not claim an LZMA dictionary");
        check(res.info.inputBytes > 65536u, "Deflate still reports the generated input size basis");
    }
    {
        r = make_request("PPMd");
        r.dictionaryBytes = 0;
        r.warmupSamples = 0;
        r.samples = 1;
        memset(&ctx, 0, sizeof(ctx));
        cb = make_callbacks(&ctx);
        st = nz_bench_run(&r, &cb, &res, samples, 16);
        check(st == NZBenchOK && res.sampleCount == 2 && res.info.verified == 1, "PPMd runs with its method default parameters");
        check(res.info.dictionaryBytes == 0, "PPMd does not claim an LZMA dictionary");
    }
    {
        const char *names[1] = { "file" };
        const char *values[1] = { "x" };
        r = make_request("LZMA2");
        r.propertyNames = names;
        r.propertyValues = values;
        r.propertyCount = 1;
        st = nz_bench_run(&r, &cb, &res, samples, 16);
        check(st == NZBenchInvalidArgument, "file property is rejected (no user data)");
    }
    {
        const char *names[2] = { "pass", "PASS" };
        const char *values[2] = { "1", "2" };
        r = make_request("BZip2");
        r.propertyNames = names;
        r.propertyValues = values;
        r.propertyCount = 2;
        st = nz_bench_run(&r, &cb, &res, samples, 16);
        check(st == NZBenchInvalidArgument, "duplicate property names rejected case-insensitively");
    }
    {
        const char *names[1] = { "pass" };
        const char *values[1] = { "Ã©" };
        r = make_request("BZip2");
        r.propertyNames = names;
        r.propertyValues = values;
        r.propertyCount = 1;
        st = nz_bench_run(&r, &cb, &res, samples, 16);
        check(st == NZBenchInvalidArgument, "non-ASCII property value rejected");
    }
    {
        r = make_request("LZMA2");
        r.flags = 1;
        st = nz_bench_run(&r, &cb, &res, samples, 16);
        check(st == NZBenchInvalidArgument, "nonzero flags rejected");
    }
    {
        r = make_request("LZMA2");
        r.dictionaryBytes = (uint64_t)1 << 32;
        r.iterations = 1u << 24;
        st = nz_bench_run(&r, &cb, &res, samples, 16);
        check(st == NZBenchInvalidArgument, "overflowing tic target rejected with checked arithmetic");
    }

    /* Memory admission. */
    memset(&ctx, 0, sizeof(ctx));
    cb = make_callbacks(&ctx);
    r = make_request("LZMA2");
    r.memoryCapBytes = (uint64_t)1 << 20;
    st = nz_bench_run(&r, &cb, &res, samples, 16);
    check(st == NZBenchOutOfMemory && res.sampleCount == 0, "explicit memory cap rejects before allocation");

    /* Immediate cancellation. */
    memset(&ctx, 0, sizeof(ctx));
    ctx.cancelAfter = -1;
    cb = make_callbacks(&ctx);
    r = make_request("LZMA2");
    st = nz_bench_run(&r, &cb, &res, samples, 16);
    check(st == NZBenchCancelled && res.sampleCount == 0, "immediate cancel returns cancelled");

    /* Cancellation through the upstream progress callback. */
    memset(&ctx, 0, sizeof(ctx));
    ctx.cancelAfter = 1;
    cb = make_callbacks(&ctx);
    r = make_request("LZMA2");
    r.warmupSamples = 0;
    r.samples = 1;
    r.iterations = 2;
    st = nz_bench_run(&r, &cb, &res, samples, 16);
    check(st == NZBenchCancelled && res.sampleCount == 0 && ctx.progressCalls >= 1, "progress cancel returns cancelled without partial success");

    /* The same process can run a successful benchmark after cancellation. */
    memset(&ctx, 0, sizeof(ctx));
    cb = make_callbacks(&ctx);
    r = make_request("LZMA2");
    r.warmupSamples = 0;
    r.samples = 1;
    st = nz_bench_run(&r, &cb, &res, samples, 16);
    check(st == NZBenchOK && res.sampleCount == 2 && res.info.verified == 1, "benchmark works after cancellation");

    if (failures != 0) {
        printf("RESULT: FAIL (%d)\n", failures);
        return 1;
    }
    printf("RESULT: PASS\n");
    return 0;
}
