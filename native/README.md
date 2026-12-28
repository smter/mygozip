# Native engine and worker (MyGoZip)

This directory builds the real NanaZip engine from the pinned stable source tag
and exposes it to the product through a separate worker process. It is the
implementation unit tracked by
[`.scratch/mygozip-implementation/issues/04-native-engine-worker.md`](../.scratch/mygozip-implementation/issues/04-native-engine-worker.md).

**Status (2026-12-28).** Verified on macOS 27.2.1 arm64: stable tag `7.0.1935.0`
(`b41904d1c7d5ea8401af91b107f8f6c9411d3df5`) builds `NanaZip.Core.so` plus the
C ABI library, and the Go+cgo engine worker passes protocol, password, cancel,
malformed-archive and independent-oracle create/extract tests. A Windows x64
**feasibility probe** also compiled the same engine with MinGW-w64 and ran it
under Wine; that is a probe, not a supported Windows build yet. See
[What is verified](#what-is-verified) and [Not implemented or not
verified](#not-implemented-or-not-verified).

## Layout

| Path | Role |
| --- | --- |
| `patches/0001-*` | Restores the upstream POSIX files removed from the 7-Zip trees; applies unchanged from `nanazip-mac`. |
| `patches/0002-*` | Rebased for 7.0.1935.0: drops the old `Extract.cpp` hunk because the stable tag already wraps the smart-extract folder name with `us2fs(Get_Correct_FsFile_Name(replaceName))`; the other six files apply cleanly. |
| `shim/K7Base.*` | Policy shim: every policy answers "allowed", matching NanaZip's no-policy Windows fallback. |
| `engine/NanaZipEngine.h, .cpp` | C ABI over the real Core module: initialize, open/list/test/extract/create, callbacks, plus the new capability snapshot. |
| `engine/NanaZipEngineWindowsShim.cpp` | Windows-only link shims (`g_hInstance`, no-op module-dir hint) used by the probe; not compiled on macOS. |
| `engine/test/engine-probe.c` | Standalone C smoke harness. It reads `NZ_PASSWORD` from the environment for probe convenience only and must never be used as the product password channel. |
| `worker/` | Go worker process (`module mygozip/native/worker`). Speaks the framed JSON protocol, owns password prompting, cancellation and progress forwarding, and reaches the engine through the platform `nativeBackend` seam. |
| `worker/engine_darwin.go` | macOS `darwin && cgo` backend over the C ABI (`native/engine`), with `callbacks_darwin.c/.h` and `callbacks.go` for password/progress/overwrite/failure callbacks. |
| `worker/engine_windows.go` | Reserved Windows split, currently a pure-Go fail-closed placeholder (no cgo) until the official Core DLL + pure-Go COM adapter from the separate probe is ready. |
| `worker/engine_failclosed.go`, `engine_unsupported.go` | Fail-closed backends for non-macOS or non-cgo builds; they report no capabilities and fail startup instead of pretending an engine is present. |
| `worker/manifest_source.json` | Embedded source provenance (tag, commit, patch hashes, dependency pin, protocol/ABI version, scope notes). |
| `scripts/fetch-sources.sh` | Fetches the pinned tag and Mile.Mobility headers into `tmp/native-engine-worker/` and applies both patches; idempotent marker includes patch bytes. |
| `scripts/build-macos.sh` | Builds engine + worker, dumps the live capability snapshot, writes `engine-build.json` and license copies. |
| `scripts/test-macos.sh` | Runs `go vet` and the worker test suite against oracle-created samples. |
| `scripts/win-probe.sh` | MinGW-w64 + Wine cross-build/run probe for Windows x64 (feasibility only). |
| `scripts/write-build-manifest.mjs` | Verifies patch hashes and source marker, then records toolchain, artifact hashes, capabilities and licenses in `engine-build.json`. |
| `manifest/NOTICE.md` | Third-party license summary; full texts are copied next to the build output. |

Temporary and generated files stay under `tmp/native-engine-worker/` by
default. `MYGOZIP_INSTALL_RESOURCES=1` copies the worker, `NanaZip.Core.so`,
`engine-build.json` and licenses to `resources/darwin-arm64/`, which is
gitignored. No engine binary or third-party checkout is committed.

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
  capability snapshot (63 formats, 26 codecs, 17 hashers on this build), and
  license text hashes. The worker refuses a mismatched build manifest at
  startup.
- Not built in this checkpoint: `NanaZip.Codecs`, `NanaZip.ZS.Codecs`, the
  console front end. Only handlers/codecs present in the loaded
  `NanaZip.Core.so` are reported. `Capabilities` comes from the Core exports
  through `nz_capabilities()`, not from parsing CLI `i` output.

## Build and test (macOS arm64)

```sh
# optional: use an existing local mirror of the upstream commit
NANAZIP_LOCAL_REPO=/private/tmp/nanazip-upstream sh native/scripts/build-macos.sh
NANAZIP_LOCAL_REPO=/private/tmp/nanazip-upstream sh native/scripts/test-macos.sh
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
- **Requests.** `inspect`, `test`, `extract`, `create`, `capabilities`; each
  has a non-zero `id` and a strict schema with unknown fields rejected. Request objects never
  contain a password field; such a field is rejected as `unknownField` before
  any handler runs. `create` takes `archive`, `format`, `inputs`,
  `properties` (raw engine property pairs such as `{"name":"x","value":"7"}`,
  `{"name":"0","value":"LZMA2"}`, `{"name":"he","value":"on"}`; the leading
  `-m` is not part of the name), and `needsPassword`.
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
  (for example `destinationExists`, `archiveExists`, `invalidRequest`) keep
  the worker alive; protocol/frame errors are fatal.
- **Progress and backpressure.** Engine progress frames are throttled by the
  engine (about 30 ms) and written synchronously; a slow host naturally blocks
  the engine instead of growing an unbounded queue. Terminal `done`/`error`
  frames and item failures share the same ordered stdout writer.
- **Cancel.** `{"type":"cancel"}` sets the active request's cancel flag and
  closes the prompt wait. Progress callbacks check the flag even between
  throttled reports; cancellation is cooperative. The worker does not kill the
  engine; a host grace timeout may terminate the process. A cancelled create
  removes the fresh temporary archive; a cancelled extract may leave a partial
  destination (spike caveat below). After cancel, the worker stays usable and
  can serve the next request.
- **Lifecycle.** stdin EOF cancels in-flight work and lets the worker exit 0
  after settling. The worker does not start subprocesses, open network
  connections or log to stdout; stderr is reserved for fatal startup errors.
  No secrets are written to stderr.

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
  the handler's `kUpdate` property. This checkpoint's build reports 63
  formats, 26 codecs and 17 hashers; the list is a build-specific fact, not a
  hard-coded product catalog.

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
- **Malformed input.** Garbage, truncated, empty and bit-flipped archives never
  report `ok` for test/extract (payload-corrupt inspect may still be `ok`,
  which only reads headers); the worker stays alive and serves the next
  request. Malformed frames/JSON/unknown fields/password fields fail with a
  controlled error and exit code 2; the host process is separate and survives.
- **Unit tests.** `go vet ./...` clean; `go test -count=1 ./...` passes:
  protocol strictness, manifest/file hash alignment, and all end-to-end cases
  above. See `tmp/native-engine-worker/test-verbose.log`.

### Platform split for a future Windows adapter

The worker keeps the protocol, password handling, cancellation and progress
logic platform-neutral. `backend.go` declares the small `nativeBackend`
interface and the package-level wrappers the server calls; `engine_darwin.go`
implements it with cgo over the real Core module. `engine_windows.go` reserves
the Windows split and currently returns the fail-closed backend from
`engine_failclosed.go`: `CGO_ENABLED=0 GOOS=windows go build` compiles a
pure-Go Windows worker (verified exit 0 in `test-macos.sh`), but at startup it
fails with "native engine backend is unavailable" and advertises no
capabilities. That is deliberate: a future pure-Go COM adapter can implement
the same `nativeBackend` interface and be chosen in `engine_windows.go`
without cgo, and the official Core DLL + COM probe is being evaluated
separately. The MinGW/C++ probe below is only a bounded feasibility result and
does not choose the Windows adapter.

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
  modules. There is no Windows worker.exe, no ARM64 build, no MSVC/MSBuild,
  no PE signing, and no real Windows host. Upstream's supported path remains
  MSVC/MSBuild (or a Windows host/CI) and must be validated there before any
  Windows capability is marked available.

## Not implemented or not verified

- **No Windows engine adapter.** `engine_windows.go` is a fail-closed pure-Go placeholder; `GOOS=windows CGO_ENABLED=0 go build` compiles, but the worker refuses to start until a real Windows adapter is implemented. No Windows capability is advertised or claimed.
- **No SafeFS yet.** `extract` calls the legacy path-based `nz_extract` with a
  destination path; `create` writes directly to the requested archive path
  (it checks freshness first and removes its fresh output on engine failure or
  cancel). These are protocol-spike paths for trusted temporary samples: they
  are not handle-relative, do not validate archive paths/links, and must not be
  presented as the product extraction/creation path. The product path needs
  the new approved-entry/directory-handle output callback and host-side
  atomic commit planned with `internal/safefs` (fd inheritance via
  `ExtraFiles` and `StageFromInheritedHandle`). That integration is not in this
  checkpoint.
- **No overwrite semantics.** Extract requires a fresh, non-existing
  destination and returns `destinationExists` otherwise. A would-be overwrite
  during extraction aborts and reports failure rather than overwriting.
  Duplicate entries inside an archive therefore cause a controlled failure.
- **No archive modification, split volumes, SFX, hash commands or extended
  `NanaZip.Codecs` / `NanaZip.ZS.Codecs` modules.** The C ABI has no
  modify/delete/rename/hash functions; only Core handlers/codecs present in
  this build are listed.
- **No OS sandbox.** The worker is a separate process for crash isolation and
  secret separation, not a privilege boundary; it runs with the user's rights.
- **No benchmark, floor/ceiling measurements, signing, notarization, installer
  or release packaging.** Performance numbers from `engine-probe` are smoke
  timings only.
- **Password memory caveat.** Passwords are kept out of argv/env/logs/Plan and
  attempts are made to zero temporary C strings, but Go/C++ runtime copies
  cannot be mathematically erased; no claim of forensic non-recoverability.
- **Inspected item list frame.** `inspect` returns all items in one frame,
  capped at 8 MiB; larger archives will hit the frame limit until paging is
  added. This affects only very large listings.
- **Windows x64/ARM64 product support.** Only the Wine simulation above
  exists; real Windows, MSVC, ARM64, worker.exe and signed PE artifacts remain
  unverified and must not be shown as available.
