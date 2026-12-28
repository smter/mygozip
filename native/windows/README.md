# Windows Core read adapter (pure Go COM)

This directory pins the Windows NanaZip Core assets and records how the
worker's read-only Windows backend is built and verified. It is the shipped
implementation behind
[task-61 / issue 18](../../.scratch/mygozip-implementation/issues/18-windows-com-read.md).

**Status (2026-12-28).** The Windows worker (`CGO_ENABLED=0`, `GOOS=windows`)
now reads archives through the pinned `NanaZip.Core.dll` with hand-written Go
COM objects. Verified under **Wine 11 x64 in a private `WINEPREFIX`** for the
source-built x64 Core (preferred x64 origin) and the official x64 MSIX Core
(control/fallback). ARM64 is cross-compiled and statically inspected only and
is never executed. **No real Windows host has run this adapter.** It does not
install the MSIX, run the bundled UI, sign anything, or make the product
Windows-supported; real Windows plus the safe output unit remain gates.

## What the adapter does

- Implements the existing seven-method `nativeBackend` seam in pure Go:
  `init`, `abiVersion`, `capabilities`, `inspect`, `test`, `extract`, `create`.
- `inspect` and `test` open the archive through the pinned Core, read live
  handler/method/hasher tables, list items and run the engine's Test mode.
- `extract` and `create` are intentionally fail-closed: `extract` returns
  `StatusUnsupported` without creating a destination, `create` returns
  `StatusUnsupported` without touching the archive path. No output stream is
  accepted. The worker protocol, model and SafeFS are unchanged in this unit.
- The manifest at startup declares the adapter read-only (`adapter.readOnly`,
  `adapter.writeOps: []`, `adapter.implementedOps: [init, capabilities,
  inspect, test]`); a manifest that claims a write operation is rejected.
- `capabilities()` is the live Core snapshot: 63 formats / 26 methods /
  17 hashers on both pinned x64 origins. Raw compiled flags are preserved
  (for example `canUpdate=true` for 7z/zip and `canEncode=true` for encoders).
  Those flags are **not** an implemented-operation claim: the host/catalog
  still has to intersect them with catalog and platform/stage gates, and the
  adapter's `extract`/`create` are unavailable.

## Pinned origins and provenance

`release-pin.json` is the public provenance record. The Go pin table in
`../worker/wincom_manifest_windows.go` mirrors it and is the startup trust
anchor; `engine-build.json` must echo the pin's release-manifest digest, file
hashes/sizes/versions and license hashes.

| Origin | Role | Core files | Notes |
| --- | --- | --- | --- |
| `source-built-amd64` | preferred x64 origin | `NanaZip.Core.dll` SHA-256 `0af77d6b...dfd4`, 6,448,209 B | MinGW-w64 GCC 16.2.0 self-build from the pinned tag and native patches (task-44 `win-probe`); single DLL; **no PE version resource**, so its manifest version is empty (`versionSource: none`) and no version is invented. |
| `official-msix-amd64` | x64 control / fallback | `NanaZip.Core.dll` `2db267f3...fa25`; `NanaZip.Codecs.dll` `37f976db...e19f`; `K7Base.dll` `e6a7f231...84e7` | Official NanaZip 7.0.1935.0 MSIX x64 package (`NanaZipPackage_7.0.1935.0_x64.msix` SHA-256 `629389ae...ffe6`); all three files are PE fileVersion `7.0.1935.0`, checked at startup through `version.dll`. |
| `official-msix-arm64` | ARM64 origin, compile/static only | `NanaZip.Core.dll` `34e7c0d6...4e53`; `NanaZip.Codecs.dll` `9ac8a82f...03e2`; `K7Base.dll` `45424682...97bcc` | Official MSIX arm64 package SHA-256 `6a0f9800...a813`; never executed here. |

Upstream: <https://github.com/M2Team/NanaZip>, stable tag `7.0.1935.0`, tag
object `5a02ab42a74cd9feb9fd25f23f0bf4d8b449447b`, commit
`b41904d1c7d5ea8401af91b107f8f6c9411d3df5`; release bundle
`NanaZip_7.0.1935.0.msixbundle` SHA-256
`7b1944649655e0d1ca908d5793410afd56755ff702718b8f87142f1fad839ca1`.
Source-built provenance is `tmp/native-engine-worker/win-experiment/win-build.json`
(SHA-256 `124cb988...5dd1`); the manifest records its digest but not a new
PE version. The original probe evidence remains in `tmp/windows-core-probe`.

Licenses: `licenses/NanaZip-License.md` (SHA-256 `4123a8c6...0dbe`),
`licenses/NanaZip-ReadMe.md` (`2448c7e1...a50f`) and
`licenses/Mile.Mobility-License.md` (`64fe7c76...af7c`). The first is the
upstream `License.md` from the stable commit; NanaZip's own source is MIT,
the `SevenZip` folders follow the 7-Zip License, and third-party code keeps
its own terms. Binary redistribution must reproduce the notices; final BOM
and redistribution review is still required before shipping and is not
claimed here.

## Build, stage and verify

The worker stays a standard-library-only nested module; `native/worker/go.mod`
needs no new dependency.

```sh
# 1. Fetch the pinned official MSIX and stage source-built + official x64/arm64
bash native/scripts/fetch-windows-core.sh

# 2. Write engine-build.json into each staged module directory
node native/scripts/write-windows-manifest.mjs --module tmp/windows-com-read/source-built --origin source-built-amd64
node native/scripts/write-windows-manifest.mjs --module tmp/windows-com-read/official/x64 --origin official-msix-amd64
node native/scripts/write-windows-manifest.mjs --module tmp/windows-com-read/official/arm64 --origin official-msix-arm64

# 3. Build worker/test, fixtures, Go tests and protocol e2e under a private Wine prefix
bash native/scripts/test-windows-wine.sh
```

`test-windows-wine.sh` owns `tmp/windows-com-read/wine` as its private prefix;
it never runs `wineserver -k` against a default prefix, never installs the
MSIX and never runs the UI. Logs are written under `tmp/windows-com-read/logs/`
(build metadata, Go test output, protocol harness, rejection cases, ARM64
checks). The 7zz oracle (`MYGOZIP_ORACLE_7ZZ`, default `/opt/homebrew/bin/7zz`)
creates every fixture and its `l -slt` listings. This is not the old 145-check
probe report: `test-windows-wine.sh` re-runs the shipping adapter through the
real worker protocol.

Passing this script establishes: hello/capabilities on both x64 origins;
inspect/test of 7z/zip with item parity against 7zz (paths, dirs, sizes, CRC,
methods, encryption flags); header-encrypted 7z and AES-256 zip prompt/answer;
wrong passwords (7z header `wrongPassword`; AES zip data failure, never `ok`);
prompt cancel with worker reuse; zero live COM objects after each operation;
extract/create fail-closed with zero files created; rejection of malformed
manifest, same-size Core tamper, missing license, write-op claim and version
spoofs; `go vet` clean for amd64/arm64; AArch64 PE compile. It does not
establish real Windows behaviour.

## Startup validation

Before any DLL is loaded, `validateWindowsModule` checks:

- `engine-build.json` is strict JSON, schema 1, protocol 1, ABI 2, platform
  `windows` and this worker's `GOARCH`; upstream tag/object/commit match the
  pin; the origin key is a pinned `kind-arch` pair and its release-manifest
  digest equals the pinned `release-pin.json` digest.
- The origin's file set is exactly the pinned set; each actual DLL is a
  regular file with pinned size and SHA-256. Official DLLs must expose the
  pinned PE `FileVersion`; the source-built DLL must expose none and its
  manifest version must stay empty.
- Every pinned license file exists as a regular file with pinned bytes; extra
  or missing licenses fail.
- The `adapter` fields declare the read-only operation set and no write
  operations.

After loading, the adapter verifies each expected module is loaded from the
private resource directory (not the current directory, PATH or a user plugin
path), and rejects an implicit `NanaZip.ZS.Codecs.dll` or `K7User.dll`. The
loader prefers `SetDefaultDllDirectories(LOAD_LIBRARY_SEARCH_SYSTEM32)` plus
`LoadLibraryExW(<absolute private Core>, LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR |
LOAD_LIBRARY_SEARCH_SYSTEM32)`, with a `SetDllDirectory` + altered-search-path
fallback if the loader lacks the modern flags.

## COM implementation notes

- No cgo, no `go:linkname`, no CLI parsing. `syscall.NewLazyDLL`/`NewProc`,
  `syscall.SyscallN`, `syscall.NewCallback` and `oleaut32`/`version.dll` are
  used; `CoInitializeEx(COINIT_MULTITHREADED)` runs in `init`.
- `PROPVARIANT` is asserted to be 24 bytes with its union at offset 8; IIDs
  and vtable indices come from the stable SDK headers and were exercised by
  the task-51 probe.
- COM object headers and vtables live on the process heap; Go state is keyed
  by object address in a map. No Go pointer is visible to C++. `QueryInterface`,
  `AddRef` and `Release` are implemented; stream/callback refcounts were
  checked to return to zero after every inspect/test (including failures).
- `ICryptoGetTextPassword` has its own vtable and separate interface pointer
  sharing the object's refcount. Returning the primary callback pointer would
  call `SetTotal` where the engine expects `CryptoGetTextPassword`; the
  two-header layout is deliberate.
- Callbacks implemented: `IInStream` (Read/Seek), `IArchiveOpenCallback`
  (SetTotal/SetCompleted/`ICryptoGetTextPassword`), and
  `IArchiveExtractCallback` (IProgress SetTotal/SetCompleted, GetStream,
  PrepareOperation, SetOperationResult, `ICryptoGetTextPassword`). `GetStream`
  always returns a null output stream and refuses `askMode=kExtract`; this is
  a read-only adapter.
- The password is requested only through `Bridge.Password()` (the worker's
  private prompt/answer frame) and cached per operation so one operation asks
  once even for multiple encrypted items. It is never placed in argv, the
  environment, stderr, errors, progress or a regular request; the adapter
  emits no debug logging. Memory-wipe caveats match the existing worker
  README (Go/C++ copies cannot be guaranteed erased).
- Cancellation is cooperative through the same callbacks: progress returns
  false, and `CryptoGetTextPassword` failures abort. There is no automatic
  retry. A cancelled prompt/test returns `cancelled` and the worker can serve
  the next request.
- Failure mapping follows the C ABI: `Open` `S_FALSE` without a password
  prompt -> `notAnArchive`; `S_FALSE` after asking -> `wrongPassword` (7z
  header encryption); `E_ABORT` -> `cancelled`; `E_NOTIMPL` -> `unsupported`.
  A wrong password for AES zip data is a per-item operation failure and is
  reported as `failed`; this adapter does not strongly classify password vs
  corrupt for data-stage failures.

## Handler selection and read semantics

- Handler selection is by the live table's formats: extension match first
  (handler `kExtension` tokens), then single-signature prefix match for a
  renamed archive. The runtime `kClassID` from `GetHandlerProperty2` is passed
  to `CreateObject`; handler indices are never hard-coded (official 7z is
  index 2 and zip 62; the source-built table has 7z at 60 and zip at 0).
- `inspect` reports the selected handler name as `format`; item paths are
  normalized from the Windows handler separator to archive-relative forward
  slashes, matching the shared model and the macOS backend. Literal backslashes
  in stored names were already replaced by 7-Zip before returning the path.
- Items expose path, directory, size/packed size, method, CRC, encryption,
  modification time, POSIX mode and symlink target. Raw archive properties
  map to `physicalSize` (file size, then `kpidPhySize` when defined),
  `headersSize`, `blockCount`, `method` and `isSolid`.
- `test` calls `IInArchive::Extract(NULL, 0xFFFFFFFF, testMode=1, ...)` and
  counts successful files/folders plus per-item failures, mirroring the C ABI.
  Progress is forwarded with the same ~30 ms throttle as the C ABI; bridge
  calls are serialized because 7-Zip may invoke IProgress from another thread.

## Not implemented or not verified

- **Real Windows** x64 or ARM64 execution. All runtime evidence is Wine 11 x64
  simulation on macOS arm64. ARM64 is compile/static only.
- **Write operations** on Windows: `extract`/`create` are fail-closed. The
  approved-output/staging callback unit and Windows handle staging are separate
  work; nothing here is a SafeFS output path.
- `NanaZip.ZS.Codecs.dll`, Brotli/LZ4/LZ5/Lizard and extra hashers/codecs; the
  adapter does not load ZS codecs and must not be read as enabling them. The
  live snapshot comes only from the loaded Core and its built-in tables.
- Nested archives (`CArchiveLink` chains such as `.tar.gz` inner contents),
  multi-volume archives, handlers with a non-zero signature offset, and archive
  modification/SFX/split/hash commands. Only a single handler open is
  implemented; single and length-prefixed multi-signature blobs at offset 0
  are used for renamed-archive detection.
- `IArchiveOpenCallback` does not implement `IArchiveOpenVolumeCallback` or
  `IArchiveExtractCallbackMessage2`; 7z/zip read paths do not require them.
- The single-frame inspect limit is inherited from the worker protocol (8 MiB);
  large listings are not paged here.
- MSIX install, bundled UI, signing/Authenticode, store/identity, installer,
  network, EDR/AppLocker, Windows 10 minimum build, and license/BOM clearance
  are not covered.
- `native/README.md` and `native/scripts/test-macos.sh` are shared files owned
  by the native worker unit; their Windows notes are updated there, not here.

## Files

- `release-pin.json`: public origin, hash, version, source and license pins.
- `licenses/`: pinned upstream license and notice texts.
- `../worker/engine_windows.go`: selects `winComBackend`.
- `../worker/wincom_windows.go`: read backend, COM callbacks, handler selection.
- `../worker/wincom_api_windows.go`: Win32/COM primitives, GUID/PROPVARIANT,
  BSTR and version-resource helpers.
- `../worker/wincom_manifest_windows.go`: startup pin and manifest validation.
- `../worker/wincom_windows_test.go`: layout, 15 tamper cases, read backend
  parity/prompt/cancel/refcounts/fail-closed tests.
- `../scripts/fetch-windows-core.sh`, `write-windows-manifest.mjs`,
  `test-windows-wine.sh`: fetch, manifest and private-Wine verification.
