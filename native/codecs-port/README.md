# Portable NanaZip.Codecs for POSIX (macOS)

Status: worker, integration and own host 15-name tests are green on a clean
`8b314d8` archive (task-118 friendly aliases; parent `44e54c8` with Hash110
CAPI/protocol) overlaid with this task's product files; the clean archive does
not contain `native/licenses` and still passes. Independent verification
task-119 remains the lead's separate acceptance step. The module is built and
verified under `tmp/extra-read-formats-hashers`; the production build and
manifest are integrated through `native/Makefile`,
`native/scripts/build-macos.sh`, `native/scripts/write-build-manifest.mjs`,
`native/manifest/NOTICE.md`, `native/worker/manifest_source.json` and
`native/scripts/test-codecs-port.sh`. Shared runtime/resources and UserData
were not overwritten.

## What this directory contains

- `include/`: POSIX compatibility headers (Windows.h, winver.h, winioctl.h,
  K7Base.h, Mile.Helpers.CppBase.h, NanaZip.Codecs.PosixCompat.h).
- `src/`: real POSIX implementations for PropVariant, code pages, path/format
  helpers, K7BaseHash (MD2/MD4/MD5/SHA-1/SHA-256/SHA-384/SHA-512), and the
  module GetModuleProp export.
- `overlay/`: the upstream NanaZip.Codecs.cpp registration overlay plus seven
  unified diffs applied to private copies of upstream handler sources.
- `third_party/mile-json/`: Mile.Json 1.0.1057 source/header copy from the
  pinned NuGet package (MIT; embedded nlohmann/json is MIT; see its
  License.md).
- `scripts/build-codecs-port.sh`: builds NanaZip.Codecs.so from the prepared
  stable tag tree, never from or into the shared build tree.
- `tests/codecs-probe.cpp`, `tests/rhash_oracle.c`,
  `tests/verify_hashers.py`: 30-hasher independent oracle harness.
- `tests/verify_formats.py`, `tests/expected.json`: 15-handler-family
  end-to-end worker harness with malformed and path-traversal cases.
- `tests/verify_manifest.py`: multi-module manifest and report verifier.
- `tests/hostcodes/codecs_host_test.go`: real host `OpenEngine` +
  canonical-metadata + `Inspect` + `Plan(Test)` + `Run(Test)` test for the
  15 production-enabled names.

## Sources and provenance

- NanaZip stable tag 7.0.1935.0, tag object
  5a02ab42a74cd9feb9fd25f23f0bf4d8b449447b, commit
  b41904d1c7d5ea8401af91b107f8f6c9411d3df5.
- Mile.Mobility commit e4f1c2eb60e902bfe5c8a4f0cbf492656018d3ce.
- Mile.Json 1.0.1057 nupkg sha256
  65102331b4dd23ac11ad47921fc535f93ee670013b06634e10662e14c3035d44.
- Hasher oracles: pycryptodome, blake3, xxhash (private venv), independent
  BTIH (pure Python), and RHash 1.4.7 built separately (tarball sha256
  fd0c9a540a542dfbdd3474edc2e15f4f77bc91db778e2581f6a2a80f1f5c82c6).
  RHash internal entry points validate TIGER2 and EDON-R-224/384.
- Format oracles: @electron/asar 3.4.1, wabt 1.0.36, safetensors 0.8.0,
  gguf Python, littlefs-python 0.19.2, python-registry pinned commit
  6ba0cc74907a7dd5a2524c8f1003f0885b1b2748, exfatprogs 1.16.2 and genromfs
  0.5.2 in Docker debian:stable-slim, FreeBSD makefs 20190105, macOS exFAT
  driver via hdiutil, Win16asm + NASM 2.16.03.
- All Python/npm dependencies were installed only under
  `tmp/extra-read-formats-hashers`; no global installs; no user data, server,
  signing or purchase paths were touched.

## Build

Production (default) module via the integrated Makefile:

    make -f native/Makefile -j8 all
    # or only the module target:
    make -f native/Makefile tmp/native-engine-worker/build/darwin-arm64/bin/NanaZip.Codecs.so

The Makefile invokes `native/codecs-port/scripts/build-codecs-port.sh` with
the prepared source, Mile.Mobility and private OUT. The script never writes the
prepared tree; it copies and patches handler sources under `$OUT/overlay-src`.
Production registration excludes fixture-unverified WOF and Windows Storage
Spaces and Windows-only SxS (compile-time gates in
`overlay/NanaZip.Codecs.cpp`).

Private experimental variant (only for gate testing; not for the production
manifest):

    MYGOZIP_CODECS_INCLUDE_UNVERIFIED=1 \
    MYGOZIP_CODECS_SRC=<prepared source> MYGOZIP_CODECS_OUT=<out> JOBS=8 \
    sh native/codecs-port/scripts/build-codecs-port.sh

x86_64 compile-only:

    MYGOZIP_CODECS_SRC=<prepared source> \
    MYGOZIP_CODECS_OUT=<out> MYGOZIP_CODECS_ARCH=x86_64 JOBS=8 \
    sh native/codecs-port/scripts/build-codecs-port.sh

Artifacts currently produced and verified:

- production arm64: 1,758,288 bytes, sha256
  `874b1df404e0121908d70ed0abc511fbabe4551bb8c78119edcf6f3a191b1ae2`
- experimental arm64 (not production): 1,758,288 bytes, sha256
  `93872d16ee2702cf0a23fbfb7bb77c833793493c4ca6b28908abda770074b9c8`
- production x86_64 (compile-only): 1,985,064 bytes, sha256
  `574ada9bf4936c7838bffd24d608f7c0b6cf652e726b82face89be43661b49bd`

## Live capability snapshot

Production (default; loaded by the private engine-worker handshake):

- formats: **82** (67 existing + 15 verified read-only Codecs handlers)
- codecs: **36** (unchanged)
- hashers: **47** (17 Core + 30 Codecs)

Windows Overlay Filter, Windows Storage Spaces and Windows Side-by-Side (SxS)
are **absent** from production capabilities. The private experimental build
(`MYGOZIP_CODECS_INCLUDE_UNVERIFIED=1`) reports **84** formats (adds WOF and
Storage Spaces only; SxS stays absent) and is never used to write the
production manifest.

## Hasher verification (30 new hashers; 47 raw providers)

Command:

    $WORK/venv/bin/python native/codecs-port/tests/verify_hashers.py \
      --probe $WORK/codecs-probe \
      --module $OUT/bin/NanaZip.Codecs.so \
      --rhash-oracle $WORK/rhash_oracle \
      --work $WORK/hash-work \
      --json-out $WORK/hasher-report.json

Result: 30 hashers, 630 oracle checks, 67 known-vector checks, 0 errors over
9 inputs (empty, 1-byte, abc, RFC strings, alpha, alnum, digits, 4429-byte,
1,048,909-byte) and chunk patterns 0/1/7/64/4096/65537 etc. Known vectors
cover RFC 1319/1320/1321 MD2/MD4/MD5, RIPEMD-160, WHIRLPOOL, TIGER, BLAKE3,
BLAKE2b, SM3, ED2K, AICH, XXH32/64/XXH3 and more.

Projection/audit: 47 raw providers = 30 Codecs + 17 Core; 47 unique names; 47
unique (name, digestSize) pairs. Same-name duplicates: none. Same
name+digestSize duplicates: none. MD5 occurs once (Codecs/K7BaseHash); Core 17
has no MD5. The manifest records raw provider count separately from unique
algorithm name count and states explicitly that 47 raw providers are not 47
independent algorithm families. The audit table was sent to
`native-hash-checksum`.

Important semantics:

- MD2, MD4 and MD5 are legacy integrity checksum hashers only; they are NOT
  password hashing or password-based key derivation. Do not present them as
  password crypto.
- XXH32, XXH64 and XXH3_64bits emit the little-endian bytes of the numeric
  hash value (7-Zip <=8-byte digest convention). XXH3_128bits is the 16-byte
  canonical digest. The harness reverses oracle expected bytes for the three
  little-endian hashers; documented in verify_hashers.py.
- K7BaseHash HMAC returns NOT_IMPLEMENTED; no NanaZip.Codecs caller needs it.
- K7BaseHash on POSIX is a real backend, not stubbed: RFC algorithms for
  MD2/MD4/MD5 plus bundled 7-Zip SHA-1/SHA-256/SHA-384/SHA-512 sources. The
  manifest records the actual backend, source sha256, algorithms and vector
  counts.
- Empty and long streaming inputs are part of the 9-input/630-check matrix;
  boundary chunk sizes include 0, 1, 7, 64, 4096 and 65537.

## Format verification (15 enabled verified families; 18 final target)

Command:

    python3 native/codecs-port/tests/verify_formats.py \
      --driver native/extensions/tests/worker-driver.mjs \
      --worker $OUT/bin/engine-worker \
      --module-dir $OUT/bin \
      --fixtures $WORK/fixtures \
      --work $WORK/format-work \
      --json-out $WORK/format-report.json

Result: **17 fixture entries** covering **15 handler families** (UFS has UFS1
and UFS2 fixtures; ROMFS has a normal image and a valid empty image) verified
through real `inspect` + `test` + `extractApproved`; **35 malformed cases**
(including 5 ROMFS malformed variants); 4 traversal cases; 0 errors.

| # | Handler | Fixture / independent oracle | Production status |
|---|---------|------------------------------|-------------------|
| 1 | UFS (UFS1/UFS2) | makefs ffs v1/v2 from source tree; UFS2 superblock relocated to 65536 | verified; dir callback patch + UFS2 relocation |
| 2 | .NET Single File Application | synthetic major=1 bundle; builder content; traversal bundle | verified |
| 3 | .asar (.Electron Archive) | @electron/asar 3.4.1 pack/list/extract | verified; dir callback patch |
| 4 | ROMFS | genromfs 0.5.2 from source tree; normal + valid empty image | verified; dir callback + strict bounds patch |
| 5 | ZealFS | synthetic v1 image per Specification.Zealfs.h (no public writer) | verified; synthetic fixture |
| 6 | WebAssembly (WASM) | wabt wat2wasm + Node validate + section bytes | verified; dir callback patch |
| 7 | littlefs | littlefs-python 0.19.2 | verified |
| 8 | exFAT | exfatprogs mkfs + macOS exFAT driver mounted via hdiutil | verified; AppleDouble files listed, .fseventsd not listed |
| 9 | ZFS | SecurityRonin/zfs-forensic zfs_dir.img (OpenZFS, xattr=dir); content hello zfs xattrs | verified only with overlay patch; see ZFS notes |
| 10 | New Executable (NE) | alexfru/Win16asm hw.asm + NASM; independent NE segment parser | verified |
| 11 | Linear Executable (LE) | synthetic LE image per IMAGE_VXD_HEADER layout (no public writer) | verified; synthetic fixture |
| 12 | PRI (Package Resource Index) | MrmTool WinUIEditor.pri; XBF payload found verbatim at offset 864; 16-bit width patch | verified |
| 13 | SafeTensors | safetensors 0.8.0 arrays; manifest + tensor bytes | verified; traversal name sanitised |
| 14 | GGUF | gguf Python writer/reader; manifest + tensor bytes | verified; traversal name sanitised |
| 15 | Registry Hive | python-registry windows_values.hive; upstream test expectations | verified; matches upstream big-endian and U+3000 tests |
| - | Windows Storage Spaces | none | **not registered in production**; fixture-unverified; source kept; experimental flag only |
| - | WOF (Windows Overlay Filter) | none | **not registered in production**; fixture-unverified; source kept; experimental flag only |
| - | SxS (Windows Side-by-Side) | not registered on POSIX | **not registered**; needs Windows compressapi LZMS + msdelta |

That is **15 enabled handlers** of the **18-format final target**, with 3
not-yet entries in `modules.codecs.registration`. No native format writer was
faked. The final target is not deleted from the registration metadata.

### Fixture provenance and oracle details

- exFAT image: 8 MiB, exfatprogs mkfs.exfat -L MYGOZIP; populated through the
  macOS exFAT driver. macOS creates ._* AppleDouble files; the handler lists
  them, which is why they are in expected.json. .fseventsd is not listed.
- UFS2: makefs places the superblock at 8192; the handler requires
  SBLOCK_UFS2=65536. The fixture copies the 1376-byte superblock to 65536 and
  patches fs_sblockactualloc (sb+992) and fs_sblockloc (sb+1000) to 65536.
  Both UFS1 and UFS2 extract the same source tree.
- Registry: windows_values.hive was written by Windows (RegLoadAppKey +
  RegSetValueEx). Handler output matches upstream test expectations:
  big_endian = 0x12345678 (305419896), ideographic_space = "ab\u3000cd",
  expand = "x\u3000%TEMP%". REG_SZ files carry UTF-16 BOM; REG_EXPAND_SZ is
  emitted without BOM in this handler. The harness decodes values ignoring
  BOM/NUL; hashes remain regression anchors.
- PRI: WinUIEditor.pri is mrm_pri2; extracted Files/WinUIEditor/Themes/
  Generic.xbf is present byte-for-byte in the .pri at offset 864 (XBF magic).
- NE: hw.exe assembled by NASM; harness parses MZ/NE/segment table
  independently and compares both segments.
- ROMFS: sample.romfs is a genromfs image (2048 bytes, declared FullSize
  1072); sample-empty.romfs is a valid empty genromfs image (1024 bytes,
  declared FullSize 96, root inode at 32, two dot entries, 0 items).
- ZFS: zfs_dir.img is the xattr=dir self-minted pool from SecurityRonin/
  zfs-forensic; README records zdb/lsextattr oracles and content
  "hello zfs xattrs\n" for file.txt. The handler only opens it after the ZFS
  overlay patch below.
- Synthetic fixtures (ZealFS v1, LE, .NET bundle major=1): no public writer
  tool was available; the builder and the harness expected hashes are the
  oracle. They exercise real handler parsing and extraction; they are not
  claimed to be real-world binaries.

### ROMFS strict bounds (red -> green)

`overlay/patches/Romfs.patch` adds minimal validity checks while keeping
valid empties accepted:

- declared `FullSize` must be at least the aligned minimum header and must not
  exceed the actual bundle size;
- the root inode must be 16-byte aligned and fit a full header inside
  `FullSize`;
- every inode header, name, NUL terminator, aligned name end, next-inode
  offset, directory content room, hardlink target and regular-file payload
  must stay within `FullSize`;
- a short read or missing NUL is `ERROR_FILE_CORRUPT`, not end-of-chain.

Malformed samples (red) now fail before any extraction:

| Input | Result |
|-------|--------|
| sample.romfs truncated to 1024 bytes (declared 1072) | `notAnArchive` |
| declared FullSize 4096 > actual 2048 | `notAnArchive` |
| valid empty image with FullSize 40 (root header does not fit) | `notAnArchive` |
| valid empty image with FullSize 64 (root chain points beyond declared end) | `ERROR_FILE_CORRUPT` (worker status failed) |
| valid empty image with hardlink target 0xfffffff0 | `ERROR_FILE_CORRUPT` (worker status failed) |

Valid `sample.romfs` and valid `sample-empty.romfs` remain accepted; the empty
image yields 0 items/0 files.

### ZFS notes (important)

The port overlay patch makes the handler work on current OpenZFS metadata:

- LZ4 metadata compression id 15, including the 4-byte big-endian compressed
  length prefix and 4 KiB/16 KiB/128 KiB decompression.
- Embedded block pointers (payload words 0..5, 7..9, 11..15; inline LZ4 or
  stored data), used by small ZAP blocks such as SA_ATTRS.
- Zapified dataset dnodes: data type 0xC4 (DMU_OTN_ZAP_METADATA) with bonus
  type 16 (DSL_DATASET).
- Traversal/compression-unavailable flags accept LZ4 instead of only OFF.

With the clean build: zfs_dir.img extracts adir/ (empty dir) and file.txt
(hello zfs xattrs). Other OpenZFS reference pools tested, not counted as
verified: bptree_obj-zol-0.6.2 (LZJB metadata) and zol-0.7.0-rc1-be-ziltest
(big-endian) return notAnArchive; zol-znode-removed-xattr opens one item;
zevo-1.1.1 opens with zero items; zol-0.6.1 is raidz and is skipped by the
handler. These are recorded as limitations, not hidden. This is not a claim
that all ZFS pools are supported.

### Malformed and path-traversal results

- 35 malformed cases + global empty/random inputs: no worker crash and no file
  escaped the stage for the 15 verified fixtures; expected failures failed.
  ROMFS truncation/declared-size/root/hardlink cases are now included as
  failures (see table above).
- asar and .NET bundle entries named ../escape.txt (and an absolute path) are
  rejected by the safefs approved-map guard before any write.
- SafeTensors/GGUF tensor names ../escape are sanitised to literal
  tensors/..%2Fescape inside the stage; no path escapes (SafeTensors is in
  verify_formats.py; GGUF was checked with a manual probe).
- Truncated exFAT below 1 MiB and malformed headers for all other formats are
  rejected by inspect/extract.

## Overlay patches (upstream sources are never modified)

All seven patches are hashed in `modules.codecs.overlayPatches` and
summarized in `native/manifest/NOTICE.md`:

- `overlay/NanaZip.Codecs.patch`: SxS registration stays compiled out under
  `NANAZIP_CODECS_PORTABLE_EXCLUDE_WINDOWS_ONLY`; WOF and Windows Storage
  Spaces are compiled out unless
  `NANAZIP_CODECS_PORTABLE_INCLUDE_UNVERIFIED` is defined for a private
  experimental build. The other 15 verified archivers and 30 hashers keep
  upstream order and IDs.
- `Ufs/WebAssembly/ElectronAsar`: call
  `ExtractCallback->SetOperationResult(Success)` before `continue` when
  GetStream returns no OutputStream, so the engine's ApprovedExtractCallback
  pairs BeginItem/EndItem for directories. Without this, ROMFS/UFS fail with
  "item N started while item M is still open".
- `Romfs`: the directory callback fix plus strict bounds checks described
  above.
- `Pri`: all 12 on-disk UTF-16 widths use `sizeof(std::uint16_t)` instead of
  `sizeof(wchar_t)`, because POSIX wchar_t is 4 bytes while PRI stores 2-byte
  UTF-16; in-memory `std::wstring` conversions stay correct.
- `Zfs`: the LZ4/embedded/zapified changes described above, plus `<lz4.h>`.
- `src/module_props_posix.cpp`: exports GetModuleProp with interface type 0
  (IUnknown VirtDestructor=No) and version 0x00070000. This is an ABI
  requirement, not cosmetic.

## Manifest

The production `engine-build.json` beside the private worker contains
`modules.codecs` with:

- artifact sha256/bytes, sourceTreeSha256 for NanaZip.Codecs;
- supportSources (MyWindows.cpp, SHA/Opt/CpuArch, Mile.Mobility fixed integer/
  memory access, Mile.Json) with root-relative sha256;
- portSources (all include/src/scripts/tests/third_party/mile-json files and
  overlay/NanaZip.Codecs.cpp), testScripts (test-codecs-port.sh) and
  overlayPatches sha256;
- thirdParty component/license list, license path and formatReferences;
- k7BaseHash: real POSIX backend description, algorithms, source sha256,
  verified vector counts and report sha256;
- hasherProviders: rawProviderCount 47, uniqueAlgorithmNameCount 47,
  coreProviderCount 17, codecsProviderCount 30, empty duplicate tables and
  the 47 provider rows;
- registration: formatsFinalTarget 18, formatsEnabled 15, formatsNotYet 3
  with reasons; hashersEnabled 30; enabled list of 15; matrix note;
- formatVerification: 17 fixture entries, 15 handler families, 35 malformed,
  4 traversal, 0 errors, report sha256;
- flags: `notBuilt` no longer lists NanaZip.Codecs; codecs production gate
  metadata records WOF/Storage Spaces compiled out and SxS always excluded;
- `modules.zsCodecs.lizardFseHuf`: the 5 compiled Lizard/entropy FSE/HUF
  files with path/sha256, per-file Yann Collet/Facebook copyrights, selected
  BSD-3-Clause (not GPLv2), the 3 remaining BSD-2 Lizard files, and the note
  that the Lizard subtree has no LICENSE/COPYING (BSD-3 conditions come from
  Zstandard v1.6.0 LICENSE, not a Lizard-vendored LICENSE);
- artifacts and capabilities 82 formats / 36 codecs / 47 hashers;
- multiModuleArtifacts for codecs/core/zsCodecs and multiModuleHash
  (sha256 of canonical JSON of artifactSha256+sourceTreeSha256 for the three
  modules).

Verified with `native/codecs-port/tests/verify_manifest.py` (production caps
82/36/47 and optional experimental caps 84/36/47): errors 0; production
multiModuleHash
`5b493b7e000543a9a686732989ff4df9ee9297789d47ff504c94813b2b372888`.
The experimental 84-format build is checked only as a gate test and is never
recorded as the production manifest.

## One-command verification

`native/scripts/test-codecs-port.sh` builds the private production engine,
checks capabilities (82/36/47, gated formats absent), runs the hasher and format
harnesses, builds the experimental gate variant and checks 84/36/47, writes the
manifest with report hashes, runs the worker manifest verification and the
manifest verifier, and runs the host 15-name tests. It never writes the shared
build tree, resources or UserData.

    WORK=tmp/extra-read-formats-hashers sh native/scripts/test-codecs-port.sh

Inputs default to that private work area (prepared source, fixtures, venv,
codecs-probe, rhash_oracle); override with `MYGOZIP_CODECS_WORK`,
`MYGOZIP_NATIVE_PREP`, `MYGOZIP_CODECS_FIXTURES`,
`MYGOZIP_CODECS_PYTHON`, `MYGOZIP_CODECS_PROBE`,
`MYGOZIP_CODECS_RHASH_ORACLE`, `MYGOZIP_CODECS_ENGINE`. Set
`MYGOZIP_CODECS_TEST_EXPERIMENTAL=0` to skip the extra experimental build.

## Host open / canonical metadata / PlanTest

`native/codecs-port/tests/hostcodes/codecs_host_test.go` uses the real host
`enginehost.OpenEngine` + `Capabilities` + `Inspect` +
`Plan(OperationTest)` + `Run(OperationTest)` path for all 15 enabled runtime
names and their real fixtures. It requires:

- `archive.FormatForRuntimeName` to map all 15 names to canonical IDs
  (asar, dotnet, gguf, le, ne, pri, romfs, safetensors, ufs, wasm, registry,
  zfs, zealfs, exfat, littlefs);
- live host capabilities to contain 82 formats and 47 hashers, with each of
  the 15 formats readable and not writable;
- host Inspect format and Plan(Test) format to match the canonical ID;
- host Run(Test) to complete without failures.

Task-118 landed the 7 friendly aliases in `internal/archive` at commit
`8b314d8`. On a clean `git archive 8b314d8` tree plus this task's 5 modified
tracked files, `native/scripts/test-codecs-port.sh`, and `native/codecs-port/`
(no `native/licenses` copied; clean repo does not have it), the full script
reaches the host step and passes all 15 names (host capabilities 82 formats;
each canonical metadata/Inspect/Plan(Test)/Run(Test) assertion passed). Evidence
is under `tmp/extra-read-formats-hashers/testready/` (clean source base
`8b314d8284613364b6b21fd4d7e86ba0a0fc17e4`, parent
`44e54c86ff434776771a081703e6526096d21afc`). Before that
commit, the unmodified host reported 75 formats instead of 82 and the test
failed as expected; a private-`go test -overlay` **preview** using
`tmp/extra-read-formats-hashers/alias-patch/catalog.go` had already passed
15/15, recorded as preview only in
`tmp/extra-read-formats-hashers/host-preview.log` (sha256
`49f9dde2985a64e179fdc29e35854bf6ef9f4f90528631192ef2fd6dd7ab6923`). Task-119
is the independent host verification, not this task's claim. No
`CodecsHostOpen` symbol exists in the tree; the host open surface is
`enginehost.OpenEngine` + `Inspect`.

## Known limitations / pending

- WOF and Windows Storage Spaces remain fixture-unverified and are not
  registered in production; SxS is excluded on POSIX. Final target 18.
- ZFS other OpenZFS pools (LZJB/big-endian/raidz) are not verified; only
  zfs_dir.img passes. ROMFS now rejects the tested truncated/bad-root/bad-link
  images, but this is not a full formal proof for every malformed image.
- x86_64 is compile-only; runtime verification was on macOS arm64.
- HMAC in K7BaseHash is not implemented (no caller).
- MD2/MD4/MD5 are legacy integrity checksums, not password crypto.
- Host full extraction is not claimed: the current host extraction path has
  its own limits; worker-approved extraction of real bytes is the core
  evidence for the 15 formats.

### ZS Lizard/FSE-HUF attribution

The ZS module's `NanaZip.ZS.Codecs/Lizard` sources are not uniformly
BSD-2-Clause. The lead/115 review split them as follows, and
`native/manifest/NOTICE.md` plus `modules.zsCodecs.lizardFseHuf` record the
same facts:

- `Lizard/lizard_compress.c`, `lizard_decompress.c`, `lizard_frame.c`:
  BSD-2-Clause, Copyright (C) 2011-2016 Yann Collet / (C) 2016-2017
  Przemyslaw Skibinski.
- `Lizard/entropy/lizard_entropy_common.c`, `lizard_fse_compress.c`,
  `lizard_fse_decompress.c`, `lizard_huf_compress.c`,
  `lizard_huf_decompress.c`: Yann Collet/Facebook FSE/HUF code,
  Copyright (c) 2016-2020 (first file) or 2013-2020 (other four), dual-licensed
  BSD-3-Clause or GPLv2. This distribution selects **BSD-3-Clause** and does
  not select GPLv2. Because the NanaZip b419 Lizard subtree has no
  LICENSE/COPYING, the BSD-3-Clause conditions are retained from Zstandard
  v1.6.0 LICENSE (1549 B, sha256
  `7055266497633c9025b777c78eb7235af13922117480ed5c674677adc381c9d8`); that
  file is not claimed as a Lizard-vendored LICENSE, and its Meta copyright is
  not substituted for the FSE/HUF copyrights. The vendored Lizard subset
  reports version 2.2.0 in `Lizard/lizard_compress.h`.

Task-115 is preparing the distribution license bundle with the five headers
verbatim as `native/licenses/texts/Lizard-FSE-HUF-NOTICE.txt` and
`native/licenses/texts/Zstandard-v1.6.0-LICENSE.txt` (plus
`native/licenses/texts/Lizard-2.2.0-NOTICE.txt` for the BSD-2 Lizard
sources). The task-100 build/test does not read or verify those task-115
bundle files; its `licenses/` output contains only `NanaZip-License.md`,
`Mile.Mobility-License.md` and `NOTICE.md`. Full distribution license
compliance for the additional bundle texts remains with task-115/root; this
task does not claim the three-file native output is the complete compliance
set. No ZS algorithm/source code
changed for this metadata-only correction.

## Licensing

Upstream NanaZip License.md applies (MIT for NanaZip, 7-Zip License for SevenZip
folders, third-party licenses per upstream). Compiled Codecs third-party code:
BLAKE3 (CC0-1.0 OR Apache-2.0), FreeBSD UFS headers (BSD-3-Clause), GmSSL SM3
(Apache-2.0), LZ4 (BSD-2-Clause), Mile.Json 1.0.1057 (MIT; nlohmann/json MIT),
Mile.Mobility (MIT), Mile.Windows.Helpers portable subset 1.0.1485 (MIT), RHash
(per-file permissive notices; upstream COPYING 0BSD; revision not pinned),
xxHash (BSD-2-Clause), Zstandard (BSD-3-Clause OR GPLv2; BSD-3 selected).
For the ZS module, the 5 compiled Lizard/entropy FSE/HUF files are Yann
Collet/Facebook BSD-3-Clause OR GPLv2 (BSD-3-Clause selected) while the other 3
Lizard sources stay BSD-2-Clause; see the ZS Lizard/FSE-HUF attribution above.
littlefs and zfsondisk are format references only; no littlefs/zfsondisk
library code is linked. `native/manifest/NOTICE.md` records the components,
the overlay-patch traceability and the Go worker modules (x/sys v0.50.0,
x/text v0.43.0, BSD-3-Clause). Files in this directory that are new port code
are MIT.

Note: the clean `8b314d8` + task-100 overlay build and tests do not read or
stat `native/licenses/texts/**` (task-115 owned); the clean tree has no
`native/licenses` and still exits 0, with `licenses/` containing only the three
files above. The manifest records `generatedSource=task-115/native/licenses/texts`
and `bundleStatus` marking those texts as not read or verified by task-100; full
distribution license compliance for them remains task-115/root work.
