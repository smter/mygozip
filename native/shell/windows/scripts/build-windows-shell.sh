#!/usr/bin/env bash
# Builds the Windows native shell extension with MinGW-w64 (x64) or an
# explicit isolated LLVM-MinGW-style toolchain (ARM64 or x64).
#
#   build-windows-shell.sh             production DLL (requires the unified
#                                      generated table; no fallback table)
#   build-windows-shell.sh --test      test DLL + test harness (same sources,
#                                      MYGOZIP_SHELL_TESTING hooks enabled,
#                                      generated table when present otherwise a
#                                      private tmp fixture)
#   build-windows-shell.sh --arch arm64 (builds a real aarch64-w64-mingw32
#                                      DLL with a real aarch64 compiler;
#                                      honest exit 3 when it is absent; never
#                                      emits a fake/relabelled ARM64 artifact;
#                                      never runs the artifact)
#   build-windows-shell.sh --arch x64 --toolchain-bin DIR
#                                      use compiler + windres from DIR; also
#                                      accepted via MYGOZIP_SHELL_TOOLCHAIN_BIN.
#                                      No home directory is hardcoded.
# Source precedence: CXX/WINDRES env > DIR toolchain > PATH. Default x64
# still uses PATH x86_64-w64-mingw32-g++ / -windres as before.
# Output goes to tmp/windows-native-shell/build/<arch>/<mode>/ (override the
# root with MYGOZIP_SHELL_WORK).
# Exit codes: 2 usage, 3 missing toolchain/compiler/windres, 4 missing
# generated table (production), 5 compiler target or PE machine mismatch,
# 1 compile/link failure.
# This script only builds (it never executes the artifacts under Wine or
# Windows) and never registers the DLL, writes HKCU, installs a package, or
# creates a certificate.
set -euo pipefail

HERE=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
ROOT=$(CDPATH= cd -- "$HERE/../../.." && pwd)
WORK="${MYGOZIP_SHELL_WORK:-$ROOT/tmp/windows-native-shell}"

MODE=production
ARCH=x64
TOOLCHAIN_BIN="${MYGOZIP_SHELL_TOOLCHAIN_BIN:-}"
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
    --toolchain-bin)
      shift
      if [ $# -eq 0 ] || [ -z "$1" ]; then echo "missing value for --toolchain-bin" >&2; exit 2; fi
      TOOLCHAIN_BIN="$1"
      ;;
    --toolchain-bin=*)
      TOOLCHAIN_BIN="${1#--toolchain-bin=}"
      if [ -z "$TOOLCHAIN_BIN" ]; then echo "missing value for --toolchain-bin" >&2; exit 2; fi
      ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
  shift
done

if [ "$ARCH" = x64 ]; then
  PREFIX=x86_64-w64-mingw32
  EXPECTED_TARGET_PREFIX=x86_64
  EXPECTED_PE_MACHINE=0x8664
else
  PREFIX=aarch64-w64-mingw32
  EXPECTED_TARGET_PREFIX=aarch64
  EXPECTED_PE_MACHINE=0xaa64
fi

if [ -n "$TOOLCHAIN_BIN" ] && [ ! -d "$TOOLCHAIN_BIN" ]; then
  echo "FAIL: toolchain bin directory not found: $TOOLCHAIN_BIN" >&2
  if [ "$ARCH" = arm64 ]; then
    echo "ARM64 toolchain is missing on this host; no ARM64 DLL is produced. Pass --toolchain-bin or MYGOZIP_SHELL_TOOLCHAIN_BIN pointing at an unpacked aarch64-w64-mingw32-capable toolchain (for example an official llvm-mingw release staged under tmp/)." >&2
  fi
  exit 3
fi

# Precedence: explicit CXX/WINDRES env > tools inside the explicit toolchain
# bin directory > tools found on PATH. All paths are passed as quoted argv;
# they are never eval'ed or interpolated into a shell fragment.
if [ -z "${CXX:-}" ]; then
  if [ -n "$TOOLCHAIN_BIN" ]; then
    if [ -x "$TOOLCHAIN_BIN/$PREFIX-clang++" ]; then
      CXX="$TOOLCHAIN_BIN/$PREFIX-clang++"
    elif [ -x "$TOOLCHAIN_BIN/$PREFIX-g++" ]; then
      CXX="$TOOLCHAIN_BIN/$PREFIX-g++"
    else
      CXX="$TOOLCHAIN_BIN/$PREFIX-clang++"
    fi
  elif [ "$ARCH" = arm64 ] && command -v "$PREFIX-clang++" >/dev/null 2>&1; then
    CXX="$PREFIX-clang++"
  else
    CXX="$PREFIX-g++"
  fi
fi
if [ -z "${WINDRES:-}" ]; then
  if [ -n "$TOOLCHAIN_BIN" ]; then
    WINDRES="$TOOLCHAIN_BIN/$PREFIX-windres"
  else
    WINDRES="$PREFIX-windres"
  fi
fi
if ! command -v "$CXX" >/dev/null 2>&1; then
  echo "FAIL: cross compiler not found: $CXX" >&2
  if [ "$ARCH" = arm64 ]; then
    echo "ARM64 toolchain is missing on this host; no ARM64 DLL is produced. The sources are architecture-neutral and compile with the same command once aarch64-w64-mingw32-clang++/g++ is available (pass --toolchain-bin or MYGOZIP_SHELL_TOOLCHAIN_BIN, or unpack an official toolchain under tmp/). Do not present x64 binaries as ARM64." >&2
  fi
  exit 3
fi
if ! command -v "$WINDRES" >/dev/null 2>&1; then
  echo "FAIL: windres not found: $WINDRES" >&2
  if [ "$ARCH" = arm64 ]; then
    echo "ARM64 toolchain is incomplete (missing aarch64-w64-mingw32-windres); no ARM64 DLL is produced." >&2
  fi
  exit 3
fi
NODE="${NODE:-node}"

# The compiler must genuinely target the requested architecture. This rejects
# an x64 compiler passed for --arch arm64 before any object or DLL is written.
if ! COMPILER_TARGET=$("$CXX" -dumpmachine 2>/dev/null); then
  echo "FAIL: cannot query compiler target with -dumpmachine: $CXX" >&2
  if [ "$ARCH" = arm64 ]; then echo "no ARM64 DLL is produced." >&2; fi
  exit 3
fi
case "$COMPILER_TARGET" in
  "$EXPECTED_TARGET_PREFIX"-*) ;;
  *)
    echo "FAIL: compiler $CXX reports target '$COMPILER_TARGET', expected ${EXPECTED_TARGET_PREFIX}-* for --arch $ARCH; refusing to build or relabel a mislabeled artifact" >&2
    exit 5
    ;;
esac

# Verifies the produced file is a PE32+ image for EXPECTED_PE_MACHINE (a
# compiler wrapper that lies about its target must not leave a fake ARM64
# artifact behind).
pe_verify() {
  "$NODE" - "$1" "$EXPECTED_PE_MACHINE" <<'NODE'
const fs = require("node:fs");
const file = process.argv[2];
const expected = parseInt(process.argv[3], 16);
const b = fs.readFileSync(file);
function fail(msg) { console.error("FAIL: " + msg + ": " + file); process.exit(1); }
if (b.length < 0x40 || b.readUInt16LE(0) !== 0x5a4d) fail("not a PE file (missing MZ)");
const pe = b.readUInt32LE(0x3c);
if (pe + 0x20 > b.length || b.readUInt32LE(pe) !== 0x00004550) fail("missing PE signature");
const machine = b.readUInt16LE(pe + 4);
if (machine !== expected) fail("PE machine 0x" + machine.toString(16).padStart(4, "0") + " != expected 0x" + expected.toString(16).padStart(4, "0"));
const optMagic = b.readUInt16LE(pe + 24);
if (optMagic !== 0x20b) fail("optional header magic 0x" + optMagic.toString(16) + " is not PE32+");
NODE
}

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

ARTIFACTS=()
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
ARTIFACTS+=("$DLL")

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
  ARTIFACTS+=("$SMOKE")
fi

if [ "$MODE" = test ]; then
  TEEXE="$BUILD/MyGoZipShellTests.exe"
  TEST_OBJS=()
  for name in text json_strict policy selection menu_model bridge test_hooks init_guids; do
    TEST_OBJS+=("$OBJ/$name.o")
  done
  # test_main.cpp uses std::nothrow without including <new>; libc++ from
  # llvm-mingw does not expose it transitively, so force-include the standard
  # header for this translation unit (harmless for GCC/libstdc++).
  if ! "$CXX" "${CXXFLAGS[@]}" -include new -c "$HERE/tests/test_main.cpp" -o "$OBJ/test_main.o" >> "$LOGS/build-$ARCH-$MODE.log" 2>&1; then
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
  ARTIFACTS+=("$TEEXE")
fi

# Refuse to leave a mislabeled artifact behind if a compiler wrapper lied
# about its target (for example an x64 compiler invoked through an
# aarch64-named wrapper).
for artifact in "${ARTIFACTS[@]}"; do
  if ! pe_verify "$artifact"; then
    echo "FAIL: artifact is not a PE32+ $ARCH image: $artifact; removing build outputs" >&2
    rm -f "${ARTIFACTS[@]}"
    exit 5
  fi
done

{
  echo "utc=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  "$CXX" --version | head -1
  echo "mode=$MODE arch=$ARCH"
  echo "compiler=$(command -v "$CXX")"
  echo "compiler_target=$COMPILER_TARGET"
  echo "windres=$(command -v "$WINDRES")"
  if [ -n "$TOOLCHAIN_BIN" ]; then echo "toolchain_bin=$TOOLCHAIN_BIN"; else echo "toolchain_bin=PATH"; fi
  file "$DLL"
  sha256sum "$DLL" 2>/dev/null || shasum -a 256 "$DLL"
  if [ "$MODE" = test ]; then
    file "$TEEXE"
    sha256sum "$TEEXE" 2>/dev/null || shasum -a 256 "$TEEXE"
  fi
} | tee "$LOGS/build-info-$ARCH-$MODE.txt"
echo "OK: $DLL"
