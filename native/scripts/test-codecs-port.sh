#!/bin/sh
# Builds the private production engine (NanaZip.Core.so, NanaZip.ZS.Codecs.so
# and portable NanaZip.Codecs.so), then runs the real worker capability,
# hasher, format, manifest and host tests for the Codecs port.
#
# It never writes the shared tmp/native-engine-worker/build tree, application
# resources, UserData or any user data. Inputs default to the private work
# area used for task-100; override with the MYGOZIP_* variables below.
set -eu

NATIVE=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
ROOT=$(CDPATH= cd -- "$NATIVE/.." && pwd)
WORK=${MYGOZIP_CODECS_WORK:-$ROOT/tmp/extra-read-formats-hashers}
PREP=${MYGOZIP_NATIVE_PREP:-$ROOT/tmp/native-engine-worker}
SRC=${MYGOZIP_CODECS_SRC:-$PREP/src}
MOBILITY=${MYGOZIP_CODECS_MOBILITY:-$PREP/deps/Mile.Mobility/Mile.Mobility}
OUT=${MYGOZIP_CODECS_ENGINE:-$WORK/engine/darwin-arm64}
FIXTURES=${MYGOZIP_CODECS_FIXTURES:-$WORK/fixtures}
PY=${MYGOZIP_CODECS_PYTHON:-$WORK/venv/bin/python}
PROBE=${MYGOZIP_CODECS_PROBE:-$WORK/codecs-probe}
RHASH=${MYGOZIP_CODECS_RHASH_ORACLE:-$WORK/rhash_oracle}
DRIVER="$NATIVE/extensions/tests/worker-driver.mjs"
JOBS=${JOBS:-8}
EXP=${MYGOZIP_CODECS_TEST_EXPERIMENTAL:-1}
LOGS="$WORK/logs"
CAPS="$WORK/caps-prod.json"
EXP_CAPS="$WORK/caps-experimental.json"
HASHER_REPORT="$WORK/hasher-report.json"
FORMAT_REPORT="$WORK/format-report.json"

fail() { echo "FAIL: $*" >&2; exit 1; }
unset MYGOZIP_CODECS_INCLUDE_UNVERIFIED MYGOZIP_INSTALL_RESOURCES || true

mkdir -p "$LOGS" "$OUT/bin"
[ -f "$SRC/.mygozip-prepared" ] || fail "prepared source missing: $SRC (run native/scripts/fetch-sources.sh)"
[ -x "$PY" ] || fail "hasher harness Python missing: $PY (set MYGOZIP_CODECS_PYTHON)"
[ -x "$RHASH" ] || fail "independent RHash oracle missing: $RHASH (set MYGOZIP_CODECS_RHASH_ORACLE)"
[ -d "$FIXTURES" ] || fail "Codecs fixtures missing: $FIXTURES (set MYGOZIP_CODECS_FIXTURES)"
if [ ! -x "$PROBE" ]; then
  echo "== building codecs-probe"
  xcrun clang++ -std=c++20 -arch arm64 -mmacosx-version-min=11.0 \
    -I "$NATIVE/codecs-port/include" \
    -I "$SRC/NanaZip.Specification" \
    -include "$NATIVE/codecs-port/include/NanaZip.Codecs.PosixCompat.h" \
    "$NATIVE/codecs-port/tests/codecs-probe.cpp" -o "$PROBE" -ldl \
    > "$LOGS/build-probe.log" 2>&1 || { tail -30 "$LOGS/build-probe.log"; fail "codecs-probe build failed"; }
fi

echo "== build private production engine (out: $OUT)"
rm -f "$OUT/bin/NanaZip.Codecs.so"
make -f "$NATIVE/Makefile" -j"$JOBS" SRC="$SRC" MOBILITY="$MOBILITY" OUT="$OUT" all \
  > "$LOGS/build.log" 2>&1 || { tail -50 "$LOGS/build.log"; fail "engine build failed"; }
rm -f "$OUT/bin/engine-build.json"
LIBHASH=$(shasum -a 256 "$OUT/lib/libNanaZipEngine.a" | awk '{print $1}')
mkdir -p "$WORK/overlay"
sed "s#-L\${SRCDIR}/../../tmp/native-engine-worker/build/darwin-arm64/lib#-L$OUT/lib#" \
  "$NATIVE/worker/engine_darwin.go" > "$WORK/overlay/engine_darwin.go"
node -e 'const fs=require("fs"); fs.writeFileSync(process.argv[1], JSON.stringify({Replace: {[process.argv[2]]: process.argv[3]}}))' \
  "$WORK/overlay.json" "$NATIVE/worker/engine_darwin.go" "$WORK/overlay/engine_darwin.go"
( cd "$NATIVE/worker" && CGO_ENABLED=1 go build -overlay "$WORK/overlay.json" -trimpath \
    -ldflags "-X main.engineLibHash=$LIBHASH" -o "$OUT/bin/engine-worker" . ) \
  > "$LOGS/build-worker.log" 2>&1 || { tail -40 "$LOGS/build-worker.log"; fail "worker build failed"; }

echo "== live production capabilities"
"$OUT/bin/engine-worker" --dump-capabilities --module-dir "$OUT/bin" > "$CAPS" 2> "$LOGS/caps.err" \
  || { cat "$LOGS/caps.err"; fail "capability dump failed"; }
"$PY" - "$CAPS" <<'PY' || fail "production capabilities are not 82/36/47"
import json, sys
d = json.load(open(sys.argv[1]))
counts = {k: len(d.get(k, [])) for k in ('formats', 'codecs', 'hashers')}
print(counts)
assert counts == {'formats': 82, 'codecs': 36, 'hashers': 47}, counts
names = {f['name'] for f in d['formats']}
for n in ('Windows Overlay Filter', 'Windows Storage Spaces', 'Windows Side-by-Side (SxS)'):
    assert n not in names, n
PY

echo "== initial manifest for worker handshake"
node "$NATIVE/scripts/write-build-manifest.mjs" --native "$NATIVE" --work "$PREP" --out "$OUT" --caps "$CAPS" \
  > "$LOGS/manifest-initial.log" 2>&1 || { tail -40 "$LOGS/manifest-initial.log"; fail "initial manifest write failed"; }

echo "== hasher verification (30 new hashers)"
"$PY" "$NATIVE/codecs-port/tests/verify_hashers.py" \
  --probe "$PROBE" --module "$OUT/bin/NanaZip.Codecs.so" \
  --rhash-oracle "$RHASH" --work "$WORK/hash-work" \
  --json-out "$HASHER_REPORT" > "$LOGS/hashers.log" 2>&1 \
  || { tail -40 "$LOGS/hashers.log"; fail "hasher verification failed"; }
tail -1 "$LOGS/hashers.log"

echo "== format verification (15 enabled handler families)"
python3 "$NATIVE/codecs-port/tests/verify_formats.py" \
  --driver "$DRIVER" --worker "$OUT/bin/engine-worker" --module-dir "$OUT/bin" \
  --fixtures "$FIXTURES" --work "$WORK/format-work" \
  --json-out "$FORMAT_REPORT" > "$LOGS/formats.log" 2>&1 \
  || { tail -40 "$LOGS/formats.log"; fail "format verification failed"; }
tail -1 "$LOGS/formats.log"

echo "== experimental gate check (84 formats, WOF + Storage Spaces only)"
if [ "$EXP" = "1" ]; then
  EXP_OUT="$WORK/build/experimental-arm64"
  rm -rf "$EXP_OUT"
  MYGOZIP_CODECS_SRC="$SRC" MYGOZIP_CODECS_MOBILITY="$MOBILITY" \
    MYGOZIP_CODECS_OUT="$EXP_OUT" MYGOZIP_CODECS_ARCH=arm64 \
    MYGOZIP_CODECS_INCLUDE_UNVERIFIED=1 JOBS="$JOBS" \
    sh "$NATIVE/codecs-port/scripts/build-codecs-port.sh" > "$LOGS/build-experimental.log" 2>&1 \
    || { tail -40 "$LOGS/build-experimental.log"; fail "experimental Codecs build failed"; }
  mkdir -p "$EXP_OUT/bin"
  cp "$OUT/bin/engine-worker" "$OUT/bin/NanaZip.Core.so" "$OUT/bin/NanaZip.ZS.Codecs.so" "$EXP_OUT/bin/"
  # Deliberately no production engine-build.json here: this private gate check
  # only dumps live experimental capabilities and is never manifest-verified.
  "$EXP_OUT/bin/engine-worker" --dump-capabilities --module-dir "$EXP_OUT/bin" > "$EXP_CAPS" 2> "$LOGS/caps-experimental.err" \
    || { cat "$LOGS/caps-experimental.err"; fail "experimental capability dump failed"; }
  "$PY" - "$EXP_CAPS" <<'PY' || fail "experimental capabilities are not 84/36/47"
import json, sys
d = json.load(open(sys.argv[1]))
counts = {k: len(d.get(k, [])) for k in ('formats', 'codecs', 'hashers')}
print(counts)
assert counts == {'formats': 84, 'codecs': 36, 'hashers': 47}, counts
names = {f['name'] for f in d['formats']}
for n in ('Windows Overlay Filter', 'Windows Storage Spaces'):
    assert n in names, n
assert 'Windows Side-by-Side (SxS)' not in names
PY
else
  rm -f "$EXP_CAPS"
fi

echo "== manifest (with verification report hashes)"
node "$NATIVE/scripts/write-build-manifest.mjs" --native "$NATIVE" --work "$PREP" --out "$OUT" \
  --caps "$CAPS" --hasher-report "$HASHER_REPORT" --format-report "$FORMAT_REPORT" \
  > "$LOGS/manifest.log" 2>&1 || { tail -40 "$LOGS/manifest.log"; fail "manifest write failed"; }
cat "$LOGS/manifest.log"

echo "== worker capability/manifest verification"
node "$DRIVER" caps --worker "$OUT/bin/engine-worker" --module-dir "$OUT/bin" --verify \
  > "$LOGS/caps-verified.json" 2> "$LOGS/caps-verify.err" \
  || { cat "$LOGS/caps-verify.err"; tail -20 "$LOGS/caps-verified.json"; fail "worker caps/manifest verification failed"; }

echo "== manifest verifier"
MANIFEST_ARGS="--manifest $OUT/bin/engine-build.json --engine-dir $OUT --source $SRC --codecs-port $NATIVE/codecs-port --mobility $MOBILITY --native $NATIVE --caps $CAPS --hasher-report $HASHER_REPORT --format-report $FORMAT_REPORT --json-out $WORK/manifest-report.json"
if [ -f "$EXP_CAPS" ]; then
  MANIFEST_ARGS="$MANIFEST_ARGS --experimental-caps $EXP_CAPS"
fi
python3 "$NATIVE/codecs-port/tests/verify_manifest.py" $MANIFEST_ARGS \
  > "$LOGS/manifest-verify.log" 2>&1 \
  || { tail -40 "$LOGS/manifest-verify.log"; fail "manifest verification failed"; }
cat "$LOGS/manifest-verify.log"

echo "== host open / canonical metadata / Plan(Test) / Run(Test) for 15 names"
(
  cd "$ROOT"
  MYGOZIP_WORKER_BIN="$OUT/bin/engine-worker" MYGOZIP_MODULE_DIR="$OUT/bin" \
    MYGOZIP_CODECS_FIXTURES="$FIXTURES" \
    go test ./native/codecs-port/tests/hostcodes -count=1 -timeout 300s
) > "$LOGS/host-tests.log" 2>&1 \
  || { tail -60 "$LOGS/host-tests.log"; fail "host Codecs tests failed"; }
tail -5 "$LOGS/host-tests.log"

echo "codecs-port ok: $OUT/bin"
echo "evidence: $WORK/{caps-prod.json,hasher-report.json,format-report.json,manifest-report.json,logs}"
