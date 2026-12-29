# native/sfx — Windows SFX host templates

This directory builds the self-contained Windows SFX host template and the
helpers that assemble an unsigned SFX container. It is a build/test toolchain,
not product runtime code. The product runtime lives in `internal/sfxruntime`
and `cmd/mygozip-sfx`.

## Pins

- NanaZip stable tag `7.0.1935.0`, commit `b41904d1c7d5ea8401af91b107f8f6c9411d3df5`
  (`native/windows/release-pin.json`, `native/worker/manifest_source.json`).
- Prepared source tree: `tmp/native-engine-worker/src` with `.mygozip-prepared`
  (`commit=b41904d1...`, `mile=e4f1c2eb...`, `patches=5cf93de7...`).
- Patch overall SHA-256 is sha256 over the concatenation of the
  `manifest_source.json` patch files in order (`5cf93de7...`); it is computed,
  not guessed, and checked against `.mygozip-prepared`.
- `source.fileCount` is the real prepared-tree count using the same algorithm as
  `native/scripts/write-build-manifest.mjs` (regular files recursively, `.git`
  excluded). A missing/mismatched prepared tree is a hard error, never `0`.
- Windows Core origins come from `native/windows/release-pin.json` and are staged
  by `native/scripts/fetch-windows-core.sh`:
  - `source-built-amd64` (default amd64): `tmp/native-engine-worker/win-experiment/NanaZip.Core.dll`
    (sha256 `0af77d6b...`), built from the pinned tag by task-44's win-probe;
  - `official-msix-amd64`: official MSIX x64 `NanaZip.Core.dll` + support DLLs;
  - `official-msix-arm64`: official MSIX arm64 Core/support (compile/static only).
  Nothing binary or licensed is committed; staged assets stay under `tmp/`.

## Layout

- `build-sfx-host.sh` — reproducible template builder (private tmp source copy).
- `publish-sfx.py` — dirfd-based publish/cleanup helper for the builder: opens
  `--work` and the private run dir with `O_DIRECTORY|O_NOFOLLOW`, verifies their
  recorded `dev:ino` identity, requires `templates`/`modules`/`bin` to be absent
  (any pre-existing entry is refused and left untouched), creates dirs/files
  relative to the work dirfd with `O_NOFOLLOW`/`O_CREAT|O_EXCL` (no overwrite),
  and journals every created object (`dev:ino`) in the run dir. Its `cleanup`
  mode removes only journaled regular files whose identity still matches and
  rmdirs journaled directories only when empty; it never recurses and never
  deletes unknown/replaced entries.
- `pe_check.py` — PE32+ template checks (arch, subsystem, overlay, certificate
  table, imports).
- `assemble-sfx/` — assembles one unsigned SFX file from a template, a 7z payload
  and a module directory (`engine-worker.exe`, `NanaZip.Core.dll`, support DLLs,
  `licenses/`, `engine-build.json`). Signing the final EXE is a separate release
  gate.
- `make-sfx-fixtures.sh` — creates small real 7z fixtures under a private tmp
  directory for the env-gated Wine extraction test.
- `test-build-sfx-host.sh` — tiny-fixture probes for the builder: capability
  provenance labels, safe `--source-tree` copying (inside/outside work,
  same/alias rejection, shell-metachar paths, exclusions without source writes),
  fresh-work policy and the 191 counterexamples (marked/replaced dirs, symlinks
  to external dirs, foreign `src-<commit>` are refused with data untouched),
  `publish-sfx.py` dirfd publish/cleanup (planted publish parents/targets
  refused with external data untouched; unknown/replaced entries kept; residual
  run dir kept), failure/INT/TERM residual semantics, notices/docs content, and
  unchanged runtime/worker full-manifest schema. It sources the builder with
  `MYGOZIP_SFX_BUILD_LIB_ONLY=1` and needs no full build, Wine or network.
- `docs/legal/sfx-rebuilding.md` — dedicated Windows SFX host rebuild guide
  (embedded in the notices tree as `SOURCE_INSTRUCTIONS.md`; the existing macOS
  app guide `docs/legal/rebuilding.md` is unchanged and embedded separately as
  `REBUILDING-MACOS.md`).

## Build

`--work` must be a **fresh** directory under `<repo>/tmp` (absent or empty, not
a symlink) — the builder refuses pre-existing work contents and never reuses or
deletes them, so use a new unique `--work` dir for every run (re-running with
the same non-empty work dir fails with `--work is not fresh`).

```sh
# amd64 full manifest (default). Needs the native worker full-manifest gate
# (task-216) and the prepared source tree.
native/sfx/build-sfx-host.sh --arch amd64 --work tmp/windows-sfx-runtime/build-1

# arm64 compile/static only (never executed here)
native/sfx/build-sfx-host.sh --arch arm64 --work tmp/windows-sfx-runtime/build-arm64-1

# local/WIP tree without committing first (pure runtime tests only)
native/sfx/build-sfx-host.sh --arch amd64 --source-tree tmp/windows-sfx-runtime/src-wip \
  --work tmp/windows-sfx-runtime/build-wip-1
```

Options: `--arch amd64|arm64|both`, `--work` (fresh private dir under
`<repo>/tmp`; existing entries refused, never deleted),
`--commit SHA` (clean HEAD by default; `git archive`), `--source-tree DIR`
(already-extracted source tree, label `local-tree`), `--amd64-origin`,
`--core-root`, `--prepared-tree`, `--manifest-mode full|basic`, `--built-at`,
`--app-version`. See `docs/legal/sfx-rebuilding.md` for the full rebuild guide and
the actual tool versions used for the checkpoint (Go 1.27.3, Node v24.22.2,
Wine 11.0, Python 3.14.3, 7zz 26.06 for fixtures).

`--source-tree` safety rules: the source root may contain `--work`; the builder
resolves both paths physically, rejects `--source-tree` and `--work` resolving to
the same directory (including symlink aliases), and copies the source root into
`.run.XXXXXX/host-src-<arch>` while excluding the work directory, top-level
`tmp`/`.scratch`/`.git`, generated/cache dirs (`node_modules`, `dist`, `.cache`),
payload archives (`.7z`, `.zip`, `.rar`, `.tar`, `.gz`, `.xz`, `.bz2`, `.zst`,
`.br`, `.lz4`, `.lz5`, `.liz`, `.cab`, `.msix*`, `.nupkg`, `.exe`, `.dll`) and
secret-like files (`.env*`, `*.pem`, `*.key`, `*.p12`, `*.pfx`). Symlinks are
not copied. The source is only read (never modified), the copy never recurses
into the work directory, and required build inputs are verified after copying
(missing inputs fail; nothing silently succeeds). `--prepared-tree` and
`--core-root` are explicit external inputs and are not copied into the host
source copy. All build outputs and staging (source archive `src-<commit>`,
`host-src-<arch>`, `postmerge-amd64`, `caps-module-amd64`, `wine-*`,
`bin/assemble-sfx`, the built template, `templates.json` and logs) live in one
private hidden per-run directory `work/.run.XXXXXX/` created by `mktemp -d`;
the run dir is kept on success as evidence and on failure as a residual
diagnostic (not auto-deleted). During the build nothing is written to
`work/templates`, `work/modules` or `work/bin`.

**Publish phase (dirfd/identity).** After all verification, `publish-sfx.py
publish` opens `--work` and the run dir with `O_DIRECTORY|O_NOFOLLOW` and
verifies their recorded `dev:ino` identity. The publish parents `templates`,
`modules` and `bin` must be absent; any pre-existing entry (symlink, file or
directory) is refused and left untouched (`work/templates already exists`).
Directories and files are created relative to the work dirfd with `O_NOFOLLOW`
and `O_CREAT|O_EXCL` (never overwritten), and each created object's `dev:ino`
is journaled in `run/publish-journal.jsonl`. On any conflict the helper rolls
back only its own identity-matched creations; planted/unknown entries are kept.
Every testable prepublish plant of the publish parents or targets therefore
fails closed with zero writes or deletes outside the work/run dirs. This is
not a sandbox and does not claim universal same-UID race immunity for
build-phase writes inside the private run dir.

**Fresh-work policy (work directory ownership).** The builder never reuses,
replaces or deletes existing `--work` contents. `--work` must be absent or an
existing empty, non-symlink directory; any existing entry (`templates`,
`modules`, `bin`, `src-*`, `.run.*`, an old `.sfx-build-generated` marker or
unknown data) is refused before any source fetch or build (`--work is not
fresh`). Old markers from the 3909fb39 builder grant no reuse authorization, and
marked/replaced directories or symlinks to external directories are not
accepted. Use a new unique `--work` directory for each run; the builder does not
remove old work dirs for you. This is a build-convenience policy, not a
reduction of product scope.

**Cleanup (journal/identity, residual run dir).** On failure (EXIT trap, plus
INT/TERM traps that exit 130/143) the builder calls `publish-sfx.py cleanup`,
which verifies the work/run identity, reads the publish journal and removes
only journaled regular files whose on-disk identity (`dev:ino`) still matches;
it rmdirs journaled directories only when they are empty. It never recurses,
never `rm -rf`s a directory, and never deletes unknown, planted or replaced
entries (those are kept and reported as kept/residual). The private
`.run.XXXXXX/` directory is kept on failure as a residual diagnostic (not
auto-deleted): the build outputs inside it are not itemized, so they are not
deleted; remove the residual yourself and use a fresh `--work` for the next
run. SIGKILL cannot be trapped and leaves the same residual plus the
incrementally written journal; a partial publish can be inspected/cleaned
manually with `publish-sfx.py cleanup`. The builder does not claim universal
same-UID race immunity or sandbox isolation during build-phase writes inside
the private run dir.

The builder:
1. builds `assemble-sfx` from the exact source;
2. builds the Windows worker from `native/worker` for the target arch;
3. copies the pinned Core/support/licenses into `modules/<arch>/`;
4. runs `native/scripts/write-windows-manifest.mjs --adapter-mode readWrite`;
5. in `full` mode dumps live capabilities (`engine-worker.exe --dump-capabilities`
   under Wine) and merges `source`, `patches`, `artifacts`, `capabilities` into
   `engine-build.json` (the old writer is not modified);
6. in `full` mode re-runs the amd64 worker against the merged manifest to prove
   it accepts the full document before building the host;
7. copies the source to `.run.XXXXXX/host-src-<arch>`, replaces
   `cmd/mygozip-sfx/assets/embed` with the module directory and builds the host
   with `-ldflags "-s -w -H=windowsgui"` into `.run.XXXXXX/out/`;
8. checks the PE (expected machine, subsystem 2, no overlay, no certificate table,
   no NanaZip imports) and writes `.run.XXXXXX/out/templates.json`;
9. publishes `.run.XXXXXX/out/*` to `work/templates/`, each `.run.XXXXXX/modules/<arch>/`
   tree to `work/modules/<arch>/` and `.run.XXXXXX/bin/assemble-sfx` to
   `work/bin/assemble-sfx` through `publish-sfx.py` (dirfd, `O_NOFOLLOW`,
   `O_EXCL`, identity journal).

Templates must be unsigned, overlay-free, GUI-subsystem PE32+ files. Signing the
final assembled EXE is a release gate; template-before-sign + append is forbidden.

## engine-build.json: full vs basic

Host `validateHandshake` requires `capabilities`, `source`, `patches` and
`artifacts`. The Windows worker parses `engine-build.json` strictly
(`DisallowUnknownFields`) and validates the full group (landed in commit
`3fffa6f`, task-216).

`full` (default) adds:
- `source`: `preparedTreeCommit`, `fileCount`, `patchOverallSha256`, `mileMobilityCommit`
  (exact pins above);
- `patches`: `[{file, sha256}]` matching `manifest_source.json`;
- `artifacts`: keys relative to `filepath.Dir(moduleDir)` including the module
  directory's base name, i.e. `runtime/<resource>` because the runtime layout is
  `<privateTemp>/runtime`; values `{sha256, bytes}`; covers the worker, Core,
  support DLLs and licenses. The builder's post-merge worker check therefore runs
  the worker from a copy whose directory is named `runtime` (the build-time
  `modules/amd64` directory name is not the runtime layout).
- `capabilities`: the worker's live capability snapshot (`formats`/`codecs`/`hashers`).

`basic` omits those four fields. It exists only for pure-runtime tests on a
platform where the full-manifest worker gate is not available; the host Hello and
the SFX runtime's strict decoder reject a basic or partial manifest (all four
fields must be present, or the manifest is rejected).

Capability provenance is recorded outside the typed manifest in
`templates/templates.json` (`capabilitiesSource`, `capabilitiesInputOrigin`,
`capabilitiesExecutedOnTargetArch`, `capabilitiesRealWindowsVerified`) — no
unknown field is added to `engine-build.json`:
- amd64: live `--dump-capabilities` of the built module under Wine (simulation;
  `capabilitiesRealWindowsVerified` stays false); `capabilitiesSource` =
  `wine-amd64-live-dump-of-this-module`, `capabilitiesInputOrigin` = the amd64
  origin (`source-built-amd64` or `official-msix-amd64`);
- arm64: derived from the **actual amd64 caps dump used**, always
  expected/unverified; the arm64 worker is never executed here
  (`capabilitiesExecutedOnTargetArch=false`, `capabilitiesRealWindowsVerified=false`):
  - `--arch both`: this build's amd64 module dump. Default source-built amd64 →
    `source-built-amd64-live-dump-derived-expected-unverified` (input origin
    `source-built-amd64`); `--amd64-origin official-msix-amd64` →
    `official-msix-amd64-live-dump-derived-expected-unverified` (input origin
    `official-msix-amd64`);
  - `--arch arm64` only: the official x64 MSIX module dump →
    `official-x64-live-dump-derived-expected-unverified` (input origin
    `official-msix-x64`).
  The token is recorded next to `caps-amd64.json` (`caps-amd64.source`) by the
  producer of the dump, so the label always names the actual input. The native
  worker compares the live capabilities it loaded against the full manifest's
  declared capabilities (DeepEqual, fails closed), and the `enginehost` host
  compares the worker Hello ack/completion capabilities against the build
  manifest capabilities (DeepEqual, fails closed); a formal arm64 release still
  requires a target dump and a real-machine gate. Do not describe arm64
  capabilities as verified.

The current source-built single-Core amd64 module reports 63 formats / 26 codecs /
17 hashers. That is not the full 82-format product capability set; SFX only needs
7z read + safe extraction and methods Copy/LZMA/LZMA2/PPMd, which are verified by
real Inspect/Plan runs (see the real-engine test), not inferred from counts.

### No self-reference in the manifest digest

`engine-build.json` is embedded in the host PE but is **not** a manifest
resource: the manifest resources are exactly worker, Core, support DLLs and
licenses. `artifacts` therefore covers exactly those resources; an artifact key
for `runtime/engine-build.json` is rejected as unexpected. `engine-build.json` is
bound by (a) the PE template SHA-256 in the SFX manifest (the PE contains the
embedded assets) and (b) `RuntimeBuildID` = `sfx-runtime-sha256:` + sha256 over
sorted `resource name\0size\0sha256` lines plus `engine-build.json\0len\0sha256`,
stored in `manifest.CreatedBy.EngineBuildID`. No resource hashes itself, and
there is no unsatisfiable cycle.

## assemble-sfx

```sh
tmp/windows-sfx-runtime/build/bin/assemble-sfx \
  --template tmp/windows-sfx-runtime/build/templates/mygozip-sfx-amd64.exe \
  --payload payload.7z --out out.exe \
  --module tmp/windows-sfx-runtime/build/modules/amd64 --arch amd64
# print resources + runtime build id only:
tmp/windows-sfx-runtime/build/bin/assemble-sfx --describe --module <module> --arch amd64
```

It only writes the unsigned container layout (`template + payload + manifest +
footer`), re-verifies it with `sfxformat.OpenContainer`, and refuses non-regular
files/symlinks. The output is not signed.

## Licenses and notices

The host embeds a **separate** notices tree (`cmd/mygozip-sfx/assets/notices`,
replaced in the private host source copy by the builder). It is not part of the
runtime resources or the `engine-build.json` artifacts, so the manifest resource
count stays 5 (amd64) / 6 (arm64) and there is no new self-hash. The builder
copies tracked texts only: `LICENSE`, `THIRD_PARTY_NOTICES.md`,
`docs/legal/sfx-rebuilding.md` → `SOURCE_INSTRUCTIONS.md` (the SFX rebuild
guide), `docs/legal/rebuilding.md` → `REBUILDING-MACOS.md` (the unchanged macOS
app guide, not a Windows/SFX guide), `native/licenses/{README.md,manifest.json,texts/*}`
and `native/windows/licenses/*`, and generates `NOTICES.txt` from the actual
host/worker dependency set (`go list -deps`: Go standard library,
`golang.org/x/sys v0.50.0`, `golang.org/x/text v0.43.0`) plus the NanaZip
tag/commit/patch pins, Mile.Mobility commit, the pinned-Core/NeedPinnedCore fact
(Core full-source rebuild/repin remains unresolved; the builder does not rebuild
Core from source and no arbitrary DLL or new pin may be substituted) and
LGPL/7-Zip corresponding-source information. The source tree commits only
`assets/notices/PLACEHOLDER`; no third-party text is duplicated into the repo and
nothing is uploaded or mixed with the user payload. The built host shows
`NOTICES.txt` from the "Licenses…" button. The build script runs
`go test ./cmd/mygozip-sfx/assets` in the private host source copy and verifies
the template contains the NOTICES/LICENSE/SFX-guide/macOS-guide markers (and no
placeholder). This is an engineering inventory, not a legal opinion;
operator/legal review remains a release gate.

## Runtime security notes

- Private temp directories and files are created with a protected
  owner+SYSTEM DACL (`D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;<user>)`). Production
  verifies the created object's security descriptor on the creating handle
  (`checkPrivateSecurityDescriptor` in `internal/sfxruntime/temp_windows.go`):
  protected DACL (`SE_DACL_PROTECTED`), owner = current user, exactly two
  `ACCESS_ALLOWED` ACEs (SYSTEM and current user, `FILE_ALL_ACCESS`), no
  inherited ACEs and no other flags. Missing/foreign/inherited ACEs fail closed
  with `TempInsecure` and the object is removed.
- Wine does not persist `SE_DACL_PROTECTED` (verified with raw
  `NtQuerySecurityObject`; `SetSecurityInfo`/`SetKernelObjectSecurity` do not
  help). Therefore the real-object strict gate is **INCONCLUSIVE** under Wine
  (recorded by `TestWindowsPrivateDirStrictGate`, which expects the production
  gate to fail closed). The checker branches are covered with synthetic SDs by
  `TestWindowsPrivateDACLVerifier`. Flow tests on Wine replace the gate with an
  explicit no-op seam (`installTestPrivateSecurity`) so the rest of the state
  machine can run; that seam is test-only and never active in production. Real
  Windows DACL behavior is not verified here.
- No handle-based operation is an OS sandbox; reparse-point refusal and identity
  checks are defense in depth.

## Tests

```sh
# builder probes on tiny fixtures (no full build, no Wine, no network):
# labels, source copy, fresh-work, 191 counterexamples, publish-sfx.py
# dirfd publish/cleanup (planted parents/targets refused, unknown kept),
# failure/TERM residual run dir, notices/docs, schema
native/sfx/test-build-sfx-host.sh

# pure runtime + unit tests (macOS/Linux)
go test -count=1 ./internal/sfxruntime
go test -count=1 -race ./internal/sfxruntime

# Windows test binary under Wine (private prefix)
GOOS=windows GOARCH=amd64 go test -c -o tmp/windows-sfx-runtime/sfxruntime-amd64.test.exe ./internal/sfxruntime
WINEPREFIX=$PWD/tmp/windows-sfx-runtime/wine-test WINEARCH=win64 WINEDEBUG=-all \
  wine tmp/windows-sfx-runtime/sfxruntime-amd64.test.exe -test.v
```

Real-engine extraction under Wine is env-gated and documented in
`internal/sfxruntime/wine_real_test.go` (needs the full-manifest template, the
module directory and 7z fixtures). Wine is x64 simulation only; ARM64 is never
executed, and no real Windows machine has been used for this work.

```sh
native/sfx/make-sfx-fixtures.sh tmp/windows-sfx-runtime/fixtures
export WINEPREFIX=$PWD/tmp/windows-sfx-runtime/wine-real WINEARCH=win64 WINEDEBUG=-all
export MYGOZIP_SFX_REAL_TEMPLATE="$(winepath -w "$PWD/tmp/windows-sfx-runtime/build/templates/mygozip-sfx-amd64.exe")"
export MYGOZIP_SFX_REAL_MODULE="$(winepath -w "$PWD/tmp/windows-sfx-runtime/build/modules/amd64")"
export MYGOZIP_SFX_REAL_FIXTURES="$(winepath -w "$PWD/tmp/windows-sfx-runtime/fixtures")"
export MYGOZIP_SFX_REAL_WORK="$(winepath -w "$PWD/tmp/windows-sfx-runtime/real-work")"
GOOS=windows GOARCH=amd64 go test -c -o tmp/windows-sfx-runtime/sfxruntime-amd64.test.exe ./internal/sfxruntime
wine tmp/windows-sfx-runtime/sfxruntime-amd64.test.exe -test.v -test.run 'TestRealWine'
```

The real test assembles SFX files from the real template and module, then runs
the real state machine with `enginehost.OpenSfxEngine`. Because the test binary
cannot embed the template's assets, it passes the identical module files via
`Options.Embedded` (`os.DirFS(module)`); the built host embeds them in its PE.
It covers single file, directory + Unicode names, multi-top-level (stem
container), empty archive, Copy/LZMA/LZMA2/PPMd methods, AES256 encrypted
header wrong-password retry + cancel, conflict Replace/ChooseAnother/Cancel,
unsafe entry name and disallowed method rejected before Plan, and corrupt
payload error with temp cleanup and source preservation.

## Known limitations

- Templates are unsigned; Authenticode signing and OS trust are external gates.
- Wine x64 is a simulation, not real Windows; ARM64 is compile/static only.
- amd64 capabilities are a Wine dump of the built worker; arm64 capabilities are
  expected/unverified values derived from the actual amd64 dump named in
  `capabilitiesSource`/`capabilitiesInputOrigin` (source-built amd64, official
  MSIX amd64, or official x64 when only arm64 is built), not real ARM data.
- Core full-source rebuild/repin is unresolved: the builder uses the pinned
  Core/support origins from `native/windows/release-pin.json`; a fresh self-built
  Core does not pass the fixed worker pin (NeedPinnedCore). Do not substitute an
  arbitrary DLL or edit the pin; see `docs/legal/sfx-rebuilding.md`.
- The protected-DACL gate cannot be confirmed under Wine and is INCONCLUSIVE
  there; it must be re-verified on a real Windows machine.
- Publish/cleanup hardening is not a sandbox: publish uses dirfd
  `O_NOFOLLOW`/`O_EXCL` plus recorded `dev:ino` identity so testable prepublish
  plants of `templates`/`modules`/`bin` or a publish target fail closed with zero
  external writes/deletes; build-phase writes inside the private run dir do not
  claim universal same-UID race immunity. Failure/INT/TERM/SIGKILL keep the
  `.run.XXXXXX` residual diagnostic (not auto-deleted; remove it yourself; next
  run needs a fresh `--work`); cleanup removes only identity-matched journaled
  files and empty journaled dirs, never recursive unknown content.
- `cmd/mygozip-sfx` depends on the A3 `enginehost.OpenSfxEngine` bridge; until
  that bridge is committed, templates built here are local candidates only.
