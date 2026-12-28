#!/bin/sh
# Rebuilds the macOS arm64 engine and worker, then runs the worker unit and
# oracle end-to-end tests. The oracle is the host 7zz (7-Zip 26.06); archives
# are created and verified by that independent binary, never only by our engine.
set -eu

NATIVE=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
ROOT=$(CDPATH= cd -- "$NATIVE/.." && pwd)
WORK="$ROOT/tmp/native-engine-worker"
OUT="$WORK/build/darwin-arm64"
ORACLE=${MYGOZIP_ORACLE_7ZZ:-/opt/homebrew/bin/7zz}

if [ ! -x "$ORACLE" ]; then
    echo "oracle 7zz not executable: $ORACLE" >&2
    exit 2
fi

sh "$NATIVE/scripts/build-macos.sh"

cd "$NATIVE/worker"
# The Windows split must stay buildable without cgo; the placeholder is fail-closed.
CGO_ENABLED=0 GOOS=windows go build -o "$WORK/build/engine-worker-windows-failclosed.exe" .
CGO_ENABLED=1 go vet ./...
CGO_ENABLED=1 MYGOZIP_WORKER_BIN="$OUT/bin/engine-worker" MYGOZIP_ORACLE_7ZZ="$ORACLE" \
    go test -count=1 -timeout 300s ./...
echo "tests ok"
