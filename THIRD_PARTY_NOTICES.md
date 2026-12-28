# MyGoZip Third-Party Notices

MyGoZip is distributed with components under several licenses. The root `LICENSE` (MIT, Copyright (c) 2026 MyGoZip contributors) covers only original MyGoZip code. NanaZip, 7-Zip, Go, Mile and other third-party or upstream components retain their own licenses, copyright notices and conditions; this file does not relicense them and the repository is not a "whole project MIT" release. This file is an engineering notice, not a legal opinion or a compliance certification.

License texts are provided in `native/licenses/texts/` in the source tree and in `licenses/` in the packaged runtime. `licenses/manifest.json` maps components, texts, source files and SHA-256 hashes; `license-bundle.json` is the generated package manifest. `SOURCE_INSTRUCTIONS.md` (source: `docs/legal/rebuilding.md`) gives the current build/rebuild and replacement steps and the planned corresponding-source archive contents. Paths beginning with `native/` refer to the corresponding source archive.

Notice collection rules: copyright lines and license headers were taken from the actual compiled source files of the pinned NanaZip 7.0.1935.0 tree (commit `b41904d1c7d5ea8401af91b107f8f6c9411d3df5`) and from the actual Go module cache, GOROOT, NuGet package contents and generated helper sources. Where a vendored tree carried no separate license file, the text is a version-matched authoritative upstream text and that limitation is stated; no unverified upstream master/dev text is presented as a vendored file, and no version is guessed.

## Runtime artifacts covered

| Runtime artifact | Components (see sections below) |
| --- | --- |
| `Contents/MacOS/MyGoZip` | MyGoZip, Go, github.com/egoist/mygo, purego, go-text/typesetting, golang.org/x/sys, golang.org/x/text |
| `Contents/Resources/bin/engine-worker` | MyGoZip, Go, golang.org/x/sys, golang.org/x/text, 7-Zip (static front end), Mile.Mobility (headers) |
| `Contents/Resources/bin/NanaZip.Core.so` | MyGoZip (shim), 7-Zip, unRAR-derived RAR decoders, LZFSE, LZ4, xxHash, Zstandard, Mile.Mobility (headers) |
| `Contents/Resources/bin/NanaZip.ZS.Codecs.so` | 7-Zip, Brotli, Kanzi, Lizard, LZ5, LZ4, xxHash, Zstandard (histogram) |
| `Contents/Resources/bin/NanaZip.Codecs.so` | MyGoZip (POSIX port/overlay), NanaZip, 7-Zip (support objects), BLAKE3, FreeBSD UFS headers, GmSSL, LZ4, xxHash, Zstandard, RHash, Mile.Json, nlohmann/json, Mile.Windows.Helpers/Mile helper copies, Mile.Mobility |

`engine-probe`, `libNanaZipEngine.a`, the NanaZip.Universal console front end, Windows artifacts, test oracles and JS/web scaffold are not part of this runtime and are not covered as shipped artifacts. If any of them is redistributed later, the same 7-Zip License and third-party terms apply.

## Own code and upstream engine

### MyGoZip

Original MyGoZip code (Go app and worker, native C ABI, POSIX shims, `native/codecs-port` port and overlay code, build scripts and patch tooling) is licensed under the MIT License in the root `LICENSE`: Copyright (c) 2026 MyGoZip contributors. MyGoZip does not relicense the upstream or third-party files it modifies or compiles; changes to files in the NanaZip tree remain under the original file's license.

### NanaZip

NanaZip own source is MIT: Copyright (c) M2-Team and Contributors. All rights reserved. The authoritative upstream `License.md` is reproduced as `licenses/NanaZip-License.md` (NanaZip 7.0.1935.0, commit `b41904d1c7d5ea8401af91b107f8f6c9411d3df5`). It states that the NanaZip logo and file-association icon are CC BY-ND 4.0; MyGoZip does not ship those assets or the NanaZip name/logo. The `NanaZip.Codecs` handler code is NanaZip own code; the `NanaZip.Core/SevenZip`, `NanaZip.Core/Extensions/ZSCodecs`, `NanaZip.Universal/SevenZip` and `NanaZip.ZS.Codecs/SevenZip` code is under the 7-Zip License.

### 7-Zip

Code under the NanaZip `SevenZip` folders is under the 7-Zip License: 7-Zip Copyright (C) 1999-2021 Igor Pavlov; the main license is GNU LGPL 2.1 or later; some code carries the unRAR license restriction; the LZFSE decoder code is BSD 3-clause. The 7-Zip License notice is embedded in `licenses/NanaZip-License.md` (lines 70-170 in the pinned file) and the full GNU LGPL 2.1 text is in `licenses/LGPL-2.1.txt`. Binary redistribution must reproduce the related license information from `License.md`; it is reproduced here and in the bundle.

The 7-Zip code is compiled as: 68 `SevenZip` source files statically linked into `engine-worker` (66 files from `NanaZip.Universal.Console.vcxproj` after excluding 4 Windows-only and 11 Console UI files, plus `MyWindows.cpp` and `Synchronization.cpp`), 270 `SevenZip` files plus 5 `Extensions/ZSCodecs` files in `NanaZip.Core.so`, 78 `SevenZip` files in `NanaZip.ZS.Codecs.so`, and 8 support files (`MyWindows.cpp`, `Sha1*.c`, `Sha256*.c`, `Sha512*.c`, `CpuArch.c`) in `NanaZip.Codecs.so`.

The ZS module adds 5 compression codecs (`BROTLI`, `KANZI`, `LIZARD`, `LZ4`, `LZ5`) and 5 crypto filters (`AES+XChaCha20-Poly1305`, `AES+XChaCha20+Ascon`, `XChaCha20+AES+AEGIS`, `XChaCha20-Poly1305`, `XChaCha20`). The crypto filters are 7-Zip code under the 7-Zip License; the compression codecs carry the third-party notices below.

### unRAR

`NanaZip.Core.so` contains the RAR1/RAR2/RAR3/RAR5 decoders, RAR handlers and RAR crypto derived from unRAR. All copyrights to original unRAR code are owned by Alexander Roshal. The 7-Zip License states:

> The decompression engine for RAR archives was developed using source code of unRAR program. All copyrights to original unRAR code are owned by Alexander Roshal. The license for original unRAR code has the following restriction: The unRAR sources cannot be used to re-create the RAR compression algorithm, which is proprietary. Distribution of modified unRAR sources in separate form or as a part of other software is permitted, provided that it is clearly stated in the documentation and source comments that the code may not be used to develop a RAR (WinRAR) compatible archiver.

This document and the source comments in `Rar1Decoder.cpp` / `Rar5Decoder.cpp` (NanaZip tree) state that restriction. MyGoZip exposes RAR read/extract only and does not create RAR archives. RAR code is not compiled into `engine-worker` or `NanaZip.ZS.Codecs.so`.

### LZFSE

The LZFSE decoder in `NanaZip.Core.so` (`LzfseDecoder.cpp`) is BSD 3-clause: Copyright (c) 2015-2016, Apple Inc. All rights reserved. The BSD 3-clause text is embedded in `licenses/NanaZip-License.md` (lines 113-149 in the pinned file).

## Go runtime and modules

### Go

The Go runtime and standard library (go1.27.3) are statically linked into `MyGoZip` and `engine-worker`: Copyright 2009 The Go Authors, BSD-3-Clause plus the Go patent grant. Texts: `licenses/Go-1.27.3-LICENSE.txt` and `licenses/Go-1.27.3-PATENTS.txt`, copied from the local GOROOT of the toolchain used for the build.

### github.com/egoist/mygo

`github.com/egoist/mygo` v1.0.0-beta.17, MIT, Copyright (c) 2026 MyGo contributors. Linked into `MyGoZip`. Text: `licenses/mygo-v1.0.0-beta.17-LICENSE.txt`.

### purego

`github.com/ebitengine/purego` v0.11.1, Apache-2.0. Linked into `MyGoZip`. The module contains a LICENSE file and no NOTICE file; its LICENSE has no copyright line, so attribution is the module path and version. Text: `licenses/purego-v0.11.1-LICENSE.txt`; the canonical Apache-2.0 text is also `licenses/Apache-2.0.txt`.

### go-text/typesetting

`github.com/go-text/typesetting` v0.3.5, Unlicense OR BSD-3-Clause, Copyright 2021 The go-text authors. Linked into `MyGoZip`; no font files are bundled (OS fonts only). Both license options are reproduced in `licenses/go-text-typesetting-v0.3.5-LICENSE.txt`.

### golang.org/x/sys and golang.org/x/text

`golang.org/x/sys` v0.50.0 and `golang.org/x/text` v0.43.0, BSD-3-Clause plus the Go patent grant: Copyright 2009 The Go Authors. Linked into `MyGoZip` and `engine-worker`. Texts: `licenses/x-sys-v0.50.0-LICENSE.txt`, `licenses/x-sys-v0.50.0-PATENTS.txt`, `licenses/x-text-v0.43.0-LICENSE.txt`, `licenses/x-text-v0.43.0-PATENTS.txt`.

## Mile components

### Mile.Mobility

Mile.Mobility commit `e4f1c2eb60e902bfe5c8a4f0cbf492656018d3ce`, MIT: Copyright (c) Kenji Mouri. All rights reserved. Headers are used by the project shim and Core; the fixed-integer and memory-access C sources are compiled into `NanaZip.Codecs.so`. Text: `licenses/Mile.Mobility-License.md`.

### Mile.Json

Mile.Json 1.0.1057, MIT: Copyright (c) Kenji Mouri. All rights reserved. Source is copied under `native/codecs-port/third_party/mile-json/` and compiled into `NanaZip.Codecs.so`. NuGet package version is pinned and the nupkg SHA-256 is recorded, but the nuspec carries no git commit; the NuGet signature was not verified. Text: `licenses/Mile.Json-1.0.1057-License.md`.

### nlohmann/json

nlohmann/json 3.12.0 embedded in Mile.Json, MIT: Copyright (c) 2013-2025 Niels Lohmann. Version is pinned by the macros in the embedded `json.hpp`; the file carries an SPDX MIT header. The full MIT text is the version-matched upstream v3.12.0 `LICENSE.MIT`: `licenses/nlohmann-json-v3.12.0-LICENSE.MIT.txt`.

### Mile.Windows.Helpers and Mile helper copies

Mile.Windows.Helpers 1.0.1485 portable subset, MIT: Copyright (c) Kenji Mouri. All rights reserved. The repository carries the derived header `native/codecs-port/include/Mile.Helpers.CppBase.h` and POSIX port code, plus NanaZip copies of `Mile.Helpers.Portable.Base.Unstaged.{h,cpp}` (their headers state `LICENSE: The MIT License`, maintainer MouriNaruto). License text from the NuGet 1.0.1485 package: `licenses/Mile.Windows.Helpers-1.0.1485-License.md`; extracted headers: `licenses/Mile-Helpers-Portable-NOTICE.txt`.

## Third-party code compiled inside the NanaZip modules

### LZ4

LZ4 (3 files: `lz4.c`, `lz4frame.c`, `lz4hc.c`), BSD-2-Clause: Copyright (c) Yann Collet. All rights reserved. Compiled into `NanaZip.Core.so`, `NanaZip.ZS.Codecs.so` and `NanaZip.Codecs.so`. The vendored file headers contain the full BSD-2 text: `licenses/LZ4-NOTICE.txt`. No independent version is pinned; the source is the NanaZip 7.0.1935.0 tree. Upstream notes that LZ4 library code is BSD-2 while `programs/` is GPL-2.0; only library files are compiled.

### xxHash

xxHash (`xxhash.c`), BSD-2-Clause: Copyright (C) 2012-2023 Yann Collet. Compiled into `NanaZip.Core.so`, `NanaZip.ZS.Codecs.so` and `NanaZip.Codecs.so`. Full BSD-2 text from the vendored header: `licenses/xxHash-NOTICE.txt`. No independent version is pinned; the source is the NanaZip tree.

### Zstandard

Zstandard 1.6.0 (version from `NanaZip.Codecs/Zstandard/zstd.h`), BSD-3-Clause selected. Compiled into `NanaZip.Core.so` (32 files), `NanaZip.Codecs.so` (32 files) and `NanaZip.ZS.Codecs.so` (`compress/hist.c`). Copyright notices preserved from the compiled files include: Copyright (C) 2013-2015, Yann Collet; Copyright (C) 2013-2016, Yann Collet; Copyright (C) 2014-2015, Yann Collet; Copyright (C) 2014-2016, Yann Collet; Copyright (C) 2015, Yann Collet; Copyright (C) 2015-2016, Yann Collet; Copyright (C) 2016, Yann Collet; Copyright (c) 2016 Tino Reichardt; Copyright (c) Meta Platforms, Inc. and affiliates.; Copyright (c) Yann Collet, Meta Platforms, Inc. and affiliates. The vendored tree has no Zstandard LICENSE or COPYING file; the BSD-3 conditions are the version-matched upstream v1.6.0 `LICENSE`: `licenses/Zstandard-v1.6.0-LICENSE.txt`. The source headers state a dual BSD-style/GPLv2 choice; this distribution selects BSD-3-Clause and does not rely on the GPLv2 option (upstream COPYING not included). Full collected copyright list: `licenses/Zstandard-1.6.0-NOTICE.txt`.

### Brotli

Brotli 1.2.1 (version from `NanaZip.ZS.Codecs/Brotli/common/version.h`), MIT. 35 compiled sources in `NanaZip.ZS.Codecs.so`. Compiled file headers carry: Copyright 2010 Google Inc. All Rights Reserved.; Copyright 2013 Google Inc. All Rights Reserved.; Copyright 2014 Google Inc. All Rights Reserved.; Copyright 2015 Google Inc. All Rights Reserved.; Copyright 2016 Google Inc. All Rights Reserved.; Copyright 2017 Google Inc. All Rights Reserved.; Copyright 2025 Google Inc. All Rights Reserved.; and `Distributed under MIT license.` / `See file LICENSE ...`. The prepared tree contains no Brotli LICENSE file; the MIT text is the version-matched upstream google/brotli v1.2.1 `LICENSE`: `licenses/Brotli-v1.2.1-LICENSE.txt`, which also carries Copyright (c) 2009, 2010, 2013-2016 by the Brotli Authors. Collected list: `licenses/Brotli-1.2.1-NOTICE.txt`.

### Kanzi

Kanzi, Apache-2.0: Copyright 2011-2026 Frederic Langlet. 40 compiled sources in `NanaZip.ZS.Codecs.so`. No explicit version exists in the vendored subset (identified by the pinned NanaZip tree only); there is no NOTICE file in the vendored tree. Full Apache-2.0 text: `licenses/Apache-2.0.txt`; extracted headers: `licenses/Kanzi-NOTICE.txt`.

### Lizard and its FSE/HUF subset

Lizard 2.2.0 (version from `NanaZip.ZS.Codecs/Lizard/lizard_compress.h`), 8 compiled sources in `NanaZip.ZS.Codecs.so`, is split by actual compiled file license:

- 3 files `lizard_compress.c`, `lizard_decompress.c`, `lizard_frame.c` are BSD-2-Clause: Copyright (C) 2011-2015, Yann Collet; Copyright (C) 2011-2016, Yann Collet; Copyright (C) 2016-2017, Przemyslaw Skibinski. Text: `licenses/Lizard-2.2.0-NOTICE.txt`.
- 5 files under `Lizard/entropy/` (`lizard_entropy_common.c`, `lizard_fse_compress.c`, `lizard_fse_decompress.c`, `lizard_huf_compress.c`, `lizard_huf_decompress.c`) are licensed under both the BSD-style license and GPLv2: Copyright (c) 2016-2020, Yann Collet, Facebook, Inc. and Copyright (c) 2013-2020, Yann Collet, Facebook, Inc. This distribution selects BSD-3-Clause and does not rely on GPLv2. The vendored Lizard tree contains no LICENSE or COPYING file, so the BSD-3-Clause conditions are taken from the same-conditions text in `licenses/Zstandard-v1.6.0-LICENSE.txt`; the original Yann Collet / Facebook, Inc. copyright notices are retained as-is in `licenses/Lizard-FSE-HUF-NOTICE.txt` and are not replaced by the Meta copyright line in the Zstandard LICENSE. This is an engineering choice to give notice; whether it satisfies every obligation is for legal review.

### LZ5

LZ5 1.5.1 (version from `NanaZip.ZS.Codecs/LZ5/lz5.h`), BSD-2-Clause: Copyright (C) 2011-2015, Yann Collet; Copyright (C) 2015, Przemyslaw Skibinski. 3 compiled sources in `NanaZip.ZS.Codecs.so`. The vendored file headers contain the full BSD-2 text: `licenses/LZ5-1.5.1-NOTICE.txt`. No LICENSE/COPYING file is present in the vendored tree.

### BLAKE3

BLAKE3 1.8.7 (version from `NanaZip.Codecs/BLAKE3/blake3.h`), CC0-1.0 OR Apache-2.0. 4 compiled sources in `NanaZip.Codecs.so`. Attribution in the upstream Apache-2.0 text: Copyright 2019 Jack O'Connor and Samuel Neves. The vendored BLAKE3 directory has no license file and its compiled files carry no license/copyright header; both upstream license texts are included so either option may be relied on: `licenses/BLAKE3-1.8.7-LICENSE_A2.txt` and `licenses/BLAKE3-1.8.7-LICENSE_CC0.txt`. No NOTICE file is known.

### GmSSL

GmSSL SM3 subset, Apache-2.0. On arm64 `NanaZip.Codecs/GmSSL/sm3_arm64.c` is compiled into `NanaZip.Codecs.so` (x86_64 uses `sm3_sse.c`; only the subset is vendored). Copyright notices preserved: Copyright 2014-2024 The GmSSL Project. All Rights Reserved. (sm3_arm64.c); Copyright 2014-2023 The GmSSL Project. All Rights Reserved. (sm3.h); Copyright 2014-2022 The GmSSL Project. All Rights Reserved. (endian.h). No explicit version and no NOTICE file in the vendored subset. Full Apache-2.0 text: `licenses/Apache-2.0.txt`; extracted headers: `licenses/GmSSL-NOTICE.txt`.

### FreeBSD UFS headers

`NanaZip.Codecs/FreeBSD/{fs.h,dir.h,dinode.h}` are included by the UFS handler compiled into `NanaZip.Codecs.so`. Their leading comment blocks carry BSD-3-Clause (fs.h, dir.h) and BSD-2-Clause AND BSD-3-Clause (dinode.h) terms with: Copyright (c) 1982, 1986, 1993; Copyright (c) 1982, 1986, 1989, 1993; Copyright (c) 1982, 1989, 1993; Copyright (c) 2002 Networks Associates Technology, Inc.; (c) UNIX System Laboratories, Inc. The full texts are reproduced verbatim in `licenses/FreeBSD-UFS-headers-NOTICE.txt`. No independent version is pinned; the headers are from the NanaZip tree.

### RHash

RHash, 15 compiled sources in `NanaZip.Codecs.so` (`blake2b.c`, `byte_order.c`, `edonr.c`, `gost12.c`, `gost94.c`, `has160.c`, `hex.c`, `rhash_util.c`, `ripemd-160.c`, `snefru.c`, `tiger.c`, `tiger_sbox.c`, `tth.c`, `whirlpool.c`, `whirlpool_sbox.c`). Each file carries its own permission notice: Copyright (c) 2007, 2008, 2009, 2011, 2019, 2020, 2021 Aleksey Kravchenko, and Copyright (c) 2012 Samuel Neves for BLAKE2b. All per-file notices are reproduced verbatim in `licenses/RHash-NOTICE.txt`. Upstream RHash `COPYING` is BSD Zero Clause (Copyright 2005 Aleksey Kravchenko) and differs from the vendored headers; the vendored per-file notices are retained as-is and no upstream revision is asserted. No independent RHash version is pinned by NanaZip.

### Not compiled in this runtime

`littlefs` and `zfsondisk` are format references only: only NanaZip MIT handler/specification code is compiled; no littlefs or zfsondisk library code is linked. They are not part of this bundle. If library code is compiled in later, its license must be added and this notice updated.

## Apache NOTICE statement

Nothing is fabricated for Apache-2.0. No NOTICE file was found in the purego v0.11.1 module, the vendored Kanzi tree, the vendored GmSSL subset or the BLAKE3 vendored tree/upstream license files examined; no vendor NOTICE is reproduced. The copyright and attribution notices that exist in the actual compiled files and upstream license texts are listed above and in the extracted notice files. If a future vendored revision ships a NOTICE file, it must be added to the bundle and this section.

## License choices and compatibility notes

- **Zstandard**: dual BSD-3-Clause/GPLv2; BSD-3-Clause selected. Source headers and the version-matched v1.6.0 `LICENSE` support this; GPLv2 (`COPYING`) is not included or relied on.
- **Lizard FSE/HUF subset**: dual BSD-3-Clause/GPLv2; BSD-3-Clause selected; original Yann Collet/Facebook copyrights preserved (see Lizard section).
- **BLAKE3**: CC0-1.0 OR Apache-2.0; both texts included; no election is needed to rely on either. MyGoZip does not claim to relicense BLAKE3 under MIT.
- **go-text/typesetting**: Unlicense OR BSD-3-Clause; both options are reproduced in one file. This is independent of MyGoZip's own MIT code.
- **7-Zip / LGPL-2.1+**: the 7-Zip code is not relicensed under MIT. The Core and ZS modules are dynamically loaded shared libraries; the worker statically links 68 `SevenZip` files and therefore must be rebuilt to replace that part. See `SOURCE_INSTRUCTIONS.md` for rebuild/replacement steps. Whether the current materials satisfy LGPL 2.1 section 6 (including static-link relinking materials and replacement mechanics) is a legal question, not decided by this notice.
- **unRAR**: read-only RAR support; the restriction statement above is included in the documentation and the source comments.
- **No legal conclusion**: compatibility, notice sufficiency, LGPL section 6, unRAR scope and Apache/BSD/MIT attribution are recorded as engineering facts. Formal release, signing/notarization and legal review remain operator gates; a clean rebuild or re-sign does not by itself resolve them.

## Corresponding source and replacement

`SOURCE_INSTRUCTIONS.md` (source: `docs/legal/rebuilding.md`) records the exact build, rebuild and replacement steps: which source files produce the static worker front end and the dynamic modules, how `engine-build.json` hashes must be recomputed, and the order of nested signatures and the final app signature. The current repository does not claim that source archives are already shipped inside the app, and does not make a three-year written offer or rely on a remote repository URL whose publication is undecided; corresponding-source packaging is planned for the packaging unit (task-116) and is verified there. Do not treat this notice as a source offer.

## Status of this checkpoint

The current developer checkpoint uses ad-hoc signing only; it is not a formal signed/notarized release and does not claim full compliance. The 114 engineering audit found that the earlier release candidate (built from an older dirty revision) carried no license/notice/source instructions and had an invalid signature. This bundle and the packaging unit are intended to close those engineering gaps; they do not replace legal review or the operator's formal signing/notarization decision.
