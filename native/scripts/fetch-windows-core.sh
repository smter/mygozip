#!/usr/bin/env bash
# Fetches the pinned NanaZip 7.0.1935.0 MSIX packages, verifies every hash and
# stages the private x64/arm64 Core sets plus the pinned source-built x64 Core
# under tmp/windows-com-read. It never installs the MSIX, runs its UI, or
# touches a user Wine prefix.
set -euo pipefail

NATIVE=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
ROOT=$(CDPATH= cd -- "$NATIVE/.." && pwd)
WORK=${MYGOZIP_WINCOM_WORK:-"$ROOT/tmp/windows-com-read"}
LICDIR="$NATIVE/windows/licenses"

TAG=7.0.1935.0
BUNDLE=NanaZip_${TAG}.msixbundle
BUNDLE_URL=https://github.com/M2Team/NanaZip/releases/download/${TAG}/${BUNDLE}
BUNDLE_SHA=7b1944649655e0d1ca908d5793410afd56755ff702718b8f87142f1fad839ca1
BUNDLE_BYTES=12610492
MSIX_X64_SHA=629389aeae4deeb830e8c27ce234033622ecfcf2ff5c8a1e4dec2dcf2377ffe6
MSIX_X64_BYTES=6204256
MSIX_ARM64_SHA=6a0f9800979ed82d70399c804a53b22cfaeb971b256e683a157a8eaf8cd9a813
MSIX_ARM64_BYTES=6395472

CORE_X64_SHA=2db267f3bd03b502c660e00b3cf4618aaf42a7bcd79fa637b2eb21cb47dcfa25
CORE_X64_BYTES=2083328
CODECS_X64_SHA=37f976dbb211bd6f1c1c3b16a647baba1cee75611a3042c2d096db18fd2ee19f
CODECS_X64_BYTES=1442304
BASE_X64_SHA=e6a7f2314d715fce9cf53b474412999a32ca488097db8e8e12a1205844bb84e7
BASE_X64_BYTES=64000
CORE_ARM64_SHA=34e7c0d6adfcacf13bcfdfdd6ecee5173d71b65f1e32a7e8d87d32d723b14e53
CORE_ARM64_BYTES=2510848
CODECS_ARM64_SHA=9ac8a82f55dc856f7d4861b6dee1c46a20f6ac59d20b5d01b03a4939c0f403e2
CODECS_ARM64_BYTES=1418752
BASE_ARM64_SHA=45424682958eac5a4c015818d7c97779106ff535d0e572e421fce9a98ce97bcc
BASE_ARM64_BYTES=56832

SOURCE_CORE_SHA=0af77d6b2b9c973979a9d6446e1f896bcfedbb42a5796867c94dcb438631dfd4
SOURCE_CORE_BYTES=6448209
WIN_BUILD_SHA=124cb9882eeef2b58b5ef460de83720463277c0eaf0faf3802c1500922e15dd1

LICENSE_SHA=4123a8c6561828c4303d9bd7991189075f238461b216ce58aac5dd40a6fe0dbe
LICENSE_BYTES=27452
README_SHA=2448c7e1fdd3116766b2125fbb99cb66165fcfe012a67729810cb7c2e26a50ff
README_BYTES=19375
MILE_SHA=64fe7c7656d85f4efbcafa1ebbdc1e07e39d9657f9e3ddd041dd7e78d1572f7c
MILE_BYTES=1085

sha() { shasum -a 256 "$1" | cut -d" " -f1; }
need_sha() {
  local f=$1 want=$2 got
  got=$(sha "$f")
  if [ "$got" != "$want" ]; then
    echo "HASH MISMATCH $f: got $got want $want" >&2
    exit 1
  fi
}
need_bytes() {
  local f=$1 want=$2 got
  got=$(wc -c < "$f" | tr -d " ")
  if [ "$got" != "$want" ]; then
    echo "SIZE MISMATCH $f: got $got want $want" >&2
    exit 1
  fi
}
need_file() {
  local f=$1 sha=$2 bytes=$3
  [ -f "$f" ] || return 1
  need_bytes "$f" "$bytes"
  need_sha "$f" "$sha"
}
copy_license() {
  local src=$1 dst=$2 sha=$3 bytes=$4
  need_file "$src" "$sha" "$bytes"
  mkdir -p "$(dirname "$dst")"
  cp "$src" "$dst"
  need_file "$dst" "$sha" "$bytes"
}

mkdir -p "$WORK/official/release" "$WORK/official/x64/licenses" "$WORK/official/arm64/licenses" "$WORK/source-built/licenses"

echo "== official MSIX $TAG =="
BUNDLE_PATH="$WORK/official/release/$BUNDLE"
if ! need_file "$BUNDLE_PATH" "$BUNDLE_SHA" "$BUNDLE_BYTES"; then
  echo "fetching $BUNDLE_URL"
  mkdir -p "$WORK/official/release"
  curl -fsSL --retry 5 --retry-delay 2 -o "$BUNDLE_PATH.part" "$BUNDLE_URL"
  need_bytes "$BUNDLE_PATH.part" "$BUNDLE_BYTES"
  need_sha "$BUNDLE_PATH.part" "$BUNDLE_SHA"
  mv "$BUNDLE_PATH.part" "$BUNDLE_PATH"
fi
need_file "$BUNDLE_PATH" "$BUNDLE_SHA" "$BUNDLE_BYTES"
rm -rf "$WORK/official/release/bundle" "$WORK/official/release/x64" "$WORK/official/release/arm64"
unzip -q -o "$BUNDLE_PATH" -d "$WORK/official/release/bundle"
X64_MSIX="$WORK/official/release/bundle/NanaZipPackage_${TAG}_x64.msix"
ARM64_MSIX="$WORK/official/release/bundle/NanaZipPackage_${TAG}_arm64.msix"
need_file "$X64_MSIX" "$MSIX_X64_SHA" "$MSIX_X64_BYTES"
need_file "$ARM64_MSIX" "$MSIX_ARM64_SHA" "$MSIX_ARM64_BYTES"
unzip -q -o "$X64_MSIX" -d "$WORK/official/release/x64"
unzip -q -o "$ARM64_MSIX" -d "$WORK/official/release/arm64"
for pair in "x64:$CORE_X64_SHA:$CORE_X64_BYTES:$CODECS_X64_SHA:$CODECS_X64_BYTES:$BASE_X64_SHA:$BASE_X64_BYTES" "arm64:$CORE_ARM64_SHA:$CORE_ARM64_BYTES:$CODECS_ARM64_SHA:$CODECS_ARM64_BYTES:$BASE_ARM64_SHA:$BASE_ARM64_BYTES"; do
  IFS=: read -r arch core_sha core_bytes codecs_sha codecs_bytes base_sha base_bytes <<< "$pair"
  src="$WORK/official/release/$arch"
  dst="$WORK/official/$arch"
  need_file "$src/NanaZip.Core.dll" "$core_sha" "$core_bytes"
  need_file "$src/NanaZip.Codecs.dll" "$codecs_sha" "$codecs_bytes"
  need_file "$src/K7Base.dll" "$base_sha" "$base_bytes"
  cp "$src/NanaZip.Core.dll" "$dst/NanaZip.Core.dll"
  cp "$src/NanaZip.Codecs.dll" "$dst/NanaZip.Codecs.dll"
  cp "$src/K7Base.dll" "$dst/K7Base.dll"
  need_file "$dst/NanaZip.Core.dll" "$core_sha" "$core_bytes"
  need_file "$dst/NanaZip.Codecs.dll" "$codecs_sha" "$codecs_bytes"
  need_file "$dst/K7Base.dll" "$base_sha" "$base_bytes"
  copy_license "$LICDIR/NanaZip-License.md" "$dst/licenses/NanaZip-License.md" "$LICENSE_SHA" "$LICENSE_BYTES"
  copy_license "$LICDIR/NanaZip-ReadMe.md" "$dst/licenses/NanaZip-ReadMe.md" "$README_SHA" "$README_BYTES"
done
rm -rf "$WORK/official/release/bundle" "$WORK/official/release/x64" "$WORK/official/release/arm64"
rm -f "$WORK/official/release/$BUNDLE"

echo "== source-built x64 Core (task-44 win-probe asset) =="
SRC="$ROOT/tmp/native-engine-worker/win-experiment/NanaZip.Core.dll"
SRC_BUILD="$ROOT/tmp/native-engine-worker/win-experiment/win-build.json"
if [ ! -f "$SRC" ] || [ ! -f "$SRC_BUILD" ]; then
  echo "missing task-44 win-probe assets under tmp/native-engine-worker/win-experiment; run native/scripts/win-probe.sh first" >&2
  exit 1
fi
need_file "$SRC" "$SOURCE_CORE_SHA" "$SOURCE_CORE_BYTES"
need_sha "$SRC_BUILD" "$WIN_BUILD_SHA"
cp "$SRC" "$WORK/source-built/NanaZip.Core.dll"
cp "$SRC_BUILD" "$WORK/source-built/win-build.json"
need_file "$WORK/source-built/NanaZip.Core.dll" "$SOURCE_CORE_SHA" "$SOURCE_CORE_BYTES"
need_sha "$WORK/source-built/win-build.json" "$WIN_BUILD_SHA"
copy_license "$LICDIR/NanaZip-License.md" "$WORK/source-built/licenses/NanaZip-License.md" "$LICENSE_SHA" "$LICENSE_BYTES"
copy_license "$LICDIR/NanaZip-ReadMe.md" "$WORK/source-built/licenses/NanaZip-ReadMe.md" "$README_SHA" "$README_BYTES"
copy_license "$LICDIR/Mile.Mobility-License.md" "$WORK/source-built/licenses/Mile.Mobility-License.md" "$MILE_SHA" "$MILE_BYTES"

echo "== staged fixed assets =="
echo "module dirs:"
echo "  $WORK/source-built (source-built-amd64)"
echo "  $WORK/official/x64 (official-amd64)"
echo "  $WORK/official/arm64 (official-arm64; compile/static only)"
shasum -a 256 "$WORK/source-built/NanaZip.Core.dll" "$WORK/official/x64/NanaZip.Core.dll" "$WORK/official/x64/NanaZip.Codecs.dll" "$WORK/official/x64/K7Base.dll" "$WORK/official/arm64/NanaZip.Core.dll" > "$WORK/assets-sha256.txt"
cat "$WORK/assets-sha256.txt"
echo "fetch-windows-core ok"
