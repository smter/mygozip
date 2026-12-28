# Third-party notices for the native engine

The native engine is built from the pinned sources below by
`native/scripts/build-macos.sh`; the build copies the license texts and this
notice into `<output>/licenses/` and records their SHA-256, the artifact
hashes and the source/overlay hashes in `engine-build.json`.

- **NanaZip** stable tag `7.0.1935.0`, tag commit
  `b41904d1c7d5ea8401af91b107f8f6c9411d3df5`
  (<https://github.com/M2Team/NanaZip>). Its `License.md` is authoritative:
  NanaZip's own source is MIT, code under the `SevenZip` folders and
  `NanaZip.Core/Extensions/ZSCodecs` is under the 7-Zip License, third-party
  libraries keep their own licenses, and the NanaZip logo/icon is CC BY-ND 4.0
  (not used by this worker). The build does not ship the logo or icons.
- **Mile.Mobility** commit `e4f1c2eb60e902bfe5c8a4f0cbf492656018d3ce`
  (<https://github.com/ProjectMile/Mile.Mobility>), MIT; only the
  `Mile.Mobility.Portable.Types.h` header family is used for the policy shim.
  The Codecs module additionally compiles the Mile.Mobility fixed-integer and
  memory-access C sources from that tree.
- **NanaZip.Core.so** includes Zstandard, LZ4 and xxHash sources from the
  NanaZip tree. Upstream `License.md` lists these projects by URL but does not
  reproduce their full license texts; their own license texts must be retained
  when redistributing this binary.
- **NanaZip.ZS.Codecs.so** is built from the stable tag's
  `NanaZip.ZS.Codecs` tree plus the POSIX support sources and LZ4/xxHash/
  Zstandard histogram objects listed below. It is the same codec module that
  upstream Windows ships as `NanaZip.ZS.Codecs.dll`; no upstream source is
  modified for macOS. The module adds these built-in codecs and native
  read/write handlers:
  - Brotli (`NanaZip.ZS.Codecs/Brotli`, MIT) and the Brotli handler/encoder/
    decoder;
  - Kanzi (`NanaZip.ZS.Codecs/Kanzi`, Apache-2.0) as a 7z codec only;
  - Lizard (`NanaZip.ZS.Codecs/Lizard`, BSD-2-Clause) and its handler. The
    three Lizard-specific compiled files (`lizard_compress.c`,
    `lizard_decompress.c`, `lizard_frame.c`) retain their original Yann
    Collet/Przemyslaw Skibinski copyrights and BSD-2-Clause terms. The five
    compiled entropy files under `Lizard/entropy/` are Yann Collet/Facebook
    FSE/HUF code under BSD-3-Clause or GPLv2; this distribution selects
    BSD-3-Clause and does not select GPLv2. See the FSE/HUF attribution table
    below;
  - LZ5 (`NanaZip.ZS.Codecs/LZ5`, BSD-2-Clause) and its handler;
  - LZ4 and xxHash (`NanaZip.Codecs/LZ4`, `NanaZip.Codecs/xxHash`,
    BSD-2-Clause) linked into the module;
  - Zstandard histogram (`NanaZip.Codecs/Zstandard/compress/hist.c`, BSD-3-
    Clause or GPLv2) linked into the module;
  - 7-Zip handlers, codecs and crypto filters under
    `NanaZip.ZS.Codecs/SevenZip` (7-Zip License, including LGPL 2.1+ and
    unRAR restriction files), including the AES/XChaCha/Ascon filter code
    compiled into the module.

### ZS Lizard/FSE-HUF attribution (BSD-2-Clause + BSD-3-Clause subset)

`NanaZip.ZS.Codecs/Lizard` is not uniformly BSD-2-Clause. Only the following
five compiled files are the FSE/HUF entropy subset. Each carries the Yann
Collet/Facebook copyright shown below and is dual-licensed BSD-3-Clause or
GPLv2; this distribution selects **BSD-3-Clause** and does not select GPLv2.

- `NanaZip.ZS.Codecs/Lizard/entropy/lizard_entropy_common.c` — Copyright
  (c) 2016-2020, Yann Collet, Facebook, Inc.; sha256
  `f5e53899a78ba43c60a22699dca5c6bd2e862f67c7a1697381bd4bdbe832c9fc`
- `NanaZip.ZS.Codecs/Lizard/entropy/lizard_fse_compress.c` — Copyright
  (c) 2013-2020, Yann Collet, Facebook, Inc.; sha256
  `b1c4ddb2cdfc9d47f3e4f6dd6d78f0396744c5ea5c481fe03dce897addbea921`
- `NanaZip.ZS.Codecs/Lizard/entropy/lizard_fse_decompress.c` — Copyright
  (c) 2013-2020, Yann Collet, Facebook, Inc.; sha256
  `390ec6e9bb112a0efe76ded94961c0d9a1a2c0132b426e3297a2a89094b23880`
- `NanaZip.ZS.Codecs/Lizard/entropy/lizard_huf_compress.c` — Copyright
  (c) 2013-2020, Yann Collet, Facebook, Inc.; sha256
  `629d544b38c944db49d772f22eb271e8f93c175b700992a4016344e2a953e89a`
- `NanaZip.ZS.Codecs/Lizard/entropy/lizard_huf_decompress.c` — Copyright
  (c) 2013-2020, Yann Collet, Facebook, Inc.; sha256
  `b40eaca47caacceb1deb979c877bd11b228ae7928a43d1f77e8ca22a135b2541`

The remaining three compiled Lizard sources
(`NanaZip.ZS.Codecs/Lizard/lizard_compress.c`,
`lizard_decompress.c`, `lizard_frame.c`) remain BSD-2-Clause with Copyright
(C) 2011-2016 Yann Collet and Copyright (C) 2016-2017 Przemyslaw Skibinski; the
Lizard handler itself is NanaZip MIT code; the vendored Lizard subset reports
version 2.2.0 in `Lizard/lizard_compress.h`. The five FSE/HUF headers say the
BSD-style license and GPLv2 are found in the LICENSE and COPYING files, but the
NanaZip b419 Lizard subtree contains neither file. The BSD-3-Clause conditions
retained for this subset are therefore the BSD-3-Clause text from the
Zstandard v1.6.0 LICENSE (1549 bytes; sha256
`7055266497633c9025b777c78eb7235af13922117480ed5c674677adc381c9d8`); it is
not claimed to be a Lizard-vendored LICENSE, and the Meta copyright in that
Zstandard LICENSE is not substituted for the Yann Collet/Facebook copyrights
above. Task-115 is preparing the distribution license bundle with these five
headers verbatim as `native/licenses/texts/Lizard-FSE-HUF-NOTICE.txt` alongside
`native/licenses/texts/Zstandard-v1.6.0-LICENSE.txt` (and
`native/licenses/texts/Lizard-2.2.0-NOTICE.txt` for the BSD-2 Lizard
sources). The task-100 build/test does not read or verify those task-115
bundle files; its `licenses/` output contains only
`NanaZip-License.md`, `Mile.Mobility-License.md` and this `NOTICE.md`.
Full distribution license compliance for the additional bundle texts remains
with task-115/root; this notice does not claim those three files are the
complete distribution compliance set. The same five paths and SHA-256 values
are recorded in `engine-build.json` under `modules.zsCodecs.lizardFseHuf`.

## NanaZip.Codecs.so (portable read-only formats and hashers)

`NanaZip.Codecs.so` is built from the stable tag's `NanaZip.Codecs` tree plus
the POSIX port under `native/codecs-port/` (headers, helper shims, K7BaseHash
backend, module registration overlay, build script and tests) and the pinned
Mile.Json 1.0.1057 source copied to `native/codecs-port/third_party/mile-json/`.
It is loaded at runtime beside `NanaZip.Core.so` and
`NanaZip.ZS.Codecs.so`; it is not a replacement for either module.

The production registration enables **15 of the 18** upstream read-only
formats. Windows Overlay Filter and Windows Storage Spaces remain in the
upstream source but are compiled out of the production registration because
they have no portable fixture evidence; they are only enabled in private
experimental builds via `MYGOZIP_CODECS_INCLUDE_UNVERIFIED=1`. Windows
Side-by-Side (SxS) is not registered on POSIX because it needs the Windows
`compressapi` LZMS and `msdelta` APIs. The final target remains 18 formats;
the enabled/not-yet matrix and reasons are recorded in
`engine-build.json` under `modules.codecs.registration`. No native write
format is faked.

Compiled third-party code in this module:

- **BLAKE3** (vendored under `NanaZip.Codecs/BLAKE3`): CC0-1.0 OR
  Apache-2.0; the vendored headers must be retained.
- **FreeBSD UFS headers** (`NanaZip.Codecs/FreeBSD`, used by the UFS
  handler): BSD-3-Clause.
- **GmSSL SM3** (`NanaZip.Codecs/GmSSL`): Apache-2.0.
- **LZ4** (`NanaZip.Codecs/LZ4`): BSD-2-Clause.
- **Mile.Json 1.0.1057** (NuGet copy under `third_party/mile-json`): MIT;
  includes **nlohmann/json** (MIT) in `json.hpp`.
- **Mile.Mobility** (commit above): MIT.
- **Mile.Windows.Helpers 1.0.1485 portable subset** (derived header
  `native/codecs-port/include/Mile.Helpers.CppBase.h`): MIT.
- **RHash** (vendored under `NanaZip.Codecs/RHash`): per-file permissive
  notices (MIT/ISC-style, Copyright Aleksey Kravchenko and contributors;
  BLAKE2b Copyright Samuel Neves). Upstream RHash's `COPYING` is 0BSD; the
  vendored file headers are retained as-is and the upstream RHash revision is
  not pinned by NanaZip.
- **xxHash** (`NanaZip.Codecs/xxHash`): BSD-2-Clause.
- **Zstandard** (`NanaZip.Codecs/Zstandard`): BSD-3-Clause OR GPLv2; this
  build selects BSD-3-Clause.

`littlefs` and `zfsondisk` are format references only: the compiled
littlefs/ZFS handler and specification files are NanaZip MIT code in the
`NanaZip.Codecs` tree; no littlefs or zfsondisk library code is linked.

The Codecs POSIX overlay patches are tracked under
`native/codecs-port/overlay/` and their SHA-256 values are recorded in
`modules.codecs.overlayPatches`:

- `overlay/NanaZip.Codecs.patch`: production registration overlay (SxS
  compiled out; WOF and Storage Spaces gated behind the experimental flag).
- `overlay/patches/Ufs.patch`, `WebAssembly.patch`, `ElectronAsar.patch`:
  `GetModuleProp` ABI fix and directory `SetOperationResult` pairing.
- `overlay/patches/Romfs.patch`: directory `SetOperationResult` pairing plus
  strict ROMFS bounds checks (declared FullSize, root inode, names, next
  inodes, hardlink target and file payload must stay inside the image; valid
  empty images remain accepted and truncated images fail to open).
- `overlay/patches/Pri.patch`: 16-bit on-disk UTF-16 widths.
- `overlay/patches/Zfs.patch`: LZ4 metadata, embedded block pointers and
  zapified datasets.

## Worker Go modules and notices

- **Go** standard library and toolchain in the worker binary use the Go
  distribution license.
- The worker's `go.mod` also uses **`golang.org/x/sys` v0.50.0** and
  **`golang.org/x/text` v0.43.0** (BSD-3-Clause); they are statically linked
  into `engine-worker`. The full dependency/license inventory is tracked by
  the distribution BOM under `docs/legal/`.

The project's own code under `native/` (worker, C ABI additions, build
scripts, patches and the `native/codecs-port` POSIX port) is intended to be
released under MIT, consistent with the lead's engineering default for new
MyGoZip code; that release decision and the full distribution BOM are tracked
outside this unit.
