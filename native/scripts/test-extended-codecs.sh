#!/bin/sh
# Builds the macOS arm64 engine in a private work tree and verifies the
# extended native formats/codecs through the real worker protocol against an
# independent 7-Zip ZS oracle. It never writes tmp/native-engine-worker/build
# or the application resources bundle.
set -eu

NATIVE=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
ROOT=$(CDPATH= cd -- "$NATIVE/.." && pwd)
WORK=${MYGOZIP_EXTENDED_WORK:-$ROOT/tmp/native-extended-codecs/work}
OUT="$WORK/build/darwin-arm64"
JOBS=${JOBS:-8}
ORACLE_7ZZ=${MYGOZIP_ORACLE_7ZZ:-/opt/homebrew/bin/7zz}
ZS_ORACLE=${MYGOZIP_ORACLE_7ZZ_ZS:-}
DOCKER_IMAGE=${MYGOZIP_DOCKER_IMAGE:-debian:stable-slim}
DRIVER="$NATIVE/extensions/tests/worker-driver.mjs"
FIXTURE="$NATIVE/extensions/tests/make-fixture.mjs"

fail() { echo "FAIL: $*" >&2; exit 1; }

[ -x "$ORACLE_7ZZ" ] || fail "7zz oracle not executable: $ORACLE_7ZZ"
[ -n "$ZS_ORACLE" ] || fail "MYGOZIP_ORACLE_7ZZ_ZS is required: set it to a real 7-Zip ZS executable (an ELF binary to run through Docker, or a native binary to run directly); the ordinary 7zz oracle is not a substitute"
[ -f "$ZS_ORACLE" ] && [ -x "$ZS_ORACLE" ] || fail "MYGOZIP_ORACLE_7ZZ_ZS is not an executable file: $ZS_ORACLE"
case "$ZS_ORACLE" in /*) ;; *) ZS_ORACLE="$PWD/$ZS_ORACLE" ;; esac
case "$(file -b "$ZS_ORACLE" 2>/dev/null || true)" in
  *ELF*) ZS_ORACLE_MODE=docker ;;
  *) ZS_ORACLE_MODE=native ;;
esac
if [ "$ZS_ORACLE_MODE" = docker ]; then
  command -v docker >/dev/null 2>&1 || fail "docker is required to run the ELF ZS oracle: $ZS_ORACLE"
  docker info >/dev/null 2>&1 || fail "docker daemon is not available for the ZS oracle"
fi

mkdir -p "$WORK/logs" "$WORK/fixtures" "$WORK/oracle" "$WORK/stages"

run_zs() {
  dir=$1; shift
  if [ "$ZS_ORACLE_MODE" = docker ]; then
    docker run --rm -v "$ZS_ORACLE:/oracle-7zz:ro" -v "$dir:/data" -w /data "$DOCKER_IMAGE" /oracle-7zz "$@"
  else
    ( cd "$dir" && "$ZS_ORACLE" "$@" )
  fi
}

# The ordinary 7zz oracle lacks the ZS codecs used below; prove the configured
# oracle really is the ZS build before spending build time on interop tests.
if ! ZS_INFO=$(run_zs "$WORK/oracle" i 2>&1); then
  printf '%s\n' "$ZS_INFO" >&2
  fail "cannot run ZS oracle: $ZS_ORACLE (mode $ZS_ORACLE_MODE)"
fi
for codec in brotli lz4 lz5 lizard zstd; do
  printf '%s\n' "$ZS_INFO" | grep -Eiq "^[[:space:]]+[A-Za-z.]+[[:space:]]+${codec}[[:space:]]" \
    || fail "MYGOZIP_ORACLE_7ZZ_ZS is not a 7-Zip ZS oracle: codec '$codec' missing from its 'i' output; the ordinary 7zz oracle is not a substitute"
done

PREP="$ROOT/tmp/native-engine-worker"
if [ ! -f "$PREP/src/.mygozip-prepared" ]; then
  sh "$NATIVE/scripts/fetch-sources.sh"
fi
if [ ! -e "$WORK/src" ]; then ln -s "$PREP/src" "$WORK/src"; fi
if [ ! -e "$WORK/deps" ]; then ln -s "$PREP/deps" "$WORK/deps"; fi

echo "== build engine + ZS codecs (private out: $OUT)"
make -f "$NATIVE/Makefile" -j"$JOBS" SRC="$WORK/src" OUT="$OUT" all > "$WORK/logs/build.log" 2>&1 \
  || { tail -40 "$WORK/logs/build.log"; fail "engine build failed"; }

# The product cgo directive points at the shared build tree; a private overlay
# links the worker against this private libNanaZipEngine.a without editing it.
LIBHASH=$(shasum -a 256 "$OUT/lib/libNanaZipEngine.a" | awk '{print $1}')
mkdir -p "$WORK/overlay"
sed "s#-L\${SRCDIR}/../../tmp/native-engine-worker/build/darwin-arm64/lib#-L$OUT/lib#" \
  "$NATIVE/worker/engine_darwin.go" > "$WORK/overlay/engine_darwin.go"
node -e 'const fs=require("fs"); fs.writeFileSync(process.argv[1], JSON.stringify({Replace: {[process.argv[2]]: process.argv[3]}}))' \
  "$WORK/overlay.json" "$NATIVE/worker/engine_darwin.go" "$WORK/overlay/engine_darwin.go"
( cd "$NATIVE/worker" && CGO_ENABLED=1 go build -overlay "$WORK/overlay.json" -trimpath \
    -ldflags "-X main.engineLibHash=$LIBHASH" -o "$OUT/bin/engine-worker" . ) > "$WORK/logs/build-worker.log" 2>&1 \
  || { tail -40 "$WORK/logs/build-worker.log"; fail "worker build failed"; }

echo "== capabilities + manifest from the real worker"
"$OUT/bin/engine-worker" --dump-capabilities --module-dir "$OUT/bin" > "$WORK/capabilities.json"
node "$NATIVE/scripts/write-build-manifest.mjs" --native "$NATIVE" --work "$WORK" --out "$OUT" \
  > "$WORK/logs/manifest.log" 2>&1 || { tail -30 "$WORK/logs/manifest.log"; fail "manifest write failed"; }
node "$DRIVER" caps --worker "$OUT/bin/engine-worker" --module-dir "$OUT/bin" --verify \
  > "$WORK/logs/caps-verified.json" \
  || fail "worker capabilities/manifest verification failed"

echo "== existing worker suite (AES/read/test/stage regressions)"
( cd "$NATIVE/worker" && CGO_ENABLED=1 \
  MYGOZIP_WORKER_BIN="$OUT/bin/engine-worker" MYGOZIP_ORACLE_7ZZ="$ORACLE_7ZZ" \
  go test -overlay "$WORK/overlay.json" -count=1 -timeout 300s ./... ) > "$WORK/logs/worker-tests.log" 2>&1 \
  || { tail -40 "$WORK/logs/worker-tests.log"; fail "worker test suite failed"; }

node "$FIXTURE" "$WORK/fixtures/input.bin"
INPUT="$WORK/fixtures/input.bin"

zs_run() {
  _zs_dir=$1; _zs_log=$2; shift 2
  if ! run_zs "$_zs_dir" "$@" > "$_zs_log" 2>&1; then
    echo "--- $_zs_log" >&2
    tail -20 "$_zs_log" >&2
    fail "ZS oracle: $*"
  fi
}

fresh() { _fresh_dir=$1; rm -rf "$_fresh_dir"; mkdir -p "$_fresh_dir"; }

check_single_file() {
  _cf_stage=$1; _cf_fixture=$2; _cf_label=$3
  _cf_count=$(find "$_cf_stage" -type f | wc -l | tr -d ' ')
  [ "$_cf_count" = 1 ] || fail "$_cf_label: expected one extracted file, got $_cf_count"
  _cf_file=$(find "$_cf_stage" -type f | head -1)
  cmp "$_cf_file" "$_cf_fixture" || fail "$_cf_label: extracted bytes differ"
}

# Repeated runs reuse the private work tree; stale oracle archives would make
# `7zz a` update an existing single-file archive and fail with E_INVALIDARG.
rm -rf "$WORK/oracle" "$WORK/stages"
mkdir -p "$WORK/oracle" "$WORK/stages"

echo "== native format create via worker -> ZS oracle test/extract"
for spec in "brotli 11 br" "lz4 12 lz4" "lz5 15 lz5" "lizard 49 liz" "zstd 7 zst" "zstd 9 zst"; do
  set -- $spec; fmt=$1; lvl=$2; ext=$3
  stage="$WORK/stages/engine-$fmt-$lvl"
  fresh "$stage"
  node "$DRIVER" create --worker "$OUT/bin/engine-worker" --module-dir "$OUT/bin" \
    --stage "$stage" --archive "out.$ext" --format "$fmt" --input "$INPUT" --prop "x=$lvl" \
    > "$WORK/logs/create-$fmt-$lvl.json" \
    || fail "worker create failed for $fmt x=$lvl"
  archive="engine-$fmt-$lvl.$ext"
  cp "$stage/out.$ext" "$WORK/oracle/$archive"
  zs_run "$WORK/oracle" "$WORK/logs/oracle-test-$fmt-$lvl.log" t "$archive"
  fresh "$WORK/oracle/out-$fmt-$lvl"
  zs_run "$WORK/oracle" "$WORK/logs/oracle-extract-$fmt-$lvl.log" x -y "-oout-$fmt-$lvl" "$archive"
  check_single_file "$WORK/oracle/out-$fmt-$lvl" "$INPUT" "oracle extract $fmt x=$lvl"
  fresh "$WORK/stages/worker-extract-$fmt-$lvl"
  node "$DRIVER" extract --worker "$OUT/bin/engine-worker" --module-dir "$OUT/bin" \
    --archive "$stage/out.$ext" --stage "$WORK/stages/worker-extract-$fmt-$lvl" \
    > "$WORK/logs/extract-$fmt-$lvl.json" \
    || fail "worker extract failed for $fmt x=$lvl"
  check_single_file "$WORK/stages/worker-extract-$fmt-$lvl" "$INPUT" "worker extract $fmt x=$lvl"
  low=$lvl
  case $fmt in brotli) low=1 ;; lz4) low=1 ;; lz5) low=1 ;; lizard) low=10 ;; zstd) low=1 ;; esac
  lowstage="$WORK/stages/engine-$fmt-$low"
  fresh "$lowstage"
  node "$DRIVER" create --worker "$OUT/bin/engine-worker" --module-dir "$OUT/bin" \
    --stage "$lowstage" --archive "out.$ext" --format "$fmt" --input "$INPUT" --prop "x=$low" \
    > "$WORK/logs/create-$fmt-$low.json" \
    || fail "worker create failed for $fmt x=$low"
  high_size=$(stat -f%z "$stage/out.$ext")
  low_size=$(stat -f%z "$lowstage/out.$ext")
  [ "$high_size" != "$low_size" ] || fail "$fmt level $lvl and $low produced identical sizes"
  echo "native $fmt x=$lvl bytes=$high_size (x=$low bytes=$low_size) oracle+worker OK"
done

echo "== ZS oracle create native formats -> worker inspect/test/extract"
cp "$INPUT" "$WORK/oracle/input.bin"
for spec in "brotli br" "lz4 lz4" "lz5 lz5" "lizard liz" "zstd zst"; do
  set -- $spec; fmt=$1; ext=$2
  archive="oracle-$fmt.$ext"
  zs_run "$WORK/oracle" "$WORK/logs/oracle-create-$fmt.log" a "-t$fmt" "$archive" input.bin
  stage="$WORK/stages/oracle-to-worker-$fmt"
  fresh "$stage"
  node "$DRIVER" extract --worker "$OUT/bin/engine-worker" --module-dir "$OUT/bin" \
    --archive "$WORK/oracle/$archive" --stage "$stage" \
    > "$WORK/logs/oracle-to-worker-$fmt.json" \
    || fail "worker extract failed for oracle $fmt"
  check_single_file "$stage" "$INPUT" "worker extract oracle $fmt"
  echo "oracle-created $fmt -> worker OK"
done

echo "== 7z external methods via worker -> ZS oracle (Kanzi has no oracle codec)"
for spec in "BROTLI x=7" "LZ4 x=7" "LZ5 x=7" "LIZARD x=7" "ZSTD x=7" "ZSTD x=9" "BROTLI x=9"; do
  set -- $spec; method=$1; lvl=$2
  lvlv=${lvl#x=}
  stage="$WORK/stages/7z-$method-$lvlv"
  fresh "$stage"
  node "$DRIVER" create --worker "$OUT/bin/engine-worker" --module-dir "$OUT/bin" \
    --stage "$stage" --archive out.7z --format 7z --input "$INPUT" --prop "0=$method" --prop "x=$lvlv" \
    > "$WORK/logs/create-7z-$method-$lvlv.json" \
    || fail "worker create 7z $method $lvl failed"
  archive="engine-$method-$lvlv.7z"
  cp "$stage/out.7z" "$WORK/oracle/$archive"
  zs_run "$WORK/oracle" "$WORK/logs/oracle-test-7z-$method-$lvlv.log" t "$archive"
  fresh "$WORK/oracle/out-7z-$method-$lvlv"
  zs_run "$WORK/oracle" "$WORK/logs/oracle-extract-7z-$method-$lvlv.log" x -y "-oout-7z-$method-$lvlv" "$archive"
  check_single_file "$WORK/oracle/out-7z-$method-$lvlv" "$INPUT" "oracle extract 7z $method $lvl"
  echo "worker-created 7z $method $lvl -> oracle OK"
done

stage="$WORK/stages/7z-KANZI-x7"
fresh "$stage"
node "$DRIVER" create --worker "$OUT/bin/engine-worker" --module-dir "$OUT/bin" \
  --stage "$stage" --archive out.7z --format 7z --input "$INPUT" --prop 0=KANZI --prop x=7 \
  > "$WORK/logs/create-7z-KANZI-x7.json" \
  || fail "worker create 7z KANZI failed"
fresh "$WORK/stages/worker-extract-7z-KANZI-x7"
node "$DRIVER" extract --worker "$OUT/bin/engine-worker" --module-dir "$OUT/bin" \
  --archive "$stage/out.7z" --stage "$WORK/stages/worker-extract-7z-KANZI-x7" \
  > "$WORK/logs/extract-7z-KANZI-x7.json" \
  || fail "worker extract 7z KANZI failed"
check_single_file "$WORK/stages/worker-extract-7z-KANZI-x7" "$INPUT" "worker roundtrip 7z KANZI"
echo "Kanzi 7z roundtrip via engine only (ZS oracle has no KANZI): OK"

echo "== ZS oracle 7z external methods -> worker inspect/test/extract"
for m in BROTLI LZ4 LZ5 LIZARD ZSTD; do
  archive="oracle-$m.7z"
  zs_run "$WORK/oracle" "$WORK/logs/oracle-create-7z-$m.log" a -t7z "-m0=$m" -mx=7 "$archive" input.bin
  stage="$WORK/stages/7z-oracle-$m"
  fresh "$stage"
  node "$DRIVER" extract --worker "$OUT/bin/engine-worker" --module-dir "$OUT/bin" \
    --archive "$WORK/oracle/$archive" --stage "$stage" \
    > "$WORK/logs/oracle-to-worker-7z-$m.json" \
    || fail "worker extract failed for oracle 7z $m"
  check_single_file "$stage" "$INPUT" "worker extract oracle 7z $m"
  echo "oracle-created 7z $m -> worker OK"
done

echo "extended codecs ok: $WORK/logs"
