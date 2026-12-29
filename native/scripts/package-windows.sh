#!/usr/bin/env bash
# Builds the Windows x64 release package MyGoZip-<version>-windows-x64.zip from a
# clean checkout of this repository.
#
# The package contains MyGoZip.exe (built with `go tool mygo build -platform
# windows/amd64 -skip-installer`), the pure-Go COM engine worker
# (engine-worker.exe), the pinned official NanaZip 7.0.1935.0 x64 Core DLLs
# (NanaZip.Core.dll, NanaZip.Codecs.dll, K7Base.dll), engine-build.json, the
# runtime licenses, the repository license bundle, source/rebuild notes and
# SHA256SUMS.
#
# What it does, in order:
#   1. makes sure node_modules/mygo-cli exists: mygo.config.ts imports
#      defineConfig from mygo-cli, which a clean checkout does not have. When
#      it is missing the script runs `bun install --frozen-lockfile` if Bun is
#      available and fails with a clear message otherwise;
#   2. fetches the pinned official x64 MSIX (fetch-windows-release-deps.sh) and
#      verifies the pinned hashes; never the source-built win-experiment Core;
#   3. builds native/worker as engine-worker.exe (CGO_ENABLED=0, GOOS=windows,
#      GOARCH=amd64, -trimpath) and stages it beside the Core DLLs;
#   4. writes the basic engine-build.json (write-windows-manifest.mjs, origin
#      official-msix-amd64, adapter readOnly), dumps the live capabilities from
#      the worker itself (Wine off Windows, native on Windows) and merges the
#      full host-Hello fields (source/patches/artifacts/capabilities);
#   5. stages resources/windows-amd64/bin (which mygo installs next to the
#      executable as bin/), builds MyGoZip.exe with mygo, and removes the
#      staged resources again;
#   6. assembles the zip, SHA256SUMS, an outer .sha256 and prints PE info.
#
# The Windows host write gate is closed, so the adapter is readOnly
# (inspect/test only). The build is unsigned: no Authenticode, installer or
# MSIX.
#
# Requires Go 1.27.3, Node.js 22.6 or later, Bun (to install the locked Node
# dependencies when node_modules/mygo-cli is missing), Python 3, and network
# access to github.com and the npm registry on a clean checkout.
#
# All private state stays under --work (default tmp/volce-release-windows/work)
# and --out (default tmp/volce-release-windows/out). HOME/TMPDIR/GOCACHE/GOPATH
# are private to --work; GOMODCACHE is the caller's shared cache.
#
# usage: native/scripts/package-windows.sh [--out DIR] [--work DIR]
#                                        [--core-dir DIR] [--commit SHA]
#   --out DIR       where MyGoZip-<version>-windows-x64.zip and its .sha256
#                   are written (default tmp/volce-release-windows/out)
#   --work DIR      private build directory (default tmp/volce-release-windows/work)
#   --core-dir DIR  already fetched official x64 dir (3 DLLs + licenses/);
#                   skips the download, hashes are still checked by
#                   write-windows-manifest.mjs
#   --commit SHA    source commit recorded in SOURCE_INSTRUCTIONS.md
#                   (default: git rev-parse HEAD, else "unknown")
set -euo pipefail

HERE=$(CDPATH= cd -- "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(CDPATH= cd -- "$HERE/../.." && pwd)

OUT="$ROOT/tmp/volce-release-windows/out"
WORK="$ROOT/tmp/volce-release-windows/work"
CORE_DIR=""
COMMIT=""
while [ $# -gt 0 ]; do
  case "$1" in
    --out) [ $# -ge 2 ] || { echo "package-windows: --out needs a value" >&2; exit 2; }; OUT=$2; shift 2 ;;
    --work) [ $# -ge 2 ] || { echo "package-windows: --work needs a value" >&2; exit 2; }; WORK=$2; shift 2 ;;
    --core-dir) [ $# -ge 2 ] || { echo "package-windows: --core-dir needs a value" >&2; exit 2; }; CORE_DIR=$2; shift 2 ;;
    --commit) [ $# -ge 2 ] || { echo "package-windows: --commit needs a value" >&2; exit 2; }; COMMIT=$2; shift 2 ;;
    -h|--help) sed -n '2,51p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "package-windows: unknown argument: $1" >&2; exit 2 ;;
  esac
done
case "$OUT" in /*) ;; *) OUT="$ROOT/$OUT" ;; esac
case "$WORK" in /*) ;; *) WORK="$ROOT/$WORK" ;; esac
if [ -n "$CORE_DIR" ]; then case "$CORE_DIR" in /*) ;; *) CORE_DIR="$ROOT/$CORE_DIR" ;; esac; fi

die() { echo "package-windows: $*" >&2; exit 1; }
say() { echo "== $* =="; }

VERSION=$(sed -n 's/^[[:space:]]*version:[[:space:]]*"\([^"]*\)".*/\1/p' "$ROOT/mygo.config.ts" | head -n 1)
[ -n "$VERSION" ] || die "can't read the version from mygo.config.ts"
[ -f "$ROOT/resources/icon.png" ] || die "missing resources/icon.png"
[ -f "$ROOT/LICENSE" ] || die "missing LICENSE"
[ -f "$ROOT/THIRD_PARTY_NOTICES.md" ] || die "missing THIRD_PARTY_NOTICES.md"

PY=${PYTHON:-}
if [ -z "$PY" ]; then
  if command -v python3 >/dev/null 2>&1; then PY=python3
  elif command -v python >/dev/null 2>&1; then PY=python
  else die "Python 3 is required (zip, SHA256SUMS and manifest merge)"
  fi
fi
command -v node >/dev/null 2>&1 || die "Node.js is required (write-windows-manifest.mjs and mygo.config.ts)"
command -v go >/dev/null 2>&1 || die "Go 1.27.3 is required"

if [ -z "$COMMIT" ]; then
  COMMIT=$(git -C "$ROOT" rev-parse HEAD 2>/dev/null || true)
  [ -n "$COMMIT" ] || COMMIT=unknown
fi

case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*) IS_WINDOWS=1 ;;
  *) IS_WINDOWS=0 ;;
esac

say "environment"
go version
node --version
"$PY" --version
echo "root=$ROOT version=$VERSION commit=$COMMIT windows=$IS_WINDOWS"

# mygo.config.ts imports defineConfig from mygo-cli, which a clean checkout
# does not have. Node resolves node_modules upward, so a clean tree inside a
# parent that has node_modules can hide the missing dependency; check the
# repository root explicitly and install the locked dependencies with Bun.
if [ ! -d "$ROOT/node_modules/mygo-cli" ]; then
  if command -v bun >/dev/null 2>&1; then
    say "installing locked Node dependencies (bun install --frozen-lockfile)"
    ( cd "$ROOT" && bun install --frozen-lockfile )
  else
    die "node_modules/mygo-cli is missing and Bun is not available; install Bun and run 'bun install --frozen-lockfile' in the repository root"
  fi
fi
[ -d "$ROOT/node_modules/mygo-cli" ] || die "node_modules/mygo-cli is still missing after bun install"

SHARED_GOMODCACHE=${GOMODCACHE:-$(go env GOMODCACHE)}
rm -rf "$WORK"
mkdir -p "$WORK/home" "$WORK/tmp" "$WORK/gocache" "$WORK/gopath" "$WORK/logs" "$WORK/build" "$WORK/module/bin/licenses" "$WORK/app" "$WORK/dist" "$WORK/wine"
export HOME="$WORK/home"
export TMPDIR="$WORK/tmp"
export GOCACHE="$WORK/gocache"
export GOPATH="$WORK/gopath"
export GOMODCACHE="$SHARED_GOMODCACHE"
export GOWORK=off
if [ "$IS_WINDOWS" = 1 ] && command -v cygpath >/dev/null 2>&1; then
  WIN_TMP=$(cygpath -w "$WORK/tmp")
  export TMP="$WIN_TMP" TEMP="$WIN_TMP"
fi

if [ -z "$CORE_DIR" ]; then
  say "fetching the pinned official NanaZip 7.0.1935.0 x64 Core"
  bash "$ROOT/native/scripts/fetch-windows-release-deps.sh" --work "$WORK/deps"
  CORE_DIR="$WORK/deps/official/x64"
fi
for f in NanaZip.Core.dll NanaZip.Codecs.dll K7Base.dll; do
  [ -f "$CORE_DIR/$f" ] || die "missing $CORE_DIR/$f (run fetch-windows-release-deps.sh or pass --core-dir)"
done
[ -f "$CORE_DIR/licenses/NanaZip-License.md" ] && [ -f "$CORE_DIR/licenses/NanaZip-ReadMe.md" ] || die "missing pinned license texts in $CORE_DIR/licenses"

MOD="$WORK/module"
say "building engine-worker.exe (native/worker, CGO_ENABLED=0 GOOS=windows GOARCH=amd64)"
( cd "$ROOT/native/worker" && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -buildvcs=false -o "$WORK/build/engine-worker.exe" . )
cp "$WORK/build/engine-worker.exe" "$MOD/bin/engine-worker.exe"
for f in NanaZip.Core.dll NanaZip.Codecs.dll K7Base.dll; do cp "$CORE_DIR/$f" "$MOD/bin/$f"; done
cp "$CORE_DIR/licenses/NanaZip-License.md" "$CORE_DIR/licenses/NanaZip-ReadMe.md" "$MOD/bin/licenses/"

say "writing the basic engine-build.json (origin official-msix-amd64, adapter readOnly)"
node "$ROOT/native/scripts/write-windows-manifest.mjs" --module "$MOD/bin" --origin official-msix-amd64 --adapter-mode readOnly

WINE=${WINE:-}
if [ "$IS_WINDOWS" != 1 ] && [ -z "$WINE" ]; then
  if command -v wine >/dev/null 2>&1; then WINE=wine
  elif command -v wine64 >/dev/null 2>&1; then WINE=wine64
  else die "Wine is required off Windows to run engine-worker.exe --dump-capabilities; run on Windows (the CI job uses windows-latest) or install Wine"
  fi
fi

dump_caps() {
  local module=$1 out=$2
  if [ "$IS_WINDOWS" = 1 ]; then
    "$module/engine-worker.exe" --dump-capabilities > "$out" 2> "$out.err" || { echo "package-windows: engine-worker --dump-capabilities failed" >&2; tail -n 20 "$out.err" >&2 || true; return 1; }
  else
    WINEPREFIX="$WORK/wine/prefix" WINEARCH=win64 WINEDEBUG=-all "$WINE" "$module/engine-worker.exe" --dump-capabilities > "$out" 2> "$out.err" || { echo "package-windows: engine-worker --dump-capabilities failed under Wine" >&2; tail -n 20 "$out.err" >&2 || true; return 1; }
  fi
  "$PY" - "$out" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1], encoding="utf-8"))
if not doc.get("formats"):
    raise SystemExit("capabilities dump has no formats")
print("capabilities: %d formats, %d codecs, %d hashers" % (len(doc["formats"]), len(doc.get("codecs", [])), len(doc.get("hashers", []))))
PY
}

say "dumping live capabilities from the built worker"
dump_caps "$MOD/bin" "$WORK/caps-basic.json"

say "merging the full host-Hello engine-build.json"
"$PY" - "$MOD/bin" "$ROOT" "$WORK/caps-basic.json" "${MYGOZIP_WIN_PREPARED_FILE_COUNT:-4202}" <<'PY'
import hashlib, json, os, sys
mod, root, caps_path, file_count = sys.argv[1:5]
manifest_path = os.path.join(mod, "engine-build.json")
doc = json.load(open(manifest_path, encoding="utf-8"))
source = json.load(open(os.path.join(root, "native", "worker", "manifest_source.json"), encoding="utf-8"))
pin = json.load(open(os.path.join(root, "native", "windows", "release-pin.json"), encoding="utf-8"))
origin_key = "official-msix-amd64"
origin = pin["origins"][origin_key]
patch_concat = b""
patches = []
for p in source["patches"]:
    full = os.path.join(root, "native", p["file"])
    data = open(full, "rb").read()
    got = hashlib.sha256(data).hexdigest()
    if got != p["sha256"]:
        raise SystemExit("patch hash mismatch for %s: %s != %s" % (p["file"], got, p["sha256"]))
    patch_concat += data
    patches.append({"file": p["file"], "sha256": p["sha256"]})
patch_overall = hashlib.sha256(patch_concat).hexdigest()
def sha_file(path):
    h = hashlib.sha256()
    n = 0
    with open(path, "rb") as f:
        for b in iter(lambda: f.read(1 << 20), b""):
            h.update(b)
            n += len(b)
    return h.hexdigest(), n
build_root = os.path.dirname(os.path.abspath(mod))
artifacts = {}
def add(path):
    rel = os.path.relpath(os.path.abspath(path), build_root).replace(os.sep, "/")
    sha, size = sha_file(path)
    artifacts[rel] = {"sha256": sha, "bytes": size}
add(os.path.join(mod, "engine-worker.exe"))
for f in origin["files"]:
    add(os.path.join(mod, f["name"]))
for key in origin["licenseKeys"]:
    lic = pin["licenses"][key]
    add(os.path.join(mod, "licenses", lic["path"]))
caps = json.load(open(caps_path, encoding="utf-8"))
doc["source"] = {
    "preparedTreeCommit": source["upstream"]["commit"],
    "fileCount": int(file_count),
    "patchOverallSha256": patch_overall,
    "mileMobilityCommit": source["dependency"]["commit"],
}
doc["patches"] = patches
doc["artifacts"] = artifacts
doc["capabilities"] = caps
with open(manifest_path, "w", encoding="utf-8", newline="\n") as f:
    json.dump(doc, f, indent=2)
    f.write("\n")
print("full engine-build.json: origin=%s artifacts=%d patches=%d fileCount=%d" % (origin_key, len(artifacts), len(patches), int(file_count)))
PY

say "re-running the worker with the full engine-build.json"
dump_caps "$MOD/bin" "$WORK/caps-full.json"
"$PY" - "$WORK/caps-basic.json" "$WORK/caps-full.json" <<'PY'
import json, sys
a = json.load(open(sys.argv[1], encoding="utf-8"))
b = json.load(open(sys.argv[2], encoding="utf-8"))
if a != b:
    raise SystemExit("capabilities changed after the full manifest merge")
print("full manifest accepted by the worker; capabilities unchanged")
PY

RES="$ROOT/resources/windows-amd64"
STAGED=0
cleanup() { if [ "$STAGED" = 1 ]; then rm -rf "$RES"; fi; }
trap cleanup EXIT
say "staging resources/windows-amd64/bin"
rm -rf "$RES"
mkdir -p "$RES/bin"
cp -R "$MOD/bin/." "$RES/bin/"
STAGED=1

say "building MyGoZip.exe (go tool mygo build -platform windows/amd64 -skip-installer)"
( cd "$ROOT" && CGO_ENABLED=0 go tool mygo build -platform windows/amd64 -skip-installer -o "$WORK/app" )
APP="$WORK/app/windows-amd64"
[ -f "$APP/MyGoZip.exe" ] || die "mygo build did not produce $APP/MyGoZip.exe"
[ -f "$APP/bin/engine-worker.exe" ] || die "mygo build did not install bin/engine-worker.exe next to MyGoZip.exe (the resources/windows-amd64 layout changed; see ticket 214)"
[ -f "$APP/bin/engine-build.json" ] || die "mygo build did not install bin/engine-build.json next to MyGoZip.exe"
say "app stage layout"
( cd "$APP" && find . -type f | sort )

DIST="$WORK/dist"
rm -rf "$DIST"
mkdir -p "$DIST"
cp -R "$APP/." "$DIST/"

say "building the license bundle"
node "$ROOT/native/scripts/collect-license-bundle.mjs" bundle --out "$WORK/license-bundle" --skip-sources
node "$ROOT/native/scripts/collect-license-bundle.mjs" verify-bundle "$WORK/license-bundle"
cp "$WORK/license-bundle/LICENSE" "$DIST/LICENSE"
cp "$WORK/license-bundle/THIRD_PARTY_NOTICES.md" "$DIST/THIRD_PARTY_NOTICES.md"
cp "$WORK/license-bundle/license-bundle.json" "$DIST/license-bundle.json"
cp -R "$WORK/license-bundle/licenses" "$DIST/licenses"
mkdir -p "$DIST/docs/legal"
cp "$ROOT/docs/legal/rebuilding.md" "$DIST/docs/legal/rebuilding.md"
cp "$ROOT/docs/legal/redistribution.md" "$DIST/docs/legal/redistribution.md"

"$PY" - "$DIST/SOURCE_INSTRUCTIONS.md" "$VERSION" "$COMMIT" <<'PY'
import sys
out, version, commit = sys.argv[1:4]
text = r'''# MyGoZip __VERSION__ Windows x64 - source and rebuild instructions

This package was built from the MyGoZip source repository
(https://github.com/smter/mygozip) at commit __COMMIT__ with
`native/scripts/package-windows.sh`. The build is unsigned and has no installer.

## What is in this package

- `MyGoZip.exe` - the MyGoZip application (Go + MyGo native UI).
- `bin/engine-worker.exe` - the engine worker, built from `native/worker` with
  `CGO_ENABLED=0 GOOS=windows GOARCH=amd64`. On Windows it is a pure-Go COM
  adapter; no 7-Zip/C code is statically linked into this worker.
- `bin/NanaZip.Core.dll`, `bin/NanaZip.Codecs.dll`, `bin/K7Base.dll` - the
  official NanaZip 7.0.1935.0 x64 binaries from the pinned MSIX release (not
  rebuilt from source). Bundle SHA-256: `7b1944649655e0d1ca908d5793410afd56755ff702718b8f87142f1fad839ca1`;
  x64 MSIX SHA-256: `629389aeae4deeb830e8c27ce234033622ecfcf2ff5c8a1e4dec2dcf2377ffe6`.
- `bin/engine-build.json` - build manifest (origin `official-msix-amd64`,
  adapter `readOnly`, live capabilities, artifact hashes). The host verifies the
  worker and `NanaZip.Core.dll` hashes and the live capabilities against it.
- `bin/licenses/` - the NanaZip license/readme texts referenced by the manifest.
- `LICENSE`, `THIRD_PARTY_NOTICES.md`, `licenses/`, `license-bundle.json` - the
  repository license bundle (assembled for the macOS runtime; the Windows
  runtime uses the subset described here).
- `docs/legal/rebuilding.md`, `docs/legal/redistribution.md` - the repository
  legal/rebuild records (macOS-focused in places; this file covers Windows).
- `SHA256SUMS` - SHA-256 of every other file in this package.

## Rebuild from source

Prerequisites: Go 1.27.3, Node.js 22.6 or later, Bun (to install the locked
Node dependencies on a clean checkout), Python 3, Git, and network access to
github.com and the npm registry (NanaZip release asset, Go modules and
mygo-cli). On Windows run in Git Bash; on non-Windows hosts a working Wine is
needed to execute `engine-worker.exe --dump-capabilities` (on a Windows host,
for example a windows-latest CI runner, the worker runs natively).

```sh
git clone https://github.com/smter/mygozip
cd mygozip
git checkout __COMMIT__
bash native/scripts/package-windows.sh --out <dir>
```

The script runs `bun install --frozen-lockfile` when `node_modules/mygo-cli` is
missing, fetches the pinned official NanaZip 7.0.1935.0 MSIX and verifies its
SHA-256 and byte size against `native/windows/release-pin.json`, builds the
worker and the app, dumps the live capabilities from the worker, writes the
full `engine-build.json`, and assembles the zip and `SHA256SUMS`.

## Replacing the engine

The Core DLLs are the official NanaZip release binaries; MyGoZip does not
rebuild them on Windows. To replace `NanaZip.Core.dll` with a compatible build
you must update `native/windows/release-pin.json` (and the mirror table in
`native/worker/wincom_manifest_windows.go`), regenerate `engine-build.json`
(the basic manifest from `native/scripts/write-windows-manifest.mjs`, then the
full-manifest merge done by `package-windows.sh`) and rebuild the package. The
worker and Core hashes in `engine-build.json` are verified by the host, so any
replacement needs a new manifest. The worker itself is rebuilt from
`native/worker` source.

## Limits

- The build is unsigned (no Authenticode); Windows SmartScreen may warn.
- The Windows host write gate is closed. The adapter manifest is `readOnly`:
  inspect/test only; archive creation and approved extraction are rejected at
  runtime. Benchmark is not supported on Windows.
- This is not full NanaZip parity. No Windows ARM64, installer, MSIX,
  auto-update or signing is provided.
- 7-Zip/NanaZip are under their own licenses; see `THIRD_PARTY_NOTICES.md`,
  `licenses/NanaZip-License.md` and `licenses/LGPL-2.1.txt`. unRAR-derived code
  may not be used to create a RAR-compatible compressor.
'''
text = text.replace("__VERSION__", version).replace("__COMMIT__", commit)
with open(out, "w", encoding="utf-8", newline="\n") as f:
    f.write(text)
PY

say "writing SHA256SUMS"
"$PY" - "$DIST" <<'PY'
import hashlib, os, sys
dist = sys.argv[1]
lines = []
for root, dirs, files in os.walk(dist):
    dirs.sort()
    for name in sorted(files):
        full = os.path.join(root, name)
        rel = os.path.relpath(full, dist).replace(os.sep, "/")
        if rel == "SHA256SUMS":
            continue
        h = hashlib.sha256()
        with open(full, "rb") as f:
            for b in iter(lambda: f.read(1 << 20), b""):
                h.update(b)
        lines.append("%s  %s" % (h.hexdigest(), rel))
lines.sort(key=lambda l: l.split("  ", 1)[1])
with open(os.path.join(dist, "SHA256SUMS"), "w", encoding="utf-8", newline="\n") as f:
    f.write("\n".join(lines) + "\n")
print("SHA256SUMS: %d files" % len(lines))
PY

mkdir -p "$OUT"
ZIP="$OUT/MyGoZip-$VERSION-windows-x64.zip"
rm -f "$ZIP"
say "zipping $ZIP"
"$PY" - "$DIST" "$ZIP" <<'PY'
import hashlib, os, sys, zipfile
dist, zip_path = sys.argv[1], sys.argv[2]
names = []
for root, dirs, files in os.walk(dist):
    dirs.sort()
    for name in sorted(files):
        names.append(os.path.relpath(os.path.join(root, name), dist).replace(os.sep, "/"))
names.sort()
with zipfile.ZipFile(zip_path, "w", zipfile.ZIP_DEFLATED) as z:
    for rel in names:
        z.write(os.path.join(dist, rel.replace("/", os.sep)), rel)
print("zip: %d files, %d bytes" % (len(names), os.path.getsize(zip_path)))
PY

ZIPSHA=$("$PY" - "$ZIP" <<'PY'
import hashlib, sys
h = hashlib.sha256()
with open(sys.argv[1], "rb") as f:
    for b in iter(lambda: f.read(1 << 20), b""):
        h.update(b)
print(h.hexdigest())
PY
)
printf "%s  %s\n" "$ZIPSHA" "$(basename "$ZIP")" > "$ZIP.sha256"

"$PY" - "$ZIP" "$APP" <<'PY'
import hashlib, struct, sys, zipfile
zip_path, app = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(zip_path) as z:
    bad = z.testzip()
    if bad is not None:
        raise SystemExit("zip CRC check failed for " + bad)
    sums = z.read("SHA256SUMS").decode("utf-8").splitlines()
    for line in sums:
        digest, rel = line.split("  ", 1)
        got = hashlib.sha256(z.read(rel)).hexdigest()
        if got != digest:
            raise SystemExit("SHA256SUMS mismatch for " + rel)
    names = set(z.namelist())
    for want in ("MyGoZip.exe", "bin/engine-worker.exe", "bin/engine-build.json", "bin/NanaZip.Core.dll", "bin/NanaZip.Codecs.dll", "bin/K7Base.dll", "LICENSE", "THIRD_PARTY_NOTICES.md", "SHA256SUMS"):
        if want not in names:
            raise SystemExit("zip is missing " + want)
print("zip verified: %d entries, SHA256SUMS consistent" % len(names))

def pe_info(data):
    if data[:2] != b"MZ":
        return {"error": "not MZ"}
    off = struct.unpack_from("<I", data, 0x3C)[0]
    if data[off:off + 4] != b"PE\0\0":
        return {"error": "not PE"}
    machine = struct.unpack_from("<H", data, off + 4)[0]
    opt = off + 24
    magic = struct.unpack_from("<H", data, opt)[0]
    subsystem = struct.unpack_from("<H", data, opt + 68)[0]
    names = {0x8664: "amd64", 0xAA64: "arm64", 0x14C: "x86"}
    return {"machine": names.get(machine, hex(machine)), "subsystem": subsystem, "magic": hex(magic)}

for rel in ("MyGoZip.exe", "bin/engine-worker.exe"):
    path = app + "/" + rel
    data = open(path, "rb").read()
    print("%s: %d bytes sha256=%s pe=%s" % (rel, len(data), hashlib.sha256(data).hexdigest(), pe_info(data)))
for rel in ("bin/NanaZip.Core.dll", "bin/NanaZip.Codecs.dll", "bin/K7Base.dll"):
    path = app + "/" + rel
    data = open(path, "rb").read()
    print("%s: %d bytes sha256=%s pe=%s" % (rel, len(data), hashlib.sha256(data).hexdigest(), pe_info(data)))
PY

echo "package-windows ok"
echo "zip: $ZIP"
echo "zip sha256: $ZIPSHA"
echo "zip sha256 file: $ZIP.sha256"
