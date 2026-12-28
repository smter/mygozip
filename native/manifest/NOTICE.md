# Third-party notices for the native engine

The native engine is built from the pinned sources below by
`native/scripts/build-macos.sh`; the build copies both license texts into
`<output>/licenses/` and records their SHA-256 in `engine-build.json`.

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
- **Zstandard, LZ4, xxHash** sources are copied into `NanaZip.Core.so` from the
  NanaZip tree (their own licenses are part of the upstream notice).
- **Go** standard library and toolchain in the worker binary use the Go
  distribution license. No extra Go modules are required by `native/worker`.

The project's own code under `native/` (worker, C ABI additions, build
scripts, patches) is intended to be released under MIT, consistent with the
lead's engineering default for new MyGoZip code; that release decision and the
full distribution BOM are tracked outside this unit.
