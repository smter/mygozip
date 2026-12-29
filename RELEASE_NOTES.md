# MyGoZip v0.1.0 Release Notes

MyGoZip v0.1.0 is the first public release: an early, deliberately narrow
native archive manager built on a real engine derived from the pinned NanaZip
7.0.1935.0 / 7-Zip sources. It is **not** a complete NanaZip or 7-Zip
replacement, and this release does not claim full format or feature parity.

- Source: <https://github.com/smter/mygozip>
- Downloads: <https://github.com/smter/mygozip/releases> (macOS arm64 and
  Windows x64 assets are attached to the release)

## Platforms

### macOS arm64

- The app is **ad-hoc signed** (`codesign --sign -`) and **not notarized**.
  There is no Developer ID signature and no notarization ticket. **Gatekeeper
  will block this build on other Macs.** That is expected for an ad-hoc
  build; users have to decide for themselves how to handle it, and this
  release does not provide instructions for bypassing Gatekeeper.
- Runtime-verified on macOS arm64 only. macOS Intel is not runtime-verified.
- Verified main profile: read/inspect/test, safe extract and create for **7z,
  ZIP and TAR**; file operations; hashing/checksums; system share action and
  the UI. On macOS arm64 the bundled engine modules report 82 readable
  formats, 36 codecs and 47 hashers; the additional Codecs handlers are
  read-only.

### Windows x64

- The build is **unsigned** (no Authenticode signature); Windows may show a
  SmartScreen warning.
- Built with the pinned **official NanaZip Core** (7.0.1935.0). The Windows
  host write gate is currently **closed**: archive creation and safe
  extraction are disabled. The available profile is inspect/test, hashing,
  file operations and the UI. This is **not** a full write-capable Windows
  build.
- CI builds the Windows x64 package on a real Windows x64 runner and starts
  `engine-worker.exe` there to check its capabilities (63 formats / 26 codecs /
  17 hashers). Archive operations and the GUI have not been run on a real
  Windows host; their runtime evidence remains Wine 11 x64 simulation. Windows
  ARM64 is compile-only and not executed.

## Common limits in this release

- Not full NanaZip parity. Only 7z, ZIP and TAR are in the verified app
  create/extract profile; many other formats are read-only. RAR is read-only
  and RAR creation is not implemented (unRAR restriction).
- SFX creation, split/multi-volume archives, archive modification UI
  (rebuild/copy/update), benchmark and version-control features are not
  enabled in the product.
- WOF, Windows Storage Spaces and SxS handlers are not registered in the
  production build; they are not claimed.
- Archive-internal entry hashing is not implemented; hashing covers
  filesystem files, recursive folders and raw archive bytes.
- No formal performance report, installer, auto-update, Store distribution,
  formal code signing or notarization.
- The release workflow builds from a clean checkout of the release commit.
  `.github/workflows/verify.yml` runs the full Go-layer tests/vet on macOS; on
  Windows it runs `go build ./...`, `go vet ./...` and the targeted
  `TestWorkerExecutable|TestLocateWorker` root-package tests. The full Go test
  suite is not run on Windows because several test packages assume POSIX
  paths, `#!/bin/sh` fake workers and LF snapshot hashes; this is a test-harness
  limitation, not a claim of full Windows test coverage. Native engine/worker
  builds are not wired into that workflow. The env-gated host codecs test skips
  explicitly when its worker/fixtures inputs are absent.

## Third-party licenses and source

The root `LICENSE` is MIT and covers original MyGoZip code only; it does not
relicense NanaZip, 7-Zip, Go or other third-party components, and this is not
a "whole project MIT" release.

- `THIRD_PARTY_NOTICES.md` - component-by-component notices and restrictions.
- `native/licenses/` - versioned license texts and the component manifest.
- `docs/legal/redistribution.md` - engineering license/redistribution audit
  (a dated checkpoint record, not a legal opinion).
- `docs/legal/rebuilding.md` - rebuild, replacement and corresponding-source
  instructions for the macOS app and worker.
- `docs/legal/sfx-rebuilding.md` - Windows SFX host rebuild guide.

RAR is read-only; the unRAR restriction means the code must not be used to
develop a RAR (WinRAR) compatible archiver. The repository is the source for
MyGoZip's own code; no three-year written offer is made, and legal/operator
review of LGPL, unRAR and notice obligations remains a release gate.

## Verification limits

Verified: macOS arm64 runtime; Windows x64 build on a real Windows x64 CI
runner plus worker startup and capability check (63 formats / 26 codecs / 17
hashers); Wine 11 x64 simulation for the Windows archive/host paths; Go-layer
tests and vet. Not verified: archive operations or GUI on a real Windows host,
real Windows ARM64 execution, macOS Intel execution, formal
signing/notarization, installers, real system share/Trash/integration
registration, and full GUI parity. This release is an early public checkpoint,
not a claim of complete product or legal compliance.
