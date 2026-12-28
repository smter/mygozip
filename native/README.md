# Native engine and worker (MyGoZip)

This directory builds the real NanaZip engine from the pinned stable source tag
and exposes it to the product through a separate worker process. It is the
implementation unit tracked by
[`.scratch/mygozip-implementation/issues/04-native-engine-worker.md`](../.scratch/mygozip-implementation/issues/04-native-engine-worker.md).

**Status (2026-12-28).** Verified on macOS 27.2.1 arm64: stable tag `7.0.1935.0`
(`b41904d1c7d5ea8401af91b107f8f6c9411d3df5`) builds `NanaZip.Core.so` plus the
C ABI library, and the Go+cgo engine worker passes protocol, password, cancel,
malformed-archive and independent-oracle create/extract tests. The SafeFS
product path is wired: `extractApproved` and `createToStage` stream through
approved output callbacks into an inherited `internal/safefs` staging handle,
and the host publishes with `Root.Commit`. Legacy path-writing `extract` and
`create` requests remain only in an explicit probe mode. A Windows x64
**feasibility probe** also compiled the same engine with MinGW-w64 and ran it
under Wine; that is a probe, not a supported Windows build yet. On macOS
arm64 the optional `NanaZip.ZS.Codecs.so` and `NanaZip.Codecs.so` extensions
built from the same tag are loaded beside `NanaZip.Core.so`; production
capabilities are 82 formats, 36 codecs and 47 hashers (base Core 63/26/17),
with `NanaZip.Codecs` providing 15 fixture-verified read-only handlers and 30
hashers. WOF and Windows Storage Spaces remain unregistered and SxS is
excluded; only macOS arm64 is runtime-verified (Windows and Intel are not).
Independent tasks 103, 107 and 119 passed for host format canonicalization and
native/extended read/write gates, but `GateNativeExtension` remains off in the
product composition (`main.go`), and the actual App write profile stays
7z/ZIP/TAR; the engine/host's additional verified format support does not mean
a new App write profile is deployed. Issues 47, 54, 57, 61 and 73 cover these;
see [What is verified](#what-is-verified) and [Not implemented or not
verified](#not-implemented-or-not-verified).

## Layout

| Path | Role |
| --- | --- |
| `patches/0001-*` | Restores the upstream POSIX files removed from the 7-Zip trees; applies unchanged from `nanazip-mac`. |
| `patches/0002-*` | Rebased for 7.0.1935.0: drops the old `Extract.cpp` hunk because the stable tag already wraps the smart-extract folder name with `us2fs(Get_Correct_FsFile_Name(replaceName))`; the other six files apply cleanly. |
| `shim/K7Base.*` | Policy shim: every policy answers "allowed", matching NanaZip's no-policy Windows fallback. |
| `engine/NanaZipEngine.h, .cpp` | C ABI over the real Core module: initialize, open/list/test/extract/create, callbacks, the capability snapshot, and the approved output callbacks (`nz_extract_to_output`, `nz_create_to_output`). |
| `engine/NanaZipEngineWindowsShim.cpp` | Windows-only link shims (`g_hInstance`, no-op module-dir hint) used by the probe; not compiled on macOS. |
| `engine/test/engine-probe.c` | Standalone C smoke harness. It reads `NZ_PASSWORD` from the environment for probe convenience only and must never be used as the product password channel. |
| `worker/` | Go worker process (`module mygozip/native/worker`). Speaks the framed JSON protocol, owns password prompting, cancellation and progress forwarding, and reaches the engine through the platform `nativeBackend` seam. |
| `worker/engine_darwin.go` | macOS `darwin && cgo` backend over the C ABI (`native/engine`), with `callbacks_darwin.c/.h` and `callbacks.go` for password/progress/overwrite/failure and output callbacks. |
| `worker/engine_windows.go`, `wincom*.go` | Windows pure-Go COM backend over the pinned official `NanaZip.Core.dll`: inspect/test plus the approved extract and staged-create adapter. Only Wine 11 x64 evidence exists (task-83 core PASS with 3 non-blocking issues); the Windows host write gate stays closed; official x64 default-mtime ZIP creation is blocked at the first Wine time API, `tm-` creation succeeds but readback hits the second API, and DOS-only ZIP reading is blocked (see `native/windows/README.md`). |
| `worker/stage_output.go` | Approved extraction map validation and staging output; the single-archive `createToStage` staging output; optional `approvedExtractor`/`stagedCreator` interfaces over the unchanged 7-method `nativeBackend`. |
| `worker/stage_inherit_unix.go`, `stage_inherit_windows.go` | Platform descriptor/handle validation and `safefs.StageFromInheritedHandle`; inherited stage handles stay open for the worker lifetime and can serve several requests. |
| `worker/engine_failclosed.go`, `engine_unsupported.go` | Fail-closed backends for non-macOS or non-cgo builds; they report no capabilities and fail startup instead of pretending an engine is present. |
| `worker/manifest_source.json` | Embedded source provenance (tag, commit, patch hashes, dependency pin, protocol/ABI version, scope notes). |
| `scripts/fetch-sources.sh` | Fetches the pinned tag and Mile.Mobility headers into `tmp/native-engine-worker/` and applies both patches; idempotent marker includes patch bytes. |
| `scripts/build-macos.sh` | Builds engine + worker, dumps the live capability snapshot, writes `engine-build.json` and license copies. |
| `scripts/test-macos.sh` | Runs `go vet`, the pure-Go Windows builds (explicit amd64 and arm64 `GOARCH`), and the worker test suite against oracle-created samples. |
| `scripts/test-extended-codecs.sh` | Builds the private ZS extension and runs real-worker/oracle interop tests; it does not install into the shared runtime (see issue 47). |
| `scripts/win-probe.sh` | MinGW-w64 + Wine cross-build/run probe for Windows x64 (feasibility only); invoke it with `bash`, not `sh`. |
| `scripts/fetch-windows-core.sh`, `write-windows-manifest.mjs`, `test-windows-wine.sh` | Pins the official Windows Core DLL and verifies the pure-Go read adapter under Wine (Windows owner; see `native/windows/README.md`). |
| `scripts/write-build-manifest.mjs` | Verifies patch hashes and source marker, then records toolchain, artifact hashes, capabilities and licenses in `engine-build.json`. |
| `manifest/NOTICE.md` | Third-party license summary; full texts are copied next to the build output. |

Temporary and generated files stay under `tmp/native-engine-worker/` by
default. `MYGOZIP_INSTALL_RESOURCES=1` copies the worker, `NanaZip.Core.so`,
`NanaZip.ZS.Codecs.so` (when built), `engine-build.json` and licenses to
`resources/darwin-arm64/`, which is gitignored. No engine binary or third-party
checkout is committed.

## Provenance

- Upstream: <https://github.com/M2Team/NanaZip.git>, stable tag
  `7.0.1935.0` (annotated tag object
  `5a02ab42a74cd9feb9fd25f23f0bf4d8b449447b`), commit
  `b41904d1c7d5ea8401af91b107f8f6c9411d3df5`. The generated
  `Mile.Project.Version.h` reports `7.0.1935.0`.
- Dependency: Mile.Mobility commit
  `e4f1c2eb60e902bfe5c8a4f0cbf492656018d3ce` (MIT); only the header family
  is used.
- Patches: SHA-256 `12c9de07...f88b` (0001) and
  `1e81f510...e534` (0002); the exact values are in
  `worker/manifest_source.json` and are checked by
  `TestEmbeddedSourceManifestMatchesFiles` and the build script.
- `engine-build.json` records the prepared source commit, patch hashes,
  toolchain, compile/link flags, hashes and sizes of every artifact, the live
  capability snapshot (base Core alone: 63 formats, 26 codecs, 17 hashers;
  Core + `NanaZip.ZS.Codecs.so` only: 67 formats, 36 codecs, 17 hashers;
  production with `NanaZip.Codecs.so` also loaded: 82 formats, 36 codecs,
  47 hashers), and license text hashes. The worker refuses a mismatched build
  manifest at startup.
- `NanaZip.ZS.Codecs.so` and `NanaZip.Codecs.so` are built and loaded from the
  module directory in production on macOS arm64; the manifest's
  `flags.notBuilt` lists only the console front end. `NanaZip.Codecs` provides
  15 enabled fixture-verified read-only handlers and 30 hashers (18-name
  upstream target; WOF and Windows Storage Spaces are compiled out of the
  production registration, SxS excluded). Only handlers/codecs present in the
  loaded modules are reported. `Capabilities` comes from `nz_capabilities()`,
  not from parsing CLI `i` output.

## Build and test (macOS arm64)

```sh
# optional: point NANAZIP_LOCAL_REPO at an existing clone of NanaZip that
# contains the pinned commit; omit it to let fetch-sources.sh fetch the pinned
# tag from upstream instead.
NANAZIP_LOCAL_REPO=/path/to/NanaZip sh native/scripts/build-macos.sh
NANAZIP_LOCAL_REPO=/path/to/NanaZip sh native/scripts/test-macos.sh
```

Outputs are under `tmp/native-engine-worker/build/darwin-arm64/`:

- `bin/engine-worker`, `bin/NanaZip.Core.so`, `bin/engine-probe`,
  `bin/engine-build.json`, `lib/libNanaZipEngine.a`, `licenses/`.
- Test evidence logs: `tmp/native-engine-worker/test-macos.log` and
  `tmp/native-engine-worker/test-verbose.log`.

The test script requires an independent 7-Zip oracle (`MYGOZIP_ORACLE_7ZZ`,
default `/opt/homebrew/bin/7zz`). Every archive used as test input is created
by that oracle, and archives created by the engine are tested and extracted by
the oracle and compared byte-for-byte with the input tree. The engine is never
the only judge of its own output.

The extended-codec interop script requires a real 7-Zip ZS oracle, set
explicitly through `MYGOZIP_ORACLE_7ZZ_ZS`; there is no default and the
ordinary `7zz` oracle is rejected. An ELF ZS oracle runs through Docker and a
native ZS build runs directly; oracle paths may contain spaces. The script
checks the oracle's reported codecs before building, so a missing or wrong
oracle fails fast instead of passing only a subset of the interop cases.
The Go native-write oracle tests (`internal/enginehost/native_write_test.go`)
use the same `MYGOZIP_ORACLE_7ZZ_ZS` setting; they skip with an explicit message
when it is unset or is not a real ZS oracle, and never fall back to a baked-in
path.

`native/worker` is a nested Go module so the repository root `go test ./...`
does not compile it or its cgo dependencies. Worker unit tests need the cgo
flags from the build script, so use `native/scripts/test-macos.sh` rather than
a bare `go test`.

## Worker protocol (version 1)

One worker process serves one operation at a time. It is started by the Go
host with stdin/stdout pipes and no secrets in argv or the environment.

- **Framing.** 4-byte big-endian length + one UTF-8 JSON object. Maximum frame
  size is 8 MiB in both directions (reported in `limits.maxFrameBytes`). A zero
  or oversized length, truncated frame, invalid JSON, trailing data, unknown
  type, unknown field or wrong field type fails the connection: the worker
  sends an `error` frame when possible and exits with code 2. The reader never
  echoes rejected values, so a mistaken password field is not reflected back.
- **Handshake.** The host must send `{"type":"hello","protocol":1,...}` first.
  The worker answers `helloAck` with `protocol`, `abiVersion` (2), `manifest`
  (the embedded source manifest plus the generated build manifest), live
  `capabilities`, and `limits`. Protocol mismatch or any other first message
  fails before touching an archive. A missing/mismatched build manifest is
  refused at startup.
- **Requests.** `inspect`, `inspectPaged`, `test`, `extractApproved`,
  `createToStage`, `capabilities`, plus probe-only `extract`/`create`; each
  has a non-zero `id` and a strict schema with unknown fields rejected. Request
  objects never contain a password field; such a field is rejected as
  `unknownField` before any handler runs.
  - `inspectPaged` is the additive protocol 1 streaming form: it takes
    `path` and answers with one or more `inspectPage` frames followed by a
    normal `done` frame that carries archive metadata with no inline items.
    Each page has `id`, `seq` (from 0, strictly increasing), `count` equal
    to `len(items)`, `terminal` (true only on the last page) and `items`.
    The encoded page target is 1 MiB; a single entry larger than the target is
    sent alone only when its whole page still fits the 8 MiB frame limit,
    otherwise paging fails without truncation. The worker iterates entries
    through the backend's per-entry seam (macOS `nz_get_item`; Windows COM
    `winReadItem`) instead of materializing the whole listing. A worker
    advertises support in the `helloAck` manifest top-level
    `protocolFeatures:["inspectPaged"]` only when its backend streams; the
    legacy `inspect` request and its single `done{archive, items}` frame are
    unchanged, so old hosts ignore the extra manifest key and new hosts use the
    legacy request for workers without the feature. A failure, cancel or
    missing terminal page after pages were sent ends with a non-ok `done` or a
    protocol error, never a partial successful listing.
  - `createToStage` takes `stageFd`, `stageIdentity`, `archive` (a path
    relative to the inherited staging directory), `format`, `inputs`,
    `properties` (raw engine property pairs such as `{"name":"x","value":"7"}`,
    `{"name":"0","value":"LZMA2"}`, `{"name":"he","value":"on"}`,
    `{"name":"em","value":"AES256"}`; the leading `-m` is not part of the
    name), and `needsPassword`. No destination path is accepted.
  - `extractApproved` takes `path`, `stageFd`, `stageIdentity` and
    `entries`: a complete approved list of `{index, path, kind, linkTarget?}`
    where `kind` is `file`, `dir` or `symlink`. The worker validates the
    mapping, checks every engine `begin_item` against it, and writes only
    through the stage handle.
  - The legacy path-writing `extract`/`create` requests are rejected with
    `error{code:"unsupported"}` unless the worker was started with
    `MYGOZIP_WORKER_ALLOW_LEGACY_PATH_WRITE=1` (probe/test use only).
- **Password.** When the engine asks for a password, or `create` has
  `needsPassword:true`, the worker sends
  `{"type":"prompt","id":...,"promptId":N,"kind":"password",...}` and waits.
  The host answers `{"type":"answer","promptId":N,"value":"..."}` or
  `value:null`/`cancel` to abort. The password exists only in that frame,
  in the engine's in-memory callback path, and in the temporary C string passed
  to `nz_create` (best-effort zeroed before free). It is never put in argv,
  env, logs, errors, progress/item events, or the response. Tests assert that
  worker-emitted frames and stderr do not contain the password.
- **Results.** `done` carries `status` (`ok`, `cancelled`, `wrongPassword`,
  `notAnArchive`, `unsupported`, `outOfMemory`, `io`, `failed`), optional
  safe `message`, counts for test/extract/create, `archive` for inspect, or
  `capabilities`. `itemFailure` events carry engine failures; `error` frames
  carry protocol/argument codes. Request validation errors with a known `id`
  (for example `destinationExists`, `archiveExists`, `invalidRequest`,
  `invalidApprovedMap`, `stageUnavailable`) keep the worker alive;
  protocol/frame errors are fatal.
- **Progress and backpressure.** Engine progress frames are throttled by the
  engine (about 30 ms) and written synchronously; a slow host naturally blocks
  the engine instead of growing an unbounded queue. Terminal `done`/`error`
  frames and item failures share the same ordered stdout writer.
- **Cancel.** `{"type":"cancel"}` sets the active request's cancel flag and
  closes the prompt wait. Progress callbacks check the flag even between
  throttled reports; cancellation is cooperative. The worker does not kill the
  engine; a host grace timeout may terminate the process. A cancelled
  `createToStage` aborts and unlinks the partial staged archive; a cancelled
  `extractApproved` aborts the active item and publishes nothing (earlier
  staged items remain in staging only and must be cleaned by the host). A
  cancelled probe `create` removes its fresh temporary archive; a cancelled
  probe `extract` may leave a partial destination. After cancel, the worker
  stays usable and can serve the next request.
- **Lifecycle.** stdin EOF cancels in-flight work and lets the worker exit 0
  after settling. The worker does not start subprocesses, open network
  connections or log to stdout; stderr is reserved for fatal startup errors.
  No secrets are written to stderr. A worker started with inherited stage
  handles keeps them open for its lifetime so several requests can refer to the
  same stage; each request duplicates the handle through safefs.

## C ABI additions (ABI version 2)

`native/engine/NanaZipEngine.h` keeps the original `nz_initialize/open/close/
archive_info/get_item/extract/create` surface and adds `NZ_ABI_VERSION 2` plus
`nz_capabilities()`:

- `NZFormatInfo`: name, space-separated extensions, flags
  (`CanExtract`, `CanUpdate`, `IsHashHandler`, `External`).
- `NZCodecInfo`: name, stream count, flags (`CanEncode`, `CanDecode`,
  `IsFilter`).
- `NZHasherInfo`: name, digest size.
- The snapshot is built once from the loaded Core module's own tables. External
  handlers report `CanExtract` because they implement the in-archive
  interface via Core's `CreateObject` export (their `CreateInArchive`
  function pointer is not populated by the loader); `CanUpdate` comes from
  the handler's `kUpdate` property. The base Core alone reports 63 formats,
  26 codecs and 17 hashers; a build with only the ZS extension reports 67
  formats, 36 codecs and 17 hashers; the production build with ZS and Codecs
  loaded reports 82 formats, 36 codecs and 47 hashers. These are build-specific
  facts, not a hard-coded product catalog.

Approved output is a pure additive extension to ABI 2; the existing
`NZCallbacks`, `NZCreateOptions` and other layouts are unchanged:

- `NZOutputCallbacks` is a new, independent struct. Its first two fields are
  `structSize` and `version` (currently 1). The engine validates both and the
  required function pointers before beginning any output; an unknown or short
  header, or a missing required callback, returns `unsupported` without
  writing a partial item.
- `begin_item`/`write_item`/`end_item`/`abort_item` stream item bytes and
  lifecycle. `seek_item`/`truncate_item` are optional for extraction and
  required for creation: they map to `safefs.StageFile.Seek`/`Truncate`
  because 7z needs a real seekable `IOutStream`. No output path is opened by
  the engine in either entry point.
- `nz_extract_to_output` extracts only the requested indices (range-checked
  against the archive item count). `nz_create_to_output` implements the
  create-new subset of the 7-Zip update pipeline and streams the archive to
  the callbacks. Updating an existing archive, volumes, SFX and post-compress
  deletion are not part of this entry point.

The worker converts this snapshot to JSON for the handshake and capabilities
request. Catalog/model work (allowed level sets, Auto/omit rules, `x=7` vs
internal Zstd level display) stays in Go and reads this snapshot; the worker
does not interpret levels or method schemas. For example, a host sends
properties `x=7`, `0=zstd` or `he=on` after its own catalog resolution; the
worker never derives or writes an internal Zstd level.

## What is verified

- **Build provenance.** `native/scripts/build-macos.sh` exit 0; generated
  `Mile.Project.Version.h` is `7.0.1935.0`; `engine-build.json` records the
  tag commit, patch hashes, toolchain, artifact hashes and live capabilities.
- **ZS codec extension (independently verified; issues 50, 57, 61 and 73).**
  `native/scripts/test-extended-codecs.sh` builds `NanaZip.ZS.Codecs.so` and
  runs the private worker against the ZS 7zz oracle configured by
  `MYGOZIP_ORACLE_7ZZ_ZS` (issue 47; an ELF oracle runs through Docker, a
  native build directly). The ZS-only runtime snapshot is 67 formats / 36
  codecs / 17 hashers; the production snapshot with `NanaZip.Codecs` also
  loaded is 82 formats / 36 codecs / 47 hashers (see the current capability
  facts table below). `.zst/.br/.lz4/.lz5/
  .liz` and 7z external BROTLI/LZ4/LZ5/LIZARD/ZSTD pass bidirectional oracle
  interop, including Brotli 11, LZ4 12, LZ5 15 and Lizard 49 boundary checks;
  Kanzi has only engine roundtrip evidence because the oracle has no KANZI
  codec. Task-95 verified the build, registration and interop matrix; the host
  read canonicalization must-fix it reported was fixed and independently
  verified by tasks 103, 107 and 119 (issues 57, 61 and 73).
  `GateNativeExtension` remains off in the product composition, and the actual
  App write profile stays 7z/ZIP/TAR; the engine/host supports further formats
  under explicit gates, which is not a claim that a new App profile has been
  deployed.
- **Oracle create/extract.** Oracle-created 7z and zip: worker `inspect`
  reports the right format/items/sizes/CRC flags; `test` and `extract` return
  ok with 5 files / 2 folders; extracted trees match the input byte-for-byte
  (`compareTrees`). Worker-created 7z (`x=7`) and zip (`x=5`) pass the
  oracle's `t` and extract byte-for-byte.
- **Password flows.** Oracle-created AES-256 zip and header-encrypted 7z
  prompt over frames, extract correctly, reject a wrong password without
  crashing and then accept the correct one; worker-created header-encrypted 7z
  (`he=on`) passes the oracle with the password and extracts byte-identical.
  Password values never appear in worker frames or stderr.
- **Cancel.** Cancel during a password prompt returns `cancelled`; cancel on
  the first progress frame of an extract-over-800-entries and of an
  LZMA2-create-over-64 MiB compressible input returns `cancelled` and removes
  the fresh create output; the worker remains usable afterwards.
- **SafeFS output.** `extractApproved` from real 7z/zip/tar archives writes
  only through an inherited safefs stage; the worker checks every index, path,
  kind, link target and the full approved mapping, and host `Root.Commit`
  publishes the approved tree with no-overwrite semantics. `createToStage`
  creates 7z (`x=7`) and zip (`x=5`) archives in staging; the host commits
  them and the independent 7zz oracle tests and extracts them byte-identically
  to the input. Wrong/missing/extra approved entries, unsafe paths, malicious
  or mismatched link targets and out-of-range indices fail closed before any
  target publish; the worker and stage stay usable after failures.
- **Encrypted staged create.** Header-encrypted 7z (`x=7`, `0=LZMA2`,
  `he=on`) and AES-256 zip (`x=5`, `em=AES256`) are streamed to staging and
  committed; the oracle fails without the password, confirms AES-256 for zip,
  and extracts both byte-identically with the password. Passwords still travel
  only in answer frames; a password field in the new request is rejected before
  parsing.
- **Staged cancel and legacy gate.** Cancelling a prompt or a 64 MiB LZMA2
  `createToStage` leaves no target or staged archive and the same worker/stage
  can retry successfully. A production worker rejects legacy `extract`/`create`
  with `unsupported`; only the explicit probe environment enables them.
- **Malformed input.** Garbage, truncated, empty and bit-flipped archives never
  report `ok` for test/extract (payload-corrupt inspect may still be `ok`,
  which only reads headers); the worker stays alive and serves the next
  request. Malformed frames/JSON/unknown fields/password fields fail with a
  controlled error and exit code 2; the host process is separate and survives.
- **Unit tests.** `go vet ./...` clean; `go test -count=1 ./...` passes 29
  top-level tests (29 PASS / 0 FAIL / 0 SKIP) covering protocol strictness,
  manifest/file hash alignment, the existing create/extract probes, and all
  staged-output cases above. See `tmp/native-engine-worker/test-verbose.log`.

### Current capability facts

On macOS arm64, the table is the current status; the isolated-build numbers in
the checkpoint notes above are retained as build-specific history.

| Fact | Current status | Evidence |
| --- | --- | --- |
| Production capability snapshot | **82 formats / 36 codecs / 47 hashers** with Core + `NanaZip.ZS.Codecs.so` + `NanaZip.Codecs.so`; `NanaZip.Codecs` provides 15 fixture-verified read-only handlers and 30 hashers; registration 18 final target / 15 enabled / 3 notYet | issue 88 / task-134; issue 71 / task-117; issue 73 / task-119 |
| Isolated-build snapshots (not the production capability) | Core only: 63 formats / 26 codecs / 17 hashers; Core + ZS only: 67 formats / 36 codecs / 17 hashers | issue 61 / task-107; issue 88 / task-134 |
| WOF / Storage Spaces / SxS | WOF and Windows Storage Spaces are compiled out of the production registration (only the private experimental-flag build reports 84/36/47); SxS is excluded; no production runtime registers any of the three | issue 88 / task-134; issue 73 / task-119 |
| Host native read / canonical names | Five native formats (`.br/.lz4/.lz5/.liz/.zst`) canonicalized and verified for Inspect/Plan(Test)/Plan(Extract)/Run(Test); the 15 Codecs handlers pass Inspect/Plan(Test)/Run(Test) and worker read of 17 oracle fixtures / 51 files | issue 57 / task-103; issue 73 / task-119 |
| Host safe create/extract | Verified gzip, bzip2, xz and WIM under GateCreate, plus `.zst/.br/.lz4/.lz5/.liz` only with an explicitly verified `GateNativeExtension`; RAR/RAR5 remain read-only. This verification used base63/ZS67 runtimes, not the 82 CodecsPort runtime | issue 61 / task-107 |
| Product composition (`main.go`) gates | `GateNativeExtension` is false and `GateHash` is false; the actual App write profile remains 7z/ZIP/TAR. Native hash/checksum core exists and task-127 passed, but hash commands are not enabled in the App | issue 61 / task-107; issue 81 / task-127 |
| Platform | Only macOS arm64 is runtime-verified; Windows has Wine-only probes (no real Windows/ARM64), and Intel x86_64 is not runtime-verified | issue 71 / task-117; issue 61 / task-107; issue 88 / task-134 |
| Developer package | Ad-hoc-signed macOS arm64 developer package at `dd9c98be40c9b346727f8635f247f3462aed2519`; no formal signing/notarization, installer, Windows package or published release | issue 71 / task-117 |

Records: [issue 47](../.scratch/mygozip-implementation/issues/47-native-extended-codecs.md),
[issue 50](../.scratch/mygozip-implementation/issues/50-native-extended-codecs-verification.md),
[issue 54](../.scratch/mygozip-implementation/issues/54-extra-read-formats-hashers.md),
[issue 57](../.scratch/mygozip-implementation/issues/57-runtime-format-canonicalization-verification.md),
[issue 61](../.scratch/mygozip-implementation/issues/61-native-safe-write-verification.md),
[issue 71](../.scratch/mygozip-implementation/issues/71-native-artifact-packaging-verification.md),
[issue 73](../.scratch/mygozip-implementation/issues/73-codecs-friendly-format-aliases-verification.md),
[issue 81](../.scratch/mygozip-implementation/issues/81-hash-snapshot-capability-verification.md) and
[issue 88](../.scratch/mygozip-implementation/issues/88-codecs-cold-portability-verification.md).

### Platform split and staged output seam

The worker keeps the protocol, password handling, cancellation and progress
logic platform-neutral. `backend.go` declares the unchanged seven-method
`nativeBackend` interface and the package-level wrappers the server calls;
`engine_darwin.go` implements it with cgo over the real Core module and also
implements the optional `approvedExtractor`/`stagedCreator` interfaces used
by `extractApproved`/`createToStage`. `stage_output.go` and
`stage_inherit_unix.go`/`stage_inherit_windows.go` hold the shared
approved-map and inherited-stage logic. Windows builds the separate pure-Go
COM read backend (`engine_windows.go`, `wincom*.go`) over the pinned official
Core DLL; its extract/create remain fail-closed until a Windows staged-output
adapter is added by the Windows owner, and the non-cgo/fail-closed backends
reject staged requests. `CGO_ENABLED=0 GOOS=windows GOARCH=amd64|arm64 go
build` compiles in `test-macos.sh`. The MinGW/C++ probe below is only a
bounded feasibility result and does not choose the Windows adapter.

### Windows x64 feasibility probe (Wine simulation, not real Windows)

`native/scripts/win-probe.sh` compiles the same pinned sources and our C ABI
with `x86_64-w64-mingw32-g++` (GCC 16.2.0) and runs `engine-probe.exe` under
Wine 11.0 on this Mac:

- Core 275 sources, the 37 LZ4/xxHash/Zstandard/Mile sources, 81 Universal
  sources, and the engine/shim/probe objects all compile; `NanaZip.Core.dll`
  links against `Archive2.def` and `engine-probe.exe` links as PE32+ x86-64
  with a static MinGW runtime (`-static`; dynamic `libwinpthread` was the only
  missing DLL in the first attempt).
- Under Wine: oracle-created 7z and zip test/extract pass and extract
  byte-identical; Wine-created 7z/zip pass the macOS 7zz oracle test and extract
  byte-identical.
- This required MinGW-specific accommodations, so it is **not** the official
  Windows build: a stub `Mile.Helpers.Base.h` (the include in `LoadCodecs`
  is unused in this configuration), our `K7Base` policy shim and the
  Windows-only `NanaZipEngineWindowsShim.cpp`, executable-relative module
  directory lookup on Windows, and no `NanaZip.Codecs` / `NanaZip.ZS.Codecs`
  modules loaded by this probe (the macOS ZS extension is a separate built
  artifact; the Windows probe does not build or load it). There is no Windows
  worker.exe, no ARM64 build, no MSVC/MSBuild,
  no PE signing, and no real Windows host. Upstream's supported path remains
  MSVC/MSBuild (or a Windows host/CI) and must be validated there before any
  Windows capability is marked available.

## Not implemented or not verified

- **Windows: Wine-only read and staged-output evidence, no real-Windows
  support.** `engine_windows.go` and `wincom*.go` implement the pure-Go COM
  read backend (inspect/test) and the approved extract / staged-create adapter
  over the pinned official Core DLL. task-83 gave core-contract PASS on Wine 11
  x64 with 3 non-blocking issues; the Windows host write gate remains closed
  (`stagedWriteSupported()==false`). Official x64 default-mtime ZIP
  creation is blocked at the first Wine time API
  (`SystemTimeToTzSpecificLocalTimeEx`); with mtime disabled (`tm-`)
  creation succeeds but reading the ZIP back hits the second API
  (`TzSpecificLocalTimeToSystemTimeEx`), and official x64 DOS-only ZIP
  reading is blocked as well. No real Windows/ARM64 runtime is verified; see
  `native/windows/README.md`.
- **Staged output is new-archive/extract only.** `extractApproved` and
  `createToStage` require the host to open the safefs stage and commit it; the
  worker never publishes. Creation supports new archives only (no update,
  append, split volumes, SFX or delete). Probe `extract`/`create` still use
  the legacy path-writing C ABI and are disabled unless
  `MYGOZIP_WORKER_ALLOW_LEGACY_PATH_WRITE=1`; they are not the product path.
  Symlink extraction is limited to targets allowed by the approved mapping and
  safefs link rules; hardlinks are rejected. Duplicate paths or kind/link
  mismatches fail closed.
- **Host-owned publish and overwrite.** The worker never publishes staged
  output; the host `Root.Commit` validates the approved mapping and defaults to
  no-overwrite (`ErrExists` when a target exists; replacement needs explicit
  overwrite confirmation). The probe-only path extract still requires a fresh,
  non-existing destination, and duplicate entries there cause a controlled
  failure.
- **No archive modification, split volumes or SFX; the console front end is
  not built.** The C ABI still has no modify/delete/rename functions. Native
  hash/checksum support (C ABI `nz_hash_*`, worker and Host core) is
  implemented and independent task-127 passed, but `GateHash` remains false in
  the product composition (`main.go`), so hash commands are not exposed by the
  App. `NanaZip.ZS.Codecs` and `NanaZip.Codecs` are built on macOS arm64
  (tasks 92 and 100; issues 47 and 54): production capabilities are 82 formats
  / 36 codecs / 47 hashers, with 15 fixture-verified read-only handlers and 30
  hashers in `NanaZip.Codecs`; WOF and Windows Storage Spaces remain
  unregistered and SxS is excluded. Only macOS arm64 is runtime-verified
  (Windows and Intel are not); `GateNativeExtension` remains off in the
  product composition, and the actual App write profile stays 7z/ZIP/TAR
  rather than a deployed new profile.
- **No OS sandbox.** The worker is a separate process for crash isolation and
  secret separation, not a privilege boundary; it runs with the user's rights.
- **No benchmark, floor/ceiling measurements, formal release signing,
  notarization, installer or release package.** A macOS arm64 ad-hoc-signed
  developer package exists (exact
  `dd9c98be40c9b346727f8635f247f3462aed2519`, issue 71 / task-117 PASS), but
  there is no formal signed/notarized release, installer, Windows package or
  published release; performance numbers from `engine-probe` are smoke timings
  only.
- **Password memory caveat.** Passwords are kept out of argv/env/logs/Plan and
  attempts are made to zero temporary C strings, but Go/C++ runtime copies
  cannot be mathematically erased; no claim of forensic non-recoverability.
- **Inspected item list frame.** The legacy `inspect` request still returns
  all items in one `done` frame capped at 8 MiB, and an old host paired with a
  new worker keeps that honest limit. Workers advertising `inspectPaged`
  stream bounded `inspectPage` frames (1 MiB target, 8 MiB frame cap) so a
  large archive lists without a single oversized frame; the host still
  assembles the complete listing in memory because `Engine.Inspect` returns
  every entry, so UI-level listing memory is a separate, unbounded-by-this-unit
  limit.
- **Windows x64/ARM64 product support.** Only the Wine simulation above
  exists; real Windows, MSVC, ARM64, worker.exe and signed PE artifacts remain
  unverified and must not be shown as available.
