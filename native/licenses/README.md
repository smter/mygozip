# MyGoZip runtime license inventory

This directory is the versioned license inventory for the MyGoZip darwin-arm64 runtime: the `MyGoZip` executable plus `engine-worker`, `NanaZip.Core.so`, `NanaZip.ZS.Codecs.so` and `NanaZip.Codecs.so`. It is an engineering record, not a legal opinion and not a compliance certification. See `../../THIRD_PARTY_NOTICES.md` for the human-readable notice and `../../docs/legal/rebuilding.md` (packaged as `SOURCE_INSTRUCTIONS.md`) for rebuild/replacement and corresponding-source steps.

## Layout

| Path | Role |
| --- | --- |
| `manifest.json` | Source of truth: pins, artifacts, 26 components, 33 texts, extracted-notice checks, build evidence. All locators are repository-relative or logical; no absolute local paths. |
| `texts/` | 32 checked-in license texts and extracted/collected notice files. `manifest.json` lists 33 text entries, including the root `LICENSE` mapped to the bundle root `LICENSE`. |
| `../../LICENSE` | Standard MIT for original MyGoZip code: `Copyright (c) 2026 MyGoZip contributors`. Third-party/upstream code is not relicensed. |
| `../../THIRD_PARTY_NOTICES.md` | Component-by-component notices, unRAR restriction, Apache NOTICE status, license choices and release caveats. |
| `../../docs/legal/rebuilding.md` | Rebuild and replacement steps, manifest hash and signature order, corresponding-source plan for task-116. |
| `../scripts/collect-license-bundle.mjs` | Verifier and bundler. Reads `manifest.json`, checks texts and pinned sources, writes the packageable bundle and `license-bundle.json`. |

`tmp/license-bundle-source-offer/` holds this task's evidence (fetched upstream texts, extraction helpers, generated bundle and verification logs). It is ignored and not part of the product.

## Pins and version evidence

| Component | Version / pin | How the version is known | License and selected option | Text(s) |
| --- | --- | --- | --- | --- |
| NanaZip | tag `7.0.1935.0`, tag object `5a02ab42…`, commit `b41904d1c7d5ea8401af91b107f8f6c9411d3df5` | `manifest_source.json`, `.mygozip-prepared`, patches | own MIT; SevenZip folders 7-Zip License (LGPL-2.1+, unRAR restriction, LZFSE BSD-3); logo CC BY-ND not used | `NanaZip-License.md`, `LGPL-2.1.txt` |
| NanaZip patches | `0001` `12c9de07…`, `0002` `1e81f510…`, overall `5cf93de7…` | `native/patches/*.patch` and prepared marker | project code MIT; patched files keep upstream terms | in root archive |
| Mile.Mobility | commit `e4f1c2eb60e902bfe5c8a4f0cbf492656018d3ce` | `.mygozip-prepared` in deps | MIT | `Mile.Mobility-License.md` |
| Mile.Json | NuGet `1.0.1057`, nupkg `65102331…` | nuspec, nupkg hash, extracted package | MIT; no git commit in nuspec | `Mile.Json-1.0.1057-License.md` |
| Mile.Windows.Helpers | NuGet `1.0.1485`, nupkg `6f9cb81a…` | nuspec, nupkg hash | MIT (portable header subset) | `Mile.Windows.Helpers-1.0.1485-License.md`, `Mile-Helpers-Portable-NOTICE.txt` |
| Go | `go1.27.3` | `GOROOT/VERSION`; module files in root `go.mod`/`go.sum` | BSD-3-Clause + Go PATENTS | `Go-1.27.3-LICENSE.txt`, `Go-1.27.3-PATENTS.txt` |
| github.com/egoist/mygo | `v1.0.0-beta.17` | `go.mod`/`go.sum`; module cache | MIT | `mygo-v1.0.0-beta.17-LICENSE.txt` |
| github.com/ebitengine/purego | `v0.11.1` | `go.mod`/`go.sum`; module cache | Apache-2.0; no NOTICE, no copyright line in LICENSE | `purego-v0.11.1-LICENSE.txt` |
| github.com/go-text/typesetting | `v0.3.5` | `go.mod`/`go.sum`; module cache | Unlicense OR BSD-3-Clause | `go-text-typesetting-v0.3.5-LICENSE.txt` |
| golang.org/x/sys | `v0.50.0` | `go.mod`/`go.sum`; module cache | BSD-3-Clause + Go PATENTS | `x-sys-v0.50.0-LICENSE.txt`, `x-sys-v0.50.0-PATENTS.txt` |
| golang.org/x/text | `v0.43.0` | `go.mod`/`go.sum`; module cache | BSD-3-Clause + Go PATENTS | `x-text-v0.43.0-LICENSE.txt`, `x-text-v0.43.0-PATENTS.txt` |
| Brotli | `1.2.1` | `NanaZip.ZS.Codecs/Brotli/common/version.h:20-22` | MIT; vendored tree has no LICENSE | `Brotli-v1.2.1-LICENSE.txt` (upstream tag v1.2.1), `Brotli-1.2.1-NOTICE.txt` |
| Kanzi | not pinned | no version in vendored subset; NanaZip tree only | Apache-2.0; no NOTICE | `Apache-2.0.txt`, `Kanzi-NOTICE.txt` |
| Lizard | `2.2.0` | `Lizard/lizard_compress.h:71-73` | 3 files BSD-2; 5 `Lizard/entropy/` files BSD-3 OR GPLv2, BSD-3 selected; no LICENSE/COPYING in tree | `Lizard-2.2.0-NOTICE.txt`, `Lizard-FSE-HUF-NOTICE.txt`, `Zstandard-v1.6.0-LICENSE.txt` (BSD-3 conditions) |
| LZ5 | `v1.5.1` | `LZ5/lz5.h:49-52` | BSD-2; full text in vendored headers | `LZ5-1.5.1-NOTICE.txt` |
| LZ4 | not pinned | NanaZip tree; headers carry full BSD-2 | BSD-2 | `LZ4-NOTICE.txt` |
| xxHash | not pinned | NanaZip tree; headers carry full BSD-2 | BSD-2 | `xxHash-NOTICE.txt` |
| Zstandard | `1.6.0` | `Zstandard/zstd.h:112-114` | BSD-3-Clause OR GPLv2; BSD-3 selected; no LICENSE/COPYING in tree | `Zstandard-v1.6.0-LICENSE.txt` (upstream tag v1.6.0), `Zstandard-1.6.0-NOTICE.txt` |
| BLAKE3 | `1.8.7` | `BLAKE3/blake3.h:33` | CC0-1.0 OR Apache-2.0; both texts included; no license file in tree | `BLAKE3-1.8.7-LICENSE_A2.txt`, `BLAKE3-1.8.7-LICENSE_CC0.txt` |
| GmSSL | not pinned | NanaZip tree; SM3 subset only | Apache-2.0; no NOTICE | `Apache-2.0.txt`, `GmSSL-NOTICE.txt` |
| FreeBSD UFS headers | not pinned | NanaZip tree; 3 headers | BSD-3 (fs.h, dir.h); BSD-2 AND BSD-3 (dinode.h) | `FreeBSD-UFS-headers-NOTICE.txt` |
| RHash | not pinned | NanaZip tree; 15 compiled files | per-file permissive notices; upstream COPYING 0BSD differs | `RHash-NOTICE.txt` |
| nlohmann/json | `3.12.0` | embedded `json.hpp:68-70` | MIT; full text from upstream v3.12.0 | `nlohmann-json-v3.12.0-LICENSE.MIT.txt` |

The authoritative list of texts is `manifest.json`.

## How texts were obtained

- **Actual build inputs first.** For Go, the module cache and `GOROOT`; for Mile, the extracted commit tree / NuGet package; for NanaZip, the prepared tree used by `native/scripts/fetch-sources.sh` at the pinned commit. `manifest.json` records source file SHA-256 values; `collect-license-bundle.mjs check` re-verifies them when the source roots are present.
- **Extracted notices from compiled files.** LZ4, xxHash, LZ5, Lizard, RHash, FreeBSD, GmSSL, Kanzi and Mile helper notices are leading license comment blocks (and collected copyright lines) from the files actually compiled, normalized from BOM/CRLF to LF. `extractedNotices` checks verbatim header blocks, required strings and that source-header copyright lines actually occur in the component's source files.
- **Version-matched upstream texts only for missing files.** The NanaZip tree contains only `License.md`; it has no LICENSE/COPYING files for Brotli, Kanzi, Zstandard, BLAKE3, Lizard, LZ4, xxHash, LZ5, GmSSL, RHash or FreeBSD. For Brotli, Zstandard, BLAKE3 and nlohmann/json the text is fetched from the exact upstream tag matching the version declared in the compiled headers. For Lizard's FSE/HUF subset, the same BSD-3 conditions are taken from the Zstandard v1.6.0 tag LICENSE because no Lizard LICENSE exists; this is recorded as a limitation, and the original Yann Collet/Facebook copyrights are retained from the actual headers. These are not claimed to be vendored file copies.
- **No guessed versions.** Kanzi, GmSSL, RHash, FreeBSD, LZ4 and xxHash have no independent version pin in the NanaZip tree. They are identified by the pinned NanaZip tree only. RHash's upstream COPYING differs from its vendored headers; the vendored headers govern the notice. NuGet packages are pinned by version and nupkg SHA-256, not by a git commit; the NuGet signature is not verified here.
- **No fabricated NOTICE.** No NOTICE file was found for purego, Kanzi, GmSSL or BLAKE3 in the inspected sources; none is invented. Copyright and attribution lines are collected from actual sources.

## Verify and package

From the repository root:

```sh
# Texts, manifest, notices, extracted headers and source pins (needs the prepared
# NanaZip tree, Mile.Mobility deps, Go toolchain/module cache):
node native/scripts/collect-license-bundle.mjs check

# Same checks, but only repository contents (for docs-only checkouts):
node native/scripts/collect-license-bundle.mjs check --skip-sources

# Build the packageable bundle and license-bundle.json:
node native/scripts/collect-license-bundle.mjs bundle --out tmp/license-bundle-source-offer/bundle

# Verify a produced or copied bundle against its manifest:
node native/scripts/collect-license-bundle.mjs verify-bundle tmp/license-bundle-source-offer/bundle

# Tamper/missing/wrong-source negative tests (temporary copies only):
node native/scripts/collect-license-bundle.mjs selftest
```

Optional source-root arguments: `--nanazip-src`, `--mile-deps`, `--goroot`, `--gomodcache`, `--mile-json-pkg`, `--mile-helpers-pkg`, `--nupkg-dir`. Defaults are the standard `tmp/native-engine-worker/...` build locations and `go env` values. The NuGet extraction/nupkg directories are optional evidence; if absent they are reported as not present, while the checked-in license texts are still verified.

Bundle layout:

```text
<out>/
  LICENSE                     # root MIT
  THIRD_PARTY_NOTICES.md
  SOURCE_INSTRUCTIONS.md      # copy of docs/legal/rebuilding.md
  licenses/
    README.md
    manifest.json
    <32 text files, including NanaZip-License.md and Mile.Mobility-License.md; root LICENSE is beside this directory>
  license-bundle.json         # generated files/SHA manifest and generator SHA
```

**Packaging contract for task-116.** Copy the bundle root into `Contents/Resources/` so `licenses/` lands at `Contents/Resources/licenses/`. That is the base directory the host uses to resolve `licenses/NanaZip-License.md`, `licenses/Mile.Mobility-License.md` and `licenses/NOTICE.md` from `engine-build.json` (`buildRoot = dirname(moduleDir)`). The bundle's `NanaZip-License.md` is the prepared-tree bytes (`7d2fafc6…`) recorded in `engine-build.json`; `Mile.Mobility-License.md` is `64fe7c76…`. `licenses/NOTICE.md` is **not** owned by this bundle: it is generated from `native/manifest/NOTICE.md` by the native build (task 100 owner); task-116 must copy the build's `licenses/NOTICE.md` beside the bundle and include it in the package manifest. Do not replace or edit the build's NOTICE from here. `license-bundle.json` and `licenses/manifest.json` carry full SHA-256 values for the package manifest.

## Limits

- Engineering inventory only; no legal conclusion about LGPL-2.1 section 6, unRAR scope, notice sufficiency, source-offer form, static linking or compatibility. Operator/legal review remains a release gate, even after the package is rebuilt cleanly and signed.
- No source archive is created by this bundle; task-116 packages the corresponding-source plan and verifies it. No three-year written offer is made here and no remote repository publication is assumed.
- This bundle targets the darwin-arm64 runtime. Windows artifacts, engine-probe/libNanaZipEngine.a, test oracles and Web scaffold are outside this runtime scope.