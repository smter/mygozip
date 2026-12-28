# Third-party notices for the native engine

The native engine is built from the pinned sources below by
`native/scripts/build-macos.sh`; the build copies the license texts and this
notice into `<output>/licenses/` and records their SHA-256 and the artifact
hashes in `engine-build.json`.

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
- **NanaZip.Core.so** includes Zstandard, LZ4 and xxHash sources from the
  NanaZip tree (their own licenses are part of the upstream notice).
- **NanaZip.ZS.Codecs.so** is built from the stable tag's
  `NanaZip.ZS.Codecs` tree plus the POSIX support sources and LZ4/xxHash/
  Zstandard histogram objects listed below. It is the same codec module that
  upstream Windows ships as `NanaZip.ZS.Codecs.dll`; no upstream source is
  modified for macOS. The module adds these built-in codecs and native
  read/write handlers:
  - Brotli (`NanaZip.ZS.Codecs/Brotli`, MIT) and the Brotli handler/encoder/
    decoder;
  - Kanzi (`NanaZip.ZS.Codecs/Kanzi`, Apache-2.0) as a 7z codec only;
  - Lizard (`NanaZip.ZS.Codecs/Lizard`, BSD-2-Clause) and its handler;
  - LZ5 (`NanaZip.ZS.Codecs/LZ5`, BSD-2-Clause) and its handler;
  - LZ4 and xxHash (`NanaZip.Codecs/LZ4`, `NanaZip.Codecs/xxHash`,
    BSD-2-Clause) linked into the module;
  - Zstandard histogram (`NanaZip.Codecs/Zstandard/compress/hist.c`, BSD-3-
    Clause or GPLv2) linked into the module;
  - 7-Zip handlers, codecs and crypto filters under
    `NanaZip.ZS.Codecs/SevenZip` (7-Zip License, including LGPL 2.1+ and
    unRAR restriction files), including the AES/XChaCha/Ascon filter code
    compiled into the module.
- **NanaZip.Codecs** (the additional read-only archivers and hashers from
  `NanaZip.Codecs`) is not built in this checkpoint. Its code remains part of
  the pinned upstream tree and is not present in the built artifacts.
- **Go** standard library and toolchain in the worker binary use the Go
  distribution license. No extra Go modules are required by `native/worker`.

The project's own code under `native/` (worker, C ABI additions, build
scripts, patches) is intended to be released under MIT, consistent with the
lead's engineering default for new MyGoZip code; that release decision and the
full distribution BOM are tracked outside this unit.
