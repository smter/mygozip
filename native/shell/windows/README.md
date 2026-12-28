# MyGoZip Windows native shell extension (task-148 / ticket 101)

Source and material-only engineering for the Windows file-manager integration:
a lightweight C++ COM DLL for the Windows 10 legacy `IContextMenu` and the
Windows 11 modern `IExplorerCommand` (signed sparse MSIX), plus the sparse
package template/generator/validator and an uninstall cleanup hook material.

Status: **compile/unit/COM-in-Wine tested only; nothing is registered,
packaged, signed, or verified in real Explorer.** See "Unverified" below.

## Contract sources (single sources of truth; do not fork)

- Wire contract (token + policy): `tmp/system-integration-core/CONTRACT.md`
  (task-146) — implemented Go reference: `internal/shellbridge`,
  `internal/integration/policy.go`.
- Shell menu/associations table: `tmp/shell-manifest-generator/CONTRACT.md`
  (task-153) — generated C++ header
  `native/shell/generated/shell_menu_win.h`. Production builds include it
  directly; a missing generated header is a build failure
  (`src/table_access.h` has no production fallback). Private tests can still
  compile a fixture generated into `tmp/windows-native-shell/fixture`.
- Stable CLSIDs: `identity.json` (schemaVersion 1, lowercase UUIDv4, no braces):
  `legacyContextMenuClsid` and `modernExplorerCommandClsid`. The file is the
  single source; the generator copies both values into the generated table
  and JSON, and `scripts/check-identity.mjs` fails the build on drift. The
  manifest generator reads the same file. `scripts/gen-guids.mjs` emits
  `guids.h` into the build directory for harnesses.
- The DLL never contains a second command table, selection/availability
  engine, label table or file-format catalog. It renders the generated table
  filtered by the validated policy and four lightweight generated selection
  predicates (`Any`, `AllArchives`, `SingleArchive`, `SingleRegularFile`).
  Final availability, gates, capabilities, paths, confirmation and planning
  stay in the app.

## Behaviour

- **Policy (read-only, fail closed)**: `HKCU\Software\MyGoZip\Integration`
  value `Policy` (`REG_SZ`). Native validates: raw bytes bounded before
  allocation (≤ 8194 bytes), UTF-16→UTF-8 conversion, ≤ 4096 UTF-8 bytes,
  strict JSON (UTF-8, no BOM, no duplicate/unknown keys, no trailing
  non-whitespace, nulls rejected), `v == 1`, `manifestVersion` exact match
  with the compiled table, `language` `en`/`zh-Hans`, boolean
  `legacyExtras`, 1..20 unique allowlisted `commandIDs`, legacy-only IDs
  require `legacyExtras=true`. Any failure → no menu at all. Native never
  writes the policy.
- **Menu**: generated groups/order, group separators between consecutive
  visible groups, legacy-only commands only when `legacyExtras=true` on every
  surface (modern included), localised labels from the table, `%s`
  substitution using only the generated `archiveBase`/`selectionBase` rules
  with the generated fallback (no archive-name heuristics, no extra quotes).
- **`archive.openWith`**: all 8 catalog open types come from the table.
  Legacy renders a nested "Open with type" submenu (all 8; unverified
  `* # #:e` are disabled/grayed with help text). Windows 11 modern
  `IExplorerCommand::EnumSubCommands` cannot contain nested subcommands
  (Microsoft docs), so the 8 types are flattened into root `MyGoZip` leaves
  titled `<openWith label><": " / "："><openType label>` (same business command
  id, different `params.openType`; no new command IDs/label table). Unverified
  types stay visible but `ECS_DISABLED` with a tooltip reason and are refused
  by Invoke. Verified flag comes from the generated table, not from this DLL.
- **Token + launch**: compact UTF-8 JSON `{v:1,surface,command,paths[,params]}`
  → unpadded base64url. Limits enforced before emitting (24000 ASCII token,
  18000 decoded bytes, 1..512 paths, 4096 bytes/path, 16384 total, no
  truncation). `cwd` is never inferred or synthesized. `params.openType` is
  sent only for `archive.openWith` and only with a verified table value.
  Invoke re-checks the freshly loaded policy, selection predicate and
  verified flag, then launches `<install>\MyGoZip.exe` (derived from
  `<install>\shell\MyGoZipShell.dll`) with `CreateProcessW` and the single
  opaque argument `--mygozip-shell=<token>`. No shell, batch, cmd or
  PowerShell; no user-controlled executable. Errors show a localized message
  box (never echo the token/paths) and never launch a partial token.
- **COM**: `DllGetClassObject` (legacy + modern CLSIDs, `IClassFactory`),
  `DllCanUnloadNow` (live object/factory/lock count). No
  `DllRegisterServer`/`DllUnregisterServer`; registration is owned by the Go
  integration adapter (future per-user HKCU legacy/OpenWith) and the signed
  sparse package (modern). `IShellExtInit` + `IContextMenu` for legacy;
  `IExplorerCommand` + `IEnumExplorerCommand` for modern (root `MyGoZip`).
  The DLL never opens archives, reads passwords, writes the registry or
  accesses the network; menu construction is bounded (≤ 8 KiB policy read,
  ≤ 513 gathered paths, bounded parsing) and does no archive work.

## Build & test

Requirements: x86_64-w64-mingw32-g++ / -windres (MinGW-w64) for the default
x64 path, node, Wine (for x64 tests). Current host x64: mingw 16.2.0, wine 11.0;
**no** aarch64-w64-mingw32 compiler on PATH, NSIS, MakeAppx/SignTool, makemsix or
signing certificate. ARM64 builds require an explicitly supplied isolated
toolchain via `--toolchain-bin DIR` or `MYGOZIP_SHELL_TOOLCHAIN_BIN=DIR`
(an unpacked official llvm-mingw release staged under
`tmp/windows-arm64-cross-build/toolchain/`, not committed and not hardcoded
to a home directory). A missing ARM64 compiler still exits 3 with no artifact.

```
bash native/shell/windows/scripts/build-windows-shell.sh           # production DLL (needs generated header)
bash native/shell/windows/scripts/build-windows-shell.sh --test    # test DLL + harness (tx hooks)
bash native/shell/windows/scripts/build-windows-shell.sh --arch arm64 --toolchain-bin <unpacked>/bin  # real ARM64 build; missing compiler exits 3 with no artifact
bash native/shell/windows/scripts/test-windows-shell-materials.sh  # manifest + installer static checks
bash native/shell/windows/scripts/test-windows-shell-wine.sh       # x64 complete suite under private Wine prefix
node native/shell/windows/scripts/test-cross-toolchain.mjs --toolchain-bin <unpacked>/bin  # ARM64 build + PE/objdump audit only; never runs ARM64
```

Outputs work under `tmp/windows-native-shell/{build,logs,materials,fixture,wine}`.
The cross-toolchain verifier writes to
`tmp/windows-arm64-cross-build/test-cross/{logs,provenance.json}` and builds
the ARM64 production DLL + smoke EXE and the ARM64 test DLL + test harness with
a real `aarch64-w64-mingw32-clang++`/`-windres`, checking PE32+ machine
`0xAA64`, exports/imports and source audit against an independent PE parser
and `llvm-objdump`. ARM64 artifacts are never executed (no Wine ARM64).
The test harness (301 checks) links the pure logic directly and drives the
test DLL through `LoadLibrary` + `DllGetClassObject` with fake
`IDataObject`/`IShellItemArray` selections; Invoke is captured by a
test-only hook (no real app launch). The production smoke exe (18 checks)
loads the production DLL, checks that no test hooks/registration exports are
present, and proves fail-closed behaviour with no policy in the private Wine
prefix. Tests never write HKCU (private prefix `user.reg` checked).

Materials: `AppxManifest.xml.in` + `scripts/generate-appx-manifest.mjs`
(fixed arguments, bounded/XML-escaped, modern CLSID from identity.json) +
`scripts/validate-appx-manifest.mjs` (strict parser: namespaces, identity,
publisher`CN=`, version, neutral arch, external content, capabilities,
AppListEntry none, COM class path/STA, ItemTypes `*` + `Directory` only,
no legacy CLSID, no associations/schemes/background/unknown elements, no
leftover placeholders, identity/CLSID match). 83 material checks pass (the
task-101 baseline was 51; task-127 added 32 installer-token/negative checks).

`installer.nsh` defines only `customUnInstallBefore`: fixed
`"$INSTDIR\MyGoZip.exe" --mygozip-uninstall-integration`, checks the exit
code, reports failure (with `/SD IDOK` for silent uninstalls), never deletes
registry/defaults/user data itself. **It is not wired into mygo.config.ts**
(root/config owner) and the app's cleanup CLI mode is not implemented yet
(main/UI owner). NSIS is absent → static checks only, not compiled.

## Unverified / limits (do not read as passed)

- No real Windows 10/11 x64 or ARM64 machine/VM; no real File Explorer
  loading, rendering, menu positions, DPI/theming, or Invoke through Explorer.
  All COM evidence is Wine 11 x64 in-process with fake shell objects.
- ARM64 is compile/PE-audit only: artifacts are built with an isolated,
  hash-verified official llvm-mingw 20261215 UCRT macOS-universal toolchain
  staged under `tmp/windows-arm64-cross-build/` (not committed; see
  `.scratch/mygozip-implementation/issues/145-windows-arm64-cross-build.md`).
  The production DLL, smoke EXE, test DLL and test harness are PE32+ AArch64
  (machine `0xAA64`), with exports/imports audited. **ARM64 binaries are
  never executed**: no Wine ARM64 run and no Windows ARM64 run. Without an
  explicit aarch64 toolchain, `--arch arm64` still fails with exit 3 and no
  artifact; an x64 compiler behind an aarch64 name is rejected with exit 5 and
  leaves no artifact; x64 is never relabelled as ARM64.
- No signed sparse MSIX: no MakeAppx/SignTool/Windows SDK/certificate, no
  `Add-AppxPackage`; the manifest is only generated/static-validated. No
  Win11 modern menu was ever registered or observed. Real Win11 modern
  remains gated by a trusted signature + real machine verification; legacy
  `IContextMenu` is not used to impersonate the modern menu.
- No HKCU legacy handler/OpenWith registration or `integration` Windows Go
  adapter exists yet; no uninstaller compile/run; `--mygozip-uninstall-integration`
  is not implemented. Nothing was registered, installed, or cleaned.
- Policy positive registry path (value present in HKCU) is covered by
  decode/validation unit tests and a test-only raw-value override; the real
  `RegQueryValueExW` read is exercised only for the missing-value path (the
  test never writes HKCU). No real policy write/ownership log.
- Modern group separators use `ECF_SEPARATORBEFORE` computed from policy group
  order; selection-filtered first items are not available to `GetFlags`
  (no selection parameter), so real Explorer separator rendering is
  unverified. No icons are provided (GetIcon returns E_NOTIMPL).
- Legacy uses standard HMENU items only (no `IContextMenu2/3` owner-draw or
  WM_INITMENUPOPUP handling). Error message boxes from the legacy handler use
  the `CMINVOKECOMMANDINFO` hwnd; modern errors are ownerless.
- Wine conformance for boundary cases (e.g. CLSID parsing, registry API,
  CreateProcessW) may differ from real Windows.
