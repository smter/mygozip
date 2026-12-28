#!/bin/sh
# Builds a private NanaZip.Codecs.so for POSIX from the pinned stable source
# tree plus native/codecs-port. It never writes the shared build tree,
# resources bundle, or native/worker. Integration into native/Makefile and the
# manifest is a separate, reviewed step.
set -eu

PORT=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
NATIVE=$(CDPATH= cd -- "$PORT/.." && pwd)
ROOT=$(CDPATH= cd -- "$NATIVE/.." && pwd)

SRC=${MYGOZIP_CODECS_SRC:-$ROOT/tmp/native-engine-worker/src}
MOBILITY=${MYGOZIP_CODECS_MOBILITY:-$ROOT/tmp/native-engine-worker/deps/Mile.Mobility/Mile.Mobility}
OUT=${MYGOZIP_CODECS_OUT:-$ROOT/tmp/extra-read-formats-hashers/build/darwin-arm64}
ARCH=${MYGOZIP_CODECS_ARCH:-arm64}
MIN_OS=${MYGOZIP_CODECS_MIN_OS:-11.0}
JOBS=${JOBS:-8}
CXX=${CXX:-xcrun clang++}
CC=${CC:-xcrun clang}
JSON="$PORT/third_party/mile-json"

[ -f "$SRC/.mygozip-prepared" ] || { echo "missing prepared source: $SRC" >&2; exit 1; }
[ -f "$MOBILITY/Mile.Mobility.Portable.Types.h" ] || { echo "missing Mile.Mobility: $MOBILITY" >&2; exit 1; }

BIN="$OUT/bin"
OBJ="$OUT/obj/codecs"
OVERLAY_SRC="$OUT/overlay-src"
mkdir -p "$BIN" "$OBJ" "$OVERLAY_SRC"

# Small upstream compatibility fixes applied to private copies. Prepared source
# stays untouched; the unified diffs live under native/codecs-port/overlay/patches.
for patch_name in Ufs Romfs WebAssembly ElectronAsar Zfs Pri; do
  cp "$SRC/NanaZip.Codecs/NanaZip.Codecs.Archive.$patch_name.cpp" "$OVERLAY_SRC/"
  patch -s -p0 -d "$OVERLAY_SRC" < "$PORT/overlay/patches/$patch_name.patch"
done

COMMON="-arch $ARCH -mmacosx-version-min=$MIN_OS -O2 -DNDEBUG -MMD -MP -fPIC -D_REENTRANT -D_FILE_OFFSET_BITS=64 -D_LARGEFILE_SOURCE"
DEFS="-DNO_XXHASH -DFL2_7ZIP_BUILD -DZSTD_LEGACY_SUPPORT -DZSTD_MULTITHREAD -DNO_IMPORT_EXPORT -DNANAZIP_CODECS_PORTABLE_EXCLUDE_WINDOWS_ONLY"
INCLUDE_UNVERIFIED=${MYGOZIP_CODECS_INCLUDE_UNVERIFIED:-0}
if [ "$INCLUDE_UNVERIFIED" = "1" ]; then
  # Private experimental variant only: WOF and Windows Storage Spaces stay in
  # source but are unverified by fixtures, so production must not register them.
  DEFS="$DEFS -DNANAZIP_CODECS_PORTABLE_INCLUDE_UNVERIFIED"
fi
INC="-I$PORT/include -I$SRC/NanaZip.Codecs -I$SRC/NanaZip.Specification -I$SRC/NanaZip.Codecs/BLAKE3 -I$SRC/NanaZip.Codecs/GmSSL -I$SRC/NanaZip.Codecs/LZ4 -I$SRC/NanaZip.Codecs/RHash -I$SRC/NanaZip.Codecs/xxHash -I$SRC/NanaZip.Codecs/Zstandard -I$MOBILITY -I$JSON -I$SRC/NanaZip.Core/SevenZip/C"
CXXFLAGS="$COMMON -std=c++20 -Wno-vla-extension-static-assert -Wno-gnu-folding-constant $DEFS $INC"
CFLAGS="$COMMON $DEFS $INC"

SRC_LIST="$OUT/codecs-sources.txt"
grep -o 'ClCompile Include="[^"]*"' "$SRC/NanaZip.Codecs/NanaZip.Codecs.vcxproj" \
  | sed 's/ClCompile Include="//;s/"//;s#\\#/#g' \
  | grep -v -E '^(NanaZip.Codecs.Archive.SxS\.cpp|NanaZip.Codecs\.cpp|GmSSL/sm3_sse\.c|GmSSL/sm3_arm64\.c|BLAKE3/blake3_neon\.c)$' > "$SRC_LIST"
ARCH_DEFS=""
case "$ARCH" in
  arm64)
    printf '%s\n' 'BLAKE3/blake3_neon.c' 'GmSSL/sm3_arm64.c' >> "$SRC_LIST"
    ;;
  x86_64)
    # The pinned project ships BLAKE3 x86 SIMD as MSVC assembly and Zstd's
    # HUF asm loop as a GNU .S file, neither of which is part of the POSIX
    # build. Select the portable C paths for the Intel compile-only target.
    printf '%s\n' 'GmSSL/sm3_sse.c' >> "$SRC_LIST"
    ARCH_DEFS="-DZSTD_DISABLE_ASM -DBLAKE3_NO_SSE2 -DBLAKE3_NO_SSE41 -DBLAKE3_NO_AVX2 -DBLAKE3_NO_AVX512"
    ;;
  *)
    echo "unsupported ARCH: $ARCH" >&2; exit 1 ;;
esac
DEFS="$DEFS $ARCH_DEFS"
CXXFLAGS="$CXXFLAGS $ARCH_DEFS"
CFLAGS="$CFLAGS $ARCH_DEFS"
cat >> "$SRC_LIST" <<EOF
@core:NanaZip.Core/SevenZip/CPP/Common/MyWindows.cpp
@core:NanaZip.Core/SevenZip/C/Sha1.c
@core:NanaZip.Core/SevenZip/C/Sha1Opt.c
@core:NanaZip.Core/SevenZip/C/Sha256.c
@core:NanaZip.Core/SevenZip/C/Sha256Opt.c
@core:NanaZip.Core/SevenZip/C/Sha512.c
@core:NanaZip.Core/SevenZip/C/Sha512Opt.c
@core:NanaZip.Core/SevenZip/C/CpuArch.c
@json:Mile.Json.cpp
@mobility:Mile.Mobility.Utilities.FixedInteger.c
@mobility:Mile.Mobility.Utilities.MemoryAccess.c
@port:src/posix_compat.cpp
@port:src/mile_helpers_posix.cpp
@port:src/k7base_hash_posix.cpp
@port:overlay/NanaZip.Codecs.cpp
@port:src/module_props_posix.cpp
EOF
awk '!seen[$0]++' "$SRC_LIST" > "$SRC_LIST.tmp" && mv "$SRC_LIST.tmp" "$SRC_LIST"

LOG="$OUT/compile.log"
: > "$LOG"
compile_one() {
  rel=$1
  base=$(printf '%s' "$rel" | tr '/:@' '___')
  obj="$OBJ/$base.o"
  case "$rel" in
    @core:*) path="$SRC/${rel#@core:}" ;;
    @json:*) path="$JSON/${rel#@json:}" ;;
    @mobility:*) path="$MOBILITY/${rel#@mobility:}" ;;
    @port:*) path="$PORT/${rel#@port:}" ;;
    *) if [ -f "$OVERLAY_SRC/$rel" ]; then path="$OVERLAY_SRC/$rel"; else path="$SRC/NanaZip.Codecs/$rel"; fi ;;
  esac
  case "$path" in
    *.c)
      $CC $CFLAGS -c "$path" -o "$obj" 2>>"$LOG" || { echo "FAILED C: $rel" >&2; return 1; }
      ;;
    *)
      case "$rel" in
        @core:*MyWindows.cpp|@port:*k7base_hash_posix.cpp)
          $CXX $CXXFLAGS -c "$path" -o "$obj" 2>>"$LOG" || { echo "FAILED C++: $rel" >&2; return 1; }
          ;;
        *)
          $CXX $CXXFLAGS -include "$PORT/include/NanaZip.Codecs.PosixCompat.h" -c "$path" -o "$obj" 2>>"$LOG" || { echo "FAILED C++: $rel" >&2; return 1; }
          ;;
      esac
      ;;
  esac
}

while IFS= read -r rel; do
  [ -n "$rel" ] || continue
  compile_one "$rel" &
  while [ "$(jobs -r | wc -l | tr -d ' ')" -ge "$JOBS" ]; do sleep 0.05; done
done < "$SRC_LIST"
wait || fail=1
if [ "${fail:-0}" != 0 ] || grep -q 'error:' "$LOG"; then
  echo "--- compile diagnostics (first 120 error lines)" >&2
  grep -n 'error:' "$LOG" | head -120 >&2 || true
  echo "NanaZip.Codecs POSIX compile failed" >&2
  exit 1
fi
if [ -s "$LOG" ]; then
  echo "compile warnings: $LOG ($(grep -c 'warning:' "$LOG") warnings)" >&2
fi

OBJS="$OUT/codecs-objects.txt"
: > "$OBJS"
while IFS= read -r rel; do
  [ -n "$rel" ] || continue
  base=$(printf '%s' "$rel" | tr '/:@' '___')
  if [ ! -f "$OBJ/$base.o" ]; then
    echo "missing object for $rel" >&2
    exit 1
  fi
  printf '%s\n' "$OBJ/$base.o" >> "$OBJS"
done < "$SRC_LIST"

TARGET="$BIN/NanaZip.Codecs.so"
$CXX -arch "$ARCH" -shared -Wl,-install_name,@loader_path/NanaZip.Codecs.so \
  -o "$TARGET" $(cat "$OBJS") -lpthread -ldl -liconv
echo "built $TARGET ($(stat -f%z "$TARGET") bytes)"
shasum -a 256 "$TARGET"
