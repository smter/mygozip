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

echo "== HKCU-owned registration check (parsed user.reg; repo-name paths pass) =="
set +e
node --input-type=module - "$WINE_WORK/user.reg" "$HERE/identity.json" > "$LOGS/user-reg-parsed.log" 2>&1 <<'NODE'
import fs from "node:fs";
const regPath = process.argv[2];
const identityPath = process.argv[3];
const identity = JSON.parse(fs.readFileSync(identityPath, "utf8"));
const legacy = identity.legacyContextMenuClsid.toLowerCase();
const modern = identity.modernExplorerCommandClsid.toLowerCase();
const BS = String.fromCharCode(92);
const Q = String.fromCharCode(34);
const S = (n) => BS.repeat(n);

// Parses the Wine user.reg format: [Key\\Path] sections and "name"=data
// lines (and @=default). Wine escapes key separators and string values with
// doubled backslashes; strings are decoded before matching.
function decodeWineString(raw) {
  let s = raw;
  let out = "";
  for (let i = 0; i < s.length; i += 1) {
    const c = s[i];
    if (c !== BS) { out += c; continue; }
    const n = s[i + 1];
    if (n === undefined) break;
    if (n === BS) { out += BS; i += 1; }
    else if (n === Q) { out += Q; i += 1; }
    else if (n === "n") { out += "\n"; i += 1; }
    else if (n === "t") { out += "\t"; i += 1; }
    else if (n === "r") { out += "\r"; i += 1; }
    else { out += n; i += 1; }
  }
  return out;
}
function parseUserReg(text) {
  const sections = [];
  let current = null;
  for (const rawLine of text.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (line === "" || line.startsWith(";") || line.startsWith("#")) continue;
    if (line.startsWith("[")) {
      const close = line.indexOf("]");
      if (close < 0) continue;
      const keyRaw = line.slice(1, close);
      current = { key: keyRaw.split(S(2)).join(BS), keyRaw, values: [] };
      sections.push(current);
      continue;
    }
    if (current === null) continue;
    const eq = line.indexOf("=");
    if (eq < 0) continue;
    const nameRaw = line.slice(0, eq).trim();
    const dataRaw = line.slice(eq + 1).trim();
    let name;
    if (nameRaw === "@") name = "@";
    else if (nameRaw.startsWith(Q) && nameRaw.endsWith(Q)) name = decodeWineString(nameRaw.slice(1, -1));
    else name = nameRaw;
    let data = dataRaw;
    if (dataRaw.startsWith(Q)) {
      // Find the closing quote (escaped quotes use doubled backslashes).
      let end = dataRaw.length - 1;
      while (end > 0 && dataRaw[end] !== Q) end -= 1;
      if (end > 0) data = decodeWineString(dataRaw.slice(1, end));
    }
    current.values.push({ name, data });
  }
  return sections;
}

const isClsidComponent = (part) => {
  const low = part.toLowerCase();
  return low === legacy || low === "{" + legacy + "}" || low === modern || low === "{" + modern + "}";
};
// Section is owned when it is under our Software\MyGoZip namespace, our
// Classes ProgID/CLSID/handler namespace, or any component is our product
// name / ProgID / CLSID. A Wine data path merely containing the lower-case
// repository directory name (mygozip) is NOT a section match.
function ownedSection(key) {
  const parts = key.split(BS);
  for (const part of parts) {
    const low = part.toLowerCase();
    if (low === "mygozip" || low === "mygozip.exe") return "section component " + part;
    if (low.startsWith("com.mygozip.app")) return "own ProgID component " + part;
    if (isClsidComponent(part)) return "own CLSID component " + part;
  }
  return null;
}
// Value is owned when its name is ours or its data references our owned
// namespace/ProgID/CLSID/binary. Arbitrary Wine paths containing the
// repository folder name (lower-case mygozip) are ignored.
function ownedValue(name, data) {
  const lowName = name.toLowerCase();
  if (lowName === "mygozip" || lowName === "mygozip.exe") return "own value name";
  if (lowName.startsWith("com.mygozip.app.")) return "own ProgID value name";
  if (isClsidComponent(name)) return "own CLSID value name";
  const lowData = data.toLowerCase();
  if (lowData.includes("com.mygozip.app.")) return "own ProgID in value data";
  if (lowData.includes(legacy) || lowData.includes(modern)) return "own CLSID in value data";
  if (data.includes("MyGoZip.exe") || data.includes("MyGoZipShell.dll")) return "own binary in value data";
  if (data.includes("Software" + BS + "MyGoZip")) return "own integration key in value data";
  if (data.includes(BS + "MyGoZip" + BS)) return "own install path in value data";
  return null;
}
function analyze(text) {
  const findings = [];
  for (const section of parseUserReg(text)) {
    const secReason = ownedSection(section.key);
    if (secReason) findings.push("owned section [" + section.key + "]: " + secReason);
    for (const value of section.values) {
      const valReason = ownedValue(value.name, value.data);
      if (valReason) findings.push("owned value [" + section.key + "] " + value.name + ": " + valReason);
    }
  }
  return findings;
}

function fixtureFindings(lines) {
  return analyze(lines.join("\n"));
}
const cleanLines = [
  "WINE REGISTRY Version 2",
  ";; All keys relative to REGISTRY" + S(2) + "User" + S(2) + "S-1-5-21-0-0-0-1000",
  "",
  "[Software" + S(2) + "Wine" + S(2) + "FileOpenAssociations" + S(2) + ".chm] 1",
  "DesktopFile=" + Q + S(4) + "?" + S(2) + "Z:" + S(2) + "Users" + S(2) + "fixture" + S(2) + "Project" + S(2) + "mygozip" + S(2) + "tmp" + S(2) + "windows-shell-policy-refresh" + S(2) + "a.desktop" + Q,
  "[Software" + S(2) + "Wine" + S(2) + "FileOpenAssociations" + S(2) + ".crt] 1",
  Q + "DesktopFile" + Q + "=" + Q + S(4) + "?" + S(2) + "Z:" + S(2) + "Users" + S(2) + "fixture" + S(2) + "Project" + S(2) + "mygozip" + S(2) + "tmp" + S(2) + "windows-shell-policy-refresh" + S(2) + "b.desktop" + Q,
  "[Software" + S(2) + "Classes" + S(2) + ".7z" + S(2) + "OpenWithProgids] 1",
  Q + "Other.App.7z" + Q + "=hex:00",
];
const ownFixtures = [
  ["integration policy section", cleanLines.concat(["[Software" + S(2) + "MyGoZip" + S(2) + "Integration] 1", Q + "Policy" + Q + "=" + Q + "{}{}" + Q])],
  ["own ProgID value under OpenWithProgids", cleanLines.concat(["[" + "Software" + S(2) + "Classes" + S(2) + ".7z" + S(2) + "OpenWithProgids] 1", Q + "com.mygozip.app.7z" + Q + "=hex:00"])],
  ["own CLSID section", cleanLines.concat(["[Software" + S(2) + "Classes" + S(2) + "CLSID" + S(2) + "{" + legacy + "}" + S(2) + "InprocServer32] 1", "@=" + Q + "C:" + S(2) + "x" + S(2) + "MyGoZipShell.dll" + Q])],
  ["own context-menu handler section", cleanLines.concat(["[Software" + S(2) + "Classes" + S(2) + "*" + S(2) + "shellex" + S(2) + "ContextMenuHandlers" + S(2) + "MyGoZip] 1", "@=" + Q + "{" + legacy + "}" + Q])],
  ["own ProgID in UserChoice data", cleanLines.concat(["[Software" + S(2) + "Microsoft" + S(2) + "Windows" + S(2) + "CurrentVersion" + S(2) + "Explorer" + S(2) + "FileExts" + S(2) + ".7z" + S(2) + "UserChoice] 1", Q + "ProgId" + Q + "=" + Q + "com.mygozip.app.7z" + Q])],
];
let ok = true;
const cleanFindings = fixtureFindings(cleanLines);
if (cleanFindings.length !== 0) { ok = false; console.log("FAIL fixture clean: " + JSON.stringify(cleanFindings)); } else { console.log("PASS fixture: two repo-name paths under Wine FileOpenAssociations are clean"); }
for (const [name, lines] of ownFixtures) {
  const f = fixtureFindings(lines);
  if (f.length === 0) { ok = false; console.log("FAIL mutation not detected: " + name); } else { console.log("PASS mutation rejected: " + name + " -> " + f[0]); }
}
if (!fs.existsSync(regPath)) {
  ok = false;
  console.log("FAIL: private Wine user.reg not found: " + regPath);
} else {
  const actual = analyze(fs.readFileSync(regPath, "utf8"));
  if (actual.length !== 0) {
    ok = false;
    console.log("FAIL: private Wine user.reg contains MyGoZip-owned registration:");
    for (const f of actual) console.log("  - " + f);
  } else {
    console.log("PASS: private Wine user.reg has no MyGoZip-owned sections/values (repo-name paths are ignored)");
  }
}
if (!ok) process.exit(1);
console.log("registry-owned check PASS");
NODE
reg_rc=$?
set -e
if [ "$reg_rc" -ne 0 ]; then
  cat "$LOGS/user-reg-parsed.log" >&2
  fail "user.reg owned-registration check"
fi
tail -2 "$LOGS/user-reg-parsed.log"

echo "ALL CHECKS PASSED"
echo "logs: $LOGS"
