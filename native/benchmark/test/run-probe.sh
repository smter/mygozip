#!/bin/sh
# Builds the benchmark C ABI object with a private OUT and runs the probe.
# Writes only under tmp/native-benchmark; never touches the shared OUT or SRC.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/../../.." && pwd)
NATIVE="$ROOT/native"
OUT=${OUT:-"$ROOT/tmp/native-benchmark/build"}
SRC=${SRC:-"$ROOT/tmp/native-engine-worker/src"}
MODULE_DIR=${MODULE_DIR:-"$ROOT/tmp/native-engine-worker/build/darwin-arm64/bin"}
ENGINE_LIB=${ENGINE_LIB:-"$ROOT/tmp/native-engine-worker/build/darwin-arm64/lib/libNanaZipEngine.a"}
if [ ! -f "$ENGINE_LIB" ]; then
  echo "missing engine lib: $ENGINE_LIB" >&2
  exit 2
fi
if [ ! -d "$MODULE_DIR" ]; then
  echo "missing module dir: $MODULE_DIR" >&2
  exit 2
fi
mkdir -p "$OUT/benchmark" "$ROOT/tmp/native-benchmark/home" "$ROOT/tmp/native-benchmark/tmp"
make -f "$NATIVE/Makefile" OUT="$OUT" SRC="$SRC" "$OUT/benchmark/NanaZipBenchmark.cpp.o"
xcrun clang -arch arm64 -mmacosx-version-min=11.0 -O2 \
  -I "$NATIVE/engine" "$NATIVE/benchmark/test/benchmark-probe.c" \
  "$OUT/benchmark/NanaZipBenchmark.cpp.o" "$ENGINE_LIB" -lc++ -lpthread -ldl \
  -o "$OUT/benchmark-probe"
HOME="$ROOT/tmp/native-benchmark/home" TMPDIR="$ROOT/tmp/native-benchmark/tmp" \
  "$OUT/benchmark-probe" "$MODULE_DIR"
