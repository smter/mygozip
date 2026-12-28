# Windows Core adapter (pure Go COM read + approved staged write)

This directory pins the Windows NanaZip Core assets and records how the
worker's Windows adapter is built and verified. It covers the read backend
from [issue 18](../../.scratch/mygozip-implementation/issues/18-windows-com-read.md)
and the approved staged output unit in
[issue 35](../../.scratch/mygozip-implementation/issues/35-windows-safe-write.md).

**Status (2026-12-28).** The Windows worker (`CGO_ENABLED=0`, `GOOS=windows`)
reads archives through the pinned `NanaZip.Core.dll` and optionally extracts or
creates new 7z/zip archives through approved output callbacks and an inherited
SafeFS stage. Verified under **Wine 11 x64 in a private `WINEPREFIX`** for the
source-built x64 Core (preferred x64 origin) and the official x64 MSIX Core
(control/fallback). Official ARM64 is cross-compiled and statically inspected
only and is never executed. **No real Windows host has run this adapter.** The
adapter does not install the MSIX, run the bundled UI, sign anything, or make
the product Windows-supported; real Windows, host write activation and
platform acceptance remain gates.

Official x64 **ZIP creation** is limited under Wine 11. With default properties
(mtime stored), creation aborts inside the pinned `K7Base.dll` at the missing
`KERNEL32.SystemTimeToTzSpecificLocalTimeEx`. With `tm-` (mtime not stored),
creation succeeds: it publishes a ZIP whose entries carry only DOS timestamps
(1980-01-01), and 7zz reads it as unencrypted when no password is supplied.
Reading that ZIP back with the official x64 Core then aborts at the second
missing API, `KERNEL32.TzSpecificLocalTimeToSystemTimeEx`. Source-built x64 ZIP
creation and readback work; source and official x64 7z creation work; extraction
of 7z and of ZIPs whose entries carry the extended timestamp extra works on both
x64 origins.

Official x64 **DOS-time-only ZIP reads** are blocked under Wine 11 for the same
reason. A ZIP whose entries carry only DOS date/time and no extended timestamp
extra makes official x64 `inspect` abort at
`KERNEL32.TzSpecificLocalTimeToSystemTimeEx` through the `kpidMTime` DOS-time
conversion, before extraction can start. The source-built x64 Core inspects,
tests and extracts that same ZIP normally; the adapter has no source-specific
branch. Extraction of DOS-only ZIPs is verified on source-built only; official
x64 extraction is verified for 7z and for ZIPs with the extended timestamp extra
(the 7zz fixtures).

The script records the official x64 blocked cases as Wine limitations: its
dedicated probes assert `rc=1`, the exact missing API in stderr, and, for the
default creation abort, that no archive is published. A blocked probe is never
counted as a pass, and no stub DLL is injected. The Go tests skip the official
ZIP creation subtests only when the script sets
`MYGOZIP_WINCOM_TEST_WINE_ZIP_BLOCKED=1`; without that explicit Wine marker they
attempt the real creation, so a real Windows host is not auto-skipped.

HIDDEN/SYSTEM attributes do not propagate through Wine's `os.Lstat`; see the
attribute observation under "Not implemented or not verified".

## What the adapter does

- Implements the existing seven-method `nativeBackend` seam in pure Go:
  `init`, `abiVersion`, `capabilities`, `inspect`, `test`, `extract`, `create`.
- Implements the optional `approvedExtractor` and `stagedCreator` seams used
  by `extractApproved` and `createToStage`:
  - extraction streams approved item bytes through a custom COM
    `ISequentialOutStream` into the worker's approved map and inherited SafeFS
    stage;
  - creation scans the requested source tree, supplies metadata to the real
    Core via `IArchiveUpdateCallback`, configures `ISetProperties` and streams
    the archive through a custom COM `IOutStream` into the stage.
- Keeps the legacy path-based `extract`/`create` methods fail-closed. The
  production worker rejects those requests before the backend is called; only
  the explicit probe environment can reach the legacy macOS C ABI path on macOS,
  and Windows still returns `Unsupported`.
- Does not open a final destination or archive path. The only output handle is
  the inherited stage handle owned by `safefs.Stage`; the host publishes with
  `Root.Commit` only after a closed success result.

### Manifest adapter modes

`engine-build.json` declares exactly one adapter profile:

| Mode | `readOnly` | `writeOps` | `implementedOps` | Runtime writes |
| --- | --- | --- | --- | --- |
| `readOnly` | `true` | `[]` | `init, capabilities, inspect, test` | refused as `Unsupported` |
| `readWrite` | `false` | `extractApproved, createToStage` | `init, capabilities, inspect, test, extractApproved, createToStage` | enabled |

Any other combination, duplicate op, partial write set, widened op or
inconsistent `readOnly` flag is rejected before any DLL is loaded. A legacy
read-only manifest is accepted conservatively and can never enable writes: the
backend stores the manifest mode and both approved write methods return
`Unsupported` under a read-only manifest. `write-windows-manifest.mjs` takes
`--adapter-mode readOnly|readWrite` (default `readOnly`) and emits the matching
profile. ARM64 compile-only modules use the read-only profile.

Raw Core capabilities still expose compiled flags such as `canUpdate` and
`canEncode`; those flags are not an implemented-operation claim. This unit
supports only new 7z/zip creation plus approved extraction; archive modification,
incremental updates, split volumes, SFX and extra codec modules remain
unavailable.

## Approved extraction

- The worker validates the request map first: duplicate index/path, invalid or
  escaping path, unknown kind, non-symlink with link target, unsafe or absolute
  symlink target, bad stage identity and missing/inherited stage handles fail
  before any output starts. Requested indices are range-checked against the
  live item count before `IInArchive::Extract`.
- `IArchiveExtractCallback::GetStream` reads actual item metadata from the Core
  and calls `OutputBridge.BeginItem(index, kind, linkTarget)`. The worker's
  `stageOutput` checks index, path, kind and link target against the approved
  map before opening a staged file.
- Files receive a custom `ISequentialOutStream`; every `Write` forwards bytes
  to `OutputBridge.WriteItem`. `SetOperationResult` closes the staged file
  through `OutputBridge.EndItem` only on a successful item result; failures and
  cancellation abort and remove the partial file.
- Directories are begun in `GetStream` and finished by `SetOperationResult`,
  with a fallback finish when a format moves on without reporting the item. A
  symlink is finished inside `GetStream` when the format never calls
  `SetOperationResult`. On Windows `safefs.Stage.Symlink` returns
  `ErrUnsupported`, so approved symlinks and hard links fail closed and no link
  is created anywhere. Unsafe link targets are rejected while parsing the map.
- Counts match the closed item set: files and successfully created symlinks in
  `fileCount`, directories in `folderCount`, failed items in
  `failureCount`. The host's success receipt still requires every approved map
  entry to be closed by `stageOutput.Finish`.
- Passwords use the worker's private prompt/answer frames through the existing
  password cache. One operation asks at most once; a cancelled prompt or data
  failure aborts without automatic retry. Passwords are never put in argv, the
  environment, progress, errors, normal requests or logs.

## New archive creation

- Creation is new-archive-only. The adapter looks up the live handler by
  `kName` and uses its runtime `kClassID`; handler indices are never
  hard-coded. Only `7z` and `zip` are enabled for creation in this unit,
  matching the validated product profile; other formats return
  `Unsupported`.
- The source tree is scanned in Go before any output starts. Regular files and
  directories are accepted; symbolic links, junctions/reparse points and special
  files are rejected. Archive paths are derived from the base name of each
  input path plus relative child names, using forward slashes, with duplicate
  paths rejected. Directories are ordered before files for deterministic output.
- `IArchiveUpdateCallback` supplies metadata from the real file info:
  UTF-16 BSTR paths, `kpidIsDir`, `kpidSize` (VT_UI8), Windows attributes
  (VT_UI4), creation/access/write FILETIMEs, and optional POSIX mode bits. The
  client-reported bytes arrive in native-heap PROPVARIANTs. Source files are
  opened only when the handler asks for a stream; the returned stream closes
  its file when the last COM reference is released.
- `ISetProperties` receives the catalog-resolved engine properties exactly as
  sent by the parent protocol. The adapter mirrors 7-Zip's string-to-typed
  conversion: numeric decimals become VT_UI4/VT_UI8, empty `name-`/`name+`
  values become booleans, other values become BSTRs. The adapter does not copy
  the catalog or turn unknown methods/formats into supported ones.
- The archive bytes go through a custom `IOutStream`: `Write` maps to
  `OutputBridge.WriteItem`, `Seek` to `OutputSeeker.SeekItem`, and `SetSize` to
  `OutputTruncater.TruncateItem`, all backed by the staged `StageFile`. The
  stream never sees a destination path. On success `OutputBridge.EndItem`
  closes the archive for host commit; on error, cancellation or timeout the
  partial archive is aborted and removed.
- Passwords reach the Core only through the update callback's crypto
  interfaces (`ICryptoGetTextPassword2` and `ICryptoGetTextPassword`), using the
  already-prompted session password. The 7z header
  encryption property `he=on` and Zip encryption mode properties `em=AES256`
  and `em=ZipCrypto` are applied by the real Core handlers. No password is
  accepted in request JSON (an unknown `password` field is rejected fatally
  without echo).
- `IArchiveUpdateCallback::SetOperationResult` records item failures; the
  result is `OK` only when `UpdateItems` returns success with zero failures and
  the staged archive closes. File/folder counts are the scanned input counts.
- Cancellation is cooperative through `IProgress`: progress reports go through
  the worker bridge, and a cancelled bridge call aborts the update. A worker
  killed during creation leaves a partial staged archive and no target output;
  the host must `Root.Cleanup` the stage.
- Not implemented in this unit: incremental update, modifying an existing
  archive, split volumes, SFX, hash creation, extra codecs/native formats, and
  per-file or total byte quotas.

## Windows implementation notes

- No cgo, no `go:linkname`, no CLI parsing. `syscall.NewLazyDLL`/`NewProc`,
  `syscall.SyscallN`, `syscall.NewCallback` and `oleaut32`/`version.dll` are
  used; `CoInitializeEx(COINIT_MULTITHREADED)` runs in `init`.
- `PROPVARIANT` is asserted to be 24 bytes with its union at offset 8. IIDs and
  vtable indices come from the stable SDK headers (`IArchive.h`, `IStream.h`,
  `IPassword.h`, `ICoder.h`, `IDecl.h`) and the task-51 probe. The update
  callback has separate `ICryptoGetTextPassword` and
  `ICryptoGetTextPassword2` headers sharing one refcount so vtable slot 3 is
  never confused with `SetTotal`.
- All COM object headers and vtables live on the process heap; Go state is keyed
  by object address in a map. No Go pointer is visible to C++. `QueryInterface`,
  `AddRef` and `Release` are implemented; refcounts return to zero after read,
  extract and create operations, including rejected/cancelled paths. Update
  source streams are closed when their last COM reference is released.
- The loader is unchanged from the read unit: `SetDefaultDllDirectories` plus
  `LoadLibraryExW` with the private directory and System32, then loaded-module
  path verification and rejection of implicit `NanaZip.ZS.Codecs.dll` or
  `K7User.dll`. Handler selection is by live `kName` and runtime `kClassID`.
- `wincom_windows.go` holds the read backend and COM object registry;
  `wincom_extract_windows.go` and `wincom_create_windows.go` add the approved
  callbacks and update pipeline; `wincom_api_windows.go` holds Win32/COM
  primitives; `wincom_manifest_windows.go` holds pin and adapter-mode
  validation.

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
- The adapter profile is exactly `readOnly` or `readWrite` as shown above.
  `readOnly` gives `writeEnabled=false`; `readWrite` gives
  `writeEnabled=true`; all other op sets and modes fail closed.

After loading, the adapter verifies each expected module is loaded from the
private resource directory and rejects implicit auxiliary modules.

## Build, stage and verify

The worker stays a standard-library-only nested module; `native/worker/go.mod`
needs no new dependency.

```sh
# 1. Fetch the pinned official MSIX and stage source-built + official x64/arm64
bash native/scripts/fetch-windows-core.sh

# 2. Write read-only manifests (default mode) and, for write testing, the
#    explicit read-write profiles on private copies
node native/scripts/write-windows-manifest.mjs --module tmp/windows-safe-write/source-built --origin source-built-amd64 --adapter-mode readOnly
node native/scripts/write-windows-manifest.mjs --module tmp/windows-safe-write/official/x64 --origin official-msix-amd64 --adapter-mode readOnly
node native/scripts/write-windows-manifest.mjs --module tmp/windows-safe-write/official/arm64 --origin official-msix-arm64 --adapter-mode readOnly
node native/scripts/write-windows-manifest.mjs --module tmp/windows-safe-write/write-modules/source-built --origin source-built-amd64 --adapter-mode readWrite
node native/scripts/write-windows-manifest.mjs --module tmp/windows-safe-write/write-modules/official-amd64 --origin official-msix-amd64 --adapter-mode readWrite

# 3. Build worker/test, fixtures, Go tests, protocol e2e, oracle checks
bash native/scripts/test-windows-wine.sh
```

`test-windows-wine.sh` owns `$WORK/wine` as its private prefix (default
`tmp/windows-safe-write/wine`); it never runs `wineserver -k` against a default
prefix, never installs the MSIX and never runs the UI. Logs are written under
`$WORK/logs/`. The limitation probes are generated under
`$WORK/windows-wine-limitations/` and compiled with `go test -c -overlay`, so no
product Go file is modified; their logs are `logs/wine-probe-*.out/.err`. The 7zz
oracle (`MYGOZIP_ORACLE_7ZZ`, default `/opt/homebrew/bin/7zz`) creates the
fixtures, its listings, and independently verifies created archives and committed
trees. This is not the old probe report; the script runs the shipping adapter
through the real worker protocol.

The script covers:

- read regression on both x64 origins with read-only manifests: layout,
  manifest tamper rejection, inspect/test parity, encrypted prompt/wrong
  password/cancel, legacy path rejection, zero COM objects, plus runtime denial
  of approved writes under read-only mode;
- write tests with read-write manifests for both x64 origins: direct and protocol
  `extractApproved` for plain/encrypted 7z and ZIP; direct and protocol new
  7z Maximum x7, header-encrypted 7z x7 and Zip AES-256/ZipCrypto/plain,
  including catalog-style `d=8388608b` and `memuse=80%` string properties; Unicode
  7z secret and ASCII Zip secrets with no echo; inherited Windows HANDLE stage;
  cancellation and retry for create and extract; worker kill and host cleanup;
  negative map/handle/kind/link-target/out-of-range cases; hardlink/symlink
  refusal; create rejection of a real Windows source symlink (created through
  CreateSymbolicLink because Wine flattens host Unix symlinks), duplicate or
  missing inputs, empty inputs and unsupported formats; parser unknown-field
  no-echo fatals; manifest read/write mode tamper rejection;
- independent 7zz oracle checks for both x64 origins on created archives and
  committed extraction trees. Source-built covers all 7z and ZIP creation
  cases; official x64 covers 7z creation and extraction of 7z and
  extended-timestamp ZIP cases. DOS-only ZIP extraction and official ZIP
  creation are covered by the limitation probes below, not by the oracle;
- Wine timezone limitation probes, each in its own process: a DOS-only ZIP
  without the extended timestamp extra (generated by the script) is inspected,
  tested and extracted by source-built x64 (2 items, test ok, extract ok) and
  inspected by official x64 (expected rc=1 abort at
  `TzSpecificLocalTimeToSystemTimeEx`); official x64 default-mtime ZIP creation
  is expected to abort with rc=1 at `SystemTimeToTzSpecificLocalTimeEx` and
  publish nothing; official x64 `tm-` ZIP creation succeeds with 6 files/3 dirs
  and is checked by 7zz `t`/`l` (6 files, 3 dirs, Modified 1980-01-01,
  unencrypted) before readback is expected to abort with rc=1 at
  `TzSpecificLocalTimeToSystemTimeEx`. Blocked cases are recorded as Wine
  limitations and never counted as passes;
- ARM64 `CGO_ENABLED=0` compile/static checks only, never executed.

Passing this script establishes the evidence above under Wine 11 x64
simulation on macOS arm64. It does not establish real Windows behaviour, host
Windows write activation, Codecs/Zs extras, archive modification, split/SFX,
signed distribution or platform acceptance.

## Not implemented or not verified

- **Real Windows** x64 or ARM64 execution. All runtime evidence is Wine 11 x64
  simulation on macOS arm64. ARM64 is compile/static only.
- **Official x64 ZIP creation under Wine 11**: the default mtime path is
  blocked at `SystemTimeToTzSpecificLocalTimeEx`. With `tm-`, creation succeeds
  and produces a DOS-time ZIP (1980-01-01) that 7zz reads as unencrypted, but
  readback is blocked at `TzSpecificLocalTimeToSystemTimeEx`. Source-built x64
  ZIP creation and readback work. Real Windows is expected to provide these
  APIs but has not run; the Wine-only skip marker is not set there, so those
  subtests would attempt real creation instead of skipping.
- **Official x64 DOS-only ZIP read/extract under Wine 11**: ZIP entries carrying
  only DOS timestamps (no extended timestamp extra) abort official x64
  `inspect` at `TzSpecificLocalTimeToSystemTimeEx`; source-built x64 inspects,
  tests and extracts them normally. Official x64 extraction is verified for 7z
  and for ZIPs with the extended timestamp extra. Real Windows is unverified.
- **Windows attributes under Wine 11**: after `SetFileAttributes(0x26)`
  (HIDDEN|SYSTEM), Wine reports `GetFileAttributes=0x26`, but Go `os.Lstat`
  (`Win32FileAttributeData`) and the adapter's source scan both see `0x20`, so
  the created archive stores `0x20` for that item. The adapter matches its source
  scan; this is Wine's `Lstat` propagation behavior, not an adapter bug or an
  attribute rewrite. HIDDEN/SYSTEM fidelity on real Windows is unverified;
  check an attributes round-trip on real Windows.
- **Host Windows write activation**: `internal/enginehost` still reports
  staged writes unsupported on Windows; that switch is a separate root unit.
  This unit only changes the Windows worker adapter, its manifest contract and
  its Windows-owned tests/scripts.
- **Approved output on read-only manifest**: intentionally refused at runtime.
  A read-only manifest cannot be used to write; no automatic upgrade exists.
- **Archive modification/incremental update, split volumes, SFX, hash creation,
  archive formats other than new 7z/zip creation**.
- **Symlink creation and hard links on Windows**: SafeFS returns
  `ErrUnsupported` for symlinks; approved symlink extraction and hardlink
  items fail closed. Creation rejects source symlinks/reparse points.
- **Nested archives, multi-volume archives, non-zero signature offsets, extra
  `IArchiveExtractCallbackMessage2` / volume callbacks**: not implemented.
- **`NanaZip.ZS.Codecs.dll`, Brotli/LZ4/LZ5/Lizard and extra hashers/codecs**:
  not loaded or enabled; extra codec gates remain false.
- **Byte quotas / disk exhaustion limits**: none in this unit.
- **Password memory wipe**: Go strings and COM/engine BSTR copies cannot be
  guaranteed zeroed; the adapter avoids argv/env/log/error/progress copies and
  requests each password at most once per operation.
- **MSIX install, bundled UI, signing/Authenticode, store/identity, installer,
  network, EDR/AppLocker, Windows 10 minimum build, license/BOM clearance**.
- **`native/README.md`**: shared file owned by the native worker unit; Windows
  notes stay here.

## Files

- `release-pin.json`: public origin, hash, version, source and license pins.
- `licenses/`: pinned upstream license and notice texts.
- `../worker/engine_windows.go`: selects `winComBackend`.
- `../worker/wincom_windows.go`: read backend, COM registry, shared callbacks.
- `../worker/wincom_extract_windows.go`: approved extraction callback and stage
  output stream.
- `../worker/wincom_create_windows.go`: source scanning, update callback,
  `ISetProperties` conversion, new-archive creation and staged output stream.
- `../worker/wincom_api_windows.go`: Win32/COM primitives, GUID/PROPVARIANT,
  BSTR, version-resource and filetime helpers.
- `../worker/wincom_manifest_windows.go`: startup pin and adapter-mode
  validation.
- `../worker/wincom_windows_test.go`: read backend parity/prompt/cancel/refcounts
  and read-only fail-closed tests.
- `../worker/wincom_e2e_windows_test.go`: direct and real worker-protocol
  approved write, creation, secret, cancel/kill, negative map/handle, parser
  no-echo and write-manifest tests.
- `../scripts/write-windows-manifest.mjs`, `../scripts/fetch-windows-core.sh`,
  `../scripts/test-windows-wine.sh`: manifest generation with adapter modes,
  fetch and private-Wine verification.
