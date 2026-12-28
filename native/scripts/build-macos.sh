#!/bin/sh
# Builds the pinned NanaZip 7.0.1935.0 engine (NanaZip.Core.so +
# NanaZip.ZS.Codecs.so + portable NanaZip.Codecs.so + static C ABI library), the
# Go+cgo engine worker, and engine-build.json for macOS arm64.
# Outputs stay under tmp/native-engine-worker/build/darwin-arm64 unless
# MYGOZIP_INSTALL_RESOURCES=1 is set.
set -eu

NATIVE=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
ROOT=$(CDPATH= cd -- "$NATIVE/.." && pwd)
WORK="$ROOT/tmp/native-engine-worker"
OUT="$WORK/build/darwin-arm64"
JOBS=${JOBS:-8}

sh "$NATIVE/scripts/fetch-sources.sh"
mkdir -p "$OUT/bin" "$OUT/lib"

make -f "$NATIVE/Makefile" -j"$JOBS" all

LIBHASH=$(shasum -a 256 "$OUT/lib/libNanaZipEngine.a" | awk '{print $1}')
(
    cd "$NATIVE/worker"
    CGO_ENABLED=1 go build -trimpath -ldflags "-X main.engineLibHash=$LIBHASH" -o "$OUT/bin/engine-worker" .
)

"$OUT/bin/engine-worker" --dump-capabilities --module-dir "$OUT/bin" > "$WORK/capabilities.json"
node "$NATIVE/scripts/write-build-manifest.mjs" --native "$NATIVE" --work "$WORK" --out "$OUT"

if [ "${MYGOZIP_INSTALL_RESOURCES:-0}" = "1" ]; then
    RES="$ROOT/resources/darwin-arm64"
    mkdir -p "$RES/bin" "$RES/licenses"
    cp "$OUT/bin/engine-worker" "$OUT/bin/NanaZip.Core.so" "$OUT/bin/NanaZip.ZS.Codecs.so" "$OUT/bin/NanaZip.Codecs.so" "$OUT/bin/engine-build.json" "$RES/bin/"
    cp "$OUT/licenses/"* "$RES/licenses/"
    echo "installed resources: $RES"
fi

echo "build ok: $OUT/bin"
