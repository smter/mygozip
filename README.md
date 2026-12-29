# MyGoZip

MyGoZip is a native desktop archive manager built with Go and the MyGo UI
framework. It drives a real archive engine derived from the pinned NanaZip
7.0.1935.0 / 7-Zip sources through a separate worker process. The first public
release is **v0.1.0**; this is an early, deliberately narrow release, not a
complete NanaZip or 7-Zip replacement.

- Repository: <https://github.com/smter/mygozip>
- Downloads: <https://github.com/smter/mygozip/releases>
- Issues: <https://github.com/smter/mygozip/issues>

## Release status

| Platform | Build | Runtime status |
| --- | --- | --- |
| macOS arm64 | Ad-hoc signed, **not notarized** | Runtime-verified on macOS arm64. Gatekeeper will block the ad-hoc build on other Macs; the user has to decide how to handle that. No Developer ID signature or notarization ticket is provided. |
| Windows x64 | Unsigned | Built from the pinned official NanaZip Core. Inspect/test, hashing, file operations and the UI are available; archive creation and safe extraction are **disabled** on Windows because the host write gate is closed. CI builds the package and starts `engine-worker.exe` on a real Windows x64 runner (capability check: 63 formats / 26 codecs / 17 hashers); archive operations and the GUI are not run on a real Windows host and remain verified only under Wine 11 x64 simulation. |

macOS Intel and Windows ARM64 are not runtime-verified; Windows ARM64 is
compile-only. See [RELEASE_NOTES.md](RELEASE_NOTES.md) for the v0.1.0 scope and
limits.

## What works

- **Read / inspect / test** archives with the bundled engine. On macOS arm64
  the production engine loads `NanaZip.Core.so`, `NanaZip.ZS.Codecs.so` and
  `NanaZip.Codecs.so` and reports 82 readable formats, 36 codecs and 47
  hashers. The extra Codecs handlers are read-only.
- **Create and safe-extract** on macOS arm64 for the verified main profile:
  **7z, ZIP and TAR**. Extraction is staged and published without overwriting
  existing targets.
- **File operations** through the app FileOps bridge: create folder/file,
  copy, move, rename, trash and explicit permanent delete.
- **Hashing / checksums**: hash filesystem files, recursive folders and raw
  archive bytes; generate and verify checksums. Archive-internal entry hashing
  is not implemented and is reported unavailable.
- **RAR is read-only.** RAR creation is not implemented, and the unRAR
  restriction applies (see the notices).
- **System share action** and the native UI shell are enabled. Real system
  share delivery, OS Trash behavior and system integration registration have
  not been independently verified on every platform.

On Windows x64 the archive engine is based on the pinned official NanaZip
Core; the write gate is closed, so the available profile is read/inspect/test,
hashing, file operations and the UI, not archive creation or safe extraction.

## Not included / known limits

- Not full NanaZip parity. The verified app create/extract profile is limited
  to 7z, ZIP and TAR; most other formats are read-only.
- SFX creation, split/multi-volume archives, archive modification (rebuild/
  copy/update UI), benchmark and version-control features are not enabled in
  the product.
- No formal performance report, installer, auto-update, Store distribution, or
  formal code signing/notarization.
- WOF, Windows Storage Spaces and SxS handlers are not registered in the
  production build; they are not claimed.
- The release artifacts are built from the tagged source commit; the Windows
  build is unsigned and the macOS build is ad-hoc signed. Legal/operator
  review of third-party and LGPL/unRAR obligations remains a release gate.

## Build from source

Prerequisites: Go 1.27.3 (see `go.mod`), Node.js and Bun for the app build and
the native manifest/license scripts, `git`, `tar`, `shasum` and `python3`.
Building the macOS native engine also needs a macOS arm64 host with the Xcode
command line tools (`xcrun`, `codesign`, `otool`, `install_name_tool`, `ditto`,
`plutil`, `spctl`, `xattr`); the release scripts fetch pinned upstream inputs
from the network.

Go-layer checks (no native engine build required):

```sh
bash scripts/verify.sh test   # CGO_ENABLED=0 go test -count=1 ./...
bash scripts/verify.sh vet    # go vet ./... and go tool mygo vet .
# or: make test / make vet
```

macOS arm64 package (local or CI):

```sh
bash native/scripts/fetch-release-deps.sh
bash native/scripts/package-native.sh --no-verify --no-inspector --out <dir>
```

The clean checkout created by `package-native.sh` needs the Node/Bun
dependencies (`bun install --frozen-lockfile`) for `mygo.config.ts`. The CI
wrapper `bash native/scripts/ci-package-macos.sh` performs the dependency
fetch, `bun install`, and packaging in one step.

Windows x64 package (local or CI):

```sh
bash native/scripts/package-windows.sh --out <dir>
```

`package-native.sh` produces a developer-local ad-hoc package (app, engine
modules, license bundle and corresponding-source archive); it does not perform
Developer ID signing or notarization. See the script `--help` and
[docs/legal/rebuilding.md](docs/legal/rebuilding.md) for the build, replacement
and signing order.

## CI

- [`.github/workflows/verify.yml`](.github/workflows/verify.yml) runs for
  pushes and pull requests. On macOS it runs the full Go-layer `test` and
  `vet` commands (`scripts/verify.sh`). On Windows it runs `go build ./...`,
  `go vet ./...` and the targeted root-package tests
  `go test -count=1 -run 'TestWorkerExecutable|TestLocateWorker' .` (covering
  `main_windows_test.go`). The full Go test suite is **not** run on Windows:
  several test packages assume POSIX paths, `#!/bin/sh` fake workers and LF
  snapshot hashes. That is a known test-harness limitation, not a claim that
  Windows passes the full suite. Native engine/worker builds are not wired into
  this workflow. The env-gated host codecs test in
  `native/codecs-port/tests/hostcodes` skips explicitly when
  `MYGOZIP_WORKER_BIN` / `MYGOZIP_CODECS_FIXTURES` are not set; it is not
  silently treated as a pass.
- [`.github/workflows/release.yml`](.github/workflows/release.yml) builds the
  macOS arm64 and Windows x64 release assets from the release commit. The
  macOS step uses `native/scripts/ci-package-macos.sh`.

## Development

```sh
make test            # scripts/verify.sh test
make vet             # scripts/verify.sh vet
make native          # host development build into tmp/verify-native
make engine          # native/scripts/build-macos.sh (macOS arm64)
node native/scripts/collect-license-bundle.mjs check --skip-sources
```

`bash scripts/verify.sh all` runs test and vet. Temporary and build outputs
belong under the gitignored `tmp/` directory. The Go worker and native engine
have their own build guides under [`native/README.md`](native/README.md),
[`native/windows/README.md`](native/windows/README.md),
[`native/sfx/README.md`](native/sfx/README.md) and
[`native/codecs-port/README.md`](native/codecs-port/README.md).

## License and third-party notices

The root [LICENSE](LICENSE) is MIT and covers original MyGoZip code only. It
does not relicense NanaZip, 7-Zip, Go or other third-party components, and this
is not a "whole project MIT" release. Third-party copyrights and license
conditions are recorded in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md);
the versioned texts and component manifest are in [`native/licenses/`](native/licenses/).

- [docs/legal/redistribution.md](docs/legal/redistribution.md) - engineering
  license/redistribution audit (a dated checkpoint record, not a legal opinion).
- [docs/legal/rebuilding.md](docs/legal/rebuilding.md) - rebuild, replacement
  and corresponding-source instructions for the macOS app and worker.
- [docs/legal/sfx-rebuilding.md](docs/legal/sfx-rebuilding.md) - Windows SFX
  host rebuild guide.

RAR is read-only; the unRAR restriction means the code must not be used to
develop a RAR (WinRAR) compatible archiver. The repository is the source for
MyGoZip's own code; no three-year written offer is made, and legal/operator
review of LGPL, unRAR and notice obligations remains a release gate.

## Verification limits

Runtime verification of archive operations and the GUI is macOS arm64 plus Wine
11 x64 simulation for Windows. On a real Windows x64 CI runner, the release
workflow builds `MyGoZip.exe` and `engine-worker.exe` and starts the worker to
check its capabilities (63 formats / 26 codecs / 17 hashers); archive operations
and the GUI have not been run on a real Windows host. Real Windows ARM64
execution, macOS Intel execution, formal signing, notarization, installers, real
system share/Trash/integration registration and full GUI parity are not
verified. The `verify` workflow checks the Go layer only; on Windows it runs
build, vet and the targeted worker-location tests, not the full POSIX-assumption
test suite. Native engine builds and release packaging have their own scripts
and evidence.
