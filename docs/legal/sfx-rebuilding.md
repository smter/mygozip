# MyGoZip Windows SFX host rebuild guide (engineering record, not a legal opinion)

Status: engineering instructions for the Windows SFX host templates built by
`native/sfx/build-sfx-host.sh`. Owner: volce-sfx-runtime (ticket 190 / task-238; work-dir ownership hardening ticket 197 / task-245; mid-run publication hardening ticket 203 / task-251).
This file is embedded in the SFX host template as `SOURCE_INSTRUCTIONS.md` and
is copied into the notices tree only; it is not a runtime resource. It is not a
lawyer's opinion, not a compliance certification, and not a statement that the
corresponding-source package is published. The existing macOS app rebuild guide
`docs/legal/rebuilding.md` is unchanged and is embedded separately as
`REBUILDING-MACOS.md`; it does not describe Windows/SFX and this guide does not
replace it.

## 1. Scope and non-claims

This guide covers rebuilding the two unsigned Windows SFX host templates:

- `mygozip-sfx-amd64.exe` (full manifest, origin `source-built-amd64` by default);
- `mygozip-sfx-arm64.exe` (full manifest, origin `official-msix-arm64`; compile/static only).

It does **not** cover the macOS app, the full MyGoZip product, Windows
installers/MSIX, signing, or OS trust. Templates are unsigned; signing the final
assembled SFX EXE is a separate release gate and template-before-sign + append is
forbidden. Wine x64 is a simulation, not real Windows. ARM64 is never executed
here. Real Windows DACL/GUI/manual extraction and ARM64 execution remain
**unverified**, and no claim of production security or full SFX completion is
made by this guide.

## 2. Pinned inputs

| Input | Pin / value | Where recorded |
| --- | --- | --- |
| NanaZip upstream | tag `7.0.1935.0`, tag object `5a02ab42a74cd9feb9fd25f23f0bf4d8b449447b`, commit `b41904d1c7d5ea8401af91b107f8f6c9411d3df5`, version `7.0.1935.0` | `native/worker/manifest_source.json`, `native/windows/release-pin.json` |
| NanaZip patches | `0001-restore-upstream-7zip-posix-files` (`12c9de07...`), `0002-port-nanazip-modifications-to-posix` (`1e81f510...`), overall `5cf93de72a1fc26b31e565e6425f49bf9f800355c657553099d096035deaf91f` | `native/worker/manifest_source.json`, `native/patches/`, prepared marker |
| Mile.Mobility | commit `e4f1c2eb60e902bfe5c8a4f0cbf492656018d3ce` (MIT) | `manifest_source.json` dependency, prepared marker |
| Prepared source tree | `tmp/native-engine-worker/src` with `.mygozip-prepared` (`commit=b41904d1...`, `mile=e4f1c2eb...`, `patches=5cf93de7...`); the pinned tree used for this checkpoint has **4202** regular files (builder records the actual count; it must be > 0 and the marker must match) | `native/scripts/fetch-sources.sh`, `.mygozip-prepared` |
| NanaZip official bundle | `NanaZip_7.0.1935.0.msixbundle` sha256 `7b1944649655e0d1ca908d5793410afd56755ff702718b8f87142f1fad839ca1`; x64 MSIX `629389ae...`; arm64 MSIX `6a0f9800...` | `native/windows/release-pin.json` |
| amd64 source-built Core | `NanaZip.Core.dll` sha256 `0af77d6b2b9c973979a9d6446e1f896bcfedbb42a5796867c94dcb438631dfd4`, 6,448,209 bytes; `win-build.json` sha256 `124cb9882eeef2b58b5ef460de83720463277c0eaf0faf3802c1500922e15dd1` | `release-pin.json` `origins.source-built-amd64` |
| amd64 official MSIX x64 | Core `2db267f3...`, Codecs `37f976db...`, K7Base `e6a7f231...` | `release-pin.json` `origins.official-msix-amd64` |
| arm64 official MSIX | Core `34e7c0d6...`, Codecs `9ac8a82f...`, K7Base `45424682...` | `release-pin.json` `origins.official-msix-arm64` |
| Licenses (pinned) | `NanaZip-License.md` `4123a8c6...`, `NanaZip-ReadMe.md` `2448c7e1...`, `Mile.Mobility-License.md` `64fe7c76...` | `release-pin.json` `licenses` |

`source.patchOverallSha256` is sha256 over the concatenation of the
`manifest_source.json` patch files in order; it is computed by the builder and
checked against `.mygozip-prepared` (not guessed). `source.fileCount` uses the
same algorithm as `native/scripts/write-build-manifest.mjs`: regular files
recursively, `.git` excluded. A missing/mismatched prepared tree is an error,
never a fabricated `0`.

## 3. Tools actually used

Observed in the checkpoint environment (record the actual versions in your
evidence; do not claim newer/other versions were tested):

- Go `1.27.3` (`go.mod` and `native/worker/go.mod` require `go 1.27.3`; `go version` was `go1.27.3 darwin/arm64`);
- Node `v24.22.2` (runs `native/scripts/write-windows-manifest.mjs`);
- Wine `11.0` (x64 simulation for `--dump-capabilities` and the Windows test binary; always a private `WINEPREFIX`);
- Python `3.14.3` (builder helpers, manifest merge, checks; `python3`);
- `git` (source archive), `tar`, `shasum`; `7zz` 26.06 only for `native/sfx/make-sfx-fixtures.sh`;
- `go` module cache with `golang.org/x/sys v0.50.0`, `golang.org/x/text v0.43.0` (and the cached Go 1.27.3 toolchain).

Keep `HOME`, `TMPDIR`, `GOCACHE`, `GOMODCACHE` (read-only shared cache),
`WINEPREFIX`, work and test dirs under the repository `tmp/` (private), and set
`GOWORK=off`. Do not use a default Wine prefix, default user data, OS input, or
any register/sign/push operation.

## 4. Core origins and the unresolved Core rebuild/repin limit

The builder does **not** build NanaZip Core from source. It copies the pinned
Core/support DLLs and licenses from `--core-root` (default
`tmp/windows-sfx-runtime/wincore`, staged by
`MYGOZIP_WINCOM_WORK=<core-root> native/scripts/fetch-windows-core.sh`).

`fetch-windows-core.sh` downloads the pinned official MSIX bundle (hashes above),
extracts the x64/arm64 Core/support sets and stages the pinned source-built amd64
Core (from `tmp/native-engine-worker/win-experiment/` or the pinned win-probe
asset). It never installs the MSIX or runs its UI.

**NeedPinnedCore (unresolved):** the native worker full-manifest gate
(`native/worker/wincom_manifest_windows.go`) pins the Core/support hashes of the
origin. A fresh self-built Core does not pass the fixed pin: the independent
task-224 run rebuilt a Core from the pinned source with `win-probe.sh` and got
sha256 `b99e4390...`, which differs from the pinned `0af77d6b...`. Therefore the
source-built amd64 Core binary **cannot be rebuilt from source through the fixed
pin** in this checkpoint. Core full-source rebuild/repin remains unresolved; do
not substitute an arbitrary DLL, do not edit `release-pin.json` or the worker
gate, and do not present a fresh self-built Core as pinned/valid. This guide and
the builder use the pinned origins only.

## 5. Prepared upstream source tree

`native/scripts/fetch-sources.sh` fetches NanaZip at `b41904d1...` and
Mile.Mobility at `e4f1c2eb...`, applies `native/patches/0001` and `0002`, and
writes `.mygozip-prepared` with `commit`, `mile` and `patches` (overall). The
builder requires the marker to match and computes the real file count (4202 for
the pinned tree; > 0). Pass `--prepared-tree DIR` to use another explicit copy;
it is an external input and is not copied into the host source copy.

## 6. Builder options

Run `native/sfx/build-sfx-host.sh --help` for the current list. Supported options
(read from the script; keep in sync):

- `--arch amd64|arm64|both` (default `both`);
- `--work DIR` — private work dir, must be inside `<repo>/tmp` (default `tmp/windows-sfx-runtime/build`);
- `--commit SHA` — exact commit archive via `git archive` (default: clean HEAD; a dirty tree requires `--commit` or `--source-tree`);
- `--source-tree DIR` — already-extracted source tree (local/WIP tests; label `local-tree` unless `--commit` is also given); the source root may contain `--work`; the work dir, top-level `tmp`/`.scratch`/`.git`, generated/cache dirs and payload/secret-like files are excluded from the private host source copy; the source is never modified; `--source-tree` and `--work` resolving to the same directory (including symlink aliases) is rejected;
- `--amd64-origin source-built-amd64|official-msix-amd64` (default `source-built-amd64`);
- `--core-root DIR` — staged pinned Core origins (default `tmp/windows-sfx-runtime/wincore`); explicit external input, not rebuilt from source and not copied into the host source copy;
- `--prepared-tree DIR` — prepared upstream tree with `.mygozip-prepared` (default `tmp/native-engine-worker/src`); explicit external input;
- `--manifest-mode full|basic` (default `full`; `basic` is for pure-runtime tests only and is rejected by the host Hello and runtime strict decoder);
- `--built-at TIMESTAMP` (default: source commit time, else now), `--app-version TEXT` (default `0.1.0-dev`), `-h/--help`.

`--source-tree` copies the source root to `.run.XXXXXX/host-src-<arch>` with a
deterministic exclusion list and then verifies required build inputs exist
(`cmd/mygozip-sfx`, `internal/sfxruntime`, `internal/enginehost`, `go.mod`,
`LICENSE`, `THIRD_PARTY_NOTICES.md`, `docs/legal/sfx-rebuilding.md`,
`docs/legal/rebuilding.md`, `native/licenses/README.md`,
`native/licenses/manifest.json`, `native/licenses/texts`,
`native/windows/licenses`). If a required input is missing it fails; it never
silently succeeds after dropping needed data. All build outputs and staging
(source archive `src-<commit>`, `host-src-<arch>`, `postmerge-amd64`,
`caps-module-amd64`, `wine-*`, `bin/assemble-sfx`, the built template,
`templates.json` and logs) live in one private hidden per-run directory
`work/.run.XXXXXX/` created by `mktemp -d`; the run dir is kept on success as
evidence and on failure as a residual diagnostic (not auto-deleted). During the
build nothing is written to `work/templates`, `work/modules` or `work/bin`.

**Fresh-work policy (work directory ownership).** The builder never reuses,
replaces or deletes existing `--work` contents. `--work` must be absent or an
existing empty, non-symlink directory; any existing entry (`templates`,
`modules`, `bin`, `src-*`, `.run.*`, an old `.sfx-build-generated` marker or
unknown data) is refused before any source fetch or build (`--work is not fresh`).
Old markers from the 3909fb39 builder grant no reuse authorization, and
marked/replaced directories or symlinks to external directories are not
accepted. Use a new unique `--work` directory for each run; the builder does not
remove old work dirs for you. This is a build-convenience policy, not a
reduction of product scope.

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

## 7. Rebuild steps

From the repository root, with private environment under `tmp/`:

```sh
# 1. prepared upstream source tree (no-op when the pinned marker already matches)
sh native/scripts/fetch-sources.sh

# 2. stage pinned Core origins (network needed only when not already staged)
MYGOZIP_WINCOM_WORK=$PWD/tmp/volce-sfx-build-hardening/wincore \
  native/scripts/fetch-windows-core.sh

# 3. build both unsigned full-manifest templates from an exact commit
#    (use a new empty --work dir per run; existing work contents are refused)
native/sfx/build-sfx-host.sh --arch both \
  --commit <exact-sha> \
  --work $PWD/tmp/volce-sfx-build-hardening/build \
  --core-root $PWD/tmp/volce-sfx-build-hardening/wincore \
  --prepared-tree $PWD/tmp/native-engine-worker/src \
  --manifest-mode full
```

For a local candidate, `--source-tree <dir>` may be used instead of `--commit`;
the source root may contain the work dir (the work dir is excluded from the host
copy). Final release candidates should be built from a clean commit archive.

Outputs (all under the private `--work` dir; never commit binaries):

- `templates/mygozip-sfx-amd64.exe`, `templates/mygozip-sfx-arm64.exe` — unsigned, overlay-free, GUI-subsystem PE32+, imports only `kernel32.dll`;
- `templates/templates.json` — entries with `engineBuildId`, `sha256`, `bytes`, `resources`, `origin`, `sourceCommit`, `manifestMode`, `capabilitiesSource`, `capabilitiesInputOrigin`, `capabilitiesExecutedOnTargetArch`, `capabilitiesRealWindowsVerified`, and the top-level `capabilitiesProvenance` note;
- `templates/pe-host-*.json`, `templates/pe-worker-*.json`, `templates/describe-*.json`, `templates/notices-test-*.log`, `templates/caps-*.json`;
- `modules/<arch>/engine-build.json` (full manifest) and `modules/<arch>/engine-worker.exe` + pinned Core/support/licenses;
- `.run.XXXXXX/host-src-<arch>/` — private host source copy with `assets/embed/` and `assets/notices/` replaced (the hidden run dir also holds `src-<commit>/`, `postmerge-amd64/`, `caps-module-amd64/`, `wine-*`, `bin/assemble-sfx`, `out/` with all build outputs, and `publish-journal.jsonl`; kept on success as evidence and on failure as residual diagnostic).
- `templates/`, `modules/<arch>/` and `bin/assemble-sfx` are created at publish time by `publish-sfx.py` (dirfd, `O_NOFOLLOW`, `O_EXCL`, identity journal); any pre-existing entry at those paths is refused and left untouched.

## 8. Capability provenance labels

Capabilities are recorded outside the typed `engine-build.json` (no unknown field
is added; the runtime/worker full-manifest gates are unchanged):

- amd64: `capabilitiesSource` = `wine-amd64-live-dump-of-this-module`,
  `capabilitiesInputOrigin` = the amd64 origin (`source-built-amd64` or
  `official-msix-amd64`), `capabilitiesExecutedOnTargetArch` = `true`,
  `capabilitiesRealWindowsVerified` = `false`;
- arm64: derived as **expected/unverified** from the actual amd64 caps dump used:
  - when amd64 is built in the same run (`--arch both`), the input is this build's
    amd64 module dump: label `source-built-amd64-live-dump-derived-expected-unverified`
    or `official-msix-amd64-live-dump-derived-expected-unverified`, input origin
    `source-built-amd64` or `official-msix-amd64`;
  - when only arm64 is built, the builder produces the official x64 MSIX module
    dump: label `official-x64-live-dump-derived-expected-unverified`, input origin
    `official-msix-x64`;
  - `capabilitiesExecutedOnTargetArch` = `false`, `capabilitiesRealWindowsVerified` = `false`.

`templates.json`'s `capabilitiesProvenance` states the same rule. The native
worker compares the live capabilities it loaded against the full manifest's
declared capabilities (DeepEqual, fails closed), and the `enginehost` host
compares the worker Hello ack/completion capabilities against the build
manifest capabilities (DeepEqual, fails closed); a formal arm64 release still
requires a target dump and a real-machine gate. The source-built
single-Core amd64 module reports 63 formats / 26 codecs / 17 hashers, not the
full 82-format product capability set.

## 9. Full manifest and notices

`engine-build.json` (full) carries `capabilities`, `source`, `patches`,
`artifacts`; the native worker parses it with `DisallowUnknownFields` and
validates the full group. `artifacts` covers exactly the runtime resources
(`runtime/<file>`: 5 entries for amd64, 6 for arm64) and does not contain
`runtime/engine-build.json` (no self-hash; `RuntimeBuildID` and the PE template
SHA-256 bind it). The notices tree is a separate embed (`assets/notices`) and is
**not** a runtime resource or artifact; the resource count stays 5/6.

The builder fills `cmd/mygozip-sfx/assets/notices` in the private host source copy
from tracked texts only: `LICENSE`, `THIRD_PARTY_NOTICES.md`,
`docs/legal/sfx-rebuilding.md` → `SOURCE_INSTRUCTIONS.md`,
`docs/legal/rebuilding.md` → `REBUILDING-MACOS.md`, `native/licenses/README.md`,
`native/licenses/manifest.json`, `native/licenses/texts/*`,
`native/windows/licenses/*`, and a generated `NOTICES.txt`. `SOURCE_INSTRUCTIONS.md`
is this SFX guide; `REBUILDING-MACOS.md` is the unchanged macOS app guide. The
source tree commits only `assets/notices/PLACEHOLDER`; the builder removes it in
the private host source copy and runs `go test ./cmd/mygozip-sfx/assets` there.
`NOTICES.txt` is shown by the host's Licenses button. This is an engineering
inventory, not a legal opinion; operator/legal review remains a release gate.

This EXE does not bundle an upstream source archive; the corresponding-source and
rebuild steps are documented here. Do not put user compressed payloads, caches or
secrets into the source tree or work dir copy.

## 10. Verification and tests

```sh
# builder probes on tiny fixtures (labels, source copy inside/outside work,
# same/alias rejection, shell-metachar paths, exclusions, fresh-work policy and
# the 191 counterexamples, publish-sfx.py dirfd publish/cleanup with planted
# parents/targets refused and unknown/replaced entries kept, failure/INT/TERM
# residual run dir, notices, docs, schema)
native/sfx/test-build-sfx-host.sh

# pure runtime/assets tests
go test -count=1 ./internal/sfxruntime ./cmd/mygozip-sfx/assets
go test -count=1 -race ./internal/sfxruntime

# Windows test binary under a private Wine prefix (x64 simulation)
GOOS=windows GOARCH=amd64 go test -c -o <private>/sfxruntime-amd64.test.exe ./internal/sfxruntime
WINEPREFIX=<private-prefix> WINEARCH=win64 WINEDEBUG=-all wine <private>/sfxruntime-amd64.test.exe -test.v
```

The env-gated real-engine Wine test (`TestRealWine*`) needs the full template,
module dir, fixtures (`native/sfx/make-sfx-fixtures.sh`) and a private work dir;
see `native/sfx/README.md`. Under Wine the production strict private-DACL gate
fails closed because Wine does not persist `SE_DACL_PROTECTED` (raw
`NtQuerySecurityObject` control `0x8004`), so the real-object strict gate is
**INCONCLUSIVE** there; the 60-test Wine run is a functional flow under the
test-only seam, not a production security e2e. The functional matrix covers
single/dir/Unicode/multi-top-level/empty/Copy-LZMA-LZMA2-PPMd/AES256 retry and
cancel/conflict choices/unsafe name and disallowed method before Plan/corrupt
payload, plus temp cleanup and source preservation.

## 11. Known limitations and unresolved items

- **Core rebuild/repin unresolved**: pinned Core binaries are used; a fresh
  self-built Core does not pass the fixed pin (see §4). No new arbitrary DLL or
  fake pin is allowed.
- **Real Windows unverified**: protected DACL, GUI, manual extraction and signing
  are not tested on a real Windows machine; Wine x64 is a simulation.
- **ARM64 not executed**: arm64 templates are compile/static only; capabilities are
  expected/unverified; the worker's live DeepEqual check and the enginehost
  Hello ack comparison fail closed.
- **Unsigned templates**: signing and OS trust are external release gates.
- **No source archive bundled**: corresponding-source package/offer is not part of
  the EXE or this repository's current release output; legal/operator review
  remains a gate.
- **Publish/cleanup race boundary**: the publish phase and cleanup use dirfd
  `O_NOFOLLOW`/`O_EXCL` with recorded `dev:ino` identity, and every testable
  prepublish plant of `templates`/`modules`/`bin` or a publish target is refused
  with zero writes/deletes outside the work/run dirs. Build-phase writes inside
  the private run dir are not a sandbox and universal same-UID race immunity is
  not claimed. Failure/INT/TERM/SIGKILL keep the `.run.XXXXXX` residual
  diagnostic (not auto-deleted; user removes it; next run needs a fresh
  `--work`); cleanup never recursively deletes a directory or unknown content.
- **SFX is not complete**: the SFX runtime/gates have their own independent
  verification and real-machine gates; this guide covers only rebuilding the
  host templates.

## 12. Related records

- `native/sfx/README.md` — builder/runtime overview, notices, tests;
- `docs/legal/rebuilding.md` — existing macOS app rebuild guide (unchanged; embedded as `REBUILDING-MACOS.md`);
- `THIRD_PARTY_NOTICES.md`, `native/licenses/README.md`, `native/licenses/manifest.json` — component inventory and texts;
- `native/windows/release-pin.json` — pinned Core/support/licenses;
- `native/worker/manifest_source.json` — upstream tag/commit/patches/dependency;
- `.scratch/mygozip-implementation/issues/190-sfx-build-provenance-source-copy.md`,
  `197-sfx-workdir-ownership.md` and `203-sfx-midrun-publication.md` — hardening
  tickets (tickets not committed).
