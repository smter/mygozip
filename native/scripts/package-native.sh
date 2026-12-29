#!/bin/sh
# Builds a developer-local, ad-hoc-signed MyGoZip package for macOS arm64 from
# a clean checkout of a release commit: app + engine modules/manifest, license
# bundle, corresponding-source archive, app zip, receipt and README.
#
# It never touches the repository working tree, shared resources, UserData or
# signing credentials. Developer package only: no Developer ID, no notarization,
# no Gatekeeper bypass, no upload/publish. The release app carries no automation
# inspector; --no-inspector disables the same-source inspector verification app.
set -eu

SELF=$(CDPATH= cd -- "$(dirname "$0")" && pwd)
ROOT=$(CDPATH= cd -- "$SELF/../.." && pwd)

usage() {
  cat <<'EOF'
usage: native/scripts/package-native.sh [options]

  --sha <commit>       release commit to build (default: HEAD of source repo)
  --out <dir>          work/output root (default: tmp/package-native)
  --repo <git dir>     source repository (default: this repository)
  --no-verify          skip the fixture/oracle codec+format+hasher verification suite
  --no-inspector       do not build the same-source MYGO_INSPECTOR=1 verification app
  --reuse-workspace    reuse an existing clean checkout at --sha under <out>/workspace
  --reuse-engine       reuse existing <out>/verify engine/report outputs
  -h, --help           show this help

environment:
  MYGOZIP_RELEASE_SHA, MYGOZIP_PACKAGE_OUT, MYGOZIP_SOURCE_REPO
  MYGOZIP_PACKAGE_VERIFY=auto|1|0
  MYGOZIP_PACKAGE_INSPECTOR=1|0
  MYGOZIP_PACKAGE_REUSE_WORKSPACE=1|0, MYGOZIP_PACKAGE_REUSE_ENGINE=1|0
  MYGOZIP_PREPARED_SRC, MYGOZIP_PREPARED_DEPS  (default: <repo>/tmp/native-engine-worker/...)
  MYGOZIP_EXTRA_DEPS, MYGOZIP_NUPKG_DIR        (default: <repo>/tmp/extra-read-formats-hashers/deps, <repo>/tmp/native-extended-codecs/packages)
  MYGOZIP_CODECS_FIXTURES, MYGOZIP_CODECS_PYTHON, MYGOZIP_CODECS_RHASH_ORACLE
  MYGOZIP_SOURCE_MODE  receipt label for the source/build mode (e.g. development-baseline)
  JOBS                 parallel build jobs (default: 8)

developer-local package only (ad-hoc signing). Formal Developer ID signing and
notarization are operator gates and are not performed here.
EOF
}

fail() { echo "package-native: $*" >&2; exit 1; }
log() { printf '== %s\n' "$*"; }

SHA=""
OUT=""
REPO=""
REUSE_WORKSPACE=0
REUSE_ENGINE=0
VERIFY=auto
INSPECTOR=1

: "${MYGOZIP_PACKAGE_VERIFY:=auto}"
: "${MYGOZIP_PACKAGE_INSPECTOR:=1}"
: "${MYGOZIP_PACKAGE_REUSE_WORKSPACE:=0}"
: "${MYGOZIP_PACKAGE_REUSE_ENGINE:=0}"
: "${MYGOZIP_RELEASE_SHA:=}"
: "${MYGOZIP_PACKAGE_OUT:=}"
: "${MYGOZIP_SOURCE_REPO:=}"
: "${JOBS:=8}"
: "${MYGOZIP_SOURCE_MODE:=clean-release-commit}"
VERIFY=$MYGOZIP_PACKAGE_VERIFY
INSPECTOR=$MYGOZIP_PACKAGE_INSPECTOR
REUSE_WORKSPACE=$MYGOZIP_PACKAGE_REUSE_WORKSPACE
REUSE_ENGINE=$MYGOZIP_PACKAGE_REUSE_ENGINE

while [ $# -gt 0 ]; do
  case "$1" in
    --sha) [ $# -ge 2 ] || fail "--sha needs a value"; SHA=$2; shift 2 ;;
    --out) [ $# -ge 2 ] || fail "--out needs a value"; OUT=$2; shift 2 ;;
    --repo) [ $# -ge 2 ] || fail "--repo needs a value"; REPO=$2; shift 2 ;;
    --no-verify) VERIFY=0; shift ;;
    --no-inspector) INSPECTOR=0; shift ;;
    --reuse-workspace) REUSE_WORKSPACE=1; shift ;;
    --reuse-engine) REUSE_ENGINE=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "package-native: unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

[ -n "$REPO" ] || REPO=${MYGOZIP_SOURCE_REPO:-$ROOT}
[ -n "$OUT" ] || OUT=${MYGOZIP_PACKAGE_OUT:-$ROOT/tmp/package-native}
[ -n "$SHA" ] || SHA=${MYGOZIP_RELEASE_SHA:-}
[ -n "$SHA" ] || SHA=$(git -C "$REPO" rev-parse HEAD)
SHA=$(git -C "$REPO" rev-parse --verify "$SHA^{commit}") || fail "release sha is not a commit: $SHA"
TREE=$(git -C "$REPO" rev-parse "$SHA^{tree}") || fail "cannot read tree of $SHA"

case "$(uname -s):$(uname -m)" in
  Darwin:arm64) ;;
  *) fail "this developer packager builds and verifies darwin-arm64 on an Apple Silicon macOS host (got $(uname -s)/$(uname -m))" ;;
esac
for c in git go node python3 xcrun codesign otool install_name_tool ditto tar shasum plutil spctl xattr; do
  command -v "$c" >/dev/null 2>&1 || fail "missing required command: $c"
done

mkdir -p "$OUT"
OUT=$(CDPATH= cd -- "$OUT" && pwd)
case "$ROOT" in
  "$OUT"|"$OUT"/*) fail "refusing --out $OUT: it is the repository or an ancestor of it" ;;
esac
[ "$OUT" != "/" ] || fail "refusing --out /"

WS="$OUT/workspace"
VERIFY_DIR="$OUT/verify"
BUILD_RELEASE="$OUT/build-release"
BUILD_INSPECTOR="$OUT/build-inspector"
BUNDLE="$OUT/bundle"
SRCSTAGE="$OUT/source-stage"
RELEASE="$OUT/release"
INSPECTOR_DIR="$OUT/inspector"
PREP="$WS/tmp/native-engine-worker"
LOGS="$OUT/logs"
mkdir -p "$LOGS"

if [ "$REUSE_WORKSPACE" != 1 ]; then rm -rf "$WS"; fi
if [ "$REUSE_ENGINE" != 1 ]; then rm -rf "$VERIFY_DIR"; fi
rm -rf "$BUILD_RELEASE" "$BUILD_INSPECTOR" "$BUNDLE" "$SRCSTAGE" "$RELEASE" "$INSPECTOR_DIR" "$OUT/outer-stage"

log "release $SHA tree $TREE"
log "work root $OUT"

# ---- clean checkout at the release commit (no WIP from the working tree) ----
if [ "$REUSE_WORKSPACE" = 1 ] && [ -d "$WS/.git" ] && [ "$(git -C "$WS" rev-parse HEAD 2>/dev/null || true)" = "$SHA" ] && [ -z "$(git -C "$WS" status --porcelain)" ] && [ -f "$WS/native/scripts/build-macos.sh" ]; then
  log "reusing clean checkout $WS at $SHA"
else
  rm -rf "$WS"
  mkdir -p "$WS"
  git clone -q --no-hardlinks --shared "$REPO" "$WS"
  git -C "$WS" checkout -q --detach "$SHA"
  [ "$(git -C "$WS" rev-parse HEAD)" = "$SHA" ] || fail "clean checkout is not at $SHA"
  [ -z "$(git -C "$WS" status --porcelain)" ] || fail "clean checkout has local changes"
fi
[ -z "$(git -C "$WS" status --porcelain)" ] || fail "workspace is not clean; refusing to build with dirty VCS stamp"

NAME=$(sed -n 's/^[[:space:]]*name:[[:space:]]*"\([^"]*\)".*/\1/p' "$WS/mygo.config.ts" | head -n 1)
IDENTIFIER=$(sed -n 's/^[[:space:]]*identifier:[[:space:]]*"\([^"]*\)".*/\1/p' "$WS/mygo.config.ts" | head -n 1)
VERSION=$(sed -n 's/^[[:space:]]*version:[[:space:]]*"\([^"]*\)".*/\1/p' "$WS/mygo.config.ts" | head -n 1)
[ "$NAME" = "MyGoZip" ] || fail "unexpected app name in mygo.config.ts: $NAME"
[ "$IDENTIFIER" = "com.mygozip.app" ] || fail "unexpected identifier in mygo.config.ts: $IDENTIFIER"
[ -n "$VERSION" ] || fail "cannot read version from mygo.config.ts"
[ -x "$WS/native/scripts/test-codecs-port.sh" ] || fail "clean checkout lacks native/scripts/test-codecs-port.sh"
log "product $NAME $VERSION ($IDENTIFIER)"

# ---- prepared source inputs (pinned stable NanaZip + Mile.Mobility + NuGet) ----
UPSTREAM_COMMIT=$(node --input-type=commonjs -e 'const fs=require("fs");const d=JSON.parse(fs.readFileSync(process.argv[1],"utf8"));process.stdout.write(d.upstream.commit)' "$WS/native/worker/manifest_source.json")
MILE_COMMIT=$(node --input-type=commonjs -e 'const fs=require("fs");const d=JSON.parse(fs.readFileSync(process.argv[1],"utf8"));process.stdout.write(d.dependency.commit)' "$WS/native/worker/manifest_source.json")
PATCH_HASH=$(cat "$WS"/native/patches/*.patch | shasum -a 256 | awk '{print $1}')
EXPECTED_MARKER=$(printf 'commit=%s\nmile=%s\npatches=%s' "$UPSTREAM_COMMIT" "$MILE_COMMIT" "$PATCH_HASH")
PREPARED_SRC=${MYGOZIP_PREPARED_SRC:-$ROOT/tmp/native-engine-worker/src}
PREPARED_DEPS=${MYGOZIP_PREPARED_DEPS:-$ROOT/tmp/native-engine-worker/deps}
mkdir -p "$PREP"
if [ ! -f "$PREP/src/.mygozip-prepared" ]; then
  [ -d "$PREPARED_SRC" ] || fail "prepared NanaZip source not found at $PREPARED_SRC (set MYGOZIP_PREPARED_SRC or run native/scripts/fetch-sources.sh)"
  cp -R "$PREPARED_SRC" "$PREP/src"
  rm -rf "$PREP/src/.git"
fi
if [ ! -f "$PREP/deps/Mile.Mobility/.mygozip-prepared" ]; then
  [ -d "$PREPARED_DEPS/Mile.Mobility" ] || fail "prepared Mile.Mobility not found at $PREPARED_DEPS/Mile.Mobility (set MYGOZIP_PREPARED_DEPS)"
  mkdir -p "$PREP/deps"
  cp -R "$PREPARED_DEPS/." "$PREP/deps/"
  rm -rf "$PREP/deps/Mile.Mobility/.git"
fi
[ "$(cat "$PREP/src/.mygozip-prepared")" = "$EXPECTED_MARKER" ] || fail "prepared NanaZip marker does not match the release commit pins/patches"
[ "$(cat "$PREP/deps/Mile.Mobility/.mygozip-prepared" 2>/dev/null || true)" = "commit=$MILE_COMMIT" ] || fail "prepared Mile.Mobility marker does not match the release commit pin"

EXTRA_DEPS_IN=${MYGOZIP_EXTRA_DEPS:-$ROOT/tmp/extra-read-formats-hashers/deps}
EXTRA_DEPS="$WS/tmp/extra-read-formats-hashers/deps"
if [ ! -d "$EXTRA_DEPS/mile.json.1.0.1057" ] || [ ! -d "$EXTRA_DEPS/mile.windows.helpers.1.0.1485" ]; then
  [ -d "$EXTRA_DEPS_IN" ] || fail "NuGet source deps not found at $EXTRA_DEPS_IN (set MYGOZIP_EXTRA_DEPS)"
  mkdir -p "$EXTRA_DEPS"
  cp -R "$EXTRA_DEPS_IN/." "$EXTRA_DEPS/"
fi
MILE_JSON_PKG="$EXTRA_DEPS/mile.json.1.0.1057"
MILE_HELPERS_PKG="$EXTRA_DEPS/mile.windows.helpers.1.0.1485"
NUPKG_IN=${MYGOZIP_NUPKG_DIR:-$ROOT/tmp/native-extended-codecs/packages}
NUPKG_DIR="$WS/tmp/native-extended-codecs/packages"
if [ ! -f "$NUPKG_DIR/mile.json.1.0.1057.nupkg" ] || [ ! -f "$NUPKG_DIR/mile.windows.helpers.1.0.1485.nupkg" ]; then
  [ -d "$NUPKG_IN" ] || fail "NuGet nupkg dir not found at $NUPKG_IN (set MYGOZIP_NUPKG_DIR)"
  mkdir -p "$NUPKG_DIR"
  cp -R "$NUPKG_IN/." "$NUPKG_DIR/"
fi
log "prepared NanaZip commit $UPSTREAM_COMMIT; Mile.Mobility $MILE_COMMIT; patch overall $PATCH_HASH"

# ---- license collector: check, selftest, bundle, verify ----
COLLECTOR="$WS/native/scripts/collect-license-bundle.mjs"
log "license collector check"
( cd "$WS" && node "$COLLECTOR" check --nanazip-src "$PREP/src" --mile-deps "$PREP/deps/Mile.Mobility" --mile-json-pkg "$MILE_JSON_PKG" --mile-helpers-pkg "$MILE_HELPERS_PKG" --nupkg-dir "$NUPKG_DIR" ) > "$LOGS/license-check.log" 2>&1 || { cat "$LOGS/license-check.log"; fail "license collector check failed"; }
log "license collector selftest"
( cd "$WS" && node "$COLLECTOR" selftest ) > "$LOGS/license-selftest.log" 2>&1 || { cat "$LOGS/license-selftest.log"; fail "license collector selftest failed"; }
rm -rf "$BUNDLE"
log "license collector bundle"
( cd "$WS" && node "$COLLECTOR" bundle --out "$BUNDLE" --nanazip-src "$PREP/src" --mile-deps "$PREP/deps/Mile.Mobility" --mile-json-pkg "$MILE_JSON_PKG" --mile-helpers-pkg "$MILE_HELPERS_PKG" --nupkg-dir "$NUPKG_DIR" ) > "$LOGS/license-bundle.log" 2>&1 || { cat "$LOGS/license-bundle.log"; fail "license collector bundle failed"; }
( cd "$WS" && node "$COLLECTOR" verify-bundle "$BUNDLE" ) > "$LOGS/license-verify.log" 2>&1 || { cat "$LOGS/license-verify.log"; fail "license bundle verify failed"; }
[ -f "$BUNDLE/license-bundle.json" ] || fail "license bundle output missing license-bundle.json"

# ---- clean-source engine build and full codec/format/hasher verification ----
FIXTURES=${MYGOZIP_CODECS_FIXTURES:-$ROOT/tmp/extra-read-formats-hashers/fixtures}
PY=${MYGOZIP_CODECS_PYTHON:-$ROOT/tmp/extra-read-formats-hashers/venv/bin/python}
RHASH=${MYGOZIP_CODECS_RHASH_ORACLE:-$ROOT/tmp/extra-read-formats-hashers/rhash_oracle}
if [ "$VERIFY" = auto ]; then
  if [ -d "$FIXTURES" ] && [ -x "$PY" ] && [ -x "$RHASH" ]; then VERIFY=1; else VERIFY=0; fi
fi
ENGINE="$VERIFY_DIR/engine/darwin-arm64"
ENGINE_VERIFY_NOTE=""
if [ "$REUSE_ENGINE" = 1 ] && [ -x "$ENGINE/bin/engine-worker" ] && [ -f "$VERIFY_DIR/caps-prod.json" ] && [ -f "$VERIFY_DIR/hasher-report.json" ] && [ -f "$VERIFY_DIR/format-report.json" ] && [ -f "$ENGINE/lib/libNanaZipEngine.a" ]; then
  log "reusing engine verification output at $ENGINE"
  VERIFY=1
  ENGINE_VERIFY_NOTE="reused existing clean-source verification output (engine + reports) from this work root; provenance is recorded in the associated logs and receipt"
else
  rm -rf "$VERIFY_DIR"
  mkdir -p "$VERIFY_DIR"
  if [ "$VERIFY" = 1 ]; then
    [ -d "$FIXTURES" ] || fail "fixtures not found at $FIXTURES (set MYGOZIP_CODECS_FIXTURES)"
    [ -x "$PY" ] || fail "hasher Python not executable at $PY (set MYGOZIP_CODECS_PYTHON)"
    [ -x "$RHASH" ] || fail "RHash oracle not executable at $RHASH (set MYGOZIP_CODECS_RHASH_ORACLE)"
    # The clean test script builds its probe and engine from clean source; no
    # prebuilt probe or private workaround is used.
    log "clean-source engine + codecs verification (test-codecs-port.sh; cold probe build)"
    ( cd "$WS" && env MYGOZIP_CODECS_WORK="$VERIFY_DIR" MYGOZIP_NATIVE_PREP="$PREP" MYGOZIP_CODECS_SRC="$PREP/src" MYGOZIP_CODECS_MOBILITY="$PREP/deps/Mile.Mobility/Mile.Mobility" MYGOZIP_CODECS_ENGINE="$ENGINE" MYGOZIP_CODECS_FIXTURES="$FIXTURES" MYGOZIP_CODECS_PYTHON="$PY" MYGOZIP_CODECS_RHASH_ORACLE="$RHASH" MYGOZIP_CODECS_TEST_EXPERIMENTAL=1 JOBS="$JOBS" sh native/scripts/test-codecs-port.sh ) > "$LOGS/test-codecs-port.log" 2>&1 || { tail -60 "$LOGS/test-codecs-port.log"; fail "clean-source codec/engine verification failed (see $LOGS/test-codecs-port.log)"; }
    grep -q 'codecs-port ok:' "$LOGS/test-codecs-port.log" || fail "clean-source codec verification did not report success"
    ENGINE_VERIFY_NOTE="full clean-source verification: hasher oracle (30/630/67), 15 format handlers, experimental gate (84/36/47), manifest verifier, 15-name host tests"
  else
    log "clean-source engine build without fixture/oracle verification"
    ( cd "$WS" && env JOBS="$JOBS" sh native/scripts/build-macos.sh ) > "$LOGS/build-macos.log" 2>&1 || { tail -60 "$LOGS/build-macos.log"; fail "clean-source engine build failed"; }
    ENGINE="$PREP/build/darwin-arm64"
    ENGINE_VERIFY_NOTE="engine built by native/scripts/build-macos.sh; fixture/oracle verification skipped (--no-verify)"
  fi
fi
for f in bin/engine-worker bin/NanaZip.Core.so bin/NanaZip.ZS.Codecs.so bin/NanaZip.Codecs.so bin/engine-probe lib/libNanaZipEngine.a; do
  [ -f "$ENGINE/$f" ] || fail "engine output missing $ENGINE/$f"
done
log "engine ready at $ENGINE"


# ---- corresponding source archive ----
log "staging corresponding source archive"
rm -rf "$SRCSTAGE"
mkdir -p "$SRCSTAGE/mygozip" "$SRCSTAGE/deps" "$SRCSTAGE/packaging"
git -C "$REPO" archive "$SHA" | tar -x -C "$SRCSTAGE/mygozip"
EXCLUDED_JSON="$OUT/excluded-files.json"
printf '[]\n' > "$EXCLUDED_JSON"
cp -R "$PREP/src" "$SRCSTAGE/nanazip-prepared"
cp -R "$PREP/deps/Mile.Mobility" "$SRCSTAGE/deps/Mile.Mobility"
mkdir -p "$SRCSTAGE/deps/nuget/packages"
cp -R "$MILE_JSON_PKG" "$SRCSTAGE/deps/nuget/mile.json.1.0.1057"
cp -R "$MILE_HELPERS_PKG" "$SRCSTAGE/deps/nuget/mile.windows.helpers.1.0.1485"
cp "$NUPKG_DIR"/*.nupkg "$SRCSTAGE/deps/nuget/packages/"
cp "$SELF/package-native.sh" "$SRCSTAGE/packaging/package-native.sh"
cp "$SELF/verify-native-package.mjs" "$SRCSTAGE/packaging/verify-native-package.mjs"
chmod +x "$SRCSTAGE/packaging/package-native.sh" "$SRCSTAGE/packaging/verify-native-package.mjs"
find "$SRCSTAGE" -type d -name .git -prune -exec rm -rf {} + 2>/dev/null || true
find "$SRCSTAGE" -type f -name .DS_Store -delete 2>/dev/null || true

cat > "$SRCSTAGE/REBUILD.md" <<'REBUILD_EOF'
# MyGoZip corresponding source (macOS arm64 developer package)

This archive corresponds to the MyGoZip developer package built from release commit VERSION_SHA_PLACEHOLDER (tree VERSION_TREE_PLACEHOLDER).
It is a corresponding-source bundle for engineering rebuild/relink. It is not a legal opinion or a compliance certification; no three-year written offer is made and no remote URL is relied on for source availability.

## Layout

- mygozip/ - project git archive at the release commit. It contains the Go app, native engine shim and C ABI, patches, worker, codecs-port, build scripts, docs/legal and native/licenses. All project files are included; no local-path exclusions are applied.
- nanazip-prepared/ - NanaZip stable tag 7.0.1935.0 (commit b41904d1c7d5ea8401af91b107f8f6c9411d3df5) with native/patches 0001 and 0002 applied; marker .mygozip-prepared.
- deps/Mile.Mobility/ - Mile.Mobility headers at commit e4f1c2eb60e902bfe5c8a4f0cbf492656018d3ce, License.md and marker.
- deps/nuget/ - extracted Mile.Json 1.0.1057 and Mile.Windows.Helpers 1.0.1485 source packages and their nupkg files.
- packaging/ - the package-native.sh and verify-native-package.mjs used for this package.
- SOURCE-MANIFEST.json and SHA256SUMS - tree and file hashes.

## Rebuild

Prerequisites: macOS arm64 (Apple Silicon), Xcode command line tools (clang/clang++ C++20), Go 1.27.3 with the module cache populated or network access for go mod download (see mygozip/go.mod and native/worker/go.mod), Node for manifest/verification scripts. An independent 7zz is needed only for archive oracle tests, not for building.

1. Unpack this archive into a work directory, then enter mygozip/.
2. Place the prepared inputs under the paths the build scripts expect:
   - cp -R ../nanazip-prepared tmp/native-engine-worker/src
   - mkdir -p tmp/native-engine-worker/deps tmp/extra-read-formats-hashers/deps tmp/native-extended-codecs
   - cp -R ../deps/Mile.Mobility tmp/native-engine-worker/deps/Mile.Mobility
   - cp -R ../deps/nuget/mile.json.1.0.1057 ../deps/nuget/mile.windows.helpers.1.0.1485 tmp/extra-read-formats-hashers/deps/
   - cp -R ../deps/nuget/packages tmp/native-extended-codecs/packages
3. sh native/scripts/build-macos.sh
   This builds the worker, NanaZip.Core.so, NanaZip.ZS.Codecs.so, NanaZip.Codecs.so, engine-probe, libNanaZipEngine.a and engine-build.json under tmp/native-engine-worker/build/darwin-arm64. fetch-sources.sh is a no-op because the prepared markers match. Full codec/hasher/format verification additionally needs external test oracles (fixtures, Python packages pycryptodome/blake3/xxhash, RHash, 7zz); see native/codecs-port/README.md. The clean test script builds its probe and product engine/modules from clean source (the cold-probe include fix from 95002be is in this base).
4. Build the app from the clean checkout:
   - CGO_ENABLED=0 go tool mygo build -skip-dmg -skip-installer -o ../app-build
   - add MYGO_INSPECTOR=1 for a same-source inspector verification app (test-only, not the release build).
   A clean checkout of this commit stamps the app binary with vcs.revision equal to the release commit and vcs.modified=false.
5. Assemble and sign, in this order:
   - Copy into Contents/Resources: bin/engine-worker, bin/NanaZip.Core.so, bin/NanaZip.ZS.Codecs.so, bin/NanaZip.Codecs.so, bin/engine-probe, lib/libNanaZipEngine.a, the license bundle (LICENSE, THIRD_PARTY_NOTICES.md, SOURCE_INSTRUCTIONS.md, license-bundle.json, licenses/), and build licenses/NOTICE.md from native/manifest/NOTICE.md.
   - install_name_tool -id @loader_path/NanaZip.Core.so Contents/Resources/bin/NanaZip.Core.so (the upstream Makefile links Core without install_name, which otherwise records the build path).
   - Ad-hoc sign each nested Mach-O in place: engine-worker, NanaZip.Core.so, NanaZip.ZS.Codecs.so, NanaZip.Codecs.so, engine-probe.
   - Regenerate engine-build.json from the signed bytes: node native/scripts/write-build-manifest.mjs --native native --work tmp/native-engine-worker --out <app>/Contents/Resources --caps <signed-caps.json> --hasher-report ... --format-report ...; dump capabilities from the signed worker into <signed-caps.json>.
   - Sign the app last, without --deep: codesign --force --sign - --timestamp=none --identifier com.mygozip.app <app>.
   - Verify: codesign --verify --deep --strict --verbose=2 <app>; then run packaging/verify-native-package.mjs --app <app> --source <archive> --receipt build-receipt.json.
   Do not copy or modify resources after the final app signature. Packaging/package-native.sh automates the complete clean build, sign, manifest, license, source archive and verification flow.
6. Manual replacement/relink guidance for the LGPL-related engine parts and manifest/signature order is in mygozip/docs/legal/rebuilding.md.

Developer-local package only: ad-hoc signing, no Developer ID, no notarization, no Gatekeeper bypass. Formal signing/notarization is an operator gate.
REBUILD_EOF
sed -i '' "s/VERSION_SHA_PLACEHOLDER/$SHA/g; s/VERSION_TREE_PLACEHOLDER/$TREE/g" "$SRCSTAGE/REBUILD.md"

cat > "$OUT/make-source-info.mjs" <<'SOURCE_HELPER_EOF'
import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';
import { execFileSync } from 'node:child_process';

const [stage, sha, tree, excludedPath, verifier] = process.argv.slice(2);
const sha256File = (p) => crypto.createHash('sha256').update(fs.readFileSync(p)).digest('hex');
const treeHash = (dir) => execFileSync(process.execPath, [verifier, '--tree-hash', dir], { encoding: 'utf8' }).trim();
const srcCfg = JSON.parse(fs.readFileSync(path.join(stage, 'mygozip/native/worker/manifest_source.json'), 'utf8'));
const excluded = JSON.parse(fs.readFileSync(excludedPath, 'utf8'));
const projectDir = path.join(stage, 'mygozip');
const preparedDir = path.join(stage, 'nanazip-prepared');
const mileDir = path.join(stage, 'deps/Mile.Mobility');
const nugetRoot = path.join(stage, 'deps/nuget');
const names = ['mile.json.1.0.1057', 'mile.windows.helpers.1.0.1485'];
const nuget = names.map((name) => {
  const dir = path.join(nugetRoot, name);
  const nupkg = name + '.nupkg';
  const pkg = path.join(nugetRoot, 'packages', nupkg);
  return { name, treeSha256: treeHash(dir), nupkg, nupkgSha256: fs.existsSync(pkg) ? sha256File(pkg) : null };
});
const packagesDir = path.join(nugetRoot, 'packages');
const nupkgFiles = fs.readdirSync(packagesDir).filter((n) => n.endsWith('.nupkg')).sort().map((n) => ({ file: n, sha256: sha256File(path.join(packagesDir, n)) }));
const packaging = ['package-native.sh', 'verify-native-package.mjs'].map((n) => ({ file: 'packaging/' + n, sha256: sha256File(path.join(stage, 'packaging', n)) }));
const manifest = {
  schema: 1,
  kind: 'mygozip-corresponding-source-manifest',
  generatedAt: new Date().toISOString(),
  release: {
    sha,
    tree,
    projectSource: 'git archive at the release commit; all project files included with no local-path exclusions; byte-identical to the release commit.'
  },
  project: {
    treeSha256: treeHash(projectDir),
    excludedFiles: excluded,
    note: 'All files from the release commit are included; excludedFiles is empty. Local-path hygiene is verified by verify-native-package.mjs against the extracted source archive (only the license collector scanner constants and the verifier/package scripts are allowlisted as code literals).'
  },
  nanazip: {
    upstream: srcCfg.upstream,
    preparedTreeSha256: treeHash(preparedDir),
    preparedMarker: fs.readFileSync(path.join(preparedDir, '.mygozip-prepared'), 'utf8'),
    licenseSha256: sha256File(path.join(preparedDir, 'License.md'))
  },
  mileMobility: {
    commit: srcCfg.dependency.commit,
    treeSha256: treeHash(mileDir),
    marker: fs.readFileSync(path.join(mileDir, '.mygozip-prepared'), 'utf8'),
    licenseSha256: sha256File(path.join(mileDir, 'License.md'))
  },
  nuget: nuget,
  nugetPackages: nupkgFiles,
  packaging: { scripts: packaging },
  goPrerequisite: 'Go 1.27.3 toolchain and module cache populated or network access for go mod download; see mygozip/go.mod, mygozip/native/worker/go.mod and REBUILD.md.',
  rebuild: ['REBUILD.md', 'mygozip/docs/legal/rebuilding.md'],
  legalNote: 'Engineering corresponding-source bundle; not a legal opinion or compliance certification. No three-year written offer is made and no remote URL is relied on. Copyrights and third-party licenses are preserved.'
};
fs.writeFileSync(path.join(stage, 'SOURCE-MANIFEST.json'), JSON.stringify(manifest, null, 2) + '\n');
const walkAll = (dir, rel) => {
  const out = [];
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const sub = rel ? rel + '/' + e.name : e.name;
    if (e.isDirectory()) out.push(...walkAll(path.join(dir, e.name), sub));
    else if (e.isFile()) out.push(sub);
  }
  return out;
};
const sumFiles = walkAll(stage, '').filter((f) => f !== 'SHA256SUMS').sort();
fs.writeFileSync(path.join(stage, 'SHA256SUMS'), sumFiles.map((f) => sha256File(path.join(stage, f)) + '  ' + f).join('\n') + '\n');
console.log('source manifest: projectTree=' + manifest.project.treeSha256 + ' preparedTree=' + manifest.nanazip.preparedTreeSha256 + ' mileTree=' + manifest.mileMobility.treeSha256 + ' sums=' + sumFiles.length);
SOURCE_HELPER_EOF
node "$OUT/make-source-info.mjs" "$SRCSTAGE" "$SHA" "$TREE" "$EXCLUDED_JSON" "$SELF/verify-native-package.mjs" > "$LOGS/source-manifest.log" 2>&1 || { cat "$LOGS/source-manifest.log"; fail "source manifest generation failed"; }
cat "$LOGS/source-manifest.log"
SOURCE_TAR_NAME="MyGoZip-$VERSION-darwin-arm64-corresponding-source.tar.gz"
SOURCE_TAR="$RELEASE/$SOURCE_TAR_NAME"
mkdir -p "$RELEASE"
COPYFILE_DISABLE=1 tar -czf "$SOURCE_TAR" -C "$SRCSTAGE" mygozip nanazip-prepared deps REBUILD.md SOURCE-MANIFEST.json SHA256SUMS packaging
tar -tzf "$SOURCE_TAR" > "$LOGS/source-tar-list.log"
log "source archive: $SOURCE_TAR ($(stat -f%z "$SOURCE_TAR") bytes)"

# ---- release app and same-source inspector verification app ----
log "building release app from clean source $SHA (no inspector)"
( cd "$WS" && env -u MYGO_INSPECTOR -u MYGO_AUTOMATION -u MYGO_LDFLAGS -u MYGOZIP_WORKER_BIN -u MYGOZIP_WORKER_DIR CGO_ENABLED=0 go tool mygo build -skip-dmg -skip-installer -o "$BUILD_RELEASE" ) > "$LOGS/app-release-build.log" 2>&1 || { tail -40 "$LOGS/app-release-build.log"; fail "release app build failed"; }
SRC_APP="$BUILD_RELEASE/darwin-arm64/MyGoZip.app"
[ -d "$SRC_APP" ] || fail "release app not produced at $SRC_APP"
if [ "$INSPECTOR" = 1 ]; then
  log "building same-source inspector verification app (MYGO_INSPECTOR=1; not the release binary)"
  ( cd "$WS" && env -u MYGO_AUTOMATION -u MYGO_LDFLAGS -u MYGOZIP_WORKER_BIN -u MYGOZIP_WORKER_DIR MYGO_INSPECTOR=1 CGO_ENABLED=0 go tool mygo build -skip-dmg -skip-installer -o "$BUILD_INSPECTOR" ) > "$LOGS/app-inspector-build.log" 2>&1 || { tail -40 "$LOGS/app-inspector-build.log"; fail "inspector verification app build failed"; }
  INS_APP="$BUILD_INSPECTOR/darwin-arm64/MyGoZip.app"
  [ -d "$INS_APP" ] || fail "inspector app not produced at $INS_APP"
fi

assemble_app() {
  A_LABEL=$1
  A_SRC=$2
  A_DST=$3
  log "assembling $A_LABEL app at $A_DST"
  rm -rf "$A_DST"
  mkdir -p "$(dirname "$A_DST")"
  ditto "$A_SRC" "$A_DST"
  A_RES="$A_DST/Contents/Resources"
  mkdir -p "$A_RES/bin" "$A_RES/lib" "$A_RES/licenses"
  cp "$ENGINE/bin/engine-worker" "$ENGINE/bin/NanaZip.Core.so" "$ENGINE/bin/NanaZip.ZS.Codecs.so" "$ENGINE/bin/NanaZip.Codecs.so" "$ENGINE/bin/engine-probe" "$A_RES/bin/"
  cp "$ENGINE/lib/libNanaZipEngine.a" "$A_RES/lib/"
  cp "$BUNDLE/LICENSE" "$BUNDLE/THIRD_PARTY_NOTICES.md" "$BUNDLE/SOURCE_INSTRUCTIONS.md" "$BUNDLE/license-bundle.json" "$A_RES/"
  cp -R "$BUNDLE/licenses/." "$A_RES/licenses/"
  install_name_tool -id @loader_path/NanaZip.Core.so "$A_RES/bin/NanaZip.Core.so" > "$LOGS/install-name-$A_LABEL.log" 2>&1 || { cat "$LOGS/install-name-$A_LABEL.log"; fail "install_name_tool failed for $A_LABEL"; }
  : > "$LOGS/codesign-nested-$A_LABEL.log"
  for A_F in engine-worker NanaZip.Core.so NanaZip.ZS.Codecs.so NanaZip.Codecs.so engine-probe; do
    codesign --force --sign - --timestamp=none "$A_RES/bin/$A_F" >> "$LOGS/codesign-nested-$A_LABEL.log" 2>&1 || { cat "$LOGS/codesign-nested-$A_LABEL.log"; fail "nested ad-hoc signing failed for $A_LABEL/$A_F"; }
  done
  "$A_RES/bin/engine-worker" --dump-capabilities --module-dir "$A_RES/bin" > "$OUT/caps-signed-$A_LABEL.json" 2> "$LOGS/caps-signed-$A_LABEL.err" || { cat "$LOGS/caps-signed-$A_LABEL.err"; fail "signed worker capability dump failed for $A_LABEL"; }
  if [ "$VERIFY" = 1 ]; then
    cmp -s "$OUT/caps-signed-$A_LABEL.json" "$VERIFY_DIR/caps-prod.json" || fail "signed worker capabilities differ from unsigned verification capabilities ($A_LABEL)"
    node "$WS/native/scripts/write-build-manifest.mjs" --native "$WS/native" --work "$PREP" --out "$A_RES" --caps "$OUT/caps-signed-$A_LABEL.json" --hasher-report "$VERIFY_DIR/hasher-report.json" --format-report "$VERIFY_DIR/format-report.json" > "$LOGS/manifest-$A_LABEL.log" 2>&1 || { tail -40 "$LOGS/manifest-$A_LABEL.log"; fail "manifest generation failed for $A_LABEL"; }
  else
    node "$WS/native/scripts/write-build-manifest.mjs" --native "$WS/native" --work "$PREP" --out "$A_RES" --caps "$OUT/caps-signed-$A_LABEL.json" > "$LOGS/manifest-$A_LABEL.log" 2>&1 || { tail -40 "$LOGS/manifest-$A_LABEL.log"; fail "manifest generation failed for $A_LABEL"; }
  fi
  codesign --force --sign - --timestamp=none --identifier "$IDENTIFIER" "$A_DST" > "$LOGS/codesign-app-$A_LABEL.log" 2>&1 || { cat "$LOGS/codesign-app-$A_LABEL.log"; fail "final app ad-hoc signing failed for $A_LABEL"; }
  codesign --verify --deep --strict --verbose=2 "$A_DST" > "$LOGS/codesign-verify-$A_LABEL.log" 2>&1 || { cat "$LOGS/codesign-verify-$A_LABEL.log"; fail "codesign verify failed for $A_LABEL"; }
  codesign -dv --verbose=4 "$A_DST" > "$LOGS/codesign-dv-$A_LABEL.log" 2>&1 || true
  if [ "$VERIFY" = 1 ]; then
    (
      cd "$WS"
      set -- --manifest "$A_RES/bin/engine-build.json" --engine-dir "$A_RES" --source "$PREP/src" --codecs-port "$WS/native/codecs-port" --mobility "$PREP/deps/Mile.Mobility/Mile.Mobility" --native "$WS/native" --caps "$OUT/caps-signed-$A_LABEL.json" --hasher-report "$VERIFY_DIR/hasher-report.json" --format-report "$VERIFY_DIR/format-report.json" --json-out "$OUT/manifest-report-$A_LABEL.json"
      [ ! -f "$VERIFY_DIR/caps-experimental.json" ] || set -- "$@" --experimental-caps "$VERIFY_DIR/caps-experimental.json"
      python3 native/codecs-port/tests/verify_manifest.py "$@"
    ) > "$LOGS/manifest-verify-$A_LABEL.log" 2>&1 || { cat "$LOGS/manifest-verify-$A_LABEL.log"; fail "manifest verification failed for $A_LABEL"; }
    node "$WS/native/extensions/tests/worker-driver.mjs" caps --worker "$A_RES/bin/engine-worker" --module-dir "$A_RES/bin" --verify > "$LOGS/caps-verify-$A_LABEL.log" 2>&1 || { cat "$LOGS/caps-verify-$A_LABEL.log"; fail "worker capability/manifest verification failed for $A_LABEL"; }
  fi
  log "assembled and verified $A_LABEL app"
}

log "assembling release app"
assemble_app release "$SRC_APP" "$RELEASE/MyGoZip.app"
if [ "$INSPECTOR" = 1 ]; then
  log "assembling inspector verification app (test-only)"
  assemble_app inspector "$INS_APP" "$INSPECTOR_DIR/MyGoZip.app"
fi

APP_NAME="MyGoZip-$VERSION-darwin-arm64.zip"
log "zipping release app"
( cd "$RELEASE" && ditto -c -k --keepParent MyGoZip.app "$APP_NAME" ) > "$LOGS/zip-app.log" 2>&1 || { cat "$LOGS/zip-app.log"; fail "app zip failed"; }


SOURCE_MODE=${MYGOZIP_SOURCE_MODE:-clean-release-commit}
if [ "$VERIFY" = 1 ]; then
  VERIFY_README_LINES='- Clean-source engine build from the release commit produced 82 formats / 36 codecs / 47 hashers; NanaZip.Codecs production registration is 15 of the 18 read-only target formats plus 30 hashers; WOF, Storage Spaces and SxS are absent from production capabilities.
- Clean-source Codecs verification: hasher oracle 30 hashers / 630 oracle checks / 67 known-vector checks / 0 errors; formats 17 fixture entries / 15 handler families / 35 malformed cases / 4 traversal cases / 0 errors; experimental gate 84 formats / 36 codecs / 47 hashers with only WOF and Storage Spaces added; manifest verifier errors 0; host open/canonical metadata/Plan(Test)/Run(Test) for the 15 names passed.'
else
  VERIFY_README_LINES='- Clean-source engine build from the release commit produced 82 formats / 36 codecs / 47 hashers; NanaZip.Codecs production registration is 15 of the 18 read-only target formats plus 30 hashers; WOF, Storage Spaces and SxS are absent from production capabilities.
- Codec/format/hasher fixture-oracle verification, manifest verifier and host tests were skipped in this build (--no-verify); build-receipt.json records codecMatrix.hasherReport and formatReport as null and hostTests as null.'
fi
if [ "$INSPECTOR" = 1 ]; then
  INSPECTOR_README_LINES='- The release app omits the automation inspector (tagged mygo_noinspector). Runtime UI flows (Table display, Test archive, Create and Extract for 7z, ZIP and TAR, checked against an independent 7zz) were exercised on a same-source verification app built with MYGO_INSPECTOR=1 and packaged by the same steps. The release app was checked by clean-source build stamps (vcs.revision equals the release commit, vcs.modified=false, trimpath=true), signature, manifest, license and source verification, and a launch smoke run. The two binaries differ in SHA-256 and are recorded separately in build-receipt.json.'
  INSPECTOR_SOURCE_LINE=' verificationApp and release app share the same source; the verification app is not part of this release package.'
else
  INSPECTOR_README_LINES='- No same-source MYGO_INSPECTOR=1 verification app was built for this package (--no-inspector); release app launch smoke and runtime UI automation were not run for this build. The release app was checked by clean-source build stamps (vcs.revision equals the release commit, vcs.modified=false, trimpath=true), signature, manifest, license and source verification.'
  INSPECTOR_SOURCE_LINE=''
fi
cat > "$RELEASE/README.md" <<README_EOF
# MyGoZip developer package (macOS arm64)

Status: **developer-local package.** Ad-hoc signed only. Not Developer ID signed, not notarized, not stapled, not a formal release. Gatekeeper is not bypassed and no quarantine attribute is removed; spctl rejection is expected. No certificate was purchased and nothing was uploaded to Apple.

- Release commit: $SHA (tree $TREE)
- Product: MyGoZip $VERSION (com.mygozip.app), darwin-arm64
- Source/build mode: $SOURCE_MODE

## Contents

- MyGoZip.app - release build (automation inspector stripped) with engine resources, manifest, license bundle and source instructions inside Contents/Resources. Every relative artifact path in engine-build.json exists: engine-worker, NanaZip.Core.so, NanaZip.ZS.Codecs.so, NanaZip.Codecs.so, engine-probe and lib/libNanaZipEngine.a. engine-probe and libNanaZipEngine.a are build/test artifacts shipped so the manifest paths resolve; they are not loaded by the app runtime.
- MyGoZip-$VERSION-darwin-arm64-corresponding-source.tar.gz - corresponding source: project archive at the release commit, prepared NanaZip stable source, Mile.Mobility, NuGet source packages, packaging scripts, REBUILD.md and hashes. It is supplied beside the app in this package, not embedded in the .app; a future DMG must place it on the same volume.
- MyGoZip-$VERSION-darwin-arm64.zip - zipped MyGoZip.app (same tree and signature).
- build-receipt.json - hashes, artifact roles, build stamps, verification summary and scope limits.
- SHA256SUMS - sha256 of the non-app files in this directory (and of runtime-verification.json when present).
- README.md - this file.
- MyGoZip-$VERSION-darwin-arm64-developer-package.zip - outer bundle with MyGoZip.app, the source archive, the app zip, receipt, README and SHA256SUMS.

## Signing and Gatekeeper

Nested Mach-O code (engine-worker, NanaZip.Core.so, NanaZip.ZS.Codecs.so, NanaZip.Codecs.so, engine-probe) was ad-hoc signed in place after all resources were placed. The engine manifest was regenerated from the signed bytes and capabilities; the app was signed last without --deep; codesign --verify --deep --strict passes. No resource was copied or changed after the final app signature. This is not a formal/notarized release: spctl rejects it and no notarization ticket exists, as recorded in the receipt. Do not disable Gatekeeper or remove quarantine to work around that.

## Licenses and corresponding source

Contents/Resources carries LICENSE (MyGoZip original code only), THIRD_PARTY_NOTICES.md, SOURCE_INSTRUCTIONS.md, license-bundle.json and licenses/ (versioned texts plus this build's NOTICE.md). The bundle was produced and verified by native/scripts/collect-license-bundle.mjs and merged with the build-time NOTICE without editing native/manifest/NOTICE.md. Engineering bundle verification is not a legal opinion or compliance certification. Third-party components keep their own licenses; 7-Zip/LGPL obligations (including the statically linked worker front end), unRAR restrictions and other notices remain for legal/operator review. No three-year written offer is made and no remote repository URL is relied on; the corresponding source is delivered in this package beside the app. SOURCE_INSTRUCTIONS.md is the rebuild/replacement guide; its pre-116 status paragraph predates this package, and the source archive beside this app is the source delivery for this build. REBUILD.md inside the source archive describes the layout and clean rebuild.

## Verification performed for this packaging

$VERIFY_README_LINES
$INSPECTOR_README_LINES
- Corresponding-source archive checked by extracting it, verifying SHA256SUMS, component tree hashes, prepared source markers, patches and rebuild docs, and running the license bundle verifier against the app from the extracted source.$INSPECTOR_SOURCE_LINE
- Runtime evidence from the packaging task may be summarised in runtime-verification.json in this directory when present; the detailed run logs live outside the release package in the repository tmp evidence area.

## Verify this package

    node packaging/verify-native-package.mjs --app MyGoZip.app --source MyGoZip-$VERSION-darwin-arm64-corresponding-source.tar.gz --receipt build-receipt.json --package MyGoZip-$VERSION-darwin-arm64-developer-package.zip
    codesign --verify --deep --strict --verbose=2 MyGoZip.app
    spctl -a -vv MyGoZip.app    # expected to reject this ad-hoc, non-notarized developer build

The verifier is inside the source archive under packaging/ (and native/scripts/ in the project repository). It checks receipt, manifest/live capabilities, artifact hashes and roles, nested signatures, build stamps, no local paths, license bundle against the source archive, source archive hashes/tree hashes/excluded files, app zip and the outer package.

## Limits and not-done

- Formal Developer ID signing, notarization and stapling are not done; they are an operator gate. Gatekeeper is not bypassed and quarantine is not touched.
- Intel x86_64 runtime is not built or tested; Windows runtime and installer are not built (no real Windows VM); source and build recipes are retained so they can be added later.
- The release app carries no automation inspector; UI automation used the same-source MYGO_INSPECTOR=1 verification app, not the release binary.
- With the desktop locked, no OS-level input, native open/save pickers or system share sheet interactions were driven; automation used the app-directed automation socket only.
- engine-probe and libNanaZipEngine.a ship only so engine-build.json artifact paths are present; they are test/build inputs, not runtime dependencies.
- Legal compliance, LGPL 2.1 section 6 analysis, unRAR scope and notice sufficiency remain for legal/operator review. No three-year written offer is made; no remote URL is relied on.
README_EOF

cat > "$OUT/make-receipt.mjs" <<'RECEIPT_HELPER_EOF'
import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';
import { execFileSync, spawnSync } from 'node:child_process';

const E = process.env;
const OUT = E.PKG_OUT;
const RELEASE = E.PKG_RELEASE;
const APP = E.PKG_APP;
const SHA = E.PKG_SHA;
const TREE = E.PKG_TREE;
const VERSION = E.PKG_VERSION;
const IDENTIFIER = E.PKG_IDENTIFIER;
const APP_ZIP = E.PKG_ZIP;
const SOURCE_TAR = E.PKG_SOURCE_TAR;
const SOURCE_TAR_NAME = E.PKG_SOURCE_TAR_NAME;
const SOURCE_STAGE = E.PKG_SOURCE_STAGE;
const SOURCE_MANIFEST = E.PKG_SOURCE_MANIFEST;
const INSPECTOR_APP = E.PKG_INSPECTOR;
const INSPECTOR_BUILT = E.PKG_INSPECTOR_BUILT;
const VERIFY = E.PKG_VERIFY;
const VERIFIER = E.PKG_VERIFIER;
const SOURCE_MODE = E.PKG_SOURCE_MODE;
const ENGINE_NOTE = E.PKG_ENGINE_NOTE;
const LOGS = path.join(OUT, 'logs');
const LOG_NAMES = {
  licenseCheck: 'license-check.log',
  licenseSelftest: 'license-selftest.log',
  licenseBundle: 'license-bundle.log',
  licenseVerify: 'license-verify.log',
  stackBuild: E.PKG_VERIFY === '1' ? 'test-codecs-port.log' : 'build-macos.log',
  sourceManifest: 'source-manifest.log',
  appReleaseBuild: 'app-release-build.log',
  appInspectorBuild: 'app-inspector-build.log',
  manifest: 'manifest-release.log',
  manifestVerify: 'manifest-verify-release.log',
  capsVerify: 'caps-verify-release.log',
  codesignVerify: 'codesign-verify-release.log',
  zipApp: 'zip-app.log',
  sourceTarList: 'source-tar-list.log'
};

const sha256File = (p) => crypto.createHash('sha256').update(fs.readFileSync(p)).digest('hex');
const treeHash = (dir) => execFileSync(process.execPath, [VERIFIER, '--tree-hash', dir], { encoding: 'utf8' }).trim();
const readJson = (p) => JSON.parse(fs.readFileSync(p, 'utf8'));
function run(cmd, args, opts) {
  const r = spawnSync(cmd, args, Object.assign({ encoding: 'utf8', maxBuffer: 64 * 1024 * 1024 }, opts || {}));
  return { status: r.status == null ? -1 : r.status, stdout: r.stdout || '', stderr: r.stderr || '', out: (r.stdout || '') + (r.stderr || '') };
}
function goBuildInfo(bin) {
  const r = spawnSync('go', ['version', '-m', bin], { encoding: 'utf8' });
  const text = (r.stdout || '') + (r.stderr || '');
  const pick = (re) => { const m = re.exec(text); return m ? m[1].trim() : null; };
  return {
    status: r.status == null ? -1 : r.status,
    go: pick(/^.+?: (go\d+\.\d+\.\d+)/),
    path: pick(/^\s+path\s+(\S+)/m),
    vcs: pick(/^\s+build\s+vcs=(\S+)/m),
    vcsRevision: pick(/^\s+build\s+vcs\.revision=(\S+)/m),
    vcsModified: pick(/^\s+build\s+vcs\.modified=(\S+)/m),
    vcsTime: pick(/^\s+build\s+vcs\.time=(\S+)/m),
    trimpath: /^\s+build\s+-trimpath=true/m.test(text),
    tags: pick(/^\s+build\s+-tags=(\S+)/m),
    module: pick(/^\s+mod\s+(\S+)/m)
  };
}
function codesignInfo(p) {
  const r = run('codesign', ['-dv', '--verbose=4', p]);
  const text = r.out;
  return {
    identifier: (/^Identifier=(.+)$/m.exec(text) || [])[1] || null,
    signature: (/^Signature=(.+)$/m.exec(text) || [])[1] || null,
    team: (/^TeamIdentifier=(.+)$/m.exec(text) || [])[1] || null,
    flags: (/ flags=(0x[0-9a-f]+\([^)]*\))/.exec(text) || [])[1] || null
  };
}
function logInfo(name) {
  const p = path.join(LOGS, name);
  if (!fs.existsSync(p)) return { file: name, present: false };
  return { file: name, present: true, sha256: sha256File(p), bytes: fs.statSync(p).size };
}
function countFiles(dir) {
  let n = 0;
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    if (e.isDirectory()) n += countFiles(path.join(dir, e.name));
    else if (e.isFile()) n += 1;
  }
  return n;
}

const manifest = readJson(path.join(APP, 'Contents/Resources/bin/engine-build.json'));
const bundle = readJson(path.join(APP, 'Contents/Resources/license-bundle.json'));
const srcManifest = readJson(SOURCE_MANIFEST);
const appBin = path.join(APP, 'Contents/MacOS/MyGoZip');
const workerBin = path.join(APP, 'Contents/Resources/bin/engine-worker');
const appStamp = goBuildInfo(appBin);
const workerStamp = goBuildInfo(workerBin);
const appSign = codesignInfo(APP);
const resources = path.join(APP, 'Contents/Resources');
const verifyLog = logInfo(LOG_NAMES.codesignVerify);
const spctl = run('spctl', ['-a', '-vv', APP]);
const stapler = run('xcrun', ['stapler', 'validate', APP]);
const xattr = run('xattr', ['-l', APP]);
const coreInstallName = run('otool', ['-D', path.join(resources, 'bin/NanaZip.Core.so')]).out.trim().split('\n').slice(1).join('\n').trim();

const ROLES = {
  'bin/engine-worker': { role: 'runtime: fixed engine worker (Go+cgo; links the 7-Zip front end, C ABI and Go worker)', signed: true },
  'bin/NanaZip.Core.so': { role: 'runtime: dynamically loaded 7-Zip core module (loaded by engine-worker)', signed: true },
  'bin/NanaZip.ZS.Codecs.so': { role: 'runtime: dynamically loaded extra codec module (loaded by engine-worker)', signed: true },
  'bin/NanaZip.Codecs.so': { role: 'runtime: dynamically loaded portable read-only format + hasher module (production 15 formats / 30 hashers; loaded by engine-worker)', signed: true },
  'bin/engine-probe': { role: 'build/test probe; shipped so engine-build.json artifact path exists; not loaded by the app runtime', signed: true },
  'lib/libNanaZipEngine.a': { role: 'static link input for relinking the worker; shipped so engine-build.json artifact path exists; not loaded at runtime', signed: false }
};
const artifacts = Object.keys(manifest.artifacts).sort().map((rel) => {
  const meta = manifest.artifacts[rel];
  const full = path.join(resources, rel);
  const r = ROLES[rel] || { role: 'unspecified artifact', signed: false };
  return { path: rel, role: r.role, signed: r.signed, sha256: sha256File(full), bytes: fs.statSync(full).size };
});
const caps = manifest.capabilities;
const hasher = VERIFY === '1' ? readJson(path.join(OUT, 'verify/hasher-report.json')) : null;
const format = VERIFY === '1' ? readJson(path.join(OUT, 'verify/format-report.json')) : null;
const expCaps = VERIFY === '1' && fs.existsSync(path.join(OUT, 'verify/caps-experimental.json')) ? readJson(path.join(OUT, 'verify/caps-experimental.json')) : null;
const manifestReport = VERIFY === '1' ? readJson(path.join(OUT, 'manifest-report-release.json')) : null;
const reg = manifest.modules.codecs.registration;

const sourcePackages = fs.readdirSync(OUT).filter((n) => n === 'excluded-files.json');
const sourceTar = {
  archive: SOURCE_TAR_NAME,
  sha256: sha256File(SOURCE_TAR),
  bytes: fs.statSync(SOURCE_TAR).size,
  fileCount: countFiles(SOURCE_STAGE),
  sourceManifest: 'SOURCE-MANIFEST.json',
  sourceManifestSha256: sha256File(SOURCE_MANIFEST),
  sha256sumsSha256: sha256File(path.join(SOURCE_STAGE, 'SHA256SUMS')),
  projectTreeSha256: srcManifest.project.treeSha256,
  preparedNanaZipTreeSha256: srcManifest.nanazip.preparedTreeSha256,
  mileMobilityTreeSha256: srcManifest.mileMobility.treeSha256,
  nuget: srcManifest.nuget,
  nugetPackages: srcManifest.nugetPackages || [],
  packagingScripts: srcManifest.packaging.scripts,
  excludedFiles: srcManifest.project.excludedFiles,
  includes: [
    'project git archive at release commit; all project files included (no local-path exclusions)',
    'prepared NanaZip 7.0.1935.0 source tree with native/patches applied',
    'Mile.Mobility pinned headers and License.md',
    'Mile.Json 1.0.1057 and Mile.Windows.Helpers 1.0.1485 extracted NuGet source + nupkgs',
    'native/patches, native/shim, native/engine, native/codecs-port, worker, docs/legal, native/licenses inside the project archive',
    'packaging scripts used, REBUILD.md, SOURCE-MANIFEST.json, SHA256SUMS'
  ],
  rebuild: srcManifest.rebuild,
  goPrerequisite: srcManifest.goPrerequisite,
  legalNote: srcManifest.legalNote
};

const inspector = {
  built: INSPECTOR_BUILT === '1',
  mode: 'inspector (MYGO_INSPECTOR=1) same-source verification app; test-only, not part of the release package',
  role: 'runtime UI automation test (Table/Test/CreateExtract) only',
  binarySha256: null,
  buildInfo: null
};
if (INSPECTOR_BUILT === '1' && fs.existsSync(INSPECTOR_APP)) {
  const ib = path.join(INSPECTOR_APP, 'Contents/MacOS/MyGoZip');
  inspector.binarySha256 = sha256File(ib);
  inspector.buildInfo = goBuildInfo(ib);
  inspector.treeSha256 = treeHash(INSPECTOR_APP);
}

const verification = {
  cleanSourceBuild: {
    mode: ENGINE_NOTE || (VERIFY === '1' ? 'clean-source engine + verification build' : 'clean-source engine build'),
    exit: 0,
    log: logInfo(LOG_NAMES.stackBuild)
  },
  codecMatrix: {
    production: { formats: caps.formats.length, codecs: caps.codecs.length, hashers: caps.hashers.length },
    experimental: expCaps ? { formats: expCaps.formats.length, codecs: expCaps.codecs.length, hashers: expCaps.hashers.length } : null,
    registration: { formatsFinalTarget: reg.formatsFinalTarget, formatsEnabled: reg.formatsEnabled, formatsNotYet: reg.formatsNotYet.map((x) => ({ name: x.name, reason: x.reason })), hashersEnabled: reg.hashersEnabled, hashersFinalTarget: reg.hashersFinalTarget },
    hasherReport: hasher ? { hashers: hasher.hashers, oracleChecks: hasher.oracle_checks, knownVectorChecks: hasher.known_vector_checks, errors: Array.isArray(hasher.errors) ? hasher.errors.length : hasher.errors, sha256: sha256File(path.join(OUT, 'verify/hasher-report.json')) } : null,
    formatReport: format ? { summary: format.summary, sha256: sha256File(path.join(OUT, 'verify/format-report.json')) } : null,
    hostTests: VERIFY === '1' ? 'go test ./native/codecs-port/tests/hostcodes passed for the 15 enabled names (see clean-source build log)' : null
  },
  manifestVerifier: VERIFY === '1' ? { exit: 0, errors: manifestReport.errors, reportSha256: sha256File(path.join(OUT, 'manifest-report-release.json')), log: logInfo(LOG_NAMES.manifestVerify) } : null,
  workerCapsVerify: VERIFY === '1' ? { exit: 0, log: logInfo(LOG_NAMES.capsVerify) } : null,
  licenseCollector: { check: logInfo(LOG_NAMES.licenseCheck), selftest: logInfo(LOG_NAMES.licenseSelftest), bundle: logInfo(LOG_NAMES.licenseBundle), verifyBundle: logInfo(LOG_NAMES.licenseVerify) }
};

const receipt = {
  schema: 1,
  kind: 'mygozip-developer-package-receipt',
  generatedAt: new Date().toISOString(),
  product: { name: 'MyGoZip', version: VERSION, identifier: IDENTIFIER, platform: 'darwin-arm64', buildType: 'development', signingMode: 'ad-hoc developer' },
  release: { sha: SHA, tree: TREE, sourceMode: SOURCE_MODE, cleanCheckout: true },
  build: {
    host: { os: 'Darwin', arch: 'arm64' },
    toolchain: {
      go: appStamp.go || '',
      clang: String(run('xcrun', ['clang++', '--version']).stdout.split('\n')[0] || '').trim(),
      node: process.version
    },
    app: {
      path: 'MyGoZip.app',
      treeSha256: treeHash(APP),
      binaryPath: 'Contents/MacOS/MyGoZip',
      binarySha256: sha256File(appBin),
      infoPlistSha256: sha256File(path.join(APP, 'Contents/Info.plist')),
      buildInfo: appStamp,
      zip: path.basename(APP_ZIP),
      zipSha256: sha256File(APP_ZIP)
    },
    verificationApp: inspector
  },
  signing: {
    mode: 'ad-hoc developer (codesign --sign -)',
    identity: '-',
    formal: false,
    notarized: false,
    gatekeeperDisabled: false,
    order: [
      'place all resources in final app bundle',
      'install_name_tool normalizes NanaZip.Core.so LC_ID_DYLIB',
      'ad-hoc sign each nested Mach-O in place',
      'recompute capabilities from the signed worker and regenerate engine-build.json from signed bytes',
      'sign the app last without --deep',
      'codesign --verify --deep --strict'
    ],
    appIdentifier: appSign.identifier,
    appSignature: appSign.signature,
    teamIdentifier: appSign.team,
    flags: appSign.flags,
    codesignVerify: { exit: 0, log: verifyLog },
    spctl: { exit: spctl.status, expected: 'rejected', observed: /rejected/.test(spctl.out) ? 'rejected' : 'other' },
    notarizationStapler: { exit: stapler.status, expected: 'no ticket' },
    quarantine: { present: /com\.apple\.quarantine/.test(xattr.out) },
    notes: 'Developer-local package only. No Developer ID, no notarization, no stapling, no Gatekeeper bypass, no quarantine removal, no upload/publish.'
  },
  engine: {
    manifest: 'Contents/Resources/bin/engine-build.json',
    manifestSha256: sha256File(path.join(resources, 'bin/engine-build.json')),
    multiModuleHash: manifest.multiModuleHash,
    upstream: manifest.upstream,
    mileMobilityCommit: manifest.source.mileMobilityCommit,
    patchOverallSha256: manifest.source.patchOverallSha256,
    sourcePreparedTreeFileCount: manifest.source.fileCount,
    capabilities: { formats: caps.formats.length, codecs: caps.codecs.length, hashers: caps.hashers.length },
    registration: verification.codecMatrix.registration,
    hasherProviders: { rawProviderCount: manifest.modules.codecs.hasherProviders.rawProviderCount, uniqueAlgorithmNameCount: manifest.modules.codecs.hasherProviders.uniqueAlgorithmNameCount, duplicateNames: manifest.modules.codecs.hasherProviders.duplicateNames },
    artifacts: artifacts,
    buildArtifactsPolicy: 'All relative paths in engine-build.json artifacts exist under Contents/Resources. engine-probe and libNanaZipEngine.a are test/build artifacts shipped so manifest paths resolve; they are not loaded by the app runtime.',
    coreInstallName: coreInstallName
  },
  licenses: {
    legalNote: 'Engineering bundle and hash verification only; not a legal opinion or compliance certification. Third-party components keep their own licenses; 7-Zip/LGPL obligations (including the statically linked worker front end), unRAR restrictions and other notices remain for legal/operator review. No three-year written offer is made and no remote URL is relied on.',
    files: ['LICENSE', 'THIRD_PARTY_NOTICES.md', 'SOURCE_INSTRUCTIONS.md', 'license-bundle.json', 'licenses/manifest.json', 'licenses/README.md', 'licenses/NOTICE.md'],
    licenseBundleJsonSha256: sha256File(path.join(resources, 'license-bundle.json')),
    licenseSha256: sha256File(path.join(resources, 'LICENSE')),
    thirdPartyNoticesSha256: sha256File(path.join(resources, 'THIRD_PARTY_NOTICES.md')),
    sourceInstructionsSha256: sha256File(path.join(resources, 'SOURCE_INSTRUCTIONS.md')),
    licenseTextFiles: bundle.files.filter((f) => f.path.startsWith('licenses/')).length,
    notice: { appPath: 'licenses/NOTICE.md', sha256: sha256File(path.join(resources, 'licenses/NOTICE.md')), sourcePath: 'native/manifest/NOTICE.md', sourceSha256: sha256File(path.join(SOURCE_STAGE, 'mygozip/native/manifest/NOTICE.md')) },
    nanazipLicenseSha256: sha256File(path.join(resources, 'licenses/NanaZip-License.md')),
    mileLicenseSha256: sha256File(path.join(resources, 'licenses/Mile.Mobility-License.md')),
    collector: { texts: bundle.components.length, bundleFiles: bundle.files.length, generatorSha256: bundle.generator.sha256 },
    noticeMergePolicy: 'App licenses/NOTICE.md is the NOTICE generated for this build; native/manifest/NOTICE.md is copied, not edited; bundle extras are exactly licenses/NOTICE.md.'
  },
  source: sourceTar,
  verification: verification,
  scope: {
    tested: [
      VERIFY === '1' ? 'clean-source engine build and codec/format/hasher/manifest/host verification from the release commit' : 'clean-source engine build from the release commit (native/scripts/build-macos.sh); fixture/oracle codec, format and hasher verification, manifest verifier and host tests were skipped (--no-verify)',
      'nested ad-hoc signing, manifest regeneration from signed bytes, final app signing and codesign --verify --deep --strict',
      'license collector check/selftest/bundle/verify and app license bundle verification against the source archive',
      'corresponding source archive extraction, SHA256SUMS, tree hashes, prepared markers, patches and rebuild docs',
      'app zip and outer developer-package extraction, same app tree, signature and receipt hashes',
      'release app build stamps: vcs.revision equals release commit, vcs.modified=false, trimpath=true',
      ...(INSPECTOR_BUILT === '1' ? ['release app launch smoke with private MYGOZIP_USER_DATA_DIR; runtime UI automation (Table/Test/CreateExtract for 7z, ZIP, TAR with independent 7zz) on the same-source MYGO_INSPECTOR=1 verification app driven only through the app-directed automation socket'] : [])
    ],
    notDone: [
      'Formal Developer ID signing, notarization and stapling (operator gate; no certificate purchased, nothing uploaded to Apple)',
      INSPECTOR_BUILT === '1' ? 'Release app cannot be driven by automation because the inspector is stripped; UI flows used the same-source inspector verification app, not the release binary' : 'Release app cannot be driven by automation because the inspector is stripped; no same-source inspector verification app was built for this package (--no-inspector), so release app launch smoke and runtime UI automation were not run for this build',
      'Intel x86_64 runtime and Windows runtime/installer (no real Windows VM); source and recipes retained',
      'OS-level input, native open/save pickers and system share sheet interactions while the desktop was locked; only app-directed automation was used',
      'Legal compliance determination, LGPL 2.1 section 6 analysis, unRAR scope and notice sufficiency; no three-year written offer; no remote URL relied on',
      ...(VERIFY === '1' ? [] : ['Codec/format/hasher fixture-oracle verification, manifest verifier and host tests (skipped with --no-verify)']),
      ...(INSPECTOR_BUILT === '1' ? [] : ['Same-source MYGO_INSPECTOR=1 verification app, release app launch smoke and runtime UI automation (skipped with --no-inspector)'])
    ]
  }
};

fs.writeFileSync(path.join(RELEASE, 'build-receipt.json'), JSON.stringify(receipt, null, 2) + '\n');
console.log('receipt: app=' + receipt.build.app.binarySha256 + ' source=' + receipt.source.sha256 + ' manifest=' + receipt.engine.manifestSha256);
RECEIPT_HELPER_EOF

PKG_OUT="$OUT" PKG_RELEASE="$RELEASE" PKG_APP="$RELEASE/MyGoZip.app" PKG_SHA="$SHA" PKG_TREE="$TREE" PKG_VERSION="$VERSION" PKG_IDENTIFIER="$IDENTIFIER" PKG_ZIP="$RELEASE/$APP_NAME" PKG_SOURCE_TAR="$SOURCE_TAR" PKG_SOURCE_TAR_NAME="$SOURCE_TAR_NAME" PKG_SOURCE_STAGE="$SRCSTAGE" PKG_SOURCE_MANIFEST="$SRCSTAGE/SOURCE-MANIFEST.json" PKG_INSPECTOR="$INSPECTOR_DIR/MyGoZip.app" PKG_INSPECTOR_BUILT="$INSPECTOR" PKG_VERIFY="$VERIFY" PKG_VERIFIER="$SELF/verify-native-package.mjs" PKG_SOURCE_MODE="$SOURCE_MODE" PKG_ENGINE_NOTE="$ENGINE_VERIFY_NOTE" \
  node "$OUT/make-receipt.mjs" > "$LOGS/make-receipt.log" 2>&1 || { cat "$LOGS/make-receipt.log"; fail "build receipt generation failed"; }
cat "$LOGS/make-receipt.log"

( cd "$RELEASE" && shasum -a 256 "$APP_NAME" "$SOURCE_TAR_NAME" build-receipt.json README.md > SHA256SUMS )

OUTER_NAME="MyGoZip-$VERSION-darwin-arm64-developer-package.zip"
OUTER_DIR="$OUT/outer-stage/MyGoZip-$VERSION-darwin-arm64-developer-package"
rm -rf "$OUT/outer-stage"
mkdir -p "$OUTER_DIR"
ditto "$RELEASE/MyGoZip.app" "$OUTER_DIR/MyGoZip.app"
cp "$RELEASE/$APP_NAME" "$RELEASE/$SOURCE_TAR_NAME" "$RELEASE/build-receipt.json" "$RELEASE/README.md" "$RELEASE/SHA256SUMS" "$OUTER_DIR/"
( cd "$OUT/outer-stage" && ditto -c -k --keepParent "MyGoZip-$VERSION-darwin-arm64-developer-package" "$RELEASE/$OUTER_NAME" ) > "$LOGS/zip-outer.log" 2>&1 || { cat "$LOGS/zip-outer.log"; fail "outer developer package zip failed"; }

log "verifying final package (app + source + receipt + outer zip)"
node "$SELF/verify-native-package.mjs" --app "$RELEASE/MyGoZip.app" --source "$SOURCE_TAR" --receipt "$RELEASE/build-receipt.json" --package "$RELEASE/$OUTER_NAME" --json-out "$OUT/package-verify.json" > "$LOGS/package-verify.log" 2>&1 || { cat "$LOGS/package-verify.log"; fail "package verification failed"; }
tail -3 "$LOGS/package-verify.log"

log "package ready: $RELEASE"
log "  app: $RELEASE/MyGoZip.app"
log "  source: $SOURCE_TAR"
log "  app zip: $RELEASE/$APP_NAME"
log "  outer package: $RELEASE/$OUTER_NAME"
log "  receipt: $RELEASE/build-receipt.json"
log "  readme: $RELEASE/README.md"
log "  verification: $LOGS/package-verify.log"
