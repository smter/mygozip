#!/usr/bin/env bash
# Feasibility probe: cross-compile the pinned stable tag engine for Windows
# x64 with MinGW-w64 and run the C ABI probe under Wine.
#
# This is NOT the product Windows build: it uses MinGW instead of the
# upstream MSVC/MSBuild toolchain, a stub Mile.Helpers.Base.h (the include in
# LoadCodecs is unused), the policy shim K7Base, an executable-relative module
# directory, no Windows worker.exe, no ARM64 target, no signing and no real
# Windows host. Results are labelled "Wine simulation" wherever reported.
set -euo pipefail

NATIVE=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
ROOT=$(CDPATH= cd -- "$NATIVE/.." && pwd)
WORK="$ROOT/tmp/native-engine-worker"
SRC="$WORK/src"
MOB="$WORK/deps/Mile.Mobility/Mile.Mobility"
GEN="$WORK/build/darwin-arm64/gen"
WIN="${MYGOZIP_WIN_DIR:-$WORK/win-experiment}"
ORACLE="${MYGOZIP_ORACLE_7ZZ:-/opt/homebrew/bin/7zz}"
WINE="${WINE_BIN:-wine}"
CXX=x86_64-w64-mingw32-g++
CC=x86_64-w64-mingw32-gcc
JOBS="${JOBS:-8}"

for tool in "$CXX" "$CC" "$ORACLE" "$WINE"; do
    if ! command -v "$tool" >/dev/null 2>&1; then
        echo "missing required tool: $tool" >&2
        exit 2
    fi
done
sh "$NATIVE/scripts/fetch-sources.sh"
if [ ! -f "$GEN/Mile.Project.Version.h" ]; then
    mkdir -p "$GEN"
    sh "$NATIVE/gen-version.sh" "$SRC/NanaZip.Project/NanaZip.Project.Version.props" > "$GEN/Mile.Project.Version.h"
fi

echo "== preparing win-experiment =="
rm -rf "$WIN/obj" "$WIN/logs" "$WIN/probe-sample"
mkdir -p "$WIN/include" "$WIN/obj/core" "$WIN/obj/codecs" "$WIN/obj/universal" "$WIN/obj/engine" "$WIN/obj/shared" "$WIN/logs"
printf '#pragma once\n' > "$WIN/include/Mile.Helpers.Base.h"

DEFS="-D_WIN32 -DWIN32 -DUNICODE -D_UNICODE -DZ7_EXTERNAL_CODECS -DNSIS_SCRIPT -DZSTD_MULTITHREAD -DZSTD_LEGACY_SUPPORT -DZSTD_DISABLE_ASM -DNOMINMAX"
INC="-I$WIN/include -I$NATIVE/shim -I$MOB -I$GEN -I$SRC/NanaZip.Codecs/Zstandard -I$SRC/NanaZip.Codecs/LZ4 -I$SRC/NanaZip.Codecs/xxHash -I$SRC/NanaZip.Codecs -I$SRC/NanaZip.Core -I$SRC/NanaZip.Universal -I$SRC/NanaZip.Universal/SevenZip/CPP"

compile_one() {
    local name=$1 base=$2 rel=$3
    local out="$WIN/obj/$name/${rel//\//_}.o"
    local log="$WIN/logs/$name-${rel//\//_}.err"
    local cc std
    case "$rel" in
        *.c) cc=$CC; std='-std=gnu17' ;;
        *) cc=$CXX; std='-std=c++20' ;;
    esac
    if ! "$cc" "$std" -O1 $DEFS $INC -I"$base" -c "$base/$rel" -o "$out" 2>"$log"; then
        echo "compile failed: $name/$rel (see $log)" >&2
        head -5 "$log" >&2
        return 1
    fi
}
export -f compile_one

export WIN CC CXX JOBS DEFS INC

echo "== compiling Windows x64 objects (MinGW) =="
sed -n 's/.*<ClCompile Include="\([^"]*\)".*/\1/p' "$SRC/NanaZip.Core/NanaZip.Core.vcxproj" | tr '\\' '/' | sort -u > "$WIN/core.list"
sed -n 's/.*<ClCompile Include="\([^"]*\)".*/\1/p' "$SRC/NanaZip.Codecs/NanaZip.Codecs.vcxproj" | tr '\\' '/' | sort -u | grep -iE '^(LZ4/|xxHash/|Zstandard/|Mile\.Helpers\.Portable\.Base\.Unstaged)' > "$WIN/codecs.list"
sed -n 's/.*<ClCompile Include="\([^"]*\)".*/\1/p' "$SRC/NanaZip.Universal/NanaZip.Universal.Console.vcxproj" | tr '\\' '/' | sort -u > "$WIN/universal.list"

xargs -P "$JOBS" -I{} bash -c 'compile_one "$@"' _ core "$SRC/NanaZip.Core" {} < "$WIN/core.list"
xargs -P "$JOBS" -I{} bash -c 'compile_one "$@"' _ codecs "$SRC/NanaZip.Codecs" {} < "$WIN/codecs.list"
xargs -P "$JOBS" -I{} bash -c 'compile_one "$@"' _ universal "$SRC/NanaZip.Universal" {} < "$WIN/universal.list"

"$CXX" -std=c++20 -O1 $DEFS $INC -I"$NATIVE/engine" -I"$SRC/NanaZip.Universal/SevenZip/CPP" \
    -c "$NATIVE/shim/K7Base.cpp" -o "$WIN/obj/shared/k7base.o"
for f in Mile.Mobility.Utilities.FixedInteger.c Mile.Mobility.Utilities.MemoryAccess.c; do
    "$CC" -std=gnu17 -O1 $DEFS $INC -c "$MOB/$f" -o "$WIN/obj/shared/$f.o"
done
"$CXX" -std=c++20 -O1 $DEFS $INC -I"$NATIVE/engine" -I"$SRC/NanaZip.Universal/SevenZip/CPP" -I"$SRC/NanaZip.Universal" \
    -c "$NATIVE/engine/NanaZipEngine.cpp" -o "$WIN/obj/engine/NanaZipEngine.cpp.o"
"$CXX" -std=c++20 -O1 $DEFS $INC -I"$NATIVE/engine" -I"$SRC/NanaZip.Universal/SevenZip/CPP" -I"$SRC/NanaZip.Universal" \
    -c "$NATIVE/engine/NanaZipEngineWindowsShim.cpp" -o "$WIN/obj/engine/NanaZipEngineWindowsShim.cpp.o"
"$CC" -O1 $DEFS $INC -I"$NATIVE/engine" -c "$NATIVE/engine/test/engine-probe.c" -o "$WIN/obj/engine/engine-probe.o"

echo "== linking NanaZip.Core.dll and engine-probe.exe =="
WINLIBS=(-lkernel32 -luser32 -ladvapi32 -lole32 -loleaut32 -luuid -lshlwapi -lshell32 -lbcrypt -lntdll -lwinmm -lws2_32 -lcrypt32 -lcomctl32 -lcomdlg32 -lgdi32)
"$CXX" -shared -static -o "$WIN/NanaZip.Core.dll" "$WIN"/obj/core/*.o "$WIN"/obj/codecs/*.o "$WIN"/obj/shared/*.o \
    "$SRC/NanaZip.Core/SevenZip/CPP/7zip/Archive/Archive2.def" -Wl,--out-implib,"$WIN/libNanaZip.Core.dll.a" "${WINLIBS[@]}"
UNIV_OBJS=()
while IFS= read -r f; do UNIV_OBJS+=("$f"); done < <(find "$WIN/obj/universal" -name '*.o' ! -path '*SevenZip_CPP_7zip_UI_Console_*')
"$CXX" -static -o "$WIN/engine-probe.exe" "$WIN/obj/engine/engine-probe.o" "$WIN/obj/engine/NanaZipEngine.cpp.o" \
    "$WIN/obj/engine/NanaZipEngineWindowsShim.cpp.o" "${UNIV_OBJS[@]}" "$WIN"/obj/shared/*.o "${WINLIBS[@]}"

echo "== preparing independent oracle samples =="
SAMPLE="$WIN/probe-sample"
mkdir -p "$SAMPLE/in/sub"
printf 'hello mygozip window probe\n' > "$SAMPLE/in/hello.txt"
printf '中文内容 line 2\n' > "$SAMPLE/in/sub/unicode.txt"
head -c 65536 /dev/urandom > "$SAMPLE/in/blob.bin"
: > "$SAMPLE/in/empty.txt"
(cd "$SAMPLE" && "$ORACLE" a -bso0 -m0=LZMA2 -mx=7 sample.7z in)
(cd "$SAMPLE" && "$ORACLE" a -bso0 -m0=Deflate -mx=7 sample.zip in)

echo "== running Windows x64 binaries under Wine (simulation) =="
export WINEPREFIX="$WIN/wine"
export WINEDEBUG=-all
export MVK_CONFIG_LOG_LEVEL=0
run_wine() {
    local log=$1; shift
    ( cd "$WIN" && "$WINE" engine-probe.exe . "probe-sample/$1" "${@:2}" > "$WIN/logs/$log" 2>&1 )
}
run_wine win-test-7z.log sample.7z test
run_wine win-test-zip.log sample.zip test
rm -rf "$WIN/probe-sample/out7z"
run_wine win-extract-7z.log sample.7z extract probe-sample/out7z
diff -r "$SAMPLE/in" "$SAMPLE/out7z/in" > "$WIN/logs/win-extract-diff.log"
rm -f "$SAMPLE/win-created.7z" "$SAMPLE/win-created.zip"
( cd "$WIN" && "$WINE" engine-probe.exe . probe-sample/win-created.7z create 7z probe-sample/in x=7 > "$WIN/logs/win-create-7z.log" 2>&1 )
( cd "$WIN" && "$WINE" engine-probe.exe . probe-sample/win-created.zip create zip probe-sample/in x=5 > "$WIN/logs/win-create-zip.log" 2>&1 )
"$ORACLE" t "$SAMPLE/win-created.7z" > "$WIN/logs/oracle-test-win-7z.log" 2>&1
"$ORACLE" t "$SAMPLE/win-created.zip" > "$WIN/logs/oracle-test-win-zip.log" 2>&1
rm -rf "$SAMPLE/oracle-out"
"$ORACLE" x -y "-o$SAMPLE/oracle-out" "$SAMPLE/win-created.7z" > "$WIN/logs/oracle-extract-win-7z.log" 2>&1
diff -r "$SAMPLE/in" "$SAMPLE/oracle-out/probe-sample/in" > "$WIN/logs/oracle-diff-win-7z.log"
"$ORACLE" x -y "-o$SAMPLE/oracle-out-zip" "$SAMPLE/win-created.zip" > "$WIN/logs/oracle-extract-win-zip.log" 2>&1
diff -r "$SAMPLE/in" "$SAMPLE/oracle-out-zip/probe-sample/in" > "$WIN/logs/oracle-diff-win-zip.log"

echo "== result =="
echo "Core.dll: $(file -b "$WIN/NanaZip.Core.dll")"
echo "probe.exe: $(file -b "$WIN/engine-probe.exe")"
grep -h 'test:\|extract:\|create:' "$WIN/logs"/win-*.log
echo "wine extract diff: PASS (byte-identical to oracle input)"
echo "oracle verification of Wine-created 7z/zip: PASS (test + extract diff)"
echo "Win x64 probe passed under Wine (simulation; not real Windows, not MSVC, no worker.exe, no ARM64, no signing)."
