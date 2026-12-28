#!/usr/bin/env bash
# Builds the Windows native shell extension with MinGW-w64.
#
#   build-windows-shell.sh             production DLL (requires the unified
#                                      generated table; no fallback table)
#   build-windows-shell.sh --test      test DLL + test harness (same sources,
#                                      MYGOZIP_SHELL_TESTING hooks enabled,
#                                      generated table when present otherwise a
#                                      private tmp fixture)
#   build-windows-shell.sh --arch arm64 (honest failure when the ARM64
#                                      cross-compiler is absent; never emits a
#                                      fake ARM64 artifact)
# Output goes to tmp/windows-native-shell/build/<arch>/<mode>/.
# This script never registers the DLL, touches HKCU, installs a package, or
# creates a certificate.
set -euo pipefail

HERE=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
ROOT=$(CDPATH= cd -- "$HERE/../../.." && pwd)
WORK="${MYGOZIP_SHELL_WORK:-$ROOT/tmp/windows-native-shell}"

MODE=production
ARCH=x64
while [ $# -gt 0 ]; do
  case "$1" in
    --test) MODE=test ;;
    --arch=x64) ARCH=x64 ;;
    --arch=arm64) ARCH=arm64 ;;
    --arch)
      shift
      if [ $# -eq 0 ]; then echo "missing value for --arch" >&2; exit 2; fi
      ARCH="$1"
      if [ "$ARCH" != x64 ] && [ "$ARCH" != arm64 ]; then echo "unsupported arch: $ARCH" >&2; exit 2; fi
      ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
  shift
done

if [ "$ARCH" = x64 ]; then
  PREFIX=x86_64-w64-mingw32
else
  PREFIX=aarch64-w64-mingw32
fi
CXX="${CXX:-$PREFIX-g++}"
WINDRES="${WINDRES:-$PREFIX-windres}"
if ! command -v "$CXX" >/dev/null 2>&1; then
  echo "FAIL: cross compiler not found: $CXX" >&2
  if [ "$ARCH" = arm64 ]; then
    echo "ARM64 toolchain is missing on this host; no ARM64 DLL is produced. The sources are architecture-neutral and compile with the same command once aarch64-w64-mingw32-g++ is installed. Do not present x64 binaries as ARM64." >&2
  fi
  exit 3
fi
if ! command -v "$WINDRES" >/dev/null 2>&1; then
  echo "FAIL: windres not found: $WINDRES" >&2
  exit 3
fi
NODE="${NODE:-node}"

BUILD="$WORK/build/$ARCH/$MODE"
OBJ="$BUILD/obj"
GEN="$BUILD/gen"
LOGS="$WORK/logs"
mkdir -p "$OBJ" "$GEN" "$LOGS"
: > "$LOGS/build-$ARCH-$MODE.log"

"$NODE" "$HERE/scripts/gen-guids.mjs" "$HERE/identity.json" "$GEN/guids.h" > "$LOGS/gen-guids-$ARCH-$MODE.log" 2>&1

GENERATED_HEADER="$ROOT/native/shell/generated/shell_menu_win.h"
if [ "$MODE" = production ]; then
  if [ ! -f "$GENERATED_HEADER" ]; then
    echo "FAIL: generated table missing at native/shell/generated/shell_menu_win.h; production build refuses to compile without the task-153 generator output" >&2
    exit 4
  fi
  "$NODE" "$HERE/scripts/check-identity.mjs" > "$LOGS/check-identity-$ARCH-$MODE.log" 2>&1
  TABLE_DEFINES=()
  EXTRA_INCLUDES=()
else
  TABLE_DEFINES=(-DMYGOZIP_SHELL_TESTING=1)
  EXTRA_INCLUDES=(-I"$GEN")
  if [ -f "$GENERATED_HEADER" ]; then
    TABLE_DEFINES+=(-DMYGOZIP_SHELL_USE_GENERATED=1)
    "$NODE" "$HERE/scripts/check-identity.mjs" > "$LOGS/check-identity-$ARCH-$MODE.log" 2>&1
  else
    "$NODE" "$HERE/scripts/gen-fixture.mjs" "$WORK/fixture/fixture_shell_menu_win.h" > "$LOGS/gen-fixture-$ARCH-$MODE.log" 2>&1
    EXTRA_INCLUDES+=(-I"$WORK/fixture")
  fi
fi

CXXFLAGS=(
  -std=c++17 -O2 -Wall -Wextra -Wpedantic
  -DUNICODE -D_UNICODE -DWIN32_LEAN_AND_MEAN -DNOMINMAX
  -I"$HERE/src" -I"$GEN" ${EXTRA_INCLUDES[@]+"${EXTRA_INCLUDES[@]}"} ${TABLE_DEFINES[@]+"${TABLE_DEFINES[@]}"}
)
# shellcheck disable=SC2086
SOURCES=$(ls "$HERE"/src/*.cpp)
OBJS=()
for src in $SOURCES; do
  name=$(basename "$src" .cpp)
  obj="$OBJ/$name.o"
  if ! "$CXX" "${CXXFLAGS[@]}" -c "$src" -o "$obj" >> "$LOGS/build-$ARCH-$MODE.log" 2>&1; then
    echo "FAIL: compile $name" >&2
    tail -30 "$LOGS/build-$ARCH-$MODE.log" >&2
    exit 1
  fi
  OBJS+=("$obj")
done

if ! "$WINDRES" -I"$HERE" -i "$HERE/resources.rc" -o "$OBJ/resources.o" >> "$LOGS/build-$ARCH-$MODE.log" 2>&1; then
  echo "FAIL: windres resources.rc" >&2
  tail -20 "$LOGS/build-$ARCH-$MODE.log" >&2
  exit 1
fi
OBJS+=("$OBJ/resources.o")

if [ "$MODE" = production ]; then
  DLL="$BUILD/MyGoZipShell.dll"
else
  DLL="$BUILD/MyGoZipShellTest.dll"
fi
if ! "$CXX" -shared -o "$DLL" "${OBJS[@]}" "$HERE/MyGoZipShell.def" \
  -static -lole32 -loleaut32 -luuid -lshell32 -luser32 -ladvapi32 -lshlwapi \
  -static-libgcc -static-libstdc++ -Wl,--enable-stdcall-fixup >> "$LOGS/build-$ARCH-$MODE.log" 2>&1; then
  echo "FAIL: link DLL" >&2
  tail -30 "$LOGS/build-$ARCH-$MODE.log" >&2
  exit 1
fi

if [ "$MODE" = production ]; then
  SMOKE="$BUILD/MyGoZipShellProdSmoke.exe"
  if ! "$CXX" "${CXXFLAGS[@]}" -c "$HERE/tests/prod_smoke.cpp" -o "$OBJ/prod_smoke.o" >> "$LOGS/build-$ARCH-$MODE.log" 2>&1; then
    echo "FAIL: compile tests/prod_smoke.cpp" >&2
    tail -30 "$LOGS/build-$ARCH-$MODE.log" >&2
    exit 1
  fi
  if ! "$CXX" -o "$SMOKE" "$OBJ/prod_smoke.o" "$OBJ/init_guids.o" \
    -static -lole32 -loleaut32 -luuid -lshell32 -luser32 -ladvapi32 >> "$LOGS/build-$ARCH-$MODE.log" 2>&1; then
    echo "FAIL: link prod smoke" >&2
    tail -30 "$LOGS/build-$ARCH-$MODE.log" >&2
    exit 1
  fi
fi

if [ "$MODE" = test ]; then
  TEEXE="$BUILD/MyGoZipShellTests.exe"
  TEST_OBJS=()
  for name in text json_strict policy selection menu_model bridge test_hooks init_guids; do
    TEST_OBJS+=("$OBJ/$name.o")
  done
  if ! "$CXX" "${CXXFLAGS[@]}" -c "$HERE/tests/test_main.cpp" -o "$OBJ/test_main.o" >> "$LOGS/build-$ARCH-$MODE.log" 2>&1; then
    echo "FAIL: compile tests/test_main.cpp" >&2
    tail -30 "$LOGS/build-$ARCH-$MODE.log" >&2
    exit 1
  fi
  if ! "$CXX" -o "$TEEXE" "${TEST_OBJS[@]}" "$OBJ/test_main.o" \
    -static -lole32 -loleaut32 -luuid -lshell32 -luser32 -ladvapi32 -static-libgcc -static-libstdc++ >> "$LOGS/build-$ARCH-$MODE.log" 2>&1; then
    echo "FAIL: link test harness" >&2
    tail -30 "$LOGS/build-$ARCH-$MODE.log" >&2
    exit 1
  fi
fi

{
  echo "utc=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  "$CXX" --version | head -1
  echo "mode=$MODE arch=$ARCH"
  file "$DLL"
  sha256sum "$DLL" 2>/dev/null || shasum -a 256 "$DLL"
  if [ "$MODE" = test ]; then
    file "$TEEXE"
    sha256sum "$TEEXE" 2>/dev/null || shasum -a 256 "$TEEXE"
  fi
} | tee "$LOGS/build-info-$ARCH-$MODE.txt"
echo "OK: $DLL"
