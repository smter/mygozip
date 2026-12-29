# native/benchmark

Codec benchmark C ABI (`nz_bench_run` and helpers in `native/engine/NanaZipEngine.h`), implemented in `NanaZipBenchmark.cpp` and linked into `libNanaZipEngine.a` by `native/Makefile`.

It wraps the pinned upstream `7zip/UI/Common/Bench.cpp` entry point through the
non-total GUI `IBenchCallback` path (the same path as NanaZip `BenchmarkDialog`),
with real codecs from the loaded modules, fixed generated input, upstream CRC
validation, raw `CBenchInfo` wall/CPU ticks and frequencies, and the upstream
LZMA-normalized reference rating and MIPS rounding.

Key mapping (see ticket `.scratch/mygozip-implementation/issues/66-native-benchmark.md`):

- Default method: upstream `LZMA` (not the product compression default `LZMA2`).
- `level` -1 omits `x`; 0..49 is passed through as `x`; the product UI range comes
  from the catalog (Maximum 7 / Ultra 9 are not redefined).
- `dictionaryBytes` explicit is passed as `d`; methods that do not accept `d`
  (for example Deflate/PPMd) must pass 0 and use their method defaults.
- `threads` is the benchmark encoder thread count (`mt`); 0 uses the upstream
  automatic count. `mt` is rejected as an extra property because upstream parses
  it as the benchmark thread count, not as a method property.
- `iterations` is an encode target mapped to upstream `tic` with checked 64-bit
  arithmetic; per-sample `iterations` are the raw SDK values and may differ.
- `memoryCapBytes` 0 selects Auto = 80% of physical RAM (overflow safe); the
  native `GetBenchMemoryUsage` estimate plus a 1 MiB margin must fit before any
  allocation. The upstream GUI 15/16 RAM value is only a separate reference.
- Large pages are not compiled in (`Z7_LARGE_PAGES` is undefined): reported false,
  no privilege escalation, no OS sandbox claim.
- Content verification is the upstream encode packed-CRC stability and decode
  output-CRC-equals-input check; `verified` is 1 only when the SDK returns S_OK
  and every encode/decode final callback arrived.
- `context` is opaque; the worker wiring task passes a `cgo.Handle` later.

Build/test (private OUT under tmp; uses the existing engine lib read-only for the
probe; a full private lib rebuild is done by the native build):

```sh
native/benchmark/test/run-probe.sh
```

`internal/benchmark` holds the pure-Go typed request/result model, validation,
formula helpers and summaries; it never links native code.
