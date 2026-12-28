#!/usr/bin/env bash
# Runs the Windows native shell verification suite under a private Wine 11
# prefix (never the user's real Windows profile, never ~/.wine):
#   - identity / generated table consistency
#   - sparse MSIX manifest template/generator/validator tests (static only)
#   - installer.nsh static checks (NSIS is not installed; not compiled)
#   - test DLL (test hooks) + x64 COM/unit harness under Wine
#   - production DLL build + export check + fail-closed no-policy smoke run
#   - honest ARM64 toolchain check (no fake ARM64 artifact)
# It never registers HKCU, installs a package, creates a certificate, or
# touches File Explorer/real user state. No real Explorer rendering is proven.
set -euo pipefail

HERE=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
ROOT=$(CDPATH= cd -- "$HERE/../../.." && pwd)
WORK="${MYGOZIP_SHELL_WORK:-$ROOT/tmp/windows-native-shell}"
LOGS="$WORK/logs"
WINE_WORK="$WORK/wine"
mkdir -p "$LOGS" "$WINE_WORK"
export WINEPREFIX="$WINE_WORK" WINEARCH=win64 WINEDEBUG=-all MVK_CONFIG_LOG_LEVEL=0
PREFIX=x86_64-w64-mingw32

fail() { echo "FAIL: $1" >&2; exit 1; }

run_with_timeout() {
  local logfile="$1"
  shift
  if command -v python3 >/dev/null 2>&1; then
    python3 - "$logfile" "$@" <<'PY'
import os, subprocess, sys
log = sys.argv[1]
cmd = sys.argv[2:]
try:
    p = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=180)
except subprocess.TimeoutExpired as e:
    out = (e.stdout or b"").decode("utf-8", "replace")
    open(log, "w").write(out)
    print("TIMEOUT after 180s", file=sys.stderr)
    sys.exit(124)
out = p.stdout.decode("utf-8", "replace")
open(log, "w").write(out)
sys.exit(p.returncode)
PY
  else
    "$@" > "$logfile" 2>&1
  fi
}

echo "== environment =="
{
  echo "utc=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "host=$(uname -s) $(uname -m)"
  "${CXX:-$PREFIX-g++}" --version | head -1
  wine --version
  for tool in makensis aarch64-w64-mingw32-g++ makemsix makeappx signtool; do
    if command -v "$tool" >/dev/null 2>&1; then echo "tool $tool: present"; else echo "tool $tool: MISSING"; fi
  done
} | tee "$LOGS/environment.txt"

echo "== identity / generated table consistency =="
node "$HERE/scripts/check-identity.mjs" > "$LOGS/check-identity.log" 2>&1 || fail "check-identity"
tail -1 "$LOGS/check-identity.log"

echo "== sparse manifest template/generator/validator (static) =="
node "$HERE/scripts/test-materials.mjs" "$WORK/materials" > "$LOGS/materials.log" 2>&1 || fail "materials"
tail -1 "$LOGS/materials.log"

echo "== installer.nsh static checks (not compiled: NSIS absent) =="
node "$HERE/scripts/check-installer-nsh.mjs" > "$LOGS/installer-static.log" 2>&1 || fail "installer static"
cat "$LOGS/installer-static.log"

echo "== build test DLL + harness =="
bash "$HERE/scripts/build-windows-shell.sh" --test > "$LOGS/build-test.log" 2>&1 || { tail -20 "$LOGS/build-test.log" >&2; fail "build --test"; }
tail -1 "$LOGS/build-test.log"

echo "== run x64 COM/unit harness under private Wine =="
run_with_timeout "$LOGS/wine-unit.log" wine "$WORK/build/x64/test/MyGoZipShellTests.exe" || { tail -40 "$LOGS/wine-unit.log" >&2; fail "wine unit/COM tests"; }
grep -E "checks=|RESULT" "$LOGS/wine-unit.log" || fail "no test result line"

echo "== build production DLL + smoke exe =="
bash "$HERE/scripts/build-windows-shell.sh" > "$LOGS/build-prod.log" 2>&1 || { tail -20 "$LOGS/build-prod.log" >&2; fail "build production"; }
tail -1 "$LOGS/build-prod.log"

echo "== production export surface =="
PROD_DLL="$WORK/build/x64/production/MyGoZipShell.dll"
TEST_DLL="$WORK/build/x64/test/MyGoZipShellTest.dll"
"${OBJDUMP:-$PREFIX-objdump}" -p "$PROD_DLL" > "$LOGS/exports-prod.txt"
"${OBJDUMP:-$PREFIX-objdump}" -p "$TEST_DLL" > "$LOGS/exports-test.txt"
grep -q 'DllGetClassObject' "$LOGS/exports-prod.txt" || fail "prod DllGetClassObject export missing"
grep -q 'DllCanUnloadNow' "$LOGS/exports-prod.txt" || fail "prod DllCanUnloadNow export missing"
if grep -q 'MyGoZipShell_Test' "$LOGS/exports-prod.txt"; then fail "prod DLL exports test hooks"; fi
if grep -q 'DllRegisterServer' "$LOGS/exports-prod.txt"; then fail "prod DLL exports DllRegisterServer"; fi
if ! grep -q 'MyGoZipShell_TestSetPolicyText' "$LOGS/exports-test.txt"; then fail "test DLL test hooks missing"; fi
echo "prod exports OK (no test hooks, no DllRegisterServer)"

echo "== production no-policy smoke under private Wine =="
run_with_timeout "$LOGS/wine-prod-smoke.log" wine "$WORK/build/x64/production/MyGoZipShellProdSmoke.exe" || { tail -30 "$LOGS/wine-prod-smoke.log" >&2; fail "production smoke"; }
grep -E "prod-smoke|RESULT" "$LOGS/wine-prod-smoke.log" || fail "no smoke result line"

echo "== ARM64 toolchain check (no fake artifact) =="
if command -v aarch64-w64-mingw32-g++ >/dev/null 2>&1; then
  echo "aarch64-w64-mingw32-g++ present; building ARM64 source artifact (not executed here)"
  bash "$HERE/scripts/build-windows-shell.sh" --arch arm64 > "$LOGS/build-arm64.log" 2>&1 || { tail -20 "$LOGS/build-arm64.log" >&2; fail "ARM64 build"; }
  tail -1 "$LOGS/build-arm64.log"
else
  set +e
  bash "$HERE/scripts/build-windows-shell.sh" --arch arm64 > "$LOGS/build-arm64.log" 2>&1
  arm64_rc=$?
  set -e
  if [ "$arm64_rc" -eq 0 ]; then fail "ARM64 build unexpectedly succeeded without compiler"; fi
  grep -q "no ARM64 DLL is produced" "$LOGS/build-arm64.log" || fail "ARM64 missing-toolchain message missing"
  if ls "$WORK/build/arm64/production/MyGoZipShell.dll" >/dev/null 2>&1; then fail "ARM64 artifact exists without build"; fi
  echo "ARM64: toolchain missing (exit $arm64_rc); no ARM64 artifact produced; ARM64 runtime unverified"
fi

echo "== no HKCU MyGoZip registration in private prefix =="
if grep -qi 'MyGoZip' "$WINE_WORK/user.reg" 2>/dev/null; then
  fail "private Wine prefix user.reg contains MyGoZip (tests must not write HKCU)"
fi
echo "private prefix user.reg clean of MyGoZip"

echo "ALL CHECKS PASSED"
echo "logs: $LOGS"
