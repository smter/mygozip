#!/usr/bin/env bash
# Static material checks (no Wine, no registration):
# identity consistency, sparse manifest template/generator/validator tests,
# installer.nsh structural checks (NSIS is not installed; not compiled).
set -euo pipefail
HERE=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
ROOT=$(CDPATH= cd -- "$HERE/../../.." && pwd)
WORK="${MYGOZIP_SHELL_WORK:-$ROOT/tmp/windows-native-shell}"
LOGS="$WORK/logs"
mkdir -p "$LOGS" "$WORK/materials"
node "$HERE/scripts/check-identity.mjs" | tee "$LOGS/materials-identity.log"
node "$HERE/scripts/test-materials.mjs" "$WORK/materials" | tee "$LOGS/materials.log"
node "$HERE/scripts/check-installer-nsh.mjs" | tee "$LOGS/installer-static.log"
echo "materials checks passed"
